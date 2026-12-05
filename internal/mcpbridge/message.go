// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpbridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
)

const (
	// notRunningMessage is the message of a request that reaches no server.
	notRunningMessage = "Dagu is not running"
	// undeliveredCode is the JSON-RPC error code of a request that the
	// bridge cannot deliver.
	undeliveredCode = -32000
	// maxRefusalSize bounds the part of a refusal that the bridge reads.
	maxRefusalSize = 64 << 10

	jsonType        = "application/json"
	eventStreamType = "text/event-stream"
)

// errNoReply reports a reply of the server that ended without the reply to
// the request, as when the server stops while it handles the request.
var errNoReply = errors.New("the server sent no reply to the request")

// errInitializeRefused reports a replayed initialize request that the
// server answered with an error.
var errInitializeRefused = errors.New("the server refused the replayed initialize request")

// message is a line of the client, as the bridge reads it.
type message struct {
	raw []byte
	// id is the ID of a request or response, or nil.
	id     json.RawMessage
	method string
	// revision is the protocol revision that a request states in its
	// _meta, or empty.
	revision string
	// name is what a request of a revision without sessions carries in
	// Mcp-Name: the tool, prompt, or resource it names.
	name string
	// cancels is the ID of the request that notifications/cancelled
	// cancels, or nil.
	cancels json.RawMessage
}

// parseMessage reads line. A line that is not a JSON-RPC message is relayed
// as it is, as a message that expects no reply.
func parseMessage(line []byte) *message {
	msg := &message{raw: line}
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(line, &envelope) != nil {
		return msg
	}
	if string(envelope.ID) != "null" {
		msg.id = envelope.ID
	}
	msg.method = envelope.Method
	var params struct {
		Meta struct {
			ProtocolVersion string `json:"io.modelcontextprotocol/protocolVersion"`
		} `json:"_meta"`
		Name      string          `json:"name"`
		URI       string          `json:"uri"`
		RequestID json.RawMessage `json:"requestId"`
	}
	if len(envelope.Params) == 0 || json.Unmarshal(envelope.Params, &params) != nil {
		return msg
	}
	msg.revision = params.Meta.ProtocolVersion
	switch msg.method {
	case "tools/call", "prompts/get":
		msg.name = params.Name
	case "resources/read":
		msg.name = params.URI
	case methodCancelled:
		msg.cancels = params.RequestID
	}
	return msg
}

// isCall reports whether msg is a request that expects a reply.
func (m *message) isCall() bool {
	return m.method != "" && m.id != nil
}

// describe names msg in diagnostics.
func (m *message) describe() string {
	switch {
	case m.method != "":
		return m.method
	case m.id != nil:
		return "a response"
	default:
		return "a line that is not one JSON-RPC message"
	}
}

// repliesTo reports whether data is the JSON-RPC response to the request id.
func repliesTo(data []byte, id json.RawMessage) bool {
	var reply struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &reply) != nil || reply.Method != "" || (reply.Result == nil && reply.Error == nil) {
		return false
	}
	return sameID(reply.ID, id)
}

// sameID reports whether a and b are one JSON-RPC ID, however each spells
// it.
func sameID(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	switch x.(type) {
	case string, float64:
		return x == y
	default:
		return false
	}
}

// negotiatedRevision returns the protocol revision of reply when it is the
// result of an initialize request.
func negotiatedRevision(reply []byte) (string, bool) {
	var initialized struct {
		Result *struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if json.Unmarshal(reply, &initialized) != nil || initialized.Result == nil {
		return "", false
	}
	return initialized.Result.ProtocolVersion, true
}

// readMessages calls yield with each JSON-RPC message of the reply resp,
// whose body is JSON or an event stream.
func readMessages(resp *http.Response, yield func([]byte)) error {
	switch mediaType(resp) {
	case jsonType:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(body)) > 0 {
			yield(body)
		}
		return nil
	case eventStreamType:
		return readEvents(resp.Body, yield)
	default:
		return &statusError{status: resp.Status, detail: "the reply is neither JSON nor an event stream"}
	}
}

// readEvents calls yield with the data of each message event of the event
// stream r, until it ends. Comments, such as heartbeats, are skipped.
func readEvents(r io.Reader, yield func([]byte)) error {
	reader := bufio.NewReader(r)
	var data bytes.Buffer
	event := ""
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			// An event that the stream ends within is incomplete.
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			if data.Len() > 0 && (event == "" || event == "message") {
				yield(data.Bytes())
			}
			data.Reset()
			event = ""
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "data":
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.Write(value)
		case "event":
			event = string(value)
		}
	}
}

// refusal returns the error of resp, a reply that refused a request: a
// *replyError when it carries a JSON-RPC error, or a *statusError.
func refusal(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxRefusalSize))
	var reply struct {
		JSONRPC string `json:"jsonrpc"`
		Error   *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &reply) == nil && reply.JSONRPC == "2.0" && reply.Error != nil {
		return &replyError{body: body, message: reply.Error.Message}
	}
	return &statusError{status: resp.Status, detail: strings.TrimSpace(string(body))}
}

// replyError reports a request that the server refused with a JSON-RPC
// error.
type replyError struct {
	// body is the JSON-RPC reply.
	body    []byte
	message string
}

func (e *replyError) Error() string {
	return e.message
}

// statusError reports a request that the server refused without a JSON-RPC
// reply.
type statusError struct {
	status string
	detail string
}

func (e *statusError) Error() string {
	if e.detail == "" {
		return "Dagu answered " + e.status
	}
	return "Dagu answered " + e.status + ": " + e.detail
}

// undeliveredReply returns the JSON-RPC error that the request id gets when
// err keeps it from the server.
func undeliveredReply(id json.RawMessage, err error) any {
	type replyErrorObject struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	return struct {
		JSONRPC string           `json:"jsonrpc"`
		ID      json.RawMessage  `json:"id"`
		Error   replyErrorObject `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
		Error:   replyErrorObject{Code: undeliveredCode, Message: undeliveredMessage(err)},
	}
}

// undeliveredMessage returns the message that tells the client why err kept
// its request from the server.
func undeliveredMessage(err error) string {
	var (
		reply   *replyError
		status  *statusError
		account *desktop.SocketAccountError
		profile *profileError
	)
	switch {
	case errors.As(err, &reply):
		return reply.Error()
	case errors.As(err, &status):
		return status.Error()
	case errors.As(err, &account):
		return account.Error()
	case errors.As(err, &profile):
		return profile.Error()
	default:
		return notRunningMessage
	}
}

func mediaType(resp *http.Response) string {
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return media
}

func succeeded(resp *http.Response) bool {
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
