// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
)

// A live run of another project's DAG of the same name and queue holds back
// no restart and fills no queue of the default project, nor the reverse.
func TestProjectLeasesShowOwnRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))
	now := time.Now().UnixMilli()
	weather := dispatch.ProjectScope{ID: "weather-id"}
	for key, scope := range map[string]dispatch.ProjectScope{"default-key": {}, "weather-key": weather} {
		require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey: key, AttemptID: "attempt-1", DAGRun: ir.NewDAGRunRef("etl", key),
			QueueName: "etl", WorkerID: "worker-1", ClaimedAt: now, LastHeartbeatAt: now, Project: scope,
		}))
	}

	for scope, want := range map[dispatch.ProjectScope]string{{}: "default-key", weather: "weather-key"} {
		own := ownLeases(leases, scope)
		all, err := own.ListAll(ctx)
		require.NoError(t, err)
		require.Len(t, all, 1, scope)
		assert.Equal(t, want, all[0].AttemptKey)
		queued, err := own.ListByQueue(ctx, "etl")
		require.NoError(t, err)
		require.Len(t, queued, 1, scope)
		assert.Equal(t, want, queued[0].AttemptKey)
	}
	assert.Nil(t, ownLeases(nil, weather))
}

// A unit sees an attempt of its project that the coordinator still holds
// for a worker, so it does not fail the waiting run, while the task fills
// none of the unit's queues and the unit reserves no admission.
func TestUnitDispatchTasks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	shared := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	require.NoError(t, shared.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID: "run-1", Target: "service", QueueName: "service",
		AttemptID: "attempt-1", AttemptKey: "attempt-key-1",
		Project: dispatch.ProjectScope{ID: "weather-id"},
	}))
	var tasks dispatch.DispatchTaskStore = unitDispatchTasks{DispatchTaskStore: shared}

	pending, err := tasks.HasOutstandingAttempt(ctx, "attempt-key-1", time.Minute)
	require.NoError(t, err)
	assert.True(t, pending)
	count, err := tasks.CountOutstandingByQueue(ctx, "service", time.Minute)
	require.NoError(t, err)
	assert.Zero(t, count)
	_, admits := tasks.(dispatch.DispatchAdmissionStore)
	assert.False(t, admits)
}
