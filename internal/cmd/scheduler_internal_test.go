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

// countingLeases counts the full listings of its leases.
type countingLeases struct {
	dispatch.DAGRunLeaseStore
	listed int
}

func (l *countingLeases) ListAll(ctx context.Context) ([]dispatch.DAGRunLease, error) {
	l.listed++
	return l.DAGRunLeaseStore.ListAll(ctx)
}

// The queue scans of every project's units share one listing of the leases,
// so the reads do not grow with the number of queues.
func TestQueueScansShareLeaseListing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	counted := &countingLeases{DAGRunLeaseStore: store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))}
	now := time.Now().UnixMilli()
	weather := dispatch.ProjectScope{ID: "weather-id"}
	require.NoError(t, counted.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "weather-key", AttemptID: "attempt-1", DAGRun: ir.NewDAGRunRef("etl", "run-1"),
		QueueName: "etl", WorkerID: "worker-1", ClaimedAt: now, LastHeartbeatAt: now, Project: weather,
	}))
	shared := shareLeases(counted)

	for _, queue := range []string{"etl", "report", "etl"} {
		for _, scope := range []dispatch.ProjectScope{{}, weather} {
			_, err := ownLeases(shared, scope).ListByQueue(ctx, queue)
			require.NoError(t, err)
		}
	}
	queued, err := ownLeases(shared, weather).ListByQueue(ctx, "etl")
	require.NoError(t, err)
	require.Len(t, queued, 1)
	assert.Equal(t, 1, counted.listed)
}
