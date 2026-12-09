// Copyright (C) 2026 Yota Hamada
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
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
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

	// defaultMaxToolCalls is the number of calls that one attempt can make.
	defaultMaxToolCalls = 100
	// bridgeSecretBytes is the size of the secret of one attempt.
	bridgeSecretBytes = 32
	// maxBridgeRequestBytes bounds the body of one request of the CLI.
	maxBridgeRequestBytes = 1 << 20
)

// BridgeOptions configures the bridge of one attempt.
type BridgeOptions struct {
	// Registry is the effective catalog. It must offer at least one tool.
	Registry *ToolRegistry
	// WorkDir is the working directory of the step. A child run starts from it.
	WorkDir string
	// ResultMaxBytes cuts one result. Zero means no limit.
	ResultMaxBytes int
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

	ctx    context.Context
	cancel context.CancelFunc

	server *mcpsdk.Server
	http   *http.Server
	served chan struct{}
	url    string

	// sem lets one call run at a time. A channel queues its waiting senders in
	// the order of arrival.
	sem chan struct{}
	// calls tracks the open calls, so that Close returns after their end.
	calls sync.WaitGroup

	// mu orders the start of a call and Close: no call starts once closed is
	// set.
	mu        sync.Mutex
	attempted int

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// StartBridge starts the bridge on a random free port of 127.0.0.1 with a new
// secret. ctx is the context of the step: a child run of a tool starts under
// it, and ends when the bridge closes.
func StartBridge(ctx context.Context, opts BridgeOptions) (*Bridge, error) {
	if !opts.Registry.HasTools() {
		return nil, errors.New("the tool bridge needs a catalog with at least one tool")
	}
	secret, err := newBridgeSecret()
	if err != nil {
		return nil, err
	}
	executor := NewToolExecutor(opts.Registry, opts.WorkDir)
	executor.SetResultLimit(opts.ResultMaxBytes)

	b := &Bridge{
		executor:  executor,
		names:     opts.Registry.names(),
		known:     make(map[string]struct{}),
		secret:    secret,
		secretSum: sha256.Sum256([]byte(secret)),
		served:    make(chan struct{}),
		sem:       make(chan struct{}, 1),
	}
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

	mcpHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return b.server },
		&mcpsdk.StreamableHTTPOptions{MaxRequestBodyBytes: maxBridgeRequestBytes})
	b.http = &http.Server{
		Handler:           b.authenticate(mcpHandler),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return b.ctx },
	}
	go func() {
		defer close(b.served)
		if err := b.http.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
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

// ToolNames lists the tools of the bridge in the order of the catalog.
func (b *Bridge) ToolNames() []string { return append([]string(nil), b.names...) }

// Close stops the bridge: it refuses each later request, ends the open calls
// and their child runs, and closes the listener and the open connections. It
// returns once no call is open and no listener remains. It can run more than
// once.
func (b *Bridge) Close() error {
	b.closeOnce.Do(func() {
		b.mu.Lock()
		b.closed.Store(true)
		b.mu.Unlock()
		b.cancel()
		_ = b.executor.Kill(syscall.SIGTERM)
		if err := b.http.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			b.closeErr = err
		}
		for session := range b.server.Sessions() {
			_ = session.Close()
		}
		<-b.served
		b.calls.Wait()
	})
	return b.closeErr
}

// authenticate refuses a request that does not carry the secret of the attempt.
func (b *Bridge) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !b.authorized(r.Header.Get("Authorization")) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="dagu"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != BridgePath {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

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

// handleCall runs one tool call. A call over the limit, an unknown tool and a
// failed child run give a result with isError true; the attempt goes on.
func (b *Bridge) handleCall(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
	b.mu.Lock()
	if b.closed.Load() {
		b.mu.Unlock()
		return b.errorResult("the tool bridge is closed"), nil
	}
	b.calls.Add(1)
	b.attempted++
	over := b.attempted > defaultMaxToolCalls
	b.mu.Unlock()
	defer b.calls.Done()

	name := req.Params.Name
	if over {
		return b.errorResult(fmt.Sprintf("tool call refused: the attempt reached the limit of %d tool calls", defaultMaxToolCalls)), nil
	}
	if _, ok := b.known[name]; !ok {
		return b.errorResult(fmt.Sprintf("tool %q not found", name)), nil
	}
	if b.holdsSecret(req.Params.Arguments) {
		return b.errorResult("tool call refused: the arguments hold the secret of the tool bridge"), nil
	}

	select {
	case b.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.ctx.Done():
		return b.errorResult("the tool bridge is closed"), nil
	}
	defer func() { <-b.sem }()

	// The call runs under the context of the step, as a trusted child run. A
	// request that the client cancels ends the call too.
	callCtx, cancel := context.WithCancel(untrusted.ForChildRun(b.ctx, runtime.GetDAGContext(b.ctx).RunWorkDir))
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	results := b.executor.ExecuteToolCalls(callCtx, []llmpkg.ToolCall{{
		ID:       "bridge",
		Type:     "function",
		Function: llmpkg.ToolCallFunction{Name: name, Arguments: string(req.Params.Arguments)},
	}})
	call := results[0]
	text := call.Result.Content
	if call.Result.Error != "" {
		text = call.Result.Error
	}
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: truncateToolText(text, b.executor.resultMaxBytes)}},
		IsError: call.Failed,
	}, nil
}

// holdsSecret reports whether arguments hold the secret of the attempt, raw
// or as the params of the child run, which Dagu logs and passes on.
func (b *Bridge) holdsSecret(arguments json.RawMessage) bool {
	if strings.Contains(string(arguments), b.secret) {
		return true
	}
	var args map[string]any
	if err := json.Unmarshal(arguments, &args); err != nil {
		return false
	}
	return strings.Contains(buildParamString(args), b.secret)
}

// errorResult returns a result with isError true and text, cut at the result
// limit.
func (b *Bridge) errorResult(text string) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: truncateToolText(text, b.executor.resultMaxBytes)}},
		IsError: true,
	}
}
