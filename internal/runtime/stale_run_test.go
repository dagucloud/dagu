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
				Step:                ir.Step{Name: "step-1"},
				Status:              ir.NodeRunning,
				Error:               "exit status 42",
				ActionFailureSource: ir.ActionFailureChild,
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
	require.Equal(t, "exit status 42", sharedStatus.Nodes[0].Error)
	require.Equal(t, ir.ActionFailureChild, sharedStatus.Nodes[0].ActionFailureSource)
	require.False(t, sharedStatus.Nodes[0].RunInterrupted)

	require.Equal(t, ir.Failed, repaired.Status)
	require.Equal(t, ir.NodeFailed, repaired.Nodes[0].Status)
	require.Equal(t, staleLocalRunErrorText(), repaired.Nodes[0].Error)
	require.Equal(t, ir.Failed, written.Status)
	require.Equal(t, ir.NodeFailed, written.Nodes[0].Status)
	require.Equal(t, staleLocalRunErrorText(), written.Nodes[0].Error)
	require.Empty(t, written.Nodes[0].ActionFailureSource)
	require.True(t, written.Nodes[0].RunInterrupted)

	attempt.AssertExpectations(t)
}

func staleLocalRunErrorText() string {
	return "process terminated unexpectedly - stale local process detected"
}
