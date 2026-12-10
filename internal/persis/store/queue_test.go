// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

func newQueueStore(t *testing.T) *store.QueueStore {
	t.Helper()
	return store.NewQueueStore(testutil.NewMemoryBackend().Collection("queue"))
}

func TestRetryAdmissionIdentity(t *testing.T) {
	root := t.TempDir()
	identity := queue.RetryAdmissionIdentity{ID: "resume-1", AttemptID: "attempt-1", QueuedAt: "2026-10-22T01:02:03.123456789Z"}
	ref := queueRef("dag", "run")
	var created atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			s := store.NewQueueStore(file.NewCollection(root))
			added, err := s.EnsureRetryAdmission(t.Context(), "main", queue.QueuePriorityLow, ref, identity)
			assert.NoError(t, err)
			if added {
				created.Add(1)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, created.Load())
	s := store.NewQueueStore(file.NewCollection(root))
	page, err := s.ListCursor(t.Context(), "main", "", 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, identity, *page.Items[0].(queue.RetryAdmissionItem).RetryAdmission())
	assert.Equal(t, ref, requireQueuedRef(t, page.Items[0]))

	changed := identity
	changed.AttemptID = "new-attempt"
	_, err = s.EnsureRetryAdmission(t.Context(), "main", queue.QueuePriorityLow, ref, changed)
	require.ErrorContains(t, err, "conflicts with existing item")
	_, err = s.EnsureRetryAdmission(t.Context(), "main", queue.QueuePriorityLow, queueRef("other", "run"), identity)
	require.ErrorContains(t, err, "conflicts with existing item")
	items, err := s.List(t.Context(), "main")
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, page.Items[0].ID(), items[0].ID())
	assert.Equal(t, identity, *items[0].(queue.RetryAdmissionItem).RetryAdmission())
}

func TestRetryAdmissionState(t *testing.T) {
	col := file.NewCollection(t.TempDir())
	s := store.NewQueueStore(col)
	identity := queue.RetryAdmissionIdentity{ID: "resume-has", AttemptID: "attempt-1", QueuedAt: "2026-10-22T01:02:03.123456789Z"}
	ref := queueRef("dag", "run")

	state, err := s.RetryAdmissionState(t.Context(), "main", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionAbsent, state)

	added, err := s.EnsureRetryAdmission(t.Context(), "main", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	require.True(t, added)

	state, err = s.RetryAdmissionState(t.Context(), "main", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionIndexed, state)
	// Repeated read exercises the cached queue read index path.
	state, err = s.RetryAdmissionState(t.Context(), "main", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionIndexed, state)

	// Mismatched identity or priority must report absent.
	other := identity
	other.AttemptID = "attempt-2"
	state, err = s.RetryAdmissionState(t.Context(), "main", queue.QueuePriorityHigh, ref, other)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionAbsent, state)
	state, err = s.RetryAdmissionState(t.Context(), "main", queue.QueuePriorityLow, ref, identity)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionAbsent, state)

	// Removing the queue index leaves the item present on disk but not indexed.
	require.NoError(t, col.Delete(t.Context(), "main/.queue-index"))
	state, err = s.RetryAdmissionState(t.Context(), "main", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionPresent, state)

	// Reconciling the index restores indexed state; deleting returns absent.
	added, err = s.EnsureRetryAdmission(t.Context(), "main", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	assert.False(t, added)
	state, err = s.RetryAdmissionState(t.Context(), "main", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionIndexed, state)

	items, err := s.List(t.Context(), "main")
	require.NoError(t, err)
	require.Len(t, items, 1)
	_, err = s.DeleteByItemIDs(t.Context(), "main", []string{items[0].ID()})
	require.NoError(t, err)
	state, err = s.RetryAdmissionState(t.Context(), "main", queue.QueuePriorityHigh, ref, identity)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionAbsent, state)
}

// A store that has read a queue's index must see an admission that another
// store, as another process is, indexes afterwards.
func TestRetryAdmissionStateSeesOtherStore(t *testing.T) {
	col := file.NewCollection(t.TempDir())
	reader, writer := store.NewQueueStore(col), store.NewQueueStore(col)
	first := queue.RetryAdmissionIdentity{ID: "resume-first", AttemptID: "attempt-1", QueuedAt: "2026-10-22T01:02:03.123456789Z"}
	second := queue.RetryAdmissionIdentity{ID: "resume-second", AttemptID: "attempt-1", QueuedAt: "2026-10-22T01:02:04.123456789Z"}

	_, err := writer.EnsureRetryAdmission(t.Context(), "main", queue.QueuePriorityHigh, queueRef("dag", "run-1"), first)
	require.NoError(t, err)
	state, err := reader.RetryAdmissionState(t.Context(), "main", queue.QueuePriorityHigh, queueRef("dag", "run-1"), first)
	require.NoError(t, err)
	require.Equal(t, queue.RetryAdmissionIndexed, state)

	_, err = writer.EnsureRetryAdmission(t.Context(), "main", queue.QueuePriorityHigh, queueRef("dag", "run-2"), second)
	require.NoError(t, err)
	state, err = reader.RetryAdmissionState(t.Context(), "main", queue.QueuePriorityHigh, queueRef("dag", "run-2"), second)
	require.NoError(t, err)
	assert.Equal(t, queue.RetryAdmissionIndexed, state)
}

func queueRef(name, id string) ir.DAGRunRef {
	return ir.NewDAGRunRef(name, id)
}

func requireQueuedRef(t *testing.T, item queue.QueuedItemData) ir.DAGRunRef {
	t.Helper()
	ref, err := item.Data()
	require.NoError(t, err)
	return *ref
}

func TestQueueStore_EnqueueListAndDequeue(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := newQueueStore(t)

	revision, err := s.Revision(ctx, "main")
	require.NoError(t, err)
	assert.Zero(t, revision)

	require.NoError(t, s.Enqueue(ctx, "main", queue.QueuePriorityLow, queueRef("dag-low", "run-low")))
	firstRevision, err := s.Revision(ctx, "main")
	require.NoError(t, err)
	assert.Positive(t, firstRevision)

	require.NoError(t, s.Enqueue(ctx, "main", queue.QueuePriorityHigh, queueRef("dag-high", "run-high")))
	secondRevision, err := s.Revision(ctx, "main")
	require.NoError(t, err)
	assert.Greater(t, secondRevision, firstRevision)
	stableRevision, err := s.Revision(ctx, "main")
	require.NoError(t, err)
	assert.Equal(t, secondRevision, stableRevision)

	n, err := s.Len(ctx, "main")
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	items, err := s.List(ctx, "main")
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, queueRef("dag-high", "run-high"), requireQueuedRef(t, items[0]))
	assert.Equal(t, queueRef("dag-low", "run-low"), requireQueuedRef(t, items[1]))

	deleted, err := s.DeleteByItemIDs(ctx, "main", []string{items[0].ID()})
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)
	thirdRevision, err := s.Revision(ctx, "main")
	require.NoError(t, err)
	assert.Greater(t, thirdRevision, secondRevision)

	items, err = s.List(ctx, "main")
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, queueRef("dag-low", "run-low"), requireQueuedRef(t, items[0]))

	deleted, err = s.DeleteByItemIDs(ctx, "main", []string{items[0].ID()})
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)
	revision, err = s.Revision(ctx, "main")
	require.NoError(t, err)
	assert.Zero(t, revision)
}

// A queue's summary counts its items, and its next in line is the
// high-priority item even when a low-priority one was queued first.
func TestQueueStore_Summaries(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := newQueueStore(t)
	require.NoError(t, s.Enqueue(ctx, "main", queue.QueuePriorityLow, queueRef("dag-low", "run-low")))
	beforeHigh := time.Now().UTC()
	require.NoError(t, s.Enqueue(ctx, "main", queue.QueuePriorityHigh, queueRef("dag-high", "run-high")))
	afterHigh := time.Now().UTC()
	require.NoError(t, s.Enqueue(ctx, "other", queue.QueuePriorityLow, queueRef("dag-other", "run-other")))

	summaries, err := s.Summaries(ctx)
	require.NoError(t, err)
	require.Len(t, summaries, 2)
	assert.Equal(t, "main", summaries[0].Name)
	assert.Equal(t, 2, summaries[0].Queued)
	assert.False(t, summaries[0].NextQueuedAt.Before(beforeHigh), "the high-priority item is next")
	assert.False(t, summaries[0].NextQueuedAt.After(afterHigh))
	next, err := s.GetByItemID(ctx, "main", summaries[0].Next)
	require.NoError(t, err)
	assert.Equal(t, queueRef("dag-high", "run-high"), requireQueuedRef(t, next))
	assert.Equal(t, "other", summaries[1].Name)
	assert.Equal(t, 1, summaries[1].Queued)

	items, err := s.List(ctx, "other")
	require.NoError(t, err)
	_, err = s.DeleteByItemIDs(ctx, "other", []string{items[0].ID()})
	require.NoError(t, err)
	summaries, err = s.Summaries(ctx)
	require.NoError(t, err)
	assert.Len(t, summaries, 1, "a queue with nothing queued is not summed up")
}

func TestQueueStore_GetByItemID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := newQueueStore(t)
	want := queueRef("dag", "run")
	require.NoError(t, s.Enqueue(ctx, "main", queue.QueuePriorityLow, want))
	items, err := s.List(ctx, "main")
	require.NoError(t, err)
	require.Len(t, items, 1)

	item, err := s.GetByItemID(ctx, "main", items[0].ID())
	require.NoError(t, err)
	assert.Equal(t, want, requireQueuedRef(t, item))

	_, err = s.GetByItemID(ctx, "main", "missing-item")
	assert.ErrorIs(t, err, queue.ErrQueueItemNotFound)
}

func TestQueueStore_EnqueueRejectsInvalidInputs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := newQueueStore(t)

	assert.ErrorContains(t, s.Enqueue(ctx, "", queue.QueuePriorityLow, queueRef("dag", "run")), "queue name is required")
	assert.ErrorContains(t, s.Enqueue(ctx, "main", queue.QueuePriorityLow, queueRef("", "run")), "dag-run reference is required")
	assert.ErrorContains(t, s.Enqueue(ctx, "main", queue.QueuePriorityLow, queueRef("dag", "")), "dag-run reference is required")
	assert.ErrorContains(t, s.Enqueue(ctx, "main", queue.QueuePriority(99), queueRef("dag", "run")), "invalid queue priority")
}

func TestQueueStore_ListCursor(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := newQueueStore(t)

	require.NoError(t, s.Enqueue(ctx, "cursor-q", queue.QueuePriorityHigh, queueRef("dag-high", "run-high")))
	require.NoError(t, s.Enqueue(ctx, "cursor-q", queue.QueuePriorityLow, queueRef("dag-low-1", "run-low-1")))
	require.NoError(t, s.Enqueue(ctx, "cursor-q", queue.QueuePriorityLow, queueRef("dag-low-2", "run-low-2")))

	firstPage, err := s.ListCursor(ctx, "cursor-q", "", 2)
	require.NoError(t, err)
	require.Len(t, firstPage.Items, 2)
	assert.True(t, firstPage.HasMore)
	assert.NotEmpty(t, firstPage.NextCursor)
	assert.Equal(t, queueRef("dag-high", "run-high"), requireQueuedRef(t, firstPage.Items[0]))
	assert.Equal(t, queueRef("dag-low-1", "run-low-1"), requireQueuedRef(t, firstPage.Items[1]))

	secondPage, err := s.ListCursor(ctx, "cursor-q", firstPage.NextCursor, 2)
	require.NoError(t, err)
	require.Len(t, secondPage.Items, 1)
	assert.False(t, secondPage.HasMore)
	assert.Empty(t, secondPage.NextCursor)
	assert.Equal(t, queueRef("dag-low-2", "run-low-2"), requireQueuedRef(t, secondPage.Items[0]))

	_, err = s.ListCursor(ctx, "cursor-q", "not-a-valid-cursor", 10)
	assert.ErrorIs(t, err, pagination.ErrInvalidCursor)
}

func TestQueueStore_ListCursorDecodesOnlyPageItems(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	queueName := "cursor-q"
	validFile := "item_high_20260101_000000_000000001Z_run-valid.json"
	invalidFile := "item_low_20260101_000000_000000002Z_run-invalid.json"
	validRaw := `{"fileName":"` + validFile + `","dagRun":{"name":"valid-dag","id":"run-valid"},"queuedAt":"2026-01-01T00:00:00.000000001Z"}`
	invalidRaw := `{"fileName":"` + invalidFile + `","dagRun":{"name":"","id":""},"queuedAt":"2026-01-01T00:00:00.000000002Z"}`

	queueDir := filepath.Join(root, queueName)
	require.NoError(t, os.MkdirAll(queueDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(queueDir, validFile), []byte(validRaw), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(queueDir, invalidFile), []byte(invalidRaw), 0o600))

	s := store.NewQueueStore(file.NewCollection(root))
	firstPage, err := s.ListCursor(ctx, queueName, "", 1)
	require.NoError(t, err)
	require.Len(t, firstPage.Items, 1)
	assert.True(t, firstPage.HasMore)
	assert.NotEmpty(t, firstPage.NextCursor)
	assert.Equal(t, queueRef("valid-dag", "run-valid"), requireQueuedRef(t, firstPage.Items[0]))

	secondPage, err := s.ListCursor(ctx, queueName, firstPage.NextCursor, 1)
	require.NoError(t, err)
	require.Len(t, secondPage.Items, 1)
	_, err = secondPage.Items[0].Data()
	require.ErrorContains(t, err, "invalid dag-run")
}

func TestQueueStore_FileLayoutCompatibility(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	s := store.NewQueueStore(file.NewCollection(root))

	require.NoError(t, s.Enqueue(ctx, "main", queue.QueuePriorityLow, queueRef("dag", "run-file-layout")))

	queueDir := filepath.Join(root, "main")
	entries, err := os.ReadDir(queueDir)
	require.NoError(t, err)

	var itemFile string
	itemNamePattern := regexp.MustCompile(`^item_low_\d{8}_\d{6}_\d{9}Z_run-file-layout\.json$`)
	for _, entry := range entries {
		if itemNamePattern.MatchString(entry.Name()) {
			itemFile = entry.Name()
		}
	}
	require.NotEmpty(t, itemFile, "queue item file should keep the existing file name")
	assert.FileExists(t, filepath.Join(queueDir, ".queue-index.json"))
	assert.NoFileExists(t, filepath.Join(queueDir, "_queue_index.json"))

	itemRaw, err := os.ReadFile(filepath.Join(queueDir, itemFile))
	require.NoError(t, err)
	var itemBody map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(itemRaw, &itemBody))
	assert.NotContains(t, itemBody, "encoding")
	assert.NotContains(t, itemBody, "data")
	assert.JSONEq(t, `"`+itemFile+`"`, string(itemBody["fileName"]))

	indexRaw, err := os.ReadFile(filepath.Join(queueDir, ".queue-index.json"))
	require.NoError(t, err)
	var indexBody struct {
		Low []string `json:"low"`
	}
	require.NoError(t, json.Unmarshal(indexRaw, &indexBody))
	assert.Equal(t, []string{itemFile}, indexBody.Low)
}

func TestQueueStore_DequeueByDAGRunIDAndDeleteByItemIDs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := newQueueStore(t)
	target := queueRef("dag-target", "run-target")
	other := queueRef("dag-other", "run-other")

	require.NoError(t, s.Enqueue(ctx, "main", queue.QueuePriorityLow, target))
	require.NoError(t, s.Enqueue(ctx, "main", queue.QueuePriorityHigh, target))
	require.NoError(t, s.Enqueue(ctx, "main", queue.QueuePriorityLow, other))

	removed, err := s.DequeueByDAGRunID(ctx, "main", target)
	require.NoError(t, err)
	require.Len(t, removed, 2)
	assert.Equal(t, target, requireQueuedRef(t, removed[0]))
	assert.Equal(t, target, requireQueuedRef(t, removed[1]))

	remaining, err := s.List(ctx, "main")
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	assert.Equal(t, other, requireQueuedRef(t, remaining[0]))

	deleted, err := s.DeleteByItemIDs(ctx, "main", []string{remaining[0].ID(), "missing-item"})
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)

	n, err := s.Len(ctx, "main")
	require.NoError(t, err)
	assert.Zero(t, n)

	_, err = s.DequeueByDAGRunID(ctx, "main", target)
	assert.ErrorIs(t, err, queue.ErrQueueItemNotFound)
}

func TestQueueStore_DeleteByItemIDsNormalizesFilePaths(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := newQueueStore(t)

	require.NoError(t, s.Enqueue(ctx, "main", queue.QueuePriorityLow, queueRef("dag", "run")))
	items, err := s.List(ctx, "main")
	require.NoError(t, err)
	require.Len(t, items, 1)

	deleted, err := s.DeleteByItemIDs(ctx, "main", []string{
		filepath.Join("ignored", items[0].ID()+".json"),
		" ",
	})
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)

	n, err := s.Len(ctx, "main")
	require.NoError(t, err)
	assert.Zero(t, n)
}

func TestQueueStore_DeleteByItemIDsRemovesInvalidItemRecords(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	queueName := "invalid-q"
	itemID := "item_high_20260101_000000_000000001Z_run-invalid"
	itemFile := itemID + ".json"
	raw := `{"fileName":"` + itemFile + `","dagRun":{"name":"","id":""},"queuedAt":"2026-01-01T00:00:00.000000001Z"}`

	itemPath := filepath.Join(root, queueName, itemFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(itemPath), 0o750))
	require.NoError(t, os.WriteFile(itemPath, []byte(raw), 0o600))

	s := store.NewQueueStore(file.NewCollection(root))
	deleted, err := s.DeleteByItemIDs(ctx, queueName, []string{itemID, "missing-item"})
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)
	assert.NoFileExists(t, itemPath)
}

func TestQueueStore_ListSurfacesInvalidItemRecords(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	queueName := "invalid-q"
	itemFile := "item_high_20260101_000000_000000001Z_run-invalid.json"
	raw := `{"fileName":"` + itemFile + `","dagRun":{"name":"","id":""},"queuedAt":"2026-01-01T00:00:00.000000001Z"}`

	itemPath := filepath.Join(root, queueName, itemFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(itemPath), 0o750))
	require.NoError(t, os.WriteFile(itemPath, []byte(raw), 0o600))

	s := store.NewQueueStore(file.NewCollection(root))
	items, err := s.List(ctx, queueName)
	require.NoError(t, err)
	require.Len(t, items, 1)
	_, err = items[0].Data()
	require.ErrorContains(t, err, "invalid dag-run")
}

func TestQueueStore_ListSurfacesUnreadableItemRecords(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	queueName := "invalid-q"
	itemFile := "item_high_20260101_000000_000000001Z_run-invalid.json"

	itemPath := filepath.Join(root, queueName, itemFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(itemPath), 0o750))
	require.NoError(t, os.WriteFile(itemPath, []byte(`{`), 0o600))

	s := store.NewQueueStore(file.NewCollection(root))
	items, err := s.List(ctx, queueName)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "item_high_20260101_000000_000000001Z_run-invalid", items[0].ID())
	_, err = items[0].Data()
	require.ErrorContains(t, err, "corrupt record")
}

func TestQueueStore_QueueWatcher(t *testing.T) {
	t.Parallel()

	s := newQueueStore(t)
	assert.NotNil(t, s.QueueWatcher(context.Background()))
}

func TestQueueStore_AllQueueListAndListByDAGName(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := newQueueStore(t)

	require.NoError(t, s.Enqueue(ctx, "queue-a", queue.QueuePriorityLow, queueRef("dag-shared", "run-a-low")))
	require.NoError(t, s.Enqueue(ctx, "queue-b", queue.QueuePriorityHigh, queueRef("dag-other", "run-b-high")))
	require.NoError(t, s.Enqueue(ctx, "queue-a", queue.QueuePriorityHigh, queueRef("dag-shared", "run-a-high")))

	queues, err := s.QueueList(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"queue-a", "queue-b"}, queues)

	byDAG, err := s.ListByDAGName(ctx, "queue-a", "dag-shared")
	require.NoError(t, err)
	require.Len(t, byDAG, 2)
	assert.Equal(t, queueRef("dag-shared", "run-a-high"), requireQueuedRef(t, byDAG[0]))
	assert.Equal(t, queueRef("dag-shared", "run-a-low"), requireQueuedRef(t, byDAG[1]))

	none, err := s.ListByDAGName(ctx, "queue-a", "missing-dag")
	require.NoError(t, err)
	assert.Empty(t, none)

	all, err := s.All(ctx)
	require.NoError(t, err)
	require.Len(t, all, 3)
	assert.Equal(t, queueRef("dag-shared", "run-a-high"), requireQueuedRef(t, all[0]))
	assert.Equal(t, queueRef("dag-other", "run-b-high"), requireQueuedRef(t, all[1]))
	assert.Equal(t, queueRef("dag-shared", "run-a-low"), requireQueuedRef(t, all[2]))
}

func TestQueueStore_ConcurrentDeleteByItemIDHasOneWinner(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	stores := []*store.QueueStore{
		store.NewQueueStore(file.NewCollection(root)),
		store.NewQueueStore(file.NewCollection(root)),
	}
	require.NoError(t, stores[0].Enqueue(ctx, "main", queue.QueuePriorityHigh, queueRef("dag", "run")))
	items, err := stores[0].List(ctx, "main")
	require.NoError(t, err)
	require.Len(t, items, 1)

	var deleted atomic.Int32
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			count, err := stores[i%len(stores)].DeleteByItemIDs(ctx, "main", []string{items[0].ID()})
			if err != nil {
				errs <- err
				return
			}
			deleted.Add(int32(count))
		})
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, int32(1), deleted.Load())
	page, err := stores[0].ListCursor(ctx, "main", "", 1)
	require.NoError(t, err)
	assert.Empty(t, page.Items)
}

func TestQueueStore_ConcurrentEnqueuePreservesIndex(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	stores := []*store.QueueStore{
		store.NewQueueStore(file.NewCollection(root)),
		store.NewQueueStore(file.NewCollection(root)),
	}

	const itemCount = 16
	errCh := make(chan error, itemCount)
	var wg sync.WaitGroup
	for i := range itemCount {
		wg.Go(func() {
			errCh <- stores[i%len(stores)].Enqueue(
				ctx,
				"main",
				queue.QueuePriority(i%2),
				queueRef("dag", fmt.Sprintf("run-%02d", i)),
			)
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	page, err := stores[0].ListCursor(ctx, "main", "", itemCount)
	require.NoError(t, err)
	assert.Len(t, page.Items, itemCount)
	assert.False(t, page.HasMore)
}

func TestQueueStore_ReadsFileQueueItems(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	queueName := "file-q"
	itemFile := "item_high_20260101_000000_000000001Z_run-file.json"
	queuedAt := time.Date(2026, 1, 1, 0, 0, 0, 1, time.UTC)
	raw := `{"fileName":"` + itemFile + `","dagRun":{"name":"file-dag","id":"run-file"},"queuedAt":"` + queuedAt.Format(time.RFC3339Nano) + `"}`

	itemPath := filepath.Join(root, queueName, itemFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(itemPath), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, queueName, ".queue-index.json"), []byte(`{"version":1,"high":["`+itemFile+`"]}`), 0o600))
	require.NoError(t, os.WriteFile(itemPath, []byte(raw), 0o600))

	s := store.NewQueueStore(file.NewCollection(root))
	items, err := s.List(ctx, queueName)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "item_high_20260101_000000_000000001Z_run-file", items[0].ID())
	assert.Equal(t, queueRef("file-dag", "run-file"), requireQueuedRef(t, items[0]))

	deleted, err := s.DeleteByItemIDs(ctx, queueName, []string{items[0].ID()})
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)
	assert.NoFileExists(t, itemPath)
}

func TestQueueStore_RejectsInvalidQueueNames(t *testing.T) {
	t.Parallel()
	s := newQueueStore(t)
	require.NoError(t, s.Enqueue(t.Context(), "foo..bar", queue.QueuePriorityHigh, queueRef("foo..bar", "r0")))
	require.ErrorIs(t, s.Enqueue(t.Context(), "..", queue.QueuePriorityHigh, queueRef("dag", "r0")), ir.ErrQueueNameInvalidChars)
	require.ErrorIs(t, s.Enqueue(t.Context(), "../escape", queue.QueuePriorityHigh, queueRef("dag", "r1")), ir.ErrQueueNameInvalidChars)
	require.ErrorIs(t, s.Enqueue(t.Context(), "bench-${params.VIN}", queue.QueuePriorityHigh, queueRef("dag", "r2")), ir.ErrQueueNameUnresolved)
}
