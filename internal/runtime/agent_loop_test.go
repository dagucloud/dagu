// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/cmn/collections"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/llm"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/agentloop"
	"github.com/dagucloud/dagu/v3/internal/runtime/runstate"
	"github.com/dagucloud/dagu/v3/internal/runtime/runstate/memstore"
	"github.com/dagucloud/dagu/v3/internal/runtime/transform"
	secretref "github.com/dagucloud/dagu/v3/internal/secret/ref"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "github.com/dagucloud/dagu/v3/internal/llm/allproviders"
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin"
)

// turn is one scripted agent decision returned by the fake model.
type turn struct {
	// tool and args produce a tool call; leave tool empty to answer with prose.
	tool    string
	args    map[string]any
	calls   []scriptedToolCall
	content string
}

type scriptedToolCall struct {
	tool string
	args map[string]any
}

// fakeModel serves the OpenAI-compatible chat completions API, replying with a
// fixed script of decisions so the agent loop can be driven deterministically.
type fakeModel struct {
	mu                     sync.Mutex
	turns                  []turn
	calls                  int
	requests               int
	contextFailureRequests map[int]bool
	failureStatus          int
	failureFromRequest     int
	promptTokens           int
	system                 string
	authorization          string
	toolResults            []string
	toolResultIDs          []string
}

// lastSystemPrompt returns the system message of the most recent request.
func (m *fakeModel) lastSystemPrompt() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.system
}

// observations returns the tool results carried by the most recent request,
// which is the whole transcript the agent had built by that point.
func (m *fakeModel) observations() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.toolResults...)
}

func (m *fakeModel) observationIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.toolResultIDs...)
}

// lastAuthorization returns the Authorization header of the most recent
// request, which carries the model key.
func (m *fakeModel) lastAuthorization() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.authorization
}

// captureSystem records the system message, the tool results and the
// Authorization header of a request.
func (m *fakeModel) captureSystem(r *http.Request) {
	m.mu.Lock()
	m.authorization = r.Header.Get("Authorization")
	m.mu.Unlock()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	var req struct {
		Messages []struct {
			Role       string `json:"role"`
			Content    string `json:"content"`
			ToolCallID string `json:"tool_call_id"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.toolResults = m.toolResults[:0]
	m.toolResultIDs = m.toolResultIDs[:0]
	for _, msg := range req.Messages {
		switch msg.Role {
		case "system":
			m.system = msg.Content
		case "tool":
			m.toolResults = append(m.toolResults, msg.Content)
			m.toolResultIDs = append(m.toolResultIDs, msg.ToolCallID)
		}
	}
}

func (m *fakeModel) next() (turn, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls >= len(m.turns) {
		return turn{}, false
	}
	t := m.turns[m.calls]
	m.calls++
	return t, true
}

func (m *fakeModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *fakeModel) requestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests
}

func (m *fakeModel) failContextOnRequests(requests ...int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.contextFailureRequests == nil {
		m.contextFailureRequests = make(map[int]bool)
	}
	for _, request := range requests {
		m.contextFailureRequests[request] = true
	}
}

func (m *fakeModel) failWithStatusFromRequest(status, request int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failureStatus = status
	m.failureFromRequest = request
}

func (m *fakeModel) setPromptTokens(tokens int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.promptTokens = tokens
}

func (m *fakeModel) beginRequest() (failureStatus int, failContext bool, promptTokens int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests++
	if m.failureFromRequest > 0 && m.requests >= m.failureFromRequest {
		failureStatus = m.failureStatus
	}
	failContext = m.contextFailureRequests[m.requests]
	promptTokens = m.promptTokens
	if promptTokens == 0 {
		promptTokens = 1
	}
	return failureStatus, failContext, promptTokens
}

func (m *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.captureSystem(r)
	failureStatus, failContext, promptTokens := m.beginRequest()
	if failureStatus != 0 {
		w.Header().Set("Content-Type", "application/json")
		// No wait, so that a request sent again does not slow the test.
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(failureStatus)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{"message": "injected model failure"},
		})
		return
	}
	if failContext {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":    "context_length_exceeded",
				"message": "request exceeded the model context",
			},
		})
		return
	}
	t, ok := m.next()
	if !ok {
		// Exhausted script: answer without acting so the loop cannot spin.
		t = turn{content: "no further actions"}
	}

	message := map[string]any{"role": "assistant", "content": t.content}
	finish := "stop"
	if t.tool != "" || len(t.calls) > 0 {
		calls := t.calls
		if len(calls) == 0 {
			calls = []scriptedToolCall{{tool: t.tool, args: t.args}}
		}
		toolCalls := make([]map[string]any, len(calls))
		for i, call := range calls {
			args, _ := json.Marshal(call.args)
			id := fmt.Sprintf("call_%d", m.callCount())
			if len(calls) > 1 {
				id = fmt.Sprintf("%s_%d", id, i+1)
			}
			toolCalls[i] = map[string]any{
				"id":   id,
				"type": "function",
				"function": map[string]any{
					"name":      call.tool,
					"arguments": string(args),
				},
			}
		}
		message["tool_calls"] = toolCalls
		finish = "tool_calls"
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
		"usage": map[string]any{
			"prompt_tokens": promptTokens, "completion_tokens": 1, "total_tokens": promptTokens + 1,
		},
	})
}

// serveFakeModel starts model and returns its base URL. Only chat requests
// under a path unique to model reach it: a port freed by a closed server can
// be bound again at once, and a request that a client of another test sends
// to it must not consume a turn of this script.
func serveFakeModel(t *testing.T, model *fakeModel) string {
	t.Helper()
	prefix := "/" + uuid.NewString()
	mux := http.NewServeMux()
	mux.Handle("POST "+prefix+"/chat/completions", model)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL + prefix
}

// agentHelper runs an agent DAG end to end against a scripted model.
type agentHelper struct {
	test.Helper
	runner *runtime.Runner
	cfg    *runtime.Config
	dag    *ir.DAG
	plan   *runtime.Plan
	model  *fakeModel
	// secrets are the NAME=value secrets of the run.
	secrets []string
	// runSecrets returns, for each process of the run, the registry secrets
	// that a step fetches when it starts, as on a worker.
	runSecrets func() *runctx.RunSecrets
	// runErr is what Run returned, which determines the process exit code.
	runErr error
}

const agentModelURLPlaceholder = "__DAGU_TEST_MODEL_URL__"

func indentAgentScript(script string) string {
	return "      " + strings.ReplaceAll(strings.TrimSpace(script), "\n", "\n      ")
}

func setupAgent(t *testing.T, yamlTemplate string, turns ...turn) *agentHelper {
	t.Helper()

	model := &fakeModel{turns: turns}
	return setupAgentModels(t, yamlTemplate, model)
}

func setupAgentModels(
	t *testing.T,
	yamlTemplate string,
	primary *fakeModel,
	fallbacks ...*fakeModel,
) *agentHelper {
	t.Helper()

	models := append([]*fakeModel{primary}, fallbacks...)
	formattedYAML := yamlTemplate
	for i, model := range models {
		// The last model also serves the steps that call one.
		n := 1
		if i == len(models)-1 {
			n = -1
		}
		formattedYAML = strings.Replace(
			formattedYAML, agentModelURLPlaceholder, serveFakeModel(t, model), n)
	}

	th := test.Setup(t)
	dag, err := spec.LoadYAML(th.Context, []byte(formattedYAML))
	require.NoError(t, err)

	plan, err := runtime.NewPlan(dag.Steps...)
	require.NoError(t, err)

	cfg := &runtime.Config{
		LogDir:         th.Config.Paths.LogDir,
		DAGRunID:       uuid.Must(uuid.NewV7()).String(),
		MaxActiveSteps: dag.MaxActiveSteps,
	}

	return &agentHelper{
		Helper: th,
		runner: runtime.New(cfg),
		cfg:    cfg,
		dag:    dag,
		plan:   plan,
		model:  primary,
	}
}

func (ch *agentHelper) run(t *testing.T) ir.Status {
	t.Helper()

	ch.dag.WorkingDir = t.TempDir()
	logPath := path.Join(ch.cfg.LogDir, fmt.Sprintf("%s_%s.log", ch.dag.Name, ch.cfg.DAGRunID))
	ctx := runtime.NewContext(ch.Context, ch.dag, ch.cfg.DAGRunID, logPath,
		runtime.WithSecrets(ch.secrets), runtime.WithRunSecrets(ch.processRunSecrets()))

	progressCh := make(chan runtime.ProgressUpdate)
	drained := drainProgress(progressCh)

	ch.runErr = ch.runner.Run(ctx, ch.plan, progressCh)
	close(progressCh)
	<-drained

	return ch.runner.Status(context.Background(), ch.plan)
}

// processRunSecrets returns the registry secrets that a step of a new process
// of the run fetches, or nil when the run resolves every secret at its start.
func (ch *agentHelper) processRunSecrets() *runctx.RunSecrets {
	if ch.runSecrets == nil {
		return nil
	}
	return ch.runSecrets()
}

func (ch *agentHelper) node(t *testing.T, name string) *runtime.Node {
	t.Helper()
	node := ch.plan.GetNodeByName(name)
	require.NotNil(t, node, "step %q is not in the plan", name)
	return node
}

const agentDAG = `
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
  system: drive the workflow
steps:
  - name: alpha
    run: echo alpha
  - name: beta
    run: echo beta
  - name: boom
    run: exit 3
tasks:
  - name: first
    description: done when alpha ran
  - name: second
    description: done when beta ran
`

func TestAgentLoop_CompletesEveryTask(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "alpha ran"}},
		turn{tool: "beta"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "second", "status": "completed", "reason": "beta ran"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "alpha").State().Status)
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "beta").State().Status)

	// The agent never chose boom, so it is skipped rather than left pending.
	assert.Equal(t, ir.NodeSkipped, ch.node(t, "boom").State().Status)
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, ir.AgentStepName).State().Status)
}

func TestAgentLoop_RunsEveryActionCallFromOneTurn(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{calls: []scriptedToolCall{{tool: "alpha"}, {tool: "beta"}}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "completed", "reason": "alpha ran"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "second", "status": "completed", "reason": "beta ran"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "alpha").State().Status)
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "beta").State().Status)

	events := agentloop.EventsFromState(ch.node(t, ir.AgentStepName).State().AgentState)
	require.GreaterOrEqual(t, len(events), 2)
	assert.Equal(t, 1, events[0].Turn)
	assert.Equal(t, 1, events[1].Turn)
	assert.Equal(t, "alpha", events[0].Name)
	assert.Equal(t, "beta", events[1].Name)
}

func TestAgentLoop_RunsIndependentActionBatchConcurrently(t *testing.T) {
	t.Parallel()

	readyDir := t.TempDir()
	dagYAML := fmt.Sprintf(`
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
steps:
  - name: alpha
    run: |
%s
  - name: beta
    run: |
%s
tasks:
  - name: finished
    description: done when both actions ran
`, indentAgentScript(concurrentBarrierScript(
		"alpha", readyDir, 2, platformTestDuration(3*time.Second, 10*time.Second))),
		indentAgentScript(concurrentBarrierScript(
			"beta", readyDir, 2, platformTestDuration(3*time.Second, 10*time.Second))))

	ch := setupAgent(t, dagYAML,
		turn{calls: []scriptedToolCall{{tool: "alpha"}, {tool: "beta"}}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "finished", "status": "completed", "reason": "both ran"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "alpha").State().Status)
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "beta").State().Status)
	observationIDs := ch.model.observationIDs()
	require.GreaterOrEqual(t, len(observationIDs), 2)
	assert.Equal(t, []string{"call_1_1", "call_1_2"}, observationIDs[:2])
}

func TestAgentLoop_ActionBatchToleratesNegativeRuntimeLimit(t *testing.T) {
	t.Parallel()

	readyDir := t.TempDir()
	dagYAML := fmt.Sprintf(`
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
steps:
  - name: alpha
    run: |
%s
  - name: beta
    run: |
%s
tasks:
  - name: finished
    description: done when both actions ran
`, indentAgentScript(concurrentBarrierScript(
		"alpha", readyDir, 2, platformTestDuration(3*time.Second, 10*time.Second))),
		indentAgentScript(concurrentBarrierScript(
			"beta", readyDir, 2, platformTestDuration(3*time.Second, 10*time.Second))))

	ch := setupAgent(t, dagYAML,
		turn{calls: []scriptedToolCall{{tool: "alpha"}, {tool: "beta"}}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "finished", "status": "completed", "reason": "both ran"}},
	)
	ch.cfg.MaxActiveSteps = -1
	ch.runner = runtime.New(ch.cfg)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "alpha").State().Status)
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "beta").State().Status)
}

func TestAgentLoop_ActionBatchHonorsMaxActiveSteps(t *testing.T) {
	t.Parallel()

	lockDir := path.Join(t.TempDir(), "active")
	dagYAML := fmt.Sprintf(`
type: agent
max_active_steps: 1
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
steps:
  - name: alpha
    run: |
%s
  - name: beta
    run: |
%s
tasks:
  - name: finished
    description: done when both actions ran
`, indentAgentScript(sequentialGuardScript("alpha", lockDir)),
		indentAgentScript(sequentialGuardScript("beta", lockDir)))

	ch := setupAgent(t, dagYAML,
		turn{calls: []scriptedToolCall{{tool: "alpha"}, {tool: "beta"}}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "finished", "status": "completed", "reason": "both ran"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "alpha").State().Status)
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "beta").State().Status)
}

func TestAgentLoop_ActionBatchDoesNotStartQueuedActionAfterCancellation(t *testing.T) {
	t.Parallel()

	const dagYAML = `
type: agent
max_active_steps: 1
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
steps:
  - name: alpha
    run: echo alpha
  - id: beta
    name: beta
    action: human.task
    with:
      prompt: approve beta?
tasks:
  - name: finished
    description: done when both actions ran
`

	executorType, started := registerStoppedStatusExecutor(t)
	ch := setupAgent(t, dagYAML,
		turn{calls: []scriptedToolCall{{tool: "alpha"}, {tool: "beta"}}},
	)
	alpha := ch.node(t, "alpha")
	step := alpha.Step()
	step.Commands = nil
	step.Script = ""
	step.ExecutorConfig.Type = executorType
	alpha.SetStep(step)

	canceled := make(chan error, 1)
	go func() {
		select {
		case execution := <-started:
			ch.runner.Cancel(ch.plan)
			canceled <- execution.Kill(nil)
		case <-time.After(10 * time.Second):
			canceled <- fmt.Errorf("first action did not start")
		}
	}()

	assert.Equal(t, ir.Aborted, ch.run(t))
	require.NoError(t, <-canceled)
	assert.Equal(t, ir.NodeAborted, ch.node(t, "beta").State().Status)
}

func TestAgentLoop_ActionBatchCannotReadSiblingOutputs(t *testing.T) {
	t.Parallel()

	dagYAML := fmt.Sprintf(`
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
steps:
  - name: produce
    id: produce
    action: outputs.write
    with:
      values:
        VALUE: ready
  - name: consume
    id: consume
    run: %s
tasks:
  - name: finished
    description: done when consume reads the prior output
`, test.Output("${produce.outputs.VALUE}"))

	ch := setupAgent(t, dagYAML,
		turn{calls: []scriptedToolCall{{tool: "produce"}, {tool: "consume"}}},
		turn{tool: "consume"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "finished", "status": "completed", "reason": "output consumed"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "produce").State().Status)
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "consume").State().Status)

	events := agentloop.EventsFromState(ch.node(t, ir.AgentStepName).State().AgentState)
	require.GreaterOrEqual(t, len(events), 3)
	assert.Equal(t, "produce", events[0].Name)
	assert.Equal(t, ir.NodeSucceeded.String(), events[0].Status)
	assert.Equal(t, "consume", events[1].Name)
	assert.Equal(t, ir.NodeSucceeded.String(), events[1].Status)
	assert.Equal(t, "consume", events[2].Name)
	assert.Equal(t, ir.NodeSucceeded.String(), events[2].Status)

	observations := ch.model.observations()
	require.GreaterOrEqual(t, len(observations), 3)
	assert.Contains(t, observations[1], "${produce.outputs.VALUE}")
	assert.Contains(t, observations[2], "ready")
}

func TestAgentLoop_ActionBatchReportsFailuresWithoutCancelingSiblings(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{calls: []scriptedToolCall{{tool: "boom"}, {tool: "alpha"}}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "completed", "reason": "alpha ran"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "second", "status": "skipped", "reason": "not needed"}},
	)

	require.Equal(t, ir.PartiallySucceeded, ch.run(t))
	assert.Equal(t, ir.NodeFailed, ch.node(t, "boom").State().Status)
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "alpha").State().Status)
	observationIDs := ch.model.observationIDs()
	require.GreaterOrEqual(t, len(observationIDs), 2)
	assert.Equal(t, []string{"call_1_1", "call_1_2"}, observationIDs[:2])

	events := agentloop.EventsFromState(ch.node(t, ir.AgentStepName).State().AgentState)
	require.GreaterOrEqual(t, len(events), 2)
	assert.Equal(t, "boom", events[0].Name)
	assert.Equal(t, ir.NodeFailed.String(), events[0].Status)
	assert.Equal(t, "alpha", events[1].Name)
	assert.Equal(t, ir.NodeSucceeded.String(), events[1].Status)
}

func TestAgentLoop_RejectsInvalidActionBatchesAtomically(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		calls []scriptedToolCall
	}{
		{
			name: "ControlCallMixedWithAction",
			calls: []scriptedToolCall{
				{tool: "alpha"},
				{tool: agentloop.SetTaskStatusTool, args: map[string]any{
					"task": "first", "status": "completed", "reason": "too early"}},
			},
		},
		{
			name: "SameActionTwice",
			calls: []scriptedToolCall{
				{tool: "alpha"},
				{tool: "alpha"},
			},
		},
		{
			name: "UnknownCallMixedWithAction",
			calls: []scriptedToolCall{
				{tool: "does_not_exist"},
				{tool: "alpha"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ch := setupAgent(t, agentDAG,
				turn{calls: tt.calls},
				turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
					"task": "first", "status": "completed", "reason": "done later"}},
				turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
					"task": "second", "status": "skipped", "reason": "not needed"}},
			)

			require.Equal(t, ir.Succeeded, ch.run(t))
			assert.Equal(t, ir.NodeSkipped, ch.node(t, "alpha").State().Status)

			events := agentloop.EventsFromState(
				ch.node(t, ir.AgentStepName).State().AgentState)
			require.GreaterOrEqual(t, len(events), len(tt.calls))
			for i := range tt.calls {
				assert.Equal(t, agentloop.EventRejected, events[i].Kind)
				assert.Equal(t, 1, events[i].Turn)
			}
			observations := ch.model.observations()
			require.GreaterOrEqual(t, len(observations), len(tt.calls))
			for i := range tt.calls {
				assert.Contains(t, observations[i], "action batch rejected")
			}
			assert.Contains(t,
				transcript(ch.node(t, ir.AgentStepName).GetChatMessages()),
				"action batch rejected")
		})
	}
}

func TestAgentLoop_RejectsWholeBatchWhenAnActionReachedItsRunLimit(t *testing.T) {
	t.Parallel()

	turns := make([]turn, 0, ir.DefaultAgentMaxStepRuns+3)
	for range ir.DefaultAgentMaxStepRuns {
		turns = append(turns, turn{tool: "alpha"})
	}
	turns = append(turns,
		turn{calls: []scriptedToolCall{{tool: "alpha"}, {tool: "beta"}}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "completed", "reason": "limit reached"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "second", "status": "skipped", "reason": "batch rejected"}},
	)
	ch := setupAgent(t, agentDAG, turns...)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.Equal(t, ir.NodeSkipped, ch.node(t, "beta").State().Status)
	state, err := agentloop.LoadState(
		ch.node(t, ir.AgentStepName).State().AgentState,
		ch.node(t, ir.AgentStepName).GetChatMessages(), ch.dag)
	require.NoError(t, err)
	assert.Equal(t, ir.DefaultAgentMaxStepRuns, state.StepRunCount("alpha"))

	events := agentloop.EventsFromState(ch.node(t, ir.AgentStepName).State().AgentState)
	require.GreaterOrEqual(t, len(events), ir.DefaultAgentMaxStepRuns+2)
	assert.Equal(t, agentloop.EventRejected, events[ir.DefaultAgentMaxStepRuns].Kind)
	assert.Equal(t, agentloop.EventRejected, events[ir.DefaultAgentMaxStepRuns+1].Kind)
}

func TestAgentLoop_RecoversFromFailedAction(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: "boom"},
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "alpha ran"}},
		turn{tool: "beta"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "second", "status": "completed", "reason": "beta ran"}},
	)

	// A failing action is reported to the agent instead of aborting the run.
	require.Equal(t, ir.PartiallySucceeded, ch.run(t))

	// The agent absorbed the failure, so the run itself did not error and
	// the process exits zero.
	require.NoError(t, ch.runErr)
	assert.Equal(t, ir.NodeFailed, ch.node(t, "boom").State().Status)
	assert.Equal(t, ir.NodeSucceeded, ch.node(t, "alpha").State().Status)

	messages := ch.node(t, ir.AgentStepName).GetChatMessages()
	require.NotEmpty(t, messages)
	assert.Contains(t, transcript(messages), "status: failed")
}

func TestAgentLoop_RerunsAnActionWithFreshArguments(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: "alpha"},
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "alpha ran twice"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "second", "status": "completed", "reason": "not needed"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	alpha := ch.node(t, "alpha")
	assert.Equal(t, ir.NodeSucceeded, alpha.State().Status)
	assert.True(t, alpha.State().Repeated, "a re-run action is marked repeated")
}

func TestAgentLoop_ObservesTheOutputOfARerunAction(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: "alpha"},
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "alpha ran twice"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "second", "status": "completed", "reason": "not needed"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))

	// The agent decides what to do next from what an action reported, so
	// every attempt has to come back with its output. An attempt that reports
	// nothing reads as one that ran fine and had nothing to say.
	reported := 0
	for _, observation := range ch.model.observations() {
		if strings.Contains(observation, "alpha") {
			reported++
		}
	}
	assert.Equal(t, 2, reported, "both attempts report their output")
}

const agentContextManagementDAG = `
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
  max_context_tokens: 10
  observation_keep_recent: 1
steps:
  - name: alpha
    run: echo alpha
  - name: beta
    run: echo beta
tasks:
  - name: first
    description: done when alpha ran
  - name: second
    description: done when beta ran
`

const agentOverflowRecoveryDAG = `
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
steps:
  - name: alpha
    run: echo alpha
  - name: beta
    run: echo beta
tasks:
  - name: first
    description: done when alpha ran
  - name: second
    description: done when beta ran
`

func TestAgentLoop_AgesObservationsAtPromptTokenThreshold(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentContextManagementDAG,
		turn{tool: "alpha"},
		turn{tool: "beta"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "completed", "reason": "alpha ran"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "second", "status": "completed", "reason": "beta ran"}},
	)
	ch.model.setPromptTokens(10)

	require.Equal(t, ir.Succeeded, ch.run(t))
	observations := ch.model.observations()
	require.Len(t, observations, 3)
	assert.Equal(t, "turn 1: alpha → succeeded", observations[0])
	assert.Equal(t, "turn 2: beta → succeeded", observations[1])
	assert.Contains(t, observations[2], `Task "first" is now completed`)

	agent := ch.node(t, ir.AgentStepName)
	restored, err := agentloop.LoadState(agent.State().AgentState, agent.GetChatMessages(), ch.dag)
	require.NoError(t, err)
	assert.True(t, restored.ObservationAging)
}

func TestAgentLoop_RecoversOnceFromContextOverflow(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentOverflowRecoveryDAG,
		turn{tool: "alpha"},
		turn{tool: "beta"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "completed", "reason": "alpha ran"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "second", "status": "completed", "reason": "beta ran"}},
	)
	ch.model.failContextOnRequests(3)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.Equal(t, 5, ch.model.requestCount())
	observations := ch.model.observations()
	require.Len(t, observations, 3)
	assert.Equal(t, "turn 1: alpha → succeeded", observations[0])
	assert.Equal(t, "turn 2: beta → succeeded", observations[1])
}

func TestAgentLoop_FailsWhenCompactedRequestStillOverflows(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentOverflowRecoveryDAG,
		turn{tool: "alpha"},
	)
	ch.model.failContextOnRequests(2, 3)

	require.Equal(t, ir.Failed, ch.run(t))
	assert.Equal(t, 3, ch.model.requestCount())
	assert.ErrorContains(t, ch.runErr, "after aging observations")

	agent := ch.node(t, ir.AgentStepName)
	restored, err := agentloop.LoadState(agent.State().AgentState, agent.GetChatMessages(), ch.dag)
	require.NoError(t, err)
	assert.True(t, restored.ObservationAging)
}

func TestAgentLoop_DoesNotRetryUnchangedOverflowRequest(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentOverflowRecoveryDAG,
		turn{tool: "alpha"},
	)
	ch.model.failContextOnRequests(1)

	require.Equal(t, ir.Failed, ch.run(t))
	assert.Equal(t, 1, ch.model.requestCount())
	assert.ErrorIs(t, ch.runErr, llm.ErrContextTooLong)
}

const agentContextManagementDisabledDAG = `
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
  max_context_tokens: 0
  observation_max_bytes: 0
  observation_keep_recent: 0
steps:
  - name: alpha
    run: echo alpha
tasks:
  - name: first
    description: done when alpha ran
`

func TestAgentLoop_ContextManagementCanBeDisabled(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentContextManagementDisabledDAG,
		turn{tool: "alpha"},
	)
	ch.model.failContextOnRequests(1)

	require.Equal(t, ir.Failed, ch.run(t))
	assert.Equal(t, 1, ch.model.requestCount())
	assert.ErrorIs(t, ch.runErr, llm.ErrContextTooLong)
}

const agentObservationLimitDAG = `
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
  observation_max_bytes: 128
steps:
  - name: produce
    action: outputs.write
    with:
      values:
        BIG: "0123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789"
tasks:
  - name: produced
    description: done when produce ran
`

func TestAgentLoop_LimitsObservationWithoutChangingStoredOutput(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentObservationLimitDAG,
		turn{tool: "produce"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "produced", "status": "completed", "reason": "produced"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	observations := ch.model.observations()
	require.Len(t, observations, 1)
	assert.LessOrEqual(t, len(observations[0]), 128)
	assert.Contains(t, observations[0], "status: succeeded")
	assert.Contains(t, observations[0], "[observation truncated]")

	outputs := ch.node(t, "produce").State().OutputsValue
	require.NotNil(t, outputs)
	var stored map[string]string
	require.NoError(t, json.Unmarshal([]byte(*outputs), &stored))
	assert.Equal(t, strings.Repeat("0123456789", 37), stored["BIG"])
}

func TestAgentLoop_RejectsUnknownToolAndTask(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: "does_not_exist"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "nope", "status": "completed", "reason": "wrong"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "ok"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "second", "status": "completed", "reason": "ok"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))

	text := transcript(ch.node(t, ir.AgentStepName).GetChatMessages())
	assert.Contains(t, text, `no such action "does_not_exist"`)
	assert.Contains(t, text, `unknown task "nope"`)
}

func TestAgentLoop_FailsWhenAgentStopsWithOpenTasks(t *testing.T) {
	t.Parallel()

	// Two consecutive turns without a tool call end the run.
	ch := setupAgent(t, agentDAG,
		turn{content: "I am done"},
		turn{content: "still done"},
	)

	require.Equal(t, ir.Failed, ch.run(t))
	assert.Equal(t, ir.NodeFailed, ch.node(t, ir.AgentStepName).State().Status)
}

func transcript(messages []ir.LLMMessage) string {
	var out strings.Builder
	for _, msg := range messages {
		out.WriteString(string(msg.Role) + ": " + msg.Content + "\n")
	}
	return out.String()
}

const agentHumanTaskDAG = `
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
steps:
  - name: alpha
    run: echo alpha
  - id: review
    name: review
    action: human.task
    with:
      prompt: approve alpha?
      form:
        type: object
        properties:
          approved: { type: boolean }
        required: [approved]
tasks:
  - name: shipped
    description: done when alpha ran and a person approved it
`

// TestAgentLoop_SuspendsForHumanTaskAndResumes covers the durable path: the
// agent opens a human task, the run reports Waiting and its state is
// persisted, and a later attempt picks the conversation back up.
func TestAgentLoop_SuspendsForHumanTaskAndResumes(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentHumanTaskDAG,
		turn{tool: "alpha"},
		turn{tool: "review"},
	)

	require.Equal(t, ir.Waiting, ch.run(t))
	require.Equal(t, ir.NodeWaiting, ch.node(t, "review").State().Status)

	// The agent itself must not be waiting, or completing the human task
	// would not release the run.
	require.Equal(t, ir.NodeSucceeded, ch.node(t, ir.AgentStepName).State().Status)

	// Stand in for the human task service, which records the submission on the
	// persisted node and marks the step complete before re-queueing the run.
	restored := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == "review" {
			node.Status = ir.NodeSucceeded
			node.HumanTaskInput = json.RawMessage(`{"approved":true}`)
		}
	})

	resumed := resumeAgent(t, ch, restored,
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "shipped", "status": "completed", "reason": "approved"}},
	)

	require.Equal(t, ir.Succeeded, resumed.status)
	assert.Contains(t, resumed.transcript, `{"approved":true}`,
		"the submission is reported back to the agent")
	assert.Contains(t, resumed.transcript, "alpha",
		"the conversation from before the suspension is preserved")
}

func TestAgentLoop_WaitsForAnEntireActionBatchBeforeReportingResults(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentHumanTaskDAG,
		turn{calls: []scriptedToolCall{{tool: "alpha"}, {tool: "review"}}},
	)

	require.Equal(t, ir.Waiting, ch.run(t))
	state, err := agentloop.LoadState(
		ch.node(t, ir.AgentStepName).State().AgentState,
		ch.node(t, ir.AgentStepName).GetChatMessages(), ch.dag)
	require.NoError(t, err)
	require.Len(t, state.PendingBatch(), 2)
	for _, message := range state.Messages() {
		assert.NotEqual(t, ir.LLMRoleTool, message.Role,
			"batch results remain withheld while one action is waiting")
	}

	restored := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == "review" {
			node.Status = ir.NodeSucceeded
			node.HumanTaskInput = json.RawMessage(`{"approved":true}`)
		}
	})
	resumed := resumeAgent(t, ch, restored,
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "shipped", "status": "completed", "reason": "approved"}},
	)

	require.Equal(t, ir.Succeeded, resumed.status)
	assert.Equal(t, []string{"call_1_1", "call_1_2"}, resumed.model.observationIDs())
	assert.Contains(t, resumed.transcript, "alpha")
	assert.Contains(t, resumed.transcript, `{"approved":true}`)
}

func TestAgentLoop_DoesNotResumeModelUntilEveryWaitingBatchMemberFinishes(t *testing.T) {
	t.Parallel()

	const dagYAML = `
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
steps:
  - id: review_alpha
    name: review_alpha
    action: human.task
    with:
      prompt: approve alpha?
  - id: review_beta
    name: review_beta
    action: human.task
    with:
      prompt: approve beta?
tasks:
  - name: shipped
    description: done when both reviews are approved
`

	ch := setupAgent(t, dagYAML,
		turn{calls: []scriptedToolCall{{tool: "review_alpha"}, {tool: "review_beta"}}},
	)
	require.Equal(t, ir.Waiting, ch.run(t))

	firstReview := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == "review_alpha" {
			node.Status = ir.NodeSucceeded
			node.HumanTaskInput = json.RawMessage(`{"approved":true}`)
		}
	})
	stillWaiting := resumeAgentWith(t, ch, dagYAML, firstReview)
	require.Equal(t, ir.Waiting, stillWaiting.status)
	assert.Equal(t, 0, stillWaiting.model.callCount())

	state, err := agentloop.LoadState(stillWaiting.agentState, nil, ch.dag)
	require.NoError(t, err)
	assert.Len(t, state.PendingBatch(), 2)

	secondReview := roundTripRuntimeNodes(
		t, ch.dag, ch.cfg.DAGRunID, stillWaiting.nodes, func(node *ir.Node) {
			if node.Step.Name == "review_beta" {
				node.Status = ir.NodeSucceeded
				node.HumanTaskInput = json.RawMessage(`{"approved":true}`)
			}
		})
	resumed := resumeAgentWith(t, ch, dagYAML, secondReview,
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "shipped", "status": "completed", "reason": "both approved"}},
	)

	require.Equal(t, ir.Succeeded, resumed.status)
	assert.Equal(t, []string{"call_1_1", "call_1_2"}, resumed.model.observationIDs())
}

const agentChatDAG = `
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
steps:
  - name: plan
    action: chat.completion
    with:
      provider: local
      model: test-model
      base_url: __DAGU_TEST_MODEL_URL__
      prompt: Propose a plan.
      stream: false
      chat: true
tasks:
  - name: agreed
    description: done when a person agreed on the plan
`

// A message to a chat that the agent started runs the next turn, and the
// agent gets the last reply only once the chat has ended.
func TestAgentLoop_ChatActionAnswersMessage(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentChatDAG, turn{tool: "plan"}, turn{content: "Plan A"})
	require.Equal(t, ir.Waiting, ch.run(t))

	messaged := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == "plan" {
			require.NoError(t, dagrun.SendChatMessage(node, ir.ChatMessage{Content: "Make it shorter."}))
		}
	})
	answered := resumeAgentWith(t, ch, agentChatDAG, messaged, turn{content: "Plan B"})
	require.Equal(t, ir.Waiting, answered.status)
	assert.Equal(t, 1, answered.model.callCount(), "only the turn of the chat calls the model")
	assert.NotContains(t, answered.transcript, "Plan")

	ended := roundTripRuntimeNodes(t, ch.dag, ch.cfg.DAGRunID, answered.nodes, func(node *ir.Node) {
		if node.Step.Name == "plan" {
			require.NoError(t, dagrun.EndChat(node, "alice", "u-1", time.Now()))
		}
	})
	done := resumeAgentWith(t, ch, agentChatDAG, ended, turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
		"task": "agreed", "status": "completed", "reason": "agreed"}})
	require.Equal(t, ir.Succeeded, done.status)
	assert.Contains(t, done.transcript, "Plan B")
}

// A failed turn of a chat that the agent started leaves the chat waiting with
// the outputs of its last reply.
func TestAgentLoop_ChatActionFailedTurnWaits(t *testing.T) {
	t.Parallel()

	yaml := strings.Replace(agentChatDAG, "    action: chat.completion\n", "    action: chat.completion\n    output: PLAN\n", 1)
	ch := setupAgent(t, yaml, turn{tool: "plan"}, turn{content: "Plan A"})
	require.Equal(t, ir.Waiting, ch.run(t))

	messaged := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == "plan" {
			require.NoError(t, dagrun.SendChatMessage(node, ir.ChatMessage{Content: "Make it shorter."}))
		}
	})
	model := &fakeModel{}
	model.failWithStatusFromRequest(http.StatusUnauthorized, 1)
	failed := resumeAgentModel(t, ch, yaml, messaged, model)
	require.Equal(t, ir.Waiting, failed.status)
	state := planNode(t, failed.nodes).State()
	require.Error(t, state.Error)
	require.NotNil(t, state.OutputVariables)
	output, _ := state.OutputVariables.Load("PLAN")
	assert.Equal(t, "PLAN=Plan A", output)
}

const agentApprovalDAG = `
type: agent
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
steps:
  - name: plan
    run: echo "plan ${FEEDBACK}"
    approval:
      input: [FEEDBACK]
  - name: check
    run: echo check
    approval: {}
tasks:
  - name: approved
    description: done when the plan is approved
`

// A push-back runs the action again, and its approval gate opens again. The
// agent cannot go on past the gate, and another action of the turn keeps its own.
func TestAgentLoop_PushBackRunsActionAgain(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentApprovalDAG, turn{calls: []scriptedToolCall{{tool: "plan"}, {tool: "check"}}})
	require.Equal(t, ir.Waiting, ch.run(t))

	pushedBack := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == "plan" {
			_, err := dagrun.ApplyPushBack(&ir.DAGRunStatus{Nodes: []*ir.Node{node}}, node, dagrun.PushBack{
				TargetName: "plan", DeclaredInputs: node.Step.Approval.Input, Inputs: map[string]string{"FEEDBACK": "shorter"},
			})
			require.NoError(t, err)
		}
	})
	waiting := resumeAgentWith(t, ch, agentApprovalDAG, pushedBack)
	require.Equal(t, ir.Waiting, waiting.status)
	assert.Zero(t, waiting.model.callCount())
	plan := planNode(t, waiting.nodes)
	assert.Equal(t, ir.NodeWaiting, plan.State().Status)
	output, err := os.ReadFile(plan.State().Stdout)
	require.NoError(t, err)
	assert.Equal(t, "plan shorter", strings.TrimSpace(string(output)))

	approved := roundTripRuntimeNodes(t, ch.dag, ch.cfg.DAGRunID, waiting.nodes, func(node *ir.Node) {
		if node.Status == ir.NodeWaiting {
			node.Status = ir.NodeSucceeded
		}
	})
	done := resumeAgentWith(t, ch, agentApprovalDAG, approved, turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
		"task": "approved", "status": "completed", "reason": "approved"}})
	require.Equal(t, ir.Succeeded, done.status)
	assert.Equal(t, []string{"call_1_1", "call_1_2"}, done.model.observationIDs())
	assert.Contains(t, done.transcript, "plan shorter")
}

// A retry resets the question that a stopped run waited at. The question is
// not put to a person again without its text: the agent goes on, and can ask it
// again.
func TestAgentLoop_RetryLeavesQuestionToAgent(t *testing.T) {
	t.Parallel()

	question := turn{tool: agentloop.AskUserTool, args: map[string]any{"question": "Which color?"}}
	ch := setupAgent(t, agentDAG, question)
	require.Equal(t, ir.Waiting, ch.run(t))

	reset := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == ir.AskUserStepName {
			node.Status = ir.NodeNotStarted
			node.Step.HumanTask.Prompt = ""
		}
	})
	resumed := resumeAgentWith(t, ch, agentDAG, reset, question)
	require.Equal(t, ir.Waiting, resumed.status)
	require.Equal(t, 1, resumed.model.callCount())
	for _, node := range resumed.nodes {
		if node.Name() == ir.AskUserStepName {
			assert.Equal(t, "Which color?", node.Step().HumanTask.Prompt)
		}
	}
}

func planNode(t *testing.T, nodes []*runtime.Node) *runtime.Node {
	t.Helper()
	i := slices.IndexFunc(nodes, func(node *runtime.Node) bool { return node.Name() == "plan" })
	require.GreaterOrEqual(t, i, 0)
	return nodes[i]
}

// roundTripNodes serializes the plan's nodes the way a finished attempt is
// persisted and reads them back, so the test exercises real persistence rather
// than in-memory state.
func roundTripNodes(t *testing.T, ch *agentHelper, complete func(*ir.Node)) []*runtime.Node {
	t.Helper()
	return roundTripRuntimeNodes(t, ch.dag, ch.cfg.DAGRunID, ch.plan.Nodes(), complete)
}

func roundTripRuntimeNodes(
	t *testing.T,
	dag *ir.DAG,
	dagRunID string,
	nodes []*runtime.Node,
	complete func(*ir.Node),
) []*runtime.Node {
	t.Helper()

	nodeData := make([]runtime.NodeData, 0, len(nodes))
	for _, node := range nodes {
		nodeData = append(nodeData, node.NodeData())
	}
	status := ir.NewStatusBuilder(dag).Create(
		dagRunID, ir.Waiting, 0, time.Now(), transform.WithNodes(nodeData))

	encoded, err := json.Marshal(status)
	require.NoError(t, err)
	var decoded ir.DAGRunStatus
	require.NoError(t, json.Unmarshal(encoded, &decoded))

	restoredNodes := make([]*runtime.Node, 0, len(decoded.Nodes))
	for _, node := range decoded.Nodes {
		complete(node)
		restoredNodes = append(restoredNodes, transform.ToNode(node))
	}
	return restoredNodes
}

type resumeResult struct {
	status     ir.Status
	transcript string
	agentState json.RawMessage
	model      *fakeModel
	nodes      []*runtime.Node
}

func resumeAgent(t *testing.T, prev *agentHelper, nodes []*runtime.Node, turns ...turn) resumeResult {
	t.Helper()
	return resumeAgentWith(t, prev, agentHumanTaskDAG, nodes, turns...)
}

func resumeAgentWith(
	t *testing.T,
	prev *agentHelper,
	yamlTemplate string,
	nodes []*runtime.Node,
	turns ...turn,
) resumeResult {
	t.Helper()
	return resumeAgentModel(t, prev, yamlTemplate, nodes, &fakeModel{turns: turns})
}

func resumeAgentModel(
	t *testing.T,
	prev *agentHelper,
	yamlTemplate string,
	nodes []*runtime.Node,
	model *fakeModel,
) resumeResult {
	t.Helper()

	dag, err := spec.LoadYAML(prev.Context, []byte(strings.ReplaceAll(
		yamlTemplate, agentModelURLPlaceholder, serveFakeModel(t, model))))
	require.NoError(t, err)
	dag.WorkingDir = t.TempDir()

	// A resumed run takes its steps from the DAG, except for the saved form of
	// a human task.
	for _, node := range nodes {
		for _, step := range dag.Steps {
			if step.Name == node.Name() && step.HumanTask == nil {
				node.SetStep(step)
			}
		}
	}
	plan, err := runtime.NewPlanFromNodes(nodes...)
	require.NoError(t, err)

	cfg := &runtime.Config{
		LogDir:         prev.cfg.LogDir,
		DAGRunID:       prev.cfg.DAGRunID,
		MaxActiveSteps: dag.MaxActiveSteps,
	}
	runner := runtime.New(cfg)

	logPath := path.Join(cfg.LogDir, fmt.Sprintf("%s_resume.log", dag.Name))
	ctx := runtime.NewContext(prev.Context, dag, cfg.DAGRunID, logPath,
		runtime.WithSecrets(prev.secrets), runtime.WithRunSecrets(prev.processRunSecrets()))

	progressCh := make(chan runtime.ProgressUpdate)
	drained := drainProgress(progressCh)
	_ = runner.Run(ctx, plan, progressCh)
	close(progressCh)
	<-drained

	agent := plan.GetNodeByName(ir.AgentStepName)
	require.NotNil(t, agent)
	return resumeResult{
		status:     runner.Status(context.Background(), plan),
		transcript: transcript(agent.GetChatMessages()),
		agentState: agent.State().AgentState,
		model:      model,
		nodes:      plan.Nodes(),
	}
}

// TestAgentLoop_StallCounterResetsOnAction guards the "consecutive" in the
// stall rule: a reply that uses a tool clears the count, so an occasional silent
// turn between real work does not end the run.
func TestAgentLoop_StallCounterResetsOnAction(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{content: "thinking"}, // stall, gets the reminder
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "ok"}},
		turn{content: "thinking again"}, // stall again, must get a fresh reminder
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "second", "status": "completed", "reason": "ok"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
}

// TestAgentLoop_ReopensTaskAndRedoesWork covers the review-rejects-work
// cycle: a completed task is reopened and the action behind it runs again.
func TestAgentLoop_ReopensTaskAndRedoesWork(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "built"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "open", "reason": "review rejected it"}},
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "rebuilt"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "second", "status": "completed", "reason": "ok"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.True(t, ch.node(t, "alpha").State().Repeated, "the redone action ran again")

	text := transcript(ch.node(t, ir.AgentStepName).GetChatMessages())
	assert.Contains(t, text, `Task "first" is now open`)
}

func TestAgentLoop_RejectsReopeningAnOpenTask(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "open", "reason": "oops"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "ok"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "second", "status": "completed", "reason": "ok"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.Contains(t, transcript(ch.node(t, ir.AgentStepName).GetChatMessages()),
		`task "first" is already open`)
}

// TestAgentLoop_RecordsADecisionTimeline covers the ordering record the
// Status view renders: the dependency graph cannot express what an agent
// did, so the run keeps its own timeline.
func TestAgentLoop_RecordsADecisionTimeline(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: "boom"},
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "alpha ran"}},
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "second", "status": "completed", "reason": "again"}},
	)

	require.Equal(t, ir.PartiallySucceeded, ch.run(t))

	events := agentloop.EventsFromState(ch.node(t, ir.AgentStepName).State().AgentState)
	require.Len(t, events, 5)

	type row struct {
		kind    string
		name    string
		status  string
		attempt int
	}
	got := make([]row, 0, len(events))
	for _, e := range events {
		got = append(got, row{e.Kind, e.Name, e.Status, e.Attempt})
	}

	assert.Equal(t, []row{
		{agentloop.EventAction, "boom", "failed", 1},
		{agentloop.EventAction, "alpha", "succeeded", 1},
		{agentloop.EventTaskStatus, "first", "completed", 0},
		{agentloop.EventAction, "alpha", "succeeded", 2},
		{agentloop.EventTaskStatus, "second", "completed", 0},
	}, got)

	// Turn numbers let the timeline line up with the transcript.
	assert.Equal(t, 1, events[0].Turn)
	assert.Equal(t, 5, events[4].Turn)

	// An action carries timing so the view can show how long it took.
	assert.NotEmpty(t, events[0].StartedAt)
	assert.NotEmpty(t, events[0].FinishedAt)
	assert.Contains(t, events[0].Reason, "exit")
}

// TestAgentLoop_PreservesChildRunLinksAcrossReruns guards drill-down from a
// agent run: every attempt of a step must stay reachable, both from the
// step's own child-run list and from the timeline entry that produced it.
func TestAgentLoop_PreservesChildRunLinksAcrossReruns(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: "alpha"},
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "first", "status": "completed", "reason": "ok"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{"task": "second", "status": "completed", "reason": "ok"}},
	)
	require.Equal(t, ir.Succeeded, ch.run(t))

	// alpha is a plain command step, so it produces no child runs. The timeline
	// still records both attempts, which is what the view lists.
	events := agentloop.EventsFromState(ch.node(t, ir.AgentStepName).State().AgentState)
	actions := make([]agentloop.Event, 0, len(events))
	for _, e := range events {
		if e.Kind == agentloop.EventAction {
			actions = append(actions, e)
		}
	}
	require.Len(t, actions, 2)
	assert.Equal(t, 1, actions[0].Attempt)
	assert.Equal(t, 2, actions[1].Attempt)
}

// TestAgentLoop_SkippedTaskStillSucceeds covers a goal the agent
// judged unnecessary: nothing went wrong, so the run succeeds.
func TestAgentLoop_SkippedTaskStillSucceeds(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "completed", "reason": "alpha ran"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "second", "status": "skipped", "reason": "nothing to do"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	require.NoError(t, ch.runErr)
}

// TestAgentLoop_FailedTaskFailsTheRun covers a goal the agent could
// not achieve: it settles the task, but the run must not report success.
func TestAgentLoop_FailedTaskFailsTheRun(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "completed", "reason": "ok"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "second", "status": "failed", "reason": "no such environment"}},
	)

	require.Equal(t, ir.Failed, ch.run(t))
	require.Error(t, ch.runErr)
	assert.Contains(t, ch.runErr.Error(), "second (no such environment)")
}

// TestAgentLoop_RejectsAnUnknownTaskStatus keeps a bad status from ending
// the run: it is reported back so the agent can correct itself.
func TestAgentLoop_RejectsAnUnknownTaskStatus(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "done-ish", "reason": "?"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "completed", "reason": "ok"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "second", "status": "skipped", "reason": "ok"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	assert.Contains(t, transcript(ch.node(t, ir.AgentStepName).GetChatMessages()),
		`"done-ish" is not a task status`)
}

const agentParamsDAG = `
type: agent
params:
  - GOAL: shipped
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
  system: |
    The operator's instruction is ${params.GOAL}.
steps:
  - name: alpha
    run: echo alpha
tasks:
  - name: only
    description: Finished when ${params.GOAL} is true.
`

// TestAgentLoop_ResolvesPromptVariables covers parameterised instructions:
// the system prompt and the task descriptions are author-written prompt text, so
// a run can be steered by its params rather than by editing the DAG.
func TestAgentLoop_ResolvesPromptVariables(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentParamsDAG,
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "only", "status": "completed", "reason": "ok"}},
	)
	require.Equal(t, ir.Succeeded, ch.run(t))

	// The description the agent judged against is the resolved one, and it
	// is what gets persisted.
	tasks := agentloop.TasksFromState(
		ch.node(t, ir.AgentStepName).State().AgentState)
	require.Len(t, tasks, 1)
	assert.Equal(t, "Finished when shipped is true.", tasks[0].Description)
	assert.NotContains(t, tasks[0].Description, "${")

	// The prompt reached the model with the parameter expanded.
	system := ch.model.lastSystemPrompt()
	assert.Contains(t, system, "The operator's instruction is shipped.")
	assert.NotContains(t, system, "${params.GOAL}")
}

const agentStepSecretsDAG = `
type: agent
secrets:
  - name: MODEL_KEY
    provider: env
    key: AGENT_TEST_MODEL_KEY
  - name: DEPLOY_TOKEN
    ref: prod/deploy
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
  api_key_name: MODEL_KEY
steps:
  - name: deploy
    secrets: [DEPLOY_TOKEN]
    run: %s
    output: RESULT
tasks:
  - name: deployed
    description: done when deploy ran
`

// Spec 032, "Secrets": in a DAG with step scope, an action gets the secrets
// of its list and not the model key, the model call gets the key, and a
// question that the model writes resolves no secret. The value of a secret
// that the action prints is masked in what the model receives and in the
// transcript, also when the action fetches it when it starts, as on a worker,
// where a process that resumes the run does not know the value.
func TestAgentLoop_StepSecrets(t *testing.T) {
	t.Parallel()

	for _, worker := range []bool{false, true} {
		t.Run(fmt.Sprintf("worker=%t", worker), func(t *testing.T) {
			t.Parallel()

			run := test.ForOS(
				`if [ "$DEPLOY_TOKEN" = deploy-secret ]; then echo deploy-ok; fi; echo "$DEPLOY_TOKEN"; printenv MODEL_KEY || echo no-model-key`,
				`if ($env:DEPLOY_TOKEN -eq 'deploy-secret') { 'deploy-ok' }; $env:DEPLOY_TOKEN; if ($null -eq $env:MODEL_KEY) { 'no-model-key' }`)
			ch := setupAgent(t, fmt.Sprintf(agentStepSecretsDAG, test.ShellQuote(run)),
				turn{tool: "deploy"},
				turn{tool: agentloop.AskUserTool, args: map[string]any{"question": "Is ${DEPLOY_TOKEN} right?"}},
			)
			ch.secrets = []string{"MODEL_KEY=model-secret", "DEPLOY_TOKEN=deploy-secret"}
			if worker {
				ch.secrets = ch.secrets[:1]
				ch.runSecrets = func() *runctx.RunSecrets {
					return runctx.NewRunSecrets(
						[]secretref.Ref{{Name: "DEPLOY_TOKEN", Ref: "prod/deploy"}}, fixedStepSecret("deploy-secret"), nil)
				}
			}

			require.Equal(t, ir.Waiting, ch.run(t))
			assert.Equal(t, "Bearer model-secret", ch.model.lastAuthorization())

			observations := ch.model.observations()
			require.Len(t, observations, 1)
			assert.Contains(t, observations[0], "deploy-ok")
			assert.Contains(t, observations[0], "no-model-key")
			assert.NotContains(t, observations[0], "deploy-secret")

			agent := ch.node(t, ir.AgentStepName)
			assert.NotContains(t, transcript(agent.GetChatMessages()), "deploy-secret")
			events := agentloop.EventsFromState(agent.State().AgentState)
			last := events[len(events)-1]
			assert.Equal(t, agentloop.EventAskUser, last.Kind)
			assert.NotContains(t, last.Reason, "deploy-secret")

			restored := roundTripNodes(t, ch, func(node *ir.Node) {
				if node.Step.Name == ir.AskUserStepName {
					node.Status = ir.NodeSucceeded
					node.HumanTaskInput = json.RawMessage(`{"answer":"yes"}`)
				}
			})
			resumed := resumeAgentWith(t, ch, fmt.Sprintf(agentStepSecretsDAG, test.ShellQuote(run)), restored,
				turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
					"task": "deployed", "status": "completed", "reason": "deploy ran"}},
			)
			require.Equal(t, ir.Succeeded, resumed.status)
			resumedObservations := resumed.model.observations()
			require.Len(t, resumedObservations, 2)
			assert.NotContains(t, resumedObservations[0], "deploy-secret",
				"the process that resumes the run sends the masked transcript")
		})
	}
}

// agentRunSecretDAG publishes a secret resolved when the run starts. The
// placeholder is llm.observation_max_bytes.
const agentRunSecretDAG = `
type: agent
secrets:
  - name: API_TOKEN
    provider: env
    key: AGENT_TEST_API_TOKEN
llm:
  provider: local
  model: test-model
  base_url: __DAGU_TEST_MODEL_URL__
  observation_max_bytes: %d
steps:
  - name: fetch
    action: outputs.write
    with:
      values:
        TOKEN: ${API_TOKEN}
tasks:
  - name: fetched
    description: done when fetch ran
`

const agentRunSecretValue = "run-secret-0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"

// runAgentRunSecret runs agentRunSecretDAG with the given observation limit
// and returns the agent node.
func runAgentRunSecret(t *testing.T, maxBytes int) (*agentHelper, *runtime.Node) {
	t.Helper()
	ch := setupAgent(t, fmt.Sprintf(agentRunSecretDAG, maxBytes),
		turn{tool: "fetch"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "fetched", "status": "completed", "reason": "fetch ran"}},
	)
	ch.secrets = []string{"API_TOKEN=" + agentRunSecretValue}
	require.Equal(t, ir.Succeeded, ch.run(t))
	return ch, ch.node(t, ir.AgentStepName)
}

// The transcript is persisted and shown, so a secret resolved when the run
// starts is masked before it enters it, not only when the model is called.
func TestAgentLoop_MasksRunSecretInTranscript(t *testing.T) {
	t.Parallel()

	_, agent := runAgentRunSecret(t, 0)
	text := transcript(agent.GetChatMessages())
	assert.Contains(t, text, "*******")
	assert.NotContains(t, text, agentRunSecretValue)
}

// The observation limit falls inside the secret. A cut before masking would
// leave a part of the value that the masker no longer matches.
func TestAgentLoop_MasksRunSecretBeforeLimit(t *testing.T) {
	t.Parallel()

	// "status: succeeded\noutputs: {"TOKEN":"" is 37 bytes and the marker 24,
	// so a limit of 81 cuts the raw text after the first 20 bytes of the
	// secret.
	ch, _ := runAgentRunSecret(t, 81)
	observations := ch.model.observations()
	require.Len(t, observations, 1)
	assert.Contains(t, observations[0], "*******")
	assert.NotContains(t, observations[0], agentRunSecretValue[:10])
}

// A question that holds a secret of the run is shown to a person and kept
// in the run status, so it is masked there, in the agent state, and in the
// tool-call arguments of the saved transcript. Masked questions can read the
// same, so its answer is not kept and asking it again asks a person again.
func TestAgentLoop_MasksSecretInQuestionAndAnswer(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, fmt.Sprintf(agentRunSecretDAG, 0),
		turn{tool: agentloop.AskUserTool, args: map[string]any{
			"question": "Is " + agentRunSecretValue + " right?"}},
	)
	ch.secrets = []string{"API_TOKEN=" + agentRunSecretValue}
	require.Equal(t, ir.Waiting, ch.run(t))

	ask := ch.node(t, ir.AskUserStepName).NodeData()
	assert.Equal(t, "Is ******* right?", ask.Step.HumanTask.Prompt)
	agent := ch.node(t, ir.AgentStepName)
	saved, err := json.Marshal(agent.GetChatMessages())
	require.NoError(t, err)
	assert.NotContains(t, string(saved), agentRunSecretValue)
	assert.NotContains(t, string(agent.State().AgentState), agentRunSecretValue)

	restored := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == ir.AskUserStepName {
			node.Status = ir.NodeSucceeded
			node.HumanTaskInput = json.RawMessage(`{"answer":"yes, ` + agentRunSecretValue + `"}`)
		}
	})
	resumed := resumeAgentWith(t, ch, fmt.Sprintf(agentRunSecretDAG, 0), restored,
		turn{tool: agentloop.AskUserTool, args: map[string]any{
			"question": "Is " + agentRunSecretValue + " right?"}},
	)
	require.Equal(t, ir.Waiting, resumed.status)
	observations := resumed.model.observations()
	require.Len(t, observations, 1)
	assert.Contains(t, observations[0], "answer: yes, *******")
	assert.NotContains(t, string(resumed.agentState), agentRunSecretValue)
	assert.NotContains(t, string(resumed.agentState), "yes, *******",
		"the answer to a masked question is not kept for reuse")
}

// The output limit of a child run summary falls inside a secret. A cut
// before masking would leave a part of the value that the masker no longer
// matches.
func TestChildRunSummaryMasksBeforeLimit(t *testing.T) {
	t.Parallel()

	store := memstore.New()
	root := ir.NewDAGRunRef("root", "root-run")
	attempt, err := store.BeginAttempt(context.Background(), runstate.BeginAttemptRequest{
		DAG:        &ir.DAG{Name: "child"},
		RunID:      "child-run",
		RootDAGRun: root,
	})
	require.NoError(t, err)

	vars := &collections.SyncMap{}
	vars.Store("out", "out="+strings.Repeat("a", 1990)+agentRunSecretValue)
	require.NoError(t, attempt.RecordStatus(context.Background(), ir.DAGRunStatus{
		Name: "child", DAGRunID: "child-run", Status: ir.Succeeded,
		Nodes: []*ir.Node{{
			Step:            ir.Step{Name: "s1"},
			Status:          ir.NodeSucceeded,
			OutputVariables: vars,
		}},
	}))

	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "root"}, "root-run", "root.log",
		runctx.WithRootDAGRun(root), runctx.WithRunStateStore(store),
		runtime.WithSecrets([]string{"API_TOKEN=" + agentRunSecretValue}))
	summary := runtime.ChildRunSummary(ctx, "child-run", false)
	assert.Contains(t, summary, "*******")
	assert.NotContains(t, summary, agentRunSecretValue[:10])
}

// fixedStepSecret gives its value to each step that fetches a secret.
type fixedStepSecret string

func (v fixedStepSecret) ResolveStepReference(context.Context, string, secretref.Ref) (string, error) {
	return string(v), nil
}

// TestAgentLoop_AsksTheUserAndResumesWithTheAnswer covers a question the
// DAG author never wrote: the agent composes it, the run waits on a person,
// and the reply comes back as the next observation.
func TestAgentLoop_AsksTheUserAndResumesWithTheAnswer(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG,
		turn{tool: agentloop.AskUserTool, args: map[string]any{
			"question": "Which config should alpha use?"}},
	)

	require.Equal(t, ir.Waiting, ch.run(t))

	ask := ch.node(t, ir.AskUserStepName)
	require.Equal(t, ir.NodeWaiting, ask.State().Status)

	// The question the agent wrote is what a person is shown.
	events := agentloop.EventsFromState(
		ch.node(t, ir.AgentStepName).State().AgentState)
	last := events[len(events)-1]
	assert.Equal(t, agentloop.EventAskUser, last.Kind)
	assert.Equal(t, "Which config should alpha use?", last.Reason)

	// Answering it is an ordinary human task completion.
	restored := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == ir.AskUserStepName {
			node.Status = ir.NodeSucceeded
			node.HumanTaskInput = json.RawMessage(`{"answer":"use config-b"}`)
		}
	})

	resumed := resumeAgentWith(t, ch, agentDAG, restored,
		turn{tool: "alpha"},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "completed", "reason": "ran with config-b"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "second", "status": "skipped", "reason": "not needed"}},
	)

	require.Equal(t, ir.Succeeded, resumed.status)
	assert.Contains(t, resumed.transcript, "answer: use config-b",
		"the reply reaches the agent as prose, not as a form payload")
}

// TestAgentLoop_RefusesToAskTheSameQuestionTwice guards the person on the
// other end: each question suspends the run, so an agent that ignores the
// answer it was given must not be able to ask again.
func TestAgentLoop_RefusesToAskTheSameQuestionTwice(t *testing.T) {
	t.Parallel()

	const question = "Which environment?"
	ch := setupAgent(t, agentDAG,
		turn{tool: agentloop.AskUserTool, args: map[string]any{"question": question}},
	)
	require.Equal(t, ir.Waiting, ch.run(t))

	restored := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == ir.AskUserStepName {
			node.Status = ir.NodeSucceeded
			node.HumanTaskInput = json.RawMessage(`{"answer":"staging"}`)
		}
	})

	resumed := resumeAgentWith(t, ch, agentDAG, restored,
		// The model asks again instead of using the answer it was given.
		turn{tool: agentloop.AskUserTool, args: map[string]any{"question": question}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "first", "status": "completed", "reason": "staging it is"}},
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "second", "status": "skipped", "reason": "not needed"}},
	)

	// The run finishes rather than suspending a second time.
	require.Equal(t, ir.Succeeded, resumed.status)
	assert.Contains(t, resumed.transcript, "You already asked this and were told: staging")
}

// TestAgentLoop_FinalizesTheSuspendedActionEvent covers the timeline after a
// resume: an action recorded as waiting must not stay that way once it finished.
func TestAgentLoop_FinalizesTheSuspendedActionEvent(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentHumanTaskDAG,
		turn{tool: "review"},
	)
	require.Equal(t, ir.Waiting, ch.run(t))

	restored := roundTripNodes(t, ch, func(node *ir.Node) {
		if node.Step.Name == "review" {
			node.Status = ir.NodeSucceeded
			node.HumanTaskInput = json.RawMessage(`{"approved":true}`)
			node.FinishedAt = stringutil.FormatTime(time.Now())
		}
	})

	resumed := resumeAgentWith(t, ch, agentHumanTaskDAG, restored,
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "shipped", "status": "completed", "reason": "approved"}},
	)
	require.Equal(t, ir.Succeeded, resumed.status)

	events := agentloop.EventsFromState(resumed.agentState)
	var review *agentloop.Event
	for i := range events {
		if events[i].Name == "review" {
			review = &events[i]
		}
	}
	require.NotNil(t, review)
	assert.Equal(t, ir.NodeSucceeded.String(), review.Status,
		"the waiting entry is updated once the answer arrives")
	assert.NotEmpty(t, review.FinishedAt)
}

const agentArrayModelDAG = `
type: agent
params:
  - PROVIDER: local
llm:
  model:
    - provider: ${params.PROVIDER}
      name: test-model
      base_url: __DAGU_TEST_MODEL_URL__
  max_tool_iterations: 3
steps:
  - name: alpha
    run: echo alpha
tasks:
  - name: only
    description: Finished immediately.
`

// TestAgentLoop_UsesArrayFormModel covers llm.model written as a list with
// value references. The legacy provider and model fields are empty in that shape,
// so an agent that reads them directly cannot reach a provider at all.
func TestAgentLoop_UsesArrayFormModel(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentArrayModelDAG,
		turn{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "only", "status": "completed", "reason": "ok"}},
	)

	require.Equal(t, ir.Succeeded, ch.run(t))
	require.NoError(t, ch.runErr)
}

const agentFallbackModelsDAG = `
type: agent
llm:
  model:
    - provider: local
      name: primary-model
      base_url: __DAGU_TEST_MODEL_URL__
    - provider: local
      name: fallback-model
      base_url: __DAGU_TEST_MODEL_URL__
  max_tool_iterations: 5
steps:
  - name: alpha
    run: echo alpha
  - name: beta
    run: echo beta
tasks:
  - name: finished
    description: Finished when alpha and beta ran.
`

const agentThreeModelsDAG = `
type: agent
llm:
  model:
    - provider: local
      name: primary-model
      base_url: __DAGU_TEST_MODEL_URL__
    - provider: local
      name: fallback-one
      base_url: __DAGU_TEST_MODEL_URL__
    - provider: local
      name: fallback-two
      base_url: __DAGU_TEST_MODEL_URL__
  max_tool_iterations: 5
steps:
  - name: alpha
    run: echo alpha
  - name: beta
    run: echo beta
tasks:
  - name: finished
    description: Finished when alpha and beta ran.
`

func TestAgentLoop_FallsBackMidConversation(t *testing.T) {
	t.Parallel()

	primary := &fakeModel{turns: []turn{{tool: "alpha"}}}
	primary.failWithStatusFromRequest(http.StatusUnauthorized, 2)
	fallback := &fakeModel{turns: []turn{
		{tool: "beta"},
		{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "finished", "status": "completed", "reason": "both ran"}},
	}}
	ch := setupAgentModels(t, agentFallbackModelsDAG, primary, fallback)

	require.Equal(t, ir.Succeeded, ch.run(t))
	require.NoError(t, ch.runErr)
	assert.Equal(t, 2, primary.requestCount())
	assert.Equal(t, 2, fallback.requestCount())

	var models []string
	for _, msg := range ch.node(t, ir.AgentStepName).GetChatMessages() {
		if msg.Role == ir.LLMRoleAssistant && msg.Metadata != nil {
			models = append(models, msg.Metadata.Model)
		}
	}
	assert.Equal(t, []string{"primary-model", "fallback-model", "fallback-model"}, models)
	assert.Contains(t, strings.Join(fallback.observations(), "\n"), "alpha")
}

// A model request that the agent sends again leaves a line in the log of the
// agent, which the person who watches the run sees.
func TestAgentLoop_LogsModelRetries(t *testing.T) {
	t.Parallel()

	ch := setupAgent(t, agentDAG)
	ch.model.failWithStatusFromRequest(http.StatusTooManyRequests, 1)

	require.Equal(t, ir.Failed, ch.run(t))
	stderr, err := os.ReadFile(ch.node(t, ir.AgentStepName).State().Stderr)
	require.NoError(t, err)
	assert.Contains(t, string(stderr), "model request: 429; retrying in 0s (2/6)")
}

func TestAgentLoop_RecoversContextBeforeFallback(t *testing.T) {
	t.Parallel()

	primary := &fakeModel{turns: []turn{
		{tool: "alpha"},
		{tool: "beta"},
		{tool: agentloop.SetTaskStatusTool, args: map[string]any{
			"task": "finished", "status": "completed", "reason": "both ran"}},
	}}
	primary.failContextOnRequests(3)
	fallback := &fakeModel{}
	ch := setupAgentModels(t, agentFallbackModelsDAG, primary, fallback)

	require.Equal(t, ir.Succeeded, ch.run(t))
	require.NoError(t, ch.runErr)
	assert.Equal(t, 4, primary.requestCount())
	assert.Zero(t, fallback.requestCount())
}

func TestAgentLoop_FailsAfterAllModelsAreExhausted(t *testing.T) {
	t.Parallel()

	primary := &fakeModel{turns: []turn{{tool: "alpha"}}}
	primary.failWithStatusFromRequest(http.StatusUnauthorized, 2)
	fallbackOne := &fakeModel{turns: []turn{{tool: "beta"}}}
	fallbackOne.failWithStatusFromRequest(http.StatusUnauthorized, 2)
	fallbackTwo := &fakeModel{}
	fallbackTwo.failWithStatusFromRequest(http.StatusUnauthorized, 1)
	ch := setupAgentModels(
		t, agentThreeModelsDAG, primary, fallbackOne, fallbackTwo)

	require.Equal(t, ir.Failed, ch.run(t))
	require.Error(t, ch.runErr)
	var apiErr *llm.APIError
	require.ErrorAs(t, ch.runErr, &apiErr)
	assert.Equal(t, http.StatusUnauthorized, apiErr.StatusCode)
	assert.ErrorContains(t, ch.runErr, "all 3 agent models exhausted")
	assert.ErrorContains(t, ch.runErr, "local/primary-model")
	assert.ErrorContains(t, ch.runErr, "local/fallback-one")
	assert.ErrorContains(t, ch.runErr, "local/fallback-two")
	assert.Equal(t, 2, primary.requestCount())
	assert.Equal(t, 2, fallbackOne.requestCount())
	assert.Equal(t, 1, fallbackTwo.requestCount())
}

func TestChildRunSummaryTruncatesOutputOnRuneBoundary(t *testing.T) {
	t.Parallel()

	// The 2000-byte output budget can land inside a multibyte rune; the
	// summary carried into the next agent prompt must stay valid UTF-8.
	store := memstore.New()
	root := ir.NewDAGRunRef("root", "root-run")
	attempt, err := store.BeginAttempt(context.Background(), runstate.BeginAttemptRequest{
		DAG:        &ir.DAG{Name: "child"},
		RunID:      "child-run",
		RootDAGRun: root,
	})
	require.NoError(t, err)

	vars := &collections.SyncMap{}
	vars.Store("out", "out="+strings.Repeat("a", 1999)+"界")
	require.NoError(t, attempt.RecordStatus(context.Background(), ir.DAGRunStatus{
		Name: "child", DAGRunID: "child-run", Status: ir.Succeeded,
		Nodes: []*ir.Node{{
			Step:            ir.Step{Name: "s1"},
			Status:          ir.NodeSucceeded,
			OutputVariables: vars,
		}},
	}))

	ctx := runctx.WithContext(context.Background(), runctx.Context{
		RootDAGRun:    root,
		RunStateStore: store,
	})
	summary := runtime.ChildRunSummary(ctx, "child-run", false)
	require.Contains(t, summary, "outputs:")
	assert.True(t, utf8.ValidString(summary))
}

// TestAgentArgsReachTheChildAsSent follows tool arguments down the path of a
// child run: MergeParams, the evaluation of the step's child params in the
// parent run, then the param parser of the child. Each value must arrive as
// the model sent it, without adding a param, changing the pinned TARGET, or
// expanding a variable or secret of the parent run.
func TestAgentArgsReachTheChildAsSent(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	parent, err := spec.LoadYAML(th.Context, []byte(
		"env:\n  - API_TOKEN: s3cret\nsteps:\n  - name: a\n    run: echo hi\n"))
	require.NoError(t, err)
	ctx := runtime.NewContext(th.Context, parent, "run-id", path.Join(t.TempDir(), "run.log"),
		runtime.WithSecrets([]string{"DB_PASSWORD=hunter2"}))
	child := []byte("params:\n  - QUERY: \"\"\n  - TEXT: \"\"\n  - TARGET: staging\n" +
		"steps:\n  - name: a\n    run: echo hi\n")
	injected := " TARGET=evil "

	tests := []struct {
		name  string
		query any
		want  string
	}{
		{name: "TrailingBackslash", query: `x\`, want: `x\`},
		{name: "Quote", query: `x" TARGET="evil`, want: `x" TARGET="evil`},
		{name: "EscapedQuote", query: `x\" TARGET=\"evil`, want: `x\" TARGET=\"evil`},
		{name: "Newline", query: "x\nTARGET=evil", want: "x\nTARGET=evil"},
		{name: "EqualsAndSpaces", query: "a=b c d=e", want: "a=b c d=e"},
		{name: "ParentVariables", query: "${API_TOKEN} $API_TOKEN ${DB_PASSWORD}",
			want: "${API_TOKEN} $API_TOKEN ${DB_PASSWORD}"},
		{name: "EscapedDollar", query: `\$API_TOKEN \\$API_TOKEN`, want: `\$API_TOKEN \\$API_TOKEN`},
		{name: "CommandText", query: "$(id) `id`", want: "$(id) `id`"},
		{name: "NonASCII", query: "日本語 é", want: "日本語 é"},
		{name: "Empty", query: "", want: ""},
		{name: "List", query: []any{`x\`, "$API_TOKEN"}, want: `["x\\","$API_TOKEN"]`},
		{name: "Object", query: map[string]any{"k": `v\`}, want: `{"k":"v\\"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := agentloop.MergeParams(`TARGET="prod"`,
				map[string]any{"QUERY": tt.query, "TEXT": injected},
				map[string]struct{}{"TARGET": {}})
			params, err := spec.MapParamValues(raw, func(text string) (string, error) {
				return runtime.ResolveString(ctx, text, cmnvalue.SubDAGParamsField("sub_dag.params"))
			})
			require.NoError(t, err)
			dag, err := spec.LoadYAML(th.Context, child, spec.WithParams(params))
			require.NoError(t, err)
			assert.Equal(t, []string{"QUERY=" + tt.want, "TEXT=" + injected, "TARGET=prod"}, dag.Params)
		})
	}
}

// The run's deadline that cuts a DAG precondition short aborts an agent
// DAG and is its error.
func TestAgentLoop_PreconditionInterruptedByRunDeadline(t *testing.T) {
	t.Parallel()

	yaml := strings.Replace(agentDAG, "steps:",
		"preconditions:\n  - condition: \""+test.Sleep(30*time.Second)+"\"\nsteps:", 1)
	ch := setupAgent(t, yaml)
	ctx, cancel := context.WithTimeout(ch.Context, 200*time.Millisecond)
	defer cancel()
	ch.Context = ctx

	require.Equal(t, ir.Aborted, ch.run(t))
	require.ErrorIs(t, ch.runErr, context.DeadlineExceeded)
}
