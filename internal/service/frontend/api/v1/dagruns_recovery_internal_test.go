// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/service/projectaccess"
	"github.com/stretchr/testify/require"
)

// A failed append leaves the reservation intact but the old status visible.
type failedRecoveryAppend struct{ manualCASStore }

func (s *failedRecoveryAppend) CompareAndSwapLatestAttemptStatus(_ context.Context, req persis.DAGRunCompareAndSwapStatusRequest) (*ir.DAGRunStatus, bool, error) {
	next := *s.status
	if err := req.Mutate(&next); err != nil {
		return nil, false, err
	}
	return &next, false, errors.New("status append failed")
}

type failedRecoveryCleanup struct {
	dispatch.DAGRunLeaseStore
	deadline time.Time
}

func (s *failedRecoveryCleanup) DeleteSnapshot(ctx context.Context, _ dispatch.DAGRunLease) error {
	s.deadline, _ = ctx.Deadline()
	return errors.New("lease deletion failed")
}

func TestRepairStaleRunOnReadResumesProjectFence(t *testing.T) {
	t.Parallel()
	ctx := withProjectScope(t.Context(), projectaccess.Access{Project: project.Project{ID: "id-sales", Name: "sales"}})
	ctx = context.WithValue(ctx, libraryScopeKey{}, true)
	status := ir.DAGRunStatus{
		Name: "daily", DAGRunID: "run", AttemptID: "attempt", AttemptKey: "key", WorkerID: "worker",
		Status: ir.Running, TriggerType: ir.TriggerTypeRetry, QueuedAt: "2026-01-01T00:00:00Z",
	}
	saved := status
	writes := &failedRecoveryAppend{manualCASStore{status: &saved}}
	backend := testutil.NewMemoryBackend()
	leases := store.NewDAGRunLeaseStore(backend.Collection(persis.CollectionDAGRunLeases))
	a := &API{
		dagRunRepository:     persis.NewDAGRunRepository(writes, nil, persis.DAGRunRepositoryOptions{}),
		dagRunLeaseStore:     leases,
		workerHeartbeatStore: store.NewWorkerHeartbeatStore(backend.Collection(persis.CollectionWorkerHeartbeats)),
	}
	read := func() *ir.DAGRunStatus { return a.repairStaleRunOnRead(ctx, &status, status.AttemptID) }
	require.Equal(t, ir.Running, read().Status)
	fence, err := leases.Get(ctx, status.AttemptKey)
	require.NoError(t, err)
	require.True(t, fence.Reaping)
	require.Equal(t, dispatch.ProjectScope{ID: "id-sales", Library: true}, fence.Project)
	require.Equal(t, status.QueuedAt, fence.QueuedAt)

	// A worker reporting the sealed claim cannot resurrect it. A successor
	// with the same attempt key still must not be failed by a stale read.
	require.NoError(t, a.workerHeartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
		WorkerID: status.WorkerID, LastHeartbeatAt: time.Now().UnixMilli(),
		Stats: &dispatch.WorkerStats{RunningTasks: []*dispatch.RunningTask{{AttemptKey: status.AttemptKey}}},
	}))
	a.dagRunRepository = persis.NewDAGRunRepository(&writes.manualCASStore, nil, persis.DAGRunRepositoryOptions{})
	saved.QueuedAt = "2026-01-02T00:00:00Z"
	require.Equal(t, ir.Running, read().Status)
	require.Equal(t, ir.Running, saved.Status)

	saved = status
	cleanup := &failedRecoveryCleanup{DAGRunLeaseStore: leases}
	a.dagRunLeaseStore = cleanup
	deadline := time.Now().Add(200 * time.Millisecond)
	readCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	require.Equal(t, ir.Failed, a.repairStaleRunOnRead(readCtx, &status, status.AttemptID).Status)
	require.Equal(t, ir.Failed, saved.Status)
	require.False(t, cleanup.deadline.IsZero())
	require.False(t, cleanup.deadline.After(deadline))

	a.dagRunLeaseStore = leases
	other := saved
	other.QueuedAt = "2026-01-02T00:00:00Z"
	require.Equal(t, ir.Failed, a.repairStaleRunOnRead(ctx, &other, status.AttemptID).Status)
	_, err = leases.Get(ctx, status.AttemptKey)
	require.NoError(t, err, "a different generation must not remove the fence")
	require.Equal(t, ir.Failed, a.repairStaleRunOnRead(ctx, &saved, status.AttemptID).Status)
	_, err = leases.Get(ctx, status.AttemptKey)
	require.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
}

func TestRepairStaleRunOnReadRetriesOnlyTheFencedClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	saved := ir.DAGRunStatus{
		Name: "daily", DAGRunID: "run", AttemptID: "attempt", AttemptKey: "key",
		Status: ir.Queued, TriggerType: ir.TriggerTypeRetry, QueuedAt: "2026-01-01T00:00:00Z",
	}
	backend := testutil.NewMemoryBackend()
	leases := store.NewDAGRunLeaseStore(backend.Collection(persis.CollectionDAGRunLeases))
	a := &API{
		dagRunRepository:     persis.NewDAGRunRepository(&manualCASStore{status: &saved}, nil, persis.DAGRunRepositoryOptions{}),
		dagRunLeaseStore:     &failedRecoveryCleanup{DAGRunLeaseStore: leases},
		workerHeartbeatStore: store.NewWorkerHeartbeatStore(backend.Collection(persis.CollectionWorkerHeartbeats)),
	}
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: saved.AttemptKey, DAGRun: saved.DAGRun(), AttemptID: saved.AttemptID,
		WorkerID: "worker", ClaimToken: "claim", QueuedAt: saved.QueuedAt, LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
	}))
	require.Equal(t, ir.Failed, a.repairStaleRunOnRead(ctx, &saved, saved.AttemptID).Status)
	a.dagRunLeaseStore = leases
	other := saved
	other.ClaimToken = "another-claim"
	a.repairStaleRunOnRead(ctx, &other, saved.AttemptID)
	_, err := leases.Get(ctx, saved.AttemptKey)
	require.NoError(t, err)
	a.repairStaleRunOnRead(ctx, &saved, saved.AttemptID)
	_, err = leases.Get(ctx, saved.AttemptKey)
	require.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
}

func TestRepairStaleRunOnReadHeartbeatVetoesOnlyNewFence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	status := ir.DAGRunStatus{Name: "daily", DAGRunID: "run", AttemptID: "attempt", AttemptKey: "key", WorkerID: "worker", Status: ir.Running}
	saved := status
	backend := testutil.NewMemoryBackend()
	leases := store.NewDAGRunLeaseStore(backend.Collection(persis.CollectionDAGRunLeases))
	a := &API{
		dagRunRepository:     persis.NewDAGRunRepository(&manualCASStore{status: &saved}, nil, persis.DAGRunRepositoryOptions{}),
		dagRunLeaseStore:     leases,
		workerHeartbeatStore: store.NewWorkerHeartbeatStore(backend.Collection(persis.CollectionWorkerHeartbeats)),
	}
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: status.AttemptKey, DAGRun: status.DAGRun(), AttemptID: status.AttemptID,
		WorkerID: status.WorkerID, LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
	}))
	require.NoError(t, a.workerHeartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
		WorkerID: status.WorkerID, LastHeartbeatAt: time.Now().UnixMilli(),
	}))
	require.Equal(t, ir.Running, a.repairStaleRunOnRead(ctx, &status, status.AttemptID).Status)
	lease, err := leases.Get(ctx, status.AttemptKey)
	require.NoError(t, err)
	require.False(t, lease.Reaping)
	fenced, err := leases.FenceForRecovery(ctx, lease, *lease)
	require.NoError(t, err)
	require.NotNil(t, fenced)
	require.Equal(t, ir.Failed, a.repairStaleRunOnRead(ctx, &status, status.AttemptID).Status)
	_, err = leases.Get(ctx, status.AttemptKey)
	require.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
}
