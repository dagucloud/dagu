// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	lru "github.com/hashicorp/golang-lru/v2"
)

const (
	// activityCacheSize bounds the DAGs whose activity lists keep.
	activityCacheSize = 1000
	// activityCacheMaxAge bounds how long lists reuse a kept activity.
	activityCacheMaxAge = 30 * time.Second
	// serviceActivityMaxAge bounds how long lists reuse the activity of a
	// service DAG while its run is in progress and its up time grows.
	serviceActivityMaxAge = 10 * time.Second
	// activityFollowGrace is how long after the last read of the run events a
	// kept activity still waits for them. The events are read each second.
	activityFollowGrace = 10 * time.Second
)

// listedDAGActivity gives the activity of a DAG of a list over the window that
// ends at now. While the run events are followed, they change a kept activity
// as the runs of its DAG change, so the latest run of the DAG is read only
// when its activity is not kept.
func (a *API) listedDAGActivity(ctx context.Context, dag *ir.DAG, now time.Time, window time.Duration) (*api.DAGListActivity, error) {
	if activity, ok := a.activities.getFollowed(activityKeyOf(dag, window), now); ok {
		return withRunsSince(activity, now.Add(-window)), nil
	}
	return a.cachedDAGActivity(ctx, dag, a.latestRunStatus(ctx, dag), now, window)
}

// cachedDAGActivity gives the activity of a DAG over the window that ends at
// now.
// It reuses the activity that an earlier list read while the runs of the DAG
// did not change, so that a list reads the runs only of the DAGs whose runs
// changed. The lists of several tabs ask for a changed DAG at once, and one
// read serves them all.
func (a *API) cachedDAGActivity(ctx context.Context, dag *ir.DAG, latest ir.DAGRunStatus, now time.Time, window time.Duration) (*api.DAGListActivity, error) {
	since := now.Add(-window)
	key := activityKeyOf(dag, window)
	if activity, ok := a.activities.get(key, latest, now); ok {
		return withRunsSince(activity, since), nil
	}
	flight := fmt.Sprintf("%s\x00%d\x00%t\x00%v", key.dag, key.window, key.service, latestRunKeyOf(latest))
	shared, err, _ := a.activityReads.Do(flight, func() (any, error) {
		// One caller that goes away does not fail the others.
		activity, err := a.dagActivity(context.WithoutCancel(ctx), dag, latest, since, window)
		if err == nil {
			a.activities.put(key, latest, now, activity)
		}
		return activity, err
	})
	activity, _ := shared.(*api.DAGListActivity)
	return activity, err
}

func activityKeyOf(dag *ir.DAG, window time.Duration) activityKey {
	return activityKey{dag: dag.Name, window: window, service: dag.RestartPolicy.Enabled()}
}

// activityCache keeps the activity of each listed DAG with the latest run
// that it was read for, and reuses it for at most one bucket of its window.
// While the run events are followed, they change the activity of a plain DAG
// in place, and drop an activity they cannot change so, such as that of a
// service DAG. Otherwise the activity of
// a plain DAG lasts at most activityCacheMaxAge, which bounds the changes that
// the latest run does not show, such as the retry of an older run. A service
// DAG starts a run each few seconds, so its activity does not wait for its
// latest run to stay the same, and lasts at most serviceActivityMaxAge.
type activityCache struct {
	once sync.Once
	// mu orders the reads that keep an activity with the run events that
	// change it, so that a read that began before a change is not kept.
	mu      sync.Mutex
	entries *lru.Cache[activityKey, keptActivity]
	// changedAt holds when the runs of each DAG last changed, so that an
	// activity whose read began before that change is not kept.
	changedAt *lru.Cache[string, time.Time]
	// forgottenAt is the latest change that changedAt no longer holds. A read
	// that began before it may miss a change of any DAG.
	forgottenAt time.Time
	// droppedAt is when the cache last began to follow the run events. A
	// read that began before it may miss changes that the events never tell.
	droppedAt time.Time
	// followedAt is when the run events were last read, in Unix nanoseconds,
	// or 0 before the first read.
	followedAt atomic.Int64
}

type activityKey struct {
	dag     string
	window  time.Duration
	service bool
}

type keptActivity struct {
	latest   latestRunKey
	readAt   time.Time
	activity *api.DAGListActivity
}

// latestRunKey changes with each change of the latest run of a DAG.
type latestRunKey struct {
	dagRunID   string
	attemptID  string
	status     ir.Status
	startedAt  string
	finishedAt string
}

func latestRunKeyOf(status ir.DAGRunStatus) latestRunKey {
	return latestRunKey{
		dagRunID:   status.DAGRunID,
		attemptID:  status.AttemptID,
		status:     status.Status,
		startedAt:  status.StartedAt,
		finishedAt: status.FinishedAt,
	}
}

func (c *activityCache) store() *lru.Cache[activityKey, keptActivity] {
	c.once.Do(func() {
		c.entries, _ = lru.New[activityKey, keptActivity](activityCacheSize)
		// Changes are added under mu only, so mu guards forgottenAt too.
		c.changedAt, _ = lru.NewWithEvict(activityCacheSize, func(_ string, at time.Time) {
			if at.After(c.forgottenAt) {
				c.forgottenAt = at
			}
		})
	})
	return c.entries
}

func (c *activityCache) changes() *lru.Cache[string, time.Time] {
	c.store()
	return c.changedAt
}

// get returns the activity kept for key when it is still recent at now and,
// for a plain DAG, was read for the same latest run.
func (c *activityCache) get(key activityKey, latest ir.DAGRunStatus, now time.Time) (*api.DAGListActivity, bool) {
	kept, ok := c.store().Get(key)
	if !ok {
		return nil, false
	}
	if age := now.Sub(kept.readAt); age < 0 || age >= c.maxAge(key, now) {
		return nil, false
	}
	if key.service {
		return kept.activity, true
	}
	if kept.latest != latestRunKeyOf(latest) {
		return nil, false
	}
	if !c.follows(now) && changesUnseen(latest, kept.activity) {
		return nil, false
	}
	return kept.activity, true
}

// getFollowed returns the activity kept for key while the run events are
// followed, when it is still recent at now. It needs no latest run, as the
// events change the kept activity as the runs change.
func (c *activityCache) getFollowed(key activityKey, now time.Time) (*api.DAGListActivity, bool) {
	if !c.follows(now) {
		return nil, false
	}
	kept, ok := c.store().Get(key)
	if !ok {
		return nil, false
	}
	if age := now.Sub(kept.readAt); age < 0 || age >= c.maxAge(key, now) {
		return nil, false
	}
	return kept.activity, true
}

// maxAge is how long lists reuse the activity of key at now: one bucket of
// its window, and at most serviceActivityMaxAge for a service DAG, or
// activityCacheMaxAge for a plain DAG while the run events are not followed.
func (c *activityCache) maxAge(key activityKey, now time.Time) time.Duration {
	bucket := key.window / activityBucketLimit
	switch {
	case key.service:
		return min(serviceActivityMaxAge, bucket)
	case c.follows(now):
		return bucket
	default:
		return min(activityCacheMaxAge, bucket)
	}
}

// put keeps an activity whose read for the latest run began at readAt, unless
// a run of its DAG changed since then, or the cache began to follow the run
// events since then: the read may have missed a change that the events have
// already applied, or one that they never tell.
func (c *activityCache) put(key activityKey, latest ir.DAGRunStatus, readAt time.Time, activity *api.DAGListActivity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if readAt.Before(c.droppedAt) || c.changedSince(key.dag, readAt) {
		return
	}
	c.store().Add(key, keptActivity{latest: latestRunKeyOf(latest), readAt: readAt, activity: activity})
}

// changed records that the run events were read at, and applies the changes
// read then, in event order, to the activity kept for their DAGs. A change
// drops an activity that lists no longer reuse, so that it does not keep its
// place in the cache, and one that it cannot change in place: that of a
// service DAG, which holds buckets, not runs, and a truncated one that loses a
// run.
//
// The first read, and the first after unfollow, drops every kept activity
// first. Those were checked against the latest run only, which lists stop
// doing once the events are followed, and the events missed before the read
// never change them.
func (c *activityCache) changed(changes []*eventstore.DAGRunStatusSnapshot, at time.Time) {
	if c.followedAt.Load() == 0 {
		c.dropKept(at)
	}
	c.followedAt.Store(at.UnixNano())
	if len(changes) == 0 {
		return
	}
	byDAG := make(map[string][]*eventstore.DAGRunStatusSnapshot, len(changes))
	for _, change := range changes {
		byDAG[change.Name] = append(byDAG[change.Name], change)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	changedAt := c.changes()
	for name := range byDAG {
		changedAt.Add(name, at)
	}
	entries := c.store()
	for _, key := range entries.Keys() {
		dagChanges, ok := byDAG[key.dag]
		if !ok {
			continue
		}
		kept, ok := entries.Peek(key)
		if !ok || key.service || at.Sub(kept.readAt) >= c.maxAge(key, at) {
			entries.Remove(key)
			continue
		}
		activity, ok := withRunChanges(kept.activity, dagChanges)
		if !ok {
			entries.Remove(key)
			continue
		}
		kept.activity = activity
		entries.Add(key, kept)
	}
}

// unfollow tells the cache that the run events are no longer read, so that
// lists check each kept activity against the latest run at once.
func (c *activityCache) unfollow() {
	c.followedAt.Store(0)
}

// dropKept drops every kept activity, and keeps no activity whose read
// began before at.
func (c *activityCache) dropKept(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store().Purge()
	c.droppedAt = at
}

// follows reports whether the run events were read recently enough at now
// for a kept activity to wait for them.
func (c *activityCache) follows(now time.Time) bool {
	followed := c.followedAt.Load()
	return followed != 0 && now.Sub(time.Unix(0, followed)) < activityFollowGrace
}

// changedSince reports whether the runs of the DAG may have changed at or
// after readAt: they did, or a change that the cache no longer holds came
// then. The caller holds mu.
func (c *activityCache) changedSince(dag string, readAt time.Time) bool {
	if at, ok := c.changes().Peek(dag); ok {
		return !readAt.After(at)
	}
	return !readAt.After(c.forgottenAt)
}

// changesUnseen reports whether the activity of a plain DAG can change while
// its latest run stays the same: when an older run is in progress, or when the
// latest run is queued, since the runs queued before it can start.
func changesUnseen(latest ir.DAGRunStatus, activity *api.DAGListActivity) bool {
	if latest.Status == ir.Queued {
		return true
	}
	return slices.ContainsFunc(activity.Runs, func(run api.DAGListActivityRun) bool {
		return run.DagRunId != latest.DAGRunID && ir.Status(run.Status).IsActive()
	})
}

// withRunChanges returns the activity with changes applied in order. It
// reports false when a change leaves a place that only a new read can fill:
// a truncated activity that loses a run may have left out a run that would
// take it. It does not change the given activity.
func withRunChanges(activity *api.DAGListActivity, changes []*eventstore.DAGRunStatusSnapshot) (*api.DAGListActivity, bool) {
	for _, change := range changes {
		listed := len(activity.Runs)
		activity = withRunChange(activity, change)
		if activity.Truncated && len(activity.Runs) < listed {
			return nil, false
		}
	}
	return activity, true
}

// withRunChange returns the activity with the run of change as the change
// tells: listed when it shows in an activity, or left out, as a retry that
// waits in the queue is. The runs stay the last started first, at most
// activityRunLimit. It does not change the given activity.
func withRunChange(activity *api.DAGListActivity, change *eventstore.DAGRunStatusSnapshot) *api.DAGListActivity {
	changed := *activity
	changed.Runs = slices.DeleteFunc(slices.Clone(activity.Runs), func(run api.DAGListActivityRun) bool {
		return run.DagRunId == change.DAGRunID
	})
	status := ir.DAGRunStatus{
		DAGRunID:   change.DAGRunID,
		Status:     change.Status,
		StartedAt:  change.StartedAt,
		FinishedAt: change.FinishedAt,
		BackfillID: change.BackfillID,
	}
	if !showsInActivity(status) {
		return &changed
	}
	changed.Runs = append(changed.Runs, toListActivityRun(status))
	slices.SortStableFunc(changed.Runs, func(x, y api.DAGListActivityRun) int {
		return runTime(y.StartedAt).Compare(runTime(x.StartedAt))
	})
	if len(changed.Runs) > activityRunLimit {
		changed.Runs = changed.Runs[:activityRunLimit]
		changed.Truncated = true
	}
	return &changed
}

// withRunsSince leaves out the runs that ended and started before since, as
// the window moved on since the activity was read. It does not change the
// kept activity.
func withRunsSince(activity *api.DAGListActivity, since time.Time) *api.DAGListActivity {
	before := func(run api.DAGListActivityRun) bool {
		return runTime(run.StartedAt).Before(since) && !ir.Status(run.Status).IsActive()
	}
	if !slices.ContainsFunc(activity.Runs, before) {
		return activity
	}
	moved := *activity
	moved.Runs = slices.DeleteFunc(slices.Clone(activity.Runs), before)
	return &moved
}
