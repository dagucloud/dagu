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
	// reading them: 0 for the default project, and n for Projects[n-1].
	// Projects may name a project that has no item left.
	Projects     []string `json:"projects,omitempty"`
	HighProjects []int    `json:"highProjects,omitempty"`
	LowProjects  []int    `json:"lowProjects,omitempty"`
	// ProjectsRecorded reports that the index gives the project of every
	// entry. A store that keeps one project's items leaves it unset.
	ProjectsRecorded bool `json:"projectsRecorded,omitempty"`
}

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

// append adds the item of the project with the given ID, "" for the
// default project.
func (idx *queueReadIndex) append(priority queue.QueuePriority, itemID, project string) bool {
	itemID = normalizeQueueItemID(itemID)
	if itemID == "" || idx.findItemOffset(itemID) >= 0 {
		return false
	}
	entry := queueIndexEntryName(itemID)
	switch priority {
	case queue.QueuePriorityHigh:
		idx.High, idx.HighProjects = idx.insert(idx.High, idx.HighProjects, entry, project)
	case queue.QueuePriorityLow:
		idx.Low, idx.LowProjects = idx.insert(idx.Low, idx.LowProjects, entry, project)
	default:
		return false
	}
	idx.touch()
	return true
}

// insert adds entry to the sorted entries and, while the index records
// projects, the entry's project at the same place in projects.
func (idx *queueReadIndex) insert(entries []string, projects []int, entry, project string) ([]string, []int) {
	pos := sort.SearchStrings(entries, entry)
	entries = slices.Insert(entries, pos, entry)
	if idx.ProjectsRecorded {
		projects = slices.Insert(projects, pos, idx.projectRef(project))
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
// the default project.
func (idx *queueReadIndex) projectAt(offset int) string {
	refs := idx.HighProjects
	if offset >= len(idx.High) {
		offset -= len(idx.High)
		refs = idx.LowProjects
	}
	if offset < 0 || offset >= len(refs) || refs[offset] <= 0 || refs[offset] > len(idx.Projects) {
		return ""
	}
	return idx.Projects[refs[offset]-1]
}

// projectsAligned reports whether HighProjects and LowProjects give the
// project of every entry of sorted, distinct High and Low.
func (idx *queueReadIndex) projectsAligned() bool {
	if len(idx.HighProjects) != len(idx.High) || len(idx.LowProjects) != len(idx.Low) {
		return false
	}
	for _, refs := range [][]int{idx.HighProjects, idx.LowProjects} {
		for _, ref := range refs {
			if ref < 0 || ref > len(idx.Projects) {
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

// resumeAt is resolveStart, except that once the item the cursor names has
// left the queue, it resumes at the place that item held in line, which its
// ID gives: its priority, then when it was queued.
func (idx *queueReadIndex) resumeAt(cursor queueReadCursor) (int, error) {
	start, err := idx.resolveStart(cursor)
	if err == nil || !queueItemIDPattern.MatchString(cursor.AfterItemID) {
		return start, err
	}
	entry := queueIndexEntryName(cursor.AfterItemID)
	if queuePriorityFromItemID(cursor.AfterItemID) == queue.QueuePriorityHigh {
		return sort.SearchStrings(idx.High, entry), nil
	}
	return len(idx.High) + sort.SearchStrings(idx.Low, entry), nil
}

// sharedIndexPage is a page of a queue that every project shares, as its
// index alone gives it.
type sharedIndexPage struct {
	// ids are the items picked, and last is the offset of the last one.
	ids  []string
	last int
	// more reports that more items to pick follow the page.
	more bool
	// hidden counts the items of the other projects in the whole queue.
	hidden int
}

// sharedPage picks, from offset start on, up to limit items that visible
// accepts by their project, and counts the items of the other projects in
// the whole queue. Items in skip are passed over and not counted.
func (idx *queueReadIndex) sharedPage(start, limit int, visible func(string) bool, skip map[string]struct{}) sharedIndexPage {
	var page sharedIndexPage
	for pos := range idx.total() {
		id, _ := idx.itemIDAt(pos)
		if _, ok := skip[id]; ok {
			continue
		}
		switch {
		case !visible(idx.projectAt(pos)):
			page.hidden++
		case pos < start:
		case len(page.ids) >= limit:
			page.more = true
		default:
			page.ids = append(page.ids, id)
			page.last = pos
		}
	}
	return page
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
	s.cacheQueueIndexLocked(ctx, name, loaded)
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
		project := ""
		if s.projects {
			var gone bool
			project, gone, err = s.itemProject(ctx, id)
			if err != nil {
				return nil, err
			}
			if gone {
				continue
			}
		}
		idx.append(queuePriorityFromItemID(itemID), itemID, project)
	}
	idx.touch()
	return idx, nil
}

// itemProject returns the ID of the project whose run the record queues,
// and whether the record is gone. A corrupt record names no project, so it
// counts as the default project's.
func (s *QueueStore) itemProject(ctx context.Context, recordID string) (string, bool, error) {
	rec, err := s.col.Get(ctx, recordID)
	switch {
	case errors.Is(err, persis.ErrNotFound):
		return "", true, nil
	case errors.Is(err, persis.ErrCorrupt):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	item, err := queueItemFromRecord(rec)
	if err != nil {
		return "", false, nil
	}
	return item.project, false, nil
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
	s.cacheQueueIndexLocked(ctx, name, idx)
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

func (s *QueueStore) cacheQueueIndexLocked(ctx context.Context, name string, idx *queueReadIndex) {
	version, ok, err := s.queueIndexRecordVersion(ctx, name)
	if !ok || err != nil {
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

func (s *QueueStore) addQueueIndexItemLocked(ctx context.Context, name string, priority queue.QueuePriority, itemID, project string) {
	if err := s.mutateQueueIndexLocked(ctx, name, func(idx *queueReadIndex) bool {
		return idx.append(priority, itemID, project)
	}); err != nil {
		s.invalidateQueueIndexLocked(ctx, name)
	}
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
			s.cacheQueueIndexLocked(ctx, name, idx)
			return nil
		}
		return s.saveQueueIndexLocked(ctx, name, current, idx)
	})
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
