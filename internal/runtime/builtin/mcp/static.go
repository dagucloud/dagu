// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sync"
	"sync/atomic"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
)

// StaticAccess is one call's access to the server of a static mcp
// connection, with the credential stored when the call opened (Spec 095
// Static Credentials).
type StaticAccess interface {
	// Endpoint returns the server's URL, the only one Transport sends to.
	Endpoint() string
	// Transport returns the transport that adds the stored values to each
	// request.
	Transport() http.RoundTripper
	// Mask returns text with the stored values masked.
	Mask(text string) string
	// Schema returns a form's JSON schema with the stored values masked in
	// its free text, or fails when one is where masking would change it.
	Schema(schema json.RawMessage) (json.RawMessage, error)
	// Result returns JSON of a tool's result with the stored values masked
	// in its strings and keys, or fails when one is in a number or masking
	// would merge two keys.
	Result(raw json.RawMessage) (json.RawMessage, error)
	// Structured is Result of a result decoded from JSON, which fails on
	// any number when a stored value could be written as one.
	Structured(v any) (json.RawMessage, error)
	// Rejected reports that the server answered 401 to the values. It
	// fails with broker.ErrStaticReplaced once they were replaced.
	Rejected(ctx context.Context) error
}

// Fixed texts of a static call's failures, which hold nothing the server
// sent.
const (
	staticFormUnsafe = "the server asked to confirm the action with a form that holds a stored value of the connection " +
		"where removing it would change the form, so the form was cancelled without being shown"
	staticResultUnsafe = "the tool's result holds a stored value of the connection where removing it would change the result, " +
		"so it is not shown"
	staticRateLimited = "server responded with HTTP 429 Too Many Requests"
)

// staticCall is what a static mcp connection adds to a call: its access,
// whether the server sent a form that could not be shown safely, and the
// report of a 401.
type staticCall struct {
	name   string
	access StaticAccess
	obs    *observingTransport
	// maxForm bounds a form as the server sent it; 0 sets no bound.
	maxForm int
	// largeForm records that the server sent a form over maxForm.
	largeForm atomic.Bool
	unsafe    atomic.Bool

	rejectOnce sync.Once
	// rejectErr is what the report of the first 401 returned.
	rejectErr error
	rejected  atomic.Bool
	// opened is set once the session opened, and rejectedOpening records
	// that the first 401 came before.
	opened          atomic.Bool
	rejectedOpening bool
	// rejectCtx, when set, bounds the report of a 401; otherwise the
	// report outlives the request.
	rejectCtx context.Context
}

// connectStatic opens the call's access to the server of its static
// connection, before any request is sent.
func (c *caller) connectStatic(ctx context.Context, obs *observingTransport) (*staticCall, *callError) {
	name := c.cfg.Connection
	access, err := c.static(ctx)
	if err != nil {
		return nil, authError(name, err)
	}
	return &staticCall{name: name, access: access, obs: obs, maxForm: c.maxForm}, nil
}

// transport returns the access's transport, which reports a 401 that the
// server answers to any request of the session, its close included, and
// reads each event stream for a form over maxForm as sent.
func (sc *staticCall) transport() http.RoundTripper {
	return reportingTransport{base: sc.access.Transport(), sc: sc}
}

type reportingTransport struct {
	base http.RoundTripper
	sc   *staticCall
}

func (t reportingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		t.sc.reject(req.Context())
	}
	if mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); t.sc.maxForm > 0 && err == nil && mediaType == "text/event-stream" {
		resp.Body = &formWatch{ReadCloser: resp.Body, sc: t.sc}
	}
	return resp, nil
}

// formWatch reads the events of a stream as go-sdk reads them, and records
// a form whose params are over maxForm as sent in an event that go-sdk
// passes on as a message. Each event is checked by the read that ends it,
// before go-sdk can pass the form to an answer.
type formWatch struct {
	io.ReadCloser
	sc   *staticCall
	line []byte
	name string
	data []byte
}

func (w *formWatch) Read(p []byte) (int, error) {
	n, err := w.ReadCloser.Read(p)
	for _, b := range p[:n] {
		if b == '\n' {
			w.endLine()
		} else {
			w.line = append(w.line, b)
		}
	}
	if err != nil {
		w.endLine()
		w.endLine()
	}
	return n, err
}

// endLine adds the line read to its event, and checks the event at the
// blank line that ends it. An event named other than message, which
// go-sdk skips, is not checked.
func (w *formWatch) endLine() {
	line := bytes.TrimRight(w.line, "\r")
	w.line = w.line[:0]
	if len(line) > 0 {
		key, value, _ := bytes.Cut(line, []byte(":"))
		switch string(key) {
		case "event":
			w.name = string(bytes.TrimSpace(value))
		case "data":
			if len(w.data) > 0 {
				w.data = append(w.data, '\n')
			}
			w.data = append(w.data, bytes.TrimSpace(value)...)
		}
		return
	}
	var msg struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if (w.name == "" || w.name == "message") && json.Unmarshal(w.data, &msg) == nil &&
		msg.Method == "elicitation/create" && len(msg.Params) > w.sc.maxForm {
		w.sc.largeForm.Store(true)
	}
	w.name, w.data = "", w.data[:0]
}

// reject reports the values rejected, once per call. A static credential
// is never retried.
func (sc *staticCall) reject(ctx context.Context) {
	sc.rejectOnce.Do(func() {
		sc.rejectedOpening = !sc.opened.Load()
		if sc.rejectCtx != nil {
			ctx = sc.rejectCtx
		} else {
			ctx = context.WithoutCancel(ctx)
		}
		sc.rejectErr = sc.access.Rejected(ctx)
		sc.rejected.Store(true)
	})
}

// scrubbed returns answer, given each form with the stored values masked
// in its message and schema. A form over maxForm, one that comes once the
// responses passed their bound, and one whose schema holds a value where
// masking would change it, are cancelled without reaching answer. After a
// form over maxForm as sent, so is every later one, since go-sdk does not
// tell which event a form came in. After an unsafe form, so is every
// later one, since the call then ends with the fixed error of finish.
func (sc *staticCall) scrubbed(answer mcpclient.Answer) mcpclient.Answer {
	cancel := &sdk.ElicitResult{Action: "cancel"}
	return func(ctx context.Context, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		if sc.unsafe.Load() || sc.largeForm.Load() || sc.obs.overLimit() {
			return cancel, nil
		}
		if form, err := json.Marshal(req.Params); err != nil || (sc.maxForm > 0 && len(form) > sc.maxForm) {
			return cancel, nil
		}
		params := *req.Params
		params.Meta = nil
		params.Message = sc.access.Mask(params.Message)
		params.URL = sc.access.Mask(params.URL)
		if params.RequestedSchema != nil {
			schema, err := json.Marshal(params.RequestedSchema)
			if err == nil {
				schema, err = sc.access.Schema(schema)
			}
			if err != nil {
				sc.unsafe.Store(true)
				return cancel, nil
			}
			params.RequestedSchema = json.RawMessage(schema)
		}
		return answer(ctx, &sdk.ElicitRequest{Session: req.Session, Params: &params})
	}
}

// finish returns the call's result with the stored values removed, or its
// error, whose text is fixed or has the values masked. err is the call's
// error, if any.
func (sc *staticCall) finish(ctx context.Context, res *sdk.CallToolResult, err error) (*sdk.CallToolResult, *callError) {
	switch {
	case sc.obs.overLimit():
		return nil, &callError{kind: kindTooLarge, message: fmt.Sprintf("the server's responses are larger than %d KiB", sc.obs.limit>>10)}
	case sc.unsafe.Load():
		return nil, &callError{kind: kindConfirmationRequired, message: staticFormUnsafe, connection: sc.name}
	case err == nil:
		return sc.scrubResult(res)
	case sc.rejected.Load():
		return nil, sc.rejection()
	}
	cerr := classify(ctx, err, sc.obs, nil, nil)
	if cerr.kind != kindRateLimited {
		cerr.message = sc.access.Mask(cerr.message)
		return nil, cerr
	}
	// The server's message is left out, so no cut can leave part of a
	// value in it.
	cerr.message = staticRateLimited
	if retryAfter := cerr.retryAfter; sc.access.Mask(retryAfter) != retryAfter {
		cerr.retryAfter = ""
	} else if retryAfter != "" {
		cerr.message += "; retry after " + retryAfter
	}
	return nil, cerr
}

// rejection returns the error of a call whose server answered 401.
func (sc *staticCall) rejection() *callError {
	if errors.Is(sc.rejectErr, broker.ErrStaticReplaced) {
		return &callError{
			kind:       kindAuth,
			message:    fmt.Sprintf("connection %q was rotated, removed, or replaced during the call; call the tool again", sc.name),
			connection: sc.name,
		}
	}
	msg := fmt.Sprintf("connection %q: the server rejected the credential (401); rotate the credentials", sc.name)
	if sc.rejectErr != nil {
		msg += fmt.Sprintf(" (the status was not recorded: %v)", sc.rejectErr)
	}
	return &callError{kind: kindAuth, message: msg, connection: sc.name, detail: detailReconnectRequired}
}

// scrubResult returns res with the stored values removed, before any
// output is built from it: the text of each text item masked, each other
// item replaced by a line that names its type, and its structuredContent
// masked. A sole text item of JSON, which the output also holds as JSON,
// is scrubbed as JSON. Every other field, _meta included, is dropped.
func (sc *staticCall) scrubResult(res *sdk.CallToolResult) (*sdk.CallToolResult, *callError) {
	unsafe := &callError{kind: kindProtocol, message: staticResultUnsafe}
	if raw := textJSON(res); raw != nil && len(res.Content) == 1 {
		scrubbed, err := sc.access.Result(raw)
		if err != nil {
			return nil, unsafe
		}
		return &sdk.CallToolResult{IsError: res.IsError, Content: []sdk.Content{&sdk.TextContent{Text: string(scrubbed)}}}, nil
	}
	out := &sdk.CallToolResult{IsError: res.IsError}
	for _, item := range res.Content {
		var text string
		if t, ok := item.(*sdk.TextContent); ok {
			text = sc.access.Mask(t.Text)
		} else {
			text = fmt.Sprintf("[%s content omitted]", contentType(item))
		}
		out.Content = append(out.Content, &sdk.TextContent{Text: text})
	}
	if res.StructuredContent != nil {
		raw, err := sc.access.Structured(res.StructuredContent)
		if err != nil {
			return nil, unsafe
		}
		out.StructuredContent = json.RawMessage(raw)
	}
	return out, nil
}

// contentType returns the MCP type of item, which go-sdk sets from its Go
// type, not from what the server sent.
func contentType(item sdk.Content) string {
	data, _ := json.Marshal(item)
	var typed struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(data, &typed)
	return typed.Type
}
