// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pushBackStatus() *ir.DAGRunStatus {
	const startedAt = "2026-09-23T09:00:00Z"
	return &ir.DAGRunStatus{
		Name: "review-loop", DAGRunID: "run-1", AttemptID: "attempt-1", Status: ir.Waiting,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "setup"}, Status: ir.NodeSucceeded, StartedAt: startedAt, Stdout: "/logs/setup.out"},
			{Step: ir.Step{Name: "implement", Depends: []string{"setup"}}, Status: ir.NodeSucceeded, StartedAt: startedAt, Stdout: "/logs/implement.out"},
			{Step: ir.Step{Name: "test", Depends: []string{"implement"}}, Status: ir.NodeSucceeded, StartedAt: startedAt, Stdout: "/logs/test.out"},
			{
				Step: ir.Step{
					ID: "review", Name: "review", Depends: []string{"test"},
					HumanTask: &ir.HumanTaskConfig{Prompt: "Review"},
				},
				Status: ir.NodeWaiting,
			},
			{Step: ir.Step{Name: "publish", Depends: []string{"review"}}, Status: ir.NodeNotStarted},
			{Step: ir.Step{Name: "notify", Depends: []string{"setup"}}, Status: ir.NodeSucceeded, StartedAt: startedAt, Stdout: "/logs/notify.out"},
		},
	}
}

func TestApplyPushBack(t *testing.T) {
	t.Parallel()

	status := pushBackStatus()
	child, repeated, replaced := ir.SubDAGRun{DAGRunID: "child"}, ir.SubDAGRun{DAGRunID: "repeated"}, ir.SubDAGRun{DAGRunID: "replaced"}
	status.Nodes[1].SubRuns, status.Nodes[1].SubRunsRepeated = []ir.SubDAGRun{child}, []ir.SubDAGRun{repeated}
	status.Nodes[1].ReplacedSubRuns = &ir.ReplacedSubRuns{SubRuns: []ir.SubDAGRun{replaced}}
	iteration, err := dagrun.ApplyPushBack(status, status.Nodes[3], dagrun.PushBack{
		TargetName:     "implement",
		DeclaredInputs: []string{"feedback"},
		Inputs:         map[string]string{"feedback": "add tests"},
		By:             "reviewer",
		ByID:           "user-1",
		At:             "2026-09-23T10:00:00Z",
	})
	require.NoError(t, err)
	assert.Equal(t, 1, iteration)

	for _, idx := range []int{0, 5} {
		assert.Equal(t, ir.NodeSucceeded, status.Nodes[idx].Status, status.Nodes[idx].Step.Name)
		assert.Zero(t, status.Nodes[idx].ApprovalIteration, status.Nodes[idx].Step.Name)
	}
	wantHistory := []ir.PushBackEntry{{
		Iteration: 1, By: "reviewer", ByID: "user-1", At: "2026-09-23T10:00:00Z",
		Inputs: map[string]string{"feedback": "add tests"}, Step: "review", HumanTask: true,
	}}
	for _, idx := range []int{1, 2, 3, 4} {
		node := status.Nodes[idx]
		assert.Equal(t, ir.NodeNotStarted, node.Status, node.Step.Name)
		assert.Equal(t, 1, node.ApprovalIteration, node.Step.Name)
		assert.Equal(t, map[string]string{"feedback": "add tests"}, node.PushBackInputs, node.Step.Name)
		assert.Equal(t, wantHistory, node.PushBackHistory, node.Step.Name)
	}
	assert.Equal(t, "/logs/implement.out", status.Nodes[1].PushBackPreviousStdout)
	assert.Equal(t, "/logs/test.out", status.Nodes[2].PushBackPreviousStdout)
	assert.Empty(t, status.Nodes[3].PushBackPreviousStdout)
	assert.Empty(t, status.Nodes[1].SubRuns)
	assert.Equal(t, &ir.ReplacedSubRuns{Iteration: 1, SubRuns: []ir.SubDAGRun{replaced, repeated, child}}, status.Nodes[1].ReplacedSubRuns)
	assert.Equal(t, "Review", status.Nodes[3].Step.HumanTask.Prompt)
}

// A second push-back can reset a step before it runs again. Its last stdout is
// still what the agent should revise.
func TestApplyPushBackKeepsPreviousStdoutAcrossResets(t *testing.T) {
	t.Parallel()

	status := pushBackStatus()
	review := status.Nodes[3]
	_, err := dagrun.ApplyPushBack(status, review, dagrun.PushBack{TargetName: "implement"})
	require.NoError(t, err)
	require.Equal(t, "/logs/implement.out", status.Nodes[1].PushBackPreviousStdout)

	_, err = dagrun.ApplyPushBack(status, review, dagrun.PushBack{TargetName: "implement"})
	require.NoError(t, err)
	assert.Equal(t, "/logs/implement.out", status.Nodes[1].PushBackPreviousStdout)
}

// A run on a worker has a log path for every step, also for one that never ran.
// Such a step has no earlier stdout to revise.
func TestApplyPushBackIgnoresStdoutOfUnstartedStep(t *testing.T) {
	t.Parallel()

	status := pushBackStatus()
	publish := status.Nodes[4]
	for _, startedAt := range []string{"", "-"} {
		publish.StartedAt, publish.Stdout = startedAt, "/logs/publish.out"
		_, err := dagrun.ApplyPushBack(status, status.Nodes[3], dagrun.PushBack{TargetName: "implement"})
		require.NoError(t, err)
		assert.Empty(t, publish.PushBackPreviousStdout)
		assert.Equal(t, "/logs/implement.out", status.Nodes[1].PushBackPreviousStdout)
	}
}

// A pushed-back step keeps what its rewound attempt spent on models, which
// the run still spent.
func TestApplyPushBackKeepsModelUsage(t *testing.T) {
	t.Parallel()

	status := pushBackStatus()
	usage := &ir.StepModelUsage{Models: []ir.ModelUsage{{Provider: "openai", Model: "gpt", Calls: 3}}}
	status.Nodes[1].ModelUsage = usage
	_, err := dagrun.ApplyPushBack(status, status.Nodes[3], dagrun.PushBack{TargetName: "implement", At: "2026-09-23T10:00:00Z"})
	require.NoError(t, err)
	assert.Equal(t, ir.NodeNotStarted, status.Nodes[1].Status)
	assert.Equal(t, usage, status.Nodes[1].ModelUsage)
}

// A later push-back builds on the source step's history and drops inputs the
// allowlist does not declare, including those recorded earlier.
func TestApplyPushBackExtendsSourceHistory(t *testing.T) {
	t.Parallel()

	status := pushBackStatus()
	source := status.Nodes[3]
	source.ApprovalIteration = 1
	source.PushBackHistory = []ir.PushBackEntry{{
		Iteration: 1, By: "first",
		Inputs: map[string]string{"feedback": "add tests", "PATH": "/tmp"},
	}}

	iteration, err := dagrun.ApplyPushBack(status, source, dagrun.PushBack{
		TargetName:     "implement",
		DeclaredInputs: []string{"feedback"},
		Inputs:         map[string]string{"feedback": "rename it", "PATH": "/tmp"},
		By:             "second",
	})
	require.NoError(t, err)
	assert.Equal(t, 2, iteration)

	implement := status.Nodes[1]
	assert.Equal(t, 2, implement.ApprovalIteration)
	assert.Equal(t, map[string]string{"feedback": "rename it"}, implement.PushBackInputs)
	assert.Equal(t, []ir.PushBackEntry{
		{Iteration: 1, By: "first", Inputs: map[string]string{"feedback": "add tests"}},
		{Iteration: 2, By: "second", Inputs: map[string]string{"feedback": "rename it"}, Step: "review", HumanTask: true},
	}, implement.PushBackHistory)
}

// Runs stored before v2.6.2 have the last push-back of a step but no history.
func TestApplyPushBackSeedsHistory(t *testing.T) {
	t.Parallel()

	status := pushBackStatus()
	source := status.Nodes[3]
	source.ApprovalIteration = 1
	source.PushBackInputs = map[string]string{"feedback": "add tests"}

	_, err := dagrun.ApplyPushBack(status, source, dagrun.PushBack{
		TargetName: "implement", Inputs: map[string]string{"feedback": "rename it"},
	})
	require.NoError(t, err)
	assert.Equal(t, []ir.PushBackEntry{
		{Iteration: 1, Inputs: map[string]string{"feedback": "add tests"}},
		{Iteration: 2, Inputs: map[string]string{"feedback": "rename it"}, Step: "review", HumanTask: true},
	}, status.Nodes[1].PushBackHistory)
}

// Each entry was scoped by the step that recorded it, so a later push-back
// from another step must keep it intact. Only legacy entries, which do not
// name their step, are filtered with the new source's allowlist.
func TestApplyPushBackKeepsEntriesRecordedByOtherSteps(t *testing.T) {
	t.Parallel()

	status := pushBackStatus()
	source := status.Nodes[3]
	source.ApprovalIteration = 2
	source.PushBackHistory = []ir.PushBackEntry{
		{Iteration: 1, Inputs: map[string]string{"FEEDBACK": "legacy", "PATH": "/tmp"}},
		{Iteration: 2, Inputs: map[string]string{"FEEDBACK": "tighten"}, Step: "approve"},
	}

	_, err := dagrun.ApplyPushBack(status, source, dagrun.PushBack{
		TargetName:     "implement",
		DeclaredInputs: []string{"feedback"},
		Inputs:         map[string]string{"feedback": "add tests"},
	})
	require.NoError(t, err)

	history := status.Nodes[1].PushBackHistory
	require.Len(t, history, 3)
	assert.Nil(t, history[0].Inputs)
	assert.Equal(t, map[string]string{"FEEDBACK": "tighten"}, history[1].Inputs)
	assert.Equal(t, map[string]string{"feedback": "add tests"}, history[2].Inputs)
}

// Only the steps that the end of the step blocked run again with it.
func TestReopenBlocked(t *testing.T) {
	t.Parallel()

	hold := &ir.StepHold{By: "operator"}
	pushedBack := ir.Node{
		Step: ir.Step{Name: "review", Depends: []string{"session"}}, ApprovalIteration: 1,
		PushBackInputs:         map[string]string{"FEEDBACK": "shorter"},
		PushBackHistory:        []ir.PushBackEntry{{Iteration: 1, Step: "gate"}},
		PushBackPreviousStdout: "/logs/review.out",
	}
	review := pushedBack
	review.Status, review.Error = ir.NodeAborted, "upstream failed"
	status := &ir.DAGRunStatus{Nodes: []*ir.Node{
		{Step: ir.Step{Name: "session"}, Status: ir.NodeFailed},
		&review,
		{Step: ir.Step{Name: "publish", Depends: []string{"review"}}, Status: ir.NodeAborted, Hold: hold},
		{Step: ir.Step{Name: "report", Depends: []string{"session"}}, Status: ir.NodeSucceeded},
		{Step: ir.Step{Name: "other"}, Status: ir.NodeAborted},
	}}

	dagrun.ReopenBlocked(status, "session")

	var got []ir.NodeStatus
	for _, node := range status.Nodes {
		got = append(got, node.Status)
	}
	assert.Equal(t, []ir.NodeStatus{ir.NodeFailed, ir.NodeNotStarted, ir.NodeNotStarted, ir.NodeSucceeded, ir.NodeAborted}, got)
	assert.Equal(t, hold, status.Nodes[2].Hold)
	assert.Equal(t, pushedBack.PushBackInputs, review.PushBackInputs)
	assert.Equal(t, pushedBack.PushBackHistory, review.PushBackHistory)
	assert.Equal(t, pushedBack.PushBackPreviousStdout, review.PushBackPreviousStdout)
	assert.Equal(t, 1, review.ApprovalIteration)
	assert.Empty(t, review.Error)
}

// Human-task feedback holds only declared properties, so a step's approval
// input allowlist never hides it; approval push-back inputs stay filtered.
func TestVisiblePushBackInputs(t *testing.T) {
	t.Parallel()

	allowed := []string{"FEEDBACK"}
	latest := map[string]string{"feedback": "add tests", "FEEDBACK": "tighten"}
	approvalEntry := ir.PushBackEntry{Iteration: 1, Inputs: latest, Step: "draft"}
	humanTaskEntry := ir.PushBackEntry{Iteration: 2, Inputs: latest, Step: "review", HumanTask: true}

	assert.Equal(t, map[string]string{"FEEDBACK": "tighten"},
		dagrun.VisiblePushBackInputs(allowed, latest, []ir.PushBackEntry{approvalEntry}))
	assert.Equal(t, latest,
		dagrun.VisiblePushBackInputs(allowed, latest, []ir.PushBackEntry{approvalEntry, humanTaskEntry}))
	assert.Equal(t, map[string]string{"FEEDBACK": "tighten"},
		dagrun.VisiblePushBackInputs(allowed, latest, nil))

	history := dagrun.NormalizePushBackHistory(allowed, 2, latest, []ir.PushBackEntry{approvalEntry, humanTaskEntry})
	require.Len(t, history, 2)
	assert.Equal(t, map[string]string{"FEEDBACK": "tighten"}, history[0].Inputs)
	assert.Equal(t, latest, history[1].Inputs)
}

// Another push-back may already have moved a reset step to a higher
// iteration. The new iteration must exceed every reset step's iteration so an
// expected-iteration check can never match an earlier review again.
func TestApplyPushBackKeepsIterationsIncreasing(t *testing.T) {
	t.Parallel()

	status := pushBackStatus()
	for _, idx := range []int{2, 3} {
		status.Nodes[idx].ApprovalIteration = 2
	}

	iteration, err := dagrun.ApplyPushBack(status, status.Nodes[3], dagrun.PushBack{TargetName: "implement"})
	require.NoError(t, err)
	assert.Equal(t, 3, iteration)

	source := pushBackStatus()
	source.Nodes[4].ApprovalIteration = 5
	iteration, err = dagrun.ApplyPushBack(source, source.Nodes[3], dagrun.PushBack{TargetName: "implement"})
	require.NoError(t, err)
	assert.Equal(t, 6, iteration)
	for _, idx := range []int{1, 2, 3, 4} {
		assert.Equal(t, 6, source.Nodes[idx].ApprovalIteration, source.Nodes[idx].Step.Name)
	}

	// An agent that runs a step again clears its iteration, but not that of its child runs.
	rerun := pushBackStatus()
	rerun.Nodes[1].ReplacedSubRuns = &ir.ReplacedSubRuns{Iteration: 2}
	iteration, err = dagrun.ApplyPushBack(rerun, rerun.Nodes[3], dagrun.PushBack{TargetName: "implement"})
	require.NoError(t, err)
	assert.Equal(t, 3, iteration)
}

// Build steps consume producer outputs through declared paths without
// declaring depends. Such consumers depend on the rewind target and must run
// again, or they keep outputs built from the rejected result.
func TestApplyPushBackResetsBuildConsumers(t *testing.T) {
	t.Parallel()

	binary := filepath.Join(t.TempDir(), "bin", "app")
	status := &ir.DAGRunStatus{Status: ir.Waiting, Nodes: []*ir.Node{
		{
			Step:   ir.Step{Name: "compile", Outputs: []ir.StepOutputDeclaration{{Name: "binary", Path: binary}}},
			Status: ir.NodeSucceeded,
		},
		{
			Step:   ir.Step{Name: "package", Inputs: []ir.StepInputDeclaration{{Name: "binary", Path: binary}}},
			Status: ir.NodeSucceeded,
		},
		{
			Step: ir.Step{
				ID: "review", Name: "review", Depends: []string{"compile", "package"},
				HumanTask: &ir.HumanTaskConfig{Prompt: "Review"},
			},
			Status: ir.NodeWaiting,
		},
		{Step: ir.Step{Name: "docs"}, Status: ir.NodeSucceeded},
	}}

	_, err := dagrun.ApplyPushBack(status, status.Nodes[2], dagrun.PushBack{TargetName: "compile"})
	require.NoError(t, err)

	for _, idx := range []int{0, 1, 2} {
		assert.Equal(t, ir.NodeNotStarted, status.Nodes[idx].Status, status.Nodes[idx].Step.Name)
		assert.Equal(t, 1, status.Nodes[idx].ApprovalIteration, status.Nodes[idx].Step.Name)
	}
	assert.Equal(t, ir.NodeSucceeded, status.Nodes[3].Status)
}

func TestApplyPushBackRejectsMissingTarget(t *testing.T) {
	t.Parallel()

	status := pushBackStatus()
	before := mustJSON(t, status)
	_, err := dagrun.ApplyPushBack(status, status.Nodes[3], dagrun.PushBack{TargetName: "missing"})
	require.ErrorContains(t, err, "missing")
	assert.JSONEq(t, before, mustJSON(t, status))
}

// Reverting restores the steps a push-back reset and keeps changes other
// requests made to steps outside it.
func TestRevertPushBack(t *testing.T) {
	t.Parallel()

	original := pushBackStatus()
	applied := cloneStatus(t, original)
	_, err := dagrun.ApplyPushBack(applied, applied.Nodes[3], dagrun.PushBack{TargetName: "implement"})
	require.NoError(t, err)

	latest := cloneStatus(t, applied)
	latest.Nodes[5].Status = ir.NodeFailed
	require.NoError(t, dagrun.RevertPushBack(latest, original, applied))

	for _, idx := range []int{0, 1, 2, 3, 4} {
		assert.Equal(t, original.Nodes[idx], latest.Nodes[idx], original.Nodes[idx].Step.Name)
	}
	assert.Equal(t, ir.NodeFailed, latest.Nodes[5].Status)
}

func TestRevertPushBackRejectsChangedStep(t *testing.T) {
	t.Parallel()

	original := pushBackStatus()
	applied := cloneStatus(t, original)
	_, err := dagrun.ApplyPushBack(applied, applied.Nodes[3], dagrun.PushBack{TargetName: "implement"})
	require.NoError(t, err)

	latest := cloneStatus(t, applied)
	latest.Nodes[1].Status = ir.NodeRunning
	before := mustJSON(t, latest)
	require.ErrorContains(t, dagrun.RevertPushBack(latest, original, applied), "implement changed after push-back")
	assert.JSONEq(t, before, mustJSON(t, latest))
}

func TestValidatePushBackInputsSize(t *testing.T) {
	t.Parallel()

	require.NoError(t, dagrun.ValidatePushBackInputsSize(nil))
	require.NoError(t, dagrun.ValidatePushBackInputsSize(map[string]string{"feedback": strings.Repeat("x", 16000)}))
	err := dagrun.ValidatePushBackInputsSize(map[string]string{"feedback": strings.Repeat("x", dagrun.MaxPushBackInputsSize)})
	require.ErrorContains(t, err, "maximum size of 16384 bytes")
}

func cloneStatus(t *testing.T, status *ir.DAGRunStatus) *ir.DAGRunStatus {
	t.Helper()
	var clone ir.DAGRunStatus
	require.NoError(t, json.Unmarshal([]byte(mustJSON(t, status)), &clone))
	return &clone
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return string(data)
}
