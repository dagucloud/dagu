// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/persis/testutil"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	runtestutil "github.com/dagucloud/dagu/v3/internal/testutil"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

// fakeMCPGateway serves catalog and account, and answers each call with the
// tool's name, or with result or callErr when set. With echo, each call
// sends a new token, and answers every token that the gateway sent, with
// those that its attempt sent masked, as the gateway's removal does. While
// block is open, a call waits for it or for the end of its context. It
// counts the attempts that it starts and ends.
type fakeMCPGateway struct {
	mu       sync.Mutex
	catalog  connection.Catalog
	account  string
	listErr  error
	callErr  error
	result   string
	echo     bool
	tokens   []string
	calls    []string
	block    chan struct{}
	attempts int
	ended    int
}

func (g *fakeMCPGateway) Admit(context.Context) error { return nil }

func (g *fakeMCPGateway) Attempt(step string) runctx.MCPAttempt {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.attempts++
	return &fakeMCPAttempt{gateway: g, step: step}
}

func (g *fakeMCPGateway) update(change func(*fakeMCPGateway)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change(g)
}

func (g *fakeMCPGateway) sent() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

// counts returns how many attempts the gateway started and ended.
func (g *fakeMCPGateway) counts() (started, ended int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.attempts, g.ended
}

type fakeMCPAttempt struct {
	gateway *fakeMCPGateway
	step    string
	sent    []string
}

func (a *fakeMCPAttempt) Tools(context.Context, *connection.Connection) (*connection.Catalog, error) {
	a.gateway.mu.Lock()
	defer a.gateway.mu.Unlock()
	if a.gateway.listErr != nil {
		return nil, a.gateway.listErr
	}
	catalog := a.gateway.catalog
	return &catalog, nil
}

func (a *fakeMCPAttempt) Account(_ context.Context, _ *connection.Connection, generation int64) (string, error) {
	a.gateway.mu.Lock()
	defer a.gateway.mu.Unlock()
	if generation != a.gateway.catalog.Generation {
		return "", &runctx.MCPCallError{Outcome: runctx.MCPConnectionChanged, Text: "rotated"}
	}
	return a.gateway.account, nil
}

func (a *fakeMCPAttempt) Check(_ context.Context, _ *connection.Connection, generation int64) error {
	a.gateway.mu.Lock()
	defer a.gateway.mu.Unlock()
	if generation != a.gateway.catalog.Generation {
		return &runctx.MCPCallError{Outcome: runctx.MCPConnectionChanged, Text: "rotated"}
	}
	return nil
}

func (a *fakeMCPAttempt) Call(ctx context.Context, _ *connection.Connection, _ int64, tool string, args json.RawMessage) (*runctx.MCPResult, error) {
	a.gateway.mu.Lock()
	a.gateway.calls = append(a.gateway.calls, a.step+" "+tool+" "+string(args))
	block, callErr, result := a.gateway.block, a.gateway.callErr, a.gateway.result
	if a.gateway.echo {
		token := fmt.Sprintf("token-%d", len(a.gateway.tokens)+1)
		a.gateway.tokens = append(a.gateway.tokens, token)
		a.sent = append(a.sent, token)
		result = strings.Join(a.gateway.tokens, " ")
		for _, sent := range a.sent {
			result = strings.ReplaceAll(result, sent, "*******")
		}
	}
	a.gateway.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, &runctx.MCPCallError{Outcome: runctx.MCPUpstreamUnavailable, Text: "canceled"}
		}
	}
	if callErr != nil {
		return nil, callErr
	}
	if result == "" {
		result = "result of " + tool
	}
	return &runctx.MCPResult{Text: result}, nil
}

func (a *fakeMCPAttempt) End() {
	a.gateway.mu.Lock()
	defer a.gateway.mu.Unlock()
	a.gateway.ended++
}

// mcpRun is an attempt that worker-1 runs of mcp-dag in the default namespace,
// dispatched with the claim token claim-1, whose steps name the static mcp
// connection docs of the tools search, read, and delete:
//
//   - ask lets search run unattended; plain names no connection; local names
//     local, whose server is on the coordinator's host.
//   - dup, a step and the exit handler, both offer search and read; only
//     read runs unattended in both.
//   - all offers every tool.
//   - pick, a step that offers every tool and the success handler that
//     offers search alone.
//   - clash, a step that offers read and the failure handler that offers
//     search.
//   - fin, a step and the abort handler, both letting search run
//     unattended.
//   - loop, a foreach step whose body step each lets search run
//     unattended.
//   - agent, an agent.run step of claude, and review, a harness.run step of
//     claude, each letting search run unattended.
//
// Its local DAG child has a step ask that names docs too.
type mcpRun struct {
	handler *coordinator.Handler
	gateway *fakeMCPGateway
	conns   connection.Store
	leases  *flakyLeases
	attempt dagrun.Attempt
	dag     *ir.DAG
	caller  *coordinatorv1.MCPCaller
	docs    *connection.Connection
}

type mcpRunOptions struct {
	connectionsOff bool
	noGateway      bool
	recheck        time.Duration
}

func newMCPRun(t *testing.T, opts mcpRunOptions) *mcpRun {
	t.Helper()
	ctx := context.Background()
	stores := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	conns, err := stores.ConnectionStore()
	require.NoError(t, err)
	var docs *connection.Connection
	for name, resource := range map[string]string{"docs": "https://docs.example.com", "local": "https://localhost:8443"} {
		conn, err := conns.Create(ctx, &connection.Connection{
			Namespace: namespace.DefaultName, Name: name, Provider: connection.ProviderMCP, Grant: connection.GrantStatic, Resource: resource,
		})
		require.NoError(t, err)
		if name == "docs" {
			docs = conn
		}
	}

	chat := func(name string, servers ...ir.MCPServer) ir.Step {
		return ir.Step{Name: name, ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeChat}, LLM: &ir.LLMConfig{Model: "gpt-5", MCPServers: servers}}
	}
	docsWith := func(tools, unattended []string) ir.MCPServer {
		return ir.MCPServer{Connection: "docs", Tools: tools, Unattended: unattended}
	}
	askDocs := docsWith(nil, []string{"search"})
	dag := &ir.DAG{
		Name: "mcp-dag",
		Steps: []ir.Step{
			chat("ask", askDocs), chat("plain"), chat("local", ir.MCPServer{Connection: "local"}),
			chat("dup", docsWith([]string{"search", "read"}, []string{"search", "read"})),
			chat("all", docsWith(nil, nil)),
			chat("pick", docsWith(nil, nil)),
			chat("clash", docsWith([]string{"read"}, nil)),
			chat("fin", askDocs),
			{Name: "loop", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeForeach},
				Foreach: &ir.ForeachConfig{Items: []any{1, 2}, Steps: []ir.Step{chat("each", askDocs)}}},
			{Name: "agent", ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude"}},
				AgentRun: &ir.AgentRun{Provider: "claude", MCPServers: []ir.MCPServer{askDocs}}},
			{Name: "review", ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude"}},
				HarnessMCPServers: []ir.MCPServer{askDocs}},
		},
		HandlerOn: ir.HandlerOn{
			Exit:    new(chat("dup", docsWith([]string{"search", "read"}, []string{"read"}))),
			Success: new(chat("pick", docsWith([]string{"search"}, nil))),
			Failure: new(chat("clash", docsWith([]string{"search"}, nil))),
			Abort:   new(chat("fin", askDocs)),
		},
		LocalDAGs: map[string]*ir.DAG{"child": {Name: "child", Steps: []ir.Step{chat("ask", askDocs)}}},
	}
	now := time.Now().UTC()
	repo := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := repo.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { _ = attempt.Close(context.Background()) })
	run := &mcpRun{
		gateway: &fakeMCPGateway{catalog: connection.Catalog{ListedAt: now, Generation: 3, Tools: []connection.Tool{
			{Name: "search", InputSchema: json.RawMessage(`{"type":"object"}`), Hash: "h1"},
			{Name: "read", InputSchema: json.RawMessage(`{"type":"object"}`), Hash: "h2"},
			{Name: "delete", InputSchema: json.RawMessage(`{"type":"object"}`), Hash: "h3"},
		}}},
		conns: conns, attempt: attempt, dag: dag, docs: docs,
		caller: &coordinatorv1.MCPCaller{
			WorkerId: "worker-1", AttemptKey: attemptKey, AttemptId: attempt.ID(), ClaimToken: "claim-1",
			DagName: dag.Name, StepName: "ask",
		},
	}
	run.writeStatus(t, ir.NodeRunning, nil, nil)
	run.leases = &flakyLeases{}
	run.leases.wrap(store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases)))
	require.NoError(t, run.leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, AttemptID: attempt.ID(), WorkerID: "worker-1",
		DAGRun: ir.DAGRunRef{Name: dag.Name, ID: "run-1"}, Root: ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		ClaimToken: "claim-1", ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
	}))
	cfg := coordinator.HandlerConfig{
		ConnectionStore:     conns,
		ConnectionsEnabled:  !opts.connectionsOff,
		DAGRunRepository:    repo,
		DAGRunLeaseStore:    run.leases,
		StaleLeaseThreshold: time.Minute,
	}
	if !opts.noGateway {
		cfg.MCPGateway = run.gateway
	}
	run.handler = coordinator.NewHandler(cfg)
	// The handler keeps open the attempts it opens, and Windows removes no open file.
	t.Cleanup(func() { run.handler.Close(context.Background()) })
	if opts.recheck > 0 {
		coordinator.SetRelayRecheckIntervalForTest(run.handler, opts.recheck)
	}
	return run
}

// writeStatus writes the attempt's status, running, with each step of the
// DAG at status unless steps gives it another, and with onAbort as the node
// of the abort handler.
func (r *mcpRun) writeStatus(t *testing.T, status ir.NodeStatus, steps map[string]ir.NodeStatus, onAbort *ir.Node) {
	t.Helper()
	var nodes []*ir.Node
	for _, step := range r.dag.Steps {
		s, ok := steps[step.Name]
		if !ok {
			s = status
		}
		nodes = append(nodes, &ir.Node{Step: step, Status: s})
	}
	require.NoError(t, r.attempt.Write(context.Background(), ir.DAGRunStatus{
		Name: r.dag.Name, DAGRunID: "run-1", AttemptID: r.attempt.ID(), AttemptKey: r.caller.AttemptKey,
		Status: ir.Running, Nodes: nodes, OnAbort: onAbort,
	}))
}

// as returns the caller of the run's attempt with change applied.
func (r *mcpRun) as(change func(*coordinatorv1.MCPCaller)) *coordinatorv1.MCPCaller {
	caller := proto.Clone(r.caller).(*coordinatorv1.MCPCaller)
	if change != nil {
		change(caller)
	}
	return caller
}

// step returns the caller of the run's attempt as the step named name.
func (r *mcpRun) step(name string) *coordinatorv1.MCPCaller {
	return r.as(func(c *coordinatorv1.MCPCaller) { c.StepName = name })
}

func (r *mcpRun) list(t *testing.T, caller *coordinatorv1.MCPCaller, conn, cursor string) *coordinatorv1.ListMCPToolsResponse {
	t.Helper()
	resp, err := r.handler.ListMCPTools(context.Background(), &coordinatorv1.ListMCPToolsRequest{Caller: caller, Connection: conn, Cursor: cursor})
	require.NoError(t, err)
	return resp
}

func (r *mcpRun) call(t *testing.T, caller *coordinatorv1.MCPCaller, tool string) *coordinatorv1.CallMCPToolResponse {
	t.Helper()
	resp, err := r.handler.CallMCPTool(context.Background(), r.callRequest(caller, tool))
	require.NoError(t, err)
	return resp
}

func (r *mcpRun) callRequest(caller *coordinatorv1.MCPCaller, tool string) *coordinatorv1.CallMCPToolRequest {
	return &coordinatorv1.CallMCPToolRequest{
		Caller: caller, Connection: "docs", ConnectionId: r.docs.ID, Generation: 3, Tool: tool, Arguments: []byte(`{"q":"notes"}`),
	}
}

func (r *mcpRun) check(t *testing.T, generation int64) *coordinatorv1.CallMCPToolResponse {
	t.Helper()
	resp, err := r.handler.CallMCPTool(context.Background(), &coordinatorv1.CallMCPToolRequest{
		Caller: r.caller, Connection: "docs", ConnectionId: r.docs.ID, Generation: generation, CheckOnly: true,
	})
	require.NoError(t, err)
	return resp
}

// toolNames returns the name of each tool of resp, with "+unattended" for one
// that every step of the name lets run unattended.
func toolNames(resp *coordinatorv1.ListMCPToolsResponse) []string {
	var names []string
	for _, tool := range resp.GetTools() {
		name := tool.GetName()
		if tool.GetUnattended() {
			name += "+unattended"
		}
		names = append(names, name)
	}
	return names
}

// A step on a worker lists the tools of its mcp connection through the
// coordinator, bound to the connection and its generation, and calls a tool
// that it lets run unattended (Spec 095 "On a Worker"). A check-only request
// checks the connection and sends nothing.
func TestMCPGatewayListAndCall(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})

	listed := r.list(t, r.caller, "docs", "")
	require.Nil(t, listed.GetError())
	assert.Equal(t, r.docs.ID, listed.GetConnectionId())
	assert.EqualValues(t, 3, listed.GetGeneration())
	assert.Empty(t, listed.GetNextCursor())
	assert.Equal(t, []string{"search+unattended", "read", "delete"}, toolNames(listed))
	assert.Equal(t, "h1", listed.GetTools()[0].GetHash())

	called := r.call(t, r.caller, "search")
	require.Nil(t, called.GetError())
	assert.Equal(t, "result of search", called.GetText())
	assert.Equal(t, []string{`ask search {"q":"notes"}`}, r.gateway.sent())
	assert.Nil(t, r.check(t, 3).GetError())

	// A call is refused, and never sent, for a tool that unattended does not
	// name, and for a connection replaced or rotated since the attempt
	// started.
	assert.Equal(t, string(runctx.MCPApprovalRequired), r.call(t, r.caller, "delete").GetError().GetOutcome())
	replaced := r.callRequest(r.caller, "search")
	replaced.ConnectionId = "an-older-connection"
	resp, err := r.handler.CallMCPTool(context.Background(), replaced)
	require.NoError(t, err)
	assert.Equal(t, string(runctx.MCPConnectionChanged), resp.GetError().GetOutcome())
	r.gateway.update(func(g *fakeMCPGateway) { g.catalog.Generation = 4 })
	assert.Equal(t, string(runctx.MCPConnectionChanged), r.call(t, r.caller, "search").GetError().GetOutcome())
	assert.Equal(t, string(runctx.MCPConnectionChanged), r.check(t, 3).GetError().GetOutcome())
	assert.Len(t, r.gateway.sent(), 1)
}

// A step on a worker lists the tools of an mcp connection of the namespace
// that its lease names, whatever its DAG's workspace labels.
func TestMCPGatewayNamespaceRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	data := t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: data, DAGsDir: filepath.Join(data, "dags")}}
	weather, err := namespaceregistry.New(data).Create(ctx, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	conns, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	docs, err := conns.Create(ctx, &connection.Connection{
		Namespace: "weather", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic, Resource: "https://docs.example.com",
	})
	require.NoError(t, err)

	step := ir.Step{Name: "ask", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeChat},
		LLM: &ir.LLMConfig{Model: "gpt-5", MCPServers: []ir.MCPServer{{Connection: "docs"}}}}
	dag := &ir.DAG{Name: "mcp-dag", Labels: ir.NewLabels([]string{"workspace=ops", "workspace=sales"}), Steps: []ir.Step{step}}
	repo := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	now := time.Now().UTC()
	attempt, err := repo.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { _ = attempt.Close(context.Background()) })
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), AttemptKey: attemptKey, Status: ir.Running,
		Nodes: []*ir.Node{{Step: step, Status: ir.NodeRunning}},
	}))
	scope := dispatch.NamespaceScope{ID: weather.ID}
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, AttemptID: attempt.ID(), WorkerID: "worker-1",
		DAGRun: ir.DAGRunRef{Name: dag.Name, ID: "run-1"}, Root: ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		ClaimToken: "claim-1", ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(), Namespace: scope,
	}))
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		ConnectionStore:     conns,
		ConnectionsEnabled:  true,
		DAGRunRepository:    runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true}),
		DAGRunLeaseStore:    leases,
		StaleLeaseThreshold: time.Minute,
		MCPGateway: &fakeMCPGateway{catalog: connection.Catalog{ListedAt: now, Generation: 1, Tools: []connection.Tool{
			{Name: "search", InputSchema: json.RawMessage(`{"type":"object"}`), Hash: "h1"},
		}}},
		Namespaces: oneNamespace{scope: scope, stores: &coordinator.NamespaceStores{Name: "weather", DAGRunRepository: repo}},
	})
	// The handler keeps open the attempts it opens, and Windows removes no open file.
	t.Cleanup(func() { handler.Close(context.Background()) })

	listed, err := handler.ListMCPTools(ctx, &coordinatorv1.ListMCPToolsRequest{
		Caller: &coordinatorv1.MCPCaller{
			WorkerId: "worker-1", AttemptKey: attemptKey, AttemptId: attempt.ID(), ClaimToken: "claim-1",
			DagName: dag.Name, StepName: "ask",
		},
		Connection: "docs",
	})
	require.NoError(t, err)
	require.Nil(t, listed.GetError())
	assert.Equal(t, docs.ID, listed.GetConnectionId())
	assert.Equal(t, []string{"search"}, toolNames(listed))
}

// The coordinator refuses a listing with connection_forbidden for a caller
// without the attempt's lease or claim token, a step that does not name the
// connection, a step that the attempt does not report running, a step of a
// child DAG in the process of its parent, and a server on the coordinator's
// host, and while connections are off. Without a gateway it refuses with
// gateway_unavailable.
func TestMCPGatewayRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		opts    mcpRunOptions
		caller  func(*coordinatorv1.MCPCaller)
		steps   map[string]ir.NodeStatus
		conn    string
		outcome runctx.MCPOutcome
		message string
	}{
		{name: "WrongClaimToken", caller: func(c *coordinatorv1.MCPCaller) { c.ClaimToken = "claim-2" }, outcome: runctx.MCPConnectionForbidden},
		{name: "OtherWorker", caller: func(c *coordinatorv1.MCPCaller) { c.WorkerId = "worker-2" }, outcome: runctx.MCPConnectionForbidden},
		{name: "OtherStep", caller: func(c *coordinatorv1.MCPCaller) { c.StepName = "plain" }, outcome: runctx.MCPConnectionForbidden,
			message: `does not name the connection "docs" in mcp_servers`},
		{name: "NoStep", caller: func(c *coordinatorv1.MCPCaller) { c.StepName = "missing" }, outcome: runctx.MCPConnectionForbidden,
			message: `has no step "missing"`},
		{name: "StepEnded", steps: map[string]ir.NodeStatus{"ask": ir.NodeSucceeded}, outcome: runctx.MCPConnectionForbidden,
			message: `reports no running step "ask"`},
		{name: "StepNotStarted", steps: map[string]ir.NodeStatus{"ask": ir.NodeNotStarted}, outcome: runctx.MCPConnectionForbidden,
			message: `reports no running step "ask"`},
		{name: "ChildInProcess", caller: func(c *coordinatorv1.MCPCaller) { c.DagName = "child" }, outcome: runctx.MCPConnectionForbidden,
			message: "worker_selector"},
		{name: "LocalServer", caller: func(c *coordinatorv1.MCPCaller) { c.StepName = "local" }, conn: "local",
			outcome: runctx.MCPConnectionForbidden, message: "is local to the host that dials it"},
		{name: "ConnectionsOff", opts: mcpRunOptions{connectionsOff: true}, outcome: runctx.MCPConnectionForbidden},
		{name: "NoGateway", opts: mcpRunOptions{noGateway: true}, outcome: runctx.MCPGatewayUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newMCPRun(t, tt.opts)
			coordinator.SetMCPStepWaitForTest(r.handler, 50*time.Millisecond)
			if tt.steps != nil {
				r.writeStatus(t, ir.NodeRunning, tt.steps, nil)
			}
			conn := tt.conn
			if conn == "" {
				conn = "docs"
			}
			resp := r.list(t, r.as(tt.caller), conn, "")
			require.NotNil(t, resp.GetError())
			assert.Equal(t, string(tt.outcome), resp.GetError().GetOutcome())
			assert.Contains(t, resp.GetError().GetMessage(), tt.message)
			assert.Empty(t, resp.GetTools())
			assert.Equal(t, string(tt.outcome), r.call(t, r.as(tt.caller), "search").GetError().GetOutcome())
			assert.Empty(t, r.gateway.sent())
		})
	}
}

// Steps of one name get the tools that all of them offer, unattended where
// all of them let it run so, since a request cannot tell which one sent
// it. Steps of one name that name a tool that another does not offer fail
// the listing.
func TestMCPGatewayStepsOfOneName(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})

	assert.Equal(t, []string{"search", "read+unattended"}, toolNames(r.list(t, r.step("dup"), "docs", "")))
	assert.Nil(t, r.call(t, r.step("dup"), "read").GetError())
	assert.Equal(t, string(runctx.MCPApprovalRequired), r.call(t, r.step("dup"), "search").GetError().GetOutcome())
	assert.Equal(t, string(runctx.MCPToolNotOffered), r.call(t, r.step("dup"), "delete").GetError().GetOutcome())
	assert.Equal(t, []string{`dup read {"q":"notes"}`}, r.gateway.sent())

	assert.Equal(t, []string{"search"}, toolNames(r.list(t, r.step("pick"), "docs", "")))
	clash := r.list(t, r.step("clash"), "docs", "")
	require.NotNil(t, clash.GetError())
	assert.Contains(t, clash.GetError().GetMessage(), `the steps named "clash" do not all offer the tool "read"`)
}

// A handler that runs serves its requests while a finished step of its name
// does not, and a step whose start the worker reports late gets its listing
// once the report comes.
func TestMCPGatewayRunningStep(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})
	fin := r.dag.HandlerOn.Abort
	r.writeStatus(t, ir.NodeRunning, map[string]ir.NodeStatus{"fin": ir.NodeSucceeded}, &ir.Node{Step: *fin, Status: ir.NodeRunning})
	assert.Nil(t, r.list(t, r.step("fin"), "docs", "").GetError())

	r.writeStatus(t, ir.NodeRunning, map[string]ir.NodeStatus{"ask": ir.NodeNotStarted}, nil)
	r.requireListedOnceReported(t)
}

// The steps in the status of a retry that no worker reported yet are those of
// the retried run, so a step that failed there can still start.
func TestMCPGatewayUnreportedRetry(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})
	require.NoError(t, r.attempt.Write(context.Background(), ir.DAGRunStatus{
		Name: r.dag.Name, DAGRunID: "run-1", AttemptID: r.attempt.ID(), AttemptKey: r.caller.AttemptKey,
		Status: ir.NotStarted, Nodes: []*ir.Node{{Step: r.dag.Steps[0], Status: ir.NodeFailed}},
	}))
	r.requireListedOnceReported(t)
}

// requireListedOnceReported requires that a listing of the step ask waits
// until the worker reports that the step runs.
func (r *mcpRun) requireListedOnceReported(t *testing.T) {
	t.Helper()
	listed := make(chan *coordinatorv1.ListMCPToolsResponse, 1)
	go func() {
		resp, _ := r.handler.ListMCPTools(context.Background(), &coordinatorv1.ListMCPToolsRequest{Caller: r.caller, Connection: "docs"})
		listed <- resp
	}()
	time.Sleep(100 * time.Millisecond)
	r.writeStatus(t, ir.NodeRunning, nil, nil)
	select {
	case resp := <-listed:
		assert.Nil(t, resp.GetError())
	case <-time.After(10 * time.Second):
		t.Fatal("the listing did not end")
	}
}

// The CLI of an agent.run or a harness.run step reaches the gateway of its
// attempt on the worker, which lists and calls through the coordinator under
// the policy of the step (Spec 095 "On a Worker").
func TestMCPGatewayCLISteps(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})
	for _, step := range []string{"agent", "review"} {
		assert.Equal(t, []string{"search+unattended", "read", "delete"}, toolNames(r.list(t, r.step(step), "docs", "")), step)
		assert.Nil(t, r.call(t, r.step(step), "search").GetError(), step)
		assert.Equal(t, string(runctx.MCPApprovalRequired), r.call(t, r.step(step), "delete").GetError().GetOutcome(), step)
	}
	assert.Equal(t, []string{`agent search {"q":"notes"}`, `review search {"q":"notes"}`}, r.gateway.sent())
}

// A step of a foreach body serves its requests while its foreach step runs,
// since the items' status stays on the worker.
func TestMCPGatewayForeachBody(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})
	coordinator.SetMCPStepWaitForTest(r.handler, 50*time.Millisecond)
	assert.Equal(t, []string{"search+unattended", "read", "delete"}, toolNames(r.list(t, r.step("each"), "docs", "")))
	assert.Nil(t, r.call(t, r.step("each"), "search").GetError())

	r.writeStatus(t, ir.NodeRunning, map[string]ir.NodeStatus{"loop": ir.NodeSucceeded}, nil)
	assert.Equal(t, string(runctx.MCPConnectionForbidden), r.list(t, r.step("each"), "docs", "").GetError().GetOutcome())
}

// A call or a check of a connection that was removed, or replaced by one of
// another provider, gets connection_changed rather than the refusal of the
// connection that now has the name.
func TestMCPGatewayConnectionChanged(t *testing.T) {
	t.Parallel()
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprintf("Replaced=%v", replace), func(t *testing.T) {
			t.Parallel()
			r := newMCPRun(t, mcpRunOptions{})
			ctx := context.Background()
			require.NoError(t, r.conns.Delete(ctx, r.docs.Key()))
			if replace {
				_, err := r.conns.Create(ctx, &connection.Connection{
					Namespace: namespace.DefaultName, Name: "docs", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
					Model: &connection.ModelSettings{Preset: "anthropic", Protocols: map[connection.Protocol]connection.ModelProtocol{
						connection.ProtocolAnthropicMessages: {Origin: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
					}},
				})
				require.NoError(t, err)
			}
			assert.Equal(t, string(runctx.MCPConnectionChanged), r.call(t, r.caller, "search").GetError().GetOutcome())
			assert.Equal(t, string(runctx.MCPConnectionChanged), r.check(t, 3).GetError().GetOutcome())
			assert.Empty(t, r.gateway.sent())
		})
	}
}

// A catalog over the page size comes in pages of at most 4 MiB, all fields
// included, and a listing whose catalog changes between its pages starts
// again.
func TestMCPGatewayPages(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})
	description := strings.Repeat("d", 60<<10)
	var tools []connection.Tool
	for i := range 160 {
		tools = append(tools, connection.Tool{Name: fmt.Sprintf("tool%d", i), Description: description, Hash: "h"})
	}
	listedAt := time.Now()
	r.gateway.update(func(g *fakeMCPGateway) {
		g.catalog = connection.Catalog{ListedAt: listedAt, Generation: 3, Tools: tools}
		g.account = strings.Repeat("a", 512<<10)
	})

	var names []string
	cursor, pages := "", 0
	for {
		resp := r.list(t, r.step("all"), "docs", cursor)
		require.Nil(t, resp.GetError())
		require.False(t, resp.GetRestart())
		assert.LessOrEqual(t, proto.Size(resp), 4<<20)
		assert.Equal(t, cursor == "", resp.GetAccount() != "", "only the first page has the account")
		for _, tool := range resp.GetTools() {
			names = append(names, tool.GetName())
		}
		pages++
		if cursor = resp.GetNextCursor(); cursor == "" {
			break
		}
	}
	require.Len(t, names, len(tools))
	assert.Equal(t, "tool159", names[159])
	assert.Equal(t, 3, pages)

	first := r.list(t, r.step("all"), "docs", "")
	require.NotEmpty(t, first.GetNextCursor())
	r.gateway.update(func(g *fakeMCPGateway) { g.catalog.ListedAt = listedAt.Add(time.Minute) })
	assert.True(t, r.list(t, r.step("all"), "docs", first.GetNextCursor()).GetRestart())

	// An account or a tool that cannot fit in a page fails the listing.
	r.gateway.update(func(g *fakeMCPGateway) { g.account = strings.Repeat("a", 4<<20) })
	tooLarge := r.list(t, r.step("all"), "docs", "")
	assert.Equal(t, string(runctx.MCPResultTooLarge), tooLarge.GetError().GetOutcome())
	assert.Contains(t, tooLarge.GetError().GetMessage(), "the account")
	r.gateway.update(func(g *fakeMCPGateway) {
		g.account = ""
		g.catalog.Tools = []connection.Tool{{Name: "huge", Description: strings.Repeat("d", 4<<20), Hash: "h"}}
	})
	tooLarge = r.list(t, r.step("all"), "docs", "")
	assert.Equal(t, string(runctx.MCPResultTooLarge), tooLarge.GetError().GetOutcome())
	assert.Contains(t, tooLarge.GetError().GetMessage(), `the tool "huge"`)
}

// The first page of a listing carries the account that the gateway reads
// for the catalog's generation, and none when the gateway reads none.
func TestMCPGatewayAccount(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})
	r.gateway.update(func(g *fakeMCPGateway) { g.account = "bot *******" })
	assert.Equal(t, "bot *******", r.list(t, r.caller, "docs", "").GetAccount())

	r.gateway.update(func(g *fakeMCPGateway) { g.account = "" })
	assert.Empty(t, r.list(t, r.caller, "docs", "").GetAccount())
}

// A call ends with connection_forbidden when its step ends while it runs,
// and a call that waited for its turn is refused, and not sent, when the
// step ended meanwhile.
func TestMCPGatewayStepEndsDuringCall(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{recheck: 20 * time.Millisecond})
	block := make(chan struct{})
	r.gateway.update(func(g *fakeMCPGateway) { g.block = block })
	answered := make(chan *coordinatorv1.CallMCPToolResponse, 1)
	go func() {
		resp, _ := r.handler.CallMCPTool(context.Background(), r.callRequest(r.caller, "search"))
		answered <- resp
	}()
	require.Eventually(t, func() bool { return len(r.gateway.sent()) == 1 }, 5*time.Second, 10*time.Millisecond)
	r.writeStatus(t, ir.NodeSucceeded, nil, nil)
	select {
	case resp := <-answered:
		assert.Equal(t, string(runctx.MCPConnectionForbidden), resp.GetError().GetOutcome())
	case <-time.After(10 * time.Second):
		t.Fatal("the call did not end with its step")
	}
}

// A call queued behind another is checked again when its turn comes.
func TestMCPGatewayQueuedCall(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})
	block := make(chan struct{})
	r.gateway.update(func(g *fakeMCPGateway) { g.block = block })
	answers := make(chan *coordinatorv1.CallMCPToolResponse, 2)
	send := func() {
		resp, _ := r.handler.CallMCPTool(context.Background(), r.callRequest(r.caller, "search"))
		answers <- resp
	}
	go send()
	require.Eventually(t, func() bool { return len(r.gateway.sent()) == 1 }, 5*time.Second, 10*time.Millisecond)
	go send()
	// The second call passed its first checks and waits for its turn.
	time.Sleep(200 * time.Millisecond)
	r.writeStatus(t, ir.NodeSucceeded, nil, nil)
	close(block)

	var outcomes []string
	for range 2 {
		select {
		case resp := <-answers:
			outcomes = append(outcomes, resp.GetError().GetOutcome())
		case <-time.After(10 * time.Second):
			t.Fatal("a call did not end")
		}
	}
	assert.ElementsMatch(t, []string{"", string(runctx.MCPConnectionForbidden)}, outcomes)
	assert.Len(t, r.gateway.sent(), 1)
}

// A call that the storage fails to recheck ends, but the attempt keeps its
// state: a later call still removes the tokens that earlier calls sent.
func TestMCPGatewayStorageFailure(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{recheck: 20 * time.Millisecond})
	block := make(chan struct{})
	r.gateway.update(func(g *fakeMCPGateway) { g.echo, g.block = true, block })
	answered := make(chan *coordinatorv1.CallMCPToolResponse, 1)
	go func() {
		resp, _ := r.handler.CallMCPTool(context.Background(), r.callRequest(r.caller, "search"))
		answered <- resp
	}()
	require.Eventually(t, func() bool { return len(r.gateway.sent()) == 1 }, 5*time.Second, 10*time.Millisecond)
	// Three reads in a row fail, so the watch of the call ends it.
	r.leases.fail(3)
	select {
	case resp := <-answered:
		assert.Equal(t, string(runctx.MCPConnectionForbidden), resp.GetError().GetOutcome())
	case <-time.After(10 * time.Second):
		t.Fatal("the call did not end")
	}
	r.gateway.update(func(g *fakeMCPGateway) { g.block = nil })

	called := r.call(t, r.caller, "search")
	require.Nil(t, called.GetError())
	assert.Equal(t, "******* *******", called.GetText(), "token-1 of the ended call stays removed")
	started, ended := r.gateway.counts()
	assert.Equal(t, 1, started)
	assert.Zero(t, ended)
}

// The coordinator keeps the gateway's attempt of each step and connection,
// which keeps the tokens that it sent removed, from the first request of
// the attempt until the attempt's lease is gone.
func TestMCPGatewayAttemptState(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})
	coordinator.SetMCPAttemptCheckForTest(r.handler, 20*time.Millisecond)

	require.Nil(t, r.list(t, r.caller, "docs", "").GetError())
	require.Nil(t, r.call(t, r.step("dup"), "read").GetError())
	time.Sleep(100 * time.Millisecond)
	require.Nil(t, r.call(t, r.caller, "search").GetError())
	started, ended := r.gateway.counts()
	assert.Equal(t, 2, started, "one attempt for each step and connection")
	assert.Zero(t, ended)

	require.NoError(t, r.leases.Delete(context.Background(), r.caller.AttemptKey))
	require.Eventually(t, func() bool { _, ended := r.gateway.counts(); return ended == 2 }, 5*time.Second, 20*time.Millisecond)
}

// A call whose answer is over 8 MiB gets result_too_large, a failed call
// that the server may have received is marked dispatched, and a listing or
// a call that dials an address of the coordinator's host gets
// connection_forbidden.
func TestMCPGatewayCallFailures(t *testing.T) {
	t.Parallel()
	r := newMCPRun(t, mcpRunOptions{})
	r.gateway.update(func(g *fakeMCPGateway) { g.result = strings.Repeat("x", 8<<20) })
	assert.Equal(t, string(runctx.MCPResultTooLarge), r.call(t, r.caller, "search").GetError().GetOutcome())

	// A failure after the call was sent says so.
	r.gateway.update(func(g *fakeMCPGateway) {
		g.result, g.callErr = "", &runctx.MCPCallError{Outcome: runctx.MCPUpstreamUnavailable, Text: "reset", Dispatched: true}
	})
	failed := r.call(t, r.caller, "search").GetError()
	assert.Equal(t, string(runctx.MCPUpstreamUnavailable), failed.GetOutcome())
	assert.True(t, failed.GetDispatched())

	refused := fmt.Errorf("connection %q: %w", "docs", mcpprobe.ErrAddressRefused)
	r.gateway.update(func(g *fakeMCPGateway) { g.result, g.callErr, g.listErr = "", refused, refused })
	assert.Equal(t, string(runctx.MCPConnectionForbidden), r.call(t, r.caller, "search").GetError().GetOutcome())
	assert.Equal(t, string(runctx.MCPConnectionForbidden), r.list(t, r.caller, "docs", "").GetError().GetOutcome())
}

// The dialer of the coordinator's MCP gateway refuses a name or an address
// of its own host.
func TestDialMCPServerLocal(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	for _, host := range []string{"127.0.0.1", "localhost"} {
		conn, err := coordinator.DialMCPServer(context.Background(), "tcp", net.JoinHostPort(host, port))
		if conn != nil {
			_ = conn.Close()
		}
		assert.True(t, errors.Is(err, mcpprobe.ErrAddressRefused), "%s: %v", host, err)
	}
}
