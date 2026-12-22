// Copyright The Dagu Authors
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
	"sort"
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
	// namespaceScanChunk is how many items a namespace's view reads at a time
	// when it pages through a queue that every namespace shares.
	namespaceScanChunk = 100
)

// ServerQueueStore holds the queues defined in config.yaml while namespaces
// are on: the items of every namespace's runs, each recording its namespace,
// and the runs admitted to each queue. Its QueueStore methods address every
// namespace's items.
type ServerQueueStore struct {
	*QueueStore
}

var _ queue.SharedQueues = (*ServerQueueStore)(nil)

// NewServerQueueStore creates a ServerQueueStore backed by col.
func NewServerQueueStore(col persis.Collection) *ServerQueueStore {
	s := NewQueueStore(col)
	s.namespaces = true
	return &ServerQueueStore{QueueStore: s}
}

// admittedPayload is the record of an admitted run.
type admittedPayload struct {
	Namespace  string       `json:"namespace,omitempty"`
	DAGRun     ir.DAGRunRef `json:"dagRun"`
	Item       string       `json:"item,omitempty"`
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
	data, err := persis.Encode(admittedPayload{Namespace: run.NamespaceID, DAGRun: run.DAGRun, Item: run.ItemID, AdmittedAt: at})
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
	return s.admitted(ctx, name, true)
}

// admitted returns the runs admitted to the named queue, oldest first. With
// repair, it removes each record that cannot be read; otherwise it leaves
// such a record out.
func (s *ServerQueueStore) admitted(ctx context.Context, name string, repair bool) ([]queue.AdmittedRun, error) {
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
		if err != nil && !repair {
			continue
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
		runs = append(runs, queue.AdmittedRun{
			NamespaceID: payload.Namespace, DAGRun: payload.DAGRun, ItemID: payload.Item, AdmittedAt: payload.AdmittedAt,
		})
	}
	slices.SortStableFunc(runs, func(a, b queue.AdmittedRun) int { return a.AdmittedAt.Compare(b.AdmittedAt) })
	return runs, nil
}

// ReadShared implements queue.SharedQueues. It lists the queue's admitted
// runs and walks its index once; the line's pages read only the items they
// return, and those they pass over.
func (s *ServerQueueStore) ReadShared(ctx context.Context, name string, visible func(namespaceID string) bool) (queue.SharedLine, error) {
	line := &sharedLine{store: s, name: name, visible: visible}
	// The index is read before the admitted runs. A run admitted in between
	// is then starting and left out, and a run released and queued again in
	// between waits only in a later read, so no read finds a run both
	// holding a slot and waiting.
	idx, err := line.load(ctx, false)
	if err != nil {
		return nil, err
	}
	admitted, err := s.admitted(ctx, name, false)
	if err != nil {
		return nil, err
	}
	line.admitted = admitted
	line.starting = make(map[string]struct{}, len(admitted))
	line.holders = make(map[namespaceRun]struct{}, len(admitted))
	line.heldRunIDs = make(map[string]map[string]struct{})
	for _, run := range admitted {
		if run.ItemID != "" {
			line.starting[run.ItemID] = struct{}{}
		}
		line.holders[namespaceRun{namespace: run.NamespaceID, dagRun: run.DAGRun}] = struct{}{}
		if line.heldRunIDs[run.NamespaceID] == nil {
			line.heldRunIDs[run.NamespaceID] = make(map[string]struct{})
		}
		line.heldRunIDs[run.NamespaceID][run.DAGRun.ID] = struct{}{}
	}
	line.index = idx
	if line.positions, line.hidden, err = line.walk(ctx, idx); err != nil {
		return nil, err
	}
	return line, nil
}

// namespaceRun names a run: its namespace and its dag-run.
type namespaceRun struct {
	namespace string
	dagRun    ir.DAGRunRef
}

// sharedLine is a shared queue's line as ReadShared found it. It holds the
// index it read, which no change alters: a change decodes a new index.
type sharedLine struct {
	store    *ServerQueueStore
	name     string
	visible  func(namespaceID string) bool
	admitted []queue.AdmittedRun
	// starting holds the items of the admitted runs, and holders the runs.
	starting map[string]struct{}
	holders  map[namespaceRun]struct{}
	index    *queueReadIndex
	// heldRunIDs holds the admitted runs' IDs by namespace, which pick out
	// the items of other namespaces that may queue a run holding a slot.
	heldRunIDs map[string]map[string]struct{}
	// positions are the index offsets of the visible namespaces' waiting
	// items, in line.
	positions []int32
	// hidden counts the other namespaces' waiting runs as first read, along
	// with the admitted runs.
	hidden int
	// refreshed reports that the line was read again, after an item it
	// named had no record.
	refreshed bool
}

// load returns the queue's index, which rebuild builds again from the
// queue's items first.
func (l *sharedLine) load(ctx context.Context, rebuild bool) (*queueReadIndex, error) {
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	if rebuild {
		return l.store.rebuildQueueIndexLocked(ctx, l.name)
	}
	return l.store.loadOrRebuildQueueIndexLocked(ctx, l.name)
}

// walk returns the index offsets of the visible namespaces' waiting items in
// idx, and how many of the other namespaces' runs wait. It records in the
// index the runs and namespaces it learns of items whose namespace the index
// did not know, so later reads need not read those items, also when ctx
// ends before it is done.
func (l *sharedLine) walk(ctx context.Context, idx *queueReadIndex) (positions []int32, hidden int, err error) {
	learned := make(map[string]namespaceRun)
	defer func() {
		if len(learned) > 0 {
			l.store.mu.Lock()
			defer l.store.mu.Unlock()
			l.store.attributeQueueIndexItemsLocked(context.WithoutCancel(ctx), l.name, learned)
		}
	}()
	for pos := range idx.total() {
		id, _ := idx.itemIDAt(pos)
		if _, ok := l.starting[id]; ok {
			continue
		}
		namespace, known := idx.namespaceAt(pos)
		run, runKnown := idx.Runs[id]
		if !known {
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			owner, learnedOwner, gone := l.store.itemOwner(ctx, queueRecordID(l.name, id))
			if gone {
				continue
			}
			if learnedOwner {
				learned[id] = owner
				namespace, known, run, runKnown = owner.namespace, true, owner.dagRun, true
			}
		}
		// A run whose namespace cannot be learned is counted, unnamed.
		if !known || !l.visible(namespace) {
			if !known || !l.holdsSlot(ctx, namespace, id, run, runKnown) {
				hidden++
			}
			continue
		}
		positions = append(positions, int32(pos))
	}
	return positions, hidden, nil
}

// holdsSlot reports whether the item with the given ID, of the namespace,
// queues a run that holds a slot, as a retry queued before its slot is
// released does. run is the run the item queues when runKnown. Otherwise
// the item's ID ends with its run's ID, and only an item of a namespace that
// holds a slot whose ID ends with a slot holder's run ID is read, to learn
// its run: a run ID is unique only within its DAG.
func (l *sharedLine) holdsSlot(ctx context.Context, namespace, itemID string, run ir.DAGRunRef, runKnown bool) bool {
	runs := l.heldRunIDs[namespace]
	if len(runs) == 0 {
		return false
	}
	if !runKnown {
		m := queueItemIDPattern.FindStringSubmatch(itemID)
		if m == nil {
			return false
		}
		if _, ok := runs[m[4]]; !ok {
			return false
		}
		if run, runKnown = l.store.queuedRun(ctx, queueRecordID(l.name, itemID)); !runKnown {
			return false
		}
	}
	_, held := l.holders[namespaceRun{namespace: namespace, dagRun: run}]
	return held
}

// queuedRun returns the run that the item record queues, and false when
// the record cannot be read or decoded.
func (s *ServerQueueStore) queuedRun(ctx context.Context, recordID string) (ir.DAGRunRef, bool) {
	rec, err := s.col.Get(ctx, recordID)
	if err != nil {
		return ir.DAGRunRef{}, false
	}
	item, err := queueItemFromRecord(rec)
	if err != nil {
		return ir.DAGRunRef{}, false
	}
	ref, err := item.Data()
	if err != nil {
		return ir.DAGRunRef{}, false
	}
	return *ref, true
}

// refresh reads the line's visible runs again once an item it names has no
// record: from the queue's index as it is now, or, when that has not
// changed since, from a rebuilt index, since that one names an item that is
// gone. The hidden count stays as first read, so it never counts a run
// released and queued again since as waiting while the admitted runs, read
// with it, still count it as holding a slot.
func (l *sharedLine) refresh(ctx context.Context) error {
	l.refreshed = true
	idx, err := l.load(ctx, false)
	if err == nil && idx == l.index {
		idx, err = l.load(ctx, true)
	}
	if err != nil {
		return err
	}
	positions, _, err := l.walk(ctx, idx)
	if err != nil {
		return err
	}
	l.index, l.positions = idx, positions
	return nil
}

func (l *sharedLine) Hidden() int { return l.hidden }

func (l *sharedLine) Admitted() []queue.AdmittedRun { return l.admitted }

func (l *sharedLine) Page(ctx context.Context, cursor string, limit int) (pagination.CursorResult[queue.QueuedItemData], error) {
	var none pagination.CursorResult[queue.QueuedItemData]
	decoded, err := decodeQueueCursor(l.name, cursor)
	if err != nil {
		return none, err
	}
	start, err := l.resume(decoded)
	if err != nil {
		return none, err
	}
	result := pagination.CursorResult[queue.QueuedItemData]{Items: []queue.QueuedItemData{}}
	if limit <= 0 {
		// A page of no items resumes where it started.
		if result.HasMore = start < len(l.positions); result.HasMore {
			result.NextCursor = cursor
		}
		return result, nil
	}
	// An item that has left the queue since the line was read, or whose
	// record names a namespace the line does not list, is passed over, and
	// the page reads on in line to fill up.
	last := -1
	for next := start; len(result.Items) < limit && next < len(l.positions); {
		end := min(next+limit-len(result.Items), len(l.positions))
		ids := make([]string, 0, end-next)
		for _, pos := range l.positions[next:end] {
			id, _ := l.index.itemIDAt(int(pos))
			ids = append(ids, id)
		}
		items, missing, err := l.store.queueItemsByID(ctx, l.name, ids)
		if err != nil {
			return none, err
		}
		if missing && !l.refreshed {
			if err := l.refresh(ctx); err != nil {
				return none, err
			}
			return l.Page(ctx, cursor, limit)
		}
		offsets := make(map[string]int, len(ids))
		for i, id := range ids {
			offsets[id] = next + i
		}
		for _, item := range items {
			if l.lists(item) {
				result.Items = append(result.Items, item)
				last = offsets[item.ID()]
			}
		}
		next = end
	}
	// The cursor names the last item the page returns.
	if result.HasMore = len(result.Items) == limit && last+1 < len(l.positions); result.HasMore {
		result.NextCursor = encodeQueueCursor(l.name, last+1, result.Items[len(result.Items)-1].ID())
	}
	return result, nil
}

// lists reports whether a page lists item, read at one of the line's
// places of the visible namespaces' runs. An item that cannot be read is
// listed, under the namespace the index gives it, so that the caller's read
// budget pays for it. A readable one is left out when its record names a
// namespace the line does not list, or a run that held a slot when the line
// was read: a slot that an older binary admitted names no item, and a line
// read again may find the run queued again since.
func (l *sharedLine) lists(item queue.QueuedItemData) bool {
	ref, err := item.Data()
	if err != nil {
		return true
	}
	p, ok := item.(queue.NamespaceItem)
	if !ok || !l.visible(p.NamespaceID()) {
		return false
	}
	_, held := l.holders[namespaceRun{namespace: p.NamespaceID(), dagRun: *ref}]
	return !held
}

// resume returns the first of the line's positions after the item the
// cursor names. Once that item has left the queue, the place it held in
// line, which its ID gives, tells where to resume. The cursor's offset is
// where the line it came from resumed, which is checked first.
func (l *sharedLine) resume(cursor queueReadCursor) (int, error) {
	if cursor.Offset < 0 {
		return 0, pagination.ErrInvalidCursor
	}
	if cursor.AfterItemID == "" {
		if cursor.Offset != 0 {
			return 0, pagination.ErrInvalidCursor
		}
		return 0, nil
	}
	if !queueItemIDPattern.MatchString(cursor.AfterItemID) {
		return 0, pagination.ErrInvalidCursor
	}
	if n := cursor.Offset; n > 0 && n <= len(l.positions) {
		if id, _ := l.index.itemIDAt(int(l.positions[n-1])); id == cursor.AfterItemID {
			return n, nil
		}
	}
	afterHigh := queuePriorityFromItemID(cursor.AfterItemID) == queue.QueuePriorityHigh
	afterEntry := queueIndexEntryName(cursor.AfterItemID)
	return sort.Search(len(l.positions), func(i int) bool {
		pos := int(l.positions[i])
		if pos < len(l.index.High) {
			return afterHigh && l.index.High[pos] > afterEntry
		}
		return afterHigh || l.index.Low[pos-len(l.index.High)] > afterEntry
	}), nil
}

func admittedRecordID(name string, run queue.AdmittedRun) string {
	sum := sha256.Sum256([]byte(run.NamespaceID + "\x00" + run.DAGRun.Name + "\x00" + run.DAGRun.ID))
	return queuePrefix(name) + admittedRecordPrefix + hex.EncodeToString(sum[:16])
}

// Restore puts item, read from the own queue store of the namespace with ID
// originID, into the named queue as a run of the namespace with ID namespaceID,
// keeping its place in line. "" names the default namespace. It returns
// false when the item is there already.
func (s *ServerQueueStore) Restore(ctx context.Context, name string, item queue.QueuedItemData, namespaceID, originID string) (bool, error) {
	return s.restore(ctx, name, item, namespaceID, originID)
}

// restore puts item, read from another queue store, into the named queue
// as a run of the namespace with the given ID, keeping its place in line. It
// returns false when the item is there already.
func (s *QueueStore) restore(ctx context.Context, name string, item queue.QueuedItemData, namespaceID, originID string) (bool, error) {
	_, created, err := s.restoreItem(ctx, name, item, namespaceID, originID)
	return created, err
}

// restoreItem is restore, also returning the ID the item has in s.
func (s *QueueStore) restoreItem(ctx context.Context, name string, item queue.QueuedItemData, namespaceID, originID string) (string, bool, error) {
	from, ok := item.(*queueItem)
	if !ok || from.dataErr != nil {
		return "", false, fmt.Errorf("queue store: item %s cannot be read", item.ID())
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
			itemID = retryAdmissionItemID(from.priority, from.admission.ID, namespaceID, from.queuedAt)
		case attempt > 0:
			itemID = newQueueItemID(from.priority, from.dagRun.ID, from.queuedAt.Add(time.Duration(attempt)))
		}
		data, err := persis.Encode(queueItemPayload{
			FileName: itemID + ".json", DAGRun: from.dagRun, QueuedAt: from.queuedAt,
			Admission: from.admission, Watch: from.watch, Namespace: namespaceID, Origin: originID + "/" + from.id,
		})
		if err != nil {
			return "", false, fmt.Errorf("queue store: encode item: %w", err)
		}
		recordID := queueRecordID(name, itemID)
		err = s.col.Create(ctx, &persis.Record{ID: recordID, Data: data, CreatedAt: from.queuedAt, UpdatedAt: from.queuedAt})
		created := err == nil
		if err != nil && !errors.Is(err, persis.ErrConflict) {
			return "", false, err
		}
		if !created {
			mine, err := s.holdsRestored(ctx, recordID, from, namespaceID)
			if err != nil {
				return "", false, err
			}
			if !mine {
				if from.admission != nil {
					return "", false, fmt.Errorf("queue store: item %s of another run holds the ID of a resumed run's item", itemID)
				}
				continue
			}
		}
		// The queue's index is read again from its items, which also takes
		// in an item an earlier restore wrote before it stopped. Dropping
		// it costs one write however many items move, where updating it
		// would rewrite it whole for each.
		if err := s.dropQueueIndexLocked(ctx, name); err != nil {
			return "", false, fmt.Errorf("queue store: reindex queue %s: %w", name, err)
		}
		return itemID, created, nil
	}
	return "", false, fmt.Errorf("queue store: could not allocate unique item ID for dag-run %q", from.dagRun.ID)
}

// holdsRestored reports whether the record recordID is from, restored as a
// run of the namespace with the given ID.
func (s *QueueStore) holdsRestored(ctx context.Context, recordID string, from *queueItem, namespaceID string) (bool, error) {
	rec, err := s.col.Get(ctx, recordID)
	if err != nil {
		return false, fmt.Errorf("queue store: read item %s: %w", recordID, err)
	}
	var existing queueItemPayload
	if err := persis.Decode(rec, &existing); err != nil {
		return false, fmt.Errorf("queue store: decode item %s: %w", recordID, err)
	}
	return existing.Namespace == namespaceID && existing.DAGRun == from.dagRun && existing.QueuedAt.Equal(from.queuedAt), nil
}

// ForNamespace returns the queues of the namespace with the given ID ("" for
// the default namespace): the queues named in shared live in s and show only
// that namespace's items, and every other queue is local.
func (s *ServerQueueStore) ForNamespace(namespaceID string, local *QueueStore, shared []string) queue.QueueStore {
	names := make(map[string]struct{}, len(shared))
	for _, name := range shared {
		names[name] = struct{}{}
	}
	return &namespaceQueues{server: s, local: local, namespace: namespaceID, shared: names}
}

// namespaceQueues is one namespace's view of its queues.
type namespaceQueues struct {
	server    *ServerQueueStore
	local     *QueueStore
	namespace string
	shared    map[string]struct{}
}

var (
	_ queue.QueueStore          = (*namespaceQueues)(nil)
	_ queue.Summarizer          = (*namespaceQueues)(nil)
	_ queue.RetryAdmissionStore = (*namespaceQueues)(nil)
	_ queue.ResumeWatchStore    = (*namespaceQueues)(nil)
)

func (v *namespaceQueues) isShared(name string) bool {
	_, ok := v.shared[name]
	return ok
}

func (v *namespaceQueues) owns(item queue.QueuedItemData) bool {
	p, ok := item.(queue.NamespaceItem)
	return ok && p.NamespaceID() == v.namespace
}

// items lists the namespace's items in the shared queue name.
func (v *namespaceQueues) items(ctx context.Context, name string) ([]*queueItem, error) {
	items, err := v.server.listQueue(ctx, name)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(items, func(item *queueItem) bool { return item.namespace != v.namespace }), nil
}

func (v *namespaceQueues) Enqueue(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef) error {
	if !v.isShared(name) {
		return v.local.Enqueue(ctx, name, priority, dagRun)
	}
	_, err := v.server.enqueue(ctx, name, priority, dagRun, v.namespace, nil)
	return err
}

func (v *namespaceQueues) EnqueueResumeWatch(ctx context.Context, name string, dagRun ir.DAGRunRef, watch queue.ResumeWatch) (string, error) {
	if !v.isShared(name) {
		return v.local.EnqueueResumeWatch(ctx, name, dagRun, watch)
	}
	return v.server.enqueue(ctx, name, queue.QueuePriorityHigh, dagRun, v.namespace, &watch)
}

func (v *namespaceQueues) EnsureRetryAdmission(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef, identity queue.RetryAdmissionIdentity) (bool, error) {
	if !v.isShared(name) {
		return v.local.EnsureRetryAdmission(ctx, name, priority, dagRun, identity)
	}
	return v.server.ensureRetryAdmission(ctx, name, priority, dagRun, identity, v.namespace)
}

func (v *namespaceQueues) RetryAdmissionState(ctx context.Context, name string, priority queue.QueuePriority, dagRun ir.DAGRunRef, identity queue.RetryAdmissionIdentity) (queue.RetryAdmissionState, error) {
	if !v.isShared(name) {
		return v.local.RetryAdmissionState(ctx, name, priority, dagRun, identity)
	}
	return v.server.retryAdmissionState(ctx, name, priority, dagRun, identity, v.namespace)
}

func (v *namespaceQueues) DequeueByDAGRunID(ctx context.Context, name string, dagRun ir.DAGRunRef) ([]queue.QueuedItemData, error) {
	if !v.isShared(name) {
		return v.local.DequeueByDAGRunID(ctx, name, dagRun)
	}
	return v.server.dequeueRun(ctx, name, dagRun, func(item *queueItem) bool { return item.namespace == v.namespace })
}

func (v *namespaceQueues) DeleteByItemIDs(ctx context.Context, name string, itemIDs []string) (int, error) {
	if !v.isShared(name) {
		return v.local.DeleteByItemIDs(ctx, name, itemIDs)
	}
	// The record deleted is the one read as the namespace's, so an item that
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
			return err == nil && item.namespace == v.namespace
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

func (v *namespaceQueues) Len(ctx context.Context, name string) (int, error) {
	if !v.isShared(name) {
		return v.local.Len(ctx, name)
	}
	items, err := v.items(ctx, name)
	return len(items), err
}

func (v *namespaceQueues) List(ctx context.Context, name string) ([]queue.QueuedItemData, error) {
	if !v.isShared(name) {
		return v.local.List(ctx, name)
	}
	items, err := v.items(ctx, name)
	if err != nil {
		return nil, err
	}
	return queueItemsAsData(items), nil
}

func (v *namespaceQueues) GetByItemID(ctx context.Context, name, itemID string) (queue.QueuedItemData, error) {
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

// ListCursor pages through the namespace's items of a shared queue. Its
// cursor is the shared queue's, after the last item it returned.
func (v *namespaceQueues) ListCursor(ctx context.Context, name, cursor string, limit int) (pagination.CursorResult[queue.QueuedItemData], error) {
	if !v.isShared(name) {
		return v.local.ListCursor(ctx, name, cursor, limit)
	}
	limit = max(limit, 1)
	var out []queue.QueuedItemData
	next := cursor
	for {
		page, err := v.server.ListCursor(ctx, name, next, max(limit, namespaceScanChunk))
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

func (v *namespaceQueues) Revision(ctx context.Context, name string) (int64, error) {
	if !v.isShared(name) {
		return v.local.Revision(ctx, name)
	}
	return v.server.Revision(ctx, name)
}

func (v *namespaceQueues) All(ctx context.Context) ([]queue.QueuedItemData, error) {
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

func (v *namespaceQueues) ListByDAGName(ctx context.Context, name, dagName string) ([]queue.QueuedItemData, error) {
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

// OwnQueueList lists the namespace's own queues with an item: those not
// defined in config.yaml. It reads no shared item.
//
// An item of a shared queue in the namespace's own store, which a process
// whose config.yaml did not share the queue yet wrote, moves to the shared
// store, so it is not left where no processor reads it.
func (v *namespaceQueues) OwnQueueList(ctx context.Context) ([]string, error) {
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
		// A move that fails leaves its items where they are, to move on a
		// later listing, and keeps the namespace's other queues running.
		if _, err := v.moveItems(ctx, name, items, v.local, v.server.QueueStore, v.namespace); err != nil {
			logger.Error(ctx, "Failed to move runs of a queue every namespace now shares to the shared store; they stay queued and move on a later pass",
				tag.Queue(name), tag.Error(err))
		}
	}
	return slices.DeleteFunc(names, v.isShared), nil
}

// SettleQueues moves the namespace's items whose queue changed sides since
// they were queued: those of a queue config.yaml now defines move from the
// namespace's own store to the shared one, and those of a queue it no longer
// defines move back. Each item keeps its place in line. It returns how
// many items moved; an item that cannot be read stays and is logged.
func (v *namespaceQueues) SettleQueues(ctx context.Context) (int, error) {
	moved := 0
	for _, name := range slices.Sorted(maps.Keys(v.shared)) {
		items, err := v.local.listQueue(ctx, name)
		if err != nil {
			return moved, err
		}
		n, err := v.moveItems(ctx, name, items, v.local, v.server.QueueStore, v.namespace)
		moved += n
		if err != nil {
			return moved, err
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
		n, err := v.moveItems(ctx, name, items, v.server.QueueStore, v.local, "")
		moved += n
		if err != nil {
			return moved, err
		}
	}
	return moved, nil
}

// moveItems moves items of the named queue from one store to another,
// where each records namespace, and returns how many moved. An unreadable
// item stays where it is. The sources go in one removal, so a large
// backlog rewrites each queue's index once rather than once per item.
func (v *namespaceQueues) moveItems(ctx context.Context, name string, items []*queueItem, from, to *QueueStore, namespace string) (int, error) {
	moved := make([]string, 0, len(items))
	type indexed struct {
		priority queue.QueuePriority
		id       string
		dagRun   ir.DAGRunRef
	}
	var copies []indexed
	var err error
	for _, item := range items {
		if item.dataErr != nil {
			logger.Warn(ctx, "Left an unreadable queue item where it is; it will not run. Remove it, and queue the run again if it is still wanted",
				tag.Queue(name), tag.ID(item.id), tag.Error(item.dataErr))
			continue
		}
		id, _, restoreErr := to.restoreItem(ctx, name, item, namespace, v.namespace)
		if restoreErr != nil {
			err = fmt.Errorf("queue store: move item %s of queue %s: %w", item.id, name, restoreErr)
			break
		}
		moved = append(moved, item.id)
		copies = append(copies, indexed{priority: item.priority, id: id, dagRun: item.dagRun})
	}
	// Another process may publish an index it built before the copies
	// existed; adding them to the index read now, in one write, keeps them
	// in it before their sources go.
	if len(copies) > 0 {
		to.mu.Lock()
		indexErr := to.mutateQueueIndexLocked(ctx, name, func(idx *queueReadIndex) bool {
			changed := false
			for _, c := range copies {
				changed = idx.append(c.priority, c.id, namespace, c.dagRun) || changed
			}
			return changed
		})
		to.mu.Unlock()
		if indexErr != nil {
			return 0, errors.Join(err, fmt.Errorf("queue store: index moved items of queue %s: %w", name, indexErr))
		}
	}
	// A copy whose source stays is recognised by its origin when moved
	// again.
	if _, delErr := from.DeleteByItemIDs(ctx, name, moved); delErr != nil {
		return 0, errors.Join(err, fmt.Errorf("queue store: remove moved items of queue %s: %w", name, delErr))
	}
	return len(moved), err
}

// QueueList lists the namespace's own queues with an item. It leaves out the
// shared queues, whose runs of every namespace ReadShared reads, and reads
// none of their items.
func (v *namespaceQueues) QueueList(ctx context.Context) ([]string, error) {
	names, err := v.local.QueueList(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(names, v.isShared), nil
}

func (v *namespaceQueues) Summaries(ctx context.Context) ([]queue.Summary, error) {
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
// namespace.
func (v *namespaceQueues) sharedSummaries(ctx context.Context) ([]queue.Summary, error) {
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

// QueueWatcher signals when the namespace's local queues change. The shared
// queues are the supervisor's, which watches s itself.
func (v *namespaceQueues) QueueWatcher(ctx context.Context) queue.QueueWatcher {
	return v.local.QueueWatcher(ctx)
}
