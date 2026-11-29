// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/mcp"
)

const (
	// toolCallHold bounds a Try it call, with its waits for confirmation
	// answers, from its start (Spec 107 §Constraints).
	toolCallHold = 10 * time.Minute
	// maxToolCalls bounds the Try it calls in flight in this process.
	maxToolCalls = 100
	// maxToolCallArguments bounds a call's arguments as JSON.
	maxToolCallArguments = 256 << 10
	// maxToolCallForm bounds a confirmation request as JSON. Each call
	// reserves it for its forms, one at a time.
	maxToolCallForm = 64 << 10
	// maxHeldToolCallBytes bounds the arguments and forms that the calls in
	// flight hold together.
	maxHeldToolCallBytes = 8 << 20
	// maxToolCallOutput bounds the output that a call returns.
	maxToolCallOutput = 1 << 20
	// toolCallTooLarge is the error kind of an output over
	// maxToolCallOutput, which no mcp.call step reports.
	toolCallTooLarge = "too_large"
)

var (
	errToolCallNotFound = &Error{
		HTTPStatus: http.StatusNotFound,
		Code:       api.ErrorCodeCallNotFound,
		Message:    "The call is not waiting on this server: it ended, its 10 minutes passed, or another server holds it. Call the tool again",
	}
	errToolCallNotStarter = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "Only the user who started the call may answer it",
	}
	errToolCallNotAsking = &Error{
		HTTPStatus: http.StatusConflict,
		Code:       api.ErrorCodeConflict,
		Message:    "The call is not waiting for an answer",
	}
	errTooManyToolCalls = &Error{
		HTTPStatus: http.StatusTooManyRequests,
		Code:       api.ErrorCodeRateLimited,
		Message:    "Too many tool calls are in flight on this server. Answer one, or try again when one ends",
	}
	errToolCallArgumentsTooLarge = &Error{
		HTTPStatus: http.StatusRequestEntityTooLarge,
		Code:       api.ErrorCodePayloadTooLarge,
		Message:    fmt.Sprintf("The arguments are larger than %d KiB", maxToolCallArguments>>10),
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
	if a.connectionTokens == nil {
		return nil, errConnectionsUnavailable
	}
	body := valueOf(request.Body)
	server := valueOf(body.Server)
	if !slices.Contains(mcpServers(conn), server) {
		return nil, badConnectionRequest(fmt.Sprintf("%q is not an MCP service of connection %q", server, conn.Name))
	}
	args, err := json.Marshal(valueOf(body.Arguments))
	if err != nil {
		return nil, badConnectionRequest("arguments must be a JSON object")
	}
	if len(args) > maxToolCallArguments {
		return nil, errToolCallArgumentsTooLarge
	}
	call, err := a.toolCalls.hold(connectUser(ctx), conn.ID, len(args))
	if err != nil {
		return nil, err
	}
	// The entry holds no argument, which may carry what the person typed.
	details := connectionAuditKey(conn)
	details["server"] = server
	details["tool"] = request.Tool
	details["call"] = call.id
	a.logAudit(ctx, audit.CategoryConnection, "connection_tool_call", details)
	tool := mcp.ToolCall{
		Source:     a.connectionTokens,
		Connection: conn,
		Server:     server,
		Tool:       request.Tool,
		Arguments:  valueOf(body.Arguments),
	}
	event, err := a.toolCalls.run(ctx, call, func(ctx context.Context, answer mcpclient.Answer) json.RawMessage {
		tool.Answer = answer
		return tool.Run(ctx)
	})
	if err != nil {
		return nil, err
	}
	return api.CallConnectionTool200JSONResponse(toolCallResponse(call, event)), nil
}

// AnswerConnectionToolCall sends the person's answer to the confirmation
// request of a call that this process holds.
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
		answer.Content = valueOf(body.Content)
	}
	call, err := a.toolCalls.answer(request.Call, connectUser(ctx), conn.ID, answer)
	if err != nil {
		return nil, err
	}
	// The entry holds no form value, which may carry what the person typed.
	details := connectionAuditKey(conn)
	details["call"] = call.id
	details["action"] = answer.Action
	a.logAudit(ctx, audit.CategoryConnection, "connection_tool_call_answer", details)
	event, err := call.wait(ctx)
	if err != nil {
		return nil, err
	}
	return api.AnswerConnectionToolCall200JSONResponse(toolCallResponse(call, event)), nil
}

// toolCalls holds the Try it calls in flight in this process, so that a
// confirmation answer reaches the call that asked for it. Only the process
// that received a call can answer it.
type toolCalls struct {
	mu    sync.Mutex
	calls map[string]*toolCall
	// bytes is what the calls reserve together.
	bytes int
}

// toolCall is one Try it call. Its goroutine runs the call and reports each
// confirmation request, then the output, on events:
//
//	hold -> run --> confirm --answer--> confirm ... --> output, dropped
//	         \______________________________________/
//	          ends toolCallHold after the start, or when a waiter leaves
type toolCall struct {
	id string
	// user started the call, and connection is the ID of its connection.
	user       string
	connection string
	// size is what the call reserves: its arguments and one form.
	size      int
	expiresAt time.Time
	cancel    context.CancelFunc
	events    chan toolCallEvent
	answers   chan *sdk.ElicitResult

	mu sync.Mutex
	// asking reports a confirmation request that awaits its answer.
	asking bool
}

// toolCallEvent is a confirmation request of the server, or the call's
// output once it ends.
type toolCallEvent struct {
	confirm *sdk.ElicitParams
	output  json.RawMessage
}

// hold registers a call by user through the connection whose ID is
// connectionID, with arguments of argBytes as JSON.
func (t *toolCalls) hold(user, connectionID string, argBytes int) (*toolCall, error) {
	size := argBytes + maxToolCallForm
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.calls) >= maxToolCalls || t.bytes+size > maxHeldToolCallBytes {
		return nil, errTooManyToolCalls
	}
	if t.calls == nil {
		t.calls = make(map[string]*toolCall)
	}
	c := &toolCall{
		id:         rand.Text(),
		user:       user,
		connection: connectionID,
		size:       size,
		expiresAt:  time.Now().Add(toolCallHold),
		events:     make(chan toolCallEvent, 1),
		answers:    make(chan *sdk.ElicitResult, 1),
	}
	t.calls[c.id] = c
	t.bytes += size
	return c, nil
}

// run starts c's tool call, which do makes, and returns its first event.
// The call outlives ctx, but not its hold.
func (t *toolCalls) run(ctx context.Context, c *toolCall, do func(context.Context, mcpclient.Answer) json.RawMessage) (toolCallEvent, error) {
	callCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), c.expiresAt)
	c.cancel = cancel
	go func() {
		defer cancel()
		out := do(callCtx, c.ask)
		if len(out) > maxToolCallOutput {
			out = tooLargeOutput(len(out))
		}
		t.drop(c)
		// A waiter that left has nothing to receive the output.
		select {
		case c.events <- toolCallEvent{output: out}:
		default:
		}
	}()
	return c.wait(ctx)
}

func (t *toolCalls) drop(c *toolCall) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.calls, c.id)
	t.bytes -= c.size
}

// tooLargeOutput stands for an output of size bytes, which a call does not
// return.
func tooLargeOutput(size int) json.RawMessage {
	out, _ := json.Marshal(map[string]any{"error": map[string]any{
		"kind": toolCallTooLarge,
		"message": fmt.Sprintf("the output is %d KiB, more than the %d KiB that Try it returns; run the tool in an mcp.call step",
			size>>10, maxToolCallOutput>>10),
	}})
	return out
}

// answer hands answer to the confirmation request that the call named id
// awaits, when user started it through the connection whose ID is
// connectionID.
func (t *toolCalls) answer(id, user, connectionID string, answer *sdk.ElicitResult) (*toolCall, error) {
	t.mu.Lock()
	c := t.calls[id]
	t.mu.Unlock()
	if c == nil || c.connection != connectionID {
		return nil, errToolCallNotFound
	}
	if c.user != user {
		return nil, errToolCallNotStarter
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.asking {
		return nil, errToolCallNotAsking
	}
	c.asking = false
	c.answers <- answer
	return c, nil
}

// ask hands the server's confirmation request to the person, and returns
// their answer. A request over maxToolCallForm, which the call has not
// reserved, is cancelled without asking.
func (c *toolCall) ask(ctx context.Context, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
	if form, err := json.Marshal(req.Params); err != nil || len(form) > maxToolCallForm {
		return &sdk.ElicitResult{Action: "cancel"}, nil
	}
	c.mu.Lock()
	c.asking = true
	c.mu.Unlock()
	select {
	case c.events <- toolCallEvent{confirm: req.Params}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case answer := <-c.answers:
		return answer, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// wait returns the call's next event. A waiter that leaves ends the call,
// since no one would see its next event.
func (c *toolCall) wait(ctx context.Context) (toolCallEvent, error) {
	select {
	case event := <-c.events:
		return event, nil
	case <-ctx.Done():
		c.cancel()
		return toolCallEvent{}, ctx.Err()
	}
}

func toolCallResponse(c *toolCall, event toolCallEvent) api.ConnectionToolCallResponse {
	if event.confirm == nil {
		return api.ConnectionToolCallResponse{
			Status: api.ConnectionToolCallResponseStatusDone,
			Output: ptrOf(jsonObject(event.output)),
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
		Call:         ptrOf(c.id),
		Confirmation: confirmation,
		ExpiresAt:    ptrOf(c.expiresAt),
	}
}
