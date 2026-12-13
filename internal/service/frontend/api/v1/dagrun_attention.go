// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const (
	// attentionWindow is how long the failed latest run of a DAG needs the
	// user.
	attentionWindow = 24 * time.Hour
	// attentionListLimit bounds each list of a read.
	attentionListLimit = 50
	// attentionWaitingLimit bounds the waiting runs kept. Beyond it the run
	// that started first is dropped.
	attentionWaitingLimit = 1000
	// attentionPendingLimit bounds the changes kept while the runs load.
	// Beyond it the load is given up, and the next read loads again.
	attentionPendingLimit = 10000
)

var (
	errAttentionNotFollowed = errors.New("the server does not follow the run events yet")
	errAttentionRestarted   = errors.New("the run events restarted while the runs loaded")
)

// GetDAGRunAttention returns the runs that need the caller. Only the run
// events keep them: a server without them answers 501.
func (a *API) GetDAGRunAttention(ctx context.Context, _ api.GetDAGRunAttentionRequestObject) (api.GetDAGRunAttentionResponseObject, error) {
	if a.eventService == nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotImplemented,
			Code:       api.ErrorCodeInternalError,
			Message:    "the runs that need the user are kept from the event store, which this server does not run",
		}
	}
	attention, err := a.dagRunAttention(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetDAGRunAttention200JSONResponse(attention), nil
}

// GetDAGRunAttentionData returns the runs that need the caller for SSE. The
// topic parser checks the identifier.
func (a *API) GetDAGRunAttentionData(ctx context.Context, _ string) (any, error) {
	return a.dagRunAttention(ctx)
}

func (a *API) dagRunAttention(ctx context.Context) (api.DAGRunAttention, error) {
	waiting, failed, err := a.runAttention.read(ctx, a.loadAttentionRuns)
	if errors.Is(err, errAttentionNotFollowed) || errors.Is(err, errAttentionRestarted) {
		return api.DAGRunAttention{}, &Error{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       api.ErrorCodeNotRunning,
			Message:    err.Error() + "; try again shortly",
		}
	}
	if err != nil {
		return api.DAGRunAttention{}, err
	}
	excluded := make(map[string]struct{})
	for _, name := range a.excludedDAGNames(ctx, true) {
		excluded[name] = struct{}{}
	}
	filter := a.workspaceFilterForContext(ctx)
	return attentionLists(waiting, failed, func(name string, labels ir.Labels) bool {
		_, service := excluded[name]
		return !service && filter.MatchesLabels(labels)
	}), nil
}

// attentionLists lists the runs that visible passes, the newest first.
func attentionLists(waiting, failed []attentionRun, visible func(name string, labels ir.Labels) bool) api.DAGRunAttention {
	list := func(kept []attentionRun) []api.DAGRunActivityRun {
		runs := make([]api.DAGRunActivityRun, 0, len(kept))
		for _, run := range kept {
			if visible(run.run.Name, run.labels) {
				runs = append(runs, run.run)
			}
		}
		slices.SortFunc(runs, compareActivityRunsNewestFirst)
		return runs
	}
	waitingRuns, failedRuns := list(waiting), list(failed)
	return api.DAGRunAttention{
		Waiting:      waitingRuns[:min(len(waitingRuns), attentionListLimit)],
		WaitingCount: len(waitingRuns),
		Failed:       failedRuns[:min(len(failedRuns), attentionListLimit)],
		FailedCount:  len(failedRuns),
	}
}

// loadAttentionRuns reads the runs that the run events then keep current:
// the latest run of each DAG and the newest runs of the window.
func (a *API) loadAttentionRuns(ctx context.Context, now time.Time) (loadedRuns, error) {
	from := persis.NewUTC(now.Add(-attentionWindow))
	latest, err := a.dagRunRepository.LatestStatuses(ctx, persis.DAGRunLatestStatusesQuery{NotBefore: from})
	if err != nil {
		return loadedRuns{}, err
	}
	page, err := a.dagRunRepository.ListStatusesPage(ctx, persis.DAGRunListOptions{
		From:  from,
		To:    persis.NewUTC(now),
		Limit: activityPageSize,
	})
	if err != nil {
		return loadedRuns{}, err
	}
	return loadedRuns{latest: latest, recent: page.Items}, nil
}

// loadedRuns are the runs that a load reads: the latest run of each DAG,
// and other recent runs, of which only the waiting ones count.
type loadedRuns struct {
	latest []*ir.DAGRunStatus
	recent []*ir.DAGRunStatus
}

// runAttention keeps the root runs that need the user: those that wait for
// approval, and the latest run of each DAG when it failed. The first read
// loads them from the runs, and the run events keep them from then on, so a
// later read reads no runs. Until the first read the events are not kept,
// and a read before the events are followed fails.
type runAttention struct {
	mu sync.Mutex
	// following is set while the run events are read.
	following bool
	// load is the load of the runs, in progress or done, or nil before the
	// first read and after the events restarted.
	load    *attentionLoad
	waiting map[ir.DAGRunRef]attentionRun
	// failed holds the failed latest run of each DAG, by name.
	failed map[string]attentionRun
	// now is the clock; nil means time.Now.
	now func() time.Time
}

// attentionLoad is one load of the runs. The changes that arrive while it
// runs wait in pending, and apply in order once it ends.
type attentionLoad struct {
	done     chan struct{}
	err      error
	loaded   bool
	pending  []*eventstore.DAGRunStatusSnapshot
	overflow bool
}

type attentionRun struct {
	run    api.DAGRunActivityRun
	labels ir.Labels
	// at is when the run failed.
	at time.Time
}

func (r *runAttention) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// record applies the changes of one read of the run events, possibly none.
// While the runs load, the changes wait for the load.
func (r *runAttention) record(changes []*eventstore.DAGRunStatusSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.following = true
	switch load := r.load; {
	case load == nil || len(changes) == 0:
	case load.loaded:
		r.apply(changes)
	case load.overflow:
	case len(load.pending)+len(changes) > attentionPendingLimit:
		load.overflow = true
		load.pending = nil
	default:
		load.pending = append(load.pending, changes...)
	}
}

// forget drops the runs once the run events are no longer read: the events
// missed meanwhile are unknown, so the next read loads the runs again.
func (r *runAttention) forget() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.following = false
	r.load = nil
	r.waiting = nil
	r.failed = nil
}

// read returns the waiting runs and the failed runs of the window. The first
// read loads the runs with load; the reads meanwhile wait for it.
func (r *runAttention) read(
	ctx context.Context,
	load func(context.Context, time.Time) (loadedRuns, error),
) (waiting, failed []attentionRun, err error) {
	r.mu.Lock()
	if !r.following {
		r.mu.Unlock()
		return nil, nil, errAttentionNotFollowed
	}
	current := r.load
	starts := current == nil
	if starts {
		current = &attentionLoad{done: make(chan struct{})}
		r.load = current
	}
	r.mu.Unlock()

	if starts {
		// A reader that goes away does not fail the others.
		runs, err := load(context.WithoutCancel(ctx), r.clock())
		r.finish(current, runs, err)
	}
	select {
	case <-current.done:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	if current.err != nil {
		return nil, nil, current.err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.load != current {
		return nil, nil, errAttentionRestarted
	}
	cutoff := r.clock().Add(-attentionWindow)
	for name, run := range r.failed {
		if run.at.Before(cutoff) {
			delete(r.failed, name)
		}
	}
	return slices.Collect(maps.Values(r.waiting)), slices.Collect(maps.Values(r.failed)), nil
}

// finish keeps the runs that a load read, then applies the changes that
// arrived meanwhile. A change that the load already saw applies again; the
// changes apply in order, so the runs end as the last change left them.
func (r *runAttention) finish(load *attentionLoad, runs loadedRuns, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	defer close(load.done)
	switch {
	case r.load != load:
		load.err = errAttentionRestarted
		return
	case err != nil:
		load.err = err
	case load.overflow:
		load.err = errAttentionRestarted
	}
	if load.err != nil {
		r.load = nil
		return
	}

	now := r.clock()
	r.waiting = make(map[ir.DAGRunRef]attentionRun)
	r.failed = make(map[string]attentionRun)
	for _, status := range runs.latest {
		r.applyStatus(status, now)
	}
	for _, status := range runs.recent {
		if status.Status == ir.Waiting {
			r.applyStatus(status, now)
		}
	}
	r.apply(load.pending)
	load.pending = nil
	load.loaded = true
}

func (r *runAttention) apply(changes []*eventstore.DAGRunStatusSnapshot) {
	now := r.clock()
	for _, change := range changes {
		r.applyStatus(change.DAGRunStatus(), now)
	}
}

// applyStatus keeps a waiting run until it stops waiting. A failed run is the
// one of its DAG until another run of the DAG changes.
func (r *runAttention) applyStatus(status *ir.DAGRunStatus, now time.Time) {
	ref := ir.NewDAGRunRef(status.Name, status.DAGRunID)
	labels := ir.NewLabels(status.Labels)
	if status.Status == ir.Waiting {
		r.waiting[ref] = attentionRun{run: toActivityRun(status), labels: labels}
		r.dropWaitingBeyondLimit()
	} else {
		delete(r.waiting, ref)
	}
	if status.Status != ir.Failed {
		delete(r.failed, status.Name)
		return
	}
	run := toActivityRun(status)
	step, message := firstFailure(status)
	if step != "" {
		run.FailedStep = &step
	}
	if message != "" {
		run.Error = &message
	}
	at := now
	if finished, err := stringutil.ParseTime(status.FinishedAt); err == nil && !finished.IsZero() {
		at = finished
	}
	r.failed[status.Name] = attentionRun{run: run, labels: labels, at: at}
}

func (r *runAttention) dropWaitingBeyondLimit() {
	if len(r.waiting) <= attentionWaitingLimit {
		return
	}
	var first ir.DAGRunRef
	var started int64
	for ref, kept := range r.waiting {
		if at := valueOf(kept.run.StartedAt); first.ID == "" || at < started {
			first, started = ref, at
		}
	}
	delete(r.waiting, first)
}
