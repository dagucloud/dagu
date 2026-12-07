// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

const queueIndexVersion = 1

type queueReadIndex struct {
	Version  int      `json:"version"`
	Revision int64    `json:"revision"`
	High     []string `json:"high,omitempty"`
	Low      []string `json:"low,omitempty"`
	// In a store that keeps every project's items, HighProjects and
	// LowProjects give the project of each entry of High and Low, in
	// order, so a reader tells one project's items from another's without
	// reading them: 0 for the default project, n for Projects[n-1], and
	// unknownProject for an item no reader has learned the project of:
	// one added by a build, which reads no item, or one that cannot be
	// read or decoded. Projects may name a project that has no item left.
	Projects     []string `json:"projects,omitempty"`
	HighProjects []int    `json:"highProjects,omitempty"`
	LowProjects  []int    `json:"lowProjects,omitempty"`
	// In such a store, Runs gives by item ID the run of each entry of a
	// known project whose ID does not end with its run's ID, as that of an
	// item that resumes a run does, and of each entry a reader read to tell
	// it from a slot holder with its run ID.
	Runs map[string]ir.DAGRunRef `json:"runs,omitempty"`
	// ProjectsRecorded reports that the index gives the project of every
	// entry. A store that keeps one project's items leaves it unset.
	ProjectsRecorded bool `json:"projectsRecorded,omitempty"`
}

// unknownProject marks an entry whose project the index does not know: a
// reader reads it from the item.
const unknownProject = -1

type queueReadIndexCache struct {
	index         *queueReadIndex
	recordVersion string
}

func newQueueReadIndex() *queueReadIndex {
	return &queueReadIndex{
		Version:  queueIndexVersion,
		Revision: time.Now().UTC().UnixNano(),
		High:     []string{},
		Low:      []string{},
	}
}

func (idx *queueReadIndex) ensureDefaults() {
	if idx.Version == 0 {
		idx.Version = queueIndexVersion
	}
	if idx.Revision == 0 {
		idx.Revision = time.Now().UTC().UnixNano()
	}
	if idx.High == nil {
		idx.High = []string{}
	}
	if idx.Low == nil {
		idx.Low = []string{}
	}
	idx.High = normalizeQueueIndexEntries(idx.High)
	idx.Low = normalizeQueueIndexEntries(idx.Low)
}

func (idx *queueReadIndex) total() int {
	if idx == nil {
		return 0
	}
	return len(idx.High) + len(idx.Low)
}

func (idx *queueReadIndex) touch() {
	now := time.Now().UTC().UnixNano()
	if now <= idx.Revision {
		now = idx.Revision + 1
	}
	idx.Revision = now
}

// append adds the item that queues the run of the project with the given
// ID, "" for the default project. An entry of the item that a build added
// without its project gets it.
func (idx *queueReadIndex) append(priority queue.QueuePriority, itemID, project string, dagRun ir.DAGRunRef) bool {
	if idx.add(priority, itemID, project, dagRun, true) {
		return true
	}
	return idx.ProjectsRecorded && idx.attribute(itemID, project, dagRun)
}

// appendUnattributed adds an item whose project is not known.
func (idx *queueReadIndex) appendUnattributed(priority queue.QueuePriority, itemID string) bool {
	return idx.add(priority, itemID, "", ir.DAGRunRef{}, false)
}

func (idx *queueReadIndex) add(priority queue.QueuePriority, itemID, project string, dagRun ir.DAGRunRef, known bool) bool {
	itemID = normalizeQueueItemID(itemID)
	if itemID == "" {
		return false
	}
	entry := queueIndexEntryName(itemID)
	// A search of the sorted entries keeps a rebuild of a long queue from
	// scanning the entries already added for each item.
	if hasEntry(idx.High, entry) || hasEntry(idx.Low, entry) {
		return false
	}
	switch priority {
	case queue.QueuePriorityHigh:
		idx.High, idx.HighProjects = idx.insert(idx.High, idx.HighProjects, entry, project, known)
	case queue.QueuePriorityLow:
		idx.Low, idx.LowProjects = idx.insert(idx.Low, idx.LowProjects, entry, project, known)
	default:
		return false
	}
	if idx.ProjectsRecorded && known {
		idx.recordRun(itemID, dagRun)
	}
	idx.touch()
	return true
}

// recordRun keeps the run that the item queues when the item's ID does not
// end with the run's ID.
func (idx *queueReadIndex) recordRun(itemID string, dagRun ir.DAGRunRef) {
	if strings.HasSuffix(itemID, "_"+dagRun.ID) {
		return
	}
	if idx.Runs == nil {
		idx.Runs = make(map[string]ir.DAGRunRef)
	}
	idx.Runs[itemID] = dagRun
}

// keepRun records the run that the item queues, as read from the item,
// when the index holds the item and does not have that run for it.
func (idx *queueReadIndex) keepRun(itemID string, dagRun ir.DAGRunRef) bool {
	itemID = normalizeQueueItemID(itemID)
	entry := queueIndexEntryName(itemID)
	if !hasEntry(idx.High, entry) && !hasEntry(idx.Low, entry) {
		return false
	}
	if current, ok := idx.Runs[itemID]; ok && current == dagRun {
		return false
	}
	if idx.Runs == nil {
		idx.Runs = make(map[string]ir.DAGRunRef)
	}
	idx.Runs[itemID] = dagRun
	return true
}

// hasEntry reports whether the sorted entries hold entry.
func hasEntry(entries []string, entry string) bool {
	pos := sort.SearchStrings(entries, entry)
	return pos < len(entries) && entries[pos] == entry
}

// insert adds entry to the sorted entries and, while the index records
// projects, the entry's project at the same place in projects.
func (idx *queueReadIndex) insert(entries []string, projects []int, entry, project string, known bool) ([]string, []int) {
	pos := sort.SearchStrings(entries, entry)
	entries = slices.Insert(entries, pos, entry)
	if idx.ProjectsRecorded {
		ref := unknownProject
		if known {
			ref = idx.projectRef(project)
		}
		projects = slices.Insert(projects, pos, ref)
	}
	return entries, projects
}

// projectRef returns how the index refers to the project with the given
// ID, adding it to Projects when it is new.
func (idx *queueReadIndex) projectRef(project string) int {
	if project == "" {
		return 0
	}
	if i := slices.Index(idx.Projects, project); i >= 0 {
		return i + 1
	}
	idx.Projects = append(idx.Projects, project)
	return len(idx.Projects)
}

// projectAt returns the ID of the project of the entry at offset, "" for
// the default project, and false when the index does not know it.
func (idx *queueReadIndex) projectAt(offset int) (string, bool) {
	refs := idx.HighProjects
	if offset >= len(idx.High) {
		offset -= len(idx.High)
		refs = idx.LowProjects
	}
	if offset < 0 || offset >= len(refs) {
		return "", true
	}
	switch ref := refs[offset]; {
	case ref == unknownProject:
		return "", false
	case ref <= 0 || ref > len(idx.Projects):
		return "", true
	default:
		return idx.Projects[ref-1], true
	}
}

// attribute records the project of the item, "" for the default project,
// and the run it queues, when the index holds the item and does not know
// its project.
func (idx *queueReadIndex) attribute(itemID, project string, dagRun ir.DAGRunRef) bool {
	itemID = normalizeQueueItemID(itemID)
	entry := queueIndexEntryName(itemID)
	for _, side := range []struct {
		entries []string
		refs    []int
	}{{idx.High, idx.HighProjects}, {idx.Low, idx.LowProjects}} {
		pos := sort.SearchStrings(side.entries, entry)
		if pos < len(side.entries) && side.entries[pos] == entry {
			if pos >= len(side.refs) || side.refs[pos] != unknownProject {
				return false
			}
			side.refs[pos] = idx.projectRef(project)
			idx.recordRun(itemID, dagRun)
			return true
		}
	}
	return false
}

// projectsAligned reports whether HighProjects and LowProjects give the
// project of every entry of sorted, distinct High and Low.
func (idx *queueReadIndex) projectsAligned() bool {
	if len(idx.HighProjects) != len(idx.High) || len(idx.LowProjects) != len(idx.Low) {
		return false
	}
	for _, refs := range [][]int{idx.HighProjects, idx.LowProjects} {
		for _, ref := range refs {
			if ref < unknownProject || ref > len(idx.Projects) {
				return false
			}
		}
	}
	// Normalizing reorders or drops entries, which would leave their
	// projects at other places.
	return slices.Equal(idx.High, normalizeQueueIndexEntries(idx.High)) &&
		slices.Equal(idx.Low, normalizeQueueIndexEntries(idx.Low))
}

func (idx *queueReadIndex) removeItemID(itemID string) bool {
	itemID = normalizeQueueItemID(itemID)
	if itemID == "" {
		return false
	}
	removed := removeQueueItemID(&idx.High, &idx.HighProjects, itemID)
	if removeQueueItemID(&idx.Low, &idx.LowProjects, itemID) {
		removed = true
	}
	if removed {
		delete(idx.Runs, itemID)
		idx.touch()
	}
	return removed
}

func (idx *queueReadIndex) itemIDAt(offset int) (string, bool) {
	if offset < 0 {
		return "", false
	}
	if offset < len(idx.High) {
		return queueIndexItemID(idx.High[offset]), true
	}
	offset -= len(idx.High)
	if offset < len(idx.Low) {
		return queueIndexItemID(idx.Low[offset]), true
	}
	return "", false
}

func (idx *queueReadIndex) resolveStart(cursor queueReadCursor) (int, error) {
	if cursor.Offset < 0 {
		return 0, pagination.ErrInvalidCursor
	}
	if cursor.AfterItemID == "" {
		if cursor.Offset != 0 {
			return 0, pagination.ErrInvalidCursor
		}
		return 0, nil
	}

	if cursor.Offset > 0 {
		if itemID, ok := idx.itemIDAt(cursor.Offset - 1); ok && itemID == cursor.AfterItemID {
			return cursor.Offset, nil
		}
	}
	if offset := idx.findItemOffset(cursor.AfterItemID); offset >= 0 {
		return offset + 1, nil
	}
	return 0, pagination.ErrInvalidCursor
}

func (idx *queueReadIndex) slice(start, limit int) []string {
	if start < 0 {
		start = 0
	}
	if limit <= 0 || start >= idx.total() {
		return nil
	}
	end := min(start+limit, idx.total())
	ret := make([]string, 0, end-start)
	for pos := start; pos < end; pos++ {
		itemID, ok := idx.itemIDAt(pos)
		if !ok {
			break
		}
		ret = append(ret, itemID)
	}
	return ret
}

func (idx *queueReadIndex) findItemOffset(itemID string) int {
	itemID = normalizeQueueItemID(itemID)
	for pos, current := range idx.High {
		if queueIndexItemID(current) == itemID {
			return pos
		}
	}
	for pos, current := range idx.Low {
		if queueIndexItemID(current) == itemID {
			return len(idx.High) + pos
		}
	}
	return -1
}

// removeQueueItemID removes the item from target, and its project from
// projects when they are aligned.
func removeQueueItemID(target *[]string, projects *[]int, itemID string) bool {
	itemID = normalizeQueueItemID(itemID)
	for i, current := range *target {
		if queueIndexItemID(current) != itemID {
			continue
		}
		if len(*projects) == len(*target) {
			*projects = slices.Delete(*projects, i, i+1)
		}
		copy((*target)[i:], (*target)[i+1:])
		*target = (*target)[:len(*target)-1]
		return true
	}
	return false
}

func normalizeQueueIndexEntries(entries []string) []string {
	if len(entries) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		fileName := queueIndexEntryName(entry)
		if fileName == "" {
			continue
		}
		if _, ok := seen[fileName]; ok {
			continue
		}
		seen[fileName] = struct{}{}
		out = append(out, fileName)
	}
	sort.Strings(out)
	return out
}

func queueIndexEntryName(itemID string) string {
	itemID = normalizeQueueItemID(itemID)
	if itemID == "" {
		return ""
	}
	return itemID + ".json"
}

func queueIndexItemID(entry string) string {
	return normalizeQueueItemID(entry)
}

func queueIndexRecordID(name string) string {
	return queuePrefix(name) + ".queue-index"
}

func queuePriorityFromItemID(itemID string) queue.QueuePriority {
	itemID = normalizeQueueItemID(itemID)
	if strings.HasPrefix(itemID, "item_high_") {
		return queue.QueuePriorityHigh
	}
	return queue.QueuePriorityLow
}

func (s *QueueStore) loadOrRebuildQueueIndexLocked(ctx context.Context, name string) (*queueReadIndex, error) {
	cached, ok, err := s.cachedQueueIndexLocked(ctx, name)
	if err != nil {
		return nil, err
	}
	if ok {
		return cached, nil
	}

	version, versioned := s.queueIndexVersionLocked(ctx, name)
	rec, err := s.col.Get(ctx, queueIndexRecordID(name))
	if errors.Is(err, persis.ErrNotFound) {
		return s.rebuildQueueIndexLocked(ctx, name)
	}
	if err != nil {
		return nil, err
	}

	loaded, ok := s.queueIndexFromRecord(rec)
	if !ok {
		return s.rebuildQueueIndexLocked(ctx, name)
	}
	s.cacheQueueIndexLocked(name, loaded, version, versioned)
	return loaded, nil
}

func (s *QueueStore) rebuildQueueIndexLocked(ctx context.Context, name string) (*queueReadIndex, error) {
	var rebuilt *queueReadIndex
	err := retryConflict(ctx, func(ctx context.Context) error {
		current, err := s.col.Get(ctx, queueIndexRecordID(name))
		if errors.Is(err, persis.ErrNotFound) {
			current = nil
		} else if errors.Is(err, persis.ErrCorrupt) {
			_, retryErr := removeCorruptRecordForRetry(ctx, s.col, queueIndexRecordID(name), err)
			return retryErr
		} else if err != nil {
			return err
		}

		idx, err := s.buildQueueIndexLocked(ctx, name)
		if err != nil {
			return err
		}
		if err := s.saveQueueIndexLocked(ctx, name, current, idx); err != nil {
			return err
		}
		rebuilt = idx
		return nil
	})
	return rebuilt, err
}

func (s *QueueStore) buildQueueIndexLocked(ctx context.Context, name string) (*queueReadIndex, error) {
	ids, err := s.queueRecordIDs(ctx, queueItemPrefix(name))
	if err != nil {
		return nil, err
	}

	idx := newQueueReadIndex()
	idx.ProjectsRecorded = s.projects
	for _, id := range ids {
		_, itemID, ok := splitQueueRecordID(id)
		if !ok || itemID == "" {
			continue
		}
		priority := queuePriorityFromItemID(itemID)
		// A build runs under the store's lock, so it reads no item: the
		// reader of a shared queue's line learns each item's project, and
		// records it in the index.
		if s.projects {
			idx.appendUnattributed(priority, itemID)
		} else {
			idx.append(priority, itemID, "", ir.DAGRunRef{})
		}
	}
	idx.touch()
	return idx, nil
}

// itemOwner returns the run that the record queues and its project,
// whether that is known, and whether the record is gone. A record that
// cannot be read or decoded leaves its run unknown: it may be any
// project's.
func (s *QueueStore) itemOwner(ctx context.Context, recordID string) (owner projectRun, known, gone bool) {
	rec, err := s.col.Get(ctx, recordID)
	if errors.Is(err, persis.ErrNotFound) {
		return projectRun{}, false, true
	}
	if err != nil {
		return projectRun{}, false, false
	}
	item, err := queueItemFromRecord(rec)
	if err != nil || item.dataErr != nil {
		return projectRun{}, false, false
	}
	return projectRun{project: item.project, dagRun: item.dagRun}, true, false
}

func (s *QueueStore) saveQueueIndexLocked(
	ctx context.Context,
	name string,
	current *persis.Record,
	idx *queueReadIndex,
) error {
	if idx == nil {
		return nil
	}

	recordID := queueIndexRecordID(name)
	if idx.total() == 0 {
		delete(s.indices, name)
		if current == nil {
			return nil
		}
		err := s.col.CompareAndDelete(ctx, current)
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		return err
	}

	idx.ensureDefaults()
	data, err := persis.Encode(idx)
	if err != nil {
		return fmt.Errorf("queue store: encode index: %w", err)
	}
	now := time.Now().UTC()
	createdAt := now
	if current != nil {
		createdAt = current.CreatedAt
	}
	if err := createOrSwap(ctx, s.col, current, &persis.Record{
		ID:        recordID,
		Data:      data,
		CreatedAt: createdAt,
		UpdatedAt: now,
	}); err != nil {
		return err
	}
	// The version after the write may already be another process's, so
	// the next read loads the index again.
	delete(s.indices, name)
	return nil
}

func (s *QueueStore) invalidateQueueIndexLocked(ctx context.Context, name string) {
	_ = s.dropQueueIndexLocked(ctx, name)
}

// dropQueueIndexLocked removes the named queue's index, which is read
// again from its items, and returns why it could not.
func (s *QueueStore) dropQueueIndexLocked(ctx context.Context, name string) error {
	delete(s.indices, name)
	recordID := queueIndexRecordID(name)
	return retryConflict(ctx, func(ctx context.Context) error {
		rec, err := s.col.Get(ctx, recordID)
		switch {
		case errors.Is(err, persis.ErrNotFound):
			return nil
		case errors.Is(err, persis.ErrCorrupt):
			_, err = removeCorruptRecord(ctx, s.col, recordID, time.Time{})
			return err
		case err != nil:
			return err
		}
		err = s.col.CompareAndDelete(ctx, rec)
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		return err
	})
}

func (s *QueueStore) cachedQueueIndexLocked(ctx context.Context, name string) (*queueReadIndex, bool, error) {
	cached, ok := s.indices[name]
	if !ok || cached == nil || cached.index == nil {
		return nil, false, nil
	}
	version, ok, err := s.queueIndexRecordVersion(ctx, name)
	if !ok {
		return nil, false, nil
	}
	if errors.Is(err, persis.ErrNotFound) {
		delete(s.indices, name)
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if version != cached.recordVersion {
		delete(s.indices, name)
		return nil, false, nil
	}
	return cached.index, true, nil
}

// queueIndexVersionLocked returns the version of the named queue's index
// record, and false when it cannot be read. It is read before the record
// that is cached under it, so a write by another process in between leaves
// the cache under the older version, which the next read finds stale.
func (s *QueueStore) queueIndexVersionLocked(ctx context.Context, name string) (string, bool) {
	version, ok, err := s.queueIndexRecordVersion(ctx, name)
	return version, ok && err == nil
}

// cacheQueueIndexLocked keeps idx as the named queue's index at the record
// version read before it, or nothing when that version could not be read.
func (s *QueueStore) cacheQueueIndexLocked(name string, idx *queueReadIndex, version string, versioned bool) {
	if !versioned {
		delete(s.indices, name)
		return
	}
	s.indices[name] = &queueReadIndexCache{
		index:         idx,
		recordVersion: version,
	}
}

func (s *QueueStore) queueIndexRecordVersion(ctx context.Context, name string) (string, bool, error) {
	return collectionRecordVersion(ctx, s.col, queueIndexRecordID(name))
}

func (s *QueueStore) addQueueIndexItemLocked(ctx context.Context, name string, priority queue.QueuePriority, itemID, project string, dagRun ir.DAGRunRef) {
	if err := s.mutateQueueIndexLocked(ctx, name, func(idx *queueReadIndex) bool {
		return idx.append(priority, itemID, project, dagRun)
	}); err != nil {
		s.invalidateQueueIndexLocked(ctx, name)
	}
}

// attributeQueueIndexItemsLocked records in the named queue's index what a
// read learned from items, by item ID: the runs and projects of owners,
// whose projects it did not know, and the runs of runs. It tries once: a
// failure, or a write of another that came first, leaves them for a later
// read to learn again.
func (s *QueueStore) attributeQueueIndexItemsLocked(ctx context.Context, name string, owners map[string]projectRun, runs map[string]ir.DAGRunRef) {
	_ = s.mutateQueueIndexOnceLocked(ctx, name, func(idx *queueReadIndex) bool {
		changed := false
		for itemID, owner := range owners {
			if idx.attribute(itemID, owner.project, owner.dagRun) {
				changed = true
			}
		}
		for itemID, dagRun := range runs {
			if idx.keepRun(itemID, dagRun) {
				changed = true
			}
		}
		return changed
	})
}

func (s *QueueStore) removeQueueIndexItemsLocked(ctx context.Context, name string, itemIDs ...string) {
	if len(itemIDs) == 0 {
		return
	}
	if err := s.mutateQueueIndexLocked(ctx, name, func(idx *queueReadIndex) bool {
		changed := false
		for _, itemID := range itemIDs {
			if idx.removeItemID(itemID) {
				changed = true
			}
		}
		return changed
	}); err != nil {
		s.invalidateQueueIndexLocked(ctx, name)
	}
}

func (s *QueueStore) mutateQueueIndexLocked(
	ctx context.Context,
	name string,
	mutate func(*queueReadIndex) bool,
) error {
	return retryConflict(ctx, func(ctx context.Context) error {
		return s.mutateQueueIndexOnceLocked(ctx, name, mutate)
	})
}

// mutateQueueIndexOnceLocked applies mutate to the named queue's index and
// writes it once, returning [persis.ErrConflict] when another write came
// first.
func (s *QueueStore) mutateQueueIndexOnceLocked(
	ctx context.Context,
	name string,
	mutate func(*queueReadIndex) bool,
) error {
	version, versioned := s.queueIndexVersionLocked(ctx, name)
	current, err := s.col.Get(ctx, queueIndexRecordID(name))
	missing := errors.Is(err, persis.ErrNotFound)
	if missing {
		current = nil
	} else if errors.Is(err, persis.ErrCorrupt) {
		_, retryErr := removeCorruptRecordForRetry(ctx, s.col, queueIndexRecordID(name), err)
		return retryErr
	} else if err != nil {
		return err
	}

	idx, valid := s.queueIndexFromRecord(current)
	if !valid {
		idx, err = s.buildQueueIndexLocked(ctx, name)
		if err != nil {
			return err
		}
	}
	changed := mutate(idx)
	if !missing && valid && !changed {
		s.cacheQueueIndexLocked(name, idx, version, versioned)
		return nil
	}
	return s.saveQueueIndexLocked(ctx, name, current, idx)
}

// queueIndexFromRecord decodes the index in rec, and reports false when it
// is not usable: unreadable, of another version, or, in a store that keeps
// every project's items, without their projects, as an older process
// writes it.
func (s *QueueStore) queueIndexFromRecord(rec *persis.Record) (*queueReadIndex, bool) {
	if rec == nil {
		return nil, false
	}
	var idx queueReadIndex
	if err := persis.Decode(rec, &idx); err != nil || idx.Version != queueIndexVersion {
		return nil, false
	}
	if s.projects && (!idx.ProjectsRecorded || !idx.projectsAligned()) {
		return nil, false
	}
	idx.ensureDefaults()
	return &idx, true
}

func (s *QueueStore) listCursorLocked(ctx context.Context, name string, cursor queueReadCursor, limit int) (pagination.CursorResult[queue.QueuedItemData], error) {
	idx, err := s.loadOrRebuildQueueIndexLocked(ctx, name)
	if err != nil {
		return pagination.CursorResult[queue.QueuedItemData]{}, err
	}

	for attempt := range 2 {
		start, err := idx.resolveStart(cursor)
		if err != nil {
			return pagination.CursorResult[queue.QueuedItemData]{}, err
		}

		itemIDs := idx.slice(start, limit)
		items, missing, err := s.queueItemsByID(ctx, name, itemIDs)
		if err != nil {
			return pagination.CursorResult[queue.QueuedItemData]{}, err
		}
		if missing && attempt == 0 {
			idx, err = s.rebuildQueueIndexLocked(ctx, name)
			if err != nil {
				return pagination.CursorResult[queue.QueuedItemData]{}, err
			}
			continue
		}

		hasMore := start+len(itemIDs) < idx.total()
		nextCursor := ""
		if hasMore && len(itemIDs) > 0 {
			nextCursor = encodeQueueCursor(name, start+len(itemIDs), itemIDs[len(itemIDs)-1])
		}
		return pagination.CursorResult[queue.QueuedItemData]{
			Items:      items,
			HasMore:    hasMore,
			NextCursor: nextCursor,
		}, nil
	}

	return pagination.CursorResult[queue.QueuedItemData]{Items: []queue.QueuedItemData{}}, nil
}

func (s *QueueStore) queueItemsByID(ctx context.Context, name string, itemIDs []string) ([]queue.QueuedItemData, bool, error) {
	items := make([]queue.QueuedItemData, 0, len(itemIDs))
	missing := false
	for _, itemID := range itemIDs {
		recordID := queueRecordID(name, itemID)
		rec, err := s.col.Get(ctx, recordID)
		if errors.Is(err, persis.ErrNotFound) {
			missing = true
			continue
		}
		if err != nil {
			item, invalidErr := invalidQueueItemFromRecordID(recordID, err)
			if invalidErr != nil {
				return nil, false, invalidErr
			}
			items = append(items, item)
			continue
		}
		item, err := queueItemFromRecord(rec)
		if err != nil {
			return nil, false, err
		}
		items = append(items, item)
	}
	return items, missing, nil
}
