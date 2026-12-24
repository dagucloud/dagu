// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

const (
	// runChangeRetention is how long the change feed keeps a change: three
	// times the shortest gap between two refetches of its topic, so that a
	// list that reads each refetch does not find the feed short.
	runChangeRetention = 3 * time.Minute
	// runChangeLimit bounds the DAG files that the change feed keeps, and so
	// the size of one refetch: about 180 KB. Beyond it the feed drops changes
	// and every list reads all its rows again, so it holds the DAGs that a
	// schedule starts together at the top of an hour.
	runChangeLimit = 2000
)

// DAGRunsChanged is told, after each read of the DAG-run events, the
// snapshots of the root runs whose state changed in them, possibly none, and
// whether the read held any run event. It applies the changes to the
// activity kept for their DAGs, then lists their DAG files in the change
// feed, so that a list that reads the activity after the feed names a file
// reads the new activity. A read that held a run event makes the live run
// lists and activity read the runs again.
func (a *API) DAGRunsChanged(changes []*eventstore.DAGRunStatusSnapshot, runEvents bool) {
	a.runListings.eventsRead(runEvents)
	a.activities.changed(changes, time.Now())
	a.runChanges.record(changes)
	a.runNotices.record(changes)
}

// ForgetRunEvents tells the API that its DAG-run events are no longer read,
// and that a later read starts after the events missed meanwhile. Until
// DAGRunsChanged is told again, lists check each kept activity against the
// latest run, and the change feed tells them to read every row again.
func (a *API) ForgetRunEvents() {
	a.runListings.unfollow()
	a.activities.unfollow()
	a.runChanges.forget()
}

// GetDAGRunChanges returns the change feed as the caller sees it. Only the
// run events feed it: a server without them answers 501, and a list then
// draws no activity, rather than read all of it again each minute.
func (a *API) GetDAGRunChanges(ctx context.Context, _ api.GetDAGRunChangesRequestObject) (api.GetDAGRunChangesResponseObject, error) {
	if a.eventService == nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotImplemented,
			Code:       api.ErrorCodeInternalError,
			Message:    "the change feed needs the event store, which this server does not run",
		}
	}
	return api.GetDAGRunChanges200JSONResponse(a.dagRunChanges(ctx)), nil
}

// GetDAGRunChangesData returns the change feed for SSE. The topic parser
// checks the identifier.
func (a *API) GetDAGRunChangesData(ctx context.Context, _ string) (any, error) {
	return a.dagRunChanges(ctx), nil
}

func (a *API) dagRunChanges(ctx context.Context) api.DAGRunChanges {
	return a.runChanges.read(a.workspaceFilterForContext(ctx))
}

// changedFile is the file name of the DAG of a change: the stem of its file,
// or the name of the DAG for a run without one.
func changedFile(change *eventstore.DAGRunStatusSnapshot) string {
	if fileName := fileutil.TrimYAMLFileExtension(change.DAGFile); fileName != "" {
		return fileName
	}
	return change.Name
}

// runChanges keeps the DAG files whose root runs changed lately, the latest
// change of each, oldest first. It holds every change after from, which is
// zero before the first read of the run events and after forget. The run
// events are read from a cursor, so a pause in their reads delays changes
// and loses none; a reader that stops and starts again at the latest event
// loses the changes between, and forget drops the feed when it stops. A
// reset of the app events does not touch it: those events tell of files,
// not of runs.
type runChanges struct {
	mu      sync.Mutex
	entries []runChange
	from    time.Time
	// now is the clock; nil means time.Now.
	now func() time.Time
}

type runChange struct {
	fileName string
	labels   ir.Labels
	at       time.Time
}

func (c *runChanges) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// record lists the DAG files of changes as changed now. The time is taken
// under the lock, after the caller dropped the kept activity of the DAGs, so
// that a read of the activity that may miss a change began before the change
// time that the feed tells. The first record starts the feed.
func (c *runChanges) record(changes []*eventstore.DAGRunStatusSnapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := c.clock()
	if c.from.IsZero() {
		c.from = at
	}
	// The last change of each file in the batch, in the order of those last
	// changes, so that a batch costs its length and the feed's once.
	labels := make(map[string]ir.Labels, len(changes))
	files := make([]string, 0, len(changes))
	for _, change := range slices.Backward(changes) {
		fileName := changedFile(change)
		if _, ok := labels[fileName]; ok {
			continue
		}
		labels[fileName] = ir.NewLabels(change.Labels)
		files = append(files, fileName)
	}
	slices.Reverse(files)
	c.entries = slices.DeleteFunc(c.entries, func(e runChange) bool {
		_, changed := labels[e.fileName]
		return changed
	})
	for _, fileName := range files {
		c.entries = append(c.entries, runChange{fileName: fileName, labels: labels[fileName], at: at})
	}
	c.trim(at)
}

// forget drops every change and restarts the feed with the next record.
func (c *runChanges) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = nil
	c.from = time.Time{}
}

// trim drops the changes older than the retention or beyond the limit, oldest
// first, and moves from to the latest dropped change.
func (c *runChanges) trim(now time.Time) {
	drop := 0
	for drop < len(c.entries) &&
		(now.Sub(c.entries[drop].at) > runChangeRetention || len(c.entries)-drop > runChangeLimit) {
		if c.entries[drop].at.After(c.from) {
			c.from = c.entries[drop].at
		}
		drop++
	}
	c.entries = slices.Delete(c.entries, 0, drop)
}

// read returns the changes after from that filter lets the caller see, the
// newest first. Before the first read of the run events, the feed is complete
// from now only.
func (c *runChanges) read(filter *workspace.WorkspaceFilter) api.DAGRunChanges {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	c.trim(now)
	readAt := now.UTC().Truncate(time.Millisecond)
	changes := []api.DAGRunChange{}
	if c.from.IsZero() {
		return api.DAGRunChanges{Since: readAt, ReadAt: readAt, Changes: changes}
	}
	for _, e := range slices.Backward(c.entries) {
		if !e.at.After(c.from) {
			break
		}
		if !filter.MatchesLabels(e.labels) {
			continue
		}
		changes = append(changes, api.DAGRunChange{FileName: e.fileName, ChangedAt: ceilMillis(e.at)})
	}
	return api.DAGRunChanges{Since: ceilMillis(c.from), ReadAt: readAt, Changes: changes}
}

// ceilMillis rounds t up to the millisecond, in UTC. A change after a read
// then keeps a later time than the read, which is rounded down, in a client
// that keeps milliseconds only.
func ceilMillis(t time.Time) time.Time {
	t = t.UTC()
	if truncated := t.Truncate(time.Millisecond); truncated.Before(t) {
		return truncated.Add(time.Millisecond)
	}
	return t
}
