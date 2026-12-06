// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// A migrated project shares the default project's run IDs, so a run of the
// same DAG name and ID can wait in a shared queue for each. Each project
// sees and removes only its own; other queues stay in each project's store.
func TestServerQueueProjects(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	server := store.NewServerQueueStore(file.NewCollection(filepath.Join(root, "server")))
	local := func(name string) *store.QueueStore {
		return store.NewQueueStore(file.NewCollection(filepath.Join(root, name)))
	}
	shared := []string{"shared"}
	def := server.ForProject("", local("default"), shared)
	weather := server.ForProject("weather-id", local("weather"), shared)
	ref := ir.NewDAGRunRef("etl", "run-1")

	require.NoError(t, def.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ref))
	require.NoError(t, weather.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ref))
	require.NoError(t, weather.Enqueue(ctx, "etl", queue.QueuePriorityHigh, ref))

	all, err := server.List(ctx, "shared")
	require.NoError(t, err)
	require.Len(t, all, 2, "both projects' runs wait in one store")
	assert.Empty(t, mustList(t, local("default"), "shared"), "the shared queue is not in a project's store")
	assert.Len(t, mustList(t, local("weather"), "etl"), 1, "another queue stays in the project's store")

	names, err := def.QueueList(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"shared"}, names)
	names, err = weather.QueueList(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"etl", "shared"}, names)

	page, err := weather.ListCursor(ctx, "shared", "", 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	item := page.Items[0]
	assert.Equal(t, "weather-id", item.(queue.ProjectItem).ProjectID())
	_, err = def.GetByItemID(ctx, "shared", item.ID())
	assert.ErrorIs(t, err, queue.ErrQueueItemNotFound, "one project cannot read another's item")
	deleted, err := def.DeleteByItemIDs(ctx, "shared", []string{item.ID()})
	require.NoError(t, err)
	assert.Zero(t, deleted, "one project cannot remove another's item")

	removed, err := def.DequeueByDAGRunID(ctx, "shared", ref)
	require.NoError(t, err)
	require.Len(t, removed, 1)
	left, err := weather.List(ctx, "shared")
	require.NoError(t, err)
	assert.Len(t, left, 1, "dequeuing the default project's run keeps the migrated project's")
	all, err = server.List(ctx, "shared")
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "weather-id", all[0].(queue.ProjectItem).ProjectID())
}

func TestServerQueueRetryAdmissionState(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	server := store.NewServerQueueStore(file.NewCollection(filepath.Join(root, "server")))
	def := server.ForProject("", store.NewQueueStore(file.NewCollection(filepath.Join(root, "default"))), []string{"shared"}).(queue.RetryAdmissionStore)
	weather := server.ForProject("weather-id", store.NewQueueStore(file.NewCollection(filepath.Join(root, "weather"))), []string{"shared"}).(queue.RetryAdmissionStore)
	ref := ir.NewDAGRunRef("etl", "run-1")
	identity := queue.RetryAdmissionIdentity{ID: "resume-shared", AttemptID: "att-1", QueuedAt: "2026-10-22T01:02:03.123456789Z"}

	added, err := weather.EnsureRetryAdmission(ctx, "shared", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	require.True(t, added)

	state, err := weather.RetryAdmissionState(ctx, "shared", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionIndexed, state)
	state, err = def.RetryAdmissionState(ctx, "shared", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionAbsent, state, "another project must not observe this project's shared-queue admission")
}

// A project's page through a shared queue skips other projects' items and
// resumes after the last item it returned.
func TestServerQueueProjectPages(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	server := store.NewServerQueueStore(file.NewCollection(filepath.Join(root, "server")))
	def := server.ForProject("", store.NewQueueStore(file.NewCollection(filepath.Join(root, "default"))), []string{"shared"})
	other := server.ForProject("other", store.NewQueueStore(file.NewCollection(filepath.Join(root, "other"))), []string{"shared"})
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		require.NoError(t, other.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("x", id)))
		require.NoError(t, def.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("x", id)))
	}

	var got []string
	cursor := ""
	for {
		page, err := def.ListCursor(ctx, "shared", cursor, 2)
		require.NoError(t, err)
		for _, item := range page.Items {
			ref, err := item.Data()
			require.NoError(t, err)
			got = append(got, ref.ID)
		}
		if !page.HasMore {
			break
		}
		cursor = page.NextCursor
	}
	assert.Equal(t, []string{"a", "b", "c", "d", "e"}, got)
}

// An admitted run holds a slot until it is released; admitting it twice
// holds one. An unreadable record names no run, so it is removed rather
// than left to hold a slot.
func TestServerQueueAdmitted(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "server")
	server := store.NewServerQueueStore(file.NewCollection(dir))
	run := queue.AdmittedRun{ProjectID: "p1", DAGRun: ir.NewDAGRunRef("etl", "run-1"), AdmittedAt: time.Now()}
	sameIDOtherProject := queue.AdmittedRun{DAGRun: run.DAGRun, AdmittedAt: time.Now()}

	ok, err := server.Admit(ctx, "shared", run)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = server.Admit(ctx, "shared", run)
	require.NoError(t, err)
	assert.False(t, ok, "a run holds one slot")
	ok, err = server.Admit(ctx, "shared", sameIDOtherProject)
	require.NoError(t, err)
	assert.True(t, ok)
	require.NoError(t, server.Enqueue(ctx, "shared", queue.QueuePriorityHigh, run.DAGRun))

	admitted, err := server.Admitted(ctx, "shared")
	require.NoError(t, err)
	require.Len(t, admitted, 2)
	assert.Equal(t, "p1", admitted[0].ProjectID)
	items, err := server.List(ctx, "shared")
	require.NoError(t, err)
	assert.Len(t, items, 1, "admitted runs are not queued items")

	require.NoError(t, server.Release(ctx, "shared", run))
	require.NoError(t, server.Release(ctx, "shared", run), "releasing a free slot does nothing")
	admitted, err = server.Admitted(ctx, "shared")
	require.NoError(t, err)
	require.Len(t, admitted, 1)
	assert.Empty(t, admitted[0].ProjectID)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "shared", "admitted_broken.json"), []byte("{"), 0o600))
	admitted, err = server.Admitted(ctx, "shared")
	require.NoError(t, err)
	assert.Len(t, admitted, 1)
	assert.NoFileExists(t, filepath.Join(dir, "shared", "admitted_broken.json"))
}

func mustList(t *testing.T, s *store.QueueStore, name string) []queue.QueuedItemData {
	t.Helper()
	items, err := s.List(context.Background(), name)
	require.NoError(t, err)
	return items
}

// Adding a queue to config.yaml, or removing one, moves the project's
// waiting runs to the store the queue now lives in, in their order.
func TestServerQueueSettles(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	server := store.NewServerQueueStore(file.NewCollection(filepath.Join(root, "server")))
	local := store.NewQueueStore(file.NewCollection(filepath.Join(root, "local")))
	type settler interface {
		SettleQueues(context.Context) (int, error)
	}
	before := server.ForProject("p1", local, []string{"gone"})
	require.NoError(t, before.Enqueue(ctx, "gone", queue.QueuePriorityHigh, ir.NewDAGRunRef("a", "1")))
	require.NoError(t, before.Enqueue(ctx, "added", queue.QueuePriorityHigh, ir.NewDAGRunRef("b", "1")))
	require.NoError(t, before.Enqueue(ctx, "added", queue.QueuePriorityHigh, ir.NewDAGRunRef("b", "2")))

	after := server.ForProject("p1", local, []string{"added"})
	moved, err := after.(settler).SettleQueues(ctx)
	require.NoError(t, err)
	assert.Equal(t, 3, moved)

	shared, err := server.List(ctx, "added")
	require.NoError(t, err)
	require.Len(t, shared, 2)
	first, err := shared[0].Data()
	require.NoError(t, err)
	assert.Equal(t, "1", first.ID, "the moved runs keep their order")
	assert.Equal(t, "p1", shared[0].(queue.ProjectItem).ProjectID())
	assert.Len(t, mustList(t, local, "gone"), 1, "a queue no longer in config.yaml is the project's own again")
	gone, err := server.List(ctx, "gone")
	require.NoError(t, err)
	assert.Empty(t, gone)
}

// A process whose config.yaml does not share a queue yet writes its runs
// to the project's own store; listing the project's own queues moves them
// to the shared store, where the supervisor admits them.
func TestServerQueueOwnListMovesSharedItems(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	server := store.NewServerQueueStore(file.NewCollection(filepath.Join(root, "server")))
	local := store.NewQueueStore(file.NewCollection(filepath.Join(root, "local")))
	require.NoError(t, local.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("a", "1")))
	require.NoError(t, local.Enqueue(ctx, "own", queue.QueuePriorityHigh, ir.NewDAGRunRef("b", "1")))
	view := server.ForProject("p1", local, []string{"shared"})

	names, err := view.(interface {
		OwnQueueList(context.Context) ([]string, error)
	}).OwnQueueList(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"own"}, names)
	assert.Empty(t, mustList(t, local, "shared"))
	shared, err := server.List(ctx, "shared")
	require.NoError(t, err)
	require.Len(t, shared, 1)
	assert.Equal(t, "p1", shared[0].(queue.ProjectItem).ProjectID())
}

// Releasing a run frees only the admission it holds: once the run is
// admitted again, a late release of the earlier admission keeps the new one.
func TestServerQueueReleaseKeepsNewerAdmission(t *testing.T) {
	ctx := context.Background()
	server := store.NewServerQueueStore(file.NewCollection(filepath.Join(t.TempDir(), "server")))
	first := queue.AdmittedRun{DAGRun: ir.NewDAGRunRef("etl", "run-1"), AdmittedAt: time.Now().Add(-time.Minute)}
	_, err := server.Admit(ctx, "shared", first)
	require.NoError(t, err)
	require.NoError(t, server.Release(ctx, "shared", first))
	second := first
	second.AdmittedAt = time.Now()
	_, err = server.Admit(ctx, "shared", second)
	require.NoError(t, err)

	require.NoError(t, server.Release(ctx, "shared", first))
	admitted, err := server.Admitted(ctx, "shared")
	require.NoError(t, err)
	assert.Len(t, admitted, 1, "a late release keeps the newer admission")
}
