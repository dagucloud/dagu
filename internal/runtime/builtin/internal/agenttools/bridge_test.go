// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// childRuns stands in for the runner of child runs. It records each run and
// answers with the outputs of the DAG, no output for the DAG "quiet", or a
// failure for the DAG "boom", each naming the attempt testAttempt that the
// run lookup reads back when the request asks to confirm the record. With loadErr, it refuses each run before its launch, as
// a child that fails to load, and with noRecord it answers a failure whose
// status the lookup cannot read, as a child that stopped before it wrote
// one. A run
// waits while hold is set, until its context ends or hold is closed; with
// stubborn, only until hold is closed. A cancel waits for cancelHold when set.
type childRuns struct {
	mu         sync.Mutex
	runs       []childRun
	runIDs     []string
	hold       chan struct{}
	stubborn   bool
	cancelHold chan struct{}
	loadErr    error
	noRecord   bool

	running, peak atomic.Int32
}

type childRun struct {
	dag, params string
	// selector is the worker selector that the child run is dispatched with.
	selector map[string]string
	// workDir is the work directory that the parent gives the child run.
	workDir string
	// definition is the text of the definition that the child run loads,
	// baseConfig its base config, location its file and sourceFile the file
	// its relative paths resolve against.
	definition, baseConfig, location, sourceFile string
}

func (c *childRuns) ShouldRun(context.Context, executor.SubWorkflowRequest) bool { return true }

func (c *childRuns) Run(ctx context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	now := c.running.Add(1)
	defer c.running.Add(-1)
	for seen := c.peak.Load(); now > seen && !c.peak.CompareAndSwap(seen, now); seen = c.peak.Load() {
	}
	c.mu.Lock()
	c.runs = append(c.runs, childRun{dag: req.DAG.Name, params: req.Params, selector: req.WorkerSelector, workDir: req.WorkDir, definition: string(req.DAG.YamlData),
		baseConfig: string(req.DAG.BaseConfigData), location: req.DAG.Location, sourceFile: req.DAG.SourceFile})
	c.runIDs = append(c.runIDs, req.RunID)
	hold := c.hold
	c.mu.Unlock()
	if c.loadErr != nil {
		return nil, c.loadErr
	}
	switch {
	case hold != nil && c.stubborn:
		<-hold
	case hold != nil:
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	switch {
	case c.noRecord:
		return &ir.RunStatus{Name: req.DAG.Name, DAGRunID: req.RunID, Status: ir.Failed}, errors.New("missing dependency")
	case req.DAG.Name == "boom":
		return &ir.RunStatus{Name: req.DAG.Name, DAGRunID: req.RunID, Status: ir.Failed, AttemptID: confirmed(req)}, nil
	case req.DAG.Name == "quiet":
		return &ir.RunStatus{Name: req.DAG.Name, DAGRunID: req.RunID, Status: ir.Succeeded, AttemptID: confirmed(req)}, nil
	}
	return &ir.RunStatus{Name: req.DAG.Name, DAGRunID: req.RunID, Status: ir.Succeeded,
		Outputs: map[string]string{"answer": "42"}, AttemptID: confirmed(req)}, nil
}

// confirmed returns testAttempt when req asks to confirm the record of the
// run, as the local runner does, and "" otherwise.
func confirmed(req executor.SubWorkflowRequest) string {
	if req.ConfirmRecord {
		return testAttempt
	}
	return ""
}

func (*childRuns) Retry(context.Context, executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	return nil, nil
}

func (c *childRuns) Cancel(context.Context, executor.SubWorkflowCancelRequest) error {
	if c.cancelHold != nil {
		<-c.cancelHold
	}
	return nil
}

func (c *childRuns) recorded() []childRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]childRun(nil), c.runs...)
}

const (
	// relaySecret stands for the relay secret of the attempt.
	relaySecret = "relay-secret-value"
	// testAttempt is the attempt that records each child run of childRuns.
	testAttempt = "attempt-1"
	// parentFile is the file of the parent DAG, which defines its tools too.
	parentFile = "/srv/dags/parent.yaml"
)

// definedDAG is a tool DAG with the text of its definition, which a child
// run of the bridge loads.
func definedDAG(name, description string, params ...string) *ir.DAG {
	dag := toolDAG(name, description, params...)
	dag.YamlData = []byte("name: " + name + "\nsteps:\n  - run: echo " + name + "\n")
	dag.SourceFile = parentFile
	dag.Location = os.DevNull
	return dag
}

// addedInput is the input that the CLI of the tests adds to each tool.
const addedInput = "wait_for_previous"

// startTestBridge starts a bridge for the local DAGs lookup, quiet and boom,
// as the tools of an agent step. The entry lookup fixes the input ID and
// leaves QUERY to the agent.
func startTestBridge(t *testing.T, runs *childRuns) *Bridge {
	t.Helper()
	bridge, _ := startTestBridgeWith(t, runs, 0, "", nil)
	return bridge
}

type identitySource struct{ target ir.IdentityTarget }

func (s identitySource) Token(context.Context, identity.TokenRequest) (*identity.Token, error) {
	return &identity.Token{Value: "header.payload.signature", Lifetime: 15 * time.Minute, Target: s.target}, nil
}

// inStep is a step whose action calls itself.
type inStep func(ctx context.Context) error

func (inStep) SetStdout(io.Writer)               {}
func (inStep) SetStderr(io.Writer)               {}
func (inStep) Kill(os.Signal) error              { return nil }
func (run inStep) Run(ctx context.Context) error { return run(ctx) }

// A call with a token of the step's identities is refused like one with a
// secret, since a child run records its params.
func TestBridgeRefusesIdentityToken(t *testing.T) {
	checked := false
	executor.RegisterExecutor("test-bridge-identity", func(context.Context, ir.Step) (executor.Executor, error) {
		return inStep(func(ctx context.Context) error {
			registry, err := BuildAgentToolRegistry(ctx, []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup", Params: map[string]ir.ToolParam{"QUERY": {FromAI: true}}}}, nil)
			if err != nil {
				return err
			}
			bridge, err := StartBridge(ctx, BridgeOptions{Registry: registry, Calls: &CallLog{}})
			if err != nil {
				return err
			}
			assert.True(t, bridge.holdsSecret("lookup", []byte(`{"QUERY":"Bearer header.payload.signature"}`)))
			assert.False(t, bridge.holdsSecret("lookup", []byte(`{"QUERY":"refund"}`)))
			checked = true
			return bridge.Close()
		}), nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { executor.UnregisterExecutor("test-bridge-identity") })

	target := ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example.com"}
	step := ir.Step{Name: "ask", ExecutorConfig: ir.ExecutorConfig{Type: "test-bridge-identity"}, Identities: []ir.Identity{{Target: &target}}}
	dag := &ir.DAG{Name: "parent", Steps: []ir.Step{step}, LocalDAGs: map[string]*ir.DAG{"lookup": definedDAG("lookup", "Look up a ticket", "QUERY")}}
	ctx := runtime.NewContext(executor.WithSubWorkflowRunner(t.Context(), &childRuns{}), dag, "run-1", "/tmp/log", runtime.WithIdentitySource(identitySource{target}))
	node := runtime.NewNode(step, runtime.NodeState{})
	require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
	require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
	require.NoError(t, node.Teardown())
	assert.True(t, checked)
}

// startTestBridgeWith is startTestBridge with the limit maxToolCalls and the
// tools of skills, which also returns the local DAGs of the run.
func startTestBridgeWith(t *testing.T, runs *childRuns, maxToolCalls int, skillsDir string, skills []ir.SkillEntry) (*Bridge, map[string]*ir.DAG) {
	t.Helper()

	locals := map[string]*ir.DAG{
		"lookup": definedDAG("lookup", "Look up a ticket", "ID", "QUERY"),
		"boom":   definedDAG("boom", "Always fails"),
		"quiet":  definedDAG("quiet", "Publishes nothing"),
	}
	base := executor.WithSubWorkflowRunner(context.Background(), runs)
	ctx := runctx.NewContext(base, &ir.DAG{Name: "parent", SourceFile: parentFile, LocalDAGs: locals}, "run-1", "/tmp/log",
		runctx.WithRootDAGRun(ir.NewDAGRunRef("parent", "run-1")), runctx.WithSkillsDir(skillsDir))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "ask"}))

	registry, err := BuildAgentToolRegistry(ctx, []ir.ToolEntry{
		{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup", Params: map[string]ir.ToolParam{"ID": {Value: "c-42"}, "QUERY": {FromAI: true}}},
		dagEntry("boom"),
		dagEntry("quiet"),
	}, skills)
	require.NoError(t, err)
	bridge, err := StartBridge(ctx, BridgeOptions{Registry: registry, MaxToolCalls: maxToolCalls,
		Secrets: []string{relaySecret}, DAGRunID: "run-1", Step: "ask", Calls: &CallLog{}, CLIInputs: []string{addedInput}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = bridge.Close() })
	return bridge, locals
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
// random bytes, and answers 401 to a request without the secret. Only a
// request with the secret counts as reaching the bridge.
func TestBridgeAuth(t *testing.T) {
	t.Parallel()

	first := startTestBridge(t, &childRuns{})
	second := startTestBridge(t, &childRuns{})
	assert.True(t, strings.HasPrefix(first.URL(), "http://127.0.0.1:"), first.URL())
	assert.True(t, strings.HasSuffix(first.URL(), BridgePath), first.URL())
	assert.Len(t, first.Secret(), 43, "32 bytes in base64url without padding")
	assert.NotEqual(t, first.Secret(), second.Secret())
	assert.NotContains(t, first.URL(), first.Secret())

	var lastSession string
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
		lastSession = resp.Header.Get("Mcp-Session-Id")
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusUnauthorized, post(""))
	assert.Equal(t, http.StatusUnauthorized, post(first.Secret()), "the scheme Bearer is required")
	assert.Equal(t, http.StatusUnauthorized, post("Bearer "+second.Secret()), "the secret of another attempt")
	assert.False(t, first.Reached(), "a refused request does not reach the bridge")
	assert.Equal(t, http.StatusOK, post("Bearer "+first.Secret()))
	assert.True(t, first.Reached())
	assert.False(t, second.Reached())
	assert.Empty(t, lastSession, "the bridge keeps no session")
}

// tools/list returns the catalog with the inputs that the entries leave to
// the agent. A call runs the DAG that the catalog checked as a child run, in
// a work directory of its own, with the fixed inputs and the arguments of the
// agent as its params, and returns the outputs as JSON, {} for none. An unknown tool, an argument for a fixed input and a
// failed child run give a result with isError true that holds no secret, and
// the bridge keeps serving. A call whose arguments hold a secret of the
// run or of the attempt is refused before it reaches a child run.
func TestBridgeCallsTheTools(t *testing.T) {
	t.Parallel()
	const refusedSecret = "tool call refused: the arguments hold a secret of the run or of the attempt"

	runs := &childRuns{}
	bridge := startTestBridge(t, runs)
	assert.Equal(t, []string{"lookup", "boom", "quiet"}, bridge.ToolNames())
	ctx, session := connect(t, bridge)

	listed, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, listed.Tools, 3)
	var lookup *mcpsdk.Tool
	for _, tool := range listed.Tools {
		if tool.Name == "lookup" {
			lookup = tool
		}
	}
	require.NotNil(t, lookup)
	assert.Equal(t, "Look up a ticket", lookup.Description)
	schema, err := json.Marshal(lookup.InputSchema)
	require.NoError(t, err)
	assert.NotContains(t, string(schema), `"ID"`, "a fixed input is not in the schema")
	assert.Contains(t, string(schema), `"QUERY"`, "an input left to the agent is in the schema")

	text, isError := call(t, ctx, session, "lookup", map[string]any{"QUERY": "refund"})
	assert.False(t, isError)
	assert.JSONEq(t, `{"answer":"42"}`, text)
	text, isError = call(t, ctx, session, "quiet", map[string]any{})
	assert.False(t, isError)
	assert.Equal(t, "{}", text)

	for _, tc := range []struct {
		name, tool string
		args       map[string]any
		want       string
	}{
		{"unknown tool", "hidden", nil, `tool "hidden" not found`},
		{"fixed input", "lookup", map[string]any{"ID": "other"}, `tool "lookup" has no input "ID"`},
		{"bridge secret", "lookup", map[string]any{"QUERY": bridge.Secret()}, refusedSecret},
		{"relay secret in a name", "lookup", map[string]any{"x" + relaySecret: "1"}, refusedSecret},
		{"relay secret deep in a value", "lookup", map[string]any{"QUERY": map[string]any{"q": relaySecret}}, refusedSecret},
		{"failed child run", "boom", nil, "Tool execution failed with status: failed"},
	} {
		text, isError := call(t, ctx, session, tc.tool, tc.args)
		assert.True(t, isError, tc.name)
		assert.Equal(t, tc.want, text, tc.name)
	}
	text, isError = call(t, ctx, session, "x"+relaySecret, nil)
	assert.True(t, isError)
	assert.NotContains(t, text, relaySecret, "an unknown name is masked")

	recorded := runs.recorded()
	require.Len(t, recorded, 3, "a refused call starts no child run")
	assert.Equal(t, childRun{dag: "lookup", params: `{"ID":"c-42","QUERY":"refund"}`,
		definition: "name: lookup\nsteps:\n  - run: echo lookup\n", baseConfig: "{}\n", sourceFile: parentFile}, recorded[0])
	assert.Equal(t, "boom", recorded[2].dag)

	runs.mu.Lock()
	ids := runs.runIDs
	runs.mu.Unlock()
	assert.Equal(t, []ir.SubDAGRun{{DAGRunID: ids[0], DAGName: "lookup"}, {DAGRunID: ids[1], DAGName: "quiet"}, {DAGRunID: ids[2], DAGName: "boom"}},
		bridge.SubRuns(), "the record names the child run of each call, with no input value")

	// The check reads the decoded arguments and the params of the child run,
	// so the layout of the JSON text does not change it: a secret that only
	// a layout spells refuses neither layout.
	bridge.masker.Add(" : ")
	callRaw := func(raw string) *mcpsdk.CallToolResult {
		t.Helper()
		result, err := bridge.handleCall(ctx, &mcpsdk.CallToolRequest{Params: &mcpsdk.CallToolParamsRaw{Name: "lookup", Arguments: json.RawMessage(raw)}})
		require.NoError(t, err, raw)
		return result
	}
	for _, raw := range []string{`{"QUERY":"t-1"}`, `{"QUERY" : "t-1"}`} {
		assert.False(t, callRaw(raw).IsError, raw)
	}
	assert.True(t, callRaw(`{"QUERY":"t : 1"}`).IsError, "a decoded value that holds the secret is refused")
}

// The CLI can pass an input that it adds to each tool. The bridge drops it,
// so the call runs with the inputs of its tool.
func TestBridgeDropsCLIInputs(t *testing.T) {
	t.Parallel()

	runs := &childRuns{}
	bridge := startTestBridge(t, runs)
	ctx, session := connect(t, bridge)
	text, isError := call(t, ctx, session, "lookup", map[string]any{"QUERY": "refund", addedInput: true})
	assert.False(t, isError, text)
	recorded := runs.recorded()
	require.Len(t, recorded, 1)
	assert.Equal(t, `{"ID":"c-42","QUERY":"refund"}`, recorded[0].params)
}

// The bridge serves the tools of skills after the DAG tools. A call reads the
// skill and the file that its arguments name and starts no child run; a skill
// or a file that the step does not have gives an error result. The text of a
// file comes back as written, also one that reads like the result of a DAG
// tool with no output or with a failed child run (Spec 091 §The provider
// codex).
func TestBridgeServesSkills(t *testing.T) {
	t.Parallel()

	guide, empty, failed := "Say please.", noOutputsText, failedRunText+"failed"
	runs := &childRuns{}
	dir := t.TempDir()
	tone := writeSkill(t, dir, "tone", "Be kind.", map[string]string{
		"references/guide.md": guide, "references/empty.md": empty, "references/failed.md": failed,
	})
	bridge, _ := startTestBridgeWith(t, runs, 0, dir, []ir.SkillEntry{tone})
	assert.Equal(t, []string{"lookup", "boom", "quiet", LoadSkillToolName, ReadSkillFileToolName}, bridge.ToolNames())
	ctx, session := connect(t, bridge)

	text, isError := call(t, ctx, session, LoadSkillToolName, map[string]any{"name": "tone"})
	assert.False(t, isError, text)
	assert.Contains(t, text, "<skill_content name=\"tone\">\nBe kind.")
	assert.Contains(t, text, "<file>references/guide.md</file>")
	text, isError = call(t, ctx, session, ReadSkillFileToolName, map[string]any{"name": "tone", "path": "references/guide.md"})
	assert.False(t, isError, text)
	assert.Equal(t, guide, text)
	for path, want := range map[string]string{"references/empty.md": empty, "references/failed.md": failed} {
		text, isError = call(t, ctx, session, ReadSkillFileToolName, map[string]any{"name": "tone", "path": path})
		assert.False(t, isError, path)
		assert.Equal(t, want, text, path)
	}

	text, isError = call(t, ctx, session, LoadSkillToolName, map[string]any{"name": "other"})
	assert.True(t, isError)
	assert.Equal(t, `skill "other" is not available; available skills: tone`, text)
	text, isError = call(t, ctx, session, ReadSkillFileToolName, map[string]any{"name": "tone", "path": "SKILL.md"})
	assert.True(t, isError)
	assert.Contains(t, text, `the skill "tone" has no file "SKILL.md"`)

	load := agentcli.Call{Server: agentcli.BridgeServer, Tool: LoadSkillToolName}
	read := agentcli.Call{Server: agentcli.BridgeServer, Tool: ReadSkillFileToolName}
	assert.Equal(t, []agentcli.Call{load, read, read, read, load, read}, bridge.log.Calls())
	assert.Empty(t, runs.recorded(), "a tool of skills starts no child run")
	assert.Empty(t, bridge.SubRuns())
}

// A call runs the definition that the catalog checked, also when the DAG of
// the name changes after the bridge started: the checked text with no file to
// read again, with relative paths of the file where it was written, and with
// its base config, an empty one when it had none, so that no base config file
// that appears later applies.
func TestBridgeRunsTheCheckedDefinition(t *testing.T) {
	t.Parallel()

	runs := &childRuns{}
	bridge, locals := startTestBridgeWith(t, runs, 0, "", nil)
	changed := definedDAG("lookup", "Changed")
	changed.YamlData = []byte("name: lookup\nsteps:\n  - action: human.task\n")
	locals["lookup"] = changed
	ctx, session := connect(t, bridge)

	_, isError := call(t, ctx, session, "lookup", nil)
	require.False(t, isError)
	recorded := runs.recorded()
	require.Len(t, recorded, 1)
	assert.Equal(t, "name: lookup\nsteps:\n  - run: echo lookup\n", recorded[0].definition)
	assert.Empty(t, recorded[0].location)
	assert.Equal(t, parentFile, recorded[0].sourceFile)
	assert.Equal(t, "{}\n", recorded[0].baseConfig)
}

// Close stops the listener while the stop of a child run still waits for its
// cleanup, and returns once that stop ends.
func TestBridgeCloseDrainsBesideTheChildStop(t *testing.T) {
	t.Parallel()

	runs := &childRuns{hold: make(chan struct{}), stubborn: true, cancelHold: make(chan struct{})}
	bridge := startTestBridge(t, runs)
	ctx, session := connect(t, bridge)
	go func() { _, _ = session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "lookup"}) }()
	require.Eventually(t, func() bool { return runs.running.Load() == 1 }, 10*time.Second, 5*time.Millisecond)

	closed := make(chan error, 1)
	go func() { closed <- bridge.Close() }()
	select {
	case <-bridge.served:
	case <-time.After(10 * time.Second):
		t.Fatal("the listener did not stop while the child stop waited")
	}
	select {
	case <-closed:
		t.Fatal("Close returned before the child stop ended")
	default:
	}
	close(runs.cancelHold)
	close(runs.hold)
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("Close did not return")
	}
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

// A call whose child run wrote no status that the run lookup can read gets
// an error result and leaves no child run in the record: a child that
// refuses a fixed input when it loads, and a child that stops before its
// first status, such as one with a missing file in dependencies or with no
// history.
func TestBridgeRecordsOnlyLaunchedRuns(t *testing.T) {
	t.Parallel()

	for name, runs := range map[string]*childRuns{
		"refused before launch": {loadErr: errors.New("invalid params")},
		"missing dependency":    {noRecord: true},
	} {
		bridge := startTestBridge(t, runs)
		ctx, session := connect(t, bridge)

		_, isError := call(t, ctx, session, "lookup", nil)
		assert.True(t, isError, name)
		assert.Empty(t, bridge.SubRuns(), name)
	}
}

// The limit of max_tool_calls replaces the default: a call over it gets an
// error result that names the limit and starts no child run, and the bridge
// goes on answering. The bridge records the name of every call it admits.
func TestBridgeMaxToolCalls(t *testing.T) {
	t.Parallel()

	runs := &childRuns{}
	bridge, _ := startTestBridgeWith(t, runs, 2, "", nil)
	ctx, session := connect(t, bridge)

	for range 2 {
		_, isError := call(t, ctx, session, "lookup", nil)
		require.False(t, isError)
	}
	text, isError := call(t, ctx, session, "lookup", nil)
	assert.True(t, isError)
	assert.Equal(t, "tool call refused: the attempt reached the limit of 2 tool calls", text)
	_, isError = call(t, ctx, session, "nothing", nil)
	assert.True(t, isError)
	assert.Len(t, runs.recorded(), 2)
	assert.Len(t, bridge.SubRuns(), 2)
	lookup := agentcli.Call{Server: agentcli.BridgeServer, Tool: "lookup"}
	assert.Equal(t, []agentcli.Call{lookup, lookup, lookup, {Server: agentcli.BridgeServer, Tool: "nothing"}}, bridge.log.Calls(),
		"the record has each call, a refused one included")
	listed, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	assert.Len(t, listed.Tools, 3)
}

// Close ends an open call and its child run, and returns once no listener
// remains. A request after Close gets no answer of the bridge.
func TestBridgeClose(t *testing.T) {
	t.Parallel()

	runs := &childRuns{hold: make(chan struct{})}
	bridge := startTestBridge(t, runs)
	ctx, session := connect(t, bridge)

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
	requireStoppedServing(t, bridge)
}

// Close answers 401 to a request that has the secret and still sends its
// body, and stops the listener.
func TestBridgeCloseAnswersAnOpenRequest(t *testing.T) {
	t.Parallel()

	bridge := startTestBridge(t, &childRuns{})
	address := strings.TrimSuffix(strings.TrimPrefix(bridge.URL(), "http://"), BridgePath)
	conn, err := net.Dial("tcp", address)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = io.WriteString(conn, "POST "+BridgePath+" HTTP/1.1\r\nHost: "+address+"\r\nAuthorization: Bearer "+bridge.Secret()+
		"\r\nContent-Type: application/json\r\nAccept: application/json, text/event-stream\r\nContent-Length: 1000\r\n\r\n{\"jsonrpc\"")
	require.NoError(t, err)
	// The bridge has the request once it tracks it as active.
	require.Eventually(t, func() bool { return activeConns(bridge) > 0 }, 10*time.Second, 5*time.Millisecond)

	require.NoError(t, bridge.Close())
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	requireStoppedServing(t, bridge)
}

// requireStoppedServing checks that the bridge no longer serves: its Serve
// returns only once its listener is closed. A test does not bind the
// released port instead, which a parallel test can take.
func requireStoppedServing(t *testing.T, b *Bridge) {
	t.Helper()
	select {
	case <-b.served:
	default:
		t.Fatal("the listener of the bridge remains")
	}
}

func activeConns(b *Bridge) int {
	b.connMu.Lock()
	defer b.connMu.Unlock()
	active := 0
	for _, state := range b.conns {
		if state == http.StateActive {
			active++
		}
	}
	return active
}
