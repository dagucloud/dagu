// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec100_service_run_history_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestServiceHistory runs, on one server and scheduler, service DAGs that
// restart as designed, one with a retention of one run, one that fails until
// the test lets it succeed, one whose run lasts longer than the restart
// wait, and a DAG that is not a service DAG and ran once by hand.
func TestServiceHistory(t *testing.T) {
	t.Parallel()
	p := newProject(t, "mixed")
	failFlag := p.dagu.ProjectPath("mixed/fail.flag")
	p.dagu.WriteFile("mixed/fail.flag", "")
	p.startServer()
	p.dagu.RunWithEnv(p.env(), "start", "--run-id=plain-1", "mixed/plain.yaml").ExpectExitCode(0)
	started := time.Now()
	scheduler := p.startScheduler()
	// The long run lasts 10 minutes and goes on alone after the scheduler
	// stops, writing to the home, so it ends before the home is removed.
	t.Cleanup(func() {
		scheduler.Stop()
		p.dagu.RunWithEnv(p.env(), "stop", "mixed/service_long.yaml").ExpectExitCode(0)
	})

	// Each run has one sample: after some runs, the total count and the sum
	// of the counts of the buckets equal the count of the runs that ended.
	t.Run("OneSampleForEachRun", func(t *testing.T) {
		p := p.on(t)
		var ended, total, sum int64
		ok := assert.Eventually(t, func() bool {
			ended = int64(len(p.ended("service_ok")))
			total = p.availability("service_ok").TotalCount
			sum = p.countOf("service_ok")
			return ended >= 3 && total == ended && sum == ended
		}, wait, poll)
		if !ok {
			p.logState("service_ok")
			require.FailNow(t, "the samples do not match the runs", "ended runs %d, total count %d, sum of buckets %d", ended, total, sum)
		}
	})

	// A window of three years answers with at most `points` buckets, from the
	// day tier.
	t.Run("ThreeYearWindow", func(t *testing.T) {
		p := p.on(t)
		const points = 600
		now := time.Now().UTC()
		series := p.samples("service_ok", url.Values{
			"from":   {now.AddDate(-3, 0, 0).Format(time.RFC3339Nano)},
			"to":     {now.Format(time.RFC3339Nano)},
			"points": {strconv.Itoa(points)},
		})
		assert.Equal(t, 86400, series.ResolutionSeconds)
		assert.NotEmpty(t, series.Buckets)
		assert.LessOrEqual(t, len(series.Buckets), points)
	})

	// The activity of the DAGs that a request names gives a service DAG
	// buckets, at most 60, in the tier of the samples query with 60 points,
	// and no run. A DAG that is not a service DAG keeps its runs.
	t.Run("ActivityInDAGList", func(t *testing.T) {
		p := p.on(t)
		// last is the page the poll read last. A poll can still run when the
		// wait ends, so the poll stores the page atomically.
		var last atomic.Pointer[api.DAGListActivityPage]
		var activities map[string]*api.DAGListActivity
		ok := assert.Eventually(t, func() bool {
			page, byName := p.activity(86400, "service_ok", "plain")
			last.Store(&page)
			activities = byName
			activity := activities["service_ok"]
			if activity == nil || activity.Buckets == nil {
				return false
			}
			var n int64
			for _, b := range *activity.Buckets {
				n += b.Count
			}
			return n >= 2
		}, wait, poll)
		if !ok {
			page, err := json.Marshal(last.Load())
			require.NoError(t, err)
			t.Logf("last activity page: %s", page)
			p.logState("service_ok")
			require.FailNow(t, "no runs in the buckets of the activity of the service DAG")
		}
		activity := activities["service_ok"]
		assert.Empty(t, activity.Runs)
		assert.False(t, activity.Truncated)
		assert.LessOrEqual(t, len(*activity.Buckets), 60)
		require.NotNil(t, activity.ResolutionSeconds)
		now := time.Now().UTC()
		series := p.samples("service_ok", url.Values{
			"from":   {now.Add(-24 * time.Hour).Format(time.RFC3339Nano)},
			"to":     {now.Format(time.RFC3339Nano)},
			"points": {"60"},
		})
		assert.Equal(t, series.ResolutionSeconds, *activity.ResolutionSeconds)

		plain := activities["plain"]
		require.NotNil(t, plain)
		require.Len(t, plain.Runs, 1)
		assert.Equal(t, "plain-1", plain.Runs[0].DagRunId)
		assert.Empty(t, plain.Buckets)
		assert.Nil(t, plain.ResolutionSeconds)
	})

	// With hist_retention_runs 1, the retention removes the older runs, but
	// each run keeps its sample. The runs are at least 2 seconds apart, so
	// each bucket of the raw tier that has a sample holds one: a double write
	// would give a count of 2.
	t.Run("RetentionKeepsSamples", func(t *testing.T) {
		p := p.on(t)
		query := func() url.Values {
			return url.Values{
				"from":   {started.Add(-5 * time.Second).UTC().Format(time.RFC3339Nano)},
				"to":     {time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)},
				"points": {"2000"},
			}
		}
		require.Eventually(t, func() bool {
			return len(recorded(p.samples("service_retention", query()))) >= 4
		}, wait, poll, "fewer than 4 samples")

		series := p.samples("service_retention", query())
		assert.Equal(t, 1, series.ResolutionSeconds)
		samples := recorded(series)
		for _, b := range samples {
			assert.Equal(t, int64(1), b.Count, "bucket %s", b.Time)
		}
		assert.LessOrEqual(t, len(p.runs("service_retention")), 2, "the retention keeps the latest run, and the running one")
		assert.GreaterOrEqual(t, p.availability("service_retention").TotalCount, int64(len(samples)))
	})

	// A run that fails gives a failed sample and a failed event with its run
	// ID. The next run that does not fail gives a recovered event.
	t.Run("FailedAndRecoveredEvents", func(t *testing.T) {
		p := p.on(t)
		var failed api.RunHistoryEvent
		require.Eventually(t, func() bool {
			found := eventsOfKind(p.events("service_flaky", nil).Events, api.RunHistoryEventKindFailed)
			if len(found) == 0 {
				return false
			}
			failed = found[0]
			return true
		}, wait, poll, "no failed event")

		require.NotEmpty(t, failed.RunId)
		retained := p.ended("service_flaky")
		idx := slices.IndexFunc(retained, func(r api.DAGRunSummary) bool { return r.DagRunId == failed.RunId })
		require.GreaterOrEqual(t, idx, 0, "the failed event names a run that the server keeps")
		assert.Equal(t, api.StatusFailed, retained[idx].Status)

		var windows api.SampleAvailability
		require.Eventually(t, func() bool {
			windows = p.availability("service_flaky")
			return windows.Windows[0].Failures >= 1
		}, wait, poll, "no failure in the availability")
		assert.NotNil(t, windows.LastFailureAt)
		require.NotNil(t, windows.Windows[0].Availability)
		assert.Less(t, *windows.Windows[0].Availability, 1.0)

		// Failed runs follow one another: one outage, one failed event.
		require.NoError(t, os.Remove(failFlag))
		var recovered api.RunHistoryEvent
		require.Eventually(t, func() bool {
			found := eventsOfKind(p.events("service_flaky", nil).Events, api.RunHistoryEventKindRecovered)
			if len(found) == 0 {
				return false
			}
			recovered = found[0]
			return true
		}, wait, poll, "no recovered event")

		require.NotEmpty(t, recovered.RunId)
		retained = p.ended("service_flaky")
		idx = slices.IndexFunc(retained, func(r api.DAGRunSummary) bool { return r.DagRunId == recovered.RunId })
		require.GreaterOrEqual(t, idx, 0, "the recovered event names a run that the server keeps")
		assert.Equal(t, api.StatusSuccess, retained[idx].Status)
		require.NotNil(t, recovered.FailedCount)
		assert.GreaterOrEqual(t, *recovered.FailedCount, int64(1))
		require.NotNil(t, recovered.OutageSeconds)
		assert.GreaterOrEqual(t, *recovered.OutageSeconds, int64(0))

		all := p.events("service_flaky", nil).Events
		assert.Len(t, eventsOfKind(all, api.RunHistoryEventKindFailed), 1, "one outage gives one failed event")
		assert.Empty(t, eventsOfKind(all, api.RunHistoryEventKindGap))
		assert.False(t, all[0].Time.Before(all[len(all)-1].Time), "the newest event is first")
	})

	// A service DAG that restarts as designed is active all the time: a run
	// of a few milliseconds, one second of restart wait and the delay of the
	// queue make a gap of 3 to 6 seconds between two runs, and this gap is
	// not a stop. The uptime is near 1, and not near the share of the run in
	// the period. The uptime is on whole minutes, so the check waits for the
	// first full minute.
	t.Run("UptimeOfFastRestart", func(t *testing.T) {
		if testing.Short() {
			t.Skip("waits for a full minute")
		}
		p := p.on(t)
		var uptime float64
		ok := assert.Eventually(t, func() bool {
			known := false
			uptime, known = p.uptimeOf("service_ok")
			return known && p.availability("service_ok").TotalCount >= 10 && uptime >= 0.9
		}, 3*wait, time.Second)
		require.True(t, ok, "no uptime, fewer than 10 runs, or an uptime under 0.9 (last value %v)", uptime)
		assert.LessOrEqual(t, uptime, 1.0)

		// The minute buckets of the samples give the up time of the run
		// history. A bucket never has more than its own width.
		var up int64
		for _, b := range p.samples("service_ok", url.Values{"points": {"2000"}}).Buckets {
			if b.UpMs != nil {
				assert.LessOrEqual(t, *b.UpMs, int64(60_000))
				up += *b.UpMs
			}
		}
		assert.Positive(t, up)
	})

	// A service DAG whose run lasts longer than the restart wait has one long
	// run. No run has ended, so no sample exists, but the run in progress
	// counts: the uptime is near 1, and the success rate has no value. The
	// uptime starts at the next full minute, because the window is made of
	// whole minutes.
	t.Run("UptimeOfRunInProgress", func(t *testing.T) {
		p := p.on(t)
		var uptime float64
		ok := assert.Eventually(t, func() bool {
			var known bool
			uptime, known = p.uptimeOf("service_long")
			return known
		}, 2*wait, poll)
		require.True(t, ok, "the availability gave no uptime")
		assert.GreaterOrEqual(t, uptime, 0.99)
		assert.LessOrEqual(t, uptime, 1.0)

		// The fields of the success rate do not change: no run ended.
		av := p.availability("service_long")
		assert.Zero(t, av.TotalCount)
		assert.Zero(t, av.Streak)
		assert.Nil(t, av.LastFailureAt)
		require.Len(t, av.Windows, 4)
		for _, w := range av.Windows {
			assert.Zero(t, w.Count)
			assert.Nil(t, w.Availability, "window %s", w.Window)
		}

		// The samples of the history give the uptime of their window. No run
		// ended, so no bucket has a run, but the run in progress gives its up
		// time to the buckets that it covers.
		series := p.samples("service_long", url.Values{"points": {"2000"}})
		require.NotNil(t, series.Uptime)
		assert.GreaterOrEqual(t, *series.Uptime, 0.99)
		require.NotEmpty(t, series.Buckets)
		for _, b := range series.Buckets {
			assert.Zero(t, b.Count)
			assert.Zero(t, b.Failures)
			require.NotNil(t, b.UpMs)
			assert.Positive(t, *b.UpMs)
			assert.LessOrEqual(t, *b.UpMs, int64(series.ResolutionSeconds)*1000)
		}

		// The activity of the DAG gives it too, with the same buckets with up
		// time: the strip is green where the service is up, and the run in
		// progress shows.
		activity := p.listActivity(3600, "service_long")["service_long"]
		require.NotNil(t, activity)
		require.NotNil(t, activity.Uptime)
		assert.GreaterOrEqual(t, *activity.Uptime, 0.99)
		require.NotNil(t, activity.Buckets)
		require.NotEmpty(t, *activity.Buckets)
		for _, b := range *activity.Buckets {
			assert.Zero(t, b.Count)
			require.NotNil(t, b.UpMs)
			assert.Positive(t, *b.UpMs)
		}
	})
}

// activity returns the activity page over the window of seconds, and the
// activity of each DAG that it names, by file name.
func (p *project) activity(window int, names ...string) (api.DAGListActivityPage, map[string]*api.DAGListActivity) {
	p.t.Helper()
	page := getJSON[api.DAGListActivityPage](p, http.StatusOK, "/dag-list-activity", url.Values{"window": {strconv.Itoa(window)}, "fileName": names})
	byName := map[string]*api.DAGListActivity{}
	for _, entry := range page.Dags {
		byName[entry.FileName] = &entry.Activity
	}
	return page, byName
}

// listActivity returns the activity of the DAGs over the window of seconds,
// by file name.
func (p *project) listActivity(window int, names ...string) map[string]*api.DAGListActivity {
	p.t.Helper()
	_, byName := p.activity(window, names...)
	return byName
}

// recorded returns the buckets that hold samples. A bucket with active time
// and no sample is in the series with a count of 0 (spec 100).
func recorded(series api.SampleSeries) []api.SampleBucket {
	var out []api.SampleBucket
	for _, b := range series.Buckets {
		if b.Count > 0 {
			out = append(out, b)
		}
	}
	return out
}

// Runs that a user starts while no scheduler runs get their samples when the
// scheduler starts, since they are among the 10 newest runs of the DAG.
func TestRunsWhileNoScheduler(t *testing.T) {
	t.Parallel()
	p := newProject(t, "ok")
	p.startServer()

	started := time.Now()
	const byHand = 3
	for i := range byHand {
		p.dagu.RunWithEnv(p.env(), "start", fmt.Sprintf("--run-id=hand-%d", i), "ok/service_ok.yaml").ExpectExitCode(0)
	}
	empty := p.samples("service_ok", nil)
	require.Empty(t, empty.Buckets, "no scheduler ran: nothing records the runs")

	// The window ends before the scheduler starts, so it holds the runs by hand
	// only. Sleep over a second so that no bucket of the raw tier is shared.
	time.Sleep(2200 * time.Millisecond)
	until := time.Now().Truncate(time.Second).Add(-time.Second)
	p.startScheduler()

	query := url.Values{
		"from":   {started.Add(-2 * time.Second).UTC().Format(time.RFC3339Nano)},
		"to":     {until.UTC().Format(time.RFC3339Nano)},
		"points": {"2000"},
	}
	var sum int64
	ok := assert.Eventually(t, func() bool {
		sum = 0
		for _, b := range p.samples("service_ok", query).Buckets {
			sum += b.Count
		}
		return sum == byHand
	}, wait, poll)
	require.True(t, ok, "samples of the runs by hand: %d, want %d", sum, byHand)
	assert.GreaterOrEqual(t, p.availability("service_ok").TotalCount, int64(byHand))
}
