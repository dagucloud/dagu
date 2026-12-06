// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

const (
	// admittedRecordPrefix starts the IDs of the admitted runs' records,
	// which sit in each queue beside its items.
	admittedRecordPrefix = "admitted_"
	// projectScanChunk is how many items a project's view reads at a time
	// when it pages through a queue that every project shares.
	projectScanChunk = 100
)

// ServerQueueStore holds the queues defined in config.yaml while projects
// are on: the items of every project's runs, each recording its project,
// and the runs admitted to each queue. Its QueueStore methods address every
// project's items.
type ServerQueueStore struct {
	*QueueStore
}

// NewServerQueueStore creates a ServerQueueStore backed by col.
func NewServerQueueStore(col persis.Collection) *ServerQueueStore {
	return &ServerQueueStore{QueueStore: NewQueueStore(col)}
}

// admittedPayload is the record of an admitted run.
type admittedPayload struct {
	Project    string       `json:"project,omitempty"`
	DAGRun     ir.DAGRunRef `json:"dagRun"`
	AdmittedAt time.Time    `json:"admittedAt"`
}

// Admit records run as admitted to the named queue. It returns false when
// the run is admitted already.
func (s *ServerQueueStore) Admit(ctx context.Context, name string, run queue.AdmittedRun) (bool, error) {
	if name == "" || run.DAGRun.Name == "" || run.DAGRun.ID == "" {
		return false, errors.New("queue store: queue name and dag-run reference are required")
	}
	if run.AdmittedAt.IsZero() {
		run.AdmittedAt = time.Now()
	}
	at := run.AdmittedAt.UTC()
	data, err := persis.Encode(admittedPayload{Project: run.ProjectID, DAGRun: run.DAGRun, AdmittedAt: at})
	if err != nil {
		return false, fmt.Errorf("queue store: encode admitted run: %w", err)
	}
	err = s.col.Create(ctx, &persis.Record{ID: admittedRecordID(name, run), Data: data, CreatedAt: at, UpdatedAt: at})
	if errors.Is(err, persis.ErrConflict) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("queue store: admit run %s of %s: %w", run.DAGRun.ID, run.DAGRun.Name, err)
	}
	return true, nil
}

// Release frees the slot run holds in the named queue. Releasing a run that
// holds none does nothing, and so does releasing a run admitted at another
// time than run.AdmittedAt, unless that is zero: the run was admitted
// again since.
func (s *ServerQueueStore) Release(ctx context.Context, name string, run queue.AdmittedRun) error {
	recordID := admittedRecordID(name, run)
	err := retryConflict(ctx, func(ctx context.Context) error {
		rec, err := s.col.Get(ctx, recordID)
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !run.AdmittedAt.IsZero() {
			var payload admittedPayload
			if err := persis.Decode(rec, &payload); err == nil && !payload.AdmittedAt.Equal(run.AdmittedAt) {
				return nil
			}
		}
		err = s.col.CompareAndDelete(ctx, rec)
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("queue store: release run %s of %s: %w", run.DAGRun.ID, run.DAGRun.Name, err)
	}
	return nil
}

// Admitted returns the runs admitted to the named queue, oldest first. A
// record that cannot be read names no run, so no run can release it; it is
// removed, and the removal logged, rather than left to hold a slot.
func (s *ServerQueueStore) Admitted(ctx context.Context, name string) ([]queue.AdmittedRun, error) {
	ids, err := s.queueRecordIDs(ctx, queuePrefix(name)+admittedRecordPrefix)
	if err != nil {
		return nil, err
	}
	runs := make([]queue.AdmittedRun, 0, len(ids))
	for _, id := range ids {
		rec, err := s.col.Get(ctx, id)
		if errors.Is(err, persis.ErrNotFound) {
			continue
		}
		var payload admittedPayload
		readable := err == nil
		if readable {
			err = persis.Decode(rec, &payload)
		}
		if err == nil && (payload.DAGRun.Name == "" || payload.DAGRun.ID == "") {
			err = errors.New("no dag-run reference")
		}
		if err != nil {
			var delErr error
			if readable {
				_, delErr = s.deleteQueueRecord(ctx, id)
			} else if removed, rmErr := removeCorruptRecord(ctx, s.col, id, time.Time{}); rmErr != nil {
				delErr = rmErr
			} else if !removed {
				delErr = errors.New("the record could not be removed")
			}
			if delErr != nil {
				return nil, fmt.Errorf("queue store: remove unreadable admitted run %s: %w", id, errors.Join(err, delErr))
			}
			logger.Warn(ctx, "Removed an unreadable record of a run admitted to a queue; its slot is free again",
				tag.Queue(name), tag.ID(id), tag.Error(err))
			continue
		}
		runs = append(runs, queue.AdmittedRun{ProjectID: payload.Project, DAGRun: payload.DAGRun, AdmittedAt: payload.AdmittedAt})
	}
	slices.SortStableFunc(runs, func(a, b queue.AdmittedRun) int { return a.AdmittedAt.Compare(b.AdmittedAt) })
	return runs, nil
}

func admittedRecordID(name string, run queue.AdmittedRun) string {
	sum := sha256.Sum256([]byte(run.ProjectID + "\x00" + run.DAGRun.Name + "\x00" + run.DAGRun.ID))
	return queuePrefix(name) + admittedRecordPrefix + hex.EncodeToString(sum[:16])
}

// Restore puts item, read from the own queue store of the project with ID
// originID, into the named queue as a run of the project with ID projectID,
// keeping its place in line. "" names the default project. It returns
// false when the item is there already.
func (s *ServerQueueStore) Restore(ctx context.Context, name string, item queue.QueuedItemData, projectID, originID string) (bool, error) {
	return s.restore(ctx, name, item, projectID, originID)
}

// restore puts item, read from another queue store, into the named queue
// as a run of the project with the given ID, keeping its place in line. It
// returns false when the item is there already.
func (s *QueueStore) restore(ctx context.Context, name string, item queue.QueuedItemData, projectID, originID string) (bool, error) {
	from, ok := item.(*queueItem)
	if !ok || from.dataErr != nil {
		return false, fmt.Errorf("queue store: item %s cannot be read", item.ID())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Two stores may hold items of one ID: the same run ID queued at the
	// same instant. An ID that another run's item holds moves on by a
	// nanosecond, as Enqueue does, and finding this run's item under one
	// means an earlier restore wrote it.
	for attempt := range queueItemIDMaxCollisions {
		itemID := from.id
		switch {
		case from.admission != nil:
			itemID = retryAdmissionItemID(from.priority, from.admission.ID, projectID, from.queuedAt)
		case attempt > 0:
			itemID = newQueueItemID(from.priority, from.dagRun.ID, from.queuedAt.Add(time.Duration(attempt)))
		}
		data, err := persis.Encode(queueItemPayload{
			FileName: itemID + ".json", DAGRun: from.dagRun, QueuedAt: from.queuedAt,
			Admission: from.admission, Project: projectID, Origin: originID + "/" + from.id,
		})
		if err != nil {
			return false, fmt.Errorf("queue store: encode item: %w", err)
		}
		recordID := queueRecordID(name, itemID)
		err = s.col.Create(ctx, &persis.Record{ID: recordID, Data: data, CreatedAt: from.queuedAt, UpdatedAt: from.queuedAt})
		created := err == nil
		if err != nil && !errors.Is(err, persis.ErrConflict) {
			return false, err
		}
		if !created {
			mine, err := s.holdsRestored(ctx, recordID, from, projectID)
			if err != nil {
				return false, err
			}
			if !mine {
				if from.admission != nil {
					return false, fmt.Errorf("queue store: item %s of another run holds the ID of a resumed run's item", itemID)
				}
				continue
			}
		}
		// Index the item also when an earlier restore stopped after writing it.
		if err := s.mutateQueueIndexLocked(ctx, name, func(idx *queueReadIndex) bool {
			return idx.append(from.priority, itemID)
		}); err != nil {
			return false, fmt.Errorf("queue store: index restored item: %w", err)
		}
		return created, nil
	}
	return false, fmt.Errorf("queue store: could not allocate unique item ID for dag-run %q", from.dagRun.ID)
}

// holdsRestored reports whether the record recordID is from, restored as a
// run of the project with the given ID.
func (s *QueueStore) holdsRestored(ctx context.Context, recordID string, from *queueItem, projectID string) (bool, error) {
	rec, err := s.col.Get(ctx, recordID)
	if err != nil {
		return false, fmt.Errorf("queue store: read item %s: %w", recordID, err)
	}
	var existing queueItemPayload
	if err := persis.Decode(rec, &existing); err != nil {
		return false, fmt.Errorf("queue store: decode item %s: %w", recordID, err)
	}
	return existing.Project == projectID && existing.DAGRun == from.dagRun && existing.QueuedAt.Equal(from.queuedAt), nil
}

// ForProject returns the queues of the project with the given ID ("" for
// the default project): the queues named in shared live in s and show only
// that project's items, and every other queue is local.
func (s *ServerQueueStore) ForProject(projectID string, local *QueueStore, shared []string) queue.QueueStore {
	names := make(map[string]struct{}, len(shared))
	for _, name := range shared {
		names[name] = struct{}{}
	}
	return &projectQueues{server: s, local: local, project: projectID, shared: names}
}

// projectQueues is one project's view of its queues.
type projectQueues struct {
	server  *ServerQueueStore
	local   *QueueStore
	project string
	shared  map[string]struct{}
}

var (
	_ queue.QueueStore          = (*projectQueues)(nil)
	_ queue.Summarizer          = (*projectQueues)(nil)
	_ queue.RetryAdmissionStore = (*projectQueues)(nil)
)

func (v *projectQueues) isShared(name string) bool {
	_, ok := v.shared[name]
	return ok
}

func (v *projectQueues) owns(item queue.QueuedItemData) bool {
	p, ok := item.(queue.ProjectItem)
	return ok && p.ProjectID() == v.project
}

// items lists the project's items in the shared queue name.
func (v *projectQueues) items(ctx context.Context, name string) ([]*queueItem, error) {
	items, err := v.server.listQueue(ctx, name)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(items, func(item *queueItem) bool { return item.project != v.project }), nil
}

func (v *projectQueues) Enqueue(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef) error {
	if !v.isShared(name) {
		return v.local.Enqueue(ctx, name, priority, dagRun)
	}
	return v.server.enqueue(ctx, name, priority, dagRun, v.project)
}

func (v *projectQueues) EnsureRetryAdmission(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef, identity queue.RetryAdmissionIdentity) (bool, error) {
	if !v.isShared(name) {
		return v.local.EnsureRetryAdmission(ctx, name, priority, dagRun, identity)
	}
	return v.server.ensureRetryAdmission(ctx, name, priority, dagRun, identity, v.project)
}

func (v *projectQueues) DequeueByDAGRunID(ctx context.Context, name string, dagRun ir.DAGRunRef) ([]queue.QueuedItemData, error) {
	if !v.isShared(name) {
		return v.local.DequeueByDAGRunID(ctx, name, dagRun)
	}
	return v.server.dequeueRun(ctx, name, dagRun, func(item *queueItem) bool { return item.project == v.project })
}

func (v *projectQueues) DeleteByItemIDs(ctx context.Context, name string, itemIDs []string) (int, error) {
	if !v.isShared(name) {
		return v.local.DeleteByItemIDs(ctx, name, itemIDs)
	}
	// The record deleted is the one read as the project's, so an item that
	// took the ID meanwhile stays.
	s := v.server.QueueStore
	s.mu.Lock()
	defer s.mu.Unlock()
	deletedIDs := make([]string, 0, len(itemIDs))
	for _, id := range itemIDs {
		id = normalizeQueueItemID(id)
		if id == "" {
			continue
		}
		ok, err := s.deleteQueueRecordIf(ctx, queueRecordID(name, id), func(rec *persis.Record) bool {
			item, err := queueItemFromRecord(rec)
			return err == nil && item.project == v.project
		})
		if err != nil {
			return len(deletedIDs), err
		}
		if ok {
			deletedIDs = append(deletedIDs, id)
		}
	}
	s.removeQueueIndexItemsLocked(ctx, name, deletedIDs...)
	return len(deletedIDs), nil
}

func (v *projectQueues) Len(ctx context.Context, name string) (int, error) {
	if !v.isShared(name) {
		return v.local.Len(ctx, name)
	}
	items, err := v.items(ctx, name)
	return len(items), err
}

func (v *projectQueues) List(ctx context.Context, name string) ([]queue.QueuedItemData, error) {
	if !v.isShared(name) {
		return v.local.List(ctx, name)
	}
	items, err := v.items(ctx, name)
	if err != nil {
		return nil, err
	}
	return queueItemsAsData(items), nil
}

func (v *projectQueues) GetByItemID(ctx context.Context, name, itemID string) (queue.QueuedItemData, error) {
	if !v.isShared(name) {
		return v.local.GetByItemID(ctx, name, itemID)
	}
	item, err := v.server.GetByItemID(ctx, name, itemID)
	if err != nil {
		return nil, err
	}
	if !v.owns(item) {
		return nil, queue.ErrQueueItemNotFound
	}
	return item, nil
}

// ListCursor pages through the project's items of a shared queue. Its
// cursor is the shared queue's, after the last item it returned.
func (v *projectQueues) ListCursor(ctx context.Context, name, cursor string, limit int) (pagination.CursorResult[queue.QueuedItemData], error) {
	if !v.isShared(name) {
		return v.local.ListCursor(ctx, name, cursor, limit)
	}
	limit = max(limit, 1)
	var out []queue.QueuedItemData
	next := cursor
	for {
		page, err := v.server.ListCursor(ctx, name, next, max(limit, projectScanChunk))
		if err != nil {
			return pagination.CursorResult[queue.QueuedItemData]{}, err
		}
		for i, item := range page.Items {
			if !v.owns(item) {
				continue
			}
			out = append(out, item)
			if len(out) == limit {
				result := pagination.CursorResult[queue.QueuedItemData]{Items: out}
				if i < len(page.Items)-1 || page.HasMore {
					result.HasMore = true
					result.NextCursor = encodeQueueCursor(name, 0, item.ID())
				}
				return result, nil
			}
		}
		if !page.HasMore || page.NextCursor == "" {
			if out == nil {
				out = []queue.QueuedItemData{}
			}
			return pagination.CursorResult[queue.QueuedItemData]{Items: out}, nil
		}
		next = page.NextCursor
	}
}

func (v *projectQueues) Revision(ctx context.Context, name string) (int64, error) {
	if !v.isShared(name) {
		return v.local.Revision(ctx, name)
	}
	return v.server.Revision(ctx, name)
}

func (v *projectQueues) All(ctx context.Context) ([]queue.QueuedItemData, error) {
	items, err := v.local.All(ctx)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(v.shared)) {
		shared, err := v.items(ctx, name)
		if err != nil {
			return nil, err
		}
		items = append(items, queueItemsAsData(shared)...)
	}
	return items, nil
}

func (v *projectQueues) ListByDAGName(ctx context.Context, name, dagName string) ([]queue.QueuedItemData, error) {
	if !v.isShared(name) {
		return v.local.ListByDAGName(ctx, name, dagName)
	}
	items, err := v.items(ctx, name)
	if err != nil {
		return nil, err
	}
	items = slices.DeleteFunc(items, func(item *queueItem) bool { return item.dataErr != nil || item.dagRun.Name != dagName })
	return queueItemsAsData(items), nil
}

// OwnQueueList lists the project's own queues with an item: those not
// defined in config.yaml. It reads no shared item.
//
// An item of a shared queue in the project's own store, which a process
// whose config.yaml did not share the queue yet wrote, moves to the shared
// store, so it is not left where no processor reads it.
func (v *projectQueues) OwnQueueList(ctx context.Context) ([]string, error) {
	names, err := v.local.QueueList(ctx)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if !v.isShared(name) {
			continue
		}
		items, err := v.local.listQueue(ctx, name)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if _, err := v.moveItem(ctx, name, item, v.local, v.server.QueueStore, v.project); err != nil {
				return nil, err
			}
		}
	}
	return slices.DeleteFunc(names, v.isShared), nil
}

// SettleQueues moves the project's items whose queue changed sides since
// they were queued: those of a queue config.yaml now defines move from the
// project's own store to the shared one, and those of a queue it no longer
// defines move back. Each item keeps its place in line. It returns how
// many items moved; an item that cannot be read stays and is logged.
func (v *projectQueues) SettleQueues(ctx context.Context) (int, error) {
	moved := 0
	for _, name := range slices.Sorted(maps.Keys(v.shared)) {
		items, err := v.local.listQueue(ctx, name)
		if err != nil {
			return moved, err
		}
		for _, item := range items {
			ok, err := v.moveItem(ctx, name, item, v.local, v.server.QueueStore, v.project)
			if err != nil {
				return moved, err
			}
			if ok {
				moved++
			}
		}
	}
	names, err := v.server.QueueList(ctx)
	if err != nil {
		return moved, err
	}
	for _, name := range names {
		if v.isShared(name) {
			continue
		}
		items, err := v.items(ctx, name)
		if err != nil {
			return moved, err
		}
		for _, item := range items {
			ok, err := v.moveItem(ctx, name, item, v.server.QueueStore, v.local, "")
			if err != nil {
				return moved, err
			}
			if ok {
				moved++
			}
		}
	}
	return moved, nil
}

// moveItem moves item of the named queue from one store to another, where
// it records project. An unreadable item stays where it is.
func (v *projectQueues) moveItem(ctx context.Context, name string, item *queueItem, from, to *QueueStore, project string) (bool, error) {
	if item.dataErr != nil {
		logger.Warn(ctx, "Left an unreadable queue item where it is; it will not run. Remove it, and queue the run again if it is still wanted",
			tag.Queue(name), tag.ID(item.id), tag.Error(item.dataErr))
		return false, nil
	}
	if _, err := to.restore(ctx, name, item, project, v.project); err != nil {
		return false, fmt.Errorf("queue store: move item %s of queue %s: %w", item.id, name, err)
	}
	if _, err := from.DeleteByItemIDs(ctx, name, []string{item.id}); err != nil {
		return false, fmt.Errorf("queue store: remove moved item %s of queue %s: %w", item.id, name, err)
	}
	return true, nil
}

// QueueList lists the local queues with an item, and the shared ones with
// an item of the project.
func (v *projectQueues) QueueList(ctx context.Context) ([]string, error) {
	names, err := v.local.QueueList(ctx)
	if err != nil {
		return nil, err
	}
	names = slices.DeleteFunc(names, v.isShared)
	summaries, err := v.sharedSummaries(ctx)
	if err != nil {
		return nil, err
	}
	for _, summary := range summaries {
		names = append(names, summary.Name)
	}
	slices.Sort(names)
	return names, nil
}

func (v *projectQueues) Summaries(ctx context.Context) ([]queue.Summary, error) {
	local, err := v.local.Summaries(ctx)
	if err != nil {
		return nil, err
	}
	local = slices.DeleteFunc(local, func(s queue.Summary) bool { return v.isShared(s.Name) })
	shared, err := v.sharedSummaries(ctx)
	if err != nil {
		return nil, err
	}
	summaries := append(local, shared...)
	slices.SortFunc(summaries, func(a, b queue.Summary) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	return summaries, nil
}

// sharedSummaries sums up the shared queues that hold an item of the
// project.
func (v *projectQueues) sharedSummaries(ctx context.Context) ([]queue.Summary, error) {
	names, err := v.server.QueueList(ctx)
	if err != nil {
		return nil, err
	}
	var summaries []queue.Summary
	for _, name := range names {
		if !v.isShared(name) {
			continue
		}
		items, err := v.items(ctx, name)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			continue
		}
		summaries = append(summaries, queue.Summary{
			Name: name, Queued: len(items), Next: items[0].id, NextQueuedAt: items[0].queuedAt,
		})
	}
	return summaries, nil
}

// QueueWatcher signals when the project's local queues change. The shared
// queues are the supervisor's, which watches s itself.
func (v *projectQueues) QueueWatcher(ctx context.Context) queue.QueueWatcher {
	return v.local.QueueWatcher(ctx)
}
