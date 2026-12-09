// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// childRuns stands in for the runner of child runs. It records each run and
// answers with the outputs of the DAG, or a failure for the DAG "boom". A run
// waits while hold is set, until its context ends or hold is closed.
type childRuns struct {
	mu   sync.Mutex
	runs []childRun
	hold chan struct{}

	running, peak atomic.Int32
}

type childRun struct {
	dag, params string
	// trusted is true when the child run has no untrusted step in its context.
	trusted bool
	// parentWorkDir is the work directory of the run of the untrusted step
	// that started the child run.
	parentWorkDir string
}

func (c *childRuns) ShouldRun(context.Context, executor.SubWorkflowRequest) bool { return true }

func (c *childRuns) Run(ctx context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	now := c.running.Add(1)
	defer c.running.Add(-1)
	for seen := c.peak.Load(); now > seen && !c.peak.CompareAndSwap(seen, now); seen = c.peak.Load() {
	}
	c.mu.Lock()
	parentWorkDir, _ := untrusted.ParentWorkDir(ctx)
	c.runs = append(c.runs, childRun{dag: req.DAG.Name, params: req.Params,
		trusted: untrusted.FromContext(ctx) == nil, parentWorkDir: parentWorkDir})
	hold := c.hold
	c.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if req.DAG.Name == "boom" {
		return &ir.RunStatus{Name: req.DAG.Name, DAGRunID: req.RunID, Status: ir.Failed}, nil
	}
	return &ir.RunStatus{Name: req.DAG.Name, DAGRunID: req.RunID, Status: ir.Succeeded,
		Outputs: map[string]string{"answer": "42"}}, nil
}

func (*childRuns) Retry(context.Context, executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	return nil, nil
}

func (*childRuns) Cancel(context.Context, executor.SubWorkflowCancelRequest) error { return nil }

func (c *childRuns) recorded() []childRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]childRun(nil), c.runs...)
}

// testWorkDir is the work directory of the run of the tests of the bridge.
const testWorkDir = "/tmp/run-1"

// startTestBridge starts a bridge for the local DAGs lookup and boom, as the
// tools of an untrusted step. The entry lookup fixes the input ID.
func startTestBridge(t *testing.T, runs *childRuns) *Bridge {
	t.Helper()

	locals := map[string]*ir.DAG{
		"lookup": toolDAG("lookup", "Look up a ticket", "ID", "QUESTION"),
		"boom":   toolDAG("boom", "Always fails"),
	}
	base := executor.WithSubWorkflowRunner(context.Background(), runs)
	ctx := runctx.NewContext(base, &ir.DAG{Name: "parent", LocalDAGs: locals}, "run-1", "/tmp/log",
		runctx.WithRootDAGRun(ir.NewDAGRunRef("parent", "run-1")), runctx.WithWorkDir(testWorkDir))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "ask"}))
	step, err := untrusted.Begin(ctx, untrusted.Request{StepName: "ask", Config: config.UntrustedConfig{IsolationOff: true}, Log: io.Discard})
	require.NoError(t, err)
	ctx = untrusted.WithStep(ctx, step)

	registry, err := BuildAgentToolRegistry(ctx, []ir.ToolEntry{
		{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup", Params: map[string]ir.ToolParam{"ID": {Value: "c-42"}}},
		dagEntry("boom"),
	})
	require.NoError(t, err)
	bridge, err := StartBridge(ctx, BridgeOptions{Registry: registry, DAGRunID: "run-1", Step: "ask"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = bridge.Close() })
	return bridge
}

// bearer adds the header Authorization to each request.
type bearer struct{ token string }

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

// connect opens an MCP session with the bridge as the CLI does.
func connect(t *testing.T, bridge *Bridge) (context.Context, *mcpsdk.ClientSession) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "cli", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint:             bridge.URL(),
		HTTPClient:           &http.Client{Transport: bearer{token: bridge.Secret()}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return ctx, session
}

func call(t *testing.T, ctx context.Context, session *mcpsdk.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()

	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcpsdk.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n"), result.IsError
}

// initializeRequest is the first request of an MCP session.
const initializeRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

// The bridge listens on 127.0.0.1 at the path /mcp with a new secret of 32
// random bytes, and answers 401 to a request without the secret.
func TestBridgeAuth(t *testing.T) {
	t.Parallel()

	first := startTestBridge(t, &childRuns{})
	second := startTestBridge(t, &childRuns{})
	assert.True(t, strings.HasPrefix(first.URL(), "http://127.0.0.1:"), first.URL())
	assert.True(t, strings.HasSuffix(first.URL(), BridgePath), first.URL())
	assert.Len(t, first.Secret(), 43, "32 bytes in base64url without padding")
	assert.NotEqual(t, first.Secret(), second.Secret())
	assert.NotContains(t, first.URL(), first.Secret())

	post := func(authorization string) int {
		req, err := http.NewRequest(http.MethodPost, first.URL(), strings.NewReader(initializeRequest))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusUnauthorized, post(""))
	assert.Equal(t, http.StatusUnauthorized, post(first.Secret()), "the scheme Bearer is required")
	assert.Equal(t, http.StatusUnauthorized, post("Bearer "+second.Secret()), "the secret of another attempt")
	assert.Equal(t, http.StatusOK, post("Bearer "+first.Secret()))
}

// tools/list returns the catalog without the fixed inputs. A call runs the DAG
// as a trusted child run with the fixed inputs and the arguments of the agent,
// and returns the outputs as JSON. An unknown tool, an argument for a fixed
// input, an argument that holds the secret of the bridge and a failed child
// run give a result with isError true, and the bridge keeps serving.
func TestBridgeCallsTheTools(t *testing.T) {
	t.Parallel()

	runs := &childRuns{}
	bridge := startTestBridge(t, runs)
	assert.Equal(t, []string{"lookup", "boom"}, bridge.ToolNames())
	ctx, session := connect(t, bridge)

	listed, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, listed.Tools, 2)
	lookup := listed.Tools[0]
	if lookup.Name != "lookup" {
		lookup = listed.Tools[1]
	}
	assert.Equal(t, "Look up a ticket", lookup.Description)
	schema, err := json.Marshal(lookup.InputSchema)
	require.NoError(t, err)
	assert.Contains(t, string(schema), `"QUESTION"`)
	assert.NotContains(t, string(schema), `"ID"`, "a fixed input is not in the schema")

	text, isError := call(t, ctx, session, "lookup", map[string]any{"QUESTION": "where?"})
	assert.False(t, isError)
	assert.JSONEq(t, `{"answer":"42"}`, text)

	for _, tc := range []struct {
		name, tool string
		args       map[string]any
		want       string
	}{
		{"unknown tool", "hidden", nil, `tool "hidden" not found`},
		{"fixed input", "lookup", map[string]any{"ID": "other"}, `tool "lookup" has no input "ID"`},
		{"secret", "lookup", map[string]any{"QUESTION": "key " + bridge.Secret()}, "tool call refused: the arguments hold the secret of the tool bridge"},
		{"failed child run", "boom", nil, "Tool execution failed with status: failed"},
	} {
		text, isError := call(t, ctx, session, tc.tool, tc.args)
		assert.True(t, isError, tc.name)
		assert.Equal(t, tc.want, text, tc.name)
	}

	recorded := runs.recorded()
	require.Len(t, recorded, 2, "a refused call starts no child run")
	assert.Equal(t, childRun{dag: "lookup", params: `{"ID":"c-42","QUESTION":"where?"}`, trusted: true, parentWorkDir: testWorkDir}, recorded[0])
	assert.Equal(t, "boom", recorded[1].dag)
}

// The bridge runs one call at a time, also when the agent sends several at
// once, and refuses each call over the default limit of 100 calls with an
// error result, without a child run.
func TestBridgeLimits(t *testing.T) {
	t.Parallel()

	runs := &childRuns{hold: make(chan struct{})}
	bridge := startTestBridge(t, runs)
	ctx, session := connect(t, bridge)

	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			_, isError := call(t, ctx, session, "lookup", nil)
			assert.False(t, isError)
		})
	}
	require.Eventually(t, func() bool { return runs.running.Load() == 1 }, 10*time.Second, 5*time.Millisecond)
	close(runs.hold)
	wg.Wait()
	assert.Equal(t, int32(1), runs.peak.Load())

	for range defaultMaxToolCalls - 3 {
		_, isError := call(t, ctx, session, "lookup", nil)
		require.False(t, isError)
	}
	text, isError := call(t, ctx, session, "lookup", nil)
	assert.True(t, isError)
	assert.Equal(t, "tool call refused: the attempt reached the limit of 100 tool calls", text)
	assert.Len(t, runs.recorded(), defaultMaxToolCalls)
}

// Close ends an open call and its child run, and returns once no listener
// remains. A request after Close gets no answer of the bridge.
func TestBridgeClose(t *testing.T) {
	t.Parallel()

	runs := &childRuns{hold: make(chan struct{})}
	bridge := startTestBridge(t, runs)
	ctx, session := connect(t, bridge)
	address := strings.TrimSuffix(strings.TrimPrefix(bridge.URL(), "http://"), BridgePath)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "lookup"})
	}()
	require.Eventually(t, func() bool { return runs.running.Load() == 1 }, 10*time.Second, 5*time.Millisecond)

	closed := make(chan error, 1)
	go func() { closed <- bridge.Close() }()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return while a call was open")
	}
	assert.Equal(t, int32(0), runs.running.Load(), "the child run ended before Close returned")
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the open call did not end")
	}
	require.NoError(t, bridge.Close(), "Close can run twice")

	// Another test can reuse the port of the closed bridge, so a connection
	// proves nothing: the secret of the closed bridge must open nothing.
	if conn, err := net.DialTimeout("tcp", address, time.Second); err == nil {
		_ = conn.Close()
		client := &http.Client{Timeout: 2 * time.Second, Transport: bearer{token: bridge.Secret()}}
		resp, err := client.Post(bridge.URL(), "application/json", strings.NewReader(initializeRequest))
		if err == nil {
			_ = resp.Body.Close()
			assert.NotEqual(t, http.StatusOK, resp.StatusCode, "the secret of the closed bridge opens nothing")
		}
	}
}
