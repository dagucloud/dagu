// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
)

func TestStaleLeaseFailureRebasesOnlyPendingRestorations(t *testing.T) {
	t.Parallel()

	for _, pending := range []bool{true, false} {
		status := &ir.DAGRunStatus{
			AttemptID:              "attempt",
			Status:                 ir.Queued,
			FinishedAt:             "2025-01-01T00:00:00Z",
			RestorationPending:     pending,
			RestorationClaimDigest: "claim",
		}
		current := status.RestorationCheckpoint()
		earlier := current
		earlier.ClaimDigest = "previous-claim"
		active := &ir.StepRestoration{AttemptID: status.AttemptID, Checkpoint: &current, Reason: "recovered"}
		historical := &ir.StepRestoration{AttemptID: status.AttemptID, Checkpoint: &earlier}
		other := &ir.StepRestoration{AttemptID: "other", Checkpoint: &current}
		status.Nodes = []*ir.Node{
			{Status: ir.NodeSucceeded, Restoration: active},
			{Status: ir.NodeSucceeded, Restoration: historical},
			{Status: ir.NodeSucceeded, Restoration: other},
		}

		MarkActiveStatusFailed(status, "lease expired", time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC))

		assert.Equal(t, ir.Failed, status.Status)
		assert.Equal(t, pending, status.RestorationPending)
		assert.Equal(t, pending, status.MatchesStepRestoration(status.Nodes[0].Restoration))
		assert.Equal(t, active.Reason, status.Nodes[0].Restoration.Reason)
		assert.Equal(t, "2025-01-01T00:00:00Z", active.Checkpoint.FinishedAt)
		assert.Equal(t, ir.RestorationCheckpoint{
			FinishedAt:  "2025-01-01T00:00:00Z",
			ClaimDigest: "previous-claim",
		}, *status.Nodes[1].Restoration.Checkpoint)
		assert.Equal(t, current, *status.Nodes[2].Restoration.Checkpoint)
	}
}

func TestWorkerReportsClaim(t *testing.T) {
	t.Parallel()

	record := &dispatch.WorkerHeartbeatRecord{Stats: &dispatch.WorkerStats{
		RunningTasks: []*dispatch.RunningTask{{
			DAGRunID:   "parent-run",
			DAGName:    "parent",
			AttemptKey: "owner-key",
		}},
	}}
	childStatus := &ir.DAGRunStatus{Name: "child", DAGRunID: "child-run"}

	assert.True(t, workerReportsClaim(record, childStatus, "child-key", "owner-key"))
	assert.False(t, workerReportsClaim(record, childStatus, "child-key", "different-claim"))
}
