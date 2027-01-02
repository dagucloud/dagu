// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/dagucloud/dagu/v3/internal/a2apub"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/go-chi/chi/v5"
)

// MaxBodyBytes bounds a JSON-RPC request body.
const MaxBodyBytes = 1 << 20

// writeSlack is how long past the wait limit a blocking response may take to
// be written.
const writeSlack = 15 * time.Second

// taskLookupAge is how old a DAG listing may be for a request about an existing task, which clients poll.
const taskLookupAge = 30 * time.Second

// bodyReadTimeout bounds how long a client may take to send a request body.
const bodyReadTimeout = 30 * time.Second

// Server serves the endpoints of the published agents. The caller
// authenticates each request first and puts the subject in its context. A
// route names the agent with the URL parameter id, and its namespace with
// namespace, or no namespace for the default one.
type Server struct {
	Namespaces Namespaces
	// AgentURL returns the absolute JSON-RPC URL of an agent of a namespace.
	AgentURL func(namespace, id string) string
	MaxWait  time.Duration

	mu sync.Mutex
	// reported holds the problems already logged, by publishing folder.
	reported map[string]map[string]struct{}
}

// entry finds the agent of the request and its namespace, or answers 404.
func (s *Server) entry(w http.ResponseWriter, r *http.Request) (Namespace, a2apub.Entry, bool) {
	namespace, err := s.Namespaces.Get(r.Context(), chi.URLParam(r, "namespace"))
	switch {
	case errors.Is(err, ErrAgentNotFound):
		http.NotFound(w, r)
		return Namespace{}, a2apub.Entry{}, false
	case err != nil:
		logger.Warn(r.Context(), "Failed to open the A2A agents of a namespace", tag.Error(err))
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return Namespace{}, a2apub.Entry{}, false
	}
	entry, err := namespace.Registry.Get(r.Context(), chi.URLParam(r, "id"))
	switch {
	case err == nil:
		return namespace, entry, true
	case errors.Is(err, a2apub.ErrNotFound), errors.Is(err, a2apub.ErrInvalid):
		http.NotFound(w, r)
	default:
		logger.Error(r.Context(), "Failed to read A2A publishing files", tag.Error(err))
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
	return Namespace{}, a2apub.Entry{}, false
}

// Card serves the Agent Card. A retired agent, or one the caller may not run,
// has none.
func (s *Server) Card(w http.ResponseWriter, r *http.Request) {
	namespace, entry, ok := s.entry(w, r)
	if !ok {
		return
	}
	if entry.Retired || !namespace.Backend.MayRun(r.Context(), entry) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	if err := json.NewEncoder(w).Encode(BuildCard(entry, s.AgentURL(namespace.Name, entry.ID), s.MaxWait)); err != nil {
		logger.Warn(r.Context(), "Failed to write A2A Agent Card", tag.Error(err))
	}
}

// Message serves the JSON-RPC endpoint. A message to an agent the caller may
// not run answers 404, as if the agent did not exist.
func (s *Server) Message(w http.ResponseWriter, r *http.Request) {
	body, err := readMessageBody(w, r, bodyReadTimeout)
	// Only a single valid request about a task is answered to a caller who may
	// not run the agent; any other body, a batch or a malformed one included,
	// is answered as if the agent did not exist.
	var call rpcRequest
	valid := err == nil && json.Unmarshal(body, &call) == nil && call.valid()
	known := valid && taskMethods[call.Method]
	if known {
		r = r.WithContext(persis.WithRecentDAGLookups(r.Context(), taskLookupAge))
	}
	namespace, entry, ok := s.entry(w, r)
	if !ok {
		return
	}
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			// A caller who may not run the agent learns nothing of it, not even
			// from the size limit.
			if !namespace.Backend.MayRun(r.Context(), entry) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "cannot read request body", http.StatusBadRequest)
		return
	}
	if !known && !namespace.Backend.MayRun(r.Context(), entry) {
		http.NotFound(w, r)
		return
	}
	// The SDK decodes params before the handler sees them, and answers params
	// it cannot decode, such as a part with no content or absent params, with
	// a parse error. These requests are answered here instead.
	if valid {
		omitted := len(call.Params) == 0
		switch {
		case call.Method == "SendMessage" || call.Method == "SendStreamingMessage":
			var req a2a.SendMessageRequest
			if err := json.Unmarshal(call.Params, &req); err != nil {
				writeRPCError(r, w, call.ID, invalidParamsCode, invalid("%v", err))
				return
			}
		case omitted && taskMethods[call.Method]:
			writeRPCError(r, w, call.ID, invalidParamsCode, invalid("id is required"))
			return
		case call.Method == "GetExtendedAgentCard" || omitted && unsupportedMethods[call.Method]:
			writeRPCError(r, w, call.ID, unsupportedCode, unsupported(call.Method))
			return
		}
	}
	// The wait limit, not the server's write timeout, bounds a blocking call.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.MaxWait + writeSlack))
	r.Body = io.NopCloser(bytes.NewReader(body))
	a2asrv.NewJSONRPCHandler(NewHandler(entry, namespace.Backend, s.MaxWait)).ServeHTTP(w, r)
}

// readMessageBody reads one request body within timeout. The body is read
// before the agent lookup so a task poll can use a recent DAG listing; the
// deadline keeps a slow body from holding that lookup and its request open.
func readMessageBody(w http.ResponseWriter, r *http.Request, timeout time.Duration) ([]byte, error) {
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(timeout))
	defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	return io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
}

// taskMethods are the A2A methods about an existing task. The access rules of
// the task, not permission to run the agent, decide their answer.
var taskMethods = map[string]bool{"GetTask": true, "SubscribeToTask": true, "CancelTask": true}

// unsupportedMethods are the A2A methods every agent answers with
// UnsupportedOperationError.
var unsupportedMethods = map[string]bool{
	"ListTasks": true, "GetExtendedAgentCard": true,
	"CreateTaskPushNotificationConfig": true, "GetTaskPushNotificationConfig": true,
	"ListTaskPushNotificationConfigs": true, "DeleteTaskPushNotificationConfig": true,
}

// JSON-RPC codes of the errors answered before the SDK.
const (
	invalidParamsCode = -32602
	unsupportedCode   = -32004
)

// rpcRequest is the JSON-RPC 2.0 envelope of a request.
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// valid reports whether the envelope is a JSON-RPC 2.0 request: version
// 2.0, an id that is a string, a number, or null, and params that are absent
// or an object. A body without an id is a notification, which is not taken.
func (c rpcRequest) valid() bool {
	var id any
	if c.JSONRPC != "2.0" || len(c.ID) == 0 || json.Unmarshal(c.ID, &id) != nil {
		return false
	}
	switch id.(type) {
	case nil, string, float64:
	default:
		return false
	}
	return len(c.Params) == 0 || c.Params[0] == '{'
}

// writeRPCError answers the request id with a JSON-RPC error.
func writeRPCError(r *http.Request, w http.ResponseWriter, id json.RawMessage, code int, cause error) {
	type rpcError struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	answer := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   rpcError        `json:"error"`
	}{"2.0", id, rpcError{code, cause.Error()}}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		logger.Warn(r.Context(), "Failed to write A2A error", tag.Error(err))
	}
}
