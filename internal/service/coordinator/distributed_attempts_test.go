// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttemptOwnershipStatusDecision(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("accepts active status from same attempt", func(t *testing.T) {
		t.Parallel()

		ownership := newAttemptOwnership(attemptOwnershipConfig{})
		accepted, reason := ownership.statusDecision(ctx,
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Running},
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Running},
			statusDecisionOptions{},
		)

		assert.True(t, accepted)
		assert.Empty(t, reason)
	})

	t.Run("rejects superseded attempt", func(t *testing.T) {
		t.Parallel()

		ownership := newAttemptOwnership(attemptOwnershipConfig{})
		accepted, reason := ownership.statusDecision(ctx,
			&ir.DAGRunStatus{AttemptID: "attempt-2", AttemptKey: "attempt-key-2", Status: ir.Running},
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Running},
			statusDecisionOptions{},
		)

		assert.False(t, accepted)
		assert.Equal(t, remoteAttemptRejectedSuperseded, reason)
	})

	t.Run("rejects active update after terminal status when lease is gone", func(t *testing.T) {
		t.Parallel()

		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		ownership := newAttemptOwnership(attemptOwnershipConfig{
			LeaseStore:          leaseStore,
			StaleLeaseThreshold: time.Minute,
			Now:                 func() time.Time { return time.Unix(100, 0).UTC() },
		})

		accepted, reason := ownership.statusDecision(ctx,
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Failed},
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Running},
			statusDecisionOptions{},
		)

		assert.False(t, accepted)
		assert.Equal(t, remoteAttemptRejectedLeaseInactive, reason)
	})

	// An older worker keeps the attempt ID of a sub DAG-run in its process when a
	// retry of the caller runs it again. Only a worker that continues it then may
	// let it wait, or run it again.
	child := func(claimKey string, status ir.Status) *ir.DAGRunStatus {
		return &ir.DAGRunStatus{
			Root: ir.NewDAGRunRef("root", "root-run"), Name: "child", DAGRunID: "child-1",
			AttemptID: "child-1", AttemptKey: "child-key", ClaimKey: claimKey, Status: status,
		}
	}
	for _, tc := range []struct {
		name             string
		latest, incoming *ir.DAGRunStatus
		rejection        string
	}{
		{"ended", child("root-attempt-1", ir.Failed), child("root-attempt-2", ir.Running), remoteAttemptRejectedTerminal},
		{"waits", child("root-attempt-1", ir.Waiting), child("root-attempt-2", ir.Running), remoteAttemptRejectedSubRun},
		{"resumes", child("root-attempt-1", ir.Queued), child("root-attempt-1", ir.Running), remoteAttemptRejectedSubRun},
		{"resumes in a retry", child("root-attempt-1", ir.Queued), child("root-attempt-2", ir.Running), remoteAttemptRejectedSubRun},
		{"starts to wait", child("root-attempt-1", ir.Running), child("root-attempt-1", ir.Waiting), remoteAttemptRejectedSubRun},
		{"runs", child("root-attempt-1", ir.Running), child("root-attempt-1", ir.Running), ""},
	} {
		t.Run("sub DAG-run of the caller's process that "+tc.name, func(t *testing.T) {
			t.Parallel()

			ownership := newAttemptOwnership(attemptOwnershipConfig{})
			opts := statusDecisionOptions{ClaimKey: tc.incoming.ClaimKey}
			accepted, reason := ownership.statusDecision(ctx, tc.latest, tc.incoming, opts)
			assert.Equal(t, tc.rejection == "", accepted)
			assert.Equal(t, tc.rejection, reason, "a worker that starts the run again from its first step")

			opts.ContinuesSubRuns = true
			accepted, reason = ownership.statusDecision(ctx, tc.latest, tc.incoming, opts)
			assert.True(t, accepted, reason)
		})
	}

	t.Run("accepts duplicate terminal status", func(t *testing.T) {
		t.Parallel()

		ownership := newAttemptOwnership(attemptOwnershipConfig{})
		accepted, reason := ownership.statusDecision(ctx,
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Succeeded},
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Succeeded},
			statusDecisionOptions{},
		)

		assert.True(t, accepted)
		assert.Empty(t, reason)
	})

	t.Run("rejects terminal change without cancellation request", func(t *testing.T) {
		t.Parallel()

		ownership := newAttemptOwnership(attemptOwnershipConfig{})
		accepted, reason := ownership.statusDecision(ctx,
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Failed},
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Aborted},
			statusDecisionOptions{},
		)

		assert.False(t, accepted)
		assert.Equal(t, remoteAttemptRejectedTerminal, reason)
	})

	t.Run("accepts cancellation terminal status after lease failure", func(t *testing.T) {
		t.Parallel()

		ownership := newAttemptOwnership(attemptOwnershipConfig{})
		accepted, reason := ownership.statusDecision(ctx,
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Failed},
			&ir.DAGRunStatus{AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Aborted},
			statusDecisionOptions{CancellationRequested: true},
		)

		assert.True(t, accepted)
		assert.Empty(t, reason)
	})
}

func TestAttemptOwnershipSyncFromStatus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := filepath.Join(t.TempDir(), "distributed")
	leaseStore := newTestDAGRunLeaseStore(baseDir)
	activeStore := newTestActiveDistributedRunStore(baseDir)

	oldTime := time.Unix(90, 0).UTC()
	now := time.Unix(100, 0).UTC()
	ownership := newAttemptOwnership(attemptOwnershipConfig{
		Owner:               dispatch.CoordinatorEndpoint{ID: "coord-b", Host: "127.0.0.1", Port: 1234},
		LeaseStore:          leaseStore,
		ActiveRunStore:      activeStore,
		StaleLeaseThreshold: time.Minute,
		Now:                 func() time.Time { return now },
	})

	run := ir.NewDAGRunRef("test-dag", "run-1")
	require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      "attempt-key-1",
		DAGRun:          run,
		Root:            run,
		AttemptID:       "attempt-1",
		ProfileName:     "prod",
		QueueName:       "existing-queue",
		WorkerID:        "worker-1",
		Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		ClaimedAt:       oldTime.UnixMilli(),
		LastHeartbeatAt: oldTime.UnixMilli(),
	}))

	status := &ir.DAGRunStatus{
		Name:        run.Name,
		DAGRunID:    run.ID,
		Root:        run,
		AttemptID:   "attempt-1",
		AttemptKey:  "attempt-key-1",
		Status:      ir.Running,
		WorkerID:    "worker-1",
		ProfileName: "prod",
	}
	activeUpdatedLowerBound := time.Now().UTC().UnixMilli()
	ownership.syncFromStatus(ctx, "", status, "")
	activeUpdatedUpperBound := time.Now().UTC().UnixMilli()

	lease, err := leaseStore.Get(ctx, "attempt-key-1")
	require.NoError(t, err)
	assert.Equal(t, oldTime.UnixMilli(), lease.ClaimedAt)
	assert.Equal(t, now.UnixMilli(), lease.LastHeartbeatAt)
	assert.Equal(t, "existing-queue", lease.QueueName)
	assert.Equal(t, "worker-1", lease.WorkerID)
	assert.Equal(t, "prod", lease.ProfileName)
	assert.Equal(t, dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234}, lease.Owner)

	record, err := activeStore.Get(ctx, "attempt-key-1")
	require.NoError(t, err)
	assert.Equal(t, run, record.DAGRun)
	assert.Equal(t, run, record.Root)
	assert.Equal(t, "attempt-1", record.AttemptID)
	assert.Equal(t, "worker-1", record.WorkerID)
	assert.Equal(t, ir.Running, record.Status)
	assert.GreaterOrEqual(t, record.UpdatedAt, activeUpdatedLowerBound)
	assert.LessOrEqual(t, record.UpdatedAt, activeUpdatedUpperBound)

	status.Status = ir.Queued
	activeUpdatedLowerBound = time.Now().UTC().UnixMilli()
	ownership.syncFromStatus(ctx, "worker-1", status, "")
	activeUpdatedUpperBound = time.Now().UTC().UnixMilli()

	lease, err = leaseStore.Get(ctx, "attempt-key-1")
	require.NoError(t, err)
	assert.Equal(t, now.UnixMilli(), lease.LastHeartbeatAt)
	record, err = activeStore.Get(ctx, "attempt-key-1")
	require.NoError(t, err)
	assert.Equal(t, ir.Queued, record.Status)
	assert.GreaterOrEqual(t, record.UpdatedAt, activeUpdatedLowerBound)
	assert.LessOrEqual(t, record.UpdatedAt, activeUpdatedUpperBound)

	legacyRun := ir.NewDAGRunRef("test-dag", "run-2")
	require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      "attempt-key-2",
		DAGRun:          legacyRun,
		Root:            legacyRun,
		AttemptID:       "attempt-2",
		WorkerID:        "worker-1",
		ClaimedAt:       oldTime.UnixMilli(),
		LastHeartbeatAt: oldTime.UnixMilli(),
	}))
	ownership.syncFromStatus(ctx, "worker-1", &ir.DAGRunStatus{
		Name:        legacyRun.Name,
		DAGRunID:    legacyRun.ID,
		Root:        legacyRun,
		AttemptID:   "attempt-2",
		AttemptKey:  "attempt-key-2",
		Status:      ir.Running,
		WorkerID:    "worker-1",
		ProfileName: "prod",
	}, "")
	legacyLease, err := leaseStore.Get(ctx, "attempt-key-2")
	require.NoError(t, err)
	assert.Equal(t, "prod", legacyLease.ProfileName)

	status.Status = ir.Succeeded
	ownership.syncFromStatus(ctx, "worker-1", status, "")

	_, err = leaseStore.Get(ctx, "attempt-key-1")
	assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
	_, err = activeStore.Get(ctx, "attempt-key-1")
	assert.ErrorIs(t, err, dispatch.ErrActiveRunNotFound)
}

func TestAttemptOwnershipSyncFromStatusPersistsUnsetRoot(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
	ownership := newAttemptOwnership(attemptOwnershipConfig{
		LeaseStore: leaseStore,
		Now:        func() time.Time { return time.Unix(100, 0).UTC() },
	})
	root := ir.NewDAGRunRef("root", "root-run")

	ownership.syncFromStatus(ctx, "worker-1", &ir.DAGRunStatus{
		Name:       root.Name,
		DAGRunID:   root.ID,
		AttemptID:  "root-attempt",
		AttemptKey: "root-claim",
		Status:     ir.Running,
		WorkerID:   "worker-1",
	}, "")

	lease, err := leaseStore.Get(ctx, "root-claim")
	require.NoError(t, err)
	assert.True(t, lease.Root.Zero())
}

func TestInlineRunSharesClaimLease(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := filepath.Join(t.TempDir(), "distributed")
	leaseStore := newTestDAGRunLeaseStore(baseDir)
	activeStore := newTestActiveDistributedRunStore(baseDir)
	ownership := newAttemptOwnership(attemptOwnershipConfig{
		LeaseStore:     leaseStore,
		ActiveRunStore: activeStore,
	})

	require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      "claim-key",
		WorkerID:        "worker-1",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))
	status := &ir.DAGRunStatus{
		Name:       "child",
		DAGRunID:   "child-run",
		AttemptID:  "child-attempt",
		AttemptKey: "child-key",
		ClaimKey:   "claim-key",
		WorkerID:   "worker-1",
		Status:     ir.Running,
	}

	ownership.syncFromStatus(ctx, "worker-1", status, "")

	lease, err := leaseStore.Get(ctx, "claim-key")
	require.NoError(t, err)
	assert.True(t, lease.MatchesClaim(status.EffectiveClaimKey(), status.WorkerID))
	_, err = activeStore.Get(ctx, "child-key")
	require.NoError(t, err)
}

func TestAttemptOwnershipTaskClaimTracking(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := filepath.Join(t.TempDir(), "distributed")
	leaseStore := newTestDAGRunLeaseStore(baseDir)
	activeStore := newTestActiveDistributedRunStore(baseDir)
	clockCalls := 0
	now := time.Unix(100, 0).UTC()

	ownership := newAttemptOwnership(attemptOwnershipConfig{
		Owner:          dispatch.CoordinatorEndpoint{ID: "coord-b", Host: "127.0.0.1", Port: 1234},
		LeaseStore:     leaseStore,
		ActiveRunStore: activeStore,
		Now: func() time.Time {
			clockCalls++
			return now.Add(time.Duration(clockCalls-1) * time.Second)
		},
	})

	task := &coordinatorv1.Task{
		Target:                "test-dag",
		DagRunId:              "run-1",
		AttemptId:             "attempt-1",
		AttemptKey:            "attempt-key-1",
		WorkspaceBundleDigest: "bundle-digest",
		OwnerCoordinatorId:    "coord-a",
		OwnerCoordinatorHost:  "127.0.0.1",
		OwnerCoordinatorPort:  1234,
	}
	activeUpdatedLowerBound := time.Now().UTC().UnixMilli()
	require.NoError(t, ownership.recordTaskClaim(ctx, task, "worker-1", "", nil))
	activeUpdatedUpperBound := time.Now().UTC().UnixMilli()
	assert.Equal(t, 1, clockCalls)

	lease, err := leaseStore.Get(ctx, "attempt-key-1")
	require.NoError(t, err)
	assert.Equal(t, "attempt-key-1", lease.AttemptKey)
	assert.Equal(t, ir.NewDAGRunRef("test-dag", "run-1"), lease.DAGRun)
	assert.Equal(t, ir.NewDAGRunRef("test-dag", "run-1"), lease.Root)
	assert.Equal(t, "test-dag", lease.QueueName)
	assert.Equal(t, "worker-1", lease.WorkerID)
	assert.Equal(t, task.WorkspaceBundleDigest, lease.WorkspaceBundleDigest)
	assert.Equal(t, dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234}, lease.Owner)
	assert.Equal(t, now.UnixMilli(), lease.ClaimedAt)
	assert.Equal(t, now.UnixMilli(), lease.LastHeartbeatAt)

	record, err := activeStore.Get(ctx, "attempt-key-1")
	require.NoError(t, err)
	assert.Equal(t, ir.NewDAGRunRef("test-dag", "run-1"), record.DAGRun)
	assert.Equal(t, ir.NewDAGRunRef("test-dag", "run-1"), record.Root)
	assert.Equal(t, "attempt-1", record.AttemptID)
	assert.Equal(t, "worker-1", record.WorkerID)
	assert.Equal(t, ir.Queued, record.Status)
	assert.GreaterOrEqual(t, record.UpdatedAt, activeUpdatedLowerBound)
	assert.LessOrEqual(t, record.UpdatedAt, activeUpdatedUpperBound)
}

func TestAttemptOwnershipTaskClaimFallsBackToConfiguredOwner(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseDir := filepath.Join(t.TempDir(), "distributed")
	leaseStore := newTestDAGRunLeaseStore(baseDir)
	owner := dispatch.CoordinatorEndpoint{ID: "coord-b", Host: "127.0.0.1", Port: 1234}
	ownership := newAttemptOwnership(attemptOwnershipConfig{
		Owner:      owner,
		LeaseStore: leaseStore,
	})
	task := &coordinatorv1.Task{
		Target:             "test-dag",
		DagRunId:           "run-1",
		AttemptId:          "attempt-1",
		AttemptKey:         "attempt-key-1",
		OwnerCoordinatorId: "coord-a",
	}

	require.NoError(t, ownership.recordTaskClaim(ctx, task, "worker-1", "", nil))
	lease, err := leaseStore.Get(ctx, task.AttemptKey)
	require.NoError(t, err)
	assert.Equal(t, owner, lease.Owner)
}

// A scheduler woken by a lease's removal must find the attempt's admission
// slot free. The active-run record holds an expired reservation's slot.
func TestDeleteTrackingRemovesLeaseLast(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	dir := t.TempDir()
	tasks, leases, active := newTestDispatchAdmissionTaskStore(dir)
	scheduler, _, _ := newTestDispatchAdmissionTaskStore(dir)
	const expired = time.Millisecond
	ref := ir.NewDAGRunRef("test-dag", "stale")
	slot, err := tasks.ReserveAdmission(ctx, dispatch.DispatchAdmissionRequest{
		QueueName: "queue", MaxConcurrency: 1, DAGRun: ref,
		AttemptID: "a", AttemptKey: "stale-key", StaleThreshold: expired,
	})
	require.NoError(t, err)
	require.True(t, slot.Reserved)
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "stale-key", AttemptID: "a", DAGRun: ref, WorkerID: "worker-1", QueueName: "queue",
	}))
	require.NoError(t, active.Upsert(ctx, dispatch.ActiveDistributedRun{
		AttemptKey: "stale-key", AttemptID: "a", DAGRun: ref, WorkerID: "worker-1", Status: ir.Running,
	}))
	time.Sleep(10 * expired)

	// A separate scheduler can try to reserve the slot the instant the file disappears.
	var next *dispatch.DispatchAdmissionDecision
	ownership := newAttemptOwnership(attemptOwnershipConfig{
		LeaseStore: hookedLeaseStore{DAGRunLeaseStore: leases, afterDelete: func() {
			var reserveErr error
			next, reserveErr = scheduler.ReserveAdmission(ctx, dispatch.DispatchAdmissionRequest{
				QueueName: "queue", MaxConcurrency: 1, DAGRun: ir.NewDAGRunRef(ref.Name, "waiting"),
				AttemptID: "b", AttemptKey: "waiting-key", StaleThreshold: expired,
			})
			require.NoError(t, reserveErr)
		}},
		ActiveRunStore: active,
	})
	ownership.deleteTracking(ctx, ctx, ref, "stale-key", "lease", "active run")

	require.NotNil(t, next)
	require.True(t, next.Reserved, "lease removal woke a full queue: %s", next.Reason)
}
