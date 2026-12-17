// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type diagnosisFixture struct {
	session *mcpsdk.ClientSession
	runs    *persis.DAGRunRepository
}

func newDiagnosisFixture(t *testing.T) diagnosisFixture {
	ctx := t.Context()
	cfg := &config.Config{}
	cfg.Paths.DAGRunsDir = filepath.Join(t.TempDir(), "runs")
	cfg.Paths.ProcDir = filepath.Join(t.TempDir(), "proc")
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true}
	runs := persisfile.NewDAGRunRepository(cfg)
	procs := persisfile.NewProcRepository(cfg)
	api := frontendapi.New(nil, runs, nil, procs, runtime.NewManager(runs, procs, cfg), cfg, nil, nil, prometheus.NewRegistry(), nil)
	return diagnosisFixture{session: connectTestClient(t, ctx, NewServer(api)), runs: runs}
}

func (f diagnosisFixture) write(t *testing.T, status ir.DAGRunStatus, retry bool) {
	t.Helper()
	ctx := t.Context()
	dag := &ir.DAG{Name: status.Name}
	opts := persis.DAGRunCreateAttemptOptions{RootDAGRun: status.Root, Retry: retry}
	at := time.Now()
	if retry {
		at = at.Add(time.Second)
	}
	attempt, err := f.runs.CreateAttempt(ctx, dag, at, status.DAGRunID, opts)
	require.NoError(t, err)
	status.AttemptID = attempt.ID()
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))
}

func (f diagnosisFixture) diagnose(t *testing.T, ref ir.DAGRunRef) map[string]any {
	t.Helper()
	result := callTool(t, t.Context(), f.session, toolRead, readInput{Target: "diagnose", Name: ref.Name, DAGRunID: ref.ID})
	require.False(t, result.IsError, structuredMap(t, result))
	return structuredMap(t, result)["data"].(map[string]any)
}

func TestDiagnoseParallelChildren(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	write := func(ref, root, parent ir.DAGRunRef, status ir.Status, nodes ...*ir.Node) {
		t.Helper()
		f.write(t, ir.DAGRunStatus{Name: ref.Name, DAGRunID: ref.ID, Root: root, Parent: parent, Status: status, Nodes: nodes}, false)
	}
	root := ir.NewDAGRunRef("pipeline", "root")
	good := ir.NewDAGRunRef("branch", "good")
	bad := ir.NewDAGRunRef("branch", "bad")
	leaf := ir.NewDAGRunRef("task", "leaf")
	write(root, ir.DAGRunRef{}, ir.DAGRunRef{}, ir.Failed,
		&ir.Node{Step: ir.Step{Name: "fan-out"}, Status: ir.NodeFailed, SubRuns: []ir.SubDAGRun{
			{DAGRunID: good.ID, DAGName: good.Name},
			{DAGRunID: bad.ID, DAGName: bad.Name},
		}},
		&ir.Node{Step: ir.Step{Name: "after"}, Status: ir.NodeAborted, Error: "upstream failed"})
	write(good, root, root, ir.Succeeded, &ir.Node{Step: ir.Step{Name: "success"}, Status: ir.NodeSucceeded})
	write(bad, root, root, ir.Failed, &ir.Node{Step: ir.Step{Name: "call-task"}, Status: ir.NodeFailed,
		SubRuns: []ir.SubDAGRun{{DAGRunID: leaf.ID, DAGName: leaf.Name}}})
	write(leaf, root, bad, ir.Failed, &ir.Node{Step: ir.Step{Name: "work"}, Status: ir.NodeFailed, Error: "exit status 42\nrecent stderr (tail):\nprinted exit status 99"})

	data := f.diagnose(t, root)
	failures := data["failures"].([]any)
	require.Len(t, failures, 1)
	failure := failures[0].(map[string]any)
	require.Equal(t, float64(42), failure["exitCode"])
	path := failure["path"].([]any)
	require.Len(t, path, 3)
	require.Equal(t, "fan-out", path[0].(map[string]any)["step"])
	require.Equal(t, bad.ID, path[1].(map[string]any)["dagRunId"])
	require.Equal(t, "work", path[2].(map[string]any)["step"])
	aborts := data["aborts"].([]any)
	require.Len(t, aborts, 1)
	require.Equal(t, "upstream failed", aborts[0].(map[string]any)["reason"])
}

func TestDiagnoseIncompleteTree(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	refs := []ir.SubDAGRun{{DAGRunID: root.ID}}
	for i := range 70 {
		refs = append(refs, ir.SubDAGRun{DAGRunID: fmt.Sprintf("missing-%d", i)})
	}
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed}, false)
	f.write(t, ir.DAGRunStatus{
		Name: root.Name, DAGRunID: root.ID, Status: ir.Failed, TriggerType: ir.TriggerTypeRetry,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "call"}, Status: ir.NodeFailed, SubRuns: refs, RetryCount: 2}},
	}, true)

	data := f.diagnose(t, ir.NewDAGRunRef(root.Name, "latest"))
	require.Equal(t, root.ID, data["root"].(map[string]any)["dagRunId"])
	require.Equal(t, true, data["truncated"])
	require.Equal(t, float64(64), data["examined"].(map[string]any)["childReferences"])
	gaps := data["gaps"].([]any)
	require.Len(t, gaps, 16)
	require.Equal(t, "duplicate_or_cyclic_child", gaps[0].(map[string]any)["reason"])
	require.Equal(t, "child_unavailable", gaps[1].(map[string]any)["reason"])

	items := data["rootAttempts"].(map[string]any)["items"].([]any)
	require.Len(t, items, 2)
	require.Equal(t, "retry", items[0].(map[string]any)["triggerType"])
	failure := data["failures"].([]any)[0].(map[string]any)
	require.Equal(t, "child_unresolved", failure["reason"])
	require.NotContains(t, failure, "exitCode")
	require.Equal(t, false, failure["stderr"].(map[string]any)["available"])
	require.Equal(t, float64(2), failure["path"].([]any)[0].(map[string]any)["retryCount"])
}

func TestDiagnoseRunningSnapshot(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	startedAt := time.Now().Add(-time.Hour).Format("2006-01-02 15:04:05")
	f.write(t, ir.DAGRunStatus{
		Name: root.Name, DAGRunID: root.ID, Status: ir.Running, StartedAt: startedAt,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "slow"}, Status: ir.NodeRunning, StartedAt: startedAt}},
	}, false)

	data := f.diagnose(t, root)
	stalls := data["possibleStalls"].([]any)
	require.Len(t, stalls, 2)
	require.Equal(t, "long_running_step", stalls[0].(map[string]any)["reason"])
	require.Equal(t, "no_recent_saved_progress", stalls[1].(map[string]any)["reason"])
	require.Contains(t, data["root"].(map[string]any)["startedAt"], "T")
	require.NotContains(t, data["root"], "finishedAt")
	require.Equal(t, "active_run", data["operations"].(map[string]any)["retry"].(map[string]any)["blockedBy"])

	attempt, err := f.runs.FindAttempt(t.Context(), root)
	require.NoError(t, err)
	saved, err := attempt.ReadStatus(t.Context())
	require.NoError(t, err)
	require.Equal(t, ir.Running, saved.Status)
}

func TestDiagnoseUnresolvedParallelBranch(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "fan-out"}, Status: ir.NodeFailed, Error: "exit status 12",
			SubRuns: []ir.SubDAGRun{{DAGRunID: "partial"}, {DAGRunID: "missing"}}}}}, false)
	f.write(t, ir.DAGRunStatus{Name: "branch", DAGRunID: "partial", Root: root, Parent: root, Status: ir.PartiallySucceeded,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "allowed"}, Status: ir.NodeFailed}}}, false)

	data := f.diagnose(t, root)
	failures := data["failures"].([]any)
	require.Len(t, failures, 2)
	wrapper := failures[1].(map[string]any)
	require.Equal(t, "child_unresolved", wrapper["reason"])
	require.NotContains(t, wrapper, "exitCode")
}

func TestDiagnoseAbortedChildOfSkippedStep(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "skipped"}, Status: ir.NodeSkipped,
			SubRuns: []ir.SubDAGRun{{DAGRunID: "aborted"}}}}}, false)
	f.write(t, ir.DAGRunStatus{Name: "branch", DAGRunID: "aborted", Root: root, Parent: root, Status: ir.Aborted}, false)

	data := f.diagnose(t, root)
	require.Len(t, data["aborts"], 1)
	failures := data["failures"].([]any)
	require.Len(t, failures, 1)
	require.Equal(t, "run_failed", failures[0].(map[string]any)["reason"])
}

// Children of a successful step cannot explain the run's failure, so they
// must not use up the child budget before the failing step is reached.
func TestDiagnoseSucceededStepChildren(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	prepared := make([]ir.SubDAGRun, 64)
	for i := range prepared {
		prepared[i] = ir.SubDAGRun{DAGRunID: fmt.Sprintf("prepared-%d", i)}
	}
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed, Nodes: []*ir.Node{
		{Step: ir.Step{Name: "prepare"}, Status: ir.NodeSucceeded, SubRuns: prepared},
		{Step: ir.Step{Name: "process"}, Status: ir.NodeFailed, SubRuns: []ir.SubDAGRun{{DAGRunID: "failed"}}},
	}}, false)
	for _, ref := range prepared {
		f.write(t, ir.DAGRunStatus{Name: "branch", DAGRunID: ref.DAGRunID, Root: root, Parent: root, Status: ir.Succeeded}, false)
	}
	f.write(t, ir.DAGRunStatus{Name: "branch", DAGRunID: "failed", Root: root, Parent: root, Status: ir.Failed,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "work"}, Status: ir.NodeFailed, Error: "exit status 7"}}}, false)

	data := f.diagnose(t, root)
	require.Equal(t, false, data["truncated"])
	require.Empty(t, data["gaps"])
	failures := data["failures"].([]any)
	require.Len(t, failures, 1)
	failure := failures[0].(map[string]any)
	require.Equal(t, float64(7), failure["exitCode"])
	path := failure["path"].([]any)
	require.Len(t, path, 2)
	require.Equal(t, "process", path[0].(map[string]any)["step"])
	require.Equal(t, "work", path[1].(map[string]any)["step"])
}

func TestDiagnoseTruncatedSteps(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	nodes := make([]*ir.Node, 4097)
	nodes[4096] = &ir.Node{Step: ir.Step{Name: "late"}, Status: ir.NodeFailed, Unsettled: true}
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed,
		AutoRetryLimit: 2, Nodes: nodes}, false)

	data := f.diagnose(t, root)
	require.Equal(t, true, data["truncated"])
	require.Equal(t, float64(4096), data["examined"].(map[string]any)["steps"])
	require.Empty(t, data["failures"])
	require.NotContains(t, data["root"], "awaitsAutoRetry")
	require.Equal(t, "auto_retry_status_unknown", data["operations"].(map[string]any)["stop"].(map[string]any)["blockedBy"])
}

func TestDiagnoseAutoRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		steps     int
		limit     int
		disabled  bool
		unsettled bool
		pending   bool
		blocked   string
	}{
		{name: "exact step limit with unsettled failure", steps: 4096, limit: 2, unsettled: true, blocked: "run_not_active"},
		{name: "no retry budget", steps: 1, blocked: "run_not_active"},
		{name: "disabled with budget", steps: 1, disabled: true, limit: 2, blocked: "run_not_active"},
		{name: "pending retry", steps: 1, limit: 2, pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnosisFixture(t)
			root := ir.NewDAGRunRef("pipeline", "root")
			nodes := make([]*ir.Node, tc.steps)
			nodes[tc.steps-1] = &ir.Node{Step: ir.Step{Name: "last"}, Status: ir.NodeFailed, Unsettled: tc.unsettled}
			f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed,
				AutoRetryLimit: tc.limit, RetryDisabled: tc.disabled, Nodes: nodes}, false)

			data := f.diagnose(t, root)
			require.Equal(t, false, data["truncated"])
			require.Equal(t, float64(tc.steps), data["examined"].(map[string]any)["steps"])
			failures := data["failures"].([]any)
			require.Len(t, failures, 1)
			require.Equal(t, "last", failures[0].(map[string]any)["path"].([]any)[0].(map[string]any)["step"])
			stop := data["operations"].(map[string]any)["stop"].(map[string]any)
			assert.Equal(t, tc.blocked, stop["blockedBy"])
			assert.Equal(t, tc.pending, stop["candidate"])
			assert.Equal(t, tc.pending, data["root"].(map[string]any)["awaitsAutoRetry"])
			attempts := data["rootAttempts"].(map[string]any)["items"].([]any)
			require.Len(t, attempts, 1)
			assert.Equal(t, tc.pending, attempts[0].(map[string]any)["awaitsAutoRetry"])
		})
	}
}

func TestDiagnoseActionFailure(t *testing.T) {
	t.Parallel()
	const outputError = "action output does not match outputs schema: missing value"
	for _, tc := range []struct {
		name          string
		actionError   string
		source        ir.ActionFailureSource
		childStatus   ir.Status
		childError    string
		wrapperReason string
		gap           string
	}{
		{name: "propagated", source: ir.ActionFailureChild, actionError: "exit status 42", childStatus: ir.Failed, childError: "exit status 42"},
		{name: "coordinator fallback", source: ir.ActionFailureChild, actionError: "sub DAG run child failed with status: failed", childStatus: ir.Failed},
		{name: "propagated output error", source: ir.ActionFailureChild, actionError: outputError, childStatus: ir.Failed, childError: outputError},
		{name: "independent output error", source: ir.ActionFailureOutput, actionError: outputError, childStatus: ir.Failed, childError: "exit status 42", wrapperReason: "failed"},
		{name: "matching independent output errors", source: ir.ActionFailureOutput, actionError: outputError, childStatus: ir.Failed, childError: outputError, wrapperReason: "failed"},
		{name: "successful child and invalid outputs", source: ir.ActionFailureOutput, actionError: outputError, childStatus: ir.Succeeded, wrapperReason: "failed"},
		{name: "missing child", source: ir.ActionFailureChild, actionError: "exit status 42", wrapperReason: "child_unresolved", gap: "child_unavailable"},
		{name: "missing child and invalid outputs", source: ir.ActionFailureOutput, actionError: outputError, wrapperReason: "failed", gap: "child_unavailable"},
		{name: "known source and changed child", source: ir.ActionFailureChild, actionError: "exit status 42", childStatus: ir.Succeeded, wrapperReason: "child_unresolved", gap: "action_failure_source_unknown"},
		{name: "legacy matching output errors", actionError: outputError, childStatus: ir.Failed, childError: outputError, wrapperReason: "child_unresolved", gap: "action_failure_source_unknown"},
		{name: "legacy matching exit errors", actionError: "exit status 42", childStatus: ir.Failed, childError: "exit status 42", wrapperReason: "child_unresolved", gap: "action_failure_source_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnosisFixture(t)
			root := ir.NewDAGRunRef("pipeline", "root")
			f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed, Nodes: []*ir.Node{{
				Step:   ir.Step{Name: "action", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeAction}},
				Status: ir.NodeFailed, Error: tc.actionError, ActionFailureSource: tc.source, SubRuns: []ir.SubDAGRun{{DAGRunID: "child"}},
			}}}, false)
			if tc.childStatus != ir.NotStarted {
				child := ir.DAGRunStatus{Name: "task", DAGRunID: "child", Root: root, Parent: root, Status: tc.childStatus}
				if tc.childStatus == ir.Failed {
					child.Nodes = []*ir.Node{{Step: ir.Step{Name: "work"}, Status: ir.NodeFailed, Error: tc.childError}}
				}
				f.write(t, child, false)
			}

			data := f.diagnose(t, root)
			gaps := data["gaps"].([]any)
			if tc.gap == "" {
				require.Empty(t, gaps)
			} else {
				require.Len(t, gaps, 1)
				require.Equal(t, tc.gap, gaps[0].(map[string]any)["reason"])
			}
			failures := data["failures"].([]any)
			if tc.childStatus == ir.Failed {
				require.NotEmpty(t, failures)
				leaf := failures[0].(map[string]any)
				path := leaf["path"].([]any)
				require.Len(t, path, 2)
				require.Equal(t, "action", path[0].(map[string]any)["step"])
				require.Equal(t, "work", path[1].(map[string]any)["step"])
				if tc.childError == "exit status 42" {
					require.Equal(t, float64(42), leaf["exitCode"])
				} else {
					require.NotContains(t, leaf, "exitCode")
				}
				failures = failures[1:]
			}
			if tc.wrapperReason == "" {
				require.Empty(t, failures)
				return
			}
			require.Len(t, failures, 1)
			wrapper := failures[0].(map[string]any)
			require.Len(t, wrapper["path"], 1)
			require.Equal(t, tc.wrapperReason, wrapper["reason"])
			require.NotContains(t, wrapper, "exitCode")
		})
	}
}

func TestDiagnoseChildWithoutRef(t *testing.T) {
	t.Parallel()
	for _, executorType := range []string{ir.ExecutorTypeAction, ""} {
		t.Run("executor="+executorType, func(t *testing.T) {
			f := newDiagnosisFixture(t)
			root := ir.NewDAGRunRef("pipeline", "root")
			f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed, Nodes: []*ir.Node{{
				Step:   ir.Step{Name: "call", ExecutorConfig: ir.ExecutorConfig{Type: executorType}},
				Status: ir.NodeFailed, Error: "exit status 42", ActionFailureSource: ir.ActionFailureChild,
			}}}, false)

			data := f.diagnose(t, root)
			gaps := data["gaps"].([]any)
			require.Len(t, gaps, 1)
			require.Equal(t, "child_unavailable", gaps[0].(map[string]any)["reason"])
			failures := data["failures"].([]any)
			require.Len(t, failures, 1)
			failure := failures[0].(map[string]any)
			require.Equal(t, "child_unresolved", failure["reason"])
			require.NotContains(t, failure, "exitCode")
		})
	}
}

func TestDiagnoseStaleDuringRetry(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	step := ir.Step{Name: "call", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeAction}}
	child := ir.SubDAGRun{DAGRunID: "child"}
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Running, Nodes: []*ir.Node{{
		Step: step, Status: ir.NodeRunning, RetryCount: 1, Error: "exit status 42",
		ActionFailureSource: ir.ActionFailureChild, SubRuns: []ir.SubDAGRun{child},
	}}}, false)
	f.write(t, ir.DAGRunStatus{Name: "task", DAGRunID: child.DAGRunID, Root: root, Parent: root, Status: ir.Failed,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "work"}, Status: ir.NodeFailed, Error: "exit status 42"}}}, false)

	attempt, err := f.runs.FindAttempt(t.Context(), root)
	require.NoError(t, err)
	repaired, ok, err := runtime.RepairStaleLocalRun(t.Context(), attempt, &ir.DAG{Name: root.Name, Steps: []ir.Step{step}})
	require.NoError(t, err)
	require.True(t, ok)
	require.Empty(t, repaired.Nodes[0].ActionFailureSource)
	require.Equal(t, []ir.SubDAGRun{child}, repaired.Nodes[0].SubRuns)
	requireInterruptedDiagnosis(t, f.diagnose(t, root))
}

func TestDiagnoseSavedInterruption(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		worker string
		err    string
		marked bool
	}{
		{name: "legacy local", err: runtime.StaleLocalRunError},
		{name: "legacy worker", worker: "worker", err: dispatch.DistributedLeaseExpiredReason("worker")},
		{name: "remote reason includes exit status", worker: "worker", err: "worker exit status 42", marked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnosisFixture(t)
			root := ir.NewDAGRunRef("pipeline", "root")
			finished := time.Now().UTC().Format(time.RFC3339Nano)
			f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed, Error: tc.err,
				WorkerID: tc.worker, FinishedAt: finished, Nodes: []*ir.Node{{
					Step:   ir.Step{Name: "call", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeAction}},
					Status: ir.NodeFailed, Error: tc.err, FinishedAt: finished, RunInterrupted: tc.marked,
					ActionFailureSource: ir.ActionFailureChild, SubRuns: []ir.SubDAGRun{{DAGRunID: "child"}},
				}}}, false)
			requireInterruptedDiagnosis(t, f.diagnose(t, root))
		})
	}
}

func TestDiagnoseLegacyLeaseInterruption(t *testing.T) {
	t.Parallel()
	const reason = "distributed run lease expired: worker worker-1 accepted the task claim but stopped reporting to the owner coordinator"
	require.Equal(t, reason, dispatch.DistributedLeaseExpiredReason("worker-1"))
	for _, tc := range []struct {
		name   string
		worker string
		reason string
		want   string
	}{
		{name: "saved worker", worker: "worker-1", reason: reason, want: "run_interrupted"},
		{name: "missing saved worker", reason: reason, want: "run_interrupted"},
		{name: "different saved worker", worker: "worker-2", reason: reason, want: "failed"},
		{name: "local worker", worker: "local", reason: reason, want: "failed"},
		{name: "empty worker in reason", reason: dispatch.DistributedLeaseExpiredReason(""), want: "failed"},
		{name: "prefixed command error", reason: "command failed: " + reason, want: "failed"},
		{name: "appended command error", reason: reason + ": exit status 42", want: "failed"},
		{name: "multiline command error", reason: dispatch.DistributedLeaseExpiredReason("worker\nexit status 42"), want: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnosisFixture(t)
			root := ir.NewDAGRunRef("pipeline", "root")
			now := time.Now().UTC()
			finished := now.Format(time.RFC3339Nano)
			f.write(t, ir.DAGRunStatus{
				Name: root.Name, DAGRunID: root.ID, Status: ir.Failed, WorkerID: tc.worker, Error: tc.reason, FinishedAt: finished,
				Nodes: []*ir.Node{
					{Step: ir.Step{Name: "pending"}, Status: ir.NodeFailed, Error: tc.reason, StartedAt: "-", FinishedAt: finished},
					{Step: ir.Step{Name: "command"}, Status: ir.NodeFailed, Error: "exit status 42", FinishedAt: finished},
					{Step: ir.Step{Name: "earlier"}, Status: ir.NodeFailed, Error: tc.reason, FinishedAt: now.Add(-time.Second).Format(time.RFC3339Nano)},
				},
			}, false)

			data := f.diagnose(t, root)
			require.Empty(t, data["gaps"])
			failures := data["failures"].([]any)
			require.Len(t, failures, 3)
			pending := failures[0].(map[string]any)
			require.Equal(t, tc.want, pending["reason"])
			if tc.want == "run_interrupted" {
				require.NotContains(t, pending, "exitCode")
			}
			command := failures[1].(map[string]any)
			require.Equal(t, "failed", command["reason"])
			require.Equal(t, float64(42), command["exitCode"])
			require.Equal(t, "failed", failures[2].(map[string]any)["reason"])
		})
	}
}

func requireInterruptedDiagnosis(t *testing.T, data map[string]any) {
	t.Helper()
	require.Empty(t, data["gaps"])
	require.Equal(t, float64(0), data["examined"].(map[string]any)["childReferences"])
	failures := data["failures"].([]any)
	require.Len(t, failures, 1)
	failure := failures[0].(map[string]any)
	require.Equal(t, "run_interrupted", failure["reason"])
	require.NotContains(t, failure, "exitCode")
	path := failure["path"].([]any)
	require.Len(t, path, 1)
	require.Equal(t, "call", path[0].(map[string]any)["step"])
}

func TestDiagnoseReusedAttemptID(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	ctx := t.Context()
	root := ir.NewDAGRunRef("pipeline", "root")
	dag := &ir.DAG{Name: root.Name}
	at := time.Now()
	opts := persis.DAGRunCreateAttemptOptions{AttemptID: "a1b2c3", UniqueAttemptID: true}
	_, err := f.runs.CreateAttempt(ctx, dag, at, root.ID, opts)
	require.NoError(t, err)
	opts.Retry = true
	attempt, err := f.runs.CreateAttempt(ctx, dag, at.Add(time.Second), root.ID, opts)
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: root.Name, DAGRunID: root.ID, AttemptID: attempt.ID(), Status: ir.Succeeded,
	}))
	require.NoError(t, attempt.Close(ctx))

	history := f.diagnose(t, root)["rootAttempts"].(map[string]any)
	assert.Equal(t, true, history["partial"])
	assert.Equal(t, false, history["truncated"])
	items := history["items"].([]any)
	require.Len(t, items, 1)
	require.Equal(t, opts.AttemptID, items[0].(map[string]any)["attemptId"])
}

func TestDiagnoseQueuedLocal(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	root := ir.NewDAGRunRef("pipeline", "root")
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Queued,
		StartedAt: "-", FinishedAt: "invalid"}, false)

	data := f.diagnose(t, root)
	require.NotContains(t, data["root"], "startedAt")
	require.NotContains(t, data["root"], "finishedAt")
	require.Equal(t, "queued_use_dequeue", data["operations"].(map[string]any)["stop"].(map[string]any)["blockedBy"])
}

func TestDiagnoseMissingHistoryAndHiddenChild(t *testing.T) {
	t.Parallel()
	f := newDiagnosisFixture(t)
	ctx := t.Context()
	root := ir.NewDAGRunRef("pipeline", "root")
	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "call"}, Status: ir.NodeFailed,
			SubRuns: []ir.SubDAGRun{{DAGRunID: "hidden"}}}}}, false)
	f.write(t, ir.DAGRunStatus{Name: "private", DAGRunID: "hidden", Root: root, Parent: root, Status: ir.Failed,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "hidden-step"}, Status: ir.NodeFailed}}}, false)
	hidden, err := f.runs.FindSubAttempt(ctx, root, "hidden")
	require.NoError(t, err)
	require.NoError(t, hidden.Hide(ctx))

	f.write(t, ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Failed,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "call"}, Status: ir.NodeFailed,
			SubRuns: []ir.SubDAGRun{{DAGRunID: "hidden"}}}}}, true)
	for i := range 7 {
		_, err := f.runs.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, time.Now().Add(time.Duration(i+2)*time.Second),
			root.ID, persis.DAGRunCreateAttemptOptions{Retry: true})
		require.NoError(t, err)
	}
	data := f.diagnose(t, root)
	history := data["rootAttempts"].(map[string]any)
	require.Equal(t, true, history["partial"])
	require.Equal(t, true, history["truncated"])
	require.Len(t, history["items"], 1)

	gaps := data["gaps"].([]any)
	require.Len(t, gaps, 1)
	require.Equal(t, "child_unavailable", gaps[0].(map[string]any)["reason"])
	require.NotContains(t, fmt.Sprint(data), "hidden-step")
}
