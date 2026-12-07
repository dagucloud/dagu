// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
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
	assert.Empty(t, names, "a shared queue is not a project's own")
	names, err = weather.QueueList(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"etl"}, names)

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

// readLog records the IDs of the records a collection reads. A read of a
// record whose ID contains failing, when set, fails.
type readLog struct {
	*file.Collection
	mu      sync.Mutex
	read    []string
	failing string
	// afterGet, when set, sees each record read, and afterSwap the ID of
	// each record swapped.
	afterGet  func(*persis.Record)
	afterSwap func(id string)
	// contended refuses every swap, as when other writers keep coming
	// first.
	contended bool
}

func (c *readLog) Get(ctx context.Context, id string) (*persis.Record, error) {
	c.mu.Lock()
	c.read = append(c.read, id)
	fail := c.failing != "" && strings.Contains(id, c.failing)
	afterGet := c.afterGet
	c.mu.Unlock()
	if fail {
		return nil, errors.New("permission denied")
	}
	rec, err := c.Collection.Get(ctx, id)
	if err == nil && afterGet != nil {
		afterGet(rec)
	}
	return rec, err
}

func (c *readLog) CompareAndSwap(ctx context.Context, id string, expected, next []byte) error {
	c.mu.Lock()
	contended := c.contended
	c.mu.Unlock()
	if contended {
		return persis.ErrConflict
	}
	err := c.Collection.CompareAndSwap(ctx, id, expected, next)
	c.mu.Lock()
	afterSwap := c.afterSwap
	c.mu.Unlock()
	if err == nil && afterSwap != nil {
		afterSwap(id)
	}
	return err
}

func (c *readLog) reset() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	read := c.read
	c.read = nil
	return read
}

// sharedQueueFixture is a shared queue that holds, in line, the runs
// a-seen, b-other, c-default, d-seen, e-other, and f-seen of the projects
// their IDs name, with b-other admitted to a slot.
type sharedQueueFixture struct {
	server *store.ServerQueueStore
	col    *readLog
	seen   queue.QueueStore
}

func newSharedQueueFixture(t *testing.T) sharedQueueFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	col := &readLog{Collection: file.NewCollection(filepath.Join(root, "server"))}
	server := store.NewServerQueueStore(col)
	views := map[string]queue.QueueStore{}
	for _, p := range []string{"seen", "other", ""} {
		local := store.NewQueueStore(file.NewCollection(filepath.Join(root, "own-"+p)))
		views[p] = server.ForProject(p, local, []string{"shared"})
	}
	// Run IDs sort in the order they are queued, so the line keeps that
	// order even when two runs are queued at the same instant.
	for _, run := range []struct{ project, id string }{
		{"seen", "a-seen"}, {"other", "b-other"}, {"", "c-default"},
		{"seen", "d-seen"}, {"other", "e-other"}, {"seen", "f-seen"},
	} {
		require.NoError(t, views[run.project].Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", run.id)))
	}
	items, err := server.List(ctx, "shared")
	require.NoError(t, err)
	require.Len(t, items, 6)
	_, err = server.Admit(ctx, "shared", queue.AdmittedRun{
		ProjectID: "other", DAGRun: ir.NewDAGRunRef("etl", "b-other"), ItemID: items[1].ID(), AdmittedAt: time.Now(),
	})
	require.NoError(t, err)
	col.reset()
	return sharedQueueFixture{server: server, col: col, seen: views["seen"]}
}

func seenOnly(project string) bool { return project == "seen" }

func runIDs(t *testing.T, items []queue.QueuedItemData) []string {
	t.Helper()
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ref, err := item.Data()
		require.NoError(t, err)
		ids = append(ids, ref.ID)
	}
	return ids
}

// A caller who sees some projects reads a shared queue's line and pages
// through its waiting runs of those projects in line. The line counts the
// waiting runs of the other projects without reading their items, and a
// page reads only the items it returns. The admitted run is starting, so it
// neither waits nor counts. A page resumes in line after its last run even
// once that run has left the queue.
func TestServerQueueReadShared(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)

	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	assert.Equal(t, 2, line.Hidden(), "c-default and e-other wait in other projects")
	readByLine := f.col.reset()
	page, err := line.Page(ctx, "", 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"a-seen", "d-seen"}, runIDs(t, page.Items))
	require.True(t, page.HasMore)
	readByPage := f.col.reset()
	assert.Len(t, readByPage, 2, "a page reads only the items it returns")
	for _, id := range append(readByLine, readByPage...) {
		assert.NotContains(t, id, "-other", "read an item of a project the caller cannot see")
		assert.NotContains(t, id, "-default", "read an item of a project the caller cannot see")
	}

	_, err = f.seen.DequeueByDAGRunID(ctx, "shared", ir.NewDAGRunRef("etl", "d-seen"))
	require.NoError(t, err)
	line, err = f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	page, err = line.Page(ctx, page.NextCursor, 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"f-seen"}, runIDs(t, page.Items), "the page resumes after the run that left")
	assert.Equal(t, 2, line.Hidden(), "every line counts the whole queue")
	assert.False(t, page.HasMore)

	page, err = line.Page(ctx, "", 0)
	require.NoError(t, err)
	assert.Empty(t, page.Items)
	assert.True(t, page.HasMore, "a page of no runs tells that some wait")
}

// A page reads on in line past the runs that left the queue after its line
// was read, to fill up.
func TestServerQueueReadSharedFillsPastGoneRuns(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	require.NoError(t, f.seen.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", "g-seen")))

	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	_, err = f.seen.DequeueByDAGRunID(ctx, "shared", ir.NewDAGRunRef("etl", "a-seen"))
	require.NoError(t, err)
	page, err := line.Page(ctx, "", 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"d-seen"}, runIDs(t, page.Items))
	require.True(t, page.HasMore)
	_, err = f.seen.DequeueByDAGRunID(ctx, "shared", ir.NewDAGRunRef("etl", "f-seen"))
	require.NoError(t, err)
	page, err = line.Page(ctx, page.NextCursor, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"g-seen"}, runIDs(t, page.Items))
	assert.False(t, page.HasMore)
}

// A run that leaves the queue after its line was read is left out of the
// line's pages, which read the line again.
func TestServerQueueReadSharedAfterDequeue(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)

	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	_, err = f.seen.DequeueByDAGRunID(ctx, "shared", ir.NewDAGRunRef("etl", "a-seen"))
	require.NoError(t, err)
	page, err := line.Page(ctx, "", 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"d-seen", "f-seen"}, runIDs(t, page.Items))
	assert.False(t, page.HasMore)
}

// startOther starts e-other in f: it takes a slot and leaves the line. It
// returns the slot and a store that queues the runs of e-other's project.
func startOther(t *testing.T, f sharedQueueFixture) (queue.AdmittedRun, queue.QueueStore) {
	t.Helper()
	ctx := context.Background()
	other := f.server.ForProject("other", store.NewQueueStore(file.NewCollection(t.TempDir())), []string{"shared"})
	items, err := f.server.List(ctx, "shared")
	require.NoError(t, err)
	held := queue.AdmittedRun{ProjectID: "other", DAGRun: ir.NewDAGRunRef("etl", "e-other"), ItemID: items[4].ID(), AdmittedAt: time.Now()}
	_, err = f.server.Admit(ctx, "shared", held)
	require.NoError(t, err)
	_, err = other.DequeueByDAGRunID(ctx, "shared", held.DAGRun)
	require.NoError(t, err)
	return held, other
}

// A run released from its slot and queued again while its slot is read is
// either holding the slot or waiting in the line read, never both.
func TestServerQueueReadSharedRequeuedSlotHolder(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	held, other := startOther(t, f)

	// The first read of a record of e-other releases and queues it again.
	var requeued atomic.Bool
	f.col.afterGet = func(rec *persis.Record) {
		if !strings.Contains(string(rec.Data), "e-other") || !requeued.CompareAndSwap(false, true) {
			return
		}
		require.NoError(t, f.server.Release(ctx, "shared", held))
		require.NoError(t, other.Enqueue(ctx, "shared", queue.QueuePriorityHigh, held.DAGRun))
	}
	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	require.True(t, requeued.Load())
	holding := 0
	for _, run := range line.Admitted() {
		if run.DAGRun == held.DAGRun {
			holding++
		}
	}
	waiting := line.Hidden() - 1 // c-default waits too
	assert.Equal(t, 1, holding+waiting, "e-other holds its slot or waits, not both")
}

// A run queued again before its slot is released, as a retry or a resume
// is, holds the slot and does not also wait: neither on its own project's
// pages nor in the hidden count of the others. A run of another DAG that
// shares its run ID waits.
func TestServerQueueReadSharedRetriedSlotHolder(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	held, other := startOther(t, f)
	require.NoError(t, other.Enqueue(ctx, "shared", queue.QueuePriorityHigh, held.DAGRun))
	resumes, ok := other.(queue.RetryAdmissionStore)
	require.True(t, ok)
	_, err := resumes.EnsureRetryAdmission(ctx, "shared", queue.QueuePriorityHigh, held.DAGRun, queue.RetryAdmissionIdentity{
		ID: "resume", AttemptID: "attempt-2", QueuedAt: time.Now().UTC().Format(time.RFC3339Nano),
	})
	require.NoError(t, err)

	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	assert.Equal(t, 1, line.Hidden(), "c-default waits")
	otherOnly := func(project string) bool { return project == "other" }
	line, err = f.server.ReadShared(ctx, "shared", otherOnly)
	require.NoError(t, err)
	page, err := line.Page(ctx, "", 10)
	require.NoError(t, err)
	assert.Empty(t, page.Items, "b-other and e-other hold slots")

	require.NoError(t, other.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("report", held.DAGRun.ID)))
	line, err = f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	assert.Equal(t, 2, line.Hidden(), "c-default and report's run wait")
}

// The line tells a resume of another project's slot holder from a resume
// of a run that waits by the queue's index, without reading either item,
// whether the index was written as the runs were queued or rebuilt.
func TestServerQueueReadSharedLeavesHiddenResumesUnread(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	held, other := startOther(t, f)
	resumes, ok := other.(queue.RetryAdmissionStore)
	require.True(t, ok)
	for _, run := range []ir.DAGRunRef{held.DAGRun, ir.NewDAGRunRef("etl", "g-other")} {
		_, err := resumes.EnsureRetryAdmission(ctx, "shared", queue.QueuePriorityHigh, run, queue.RetryAdmissionIdentity{
			ID: "resume-" + run.ID, AttemptID: "attempt-2", QueuedAt: time.Now().UTC().Format(time.RFC3339Nano),
		})
		require.NoError(t, err)
	}
	var index *persis.Record
	for _, id := range f.col.reset() {
		if strings.HasSuffix(id, ".queue-index") {
			rec, err := f.col.Collection.Get(ctx, id)
			require.NoError(t, err)
			index = rec
		}
	}
	require.NotNil(t, index)
	// readLine reads the line and returns the IDs of the records it read.
	readLine := func() []string {
		line, err := f.server.ReadShared(ctx, "shared", seenOnly)
		require.NoError(t, err)
		assert.Equal(t, 2, line.Hidden(), "c-default and g-other wait; e-other holds its slot")
		return f.col.reset()
	}

	for _, id := range readLine() {
		assert.NotContains(t, id, "item_", "read an item of a project the caller cannot see")
	}
	require.NoError(t, f.col.CompareAndDelete(ctx, index))
	readLine()
	for _, id := range readLine() {
		assert.NotContains(t, id, "item_", "read an item of a project the caller cannot see")
	}
}

// A waiting run of another DAG that shares the run ID of its project's
// slot holder is read once to tell it from the holder, and not again.
func TestServerQueueReadSharedReadsSharedRunIDOnce(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	held, other := startOther(t, f)
	for _, dag := range []string{"report", "audit"} {
		require.NoError(t, other.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef(dag, held.DAGRun.ID)))
	}
	// readLine reads the line and returns the IDs of the records it read.
	readLine := func() []string {
		line, err := f.server.ReadShared(ctx, "shared", seenOnly)
		require.NoError(t, err)
		assert.Equal(t, 3, line.Hidden(), "c-default and the runs of report and audit wait")
		return f.col.reset()
	}

	f.col.reset()
	readLine()
	for _, id := range readLine() {
		assert.NotContains(t, id, "item_", "read an item again to tell it from a slot holder")
	}
}

// A page that finds an item gone builds the index again when it names the
// same items as when the line was read, also once it was read again
// unchanged, so the index stops naming the item.
func TestServerQueueReadSharedRebuildsAfterUnchangedReread(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	resumes, ok := f.seen.(queue.RetryAdmissionStore)
	require.True(t, ok)
	identity := queue.RetryAdmissionIdentity{ID: "resume", AttemptID: "attempt-2", QueuedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	ensure := func() {
		_, err := resumes.EnsureRetryAdmission(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", "g-seen"), identity)
		require.NoError(t, err)
	}
	ensure()
	items, err := f.server.List(ctx, "shared")
	require.NoError(t, err)
	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)

	// a-seen's item goes and its index entry stays, as a dequeue cut off
	// between the two writes leaves it. Ensuring the resume again reads
	// the index again, unchanged.
	gone := items[0].ID()
	rec, err := f.col.Collection.Get(ctx, "shared/"+gone)
	require.NoError(t, err)
	require.NoError(t, f.col.CompareAndDelete(ctx, rec))
	ensure()

	page, err := line.Page(ctx, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"d-seen", "f-seen", "g-seen"}, runIDs(t, page.Items))
	index, err := f.col.Collection.Get(ctx, "shared/.queue-index")
	require.NoError(t, err)
	assert.NotContains(t, string(index.Data), gone)
}

// A page that reads the line again, after a run left the queue, keeps the
// hidden count the line was read with. A slot holder released and queued
// again since then still holds its slot in the line, so it does not also
// count as waiting.
func TestServerQueueReadSharedRefreshKeepsHiddenCount(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	held, other := startOther(t, f)
	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	require.Equal(t, 1, line.Hidden(), "c-default waits")

	require.NoError(t, f.server.Release(ctx, "shared", held))
	require.NoError(t, other.Enqueue(ctx, "shared", queue.QueuePriorityHigh, held.DAGRun))
	_, err = f.seen.DequeueByDAGRunID(ctx, "shared", ir.NewDAGRunRef("etl", "a-seen"))
	require.NoError(t, err)
	page, err := line.Page(ctx, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"d-seen", "f-seen"}, runIDs(t, page.Items))
	assert.Equal(t, 1, line.Hidden(), "e-other holds its slot in the line")
}

// An item of a visible project that cannot be read is returned in its
// place, so a caller that bounds its reads counts it, instead of a page
// reading on past it.
func TestServerQueueReadSharedListsUnreadableItem(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	f.col.failing = "a-seen"
	f.col.reset()

	page, err := line.Page(ctx, "", 1)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Contains(t, page.Items[0].ID(), "a-seen")
	_, err = page.Items[0].Data()
	require.Error(t, err)
	assert.Len(t, f.col.reset(), 1, "the page reads one item")
	require.True(t, page.HasMore)
	page, err = line.Page(ctx, page.NextCursor, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"d-seen"}, runIDs(t, page.Items))
}

// A slot record that an older binary wrote names no item, so the line
// cannot leave out the run's item by its ID. Its pages still leave out a
// run that holds a slot.
func TestServerQueueReadSharedPagesPastSlotHolder(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	_, err := f.server.Admit(ctx, "shared", queue.AdmittedRun{ProjectID: "seen", DAGRun: ir.NewDAGRunRef("etl", "a-seen"), AdmittedAt: time.Now()})
	require.NoError(t, err)

	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	page, err := line.Page(ctx, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"d-seen", "f-seen"}, runIDs(t, page.Items))
}

// An index that another process writes while this one reads it, or right
// after this one wrote it, is read again on the next read, never kept as
// the one this process read or wrote.
func TestServerQueueRereadsIndexWrittenElsewhere(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	// A store of its own on the same records stands in for another process.
	writer := store.NewServerQueueStore(f.col.Collection).
		ForProject("seen", store.NewQueueStore(file.NewCollection(t.TempDir())), []string{"shared"})
	enqueueOnce := func(written *atomic.Bool, runID string) {
		if written.CompareAndSwap(false, true) {
			require.NoError(t, writer.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", runID)))
		}
	}
	readLine := func() []string {
		line, err := f.server.ReadShared(ctx, "shared", seenOnly)
		require.NoError(t, err)
		page, err := line.Page(ctx, "", 10)
		require.NoError(t, err)
		return runIDs(t, page.Items)
	}

	require.NoError(t, writer.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", "g-seen")))
	var duringRead atomic.Bool
	f.col.afterGet = func(rec *persis.Record) {
		if strings.HasSuffix(rec.ID, ".queue-index") {
			enqueueOnce(&duringRead, "h-seen")
		}
	}
	readLine()
	require.True(t, duringRead.Load())
	assert.Equal(t, []string{"a-seen", "d-seen", "f-seen", "g-seen", "h-seen"}, readLine())

	f.col.afterGet = nil
	var afterWrite atomic.Bool
	f.col.afterSwap = func(id string) {
		if strings.HasSuffix(id, ".queue-index") {
			enqueueOnce(&afterWrite, "j-seen")
		}
	}
	require.NoError(t, f.seen.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", "i-seen")))
	require.True(t, afterWrite.Load())
	assert.Equal(t, []string{"a-seen", "d-seen", "f-seen", "g-seen", "h-seen", "i-seen", "j-seen"}, readLine())
}

// An index that an older process wrote names no item's project, so the
// next read builds it again from the items, once.
func TestServerQueueReadSharedRebuildsOlderIndex(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	writeOlderIndex(t, f)

	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	page, err := line.Page(ctx, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"a-seen", "d-seen", "f-seen"}, runIDs(t, page.Items))
	assert.Equal(t, 2, line.Hidden())
}

// The items of an index built again are read as the line is read, outside
// the store's lock, so the store's other operations go on meanwhile.
func TestServerQueueReadsRebuiltItemsUnlocked(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	writeOlderIndex(t, f)
	var enqueued atomic.Bool
	f.col.afterGet = func(rec *persis.Record) {
		if !strings.Contains(rec.ID, "item_") || !enqueued.CompareAndSwap(false, true) {
			return
		}
		done := make(chan error, 1)
		go func() {
			done <- f.seen.Enqueue(ctx, "shared", queue.QueuePriorityHigh, ir.NewDAGRunRef("etl", "g-seen"))
		}()
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Error("an enqueue waited for the rebuilt index's items to be read")
		}
	}

	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	require.True(t, enqueued.Load())
	assert.Equal(t, 2, line.Hidden(), "c-default and e-other wait")
}

// A read whose index write keeps losing to other writers returns without
// it, and a later read learns what it learned again.
func TestServerQueueReadSharedLeavesContendedIndex(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	writeOlderIndex(t, f)
	setContended := func(contended bool) {
		f.col.mu.Lock()
		defer f.col.mu.Unlock()
		f.col.contended = contended
	}
	// Writers contend once the line reads the items of the rebuilt index.
	f.col.afterGet = func(rec *persis.Record) {
		if strings.Contains(rec.ID, "item_") {
			setContended(true)
		}
	}
	t.Cleanup(func() { setContended(false) })
	type read struct {
		hidden int
		err    error
	}
	done := make(chan read, 1)
	go func() {
		line, err := f.server.ReadShared(ctx, "shared", seenOnly)
		if err != nil {
			done <- read{err: err}
			return
		}
		done <- read{hidden: line.Hidden()}
	}()

	select {
	case got := <-done:
		require.NoError(t, got.err)
		assert.Equal(t, 2, got.hidden, "c-default and e-other wait")
	case <-time.After(5 * time.Second):
		t.Fatal("the read waited on an index write that kept losing")
	}
}

// An item that cannot be read while the index is built again stays in line,
// so the queue's other runs can still start. Its project is learned once
// it reads again, and kept, so later lines do not read it to learn it.
func TestServerQueueRebuildsPastUnreadableItem(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	writeOlderIndex(t, f)
	f.col.mu.Lock()
	f.col.failing = "a-seen"
	f.col.mu.Unlock()

	items, err := f.server.List(ctx, "shared")
	require.NoError(t, err)
	assert.Len(t, items, 6)
	line, err := f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	assert.Equal(t, 3, line.Hidden(), "an item that cannot be read is counted, unnamed")

	f.col.mu.Lock()
	f.col.failing = ""
	f.col.mu.Unlock()
	line, err = f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	page, err := line.Page(ctx, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"a-seen", "d-seen", "f-seen"}, runIDs(t, page.Items))
	assert.Equal(t, 2, line.Hidden())

	f.col.reset()
	line, err = f.server.ReadShared(ctx, "shared", seenOnly)
	require.NoError(t, err)
	assert.Equal(t, 2, line.Hidden())
	for _, id := range f.col.reset() {
		assert.NotContains(t, id, "a-seen", "read an item whose project was learned")
	}
	page, err = line.Page(ctx, "", 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"a-seen"}, runIDs(t, page.Items))
}

// A corrupt item may queue the run of any project, so a rebuilt index
// names no project for it: it is counted, unnamed, and no page lists it.
func TestServerQueueReadSharedCountsCorruptItem(t *testing.T) {
	ctx := context.Background()
	f := newSharedQueueFixture(t)
	items, err := f.server.List(ctx, "shared")
	require.NoError(t, err)
	require.Equal(t, "e-other", runIDs(t, items[4:5])[0])
	now := time.Now()
	require.NoError(t, f.col.Put(ctx, &persis.Record{ID: "shared/" + items[4].ID(), Data: []byte(`{"dagRun":5}`), CreatedAt: now, UpdatedAt: now}))
	writeOlderIndex(t, f)

	defaultOnly := func(project string) bool { return project == "" }
	line, err := f.server.ReadShared(ctx, "shared", defaultOnly)
	require.NoError(t, err)
	page, err := line.Page(ctx, "", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"c-default"}, runIDs(t, page.Items))
	assert.Equal(t, 4, line.Hidden(), "the seen runs and the corrupt item")
}

// writeOlderIndex writes the index of the queue shared as an older process
// writes it, naming no item's project.
func writeOlderIndex(t *testing.T, f sharedQueueFixture) {
	t.Helper()
	data, err := persis.Encode(map[string]any{"version": 1, "revision": 1, "high": []string{}})
	require.NoError(t, err)
	now := time.Now()
	require.NoError(t, f.col.Put(context.Background(), &persis.Record{ID: "shared/.queue-index", Data: data, CreatedAt: now, UpdatedAt: now}))
}
