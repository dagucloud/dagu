// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/mcp"
)

const (
	// toolCallHold bounds a Try it call, with its waits for confirmation
	// answers, from its start (Spec 107 §Constraints).
	toolCallHold = 10 * time.Minute
	// toolCallWait bounds how long one request waits for the call's output
	// or next form, within the server's 60-second write deadline.
	toolCallWait = 50 * time.Second
	// maxToolCalls and maxToolCallsPerUser bound the Try it calls in
	// flight in this process. With the bounds below, a held call keeps at
	// most its arguments and one form as JSON, and a call reading its
	// responses peaks at about 8 MiB (BenchmarkToolCallMemory).
	maxToolCalls        = 8
	maxToolCallsPerUser = 4
	// maxToolCallArguments bounds a call's arguments as JSON.
	maxToolCallArguments = 64 << 10
	// maxToolCallForm bounds a confirmation request, and the content of
	// its answer, as JSON.
	maxToolCallForm = 64 << 10
	// maxToolCallOutput bounds the output that a call returns.
	maxToolCallOutput = 128 << 10
	// maxToolCallResponses bounds the bytes a call reads from the MCP
	// server: its output and a form.
	maxToolCallResponses = maxToolCallOutput + maxToolCallForm
	// toolCallTooLarge is the error kind of an output over
	// maxToolCallOutput, as of responses over maxToolCallResponses.
	toolCallTooLarge = "too_large"
)

var (
	errToolCallNotFound = &Error{
		HTTPStatus: http.StatusNotFound,
		Code:       api.ErrorCodeCallNotFound,
		Message:    "No form of a call on this server has this ID: it was answered, the call ended or passed its 10 minutes, or another server holds it. Call the tool again",
	}
	errToolCallNotStarter = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "Only the user who started the call may answer it",
	}
	errTooManyToolCalls = &Error{
		HTTPStatus: http.StatusTooManyRequests,
		Code:       api.ErrorCodeRateLimited,
		Message:    "Too many tool calls are in flight on this server. Answer one, or try again when one ends",
	}
	errTooManyUserToolCalls = &Error{
		HTTPStatus: http.StatusTooManyRequests,
		Code:       api.ErrorCodeRateLimited,
		Message:    fmt.Sprintf("You have %d tool calls in flight. Answer one, or try again when one ends", maxToolCallsPerUser),
	}
)

// CallConnectionTool calls an MCP tool of a connection for a person, and
// returns its output, or the server's confirmation form while the call
// waits for the person's answer.
func (a *API) CallConnectionTool(ctx context.Context, request api.CallConnectionToolRequestObject) (api.CallConnectionToolResponseObject, error) {
	conn, err := a.getConnection(ctx, request.Name, request.Params.Workspace, auth.Role.CanWrite)
	if err != nil {
		return nil, err
	}
	// Nothing a static connection's server returns is shown before the MCP
	// gateway, so the call is refused before any request.
	if conn.Grant == connection.GrantStatic {
		return nil, badConnectionRequest(toolcatalog.ErrStaticTools.Error())
	}
	body := valueOf(request.Body)
	server := valueOf(body.Server)
	if !slices.Contains(mcpServers(conn), server) {
		return nil, badConnectionRequest(fmt.Sprintf("%q is not an MCP service of connection %q", server, conn.Name))
	}
	args, err := jsonObjectText(body.Arguments, "arguments", maxToolCallArguments)
	if err != nil {
		return nil, err
	}
	call, err := a.toolCalls.hold(connectUser(ctx), conn.ID)
	if err != nil {
		return nil, err
	}
	// The entry holds no argument, which may carry what the person typed.
	details := connectionAuditKey(conn)
	details["server"] = server
	details["tool"] = request.Tool
	a.logAudit(ctx, audit.CategoryConnection, "connection_tool_call", details)
	tool := mcp.ToolCall{
		Source:           a.connectEngine.Tokens(),
		Connection:       conn,
		Server:           server,
		Tool:             request.Tool,
		Arguments:        args,
		MaxResponseBytes: maxToolCallResponses,
	}
	event, err := a.toolCalls.run(ctx, call, func(ctx context.Context, answer mcpclient.Answer) (json.RawMessage, <-chan struct{}) {
		tool.Answer = answer
		return tool.Run(ctx)
	})
	if err != nil {
		return nil, err
	}
	return api.CallConnectionTool200JSONResponse(toolCallResponse(call, event)), nil
}

// AnswerConnectionToolCall sends the person's answer to the form that the
// ID names, of a call that this process holds.
func (a *API) AnswerConnectionToolCall(ctx context.Context, request api.AnswerConnectionToolCallRequestObject) (api.AnswerConnectionToolCallResponseObject, error) {
	conn, err := a.getConnection(ctx, request.Name, request.Params.Workspace, auth.Role.CanWrite)
	if err != nil {
		return nil, err
	}
	body := request.Body
	if body == nil || !body.Action.Valid() {
		return nil, badConnectionRequest("action must be accept, decline, or cancel")
	}
	answer := &sdk.ElicitResult{Action: string(body.Action)}
	if body.Action == api.ConnectionToolCallAnswerActionAccept {
		content, err := jsonValues(body.Content, "content", maxToolCallForm)
		if err != nil {
			return nil, err
		}
		answer.Content = formValues(content)
	}
	call, err := a.toolCalls.answer(request.Call, connectUser(ctx), conn.ID, answer)
	if err != nil {
		return nil, err
	}
	// The entry holds no form value, which may carry what the person typed.
	details := connectionAuditKey(conn)
	details["action"] = answer.Action
	a.logAudit(ctx, audit.CategoryConnection, "connection_tool_call_answer", details)
	event, err := a.toolCalls.wait(ctx, call)
	if err != nil {
		return nil, err
	}
	return api.AnswerConnectionToolCall200JSONResponse(toolCallResponse(call, event)), nil
}

// CancelToolCalls ends every Try it call in flight, so that their requests
// return before the server shuts down.
func (a *API) CancelToolCalls() {
	a.toolCalls.cancelAll()
}

// jsonObjectText returns raw when it is one JSON object of at most limit
// bytes, kept as written, so that a held call keeps no decoded copy. An
// absent object is nil.
func jsonObjectText(raw *json.RawMessage, field string, limit int) (json.RawMessage, error) {
	if raw == nil || string(*raw) == "null" {
		return nil, nil
	}
	if len(*raw) > limit {
		return nil, tooLargeField(field, limit)
	}
	text := bytes.TrimSpace(*raw)
	if len(text) == 0 || text[0] != '{' || !json.Valid(text) {
		return nil, badConnectionRequest(field + " must be a JSON object")
	}
	return text, nil
}

func tooLargeField(field string, limit int) error {
	return &Error{
		HTTPStatus: http.StatusRequestEntityTooLarge,
		Code:       api.ErrorCodePayloadTooLarge,
		Message:    fmt.Sprintf("%s is larger than %d KiB", field, limit>>10),
	}
}

// jsonValues decodes raw, a JSON object of at most limit bytes, keeping
// its numbers as written. An absent object has no values.
func jsonValues(raw *json.RawMessage, field string, limit int) (map[string]any, error) {
	if raw == nil || string(*raw) == "null" {
		return map[string]any{}, nil
	}
	if len(*raw) > limit {
		return nil, tooLargeField(field, limit)
	}
	dec := json.NewDecoder(bytes.NewReader(*raw))
	dec.UseNumber()
	var values map[string]any
	if err := dec.Decode(&values); err != nil || values == nil || !errors.Is(dec.Decode(&struct{}{}), io.EOF) {
		return nil, badConnectionRequest(field + " must be a JSON object")
	}
	return values, nil
}

// formValues turns the numbers of a form's flat values into Go numbers,
// which go-sdk checks against the form's schema: an int64 when one holds
// the number exactly, else a float64.
func formValues(values map[string]any) map[string]any {
	for key, v := range values {
		n, ok := v.(json.Number)
		if !ok {
			continue
		}
		if i, err := n.Int64(); err == nil {
			values[key] = i
		} else if f, err := n.Float64(); err == nil {
			values[key] = f
		}
	}
	return values
}

// toolCalls holds the Try it calls in flight in this process, so that a
// confirmation answer reaches the form it answers. Only the process that
// received a call can answer it.
type toolCalls struct {
	mu sync.Mutex
	// calls is keyed by each call's current ID: that of the form it
	// shows, or one no one has seen.
	calls map[string]*toolCall
}

// toolCall is one Try it call. Its goroutine runs the call and reports
// each confirmation request, then the output, on events. Each form gets a
// new ID, and its answer or end gives the call another, so an answer
// reaches only the form that the person was shown:
//
//	hold -> run --> form (new ID) --answer--> form (new ID) ... --> output
//	         \____________________________________________________/
//	          ends toolCallHold after the start, when a waiter leaves,
//	          or when a request waits toolCallWait
type toolCall struct {
	// user started the call, and connection is the ID of its connection.
	user       string
	connection string
	expiresAt  time.Time
	events     chan toolCallEvent
	// slot admits one form at a time, since go-sdk handles a server's
	// requests concurrently.
	slot chan struct{}

	// id, form, and cancel are guarded by toolCalls.mu. form is the form
	// that awaits its answer, or nil.
	id     string
	form   *toolCallForm
	cancel context.CancelFunc
}

// toolCallForm is a form shown to the person, which takes one answer.
type toolCallForm struct {
	answer chan *sdk.ElicitResult
}

// toolCallEvent is a confirmation request of the server with the ID that
// answers it, or the call's output once it ends.
type toolCallEvent struct {
	id      string
	confirm *sdk.ElicitParams
	output  json.RawMessage
}

// hold registers a call by user through the connection whose ID is
// connectionID.
func (t *toolCalls) hold(user, connectionID string) (*toolCall, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.calls) >= maxToolCalls {
		return nil, errTooManyToolCalls
	}
	mine := 0
	for _, c := range t.calls {
		if c.user == user {
			mine++
		}
	}
	if mine >= maxToolCallsPerUser {
		return nil, errTooManyUserToolCalls
	}
	if t.calls == nil {
		t.calls = make(map[string]*toolCall)
	}
	c := &toolCall{
		id:         rand.Text(),
		user:       user,
		connection: connectionID,
		expiresAt:  time.Now().Add(toolCallHold),
		events:     make(chan toolCallEvent, 1),
		slot:       make(chan struct{}, 1),
	}
	t.calls[c.id] = c
	return c, nil
}

// run starts c's tool call, which do makes, and returns its first event.
// The call outlives ctx, but not its hold. do returns the output and a
// channel closed once the call's session has closed. A call whose session
// still closes keeps its place in the limits until the close ends, though
// its output goes out at once.
func (t *toolCalls) run(ctx context.Context, c *toolCall, do func(context.Context, mcpclient.Answer) (json.RawMessage, <-chan struct{})) (toolCallEvent, error) {
	callCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), c.expiresAt)
	t.mu.Lock()
	c.cancel = cancel
	t.mu.Unlock()
	go func() {
		defer cancel()
		out, closed := do(callCtx, func(ctx context.Context, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
			return t.ask(ctx, c, req)
		})
		if len(out) > maxToolCallOutput {
			out = errorOutput(toolCallTooLarge, fmt.Sprintf("the output is %d KiB, more than the %d KiB that Try it returns; run the tool in an mcp.call step",
				len(out)>>10, maxToolCallOutput>>10))
		}
		select {
		case <-closed:
			t.drop(c)
			c.deliver(out)
		default:
			c.deliver(out)
			<-closed
			t.drop(c)
		}
	}()
	return t.wait(ctx, c)
}

// ask shows the server's confirmation request to the person, under a new
// ID, and returns their answer. A form in url mode, which Dagu does not
// advertise, or over maxToolCallForm, is cancelled without being shown.
func (t *toolCalls) ask(ctx context.Context, c *toolCall, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
	cancelled := &sdk.ElicitResult{Action: "cancel"}
	if req.Params.Mode != "" && req.Params.Mode != "form" {
		return cancelled, nil
	}
	if form, err := json.Marshal(req.Params); err != nil || len(form) > maxToolCallForm {
		return cancelled, nil
	}
	select {
	case c.slot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.slot }()
	form := &toolCallForm{answer: make(chan *sdk.ElicitResult, 1)}
	t.mu.Lock()
	t.rekey(c)
	c.form = form
	id := c.id
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if c.form == form {
			c.form = nil
			t.rekey(c)
		}
	}()
	select {
	case c.events <- toolCallEvent{id: id, confirm: req.Params}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case answer := <-form.answer:
		return answer, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// answer hands answer to the form whose ID is id, when user started its
// call through the connection whose ID is connectionID.
func (t *toolCalls) answer(id, user, connectionID string, answer *sdk.ElicitResult) (*toolCall, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.calls[id]
	if c == nil || c.connection != connectionID || c.form == nil {
		return nil, errToolCallNotFound
	}
	if c.user != user {
		return nil, errToolCallNotStarter
	}
	c.form.answer <- answer
	c.form = nil
	t.rekey(c)
	return c, nil
}

// wait returns the call's next event. A waiter that leaves, or that waits
// toolCallWait, ends the call, since no one would see its next event.
func (t *toolCalls) wait(ctx context.Context, c *toolCall) (toolCallEvent, error) {
	timer := time.NewTimer(toolCallWait)
	defer timer.Stop()
	select {
	case event := <-c.events:
		return event, nil
	case <-ctx.Done():
		t.cancelCall(c)
		return toolCallEvent{}, ctx.Err()
	case <-timer.C:
		t.cancelCall(c)
		return toolCallEvent{output: errorOutput("timeout", fmt.Sprintf(
			"the tool sent no output or form within %d seconds, the longest a Try it request waits; run it in an mcp.call step",
			int(toolCallWait.Seconds())))}, nil
	}
}

// rekey gives c a new ID, which no one has seen, while it is held.
func (t *toolCalls) rekey(c *toolCall) {
	if t.calls[c.id] != c {
		return
	}
	delete(t.calls, c.id)
	c.id = rand.Text()
	t.calls[c.id] = c
}

func (t *toolCalls) drop(c *toolCall) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.calls[c.id] == c {
		delete(t.calls, c.id)
	}
}

// deliver hands out to the call's waiter. A waiter that left has nothing to
// receive it.
func (c *toolCall) deliver(out json.RawMessage) {
	select {
	case c.events <- toolCallEvent{output: out}:
	default:
	}
}

func (t *toolCalls) cancelCall(c *toolCall) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c.cancel()
}

func (t *toolCalls) cancelAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.calls {
		if c.cancel != nil {
			c.cancel()
		}
	}
}

// errorOutput is an output whose error has kind and message, as an
// mcp.call step writes one.
func errorOutput(kind, message string) json.RawMessage {
	out, _ := json.Marshal(map[string]any{"error": map[string]any{"kind": kind, "message": message}})
	return out
}

func toolCallResponse(c *toolCall, event toolCallEvent) api.ConnectionToolCallResponse {
	if event.confirm == nil {
		return api.ConnectionToolCallResponse{
			Status: api.ConnectionToolCallResponseStatusDone,
			// The output goes out as the call wrote it, with no decoded copy.
			Output: &event.output,
		}
	}
	confirmation := &api.ConnectionToolConfirmation{Message: event.confirm.Message}
	if schema, err := json.Marshal(event.confirm.RequestedSchema); err == nil {
		if fields := jsonObject(schema); len(fields) > 0 {
			confirmation.RequestedSchema = &fields
		}
	}
	return api.ConnectionToolCallResponse{
		Status:       api.ConnectionToolCallResponseStatusConfirm,
		Call:         ptrOf(event.id),
		Confirmation: confirmation,
		ExpiresAt:    ptrOf(c.expiresAt),
	}
}
