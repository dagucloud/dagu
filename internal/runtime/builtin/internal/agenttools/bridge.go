// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/netutil"
)

// The tool bridge of Spec 091 gives the tools of the effective catalog of an
// agent.run step to its CLI agent. It is an MCP server over the streamable
// HTTP transport that exists for one attempt.

const (
	// BridgeServerName is the name of the server of the bridge in the MCP config
	// of the CLI. A tool of the bridge is mcp__dagu__<name>.
	BridgeServerName = "dagu"
	// BridgePath is the path of the MCP endpoint.
	BridgePath = "/mcp"

	// defaultMaxToolCalls is the number of calls that one attempt can make
	// when the step sets no max_tool_calls.
	defaultMaxToolCalls = 100
	// bridgeSecretBytes is the size of the secret of one attempt.
	bridgeSecretBytes = 32
	// maxBridgeRequestBytes bounds the body of one request of the CLI.
	maxBridgeRequestBytes = 1 << 20
	// maxBridgeConnections bounds the open connections of one attempt. The CLI
	// needs one.
	maxBridgeConnections = 8
	// bridgeBodyTimeout bounds the read of a request body, and
	// bridgeIdleTimeout the wait for the next request on a connection.
	bridgeBodyTimeout = 30 * time.Second
	bridgeIdleTimeout = time.Minute
	// bridgeDrainTimeout bounds the wait of Close for the open responses.
	bridgeDrainTimeout = 5 * time.Second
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
	// Secrets are the values that a result must not hold, such as the secrets
	// of the run and the relay secret of the attempt. The bridge adds its own
	// secret.
	Secrets []string
	// DAGRunID and Step name what the secret is bound to, for the log.
	DAGRunID string
	Step     string
}

// Bridge serves the catalog of one attempt as an MCP server on the loopback
// address. It refuses every request that does not carry the secret of the
// attempt.
type Bridge struct {
	executor  *ToolExecutor
	names     []string
	known     map[string]struct{}
	secret    string
	secretSum [sha256.Size]byte
	masker    *masking.Masker
	maxCalls  int

	ctx    context.Context
	cancel context.CancelFunc

	server *mcpsdk.Server
	http   *http.Server
	served chan struct{}
	url    string

	// calls tracks the open calls, so that Close returns after their end.
	calls sync.WaitGroup

	// mu guards the admission of a call, its turn and the connections. No call
	// is admitted once closed is set.
	mu sync.Mutex
	// turn signals that serving or closed changed.
	turn *sync.Cond
	// attempted counts the admitted calls. Each call has its number as its
	// place in the queue, and serving is the number of the call that runs.
	attempted, serving int
	// conns holds the state of each open connection.
	conns map[net.Conn]http.ConnState
	// subRuns records the child run of each call, in the order of the calls.
	subRuns []ir.SubDAGRun
	// called records the tool name of each admitted call, in its order.
	called []string

	// reached is set by the first request that carries the secret.
	reached atomic.Bool

	closed    atomic.Bool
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
	secret, err := newBridgeSecret()
	if err != nil {
		return nil, err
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

	b := &Bridge{
		executor:  executor,
		names:     opts.Registry.names(),
		known:     make(map[string]struct{}),
		secret:    secret,
		secretSum: sha256.Sum256([]byte(secret)),
		masker:    masking.NewValueMasker(append(append([]string(nil), opts.Secrets...), secret)),
		maxCalls:  maxCalls,
		served:    make(chan struct{}),
		serving:   1,
		conns:     make(map[net.Conn]http.ConnState),
	}
	b.turn = sync.NewCond(&b.mu)
	b.server = mcpsdk.NewServer(&mcpsdk.Implementation{Name: BridgeServerName, Version: "v1"}, nil)
	b.server.AddReceivingMiddleware(b.routeCalls)
	for _, tool := range opts.Registry.ToLLMTools() {
		b.server.AddTool(&mcpsdk.Tool{
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			InputSchema: tool.Function.Parameters,
		}, b.handleCall)
		b.known[tool.Function.Name] = struct{}{}
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("the tool bridge cannot listen on 127.0.0.1: %w", err)
	}
	b.url = "http://" + listener.Addr().String() + BridgePath
	b.ctx, b.cancel = context.WithCancel(ctx)

	// A stateless server keeps no session, so a request holds nothing of the
	// bridge after its response.
	mcpHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return b.server },
		&mcpsdk.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: maxBridgeRequestBytes})
	b.http = &http.Server{
		Handler:           b.authenticate(mcpHandler),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       bridgeIdleTimeout,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return b.ctx },
		ConnState:         b.trackConn,
	}
	go func() {
		defer close(b.served)
		if err := b.http.Serve(netutil.LimitListener(listener, maxBridgeConnections)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn(b.ctx, "The tool bridge stopped serving", slog.String("error", err.Error()))
		}
	}()

	// The line names what the secret is bound to, and never the secret.
	logger.Info(ctx, "Tool bridge started",
		slog.String("address", listener.Addr().String()),
		slog.String("dag_run_id", opts.DAGRunID),
		slog.String("step", opts.Step),
		slog.Int("tools", len(b.names)),
	)
	return b, nil
}

// newBridgeSecret returns 32 bytes of the system random generator, encoded for
// an HTTP header.
func newBridgeSecret() (string, error) {
	raw := make([]byte, bridgeSecretBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("the tool bridge cannot make its secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// URL returns the address of the MCP endpoint. It holds no secret.
func (b *Bridge) URL() string { return b.url }

// Secret returns the secret of the attempt. The caller writes it to the MCP
// config of the CLI and to nothing else: it must not enter a log, a record or
// an error.
func (b *Bridge) Secret() string { return b.secret }

// Reached reports whether a request with the secret of the attempt has
// arrived, so a caller can tell a CLI that never reached the bridge.
func (b *Bridge) Reached() bool { return b.reached.Load() }

// ToolNames lists the tools of the bridge in the order of the catalog.
func (b *Bridge) ToolNames() []string { return append([]string(nil), b.names...) }

// Calls lists the tool name of each call that the bridge admitted, in the
// order of arrival: a refused call, a failed one and one of an unknown tool
// included.
func (b *Bridge) Calls() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.called...)
}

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
		b.mu.Lock()
		b.closed.Store(true)
		b.turn.Broadcast()
		// A request that still reads its body fails the read and gets 401.
		for conn := range b.conns {
			_ = conn.SetReadDeadline(time.Now())
		}
		b.mu.Unlock()
		b.cancel()
		// The stop of a child run can wait for its cleanup, so the drain of
		// the server starts beside it, not after it.
		killed := make(chan struct{})
		go func() {
			defer close(killed)
			_ = b.executor.Kill(syscall.SIGTERM)
		}()
		drain, cancel := context.WithTimeout(context.Background(), bridgeDrainTimeout)
		defer cancel()
		if err := b.http.Shutdown(drain); err != nil {
			if err := b.http.Close(); err != nil {
				b.closeErr = err
			}
		}
		<-b.served
		<-killed
		b.calls.Wait()
	})
	return b.closeErr
}

// trackConn keeps the open connections for Close.
func (b *Bridge) trackConn(conn net.Conn, state http.ConnState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch state {
	case http.StateClosed, http.StateHijacked:
		delete(b.conns, conn)
	case http.StateNew, http.StateActive, http.StateIdle:
		b.conns[conn] = state
	}
}

// authenticate bounds the read of the body of each request, refuses a request
// that does not carry the secret of the attempt, and answers 401 when the
// bridge closes before the response starts.
func (b *Bridge) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			// Set before any answer, which can read the rest of the body.
			rc := http.NewResponseController(w)
			b.setBodyDeadline(rc, time.Now().Add(bridgeBodyTimeout))
			// An open stream must not hit the deadline once its body is read.
			r.Body = &deadlineBody{ReadCloser: r.Body, clear: func() { b.setBodyDeadline(rc, time.Time{}) }}
		}
		if !b.authorized(r.Header.Get("Authorization")) {
			unauthorized(w)
			return
		}
		b.reached.Store(true)
		if r.URL.Path != BridgePath {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(&closingWriter{ResponseWriter: w, closed: &b.closed}, r)
	})
}

// setBodyDeadline sets the read deadline of a request to deadline, or to now
// once the bridge closes, under the lock of Close.
func (b *Bridge) setBodyDeadline(rc *http.ResponseController, deadline time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() {
		deadline = time.Now()
	}
	_ = rc.SetReadDeadline(deadline)
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="dagu"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// deadlineBody clears the read deadline of its connection when the body ends.
type deadlineBody struct {
	io.ReadCloser
	once  sync.Once
	clear func()
}

func (d *deadlineBody) Read(p []byte) (int, error) {
	n, err := d.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		d.once.Do(d.clear)
	}
	return n, err
}

// closingWriter answers 401 in place of a response that starts after the
// bridge closed, and drops what the handler writes then.
type closingWriter struct {
	http.ResponseWriter
	closed  *atomic.Bool
	mu      sync.Mutex
	started bool
	dropped bool
}

func (c *closingWriter) WriteHeader(code int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.start(code)
}

// start writes the status once. The caller holds mu.
func (c *closingWriter) start(code int) {
	if c.started {
		return
	}
	c.started = true
	if c.closed.Load() {
		c.dropped = true
		unauthorized(c.ResponseWriter)
		return
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *closingWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.start(http.StatusOK)
	if c.dropped {
		return len(p), nil
	}
	return c.ResponseWriter.Write(p)
}

func (c *closingWriter) Flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if flusher, ok := c.ResponseWriter.(http.Flusher); ok && !c.dropped {
		flusher.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (c *closingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// authorized compares the bearer token with the secret in constant time. The
// digests have one length, so the time does not depend on the token either.
func (b *Bridge) authorized(header string) bool {
	if b.closed.Load() {
		return false
	}
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(sum[:], b.secretSum[:]) == 1
}

// routeCalls sends every tools/call to handleCall, so that a name outside the
// catalog gets a result with isError true and not a protocol error.
func (b *Bridge) routeCalls(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		if call, ok := req.(*mcpsdk.CallToolRequest); ok && method == "tools/call" {
			return b.handleCall(ctx, call)
		}
		return next(ctx, method, req)
	}
}

// handleCall runs one tool call, after each call admitted before it. A call
// over the limit, an unknown tool, a call of a DAG tool with arguments, a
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
	b.called = append(b.called, req.Params.Name)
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
	// A tool of skills reads the skill and the file from its arguments.
	var arguments string
	skillTool := b.executor.registry.isSkillTool(name)
	if skillTool {
		arguments = string(req.Params.Arguments)
	} else if hasArguments(req.Params.Arguments) {
		return b.errorResult("tool call refused: a tool of agent.run takes no arguments until D03 (#4189) decides how a tool DAG reads an input that the agent sets"), nil
	}

	// The call runs under the context of the step, as a child run outside the
	// sandbox. A request that the client cancels ends the call too.
	callCtx, cancel := context.WithCancel(sandbox.ForChildRun(b.ctx, runtime.GetDAGContext(b.ctx).RunWorkDir))
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	results := b.executor.ExecuteToolCalls(callCtx, []llmpkg.ToolCall{{
		ID:       "bridge",
		Type:     "function",
		Function: llmpkg.ToolCallFunction{Name: name, Arguments: arguments},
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

// hasArguments reports whether a call sends arguments: anything but nothing,
// null or an empty object.
func hasArguments(arguments json.RawMessage) bool {
	var args map[string]any
	if err := json.Unmarshal(arguments, &args); err != nil {
		return len(strings.TrimSpace(string(arguments))) > 0
	}
	return len(args) > 0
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
