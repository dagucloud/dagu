// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

func TestQueueCursorHelpersRejectInvalidState(t *testing.T) {
	t.Parallel()

	items := []*queueItem{{id: "item-a"}, {id: "item-b"}}

	assert.Empty(t, encodeQueueCursor("queue-a", 0, ""))

	raw := encodeQueueCursor("queue-a", 1, "item-a")
	_, err := decodeQueueCursor("queue-b", raw)
	assert.ErrorIs(t, err, pagination.ErrInvalidCursor)

	start, err := resolveQueueCursorStart(items, queueReadCursor{Offset: 99, AfterItemID: "item-a"})
	require.NoError(t, err)
	assert.Equal(t, 1, start)

	_, err = resolveQueueCursorStart(items, queueReadCursor{Offset: -1})
	assert.ErrorIs(t, err, pagination.ErrInvalidCursor)

	_, err = resolveQueueCursorStart(items, queueReadCursor{Offset: 1})
	assert.ErrorIs(t, err, pagination.ErrInvalidCursor)

	_, err = resolveQueueCursorStart(items, queueReadCursor{Offset: 2, AfterItemID: "missing"})
	assert.ErrorIs(t, err, pagination.ErrInvalidCursor)
}

func TestQueueItemHelpersHandleInvalidRecords(t *testing.T) {
	t.Parallel()

	var nilItem *queueItem
	assert.Empty(t, nilItem.ID())
	_, err := nilItem.Data()
	assert.ErrorContains(t, err, "queue item is nil")

	_, err = queueItemFromRecord(nil)
	assert.ErrorContains(t, err, "nil record")

	_, err = queueItemFromRecord(&persis.Record{ID: "item_without_queue"})
	assert.ErrorContains(t, err, "invalid record ID")

	now := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	data, err := persis.Encode(queueItemPayload{
		FileName: "bad-name.json",
		DAGRun:   ir.DAGRunRef{},
		QueuedAt: now,
	})
	require.NoError(t, err)

	item, err := queueItemFromRecord(&persis.Record{
		ID:        "queue-a/item_low_20260102_030405_000000006Z_run",
		Data:      data,
		CreatedAt: now,
	})
	require.NoError(t, err)
	_, err = item.Data()
	assert.ErrorContains(t, err, "invalid dag-run")
}

func TestQueueItemMetadataAndNormalization(t *testing.T) {
	t.Parallel()

	fallback := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)

	priority, queuedAt := queueItemMetadata("item_high_20260102_030405_000000007Z_run", fallback)
	assert.Equal(t, queue.QueuePriorityHigh, priority)
	assert.Equal(t, time.Date(2026, 1, 2, 3, 4, 5, 7, time.UTC), queuedAt)

	priority, queuedAt = queueItemMetadata("not-a-queue-item", fallback)
	assert.Equal(t, queue.QueuePriorityLow, priority)
	assert.Equal(t, fallback, queuedAt)

	assert.Equal(t, "item.json.bak", normalizeQueueItemID("ignored/item.json.bak"))
	assert.Empty(t, normalizeQueueItemID(""))
}

func TestPollingQueueWatcherPublishesAndStops(t *testing.T) {
	t.Parallel()

	var state atomic.Int64
	initialSnapshot := make(chan struct{})
	var initialSnapshotOnce sync.Once
	watcher := newPollingQueueWatcher(time.Millisecond, func(context.Context) (string, error) {
		initialSnapshotOnce.Do(func() {
			close(initialSnapshot)
		})
		return strconv.FormatInt(state.Load(), 10), nil
	})
	//nolint:staticcheck // The watcher accepts nil and normalizes it to context.Background.
	notifyCh, err := watcher.Start(nil)
	require.NoError(t, err)
	<-initialSnapshot
	state.Store(1)

	select {
	case <-notifyCh:
	case <-time.After(100 * time.Millisecond):
		require.FailNow(t, "queue watcher did not publish")
	}

	done := make(chan struct{})
	go func() {
		//nolint:staticcheck // Stop also accepts nil and normalizes it to context.Background.
		watcher.Stop(nil)
		watcher.Stop(context.Background())
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		require.FailNow(t, "queue watcher did not stop")
	}
}

func TestPollingQueueWatcherUsesDefaultInterval(t *testing.T) {
	t.Parallel()

	watcher := newPollingQueueWatcher(0, nil)
	assert.Equal(t, queuePollInterval, watcher.interval)
}

func TestQueueStoreCreateQueueItemSkipsExistingTimestamp(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	queueName := "main"
	dagRun := ir.NewDAGRunRef("dag", "run-same")
	priority := queue.QueuePriorityLow
	start := time.Date(2026, 1, 1, 0, 0, 0, 1, time.UTC)

	s := NewQueueStore(testutil.NewMemoryBackend().Collection("queue"))
	firstID := newQueueItemID(priority, dagRun.ID, start)
	data, err := persis.Encode(queueItemPayload{
		FileName: firstID + ".json",
		DAGRun:   dagRun,
		QueuedAt: start,
	})
	require.NoError(t, err)
	require.NoError(t, s.col.Create(ctx, &persis.Record{
		ID:        queueRecordID(queueName, firstID),
		Data:      data,
		CreatedAt: start,
		UpdatedAt: start,
	}))

	gotID, err := s.createQueueItem(ctx, queueName, priority, dagRun, "", nil, start)
	require.NoError(t, err)

	wantQueuedAt := start.Add(time.Nanosecond)
	assert.Equal(t, newQueueItemID(priority, dagRun.ID, wantQueuedAt), gotID)
}

// A restore that stopped after writing its item but before indexing it is
// finished by the next restore of that item, so a scan finds it.
func TestServerQueueRestoreIndexesWrittenItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend := testutil.NewMemoryBackend()
	source := NewQueueStore(backend.Collection("source"))
	require.NoError(t, source.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", "run-1")))
	items, err := source.List(ctx, "shared")
	require.NoError(t, err)
	server := NewServerQueueStore(backend.Collection("server"))
	_, err = server.Revision(ctx, "shared") // builds the empty index
	require.NoError(t, err)

	from := items[0].(*queueItem)
	data, err := persis.Encode(queueItemPayload{FileName: from.id + ".json", DAGRun: from.dagRun, QueuedAt: from.queuedAt, Namespace: "p1"})
	require.NoError(t, err)
	require.NoError(t, server.col.Create(ctx, &persis.Record{ID: queueRecordID("shared", from.id), Data: data, CreatedAt: from.queuedAt, UpdatedAt: from.queuedAt}))

	created, err := server.Restore(ctx, "shared", items[0], "p1", "")
	require.NoError(t, err)
	assert.False(t, created)
	page, err := server.ListCursor(ctx, "shared", "", 10)
	require.NoError(t, err)
	assert.Len(t, page.Items, 1)
}

// Two namespaces' stores can hold items of one ID: the same run ID queued
// at the same instant. Each keeps its own item in the shared store, and
// restoring either again writes nothing new.
func TestServerQueueRestoreKeepsCollidingItems(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := NewServerQueueStore(testutil.NewMemoryBackend().Collection("server"))
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	ref := ir.NewDAGRunRef("etl", "slot-1")
	item := &queueItem{id: newQueueItemID(queue.QueuePriorityHigh, ref.ID, at), priority: queue.QueuePriorityHigh, queuedAt: at, dagRun: ref}

	for _, namespace := range []string{"", "p1", "", "p1"} {
		_, err := server.Restore(ctx, "shared", item, namespace, namespace)
		require.NoError(t, err)
	}
	items, err := server.List(ctx, "shared")
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.ElementsMatch(t, []string{"", "p1"}, []string{items[0].(*queueItem).namespace, items[1].(*queueItem).namespace})
}

// An index refuses an item it already holds, in either priority's line.
func TestQueueIndexRefusesHeldItem(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	high := newQueueItemID(queue.QueuePriorityHigh, "run-1", at)
	low := newQueueItemID(queue.QueuePriorityLow, "run-2", at)
	idx := newQueueReadIndex()
	require.True(t, idx.append(queue.QueuePriorityLow, low, "", ir.NewDAGRunRef("etl", "run-2")))
	require.True(t, idx.append(queue.QueuePriorityHigh, high, "", ir.NewDAGRunRef("etl", "run-1")))

	assert.False(t, idx.append(queue.QueuePriorityHigh, high, "p1", ir.NewDAGRunRef("etl", "run-1")))
	assert.False(t, idx.append(queue.QueuePriorityLow, high, "", ir.NewDAGRunRef("etl", "run-1")))
	assert.False(t, idx.appendUnattributed(queue.QueuePriorityLow, low+".json"))
	assert.Equal(t, 2, idx.total())
}

// A store's first read of a queue finds, in its place in line, an item that a
// writer stopped before indexing.
func TestQueueCursorFindsUnindexedItem(t *testing.T) {
	t.Parallel()
	col := testutil.NewMemoryBackend().Collection("queue")
	require.NoError(t, NewQueueStore(col).Enqueue(t.Context(), "main", queue.QueuePriorityLow, ir.NewDAGRunRef("etl", "first")))
	enqueueUnindexed(t, col, "main", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", "second"))

	assert.Equal(t, []string{"second", "first"}, queuedRunIDs(t, NewQueueStore(col), "main"))
}

// A store that read a queue before a writer stopped short of indexing an item
// finds the item once the index check interval passes, without a restart.
func TestQueueCursorFindsUnindexedItemLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		col := testutil.NewMemoryBackend().Collection("queue")
		reader := NewQueueStore(col)
		require.NoError(t, reader.Enqueue(t.Context(), "main", queue.QueuePriorityLow, ir.NewDAGRunRef("etl", "first")))
		require.Equal(t, []string{"first"}, queuedRunIDs(t, reader, "main"))
		enqueueUnindexed(t, col, "main", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", "second"))

		time.Sleep(queueIndexCheckInterval)
		assert.Equal(t, []string{"second", "first"}, queuedRunIDs(t, reader, "main"))
	})
}

// enqueueUnindexed writes the item of the run as a writer that stops before
// indexing it leaves it: the queue's index stays as it was.
func enqueueUnindexed(t *testing.T, col persis.Collection, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef) {
	t.Helper()
	_, err := NewQueueStore(col).createQueueItem(t.Context(), name, priority, dagRun, "", nil, time.Now().UTC())
	require.NoError(t, err)
}

// queuedRunIDs returns the IDs of the runs that the store lists in the named
// queue, in line.
func queuedRunIDs(t *testing.T, s *QueueStore, name string) []string {
	t.Helper()
	page, err := s.ListCursor(t.Context(), name, "", 10)
	require.NoError(t, err)
	ids := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		ref, err := item.Data()
		require.NoError(t, err)
		ids = append(ids, ref.ID)
	}
	return ids
}
