// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec100_service_run_history_test

import (
	"slices"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A scheduler that stops for more than restart_wait_sec plus 60 seconds
// leaves a gap: the first run after the restart records a gap event that holds
// the length of the gap and the ID of this run. The stop is not active time,
// so the uptime falls below 1 while the runs still succeed, except for a run
// that the stop kills.
//
// This is the slow test of the suite: it waits 65 seconds with no scheduler.
func TestStoppedSchedulerLeavesAGap(t *testing.T) {
	if testing.Short() {
		t.Skip("waits 65 seconds with no scheduler")
	}
	t.Parallel()
	p := newProject(t, "ok")
	p.startServer()
	scheduler := p.startScheduler()

	require.True(t, p.eventually(func() bool {
		return p.availability("service_ok").TotalCount >= 3
	}, wait, poll), "fewer than 3 samples")
	require.Empty(t, eventsOfKind(p.events("service_ok", nil).Events, api.RunHistoryEventKindGap), "no gap while the scheduler runs")

	// A gap follows a run that succeeded. Stop between two runs, so that the
	// stop does not abort a run.
	require.True(t, p.eventually(func() bool {
		return p.betweenRuns("service_ok")
	}, wait, 100*time.Millisecond), "no moment between two runs")
	scheduler.Stop()
	known := runIDs(p.runs("service_ok"))
	// restart_wait_sec is 1: a gap is more than 61 seconds.
	time.Sleep(65 * time.Second)
	restarted := p.startScheduler()

	var gap api.RunHistoryEvent
	found := p.eventually(func() bool {
		found := eventsOfKind(p.events("service_ok", nil).Events, api.RunHistoryEventKindGap)
		if len(found) == 0 {
			return false
		}
		gap = found[0]
		return true
	}, wait, poll)
	if !found {
		for _, r := range p.runs("service_ok") {
			t.Logf("run %s status %v start %s end %s known %t", r.DagRunId, r.Status, r.StartedAt, r.FinishedAt, slices.Contains(known, r.DagRunId))
		}
		t.Logf("events: %+v", p.events("service_ok", nil).Events)
		t.Logf("restarted scheduler output:\n%s", restarted.Output())
		require.FailNow(t, "no gap event")
	}

	require.NotNil(t, gap.GapSeconds)
	assert.GreaterOrEqual(t, *gap.GapSeconds, int64(61))
	assert.Less(t, *gap.GapSeconds, int64(300))

	// The gap event names the first run that started after the restart.
	var fresh []api.DAGRunSummary
	for _, r := range p.runs("service_ok") {
		if !slices.Contains(known, r.DagRunId) {
			fresh = append(fresh, r)
		}
	}
	require.NotEmpty(t, fresh)
	first := slices.MinFunc(fresh, func(a, b api.DAGRunSummary) int {
		return time.Time.Compare(parseTime(t, a.StartedAt), parseTime(t, b.StartedAt))
	})
	assert.Equal(t, first.DagRunId, gap.RunId)

	assert.Len(t, eventsOfKind(p.events("service_ok", nil).Events, api.RunHistoryEventKindGap), 1, "one stop gives one gap event")

	// The uptime is on whole minutes, so it shows the stop once a minute
	// that the stop takes part of is closed.
	var uptime float64
	ok := p.eventually(func() bool {
		known := false
		uptime, known = p.uptimeOf("service_ok")
		return known && uptime < 0.97
	}, 2*time.Minute, time.Second)
	require.True(t, ok, "the stop is not active time (last uptime %v)", uptime)
	assert.Greater(t, uptime, 0.0)

	av := p.availability("service_ok")
	window := av.Windows[0]
	assert.GreaterOrEqual(t, window.Count, int64(3))
	// The scheduler can start a run between the check and the stop, and the
	// stop kills it: that run is the only one that can fail.
	assert.LessOrEqual(t, window.Failures, int64(1))
	require.NotNil(t, window.Availability)
	assert.InDelta(t, float64(window.Count-window.Failures)/float64(window.Count), *window.Availability, 1e-9)
}

func parseTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	require.NoError(t, err)
	return at
}
