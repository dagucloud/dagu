// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package foreach

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	cmnconfig "github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/llm"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin/command"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForeachStatusDetailsIdentifyItems(t *testing.T) {
	t.Parallel()

	items := []expandedItem{
		{index: 0, key: "0", value: "customer-a"},
		{index: 1, key: "1", value: map[string]any{"customer": "customer-b"}},
	}
	results := []itemResult{
		{Index: 0, Key: "0", Status: ir.NodeFailed.String()},
		{Index: 1, Key: "1", Status: ir.NodeSucceeded.String()},
	}

	assert.Equal(t, []ir.NodeStatusDetail{
		{Label: "customer-a", Status: ir.NodeFailed},
		{Label: `{"customer":"customer-b"}`, Status: ir.NodeSucceeded},
	}, foreachStatusDetails(items, results, false))
}

func TestForeachStatusDetailsUseConfiguredKeys(t *testing.T) {
	t.Parallel()

	items := []expandedItem{{index: 0, key: "customer-a", value: map[string]any{"id": 42}}}
	results := []itemResult{{Index: 0, Key: "customer-a", Status: ir.NodeFailed.String()}}

	assert.Equal(t, []ir.NodeStatusDetail{
		{Label: "customer-a", Status: ir.NodeFailed},
	}, foreachStatusDetails(items, results, true))
}

func TestSummarizeLeavesUnstartedItemsOutOfTheFailedCount(t *testing.T) {
	t.Parallel()

	results := []itemResult{
		{Index: 0, Status: ir.NodeSucceeded.String()},
		{Index: 1, Status: ir.NodeFailed.String(), Error: "exit status 1"},
		{Index: 2, Status: ir.NodeNotStarted.String()},
	}
	outcome := summarize(results, nil)
	assert.Equal(t, 3, outcome.total)
	assert.Equal(t, 1, outcome.failed)
	assert.NoError(t, outcome.err)

	allFailed := summarize(results[1:2], nil)
	assert.EqualError(t, allFailed.err, "all 1 item bodies failed; first error: exit status 1")
}

// The step's error keeps a masked read in a body, so it is neither retried
// nor marked successful, but no other body error: a body's timeout is not the
// step's own.
func TestSummarizeKeepsOnlyAMaskedRead(t *testing.T) {
	t.Parallel()

	read := &cmnvalue.MaskedReadError{Step: "login", Output: "TOKEN"}
	masked := summarize([]itemResult{{Status: ir.NodeFailed.String(), Error: read.Error(), err: read}}, nil)
	assert.ErrorIs(t, masked.err, read)

	// The masked read is kept whichever body failed first.
	maskedLater := summarize([]itemResult{
		{Status: ir.NodeFailed.String(), Error: "exit status 1"},
		{Status: ir.NodeFailed.String(), Error: read.Error(), err: read},
	}, nil)
	assert.ErrorIs(t, maskedLater.err, read)
	assert.EqualError(t, maskedLater.err, "all 2 item bodies failed; first error: exit status 1")

	timedOut := summarize([]itemResult{{Status: ir.NodeFailed.String(), Error: "deadline", err: context.DeadlineExceeded}}, nil)
	require.Error(t, timedOut.err)
	assert.NotErrorIs(t, timedOut.err, context.DeadlineExceeded)
	assert.EqualError(t, timedOut.err, "all 1 item bodies failed; first error: deadline")

	unsettled := errors.Join(context.DeadlineExceeded, runtimeexec.Unsettled(errors.New("unconfirmed press")))
	unsettledOutcome := summarize([]itemResult{
		{Status: ir.NodeFailed.String(), Error: "exit status 1"},
		{Status: ir.NodeFailed.String(), Error: unsettled.Error(), err: unsettled},
	}, nil)
	require.Error(t, unsettledOutcome.err)
	assert.True(t, runtimeexec.IsUnsettled(unsettledOutcome.err))
	assert.NotErrorIs(t, unsettledOutcome.err, context.DeadlineExceeded)
	assert.EqualError(t, unsettledOutcome.err, "all 2 item bodies failed; first error: exit status 1")
}

// A run without a log directory keeps body logs in a scratch directory that
// must not outlive the item: nothing records its path, so nothing else
// could ever remove it.
func TestRunItemRemovesScratchLogDir(t *testing.T) {
	tmpDir := t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, tmpDir)
	}

	e := &foreachExecutor{step: ir.Step{
		Name: "each",
		Foreach: &ir.ForeachConfig{
			Items: []any{"a"},
			Steps: []ir.Step{{Name: "body", ID: "body", Command: "true"}},
		},
	}}
	e.SetStdout(io.Discard)
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "each"}, "run-1", "")
	require.NoError(t, e.Run(ctx))

	leftover, err := filepath.Glob(filepath.Join(tmpDir, scratchLogDirPrefix+"*"))
	require.NoError(t, err)
	assert.Empty(t, leftover, "the scratch log directory should be removed")
}

// failingWriter refuses every write.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// unsettledBodyExecutor stands for a body step that failed unsettled.
type unsettledBodyExecutor struct{}

func (unsettledBodyExecutor) SetStdout(io.Writer)  {}
func (unsettledBodyExecutor) SetStderr(io.Writer)  {}
func (unsettledBodyExecutor) Kill(os.Signal) error { return nil }
func (unsettledBodyExecutor) Run(context.Context) error {
	return runtimeexec.Unsettled(errors.New("unconfirmed press"))
}

// A failed write of the aggregate does not hide that a body failed unsettled.
func TestUnsettledSurvivesFailedAggregate(t *testing.T) {
	executorType := "test-foreach-unsettled"
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return unsettledBodyExecutor{}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	e := &foreachExecutor{step: ir.Step{
		Name: "each",
		Foreach: &ir.ForeachConfig{
			Items: []any{"a"},
			Steps: []ir.Step{{Name: "act", ID: "act", ExecutorConfig: ir.ExecutorConfig{Type: executorType}}},
		},
	}}
	e.SetStdout(failingWriter{})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "each"}, "run-1", "", runtime.WithDAGRunLogDir(t.TempDir()))

	err := e.Run(ctx)
	require.Error(t, err)
	assert.True(t, runtimeexec.IsUnsettled(err))
	assert.ErrorContains(t, err, "disk full")
}

// An item whose body cannot even be planned has no body logs, but its
// record must still say it failed, or the item list shows it as not started
// while the aggregate counts it as failed.
func TestRunItemRecordsFailureBeforeBodyRuns(t *testing.T) {
	t.Parallel()

	e := &foreachExecutor{
		step: ir.Step{
			Name: "each",
			Foreach: &ir.ForeachConfig{
				Steps: []ir.Step{{Name: "body", Command: "true", Depends: []string{"missing"}}},
			},
		},
		stepDir: t.TempDir(),
	}
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "each"}, "run-1", "")
	result := e.runItem(ctx, expandedItem{index: 0, key: "0", value: "a"})
	require.Equal(t, ir.NodeFailed.String(), result.Status)
	require.NotEmpty(t, result.Error)

	data, err := os.ReadFile(filepath.Join(e.stepDir, "0", "status.json"))
	require.NoError(t, err)
	var record ir.ForeachItemStatus
	require.NoError(t, json.Unmarshal(data, &record))
	assert.Equal(t, ir.NodeFailed, record.Status)
	assert.Equal(t, result.Error, record.Error)
	assert.NotEmpty(t, record.FinishedAt)
	assert.Empty(t, record.Steps)
}

// operationsExecutor stands for a body step that drives an agent, such as a
// browser step: item 0 needs the model to fix its operation, item 1 replays
// it, and item 2 is refused with an error naming the secret it typed. Every
// item's session also names the secret in an answered question.
type operationsExecutor struct {
	session *ir.AgentSession
}

const operationsSecret = "vendor-token-1234"

func (e *operationsExecutor) SetStdout(io.Writer)                {}
func (e *operationsExecutor) SetStderr(io.Writer)                {}
func (e *operationsExecutor) Kill(os.Signal) error               { return nil }
func (e *operationsExecutor) SetAgentSession(s *ir.AgentSession) { e.session = s }
func (e *operationsExecutor) GetAgentSession() *ir.AgentSession  { return e.session }
func (e *operationsExecutor) Run(ctx context.Context) error {
	index := runtime.GetEnv(ctx).Foreach["index"]
	event := ir.AgentSessionEvent{Type: "tool", Name: "act", Status: "cache-hit", Via: "element", Content: "Type " + operationsSecret + " into the vendor field"}
	if index == "0" {
		llm.RecordUsage(ctx, llm.UsageRecord{Provider: "openrouter", Model: "test/model", Usage: llm.Usage{PromptTokens: 40, CompletionTokens: 2, TotalTokens: 42}})
		event.Status, event.Via, event.Tokens = "healed", "model", 42
	}
	e.session = &ir.AgentSession{
		Provider: "browser", State: ir.AgentSessionSucceeded, Events: []ir.AgentSessionEvent{event},
		Interactions: []ir.AgentInteraction{{
			ID: "ask-1", Kind: ir.AgentInteractionQuestion, Status: ir.AgentInteractionAnswered,
			Questions: []ir.AgentQuestion{{Header: "Code", Question: "Is " + operationsSecret + " the vendor code?",
				Options: []ir.AgentQuestionOption{{Label: operationsSecret}}}},
			Answers: [][]string{{operationsSecret}},
		}},
	}
	if index == "2" {
		return errors.New("site refused " + operationsSecret)
	}
	return nil
}

// Each item's record keeps its body steps' agent sessions and model usage,
// with the run's secrets masked as the run status masks them.
func TestItemRecordKeepsBodyAgentSessions(t *testing.T) {
	executorType := "test-foreach-operations"
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &operationsExecutor{}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	logDir := t.TempDir()
	e := &foreachExecutor{step: ir.Step{
		Name: "each",
		Foreach: &ir.ForeachConfig{
			Items: []any{"a", "b", "c"},
			Steps: []ir.Step{{Name: "enter", ID: "enter", ExecutorConfig: ir.ExecutorConfig{Type: executorType}}},
		},
	}}
	e.SetStdout(io.Discard)
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "each"}, "run-1", "",
		runtime.WithDAGRunLogDir(logDir),
		runtime.WithSecrets([]string{"VENDOR_TOKEN=" + operationsSecret}))
	require.NoError(t, e.Run(ctx))

	readStep := func(index string) ir.ForeachBodyStepStatus {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(logDir, logpath.ForeachLogDirName, "each", index, logpath.ForeachItemStatusFile))
		require.NoError(t, err)
		var record ir.ForeachItemStatus
		require.NoError(t, json.Unmarshal(data, &record))
		require.Len(t, record.Steps, 1)
		require.NotContains(t, string(data), operationsSecret)
		return record.Steps[0]
	}

	healed := readStep("0")
	require.NotNil(t, healed.AgentSession)
	require.Len(t, healed.AgentSession.Events, 1)
	assert.Equal(t, "healed", healed.AgentSession.Events[0].Status)
	assert.Equal(t, "Type ******* into the vendor field", healed.AgentSession.Events[0].Content)
	require.NotNil(t, healed.ModelUsage)
	assert.Equal(t, []ir.ModelUsage{{Provider: "openrouter", Model: "test/model", Calls: 1, InputTokens: 40, OutputTokens: 2}}, healed.ModelUsage.Total())

	replayed := readStep("1")
	require.NotNil(t, replayed.AgentSession)
	assert.Equal(t, "cache-hit", replayed.AgentSession.Events[0].Status)
	assert.Empty(t, replayed.ModelUsage.Total())

	refused := readStep("2")
	assert.Equal(t, ir.NodeFailed, refused.Status)
	assert.Contains(t, refused.Error, "site refused *******")
	require.NotNil(t, refused.AgentSession)
}

// A reader finds the items of a step of this version even when a step of an
// earlier version could have shared its directory, as fetch data could with
// fetch_data.
func TestStepDirIsFoundBesideSimilarNames(t *testing.T) {
	executorType := "test-foreach-found"
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &itemExecutor{report: func(string) {}}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	logDir := t.TempDir()
	e := &foreachExecutor{step: ir.Step{
		Name: "fetch_data",
		Foreach: &ir.ForeachConfig{
			Items: []any{"a"},
			Steps: []ir.Step{{Name: "body", ExecutorConfig: ir.ExecutorConfig{Type: executorType}}},
		},
	}}
	e.SetStdout(io.Discard)
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "each"}, "run-1", "", runtime.WithDAGRunLogDir(logDir))
	require.NoError(t, e.Run(ctx))

	dir := logpath.ForeachStepDir(logDir, "fetch_data", []string{"fetch data", "fetch_data"})
	require.NotEmpty(t, dir)
	assert.FileExists(t, filepath.Join(dir, logpath.ForeachItemsFile))
}

// itemExecutor stands for a body step and reports the foreach item it runs
// in.
type itemExecutor struct {
	report func(item string)
}

func (e *itemExecutor) SetStdout(io.Writer)  {}
func (e *itemExecutor) SetStderr(io.Writer)  {}
func (e *itemExecutor) Kill(os.Signal) error { return nil }
func (e *itemExecutor) Run(ctx context.Context) error {
	e.report(runtime.GetEnv(ctx).ForeachItem)
	return nil
}

// Every item body, of a nested foreach too, tells its body steps an item
// identity of its own, and the same one each time the step runs.
func TestBodyStepsKnowTheirItem(t *testing.T) {
	executorType := "test-foreach-item"
	var mu sync.Mutex
	var items []string
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &itemExecutor{report: func(item string) {
			mu.Lock()
			defer mu.Unlock()
			items = append(items, item)
		}}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	look := ir.Step{Name: "look", ID: "look", ExecutorConfig: ir.ExecutorConfig{Type: executorType}}
	inner := ir.Step{
		Name: "inner", ID: "inner", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeForeach},
		Foreach: &ir.ForeachConfig{Items: []any{"x", "y"}, Steps: []ir.Step{look}},
	}
	run := func() []string {
		t.Helper()
		items = nil
		e := &foreachExecutor{step: ir.Step{
			Name:    "each",
			Foreach: &ir.ForeachConfig{Items: []any{"a", "b"}, Steps: []ir.Step{look, inner}},
		}}
		e.SetStdout(io.Discard)
		ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "each"}, "run-1", "", runtime.WithDAGRunLogDir(t.TempDir()))
		require.NoError(t, e.Run(ctx))
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(items)
	}

	first := run()
	require.Len(t, first, 6, "a look in each item and in each item of its inner foreach")
	distinct := map[string]bool{}
	for _, item := range first {
		assert.NotEmpty(t, item)
		distinct[item] = true
	}
	assert.Len(t, distinct, 6, "each body has an item of its own: %q", first)
	assert.ElementsMatch(t, first, run(), "a body keeps its item from run to run")
}

// callExecutor stands for a body step that calls a child DAG, and reports the
// item and the ID of the child run.
type callExecutor struct{ itemExecutor }

func (e *callExecutor) Run(ctx context.Context) error {
	id := runtime.GenerateSubDAGRunIDForTarget(ctx, "child", "", false)
	e.report(fmt.Sprintf("%v %s", runtime.GetEnv(ctx).Foreach["item"], id))
	return nil
}

// Every item, of a nested foreach too, gets a child run of its own for the
// same call. A retry finds it by the item's key, wherever the item is then.
func TestChildRunIDPerItem(t *testing.T) {
	executorType := "test-foreach-call"
	var mu sync.Mutex
	var calls []string
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &callExecutor{itemExecutor{report: func(call string) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, call)
		}}}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	call := ir.Step{Name: "call", ID: "call", ExecutorConfig: ir.ExecutorConfig{Type: executorType}}
	inner := ir.Step{
		Name: "inner", ID: "inner", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeForeach},
		Foreach: &ir.ForeachConfig{Items: []any{"x", "y"}, As: "item", Steps: []ir.Step{call}},
	}
	run := func(items ...any) []string {
		t.Helper()
		calls = nil
		e := &foreachExecutor{step: ir.Step{
			Name:    "each",
			Foreach: &ir.ForeachConfig{Items: items, As: "item", Key: "${foreach.item}", Steps: []ir.Step{call, inner}},
		}}
		e.SetStdout(io.Discard)
		ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "each"}, "run-1", "", runtime.WithDAGRunLogDir(t.TempDir()))
		require.NoError(t, e.Run(ctx))
		return slices.Clone(calls)
	}

	first := run("a", "b")
	ids := map[string]bool{}
	for _, made := range first {
		_, id, _ := strings.Cut(made, " ")
		ids[id] = true
	}
	assert.Len(t, ids, 6, "a run for each item and each item of its inner foreach: %q", first)
	assert.ElementsMatch(t, first, run("b", "a"))
}

// laneExecutor reports the lane it runs in and stays there for a moment.
type laneExecutor struct{ itemExecutor }

func (e *laneExecutor) Run(ctx context.Context) error {
	lane := runtime.GetEnv(ctx).ForeachLane
	e.report("+" + lane)
	time.Sleep(20 * time.Millisecond)
	e.report("-" + lane)
	return nil
}

// A foreach runs one item at a time in each of its lanes, and no more lanes
// than browser.max_open when each keeps a browser open.
func TestItemsRunInLanes(t *testing.T) {
	for name, tc := range map[string]struct {
		browser map[string]any
		nested  bool
		lanes   int
	}{
		"max_concurrent":     {browser: map[string]any{"share": "shop"}, lanes: 3},
		"a browser per lane": {browser: map[string]any{"share": "shop", "share_scope": "lane"}, lanes: 2},
		"nested":             {browser: map[string]any{"share": "shop", "share_scope": "lane"}, nested: true, lanes: 2},
	} {
		t.Run(name, func(t *testing.T) {
			executorType := "test-foreach-lane"
			var mu sync.Mutex
			running, seen := map[string]bool{}, map[string]bool{}
			runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
				return &laneExecutor{itemExecutor{report: func(event string) {
					mu.Lock()
					defer mu.Unlock()
					lane, starts := event[1:], event[0] == '+'
					assert.NotEqual(t, starts, running[lane], "lane %s runs one item at a time", lane)
					running[lane], seen[lane] = starts, true
				}}}, nil
			}, nil, registry.ExecutorCapabilities{})
			t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

			body := []ir.Step{{Name: "add", ID: "add", ExecutorConfig: ir.ExecutorConfig{Type: executorType, Config: map[string]any{"browser": tc.browser}}}}
			if tc.nested {
				body = []ir.Step{{Name: "inner", ID: "inner", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeForeach},
					Foreach: &ir.ForeachConfig{Items: []any{"x", "y", "z"}, MaxConcurrent: 3, Steps: body}}}
			}
			e := &foreachExecutor{step: ir.Step{Name: "each", Foreach: &ir.ForeachConfig{
				Items: []any{"a", "b", "c", "d", "e", "f", "g"}, MaxConcurrent: 3, Steps: body,
			}}}
			e.SetStdout(io.Discard)
			e.SetStderr(io.Discard)
			ctx := cmnconfig.WithConfig(context.Background(), &cmnconfig.Config{Browser: cmnconfig.BrowserConfig{MaxOpen: 2}})
			ctx = runtime.NewContext(ctx, &ir.DAG{Name: "each"}, "run-1", "", runtime.WithDAGRunLogDir(t.TempDir()))
			require.NoError(t, e.Run(ctx))
			assert.Len(t, seen, tc.lanes)
		})
	}
}

// A body step has a span of its own, so the trace context of the foreach
// step's span must not reach it as a value the step set itself.
func TestBodyStepsDropForeachTraceContext(t *testing.T) {
	t.Parallel()

	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "each"}, "run-1", "")
	parent := runtime.NewEnv(ctx, ir.Step{Name: "each"})
	parent.Scope = parent.Scope.
		WithEntry("REGION", "eu", cmnvalue.EnvSourceStepEnv).
		WithEntry(runenv.EnvKeyTraceParent, "foreach-span", cmnvalue.EnvSourceStepEnv).
		WithEntry(runenv.EnvKeyTraceState, "foreach-state", cmnvalue.EnvSourceStepEnv)
	ctx = runtime.WithEnv(ctx, parent)

	itemCtx, err := contextWithItemScope(ctx, "each", "item", 0, "0", "a")
	require.NoError(t, err)

	body := runtime.NewEnv(itemCtx, ir.Step{Name: "body"})
	region, ok := body.Scope.Get("REGION")
	require.True(t, ok)
	assert.Equal(t, "eu", region)
	_, ok = body.Scope.Get(runenv.EnvKeyTraceParent)
	assert.False(t, ok)
	_, ok = body.Scope.Get(runenv.EnvKeyTraceState)
	assert.False(t, ok)
}

// Spec 103, "Step scope": a foreach step hands its items to body steps that
// get no secret, so in a DAG with step scope its items resolve without one,
// whatever the foreach step lists.
func TestExpandItemsWithoutSecrets(t *testing.T) {
	t.Parallel()

	expand := func(scoped bool) ([]expandedItem, error) {
		step := ir.Step{Name: "each", Foreach: &ir.ForeachConfig{As: "item", Items: []any{"${GIT_TOKEN}"}}}
		if scoped {
			step.Secrets = []string{"GIT_TOKEN"}
		}
		dag := &ir.DAG{Name: "each", Steps: []ir.Step{step}}
		ctx := runtime.NewContext(context.Background(), dag, "run-1", "",
			runtime.WithSecrets([]string{"GIT_TOKEN=git-value"}))
		ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
		return (&foreachExecutor{step: step}).expandItems(ctx)
	}

	items, err := expand(true)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "${GIT_TOKEN}", items[0].value, "the reference finds no secret")

	items, err = expand(false)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "git-value", items[0].value, "a DAG without step scope keeps Spec 069")
}

// Integers past 2^53 must keep every digit. Two nearby ids round to one
// float64, so a key taken from the id is reported as a duplicate and both
// bodies would otherwise see the rounded value. A retry reads the DAG back
// from JSON and must expand the same items.
func TestExpandItemsKeepsIntegersPastFloat64(t *testing.T) {
	t.Parallel()

	const (
		first  = "1234567890123456789"
		second = "1234567890123456788"
	)
	left, err := strconv.ParseFloat(first, 64)
	require.NoError(t, err)
	right, err := strconv.ParseFloat(second, 64)
	require.NoError(t, err)
	require.Equal(t, left, right, "the two ids must collapse to one float64")
	n1, err := strconv.ParseInt(first, 10, 64)
	require.NoError(t, err)
	n2, err := strconv.ParseInt(second, 10, 64)
	require.NoError(t, err)

	ids := []string{first, second}
	tests := []struct {
		name  string
		cfg   ir.ForeachConfig
		field string // the field of an object item that holds the id; empty for a scalar item
	}{
		{
			name:  "json objects",
			field: "id",
			cfg: ir.ForeachConfig{
				As:        "row",
				ItemsExpr: `[{"id":` + first + `},{"id":` + second + `}]`,
				Key:       "${foreach.row.id}",
			},
		},
		{
			name: "json scalars",
			cfg: ir.ForeachConfig{
				As:        "item",
				ItemsExpr: `[` + first + `,` + second + `]`,
				Key:       "${foreach.item}",
			},
		},
		{
			name:  "literal objects",
			field: "id",
			cfg: ir.ForeachConfig{
				As:    "row",
				Items: []any{map[string]any{"id": n1}, map[string]any{"id": n2}},
				Key:   "${foreach.row.id}",
			},
		},
		{
			name: "literal scalars",
			cfg: ir.ForeachConfig{
				As:    "item",
				Items: []any{n1, n2},
				Key:   "${foreach.item}",
			},
		},
	}

	for _, tt := range tests {
		for _, stored := range []bool{false, true} {
			name := tt.name
			if stored {
				name = "stored " + name
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				cfg := tt.cfg
				dag := &ir.DAG{Name: "each", Steps: []ir.Step{{Name: "each", Foreach: &cfg}}}
				if stored {
					data, err := json.Marshal(dag)
					require.NoError(t, err)
					dag = &ir.DAG{}
					require.NoError(t, json.Unmarshal(data, dag))
				}
				step := dag.Steps[0]
				ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
				ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

				items, err := (&foreachExecutor{step: step}).expandItems(ctx)
				require.NoError(t, err)
				require.Len(t, items, 2)
				assert.Equal(t, ids, []string{items[0].key, items[1].key})

				for i, item := range items {
					want := any(json.Number(ids[i]))
					label := ids[i]
					if tt.field != "" {
						want = map[string]any{tt.field: want}
						label = `{"` + tt.field + `":` + ids[i] + `}`
					}
					assert.Equal(t, want, item.value)
					assert.Equal(t, label, foreachItemLabel(item, false))

					// The key expression is the reference a body uses to read the id.
					itemCtx, err := contextWithItemScope(ctx, step.Name, cfg.As, item.index, item.key, item.value)
					require.NoError(t, err)
					got, err := resolveStringValue(itemCtx, cfg.Key, "body")
					require.NoError(t, err)
					assert.Equal(t, ids[i], got)
				}
			})
		}
	}
}

// A number a float64 holds stays a float64.
func TestExpandItemsKeepsFloat64Numbers(t *testing.T) {
	t.Parallel()

	step := ir.Step{Name: "each", Foreach: &ir.ForeachConfig{
		As: "item", ItemsExpr: `[7,0]`, Key: "${foreach.item}",
	}}
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "each"}, "run-1", "")
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
	items, err := (&foreachExecutor{step: step}).expandItems(ctx)
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, []string{"7", "0"}, []string{items[0].key, items[1].key})
	assert.Equal(t, float64(7), items[0].value)
	assert.Equal(t, "7", foreachItemLabel(items[0], false))
}

// A DAG_DIR in env of the foreach step is the user's, and reaches its body
// steps in place of the one that Dagu gives the run.
func TestBodyStepsKeepForeachDAGDir(t *testing.T) {
	t.Parallel()

	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "each"}, "run-1", "",
		runtime.WithDAGDir("/dags/etl"))
	parent := runtime.NewEnv(ctx, ir.Step{Name: "each"})
	parent.Scope = parent.Scope.WithEntry(runenv.EnvKeyDAGDir, "/opt/etl", cmnvalue.EnvSourceStepEnv)
	ctx = runtime.WithEnv(ctx, parent)

	itemCtx, err := contextWithItemScope(ctx, "each", "item", 0, "0", "a")
	require.NoError(t, err)

	body := runtime.NewEnv(itemCtx, ir.Step{Name: "body"})
	dagDir, _ := body.Scope.Get(runenv.EnvKeyDAGDir)
	assert.Equal(t, "/opt/etl", dagDir)
}
