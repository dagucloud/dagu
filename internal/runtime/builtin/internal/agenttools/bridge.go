// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"syscall"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The tool bridge of Spec 091 gives the tools of the effective catalog of an
// agent.run step to its CLI agent. It is an MCP server over the streamable
// HTTP transport that exists for one attempt.

const (
	// BridgePath is the path of the MCP endpoint.
	BridgePath = loopbackPath

	// defaultMaxToolCalls is the number of calls that one attempt can make
	// when the step sets no max_tool_calls.
	defaultMaxToolCalls = 100
	// maxBridgeRequestBytes bounds the body of one request of the CLI.
	maxBridgeRequestBytes = 1 << 20
)

// emptyOutputs is the result of a call whose child run succeeded and
// published no output.
const emptyOutputs = "{}"

// BridgeOptions configures the bridge of one attempt.
type BridgeOptions struct {
	// Registry is the effective catalog. It must offer at least one tool.
	Registry *ToolRegistry
	// ResultMaxBytes cuts one result. Zero means no limit.
	ResultMaxBytes int
	// MaxToolCalls is the number of calls that the attempt can make. Zero
	// means the default of 100.
	MaxToolCalls int
	// Secrets are the values that a result and the arguments of a call must
	// not hold, such as the secrets of the run and the secrets of the relay
	// and of the MCP gateway of the attempt. The bridge adds its own secret
	// and the tokens of the step's identities.
	Secrets []string
	// DAGRunID and Step name what the secret is bound to, for the log.
	DAGRunID string
	Step     string
	// Calls records each call that the bridge admits, or is nil.
	Calls *CallLog
	// CLIInputs are the inputs that the CLI adds to each tool, which the
	// bridge drops from each call.
	CLIInputs []string
}

// Bridge serves the catalog of one attempt as an MCP server on the loopback
// address. It refuses every request that does not carry the secret of the
// attempt.
type Bridge struct {
	*loopbackServer

	executor *ToolExecutor
	names    []string
	known    map[string]struct{}
	masker   *masking.Masker
	maxCalls int
	// cliInputs are the inputs that a call drops.
	cliInputs []string

	ctx    context.Context
	cancel context.CancelFunc

	server *mcpsdk.Server

	// calls tracks the open calls, so that Close returns after their end.
	calls sync.WaitGroup

	// mu guards the admission of a call and its turn. No call is admitted
	// once the server is closed.
	mu sync.Mutex
	// turn signals that serving or closed changed.
	turn *sync.Cond
	// attempted counts the admitted calls. Each call has its number as its
	// place in the queue, and serving is the number of the call that runs.
	attempted, serving int
	// subRuns records the child run of each call, in the order of the calls.
	subRuns []ir.SubDAGRun
	// log records each admitted call, in its order.
	log *CallLog

	closeOnce sync.Once
	closeErr  error
}

// StartBridge starts the bridge on a random free port of 127.0.0.1 with a new
// secret. ctx is the context of the step: a child run of a tool starts under
// it, in a work directory of its own, and ends when the bridge closes.
func StartBridge(ctx context.Context, opts BridgeOptions) (*Bridge, error) {
	if !opts.Registry.HasTools() {
		return nil, errors.New("the tool bridge needs a catalog with at least one tool")
	}
	// A child run gets no work directory of the step: the agent can change
	// that directory while the child run runs. It runs the definition that
	// the catalog checked.
	executor := NewToolExecutor(opts.Registry, "")
	executor.SetResultLimit(opts.ResultMaxBytes)
	executor.PinDefinitions()
	executor.ConfirmRecords()
	maxCalls := opts.MaxToolCalls
	if maxCalls <= 0 {
		maxCalls = defaultMaxToolCalls
	}

	srv, listener, err := listenLoopback("the tool bridge")
	if err != nil {
		return nil, err
	}
	b := &Bridge{
		loopbackServer: srv,
		executor:       executor,
		names:          opts.Registry.names(),
		known:          make(map[string]struct{}),
		masker:         masking.NewValueMasker(append(append([]string(nil), opts.Secrets...), srv.secret)),
		maxCalls:       maxCalls,
		cliInputs:      opts.CLIInputs,
		serving:        1,
		log:            opts.Calls,
	}
	runtime.GetEnv(ctx).Identity.MaskTokens(b.masker)
	b.turn = sync.NewCond(&b.mu)
	b.server = mcpsdk.NewServer(&mcpsdk.Implementation{Name: agentcli.BridgeServer, Version: "v1"}, nil)
	b.server.AddReceivingMiddleware(b.routeCalls)
	for _, tool := range opts.Registry.ToLLMTools() {
		b.server.AddTool(&mcpsdk.Tool{
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			InputSchema: tool.Function.Parameters,
		}, b.handleCall)
		b.known[tool.Function.Name] = struct{}{}
	}

	b.ctx, b.cancel = context.WithCancel(ctx)

	// A stateless server keeps no session, so a request holds nothing of the
	// bridge after its response.
	mcpHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return b.server },
		&mcpsdk.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: maxBridgeRequestBytes})
	b.serve(b.ctx, listener, b.authenticate(mcpHandler), "the tool bridge")

	// The line names what the secret is bound to, and never the secret.
	logger.Info(ctx, "Tool bridge started",
		slog.String("address", listener.Addr().String()),
		slog.String("dag_run_id", opts.DAGRunID),
		slog.String("step", opts.Step),
		slog.Int("tools", len(b.names)),
	)
	return b, nil
}

// ToolNames lists the tools of the bridge in the order of the catalog.
func (b *Bridge) ToolNames() []string { return append([]string(nil), b.names...) }

// SubRuns lists the child run of each call whose run exists, in the order of
// the calls. Each names the run and its DAG, and holds no input value.
func (b *Bridge) SubRuns() []ir.SubDAGRun {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]ir.SubDAGRun(nil), b.subRuns...)
}

// Close stops the bridge: it refuses each later request and answers 401 to
// each open request whose response has not started, ends the open calls and
// their child runs, and closes the listener and the connections. A response
// that has started ends with its connection. Close returns once no call is
// open and no listener remains. It can run more than once.
func (b *Bridge) Close() error {
	b.closeOnce.Do(func() {
		b.markClosed()
		b.mu.Lock()
		b.turn.Broadcast()
		b.mu.Unlock()
		b.cancel()
		// The stop of a child run can wait for its cleanup, so the drain of
		// the server starts beside it, not after it.
		killed := make(chan struct{})
		go func() {
			defer close(killed)
			_ = b.executor.Kill(syscall.SIGTERM)
		}()
		b.closeErr = b.shutdown()
		<-killed
		b.calls.Wait()
	})
	return b.closeErr
}

// routeCalls records the bridge as reached, and sends every tools/call to
// handleCall, so that a name outside the catalog gets a result with isError
// true and not a protocol error.
func (b *Bridge) routeCalls(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		b.markReached()
		if call, ok := req.(*mcpsdk.CallToolRequest); ok && method == "tools/call" {
			return b.handleCall(ctx, call)
		}
		return next(ctx, method, req)
	}
}

// handleCall runs one tool call, after each call admitted before it. A call
// over the limit, an unknown tool, a call whose arguments hold a secret, a
// failed child run and a failed read of a skill give a result with isError
// true; the attempt goes on.
func (b *Bridge) handleCall(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
	b.mu.Lock()
	if b.closed.Load() {
		b.mu.Unlock()
		return b.errorResult("the tool bridge is closed"), nil
	}
	b.calls.Add(1)
	b.attempted++
	place := b.attempted
	b.log.add(agentcli.BridgeServer, req.Params.Name)
	for b.serving != place && !b.closed.Load() {
		b.turn.Wait()
	}
	b.mu.Unlock()
	defer b.calls.Done()
	defer func() {
		b.mu.Lock()
		b.serving++
		b.turn.Broadcast()
		b.mu.Unlock()
	}()

	name := req.Params.Name
	switch {
	case b.closed.Load():
		return b.errorResult("the tool bridge is closed"), nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case place > b.maxCalls:
		return b.errorResult(fmt.Sprintf("tool call refused: the attempt reached the limit of %d tool calls", b.maxCalls)), nil
	}
	if _, ok := b.known[name]; !ok {
		return b.errorResult(fmt.Sprintf("tool %q not found", name)), nil
	}
	arguments := withoutInputs(req.Params.Arguments, b.cliInputs)
	// A refused call never reaches the log of the call or a child run.
	if b.holdsSecret(name, arguments) {
		return b.errorResult("tool call refused: the arguments hold a secret of the run or of the attempt"), nil
	}
	skillTool := b.executor.registry.isSkillTool(name)

	// The call runs under the context of the step, as a child run. A request
	// that the client cancels ends the call too.
	callCtx, cancel := context.WithCancel(b.ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	results := b.executor.ExecuteToolCalls(callCtx, []llmpkg.ToolCall{{
		ID:       "bridge",
		Type:     "function",
		Function: llmpkg.ToolCallFunction{Name: name, Arguments: string(arguments)},
	}})
	call := results[0]
	if call.Started {
		b.mu.Lock()
		b.subRuns = append(b.subRuns, ir.SubDAGRun{DAGRunID: call.SubRun.DAGRunID, DAGName: call.SubRun.DAGName})
		b.mu.Unlock()
	}
	text := call.Result.Content
	switch {
	case call.Result.Error != "":
		text = call.Result.Error
	case !skillTool && text == noOutputsText:
		text = emptyOutputs
	}
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: b.resultText(text)}},
		IsError: call.Failed,
	}, nil
}

// holdsSecret reports whether the arguments of a call of the tool name hold
// a secret of the bridge: in a decoded name or value at any depth, or in the
// params that the child run would get. Arguments that do not decode hold
// none, since the call fails before it starts a child run.
func (b *Bridge) holdsSecret(name string, arguments json.RawMessage) bool {
	var args map[string]any
	if len(arguments) > 0 {
		decoded, err := cmnvalue.DecodeJSONObject(arguments)
		if err != nil {
			return false
		}
		args = decoded
	}
	if holdsMatch(args, b.masker.Matches) {
		return true
	}
	var fixed map[string]string
	if info, ok := b.executor.registry.tools[name]; ok {
		fixed = info.Fixed
	}
	return b.masker.Matches(buildParamString(applyFixedArgs(args, fixed)))
}

// holdsMatch reports whether matches finds a key or a value of value, a
// decoded JSON value, at any depth.
func holdsMatch(value any, matches func(string) bool) bool {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if matches(key) || holdsMatch(item, matches) {
				return true
			}
		}
		return false
	case []any:
		return slices.ContainsFunc(v, func(item any) bool { return holdsMatch(item, matches) })
	default:
		return matches(formatArgValue(v))
	}
}

// resultText masks the secrets in text and cuts it at the result limit.
func (b *Bridge) resultText(text string) string {
	return truncateToolText(b.masker.MaskString(text), b.executor.resultMaxBytes)
}

// errorResult returns a result with isError true and text.
func (b *Bridge) errorResult(text string) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: b.resultText(text)}},
		IsError: true,
	}
}
