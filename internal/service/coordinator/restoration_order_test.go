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
		DagRunId: checkpoint.DAGRunID, Definition: definition, PreviousStatus: body,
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

			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs(ReportClaimTokenMetadata, task.ClaimToken))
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
		})
	}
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
