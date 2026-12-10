// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"fmt"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// While the run events are not followed, a list reuses the activity of a DAG
// while its latest run is the same, for at most one bucket of the window and
// at most activityCacheMaxAge.
func TestActivityCacheReusesWhileTheLatestRunIsTheSame(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	latest := ir.DAGRunStatus{DAGRunID: "r1", AttemptID: "a1", Status: ir.Succeeded}
	activity := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{}}
	day := activityKey{dag: "d", window: 24 * time.Hour}
	short := activityKey{dag: "d", window: 10 * time.Minute}

	var cache activityCache
	cache.put(day, latest, at, activity)
	cache.put(short, latest, at, activity)

	kept, ok := cache.get(day, latest, at.Add(activityCacheMaxAge-time.Second))
	assert.True(t, ok)
	assert.Same(t, activity, kept)
	_, ok = cache.get(day, latest, at.Add(activityCacheMaxAge))
	assert.False(t, ok, "older than the max age")
	_, ok = cache.get(short, latest, at.Add(10*time.Second))
	assert.False(t, ok, "older than one bucket of the window")

	for name, changed := range map[string]ir.DAGRunStatus{
		"new run":    {DAGRunID: "r2", AttemptID: "a2", Status: ir.Running},
		"new status": {DAGRunID: "r1", AttemptID: "a1", Status: ir.Failed},
		"retried":    {DAGRunID: "r1", AttemptID: "a2", Status: ir.Succeeded},
	} {
		_, ok = cache.get(day, changed, at)
		assert.False(t, ok, name)
	}
}

// A service DAG starts a run each few seconds, so a list reuses its activity
// whatever its latest run, for at most serviceActivityMaxAge.
func TestActivityCacheReusesServiceActivityByAge(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	service := activityKey{dag: "s", window: 24 * time.Hour, service: true}
	activity := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{}}
	restarted := ir.DAGRunStatus{DAGRunID: "r2", AttemptID: "a2", Status: ir.Running}

	var cache activityCache
	cache.put(service, ir.DAGRunStatus{DAGRunID: "r1", AttemptID: "a1", Status: ir.Running}, at, activity)
	kept, ok := cache.get(service, restarted, at.Add(serviceActivityMaxAge-time.Second))
	assert.True(t, ok, "a new run of the service")
	assert.Same(t, activity, kept)
	_, ok = cache.get(service, restarted, at.Add(serviceActivityMaxAge))
	assert.False(t, ok, "older than the max age of a service DAG")
}

// While the run events are not followed, the activity of a plain DAG is not
// reused when it can change while the latest run stays the same.
func TestActivityCacheSkipsActivitiesThatChangeUnseen(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	plain := activityKey{dag: "d", window: 24 * time.Hour}
	service := activityKey{dag: "s", window: 24 * time.Hour, service: true}
	queued := ir.DAGRunStatus{DAGRunID: "r3", AttemptID: "a3", Status: ir.Queued}
	running := ir.DAGRunStatus{DAGRunID: "r2", AttemptID: "a2", Status: ir.Running}
	olderRunning := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{
		{DagRunId: "r2", Status: openapiv1.Status(ir.Running)},
		{DagRunId: "r1", Status: openapiv1.Status(ir.Running)},
	}}
	empty := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{}}

	var cache activityCache
	cache.put(plain, queued, at, empty)
	_, ok := cache.get(plain, queued, at)
	assert.False(t, ok, "the latest run is queued")
	cache.put(plain, running, at, olderRunning)
	_, ok = cache.get(plain, running, at)
	assert.False(t, ok, "an older run is in progress")
	cache.put(service, queued, at, empty)
	_, ok = cache.get(service, queued, at)
	assert.True(t, ok, "a service DAG keeps its buckets")
}

// While the run events are followed, a list reuses the activity of a plain
// DAG for one bucket of its window, also when an older run is in progress. A
// change drops the activity of a service DAG, whose buckets cannot take a
// run, so that a list that reads after the change sees it. An activity whose
// read began before a change of its DAG is not kept.
func TestActivityCacheFollowsRunChanges(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	window := 24 * time.Hour
	running := ir.DAGRunStatus{DAGRunID: "r2", AttemptID: "a2", Status: ir.Running}
	olderRunning := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{
		{DagRunId: "r2", Status: openapiv1.Status(ir.Running)},
		{DagRunId: "r1", Status: openapiv1.Status(ir.Running)},
	}}
	plain := activityKey{dag: "d", window: window}
	other := activityKey{dag: "o", window: window}
	service := activityKey{dag: "s", window: window, service: true}

	var cache activityCache
	cache.changed(nil, at)
	for _, key := range []activityKey{plain, other, service} {
		cache.put(key, running, at, olderRunning)
	}

	later := at.Add(activityCacheMaxAge + time.Minute)
	cache.changed(nil, later)
	kept, ok := cache.get(plain, running, later)
	assert.True(t, ok, "no run of the DAG changed")
	assert.Same(t, olderRunning, kept)

	// The first read of the service DAG is past serviceActivityMaxAge, so a
	// fresh one makes the change the only reason for a miss.
	cache.put(service, running, later, olderRunning)
	cache.changed([]*eventstore.DAGRunStatusSnapshot{runEvent("s", "r3", ir.Running, later)}, later)
	_, ok = cache.get(service, running, later)
	assert.False(t, ok, "a run of the service DAG changed")
	_, ok = cache.get(other, running, later)
	assert.True(t, ok, "the runs of another DAG did not change")

	fresh := activityKey{dag: "n", window: window}
	cache.changed([]*eventstore.DAGRunStatusSnapshot{runEvent("n", "r1", ir.Running, later)}, later)
	cache.put(fresh, running, later.Add(-time.Second), olderRunning)
	_, ok = cache.get(fresh, running, later)
	assert.False(t, ok, "the read began before the change")

	end := at.Add(window / activityBucketLimit)
	cache.changed(nil, end)
	_, ok = cache.get(other, running, end)
	assert.False(t, ok, "older than one bucket of the window")
}

// While the run events are followed, they change the activity kept for each
// window of their DAG in place, so that a list shows a change without reading
// the runs again. A run that shows takes its place by its start; a retry that
// waits in the queue, a run that has not started and a backfill run do not
// show. The activity read stays as it was.
func TestActivityCacheAppliesRunChanges(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	day := activityKey{dag: "d", window: 24 * time.Hour}
	hour := activityKey{dag: "d", window: time.Hour}
	latest := ir.DAGRunStatus{DAGRunID: "r1", AttemptID: "a1", Status: ir.Succeeded}
	read := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{
		toListActivityRun(ir.DAGRunStatus{DAGRunID: "r1", Status: ir.Succeeded,
			StartedAt: stringutil.FormatTime(at.Add(-30 * time.Minute)), FinishedAt: stringutil.FormatTime(at.Add(-29 * time.Minute))}),
	}}
	var cache activityCache
	cache.changed(nil, at)
	cache.put(day, latest, at, read)
	cache.put(hour, latest, at, read)

	finished := runEvent("d", "r2", ir.Succeeded, at.Add(-10*time.Minute))
	finished.FinishedAt = stringutil.FormatTime(at.Add(-5 * time.Minute))
	backfill := runEvent("d", "b1", ir.Succeeded, at)
	backfill.BackfillID = "fill"
	cache.changed([]*eventstore.DAGRunStatusSnapshot{
		runEvent("d", "r2", ir.Running, at.Add(-10*time.Minute)),
		finished,
		runEvent("d", "r3", ir.Running, at.Add(-20*time.Minute)),
		runEvent("d", "q1", ir.Queued, time.Time{}),
		backfill,
	}, at.Add(time.Second))
	for _, key := range []activityKey{day, hour} {
		got, ok := cache.getFollowed(key, at.Add(2*time.Second))
		require.True(t, ok, key.window)
		assert.Equal(t, []string{"r2", "r3", "r1"}, runIDsOf(got), key.window)
		assert.Equal(t, openapiv1.Status(ir.Succeeded), got.Runs[0].Status, key.window)
		assert.Equal(t, finished.FinishedAt, *got.Runs[0].FinishedAt, key.window)
	}
	assert.Equal(t, []string{"r1"}, runIDsOf(read))

	retried := runEvent("d", "r1", ir.Queued, at.Add(-30*time.Minute))
	cache.changed([]*eventstore.DAGRunStatusSnapshot{retried}, at.Add(3*time.Second))
	got, ok := cache.getFollowed(day, at.Add(4*time.Second))
	require.True(t, ok)
	assert.Equal(t, []string{"r2", "r3"}, runIDsOf(got))
}

// A change keeps at most activityRunLimit runs, the last started, and then
// tells that the activity is truncated. A truncated activity that loses a run
// is read again, as a run it left out may take the place.
func TestActivityCacheTruncatesChangedActivity(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	key := activityKey{dag: "d", window: 24 * time.Hour}
	full := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{}}
	for i := range activityRunLimit {
		full.Runs = append(full.Runs, toListActivityRun(ir.DAGRunStatus{
			DAGRunID: fmt.Sprintf("r%02d", i), Status: ir.Succeeded,
			StartedAt: stringutil.FormatTime(at.Add(-time.Duration(i+1) * time.Minute)),
		}))
	}
	var cache activityCache
	cache.changed(nil, at)
	cache.put(key, ir.DAGRunStatus{DAGRunID: "r00", AttemptID: "a", Status: ir.Succeeded}, at, full)

	cache.changed([]*eventstore.DAGRunStatusSnapshot{runEvent("d", "new", ir.Running, at)}, at.Add(time.Second))
	got, ok := cache.getFollowed(key, at.Add(2*time.Second))
	require.True(t, ok)
	require.Len(t, got.Runs, activityRunLimit)
	assert.Equal(t, "new", got.Runs[0].DagRunId)
	assert.Equal(t, fmt.Sprintf("r%02d", activityRunLimit-2), got.Runs[activityRunLimit-1].DagRunId)
	assert.True(t, got.Truncated)

	retried := runEvent("d", "r00", ir.Queued, at.Add(-time.Minute))
	cache.changed([]*eventstore.DAGRunStatusSnapshot{retried}, at.Add(3*time.Second))
	_, ok = cache.getFollowed(key, at.Add(4*time.Second))
	assert.False(t, ok, "a truncated activity lost a run")
}

// While the run events are followed, a kept activity is reused without the
// latest run of its DAG, with the changes that the events told. An activity
// kept before the events are followed, from the first read or after a pause
// whose events are never read, is dropped: the events missed before the read
// never change it.
func TestActivityCacheReusesFollowedActivity(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	key := activityKey{dag: "d", window: 24 * time.Hour}
	latest := ir.DAGRunStatus{DAGRunID: "r1", AttemptID: "a1", Status: ir.Succeeded}
	kept := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{}}
	var cache activityCache
	cache.put(key, latest, at, kept)

	_, ok := cache.getFollowed(key, at)
	assert.False(t, ok, "the run events are not followed yet")

	cache.changed(nil, at)
	_, ok = cache.getFollowed(key, at.Add(time.Second))
	assert.False(t, ok, "kept before the run events were followed")
	cache.put(key, latest, at, kept)
	got, ok := cache.getFollowed(key, at.Add(time.Second))
	assert.True(t, ok)
	assert.Same(t, kept, got)

	cache.changed([]*eventstore.DAGRunStatusSnapshot{runEvent("d", "r2", ir.Running, at)}, at.Add(2*time.Second))
	got, ok = cache.getFollowed(key, at.Add(3*time.Second))
	assert.True(t, ok)
	assert.Equal(t, []string{"r2"}, runIDsOf(got))

	cache.unfollow()
	_, ok = cache.getFollowed(key, at.Add(4*time.Second))
	assert.False(t, ok, "the run events are no longer read")
	cache.put(key, latest, at.Add(4*time.Second), kept)
	cache.changed(nil, at.Add(5*time.Second))
	_, ok = cache.getFollowed(key, at.Add(6*time.Second))
	assert.False(t, ok, "kept while the run events were not read")
	cache.put(key, latest, at.Add(4*time.Second), kept)
	_, ok = cache.getFollowed(key, at.Add(6*time.Second))
	assert.False(t, ok, "the read began before the run events were followed again")
}

// A read that began before a change of its DAG is not kept, also when the
// changes of more DAGs than the cache holds came after that change.
func TestActivityCacheKeepsOutReadsPastManyChanges(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	latest := ir.DAGRunStatus{DAGRunID: "r1", AttemptID: "a1", Status: ir.Succeeded}
	activity := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{}}
	key := activityKey{dag: "d", window: 24 * time.Hour}

	var cache activityCache
	cache.changed(nil, at)
	cache.changed([]*eventstore.DAGRunStatusSnapshot{runEvent("d", "r1", ir.Succeeded, at)}, at.Add(time.Second))
	for i := range activityCacheSize {
		cache.changed([]*eventstore.DAGRunStatusSnapshot{runEvent(fmt.Sprintf("other-%d", i), "r", ir.Running, at)}, at.Add(2*time.Second))
	}
	cache.put(key, latest, at.Add(time.Second/2), activity)

	_, ok := cache.get(key, latest, at.Add(3*time.Second))
	assert.False(t, ok)
}

// A change drops a kept activity older than one bucket of its window, so that
// the events of a busy DAG do not keep its stale activity in a full cache in
// place of an activity that lists can still reuse.
func TestActivityCacheDropsStaleActivityOnChange(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	later := at.Add(time.Hour)
	window := 24 * time.Hour
	latest := ir.DAGRunStatus{DAGRunID: "r1", AttemptID: "a1", Status: ir.Succeeded}
	activity := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{}}
	quiet := func(i int) activityKey {
		return activityKey{dag: fmt.Sprintf("quiet-%d", i), window: window}
	}

	var cache activityCache
	cache.changed(nil, at)
	cache.put(activityKey{dag: "busy", window: window}, latest, at, activity)
	for i := range activityCacheSize - 1 {
		cache.put(quiet(i), latest, later.Add(-time.Minute), activity)
	}
	cache.changed([]*eventstore.DAGRunStatusSnapshot{runEvent("busy", "r2", ir.Running, later)}, later)
	cache.put(activityKey{dag: "new", window: window}, latest, later.Add(time.Second), activity)

	_, ok := cache.getFollowed(quiet(0), later.Add(2*time.Second))
	assert.True(t, ok, "a stale activity pushed out one that lists can reuse")
}

func runEvent(dag, id string, status ir.Status, started time.Time) *eventstore.DAGRunStatusSnapshot {
	event := &eventstore.DAGRunStatusSnapshot{Name: dag, DAGRunID: id, Status: status}
	if !started.IsZero() {
		event.StartedAt = stringutil.FormatTime(started)
	}
	return event
}

func runIDsOf(activity *openapiv1.DAGListActivity) []string {
	ids := make([]string, 0, len(activity.Runs))
	for _, run := range activity.Runs {
		ids = append(ids, run.DagRunId)
	}
	return ids
}

// When the run events are no longer read, a list reuses the activity of a
// plain DAG for at most activityCacheMaxAge again.
func TestActivityCacheFallsBackWhenTheEventsStop(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	latest := ir.DAGRunStatus{DAGRunID: "r1", AttemptID: "a1", Status: ir.Succeeded}
	activity := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{}}
	key := activityKey{dag: "d", window: 24 * time.Hour}

	var cache activityCache
	cache.changed(nil, at)
	cache.put(key, latest, at, activity)
	last := at.Add(activityCacheMaxAge)
	cache.changed(nil, last)
	_, ok := cache.get(key, latest, last)
	assert.True(t, ok, "the events are read")
	_, ok = cache.get(key, latest, last.Add(activityFollowGrace))
	assert.False(t, ok, "the events stopped and the activity is older than the max age")
}

// A list that reuses an activity leaves out the ended runs that the window
// passed since it was read, and keeps the run in progress. The kept activity
// stays as it was read.
func TestCachedDAGActivityFollowsTheWindow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	window := 24 * time.Hour
	since := at.Add(-window)
	run := func(id string, status ir.Status, started time.Time) openapiv1.DAGListActivityRun {
		return openapiv1.DAGListActivityRun{DagRunId: id, Status: openapiv1.Status(status), StartedAt: stringutil.FormatTime(started)}
	}
	latest := ir.DAGRunStatus{DAGRunID: "long", AttemptID: "a", Status: ir.Running}
	kept := &openapiv1.DAGListActivity{Runs: []openapiv1.DAGListActivityRun{
		run("in", ir.Succeeded, since.Add(10*time.Second)),
		run("out", ir.Failed, since.Add(time.Second)),
		run("long", ir.Running, since.Add(-time.Hour)),
	}}
	a := &API{}
	a.activities.put(activityKey{dag: "d", window: window}, latest, at, kept)

	// No run repository: the activity can only come from the cache.
	moved, err := a.cachedDAGActivity(t.Context(), &ir.DAG{Name: "d"}, latest, at.Add(5*time.Second), window)
	assert.NoError(t, err)
	ids := make([]string, 0, len(moved.Runs))
	for _, r := range moved.Runs {
		ids = append(ids, r.DagRunId)
	}
	assert.Equal(t, []string{"in", "long"}, ids)
	assert.Len(t, kept.Runs, 3)
}
