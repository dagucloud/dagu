// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestRepairStaleLocalRunDoesNotMutateReadStatusSnapshot(t *testing.T) {
	t.Parallel()

	sharedStatus := &ir.DAGRunStatus{
		Name:       "test",
		DAGRunID:   "run-1",
		AttemptID:  "attempt-1",
		Status:     ir.Running,
		StartedAt:  time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
		FinishedAt: stringutil.FormatTime(time.Time{}),
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "step-1"},
				Status: ir.NodeRunning,
			},
			{
				Step:   ir.Step{Name: "held"},
				Status: ir.NodeOnHold,
				Hold:   &ir.StepHold{By: "alice"},
			},
		},
	}

	attempt := &testutil.MockAttempt{Status: sharedStatus}
	attempt.On("Open", mock.Anything).Return(nil).Once()

	var written ir.DAGRunStatus
	attempt.
		On("Write", mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) {
			written = args.Get(1).(ir.DAGRunStatus)
		}).
		Return(nil).
		Once()
	attempt.On("Close", mock.Anything).Return(nil).Once()

	repaired, repairedNow, err := runtime.RepairStaleLocalRun(context.Background(), attempt, &ir.DAG{})
	require.NoError(t, err)
	require.True(t, repairedNow)
	require.NotNil(t, repaired)
	require.NotSame(t, sharedStatus, repaired)
	require.NotSame(t, sharedStatus.Nodes[0], repaired.Nodes[0])

	require.Equal(t, ir.Running, sharedStatus.Status)
	require.Equal(t, ir.NodeRunning, sharedStatus.Nodes[0].Status)
	require.Empty(t, sharedStatus.Nodes[0].Error)

	require.Equal(t, ir.Failed, repaired.Status)
	require.Equal(t, ir.NodeFailed, repaired.Nodes[0].Status)
	require.Equal(t, staleLocalRunErrorText(), repaired.Nodes[0].Error)
	require.Equal(t, &ir.Node{Step: ir.Step{Name: "held"}, Status: ir.NodeAborted, Hold: &ir.StepHold{By: "alice"}}, repaired.Nodes[1],
		"a step on hold never started, so it did not fail")
	require.Equal(t, ir.Failed, written.Status)
	require.Equal(t, ir.NodeFailed, written.Nodes[0].Status)
	require.Equal(t, staleLocalRunErrorText(), written.Nodes[0].Error)

	attempt.AssertExpectations(t)
}

// A call whose waiting child run was told to go on is stored as waiting until it
// gets a slot. When the process dies before that, a retry of the run starts the call
// again, so that the child run goes on.
func TestRetryAfterCrashStartsQueuedCall(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "root", Steps: []ir.Step{
		{Name: "call", SubDAG: &ir.SubDAG{Name: "child"}},
		{Name: "after", Depends: []string{"call"}},
	}}
	attempt := &testutil.MockAttempt{Status: &ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run-1", Status: ir.Running, Nodes: []*ir.Node{
		{Step: dag.Steps[0], Status: ir.NodeWaiting, RetryQueued: true, SubRuns: []ir.SubDAGRun{{DAGRunID: "child-1"}}},
		{Step: dag.Steps[1], Status: ir.NodeNotStarted},
	}}}
	attempt.On("Open", mock.Anything).Return(nil)
	attempt.On("Write", mock.Anything, mock.Anything).Return(nil)
	attempt.On("Close", mock.Anything).Return(nil)

	repaired, _, err := runtime.RepairStaleLocalRun(t.Context(), attempt, dag)
	require.NoError(t, err)
	nodes, err := transform.RetryNodes(dag, repaired.Nodes)
	require.NoError(t, err)
	plan, err := runtime.CreateRetryPlan(t.Context(), dag, nodes...)
	require.NoError(t, err)

	require.True(t, plan.CanStart(t.Context()))
	require.Equal(t, ir.NodeNotStarted, plan.GetNodeByName("call").Status())
}

func staleLocalRunErrorText() string {
	return "process terminated unexpectedly - stale local process detected"
}
