// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// Earlier versions left the items of the queues defined in config.yaml in
// the default namespace's queue. They move to the server-wide store as runs
// of the namespace that holds each run, in their order. A run ID that a
// migrated namespace shares with the default namespace gives each its own
// item, and an item whose run no namespace holds stays where it was.
func TestServerQueuesPlannerMovesItems(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := v2Install(t.TempDir())
	cfg.Queues.Enabled = true
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	def, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	billing, err := registry.Create(ctx, namespace.CreateInput{Name: "billing", MigratedFrom: "billing"})
	require.NoError(t, err)
	server := persisfile.NewServerStores(cfg)

	writeQueuedRun := func(p namespace.Namespace, name, runID string) {
		stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
		require.NoError(t, err)
		dag := &ir.DAG{Name: name, Queue: "shared"}
		run, err := stores.DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, run.Open(ctx))
		st := ir.InitialStatus(dag)
		st.Status, st.DAGRunID = ir.Queued, runID
		require.NoError(t, run.Write(ctx, st))
		require.NoError(t, run.Close(ctx))
	}
	writeQueuedRun(def, "etl", "slot-1")
	writeQueuedRun(billing, "etl", "slot-1")
	writeQueuedRun(billing, "invoices", "run-2")
	writeQueuedRun(billing, "invoices", "run-4")

	paths, err := persisfile.NamespaceStorePaths(cfg, namespace.DefaultName)
	require.NoError(t, err)
	local := store.NewQueueStore(persisfile.NewNamespaceBackend(paths).Collection(persis.CollectionQueue))
	for _, ref := range []ir.DAGRunRef{
		ir.NewDAGRunRef("etl", "slot-1"),
		ir.NewDAGRunRef("invoices", "run-2"),
		ir.NewDAGRunRef("etl", "slot-1"),
		ir.NewDAGRunRef("gone", "run-3"),
	} {
		require.NoError(t, local.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ref))
	}

	// A namespace's own queue may hold an item of a shared queue too.
	billingPaths, err := persisfile.NamespaceStorePaths(cfg, billing.Name)
	require.NoError(t, err)
	billingQueues := store.NewQueueStore(persisfile.NewNamespaceBackend(billingPaths).Collection(persis.CollectionQueue))
	require.NoError(t, billingQueues.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("invoices", "run-4")))

	moves, err := serverQueuesPlanner(cfg, func() error { return nil })(ctx)
	require.NoError(t, err)
	assert.Empty(t, moves)

	moved, err := server.QueueStore.List(ctx, "shared")
	require.NoError(t, err)
	var got []string
	for _, item := range moved {
		ref, err := item.Data()
		require.NoError(t, err)
		got = append(got, item.(queue.NamespaceItem).NamespaceID()+"/"+ref.Name+"/"+ref.ID)
	}
	assert.Equal(t, []string{
		"/etl/slot-1",
		billing.ID + "/invoices/run-2",
		billing.ID + "/etl/slot-1",
		billing.ID + "/invoices/run-4",
	}, got)
	assert.Empty(t, mustItems(t, billingQueues))

	left, err := local.List(ctx, "shared")
	require.NoError(t, err)
	require.Len(t, left, 1, "an item whose run no namespace holds stays")
	ref, err := left[0].Data()
	require.NoError(t, err)
	assert.Equal(t, "gone", ref.Name)

	// A resumed attempt moves nothing twice.
	_, err = serverQueuesPlanner(cfg, func() error { return nil })(ctx)
	require.NoError(t, err)
	again, err := server.QueueStore.List(ctx, "shared")
	require.NoError(t, err)
	assert.Len(t, again, 4)
	assert.DirExists(t, filepath.Join(cfg.Paths.DataDir, "server", "queues"))
}

func mustItems(t *testing.T, s *store.QueueStore) []queue.QueuedItemData {
	t.Helper()
	items, err := s.List(context.Background(), "shared")
	require.NoError(t, err)
	return items
}

// An attempt killed after it moved the default namespace's item of a run ID
// a migrated namespace shares resumes by giving the next item of that run to
// the migrated namespace, not to the default namespace again.
func TestServerQueuesPlannerResumesSharedRun(t *testing.T) {
	t.Parallel()
	for _, removed := range []bool{true, false} {
		t.Run(fmt.Sprintf("removed=%v", removed), func(t *testing.T) {
			t.Parallel()
			resumeSharedRun(t, removed)
		})
	}
}

func resumeSharedRun(t *testing.T, removed bool) {
	ctx := context.Background()
	cfg := v2Install(t.TempDir())
	cfg.Queues.Enabled = true
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	def, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	billing, err := registry.Create(ctx, namespace.CreateInput{Name: "billing", MigratedFrom: "billing"})
	require.NoError(t, err)
	server := persisfile.NewServerStores(cfg)
	for _, p := range []namespace.Namespace{def, billing} {
		stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
		require.NoError(t, err)
		dag := &ir.DAG{Name: "etl", Queue: "shared"}
		run, err := stores.DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), "slot-1", persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, run.Open(ctx))
		st := ir.InitialStatus(dag)
		st.Status, st.DAGRunID = ir.Queued, "slot-1"
		require.NoError(t, run.Write(ctx, st))
		require.NoError(t, run.Close(ctx))
	}
	paths, err := persisfile.NamespaceStorePaths(cfg, namespace.DefaultName)
	require.NoError(t, err)
	local := store.NewQueueStore(persisfile.NewNamespaceBackend(paths).Collection(persis.CollectionQueue))
	ref := ir.NewDAGRunRef("etl", "slot-1")
	require.NoError(t, local.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ref))
	require.NoError(t, local.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ref))

	// The killed attempt copied the first item to the default namespace; a
	// variant also removed it from the source.
	items, err := local.List(ctx, "shared")
	require.NoError(t, err)
	_, err = server.QueueStore.Restore(ctx, "shared", items[0], "", "")
	require.NoError(t, err)
	if removed {
		_, err = local.DeleteByItemIDs(ctx, "shared", []string{items[0].ID()})
		require.NoError(t, err)
	}

	_, err = serverQueuesPlanner(cfg, func() error { return nil })(ctx)
	require.NoError(t, err)
	moved, err := server.QueueStore.List(ctx, "shared")
	require.NoError(t, err)
	require.Len(t, moved, 2)
	page, err := server.QueueStore.ListCursor(ctx, "shared", "", 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 2, "a scan finds every moved item")
	assert.Equal(t, "", moved[0].(queue.NamespaceItem).NamespaceID())
	assert.Equal(t, billing.ID, moved[1].(queue.NamespaceItem).NamespaceID())
	assert.Empty(t, mustItems(t, local))
}

// A run ID that two namespaces share picks its owner by the queue it waits
// in: the default namespace's run queued in another queue does not take the
// migrated namespace's item.
func TestServerQueuesPlannerMatchesQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := v2Install(t.TempDir())
	cfg.Queues.Enabled = true
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	def, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	billing, err := registry.Create(ctx, namespace.CreateInput{Name: "billing", MigratedFrom: "billing"})
	require.NoError(t, err)
	server := persisfile.NewServerStores(cfg)
	for _, run := range []struct {
		p         namespace.Namespace
		queueName string
	}{{def, "slow"}, {billing, "shared"}} {
		p, queueName := run.p, run.queueName
		stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
		require.NoError(t, err)
		dag := &ir.DAG{Name: "etl", Queue: queueName}
		run, err := stores.DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), "slot-1", persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, run.Open(ctx))
		st := ir.InitialStatus(dag)
		st.Status, st.DAGRunID, st.ProcGroup = ir.Queued, "slot-1", queueName
		require.NoError(t, run.Write(ctx, st))
		require.NoError(t, run.Close(ctx))
	}
	paths, err := persisfile.NamespaceStorePaths(cfg, namespace.DefaultName)
	require.NoError(t, err)
	local := store.NewQueueStore(persisfile.NewNamespaceBackend(paths).Collection(persis.CollectionQueue))
	require.NoError(t, local.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", "slot-1")))

	_, err = serverQueuesPlanner(cfg, func() error { return nil })(ctx)
	require.NoError(t, err)
	moved, err := server.QueueStore.List(ctx, "shared")
	require.NoError(t, err)
	require.Len(t, moved, 1)
	assert.Equal(t, billing.ID, moved[0].(queue.NamespaceItem).NamespaceID())
}

// Two migrated namespaces share a queued run ID: one has its own item and
// the other's item is in the default namespace's queue. Each gets one.
func TestServerQueuesPlannerSharedRunAcrossMigrated(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("queues=%v", enabled), func(t *testing.T) {
			t.Parallel()
			sharedRunAcrossMigrated(t, enabled)
		})
	}
}

func sharedRunAcrossMigrated(t *testing.T, enabled bool) {
	ctx := context.Background()
	cfg := v2Install(t.TempDir())
	cfg.Queues.Enabled = enabled
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	_, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	server := persisfile.NewServerStores(cfg)
	ref := ir.NewDAGRunRef("etl", "slot-1")
	var created []namespace.Namespace
	for _, name := range []string{"alpha", "beta"} {
		p, err := registry.Create(ctx, namespace.CreateInput{Name: name, MigratedFrom: name})
		require.NoError(t, err)
		created = append(created, p)
		stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
		require.NoError(t, err)
		dag := &ir.DAG{Name: ref.Name, Queue: "shared"}
		run, err := stores.DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), ref.ID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, run.Open(ctx))
		st := ir.InitialStatus(dag)
		st.Status, st.DAGRunID = ir.Queued, ref.ID
		require.NoError(t, run.Write(ctx, st))
		require.NoError(t, run.Close(ctx))
	}
	alphaPaths, err := persisfile.NamespaceStorePaths(cfg, "alpha")
	require.NoError(t, err)
	alphaQueues := store.NewQueueStore(persisfile.NewNamespaceBackend(alphaPaths).Collection(persis.CollectionQueue))
	require.NoError(t, alphaQueues.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ref))
	defPaths, err := persisfile.NamespaceStorePaths(cfg, namespace.DefaultName)
	require.NoError(t, err)
	defQueues := store.NewQueueStore(persisfile.NewNamespaceBackend(defPaths).Collection(persis.CollectionQueue))
	require.NoError(t, defQueues.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ref))

	_, err = serverQueuesPlanner(cfg, func() error { return nil })(ctx)
	require.NoError(t, err)
	if !enabled {
		// Unshared, each namespace's item is in its own queue.
		assert.Len(t, mustItems(t, alphaQueues), 1)
		betaPaths, err := persisfile.NamespaceStorePaths(cfg, "beta")
		require.NoError(t, err)
		betaQueues := store.NewQueueStore(persisfile.NewNamespaceBackend(betaPaths).Collection(persis.CollectionQueue))
		assert.Len(t, mustItems(t, betaQueues), 1)
		assert.Empty(t, mustItems(t, defQueues))
		return
	}
	moved, err := server.QueueStore.List(ctx, "shared")
	require.NoError(t, err)
	var namespaces []string
	for _, item := range moved {
		namespaces = append(namespaces, item.(queue.NamespaceItem).NamespaceID())
	}
	assert.ElementsMatch(t, []string{created[0].ID, created[1].ID}, namespaces)
}

// With queues off, no queue is shared: a migrated namespace's item left in
// the default namespace's queue moves to the namespace's own queue.
func TestServerQueuesPlannerQueuesOff(t *testing.T) {
	t.Parallel()
	for _, retired := range []bool{false, true} {
		t.Run(fmt.Sprintf("retired=%v", retired), func(t *testing.T) {
			t.Parallel()
			queuesOff(t, retired)
		})
	}
}

// queuesOff runs TestServerQueuesPlannerQueuesOff; with retired, queues
// are on but config.yaml no longer defines the item's queue.
func queuesOff(t *testing.T, retired bool) {
	ctx := context.Background()
	cfg := v2Install(t.TempDir())
	if retired {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = nil
	}
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	_, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	billing, err := registry.Create(ctx, namespace.CreateInput{Name: "billing", MigratedFrom: "billing"})
	require.NoError(t, err)
	server := persisfile.NewServerStores(cfg)
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, billing, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	dag := &ir.DAG{Name: "invoices", Queue: "shared"}
	run, err := stores.DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, run.Open(ctx))
	st := ir.InitialStatus(dag)
	st.Status, st.DAGRunID = ir.Queued, "run-1"
	require.NoError(t, run.Write(ctx, st))
	require.NoError(t, run.Close(ctx))
	paths, err := persisfile.NamespaceStorePaths(cfg, namespace.DefaultName)
	require.NoError(t, err)
	local := store.NewQueueStore(persisfile.NewNamespaceBackend(paths).Collection(persis.CollectionQueue))
	require.NoError(t, local.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("invoices", "run-1")))

	_, err = serverQueuesPlanner(cfg, func() error { return nil })(ctx)
	require.NoError(t, err)
	assert.Empty(t, mustItems(t, local))
	billingPaths, err := persisfile.NamespaceStorePaths(cfg, billing.Name)
	require.NoError(t, err)
	billingQueues := store.NewQueueStore(persisfile.NewNamespaceBackend(billingPaths).Collection(persis.CollectionQueue))
	assert.Len(t, mustItems(t, billingQueues), 1)
	shared, err := server.QueueStore.List(ctx, "shared")
	require.NoError(t, err)
	assert.Empty(t, shared)
}

// A run ID two migrated namespaces share, queued at the same instant in two
// stores, gives their items one ID. An attempt killed after it moved the
// first namespace's item resumes without taking that copy for the default
// queue's item of the second namespace.
func TestServerQueuesPlannerResumesCollidingItems(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := v2Install(t.TempDir())
	cfg.Queues.Enabled = true
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	_, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	server := persisfile.NewServerStores(cfg)
	ref := ir.NewDAGRunRef("etl", "slot-1")
	var created []namespace.Namespace
	for _, name := range []string{"alpha", "beta"} {
		p, err := registry.Create(ctx, namespace.CreateInput{Name: name, MigratedFrom: name})
		require.NoError(t, err)
		created = append(created, p)
		stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
		require.NoError(t, err)
		dag := &ir.DAG{Name: ref.Name, Queue: "shared"}
		run, err := stores.DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), ref.ID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, run.Open(ctx))
		st := ir.InitialStatus(dag)
		st.Status, st.DAGRunID = ir.Queued, ref.ID
		require.NoError(t, run.Write(ctx, st))
		require.NoError(t, run.Close(ctx))
	}
	defPaths, err := persisfile.NamespaceStorePaths(cfg, namespace.DefaultName)
	require.NoError(t, err)
	defQueues := store.NewQueueStore(persisfile.NewNamespaceBackend(defPaths).Collection(persis.CollectionQueue))
	require.NoError(t, defQueues.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ref))
	items := mustItems(t, defQueues)
	require.Len(t, items, 1)
	// The killed attempt moved alpha's item, of the same ID, out of alpha's
	// own queue.
	_, err = server.QueueStore.Restore(ctx, "shared", items[0], created[0].ID, created[0].ID)
	require.NoError(t, err)

	_, err = serverQueuesPlanner(cfg, func() error { return nil })(ctx)
	require.NoError(t, err)
	moved, err := server.QueueStore.List(ctx, "shared")
	require.NoError(t, err)
	var namespaces []string
	for _, item := range moved {
		namespaces = append(namespaces, item.(queue.NamespaceItem).NamespaceID())
	}
	assert.ElementsMatch(t, []string{created[0].ID, created[1].ID}, namespaces)
	assert.Empty(t, mustItems(t, defQueues))
}
