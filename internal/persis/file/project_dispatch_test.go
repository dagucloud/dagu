// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

// Another project's dispatch task is kept where a coordinator without
// projects, sharing the data directory, does not look, so it never claims
// the task for its workers; the default project's tasks stay where it does.
func TestProjectDispatchTasksHiddenFromOlderCoordinators(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	paths := config.PathsConfig{DataDir: t.TempDir()}
	current := file.NewServerStores(&config.Config{ProjectsEnabled: true, Paths: paths})
	older := file.NewServerStores(&config.Config{Paths: paths})

	for _, scope := range []dispatch.ProjectScope{{ID: "weather"}, {}} {
		require.NoError(t, current.DispatchTaskStore.Enqueue(ctx, &dispatch.DispatchTask{
			DAGRunID: "run-" + scope.ID, Target: "forecast", AttemptID: "attempt-" + scope.ID,
			AttemptKey: "key-" + scope.ID, Project: scope,
		}))
	}

	claim := dispatch.DispatchTaskClaim{WorkerID: "worker", PollerID: "poller", Projects: true}
	claimed, err := older.DispatchTaskStore.ClaimNext(ctx, claim)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Zero(t, claimed.Task.Project)
	claimed, err = older.DispatchTaskStore.ClaimNext(ctx, claim)
	require.NoError(t, err)
	assert.Nil(t, claimed, "the older coordinator claimed weather's task")

	claimed, err = current.DispatchTaskStore.ClaimNext(ctx, claim)
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, dispatch.ProjectScope{ID: "weather"}, claimed.Task.Project)
	got, err := current.DispatchTaskStore.GetClaim(ctx, claimed.ClaimToken)
	require.NoError(t, err)
	assert.Equal(t, "run-weather", got.Task.DAGRunID)
	found, err := current.DispatchTaskStore.HasProjectTask(ctx, "weather")
	require.NoError(t, err)
	assert.True(t, found)
}

// Another project's lease and active-run record are kept where a
// coordinator without projects does not look, so it never finds the run
// missing among the default project's runs and drops them.
func TestProjectLeasesHiddenFromOlderCoordinators(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	paths := config.PathsConfig{DataDir: t.TempDir()}
	current := file.NewServerStores(&config.Config{ProjectsEnabled: true, Paths: paths})
	older := file.NewServerStores(&config.Config{Paths: paths})
	weather := dispatch.ProjectScope{ID: "weather"}
	require.NoError(t, current.DAGRunLeaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: "key-weather", DAGRun: ir.NewDAGRunRef("forecast", "run-1"), AttemptID: "attempt-1",
		WorkerID: "worker", Project: weather,
	}))
	require.NoError(t, current.ActiveDistributedRunStore.Upsert(ctx, dispatch.ActiveDistributedRun{
		AttemptKey: "key-weather", DAGRun: ir.NewDAGRunRef("forecast", "run-1"), AttemptID: "attempt-1",
		WorkerID: "worker", Project: weather,
	}))

	leases, err := older.DAGRunLeaseStore.ListAll(ctx)
	require.NoError(t, err)
	assert.Empty(t, leases)
	runs, err := older.ActiveDistributedRunStore.ListAll(ctx)
	require.NoError(t, err)
	assert.Empty(t, runs)

	lease, err := current.DAGRunLeaseStore.Get(ctx, "key-weather")
	require.NoError(t, err)
	assert.Equal(t, weather, lease.Project)
	require.NoError(t, current.DAGRunLeaseStore.Delete(ctx, "key-weather"))
	_, err = current.DAGRunLeaseStore.Get(ctx, "key-weather")
	require.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
}
