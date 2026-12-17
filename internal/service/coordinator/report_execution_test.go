// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	pb "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/require"
)

func TestTokenlessStatusReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, token, savedToken, queuedAt, reportedAt string
		accept                                        bool
	}{
		{name: "reclaimed direct attempt", token: "new"},
		{name: "direct attempt with token only on status", savedToken: "new"},
		{name: "direct attempt with copied timestamp", token: "new", reportedAt: "queue"},
		{name: "legacy direct attempt", accept: true},
		{name: "missing admission", token: "new", queuedAt: "queue"},
		{name: "old admission", token: "new", queuedAt: "queue", reportedAt: "old"},
		{name: "same admission", token: "new", queuedAt: "queue", reportedAt: "queue", accept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			runs := newMockDAGRunStore()
			dir := t.TempDir()
			leases := newTestDAGRunLeaseStore(dir)
			active := newTestActiveDistributedRunStore(dir)
			h := NewHandler(HandlerConfig{
				DAGRunRepository: runs.repository, DAGRunLeaseStore: leases, ActiveDistributedRunStore: active,
			})
			defer h.Close(ctx)
			ref := ir.NewDAGRunRef("workflow", "run")
			current := ir.DAGRunStatus{
				Name: ref.Name, DAGRunID: ref.ID, Root: ref, WorkerID: "worker",
				AttemptID: "attempt", AttemptKey: "key", ClaimKey: "key", ClaimToken: tc.savedToken,
				Status: ir.Running, TriggerType: ir.TriggerTypeRetry, QueuedAt: tc.queuedAt,
			}
			attempt := runs.addAttempt(ref, &current)
			require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
				DAGRun: ref, Root: ref, WorkerID: current.WorkerID, AttemptID: current.AttemptID,
				AttemptKey: current.AttemptKey, ClaimToken: tc.token, QueuedAt: tc.queuedAt,
			}))
			require.NoError(t, active.Upsert(ctx, dispatch.ActiveDistributedRun{
				DAGRun: ref, WorkerID: current.WorkerID, AttemptID: current.AttemptID,
				AttemptKey: current.AttemptKey, ClaimToken: tc.token, Status: ir.Running,
			}))

			report := current
			report.Status, report.QueuedAt, report.ClaimToken = ir.Failed, tc.reportedAt, ""
			wire, err := convert.DAGRunStatusToProto(&report)
			require.NoError(t, err)
			reply, err := h.ReportStatus(ctx, &pb.ReportStatusRequest{WorkerId: report.WorkerID, Status: wire})
			require.NoError(t, err)
			require.Equal(t, tc.accept, reply.GetAccepted(), reply.GetError())
			saved, err := attempt.ReadStatus(ctx)
			require.NoError(t, err)
			lease, leaseErr := leases.Get(ctx, current.AttemptKey)
			record, recordErr := active.Get(ctx, current.AttemptKey)
			if tc.accept {
				require.Equal(t, ir.Failed, saved.Status)
				require.Equal(t, tc.token, saved.ClaimToken)
				require.ErrorIs(t, leaseErr, dispatch.ErrDAGRunLeaseNotFound)
				require.ErrorIs(t, recordErr, dispatch.ErrActiveRunNotFound)
				return
			}
			require.Equal(t, &current, saved)
			require.NoError(t, leaseErr)
			require.Equal(t, tc.token, lease.ClaimToken)
			require.NoError(t, recordErr)
			require.Equal(t, tc.token, record.ClaimToken)
		})
	}
}

func TestReportExecutionChangesBeforeWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	runs := newMockDAGRunStore()
	leases := newTestDAGRunLeaseStore(t.TempDir())
	h := NewHandler(HandlerConfig{DAGRunRepository: runs.repository, DAGRunLeaseStore: leases})
	t.Cleanup(func() { h.Close(ctx) })
	ref := ir.NewDAGRunRef("workflow", "run")
	current := ir.DAGRunStatus{
		Name: ref.Name, DAGRunID: ref.ID, Root: ref, WorkerID: "worker",
		AttemptID: "attempt", AttemptKey: "key", ClaimKey: "key", ClaimToken: "first",
		Status: ir.Running, TriggerType: ir.TriggerTypeRetry, QueuedAt: "first-admission",
	}
	attempt := runs.addAttempt(ref, &current)
	lease := dispatch.DAGRunLease{
		DAGRun: ref, Root: ref, WorkerID: current.WorkerID, AttemptID: current.AttemptID,
		AttemptKey: current.AttemptKey, ClaimToken: current.ClaimToken,
	}
	require.NoError(t, leases.Upsert(ctx, lease))

	// A second coordinator has finished the first claim and published a new
	// running execution between the first coordinator's read and its swap.
	runs.beforeCompareAndSwap = func() {
		require.NoError(t, leases.Delete(ctx, lease.AttemptKey))
		lease.ClaimToken = "second"
		require.NoError(t, leases.Upsert(ctx, lease))
		replacement := current
		replacement.ClaimToken, replacement.QueuedAt = lease.ClaimToken, "second-admission"
		require.NoError(t, attempt.Write(ctx, replacement))
	}

	report := func(state ir.DAGRunStatus) *pb.ReportStatusResponse {
		t.Helper()
		wire, err := convert.DAGRunStatusToProto(&state)
		require.NoError(t, err)
		reply, err := h.ReportStatus(ctx, &pb.ReportStatusRequest{WorkerId: state.WorkerID, Status: wire})
		require.NoError(t, err)
		return reply
	}
	prior := current
	prior.Status = ir.Succeeded
	require.False(t, report(prior).GetAccepted())
	runs.beforeCompareAndSwap = nil
	saved, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Running, saved.Status)
	require.Equal(t, "second-admission", saved.QueuedAt)
	require.Equal(t, "second", saved.ClaimToken)
	active, err := leases.Get(ctx, saved.AttemptKey)
	require.NoError(t, err)
	require.Equal(t, saved.ClaimToken, active.ClaimToken)

	finished := *saved
	finished.Status = ir.Failed
	require.True(t, report(finished).GetAccepted())
	require.True(t, report(finished).GetAccepted(), "the same terminal delivery is idempotent")
	saved, err = attempt.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Failed, saved.Status)
}
