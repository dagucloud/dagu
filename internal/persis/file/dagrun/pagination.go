// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dagrun/dagrunindex"
)

// dagRunListKey places a run in a list. All of it is read from the path of
// the run directory, so a run is placed before its status is read.
type dagRunListKey struct {
	Timestamp time.Time
	// DAGDir is the name of the directory that holds the runs of the DAG.
	DAGDir   string
	DAGRunID string
}

type dagRunListItem struct {
	Key    dagRunListKey
	Status *ir.DAGRunStatus
	// whole is the run whose whole status replaces Status once the item is
	// in a page. Status is then a summary of the run index, or nil when the
	// list has read no status of the run yet.
	whole *DAGRun
}

// compareDagRunListKeys orders runs newest first. The timestamp of a run
// directory has whole seconds: within one second, runs follow the names of
// their DAG directories, and a larger run ID comes first, as generated IDs
// grow with time.
func compareDagRunListKeys(a, b dagRunListKey) int {
	switch {
	case a.Timestamp.After(b.Timestamp):
		return -1
	case a.Timestamp.Before(b.Timestamp):
		return 1
	case a.DAGDir < b.DAGDir:
		return -1
	case a.DAGDir > b.DAGDir:
		return 1
	case a.DAGRunID > b.DAGRunID:
		return -1
	case a.DAGRunID < b.DAGRunID:
		return 1
	default:
		return 0
	}
}

// QueryStatuses executes a normalized status query.
func (store *Store) QueryStatuses(ctx context.Context, query persis.DAGRunStatusQuery) (persis.DAGRunStatusPage, error) {
	items, nextCursor, err := store.listStatusesOrdered(ctx, query)
	if err != nil {
		return persis.DAGRunStatusPage{}, err
	}

	return persis.DAGRunStatusPage{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

func (store *Store) listStatusesOrdered(
	ctx context.Context,
	opts persis.DAGRunStatusQuery,
) ([]*ir.DAGRunStatus, string, error) {
	cursorKey, err := decodeQueryCursor(opts.Cursor, opts, store.baseDir)
	if err != nil {
		return nil, "", err
	}

	limit := opts.Limit
	target := limit
	if target == 0 {
		target = math.MaxInt
	}
	if target < math.MaxInt {
		target++
	}

	iterOpts := statusIterOptions{seek: cursorKey.Timestamp, hasSeek: opts.Cursor != ""}
	if limit > 0 {
		iterOpts.pageTarget = target
	}
	iterators, err := store.newStatusIterators(ctx, opts, iterOpts)
	if err != nil {
		return nil, "", err
	}

	// One bound covers the reads of the whole call: the first days of its
	// DAGs, read at once here, and the runs that a day index misses, read at
	// once wherever the call loads a day. A large first day is held back and
	// loaded after the others, one at a time, as a day load holds memory for
	// each of its runs. Errors follow the order of the DAGs, as when reading
	// one at a time. A DAG with no runs leaves its heap item empty.
	reads := newListReads()
	ctx = dagrunindex.WithReadEach(ctx, reads.forEach)
	pq := make(dagRunIteratorHeap, len(iterators))
	first := func(i int) error {
		item, err := iterators[i].Next(ctx)
		if item != nil {
			pq[i] = dagRunHeapItem{Iterator: iterators[i], Item: *item}
		}
		return err
	}
	errs := make([]error, len(iterators))
	stopped := reads.forEach(ctx, len(iterators), func(i int) error {
		iterators[i].holdLargeDay = true
		errs[i] = first(i)
		iterators[i].holdLargeDay = false
		if errors.Is(errs[i], errLargeDayHeld) {
			return nil
		}
		return errs[i]
	})
	for i, err := range errs {
		if errors.Is(err, errLargeDayHeld) {
			err = first(i)
		}
		if err != nil {
			return nil, "", err
		}
	}
	if stopped != nil {
		return nil, "", stopped
	}
	pq = slices.DeleteFunc(pq, func(item dagRunHeapItem) bool { return item.Iterator == nil })
	heap.Init(&pq)

	statuses := make([]*ir.DAGRunStatus, 0, min(target, len(iterators)))
	keys := make([]dagRunListKey, 0, cap(statuses))

	for pq.Len() > 0 && len(statuses) < target {
		current := heap.Pop(&pq).(dagRunHeapItem)
		if opts.Cursor == "" || compareDagRunListKeys(current.Item.Key, cursorKey) > 0 {
			// The item past the limit only tells that a next page exists.
			beyondPage := limit > 0 && len(statuses) == limit
			if status := store.pageStatus(ctx, current.Item, beyondPage, store.queryCache(opts)); status != nil {
				statuses = append(statuses, status)
				keys = append(keys, current.Item.Key)
			}
		}

		nextItem, err := current.Iterator.Next(ctx)
		if err != nil {
			return nil, "", err
		}
		if nextItem != nil {
			current.Item = *nextItem
			heap.Push(&pq, current)
		}
	}

	if limit <= 0 || len(statuses) <= limit {
		return statuses, "", nil
	}

	nextCursor, err := encodeQueryCursor(opts, keys[limit-1])
	if err != nil {
		return nil, "", err
	}
	return statuses[:limit], nextCursor, nil
}

// pageStatus returns the status that a page lists for an item, or nil when
// its whole status cannot be read. An item beyond the page keeps a summary
// it has, since no page lists it. An item with no summary is read around the
// cache, so a small page keeps nothing between calls. A whole status that
// replaces a summary goes through the cache.
func (store *Store) pageStatus(ctx context.Context, item dagRunListItem, beyondPage bool, cache *fileutil.Cache[*ir.DAGRunStatus]) *ir.DAGRunStatus {
	if item.whole == nil || (beyondPage && item.Status != nil) {
		return item.Status
	}
	if item.Status == nil {
		cache = nil
	}
	return store.resolveStatus(ctx, item.whole, cache, nil, nil, nil, false)
}

// listReadLimit is the most reads that one list call makes at once: of the
// first days of its DAGs, and of the runs that a day index misses.
const listReadLimit = 8

// listReads bounds the reads of one list call. The goroutine of the call
// reads too, so its helpers hold one slot fewer than the limit. A helper
// starts only on a free slot and no read waits for one, so a read may itself
// read several at once.
type listReads struct {
	slots chan struct{}
}

func newListReads() *listReads {
	return &listReads{slots: make(chan struct{}, listReadLimit-1)}
}

// forEach calls read for each index below n, in order, on the calling
// goroutine and on helpers that free slots allow, and returns once all are
// done. It starts no read after one fails or ctx ends. It returns the error
// of the lowest index that failed, or the error of ctx when ctx ended before
// every index was read.
func (r *listReads) forEach(ctx context.Context, n int, read func(i int) error) error {
	var (
		mu       sync.Mutex
		next     int
		failedAt = n
		failure  error
		helpers  sync.WaitGroup
	)
	take := func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		if next >= failedAt || ctx.Err() != nil {
			return 0, false
		}
		next++
		return next - 1, true
	}
	var work func()
	work = func() {
		for i, ok := take(); ok; i, ok = take() {
			if i+1 < n {
				select {
				case r.slots <- struct{}{}:
					helpers.Go(func() {
						defer func() { <-r.slots }()
						work()
					})
				default:
				}
			}
			if err := read(i); err != nil {
				mu.Lock()
				if i < failedAt {
					failedAt, failure = i, err
				}
				mu.Unlock()
			}
		}
	}
	work()
	helpers.Wait()
	if failure == nil && next < n {
		return ctx.Err()
	}
	return failure
}

// statusIterOptions tunes how the iterators of one list call read days.
type statusIterOptions struct {
	// pageTarget is the number of items the list needs, or zero to read
	// every day whole.
	pageTarget int
	// seek is the cursor's creation time. Newer runs sort before the cursor,
	// so they are skipped without being read.
	seek    time.Time
	hasSeek bool
}

func (store *Store) newStatusIterators(ctx context.Context, opts persis.DAGRunStatusQuery, iterOpts statusIterOptions) ([]*dagRunStatusIterator, error) {
	// Parsed before any root is read, so an invalid filter fails even when
	// no DAG has runs.
	labelFilters, err := ir.ParseLabelFilters(opts.Labels)
	if err != nil {
		return nil, err
	}

	var roots []DataRoot
	if opts.ExactName == "" {
		listed, err := store.listRoot(ctx, "")
		if err != nil {
			return nil, fmt.Errorf("failed to list root directories: %w", err)
		}
		roots = listed
	} else {
		roots = append(roots, store.dataRoot(opts.ExactName))
	}

	excluded := dagDirNames(opts.ExcludeDAGNames)
	iterators := make([]*dagRunStatusIterator, 0, len(roots))
	for _, root := range roots {
		if _, skip := excluded[root.prefix]; skip {
			continue
		}
		iterator, err := newDAGRunStatusIterator(store, root, opts, iterOpts, labelFilters)
		if err != nil {
			return nil, err
		}
		iterators = append(iterators, iterator)
	}

	return iterators, nil
}

type dagRunStatusIterator struct {
	store           *Store
	root            DataRoot
	opts            persis.DAGRunStatusQuery
	iterOpts        statusIterOptions
	start           time.Time
	end             time.Time
	dayPaths        []string
	dayIndex        int
	dayItems        []dagRunListItem
	dayItemIndex    int
	day             *lazyDay
	labelFilters    []ir.LabelFilter
	statusesFilter  map[ir.Status]struct{}
	hasStatusFilter bool
	// preferFull reads the remaining days whole once a filter has proven
	// too selective for reading runs one by one.
	preferFull bool
	// deferred lists runs from the names of their directories and leaves
	// each status to be read once its run reaches the page. A page of at
	// most pageOnlyLimit runs does so when no filter needs a status and it
	// does not ask for whole statuses.
	deferred bool
	// runDay is the day that deferred listing reads, and runEntries are its
	// entries not listed yet, sorted by name, so the newest run is last.
	runDay     string
	runEntries []os.DirEntry
	// holdLargeDay makes Next hold back a day of largeDayRuns runs or more
	// that it would read, and return errLargeDayHeld. A day read lazily keeps
	// its entries anyway, so it is held once its lazy read is set up. A later
	// Next lists any other held day again: the entries of all such days
	// together would grow with the runs.
	holdLargeDay bool
}

// errLargeDayHeld tells that Next held back a large day.
var errLargeDayHeld = errors.New("large day held back")

// lazyDay reads one large day newest first, one group of runs created in the
// same second at a time, so a page reads about as many runs as it lists.
type lazyDay struct {
	path string
	// entries are sorted by name, and so by creation time.
	entries []os.DirEntry
	// pos is the end of the entries not read yet.
	pos  int
	runs int
	// index lists finished runs without reading their statuses.
	index *dagrunindex.DayIndex
	// before is the creation time of the last group handled. Falling back to
	// a whole-day read takes only the runs created before it.
	before   time.Time
	resolved int
	accepted int
	rejected int
}

// statusListTuning decides when a list reads a day lazily and when it stops,
// and which first days it loads alone.
type statusListTuning struct {
	// minDayRuns is the fewest runs a day needs to be read lazily.
	minDayRuns int
	// pagesPerDay is the number of pages a day must hold to be read lazily.
	pagesPerDay int
	// resolveShare caps the runs a lazy day reads at runs/resolveShare.
	resolveShare int
	// rejectFloor and rejectRatio detect a selective filter: past
	// rejectFloor rejected runs, and rejectRatio times as many rejected as
	// accepted, the rest of the day is read whole.
	rejectFloor int
	rejectRatio int
	// largeDayRuns is the fewest runs of a first day that a list loads alone,
	// after the first days of its other DAGs.
	largeDayRuns int
}

// defaultStatusListTuning reads a day lazily only when it is large enough
// that reading runs one by one beats reading the day whole.
var defaultStatusListTuning = statusListTuning{
	minDayRuns:   1024,
	pagesPerDay:  8,
	resolveShare: 8,
	rejectFloor:  64,
	rejectRatio:  4,
	largeDayRuns: 1024,
}

func newDAGRunStatusIterator(store *Store, root DataRoot, opts persis.DAGRunStatusQuery, iterOpts statusIterOptions, labelFilters []ir.LabelFilter) (*dagRunStatusIterator, error) {
	// Days after the cursor's hold only runs that sort before it.
	dayListEnd := opts.To
	if iterOpts.hasSeek && (dayListEnd.IsZero() || iterOpts.seek.Before(dayListEnd.Time)) {
		dayListEnd = persis.NewUTC(iterOpts.seek)
	}
	dayPaths, err := listDayPathsInRange(root, opts.From, dayListEnd)
	if err != nil {
		return nil, err
	}
	start, end := effectiveTimeRange(opts.From, opts.To)

	statusesFilter := make(map[ir.Status]struct{}, len(opts.Statuses))
	for _, status := range opts.Statuses {
		statusesFilter[status] = struct{}{}
	}

	return &dagRunStatusIterator{
		store:           store,
		root:            root,
		opts:            opts,
		iterOpts:        iterOpts,
		start:           start,
		end:             end,
		dayPaths:        dayPaths,
		labelFilters:    labelFilters,
		statusesFilter:  statusesFilter,
		hasStatusFilter: len(statusesFilter) > 0,
		deferred:        opts.Limit > 0 && opts.Limit <= pageOnlyLimit && !opts.FullStatus && !filtersByStatus(opts, labelFilters),
	}, nil
}

// pageOnlyLimit is the largest page that reads the statuses of its own runs
// alone. Each of them is parsed on every call, a cost that grows with the
// size of a status. A larger page, such as a metrics scrape of 1,000, reads
// whole days: from the day index, without parsing, where the day has one,
// and through the status cache otherwise. A page of whole statuses does the
// same and keeps them in the cache, so a refetch parses none.
const pageOnlyLimit = 100

// filtersByStatus reports whether the query keeps or drops a run by what
// its status holds.
func filtersByStatus(opts persis.DAGRunStatusQuery, labelFilters []ir.LabelFilter) bool {
	return len(opts.Statuses) > 0 || len(labelFilters) > 0 || opts.Name != "" ||
		(opts.WorkspaceFilter != nil && opts.WorkspaceFilter.Enabled) ||
		opts.ExcludeBackfill || opts.OnlyBackfill || opts.BackfillID != ""
}

func (it *dagRunStatusIterator) Next(ctx context.Context) (*dagRunListItem, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		if it.dayItemIndex < len(it.dayItems) {
			item := it.dayItems[it.dayItemIndex]
			it.dayItemIndex++
			return &item, nil
		}

		if len(it.runEntries) > 0 {
			if item, ok := it.nextRunEntry(); ok {
				return &item, nil
			}
			continue
		}

		if it.day != nil {
			items, err := it.nextLazyGroup(ctx)
			if err != nil {
				return nil, err
			}
			it.dayItems = items
			it.dayItemIndex = 0
			continue
		}

		if it.dayIndex >= len(it.dayPaths) {
			return nil, nil
		}

		dayPath := it.dayPaths[it.dayIndex]
		it.dayIndex++
		entries, err := os.ReadDir(dayPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read day directory %s: %w", dayPath, err)
		}

		if it.deferred {
			it.runDay = dayPath
			it.runEntries = entries
			continue
		}
		runs := countDAGRunDirs(entries)
		lazy := it.readsLazily(runs)
		held := it.holdLargeDay && runs >= it.store.listTuning.largeDayRuns
		if held && !lazy {
			it.dayIndex--
			return nil, errLargeDayHeld
		}
		if lazy {
			it.day = &lazyDay{
				path:    dayPath,
				entries: entries,
				pos:     len(entries),
				runs:    runs,
				index:   dagrunindex.NewDayIndex(dayPath, runs/it.store.listTuning.resolveShare),
			}
			if held {
				return nil, errLargeDayHeld
			}
			continue
		}
		items, err := it.loadDay(ctx, dayPath, entries, time.Time{})
		if err != nil {
			return nil, err
		}
		it.dayItems = items
		it.dayItemIndex = 0
	}
}

// nextRunEntry takes the newest entry off the day that deferred listing
// reads. It returns the entry as an item with no status, or false when the
// entry is no run that the list shows.
func (it *dagRunStatusIterator) nextRunEntry() (dagRunListItem, bool) {
	last := len(it.runEntries) - 1
	entry := it.runEntries[last]
	it.runEntries = it.runEntries[:last]
	if !entry.IsDir() || !strings.HasPrefix(entry.Name(), DAGRunDirPrefix) {
		return dagRunListItem{}, false
	}
	run, err := it.store.dagRun(filepath.Join(it.runDay, entry.Name()))
	if err != nil || !it.allowsTimestamp(run.timestamp, time.Time{}) ||
		(it.opts.DAGRunID != "" && !strings.Contains(run.dagRunID, it.opts.DAGRunID)) {
		return dagRunListItem{}, false
	}
	return dagRunListItem{Key: it.listKey(run), whole: run}, true
}

// listKey places a run of the iterator's DAG in the list.
func (it *dagRunStatusIterator) listKey(run *DAGRun) dagRunListKey {
	return dagRunListKey{Timestamp: run.timestamp.UTC(), DAGDir: it.root.prefix, DAGRunID: run.dagRunID}
}

// readsLazily reports whether a day with this many runs is read lazily.
func (it *dagRunStatusIterator) readsLazily(runs int) bool {
	if it.iterOpts.pageTarget == 0 || it.preferFull {
		return false
	}
	tuning := it.store.listTuning
	return runs >= max(tuning.minDayRuns, tuning.pagesPerDay*it.iterOpts.pageTarget)
}

// loadDay reads a whole day and returns its matching runs created before
// before, or all of them when before is zero, newest first.
func (it *dagRunStatusIterator) loadDay(ctx context.Context, dayPath string, entries []os.DirEntry, before time.Time) ([]dagRunListItem, error) {
	runs, err := it.store.loadDayRuns(ctx, dayPath, entries, it.statusesFilter, it.hasStatusFilter)
	if err != nil {
		return nil, err
	}

	items := make([]dagRunListItem, 0, len(runs))
	for _, run := range runs {
		if !it.allowsTimestamp(run.timestamp, before) {
			continue
		}
		if item, ok := it.toListItem(ctx, run); ok {
			items = append(items, item)
		}
	}

	sortDayItems(items)
	return items, nil
}

// nextLazyGroup returns the next matching runs of the lazy day, newest
// first. Once reading runs one by one stops paying off, it returns the rest
// of the day read whole. It returns no items when the day is done.
func (it *dagRunStatusIterator) nextLazyGroup(ctx context.Context) ([]dagRunListItem, error) {
	day := it.day
	tuning := it.store.listTuning
	for day.pos > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		group, groupStart := nextRunGroup(day.entries, day.pos)
		runs := make([]*DAGRun, 0, len(group))
		for _, entry := range group {
			if run, err := it.store.dagRun(filepath.Join(day.path, entry.Name())); err == nil {
				runs = append(runs, run)
			}
		}
		if len(runs) == 0 {
			day.pos = groupStart
			continue
		}

		created := runs[0].timestamp
		if !it.opts.From.IsZero() && created.Before(it.start) {
			break
		}
		if !it.allowsTimestamp(created, time.Time{}) {
			day.pos = groupStart
			day.before = created
			continue
		}

		selective := day.rejected > tuning.rejectFloor && day.rejected > tuning.rejectRatio*day.accepted
		if selective || day.resolved+len(runs) > day.runs/tuning.resolveShare {
			it.preferFull = it.preferFull || selective
			it.day = nil
			return it.loadDay(ctx, day.path, day.entries, day.before)
		}

		items := make([]dagRunListItem, 0, len(runs))
		// Index lookups go from the newest run directory down.
		for _, run := range slices.Backward(runs) {
			if entry, ok := day.index.Lookup(filepath.Base(run.baseDir), run.timestamp); ok {
				run.summary = summaryFromIndexEntry(entry)
			}
			if item, ok := it.toListItem(ctx, run); ok {
				items = append(items, item)
			}
		}
		day.resolved += len(runs)
		day.accepted += len(items)
		day.rejected += len(runs) - len(items)
		day.pos = groupStart
		day.before = created
		if len(items) > 0 {
			sortDayItems(items)
			return items, nil
		}
	}

	it.day = nil
	return nil, nil
}

// dagRunDirTimePrefixLen is the length of "dag-run_YYYYMMDD_HHMMSSZ_", the
// part of a run directory name set by its creation time.
var dagRunDirTimePrefixLen = len(DAGRunDirPrefix) + len("20060102_150405Z_")

// nextRunGroup returns the run directories that share a creation second
// with entries[end-1], and the index where they start. Entries are sorted by
// name, so that group is contiguous. An entry with no creation time in its
// name forms a group of its own with no runs.
func nextRunGroup(entries []os.DirEntry, end int) ([]os.DirEntry, int) {
	name := entries[end-1].Name()
	if len(name) < dagRunDirTimePrefixLen || !strings.HasPrefix(name, DAGRunDirPrefix) {
		return nil, end - 1
	}

	prefix := name[:dagRunDirTimePrefixLen]
	start := end - 1
	for start > 0 && strings.HasPrefix(entries[start-1].Name(), prefix) {
		start--
	}

	group := make([]os.DirEntry, 0, end-start)
	for _, entry := range entries[start:end] {
		if entry.IsDir() {
			group = append(group, entry)
		}
	}
	return group, start
}

// allowsTimestamp reports whether a run created at ts is in the query's
// range, not newer than the cursor, and created before before when that is
// set.
func (it *dagRunStatusIterator) allowsTimestamp(ts, before time.Time) bool {
	if !inTimeRange(ts, it.start, it.end, it.opts.From.IsZero(), it.opts.To.IsZero()) {
		return false
	}
	if it.iterOpts.hasSeek && ts.After(it.iterOpts.seek) {
		return false
	}
	return before.IsZero() || ts.Before(before)
}

// toListItem reads a run into a list item, or reports false when the run is
// unreadable or filtered out.
func (it *dagRunStatusIterator) toListItem(ctx context.Context, run *DAGRun) (dagRunListItem, bool) {
	if it.opts.DAGRunID != "" && !strings.Contains(run.dagRunID, it.opts.DAGRunID) {
		return dagRunListItem{}, false
	}
	var whole *DAGRun
	if it.opts.FullStatus && run.summary != nil {
		// A summary of the run index has no nodes. It filters and orders the
		// run, and the status itself is read only when the run is in a page.
		copied := *run
		copied.summary = nil
		whole = &copied
	}
	status := it.store.resolveStatus(ctx, run, it.store.queryCache(it.opts), it.labelFilters, it.opts.WorkspaceFilter, it.statusesFilter, it.hasStatusFilter)
	if status == nil || (it.opts.ExcludeBackfill && status.BackfillID != "") ||
		(it.opts.OnlyBackfill && status.BackfillID == "") ||
		(it.opts.BackfillID != "" && status.BackfillID != it.opts.BackfillID) {
		return dagRunListItem{}, false
	}
	if it.opts.Name != "" && !containsFold(status.Name, it.opts.Name) {
		return dagRunListItem{}, false
	}
	key := it.listKey(run)
	// The run ID is a slice of the path of the run, which the item need not
	// keep.
	key.DAGRunID = strings.Clone(key.DAGRunID)
	return dagRunListItem{Key: key, Status: status, whole: whole}, true
}

func containsFold(value, query string) bool {
	return strings.Contains(strings.ToLower(value), strings.ToLower(query))
}

func effectiveTimeRange(from, to persis.TimeInUTC) (time.Time, time.Time) {
	start := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Now().UTC()
	if !from.IsZero() {
		start = from.Time
	}
	if !to.IsZero() {
		end = to.Time
	}
	return start, end
}

// shortRangeMonths is the most calendar months a range spans for its days to
// be found by listing its months alone.
const shortRangeMonths = 2

// monthsSpanned returns the number of calendar months from start to end.
func monthsSpanned(start, end time.Time) int {
	return (end.Year()-start.Year())*12 + int(end.Month()) - int(start.Month()) + 1
}

// listDayPathsInRange returns the day directories of root from from to to,
// newest first.
func listDayPathsInRange(root DataRoot, from, to persis.TimeInUTC) ([]string, error) {
	start, end := effectiveTimeRange(from, to)
	if monthsSpanned(start, end) <= shortRangeMonths {
		return listDayPathsByMonth(root, start, end)
	}
	return walkDayPaths(root, start, end)
}

// listDayPathsByMonth finds the days of a short range by listing only its
// month directories, newest first. When a month cannot be listed, the days
// are found by a walk from the top instead. A missing month may be a miss
// that an NFS client remembers for up to a minute, and the walk reads each
// directory afresh as it opens it to list it. It also skips an entry that is
// no directory, such as a file in place of a month.
func listDayPathsByMonth(root DataRoot, start, end time.Time) ([]string, error) {
	first := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
	last := time.Date(end.Year(), end.Month(), 1, 0, 0, 0, 0, time.UTC)
	var dayPaths []string
	for month := last; !month.Before(first); month = month.AddDate(0, -1, 0) {
		monthPath := filepath.Join(root.dagRunsDir, month.Format("2006"), month.Format("01"))
		entries, err := fileutil.ReadDir(monthPath)
		if err != nil {
			return walkDayPaths(root, start, end)
		}
		for _, entry := range slices.Backward(entries) {
			day := entry.Name()
			if !entry.IsDir() || !reDay.MatchString(day) {
				continue
			}
			dayInt, _ := strconv.Atoi(day)
			if (month.Equal(first) && dayInt < start.Day()) || (month.Equal(last) && dayInt > end.Day()) {
				continue
			}
			dayPaths = append(dayPaths, filepath.Join(monthPath, day))
		}
	}
	return dayPaths, nil
}

// walkDayPaths finds the days of a range by listing its years, months and
// days, newest first.
func walkDayPaths(root DataRoot, startDate, endDate time.Time) ([]string, error) {
	years, err := listDirsSorted(root.dagRunsDir, true, reYear)
	if err != nil {
		return nil, fmt.Errorf("list years in %s: %w", root.dagRunsDir, err)
	}

	dayPaths := make([]string, 0)
	for _, year := range years {
		yearInt, _ := strconv.Atoi(year)
		if yearInt < startDate.Year() || yearInt > endDate.Year() {
			continue
		}

		yearPath := filepath.Join(root.dagRunsDir, year)
		months, err := listDirsSorted(yearPath, true, reMonth)
		if err != nil {
			return nil, fmt.Errorf("list months in %s: %w", yearPath, err)
		}

		for _, month := range months {
			monthInt, _ := strconv.Atoi(month)
			if (yearInt == startDate.Year() && monthInt < int(startDate.Month())) ||
				(yearInt == endDate.Year() && monthInt > int(endDate.Month())) {
				continue
			}

			monthPath := filepath.Join(yearPath, month)
			days, err := listDirsSorted(monthPath, true, reDay)
			if err != nil {
				return nil, fmt.Errorf("list days in %s: %w", monthPath, err)
			}

			for _, day := range days {
				dayInt, _ := strconv.Atoi(day)
				if (yearInt == startDate.Year() && monthInt == int(startDate.Month()) && dayInt < startDate.Day()) ||
					(yearInt == endDate.Year() && monthInt == int(endDate.Month()) && dayInt > endDate.Day()) {
					continue
				}

				dayPaths = append(dayPaths, filepath.Join(monthPath, day))
			}
		}
	}

	return dayPaths, nil
}

func (store *Store) loadDayRuns(ctx context.Context, dayPath string, dayEntries []os.DirEntry, statusesFilter map[ir.Status]struct{}, hasStatusFilter bool) ([]*DAGRun, error) {
	indexEntries, _, indexErr := dagrunindex.TryLoadForDay(ctx, dayPath, dayEntries)
	if err := ctx.Err(); err != nil {
		// A day that the end of the call stopped is not read run by run.
		return nil, err
	}
	if indexErr == nil && indexEntries != nil && len(indexEntries) == countDAGRunDirs(dayEntries) {
		runs := make([]*DAGRun, 0, len(indexEntries))
		for _, indexEntry := range indexEntries {
			if hasStatusFilter {
				if _, ok := statusesFilter[indexEntry.Status]; !ok {
					continue
				}
			}
			run, err := store.dagRun(filepath.Join(dayPath, indexEntry.DagRunDir))
			if err != nil {
				continue
			}
			run.summary = summaryFromIndexEntry(indexEntry)
			runs = append(runs, run)
		}
		return runs, nil
	}

	// The entries already read, not a glob, which a "[" in dayPath would
	// turn into a pattern that matches nothing.
	var files []string
	for _, entry := range dayEntries {
		if strings.HasPrefix(entry.Name(), DAGRunDirPrefix) {
			files = append(files, filepath.Join(dayPath, entry.Name()))
		}
	}

	var summaryMap map[string]*dagrunindex.Entry
	if indexErr == nil && indexEntries != nil {
		summaryMap = make(map[string]*dagrunindex.Entry, len(indexEntries))
		for i := range indexEntries {
			entry := indexEntries[i]
			summaryMap[entry.DagRunDir] = &entry
		}
	}

	runs := make([]*DAGRun, 0, len(files))
	for _, filePath := range files {
		run, err := store.dagRun(filePath)
		if err != nil {
			continue
		}
		if summaryMap != nil {
			if indexEntry, ok := summaryMap[filepath.Base(filePath)]; ok {
				run.summary = summaryFromIndexEntry(*indexEntry)
			}
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func sortDayItems(items []dagRunListItem) {
	sort.Slice(items, func(i, j int) bool {
		return compareDagRunListKeys(items[i].Key, items[j].Key) < 0
	})
}

type dagRunHeapItem struct {
	Iterator *dagRunStatusIterator
	Item     dagRunListItem
}

type dagRunIteratorHeap []dagRunHeapItem

func (h dagRunIteratorHeap) Len() int { return len(h) }

func (h dagRunIteratorHeap) Less(i, j int) bool {
	return compareDagRunListKeys(h[i].Item.Key, h[j].Item.Key) < 0
}

func (h dagRunIteratorHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
}

func (h *dagRunIteratorHeap) Push(x any) {
	*h = append(*h, x.(dagRunHeapItem))
}

func (h *dagRunIteratorHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}
