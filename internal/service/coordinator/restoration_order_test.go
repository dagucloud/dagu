// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
)

const restorationWorker = "worker-1"

type restorationClaimFixture struct {
	handler    *Handler
	runs       *mockDAGRunStore
	attempt    *mockAttempt
	leases     dispatch.DAGRunLeaseStore
	checkpoint ir.DAGRunStatus
	retryPath  string
}

func newRestorationClaimFixture(t *testing.T) restorationClaimFixture {
	t.Helper()
	registerCommandExecutorCapsForCoordinatorTest()
	dir := t.TempDir()
	heartbeats := newTestWorkerHeartbeatStore(dir)
	require.NoError(t, heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: restorationWorker, LastHeartbeatAt: time.Now().UnixMilli(),
	}))
	runs := newMockDAGRunStore()
	leases := newTestDAGRunLeaseStore(dir)
	handler := NewHandler(HandlerConfig{
		DAGRunRepository: runs.repository, DAGRunLeaseStore: leases,
		DispatchTaskStore: newTestDispatchTaskStore(dir), WorkerHeartbeatStore: heartbeats,
	})
	t.Cleanup(func() { handler.Close(context.Background()) })
	checkpoint := ir.DAGRunStatus{
		Name: "restored", DAGRunID: "run-1", AttemptID: "attempt-1",
		Status: ir.Queued, Resume: true, RestorationPending: true,
		FinishedAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano),
		QueuedAt:   time.Now().UTC().Format(time.RFC3339Nano),
	}
	return restorationClaimFixture{handler: handler, runs: runs, leases: leases, checkpoint: checkpoint}
}

func (f *restorationClaimFixture) enqueue(t *testing.T, checkpoint ir.DAGRunStatus) {
	t.Helper()
	const definition = "steps:\n  - run: echo ok\n"
	ctx := t.Context()
	if f.attempt == nil {
		f.attempt = f.runs.addAttempt(checkpoint.DAGRun(), &checkpoint)
		f.attempt.SetDAG(&ir.DAG{Name: checkpoint.Name, YamlData: []byte(definition)})
	} else {
		require.NoError(t, f.attempt.Write(ctx, checkpoint))
	}
	body, err := convert.DAGRunStatusToProto(&checkpoint)
	require.NoError(t, err)
	_, err = f.handler.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: &coordinatorv1.Task{
		Operation: coordinatorv1.Operation_OPERATION_RETRY, Target: checkpoint.Name,
		DagRunId: checkpoint.DAGRunID, Definition: definition, PreviousStatus: body, RetryPath: f.retryPath,
	}})
	require.NoError(t, err)
}

func (f *restorationClaimFixture) poll(t *testing.T) *coordinatorv1.Task {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	response, err := f.handler.Poll(ctx, &coordinatorv1.PollRequest{WorkerId: restorationWorker, PollerId: "poller-1"})
	require.NoError(t, err)
	require.NotNil(t, response.Task)
	require.Equal(t, f.checkpoint.AttemptID, response.Task.AttemptId)
	return response.Task
}

func (f *restorationClaimFixture) ack(t *testing.T, task *coordinatorv1.Task) *coordinatorv1.AckTaskClaimResponse {
	t.Helper()
	response, err := f.handler.AckTaskClaim(t.Context(), &coordinatorv1.AckTaskClaimRequest{
		WorkerId: restorationWorker, ClaimToken: task.ClaimToken, AttemptKey: task.AttemptKey,
	})
	require.NoError(t, err)
	return response
}

func TestStaleRepairSkipsNewRestoration(t *testing.T) {
	t.Parallel()
	f := newRestorationClaimFixture(t)
	ctx := t.Context()
	f.handler.workerHeartbeatStore = newTestWorkerHeartbeatStore(t.TempDir())
	observed := f.checkpoint
	observed.AttemptKey = "protected-attempt"
	observed.WorkerID = restorationWorker
	newer := observed
	newer.QueuedAt = time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
	f.runs.addAttempt(observed.DAGRun(), &observed)
	f.runs.beforeCompareAndSwap = func() {
		f.runs.beforeCompareAndSwap = nil
		f.runs.addAttempt(newer.DAGRun(), &newer)
	}
	repair := func(s *ir.DAGRunStatus) (*ir.DAGRunStatus, bool) {
		t.Helper()
		current, repaired, err := f.handler.repairStaleRun(ctx, s, s.AttemptID, s.WorkerID, s.AttemptKey)
		require.NoError(t, err)
		return current, repaired
	}
	current, repaired := repair(&observed)
	require.False(t, repaired)
	require.True(t, newer.SameExecutionCheckpoint(current))
	current, repaired = repair(current)
	require.True(t, repaired)
	require.Equal(t, ir.Failed, current.Status)
}

func TestPrePlanReplayCleansMatchingExecution(t *testing.T) {
	t.Parallel()
	for _, newer := range []bool{false, true} {
		f := newRestorationClaimFixture(t)
		active := newTestActiveDistributedRunStore(t.TempDir())
		f.handler.activeDistributedRunStore = active
		f.enqueue(t, f.checkpoint)
		task := f.poll(t)
		require.True(t, f.ack(t, task).Accepted)
		ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs(ReportClaimMetadataKey, task.ClaimToken))
		failed := ir.DAGRunStatus{
			Name: f.checkpoint.Name, DAGRunID: f.checkpoint.DAGRunID, AttemptID: task.AttemptId,
			AttemptKey: task.AttemptKey, WorkerID: restorationWorker, Status: ir.Failed,
			FinishedAt: time.Now().UTC().Format(time.RFC3339Nano),
		}
		payload, err := convert.DAGRunStatusToProto(&failed)
		require.NoError(t, err)
		lease, err := f.leases.Get(ctx, task.AttemptKey)
		require.NoError(t, err)
		req := &coordinatorv1.ReportStatusRequest{WorkerId: restorationWorker, Status: payload}
		resp, err := f.handler.ReportStatus(ctx, req)
		require.NoError(t, err)
		require.True(t, resp.Accepted, resp.Error)
		// Recreate tracking left behind by a crash between commit and cleanup.
		f.attempt.writeError = context.Canceled
		if newer {
			lease.RestorationQueuedAt = time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
			lease.ClaimToken = "newer"
		}
		require.NoError(t, f.leases.Upsert(ctx, *lease))
		require.NoError(t, active.Upsert(ctx, dispatch.ActiveDistributedRun{
			AttemptKey: task.AttemptKey, RestorationQueuedAt: lease.RestorationQueuedAt,
		}))
		resp, err = f.handler.ReportStatus(ctx, req)
		require.NoError(t, err)
		require.True(t, resp.Accepted, resp.Error)
		remaining, leaseErr := f.leases.Get(ctx, task.AttemptKey)
		record, activeErr := active.Get(ctx, task.AttemptKey)
		if newer {
			require.NoError(t, leaseErr)
			require.NoError(t, activeErr)
			require.Equal(t, lease.RestorationQueuedAt, remaining.RestorationQueuedAt)
			require.Equal(t, lease.RestorationQueuedAt, record.RestorationQueuedAt)
		} else {
			require.ErrorIs(t, leaseErr, dispatch.ErrDAGRunLeaseNotFound)
			require.ErrorIs(t, activeErr, dispatch.ErrActiveRunNotFound)
		}
	}
}

func TestRestorationFailureBeforePlan(t *testing.T) {
	t.Parallel()
	for _, legacy := range []bool{false, true} {
		name := "current record"
		if legacy {
			name = "legacy record"
		}
		t.Run(name, func(t *testing.T) {
			f := newRestorationClaimFixture(t)
			checkpoint := f.checkpoint
			active := &ir.StepRestoration{AttemptID: checkpoint.AttemptID, Reason: "synthetic no-output step"}
			historical := &ir.StepRestoration{AttemptID: checkpoint.AttemptID, Checkpoint: &ir.RestorationCheckpoint{FinishedAt: "older-round"}}
			if !legacy {
				stopped := checkpoint.RestorationCheckpoint()
				active.Checkpoint = &stopped
			}
			checkpoint.ProfileResolvedAt = checkpoint.FinishedAt
			checkpoint.ProfileEntries = []ir.RuntimeProfileEntry{{Key: "SYNTHETIC", Kind: "secret"}}
			checkpoint.Nodes = []*ir.Node{
				{Step: ir.Step{Name: "no-output"}, Status: ir.NodeSucceeded, Restoration: active},
				{Step: ir.Step{Name: "older"}, Status: ir.NodeSucceeded, Restoration: historical},
				{Step: ir.Step{Name: "other", Output: "RESULT"}, Status: ir.NodeFailed},
			}
			f.enqueue(t, checkpoint)
			task := f.poll(t)
			require.True(t, f.ack(t, task).Accepted)

			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs(ReportClaimMetadataKey, task.ClaimToken))
			payload, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
				Name: checkpoint.Name, DAGRunID: checkpoint.DAGRunID, AttemptID: task.AttemptId,
				AttemptKey: task.AttemptKey, Status: ir.Failed, WorkerID: restorationWorker,
				FinishedAt: time.Now().UTC().Format(time.RFC3339Nano),
			})
			require.NoError(t, err)
			result, err := f.handler.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{WorkerId: restorationWorker, Status: payload})
			require.NoError(t, err)
			require.True(t, result.Accepted, result.Error)
			saved, err := f.attempt.ReadStatusUncached(ctx)
			require.NoError(t, err)
			require.True(t, saved.RestorationPending)
			require.Equal(t, checkpoint.ProfileResolvedAt, saved.ProfileResolvedAt)
			require.Equal(t, checkpoint.ProfileEntries, saved.ProfileEntries)
			require.Len(t, saved.Nodes, 3)
			require.Equal(t, ir.NodeFailed, saved.Nodes[2].Status)
			require.NotEmpty(t, saved.RestorationClaimDigest)
			require.True(t, saved.MatchesStepRestoration(saved.Nodes[0].Restoration))
			require.Equal(t, active.Reason, saved.Nodes[0].Restoration.Reason)
			require.False(t, saved.MatchesStepRestoration(saved.Nodes[1].Restoration))

			replay := &coordinatorv1.ReportStatusRequest{WorkerId: restorationWorker, Status: payload}
			f.attempt.writeError = context.Canceled
			result, err = f.handler.ReportStatus(ctx, replay)
			require.NoError(t, err)
			require.True(t, result.Accepted, result.Error)
			require.Equal(t, saved.AttemptID, result.SavedAttemptId)
			older := metadata.NewIncomingContext(t.Context(), metadata.Pairs(ReportClaimMetadataKey, "older-claim"))
			result, err = f.handler.ReportStatus(older, replay)
			require.NoError(t, err)
			require.False(t, result.Accepted)
			replacement := *saved
			replacement.Nodes = []*ir.Node{{Step: ir.Step{Name: "no-output"}, Status: ir.NodeFailed}}
			replay.Status, err = convert.DAGRunStatusToProto(&replacement)
			require.NoError(t, err)
			result, err = f.handler.ReportStatus(ctx, replay)
			require.NoError(t, err)
			require.False(t, result.Accepted)
			after, err := f.attempt.ReadStatusUncached(ctx)
			require.NoError(t, err)
			require.Equal(t, saved, after)
		})
	}
}

func TestRestoredChildReportsUnderRootClaim(t *testing.T) {
	t.Parallel()
	f := newRestorationClaimFixture(t)
	f.retryPath = `{"hops":[{"step":"call","runId":"parent-1"},{"step":"child","runId":"child-1"}],"leaf":"restore"}`
	f.enqueue(t, f.checkpoint)
	task := f.poll(t)
	require.True(t, f.ack(t, task).Accepted)
	root := f.checkpoint.DAGRun()
	report := func(run ir.DAGRunStatus, token string) *coordinatorv1.ReportStatusResponse {
		t.Helper()
		run.WorkerID = restorationWorker
		run.ClaimKey = task.AttemptKey
		payload, err := convert.DAGRunStatusToProto(&run)
		require.NoError(t, err)
		ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs(ReportClaimMetadataKey, token))
		resp, err := f.handler.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{WorkerId: restorationWorker, Status: payload})
		require.NoError(t, err)
		return resp
	}
	started := f.checkpoint
	started.Status, started.AttemptKey = ir.Running, task.AttemptKey
	require.True(t, report(started, task.ClaimToken).Accepted)
	parent := ir.DAGRunStatus{
		Name: "parent", DAGRunID: "parent-1", AttemptID: "parent-attempt", AttemptKey: "parent-key",
		Root: root, Parent: root, Status: ir.Failed,
	}
	f.runs.addSubAttempt(root, parent.DAGRunID, &parent)
	parentProgress := parent
	parentProgress.Status = ir.Running
	require.True(t, report(parentProgress, task.ClaimToken).Accepted)
	child := ir.DAGRunStatus{
		Name: "child", DAGRunID: "child-1", AttemptID: "child-attempt", AttemptKey: "child-key",
		Root: root, Parent: parent.DAGRun(), Status: ir.Failed, RestorationPending: true,
		FinishedAt: f.checkpoint.FinishedAt,
		Nodes:      []*ir.Node{{Step: ir.Step{Name: "restored"}, Status: ir.NodeSucceeded}},
	}
	attempt := f.runs.addSubAttempt(root, child.DAGRunID, &child)
	progress := child
	progress.Status = ir.Running
	progress.FinishedAt = ""
	progress.Nodes = append(progress.Nodes, &ir.Node{Step: ir.Step{Name: "next"}, Status: ir.NodeRunning})
	sibling := child
	sibling.DAGRunID = "other-child"
	f.runs.addSubAttempt(root, sibling.DAGRunID, &sibling)
	siblingProgress := progress
	siblingProgress.DAGRunID = sibling.DAGRunID
	require.False(t, report(siblingProgress, task.ClaimToken).Accepted)
	require.False(t, report(progress, "earlier-claim").Accepted)
	accepted := report(progress, task.ClaimToken)
	require.True(t, accepted.Accepted, accepted.Error)
	require.Equal(t, child.AttemptID, accepted.SavedAttemptId)
	saved, err := attempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	require.False(t, saved.RestorationPending)
	require.NotEmpty(t, saved.RestorationClaimDigest)
	require.Equal(t, f.checkpoint.QueuedAt, saved.QueuedAt)
	require.Equal(t, ir.Running, saved.Status)
	require.Equal(t, ir.NodeRunning, saved.Nodes[1].Status)

	progress.Status = ir.Succeeded
	require.False(t, report(progress, "earlier-claim").Accepted)
	require.True(t, report(progress, task.ClaimToken).Accepted)
	_, err = f.leases.Get(t.Context(), task.AttemptKey)
	require.NoError(t, err, "finishing the child must not release the root claim")
}

func TestRestoredChildWithoutRootLease(t *testing.T) {
	t.Parallel()
	f := newRemovalFixture(t)
	a, b := f.enroll(t, "worker-a"), f.enroll(t, "worker-b")
	root := ir.NewDAGRunRef("root", "root-run")
	child := ir.DAGRunStatus{
		Name: "child", DAGRunID: "child-run", AttemptID: "child-attempt", AttemptKey: "child-key",
		Root: root, ClaimKey: "root-key", Status: ir.Failed, RestorationPending: true, CertificateID: a.certID,
	}
	f.runs.addSubAttempt(root, child.DAGRunID, &child)
	incoming := child
	incoming.Status = ir.Running
	payload, err := convert.DAGRunStatusToProto(&incoming)
	require.NoError(t, err)
	req := &coordinatorv1.ReportStatusRequest{WorkerId: a.id, Status: payload}
	for _, tc := range []struct {
		caller removalWorker
		reason string
	}{
		{a, remoteAttemptRejectedManualAction},
		{b, remoteAttemptRejectedSuperseded},
	} {
		result, err := f.h.ReportStatus(tc.caller.ctx, req)
		require.NoError(t, err)
		require.False(t, result.Accepted)
		require.Equal(t, tc.reason, result.Error)
	}
}

func TestRestorationTrackingIgnoresPreviousExecution(t *testing.T) {
	t.Parallel()
	f := newRestorationClaimFixture(t)
	ctx := t.Context()
	active := newTestActiveDistributedRunStore(t.TempDir())
	f.handler.activeDistributedRunStore = active
	f.enqueue(t, f.checkpoint)
	task := f.poll(t)
	require.True(t, f.ack(t, task).Accepted)
	ownership := f.handler.attemptOwnership()
	status := f.checkpoint
	status.AttemptKey = task.AttemptKey
	ended := status
	ended.Status = ir.Failed
	ended.QueuedAt = "2025-01-01T00:00:00Z"
	for _, state := range []ir.Status{ir.Queued, ir.Running} {
		if state == ir.Running {
			status.Status = state
			status.RestorationPending = false
			status.RestorationClaimDigest = "current-claim"
			ownership.syncFromStatus(ctx, restorationWorker, &status, status.AttemptID)
		}
		ownership.syncFromStatus(ctx, restorationWorker, &ended, ended.AttemptID)
		record, err := active.Get(ctx, task.AttemptKey)
		require.NoError(t, err)
		require.Equal(t, state, record.Status)
		require.Equal(t, status.QueuedAt, record.RestorationQueuedAt)
		_, err = f.leases.Get(ctx, task.AttemptKey)
		require.NoError(t, err)
	}
	status.Status = ir.Succeeded
	ownership.syncFromStatus(ctx, restorationWorker, &status, status.AttemptID)
	_, err := active.Get(ctx, task.AttemptKey)
	require.ErrorIs(t, err, dispatch.ErrActiveRunNotFound)
}

func TestRestorationRejectsOldClaim(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"before acknowledgement", "during acknowledgement", "after acknowledgement"} {
		t.Run(order, func(t *testing.T) {
			f := newRestorationClaimFixture(t)
			older := f.checkpoint
			older.RestorationPending, older.Resume = false, false
			older.QueuedAt = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
			f.enqueue(t, older)
			oldTask := f.poll(t)
			if order == "during acknowledgement" {
				// Switch the persisted queue after the old claim passes prechecks.
				var once sync.Once
				f.runs.beforeCompareAndSwap = func() {
					once.Do(func() { require.NoError(t, f.attempt.Write(t.Context(), f.checkpoint)) })
				}
				rejected := f.ack(t, oldTask)
				require.False(t, rejected.Accepted)
				_, err := f.leases.Get(t.Context(), oldTask.AttemptKey)
				require.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
			}
			if order == "after acknowledgement" {
				require.True(t, f.ack(t, oldTask).Accepted)
				lease, err := f.leases.Get(t.Context(), oldTask.AttemptKey)
				require.NoError(t, err)
				f.checkpoint.QueuedAt = time.UnixMilli(lease.ClaimedAt + 1).UTC().Format(time.RFC3339Nano)
			}

			f.enqueue(t, f.checkpoint)
			current := f.poll(t)
			require.Equal(t, oldTask.AttemptKey, current.AttemptKey)
			require.NotEqual(t, oldTask.ClaimToken, current.ClaimToken)
			rejected := f.ack(t, oldTask)
			require.False(t, rejected.Accepted, rejected.Error)
			accepted := f.ack(t, current)
			require.True(t, accepted.Accepted, accepted.Error)
			require.True(t, f.ack(t, current).Accepted)
			lease, err := f.leases.Get(t.Context(), current.AttemptKey)
			require.NoError(t, err)
			require.Equal(t, current.ClaimToken, lease.ClaimToken)
			require.Equal(t, f.checkpoint.QueuedAt, lease.RestorationQueuedAt)
		})
	}
}
