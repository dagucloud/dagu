// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

const (
	queueCursorVersion       = 1
	queueDateTimeUTC         = "20060102_150405"
	queueItemIDMaxCollisions = 1000
	queuePollInterval        = 2 * time.Second
)

var (
	_ queue.QueueStore          = (*QueueStore)(nil)
	_ queue.Summarizer          = (*QueueStore)(nil)
	_ queue.RetryAdmissionStore = (*QueueStore)(nil)
	_ queue.ResumeWatchStore    = (*QueueStore)(nil)
)

// QueueStore implements [queue.QueueStore] on top of a [persis.Collection].
// Records are keyed as "{queueName}/{itemID}", while item IDs exposed through
// queue.QueuedItemData intentionally stay as "{itemID}" for caller compatibility.
type QueueStore struct {
	col     persis.Collection
	indices map[string]*queueReadIndexCache
	// indexCheckedAt holds, by name of a queue with items, when the store
	// last found the queue's index to list exactly the queue's items.
	indexCheckedAt map[string]time.Time
	mu             sync.Mutex
	// namespaces is set in a store that keeps every namespace's items, whose
	// indexes record each item's namespace.
	namespaces bool
}

// NewQueueStore creates a QueueStore backed by col.
func NewQueueStore(col persis.Collection) *QueueStore {
	return &QueueStore{
		col:            col,
		indices:        make(map[string]*queueReadIndexCache),
		indexCheckedAt: make(map[string]time.Time),
	}
}

// Enqueue adds a DAG-run reference to the named queue.
func (s *QueueStore) Enqueue(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef) error {
	_, err := s.enqueue(ctx, name, priority, dagRun, "", nil)
	return err
}

// EnqueueResumeWatch adds a resume watch of a DAG-run to the named queue.
func (s *QueueStore) EnqueueResumeWatch(ctx context.Context, name string, dagRun ir.DAGRunRef, watch queue.ResumeWatch) (string, error) {
	return s.enqueue(ctx, name, queue.QueuePriorityHigh, dagRun, "", &watch)
}

// enqueue adds a run of the namespace with the given ID to the named queue,
// or watch of the run when it is set, and returns the item's ID.
func (s *QueueStore) enqueue(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef, namespace string, watch *queue.ResumeWatch) (string, error) {
	if name == "" {
		return "", fmt.Errorf("queue store: queue name is required")
	}
	if err := ir.ValidateQueueName(name); err != nil {
		return "", fmt.Errorf("queue store: %w", err)
	}
	if dagRun.Name == "" || dagRun.ID == "" {
		return "", fmt.Errorf("queue store: dag-run reference is required")
	}
	if priority != queue.QueuePriorityHigh && priority != queue.QueuePriorityLow {
		return "", fmt.Errorf("queue store: invalid queue priority %d", priority)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	itemID, err := s.createQueueItem(ctx, name, priority, dagRun, namespace, watch, time.Now().UTC())
	if err != nil {
		return "", err
	}
	s.addQueueIndexItemLocked(ctx, name, priority, itemID, namespace, dagRun)
	return itemID, nil
}

// EnsureRetryAdmission creates a deterministic item with an atomic Create,
// preserving the existing queue format and priority/time ordering. Reopening
// the store or racing another publisher cannot create a second item.
func (s *QueueStore) EnsureRetryAdmission(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef, identity queue.RetryAdmissionIdentity) (bool, error) {
	return s.ensureRetryAdmission(ctx, name, priority, dagRun, identity, "")
}

// ensureRetryAdmission is EnsureRetryAdmission for a run of the namespace with
// the given ID. The namespace takes part in the item's ID, so two namespaces'
// runs of one identity get two items.
func (s *QueueStore) ensureRetryAdmission(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef, identity queue.RetryAdmissionIdentity, namespace string) (bool, error) {
	if name == "" || dagRun.Name == "" || dagRun.ID == "" || identity.ID == "" || identity.AttemptID == "" {
		return false, errors.New("queue store: incomplete retry admission identity")
	}
	if err := ir.ValidateQueueName(name); err != nil {
		return false, fmt.Errorf("queue store: %w", err)
	}
	if priority != queue.QueuePriorityHigh && priority != queue.QueuePriorityLow {
		return false, fmt.Errorf("queue store: invalid queue priority %d", priority)
	}
	queuedAt, err := time.Parse(time.RFC3339Nano, identity.QueuedAt)
	if err != nil {
		return false, fmt.Errorf("queue store: invalid admission time: %w", err)
	}
	itemID := retryAdmissionItemID(priority, identity.ID, namespace, queuedAt)
	payload := queueItemPayload{FileName: itemID + ".json", DAGRun: dagRun, QueuedAt: queuedAt, Admission: &identity, Namespace: namespace}
	data, err := persis.Encode(payload)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	recordID := queueRecordID(name, itemID)
	err = s.col.Create(ctx, &persis.Record{ID: recordID, Data: data, CreatedAt: queuedAt, UpdatedAt: queuedAt})
	created := err == nil
	if errors.Is(err, persis.ErrConflict) {
		record, readErr := s.col.Get(ctx, recordID)
		if readErr != nil {
			return false, readErr
		}
		var existing queueItemPayload
		if err := persis.Decode(record, &existing); err != nil {
			return false, err
		}
		if existing.FileName != payload.FileName || existing.DAGRun != dagRun || existing.Namespace != namespace ||
			!existing.QueuedAt.Equal(queuedAt) || existing.Admission == nil || *existing.Admission != identity {
			return false, errors.New("queue store: retry admission identity conflicts with existing item")
		}
	} else if err != nil {
		return false, err
	}
	// Reconcile the index even when a previous publisher stopped after Create.
	if err := s.mutateQueueIndexLocked(ctx, name, func(idx *queueReadIndex) bool {
		return idx.append(priority, itemID, namespace, dagRun)
	}); err != nil {
		return false, fmt.Errorf("queue store: index retry admission: %w", err)
	}
	return created, nil
}

// RetryAdmissionState reports whether the deterministic item for identity
// exists and is listed in the named queue's read index.
func (s *QueueStore) RetryAdmissionState(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef, identity queue.RetryAdmissionIdentity) (queue.RetryAdmissionState, error) {
	return s.retryAdmissionState(ctx, name, priority, dagRun, identity, "")
}

// retryAdmissionState is RetryAdmissionState for a run of the namespace with the
// given ID. It performs read-only lookups without rebuilding or mutating
// stored queue state.
func (s *QueueStore) retryAdmissionState(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef, identity queue.RetryAdmissionIdentity, namespace string) (queue.RetryAdmissionState, error) {
	if s == nil || name == "" || dagRun.Name == "" || dagRun.ID == "" || identity.ID == "" || identity.AttemptID == "" {
		return queue.RetryAdmissionAbsent, nil
	}
	if priority != queue.QueuePriorityHigh && priority != queue.QueuePriorityLow {
		return queue.RetryAdmissionAbsent, nil
	}
	queuedAt, err := time.Parse(time.RFC3339Nano, identity.QueuedAt)
	if err != nil {
		return queue.RetryAdmissionAbsent, nil
	}
	itemID := retryAdmissionItemID(priority, identity.ID, namespace, queuedAt)
	rec, err := s.col.Get(ctx, queueRecordID(name, itemID))
	if errors.Is(err, persis.ErrNotFound) {
		return queue.RetryAdmissionAbsent, nil
	}
	if err != nil {
		return queue.RetryAdmissionAbsent, err
	}
	var existing queueItemPayload
	if err := persis.Decode(rec, &existing); err != nil {
		return queue.RetryAdmissionAbsent, err
	}
	if existing.FileName != itemID+".json" || existing.DAGRun != dagRun || existing.Namespace != namespace ||
		!existing.QueuedAt.Equal(queuedAt) || existing.Admission == nil || *existing.Admission != identity {
		return queue.RetryAdmissionAbsent, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, ok, err := s.loadQueueIndexLocked(ctx, name)
	if err != nil && !errors.Is(err, persis.ErrCorrupt) {
		return queue.RetryAdmissionPresent, err
	}
	if err == nil && ok && idx.findItemOffset(itemID) >= 0 {
		return queue.RetryAdmissionIndexed, nil
	}
	return queue.RetryAdmissionPresent, nil
}

// retryAdmissionItemID returns the ID of the item of a retry admission of
// the namespace with the given ID.
func retryAdmissionItemID(priority queue.QueuePriority, identityID, namespace string, queuedAt time.Time) string {
	key := identityID
	if namespace != "" {
		key = namespace + "\x00" + identityID
	}
	return newQueueItemID(priority, fmt.Sprintf("%x", sha256.Sum256([]byte(key))), queuedAt)
}

func (s *QueueStore) createQueueItem(
	ctx context.Context,
	name string,
	priority queue.QueuePriority,
	dagRun ir.DAGRunRef,
	namespace string,
	watch *queue.ResumeWatch,
	start time.Time,
) (string, error) {
	start = start.UTC()
	for attempt := range queueItemIDMaxCollisions {
		queuedAt := start.Add(time.Duration(attempt) * time.Nanosecond)
		itemID := newQueueItemID(priority, dagRun.ID, queuedAt)
		data, err := persis.Encode(queueItemPayload{
			FileName:  itemID + ".json",
			DAGRun:    dagRun,
			QueuedAt:  queuedAt,
			Watch:     watch,
			Namespace: namespace,
		})
		if err != nil {
			return "", fmt.Errorf("queue store: encode item: %w", err)
		}
		err = s.col.Create(ctx, &persis.Record{
			ID:        queueRecordID(name, itemID),
			Data:      data,
			CreatedAt: queuedAt,
			UpdatedAt: queuedAt,
		})
		if err == nil {
			return itemID, nil
		}
		if !errors.Is(err, persis.ErrConflict) {
			return "", err
		}
	}
	return "", fmt.Errorf("queue store: could not allocate unique item ID for dag-run %q", dagRun.ID)
}

// DequeueByDAGRunID removes all queued items matching dagRun from the named queue.
func (s *QueueStore) DequeueByDAGRunID(ctx context.Context, name string, dagRun ir.DAGRunRef) ([]queue.QueuedItemData, error) {
	return s.dequeueRun(ctx, name, dagRun, func(*queueItem) bool { return true })
}

// dequeueRun removes the items of dagRun in the named queue that match
// accepts.
func (s *QueueStore) dequeueRun(ctx context.Context, name string, dagRun ir.DAGRunRef, accepts func(*queueItem) bool) ([]queue.QueuedItemData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	items, err := s.listQueue(ctx, name)
	if err != nil {
		return nil, err
	}

	removed := make([]queue.QueuedItemData, 0)
	removedIDs := make([]string, 0)
	for _, item := range items {
		if item.dataErr != nil || item.dagRun != dagRun || !accepts(item) {
			continue
		}
		// The record deleted is the one matched, so an item that took the
		// ID meanwhile stays.
		deleted, err := s.deleteQueueRecordIf(ctx, item.recordID, func(rec *persis.Record) bool {
			current, err := queueItemFromRecord(rec)
			return err == nil && current.dataErr == nil && current.dagRun == dagRun && accepts(current)
		})
		if err != nil {
			return nil, err
		}
		if !deleted {
			continue
		}
		removed = append(removed, item)
		removedIDs = append(removedIDs, item.ID())
	}
	if len(removed) == 0 {
		return nil, queue.ErrQueueItemNotFound
	}
	s.removeQueueIndexItemsLocked(ctx, name, removedIDs...)
	return removed, nil
}

// DeleteByItemIDs removes exact queue item IDs from the named queue.
func (s *QueueStore) DeleteByItemIDs(ctx context.Context, name string, itemIDs []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	deleted := 0
	deletedIDs := make([]string, 0, len(itemIDs))
	for _, itemID := range itemIDs {
		itemID = normalizeQueueItemID(itemID)
		if itemID == "" {
			continue
		}
		recordID := queueRecordID(name, itemID)
		ok, err := s.deleteQueueRecord(ctx, recordID)
		if err != nil {
			return deleted, err
		}
		if ok {
			deleted++
			deletedIDs = append(deletedIDs, itemID)
		}
	}
	s.removeQueueIndexItemsLocked(ctx, name, deletedIDs...)
	return deleted, nil
}

// Len returns the number of queued items in the named queue.
func (s *QueueStore) Len(ctx context.Context, name string) (int, error) {
	items, err := s.listQueue(ctx, name)
	if err != nil {
		return 0, err
	}
	return len(items), nil
}

// List returns all queued items in the named queue.
func (s *QueueStore) List(ctx context.Context, name string) ([]queue.QueuedItemData, error) {
	items, err := s.listQueue(ctx, name)
	if err != nil {
		return nil, err
	}
	return queueItemsAsData(items), nil
}

// GetByItemID returns an exact queued item from the named queue.
func (s *QueueStore) GetByItemID(ctx context.Context, name, itemID string) (queue.QueuedItemData, error) {
	itemID = normalizeQueueItemID(itemID)
	if name == "" || itemID == "" {
		return nil, queue.ErrQueueItemNotFound
	}

	recordID := queueRecordID(name, itemID)
	rec, err := s.col.Get(ctx, recordID)
	if errors.Is(err, persis.ErrNotFound) {
		return nil, queue.ErrQueueItemNotFound
	}
	if err != nil {
		return invalidQueueItemFromRecordID(recordID, err)
	}
	return queueItemFromRecord(rec)
}

// ListCursor returns one forward-only page of queued items.
func (s *QueueStore) ListCursor(ctx context.Context, name, cursor string, limit int) (pagination.CursorResult[queue.QueuedItemData], error) {
	if limit <= 0 {
		limit = 1
	}
	decoded, err := decodeQueueCursor(name, cursor)
	if err != nil {
		return pagination.CursorResult[queue.QueuedItemData]{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listCursorLocked(ctx, name, decoded, limit)
}

// Revision returns the current ordered membership revision of the named queue.
func (s *QueueStore) Revision(ctx context.Context, name string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx, err := s.loadOrRebuildQueueIndexLocked(ctx, name)
	if err != nil {
		return 0, err
	}
	if idx.total() == 0 {
		return 0, nil
	}
	return idx.Revision, nil
}

// All returns all queued items across all queues.
func (s *QueueStore) All(ctx context.Context) ([]queue.QueuedItemData, error) {
	items, err := s.listAllQueueItems(ctx, persis.ListQuery{})
	if err != nil {
		return nil, err
	}
	return queueItemsAsData(items), nil
}

// ListByDAGName returns all items in a queue for a DAG name.
func (s *QueueStore) ListByDAGName(ctx context.Context, name, dagName string) ([]queue.QueuedItemData, error) {
	items, err := s.listQueue(ctx, name)
	if err != nil {
		return nil, err
	}
	filtered := make([]*queueItem, 0, len(items))
	for _, item := range items {
		if item.dataErr != nil {
			continue
		}
		if item.dagRun.Name == dagName {
			filtered = append(filtered, item)
		}
	}
	return queueItemsAsData(filtered), nil
}

// QueueList lists queue names that currently have at least one item record.
func (s *QueueStore) QueueList(ctx context.Context) ([]string, error) {
	ids, err := s.queueRecordIDs(ctx, "")
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{})
	for _, id := range ids {
		queueName, ok := queueNameFromItemRecordID(id)
		if ok {
			seen[queueName] = struct{}{}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// Summaries sums up the queues that hold queued items, in name order, from
// the items' IDs alone. The next item in line is the first by ID: IDs
// order high priority first, and each priority by when it was queued.
func (s *QueueStore) Summaries(ctx context.Context) ([]queue.Summary, error) {
	ids, err := s.queueRecordIDs(ctx, "")
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int)
	next := make(map[string]string)
	for _, id := range ids {
		name, itemID, ok := splitQueueRecordID(id)
		if !ok || !strings.HasPrefix(itemID, "item_") {
			continue
		}
		counts[name]++
		if first, seen := next[name]; !seen || itemID < first {
			next[name] = itemID
		}
	}
	summaries := make([]queue.Summary, 0, len(counts))
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		_, queuedAt := queueItemMetadata(next[name], time.Time{})
		summaries = append(summaries, queue.Summary{Name: name, Queued: counts[name], Next: next[name], NextQueuedAt: queuedAt})
	}
	return summaries, nil
}

// QueueWatcher returns a backend-neutral polling watcher.
func (s *QueueStore) QueueWatcher(ctx context.Context) queue.QueueWatcher {
	return newPollingQueueWatcher(queuePollInterval, func(watchCtx context.Context) (string, error) {
		if watchCtx == nil {
			watchCtx = ctx
		}
		return s.queueFingerprint(watchCtx)
	})
}

func (s *QueueStore) listQueue(ctx context.Context, name string) ([]*queueItem, error) {
	return s.listAllQueueItems(ctx, persis.ListQuery{Prefix: queueItemPrefix(name)})
}

func (s *QueueStore) listAllQueueItems(ctx context.Context, q persis.ListQuery) ([]*queueItem, error) {
	ids, err := s.queueRecordIDs(ctx, q.Prefix)
	if err != nil {
		return nil, err
	}
	items := make([]*queueItem, 0, len(ids))
	for _, id := range ids {
		if !isQueueItemRecordID(id) {
			continue
		}
		rec, err := s.col.Get(ctx, id)
		if errors.Is(err, persis.ErrNotFound) {
			continue
		}
		if err != nil {
			item, invalidErr := invalidQueueItemFromRecordID(id, err)
			if invalidErr != nil {
				return nil, invalidErr
			}
			items = append(items, item)
			continue
		}
		item, err := queueItemFromRecord(rec)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	sortQueueItems(items)
	return items, nil
}

func (s *QueueStore) queueRecordIDs(ctx context.Context, prefix string) ([]string, error) {
	if col, ok := s.col.(recordIDsCollection); ok {
		return col.RecordIDs(ctx, prefix)
	}
	recs, err := listAll(ctx, s.col, persis.ListQuery{Prefix: prefix})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(recs))
	for _, rec := range recs {
		ids = append(ids, rec.ID)
	}
	return ids, nil
}

func (s *QueueStore) deleteQueueRecord(ctx context.Context, recordID string) (bool, error) {
	return s.deleteQueueRecordIf(ctx, recordID, nil)
}

// deleteQueueRecordIf deletes the record recordID when accepts, if set,
// accepts the record it read.
func (s *QueueStore) deleteQueueRecordIf(ctx context.Context, recordID string, accepts func(*persis.Record) bool) (bool, error) {
	deleted := false
	err := retryConflict(ctx, func(ctx context.Context) error {
		rec, err := s.col.Get(ctx, recordID)
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if accepts != nil && !accepts(rec) {
			return nil
		}
		err = s.col.CompareAndDelete(ctx, rec)
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		if err == nil {
			deleted = true
		}
		return err
	})
	return deleted, err
}

func (s *QueueStore) queueFingerprint(ctx context.Context) (string, error) {
	ids, err := s.queueRecordIDs(ctx, "")
	if err != nil {
		return "", err
	}
	itemIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		if isQueueItemRecordID(id) {
			itemIDs = append(itemIDs, id)
		}
	}
	sort.Strings(itemIDs)
	return strings.Join(itemIDs, "\n"), nil
}
