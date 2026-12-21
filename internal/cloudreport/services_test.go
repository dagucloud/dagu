// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/samples"
)

// fakeServices is a server's service DAGs with their run histories.
type fakeServices struct {
	dags []ServiceDAG
	dirs map[string]string
}

func (s *fakeServices) List(context.Context) ([]ServiceDAG, error) { return s.dags, nil }

func (s *fakeServices) Names(context.Context) ([]string, error) {
	var names []string
	for _, d := range s.dags {
		names = append(names, d.Name)
	}
	return names, nil
}

func (s *fakeServices) HistoryDir(name string) (string, bool) {
	dir, ok := s.dirs[name]
	return dir, ok
}

// serviceHistory is the run history of the loop service DAG.
type serviceHistory struct {
	t   *testing.T
	dir string
}

func newServiceHistory(t *testing.T) *serviceHistory {
	return &serviceHistory{t: t, dir: t.TempDir()}
}

// record records runs of the history, each started at its time, failed when
// fail says so.
func (h *serviceHistory) record(at time.Time, runs int, fail func(i int) bool) {
	h.t.Helper()
	clock := at
	rec, err := samples.OpenRecorder(context.Background(), h.dir, samples.Options{Now: func() time.Time { return clock }, RunHistory: true})
	require.NoError(h.t, err)
	for i := range runs {
		clock = at.Add(time.Duration(i) * 10 * time.Second)
		s := samples.Sample{Time: clock, Duration: 2 * time.Second, RunID: fmt.Sprintf("run-%d", i)}
		if fail(i) {
			s.ExitCode, s.Message = 1, "boom"
		}
		require.NoError(h.t, rec.Record(context.Background(), s))
	}
	require.NoError(h.t, rec.Close(context.Background()))
}

// recordRun records one run that started at start and took d.
func (h *serviceHistory) recordRun(start time.Time, d time.Duration) {
	h.t.Helper()
	end := start.Add(d)
	rec, err := samples.OpenRecorder(context.Background(), h.dir, samples.Options{Now: func() time.Time { return end }, RunHistory: true})
	require.NoError(h.t, err)
	require.NoError(h.t, rec.Record(context.Background(), samples.Sample{Time: start, Duration: d, RunID: "long"}))
	require.NoError(h.t, rec.Close(context.Background()))
}

// hourOf is the hour of entry that starts at start.
func hourOf(t *testing.T, entry serviceDAGEntry, start string) serviceHour {
	t.Helper()
	for _, h := range entry.Hours {
		if h.Start == start {
			return h
		}
	}
	require.Failf(t, "no such hour", "%s not in %v", start, entry.Hours)
	return serviceHour{}
}

func always(bool) func(int) bool { return func(int) bool { return true } }
func never(int) bool             { return false }

// loopServices is the loop service DAG, failing, with its history in dir.
func loopServices(dir string) *fakeServices {
	return failingService("loop", dir)
}

// failingService is the service DAG called name, failing, with its history
// in dir.
func failingService(name, dir string) *fakeServices {
	latest := run(name, "run-9", ir.Failed)
	latest.Error = "boom"
	return &fakeServices{
		dags: []ServiceDAG{{Name: name, RestartPolicy: "always", RestartWait: time.Second, State: "failing", Latest: latest}},
		dirs: map[string]string{name: dir},
	}
}

// serviceEntries returns the service DAGs in report by their namespace's
// name and their own.
func serviceEntries(t *testing.T, report receivedReport) map[string]serviceDAGEntry {
	t.Helper()
	listed := decodeServices(t, report).ServiceDAGs
	require.NotNil(t, listed)
	entries := make(map[string]serviceDAGEntry, len(*listed))
	for _, e := range *listed {
		entries[e.Namespace.Name+"/"+e.Workflow] = e
	}
	return entries
}

// servicesReport is the part of a report about service DAGs.
type servicesReport struct {
	ServiceDAGs *[]serviceDAGEntry `json:"service_dags"`
	Total       *int               `json:"service_dags_total"`
}

func decodeServices(t *testing.T, report receivedReport) servicesReport {
	t.Helper()
	var got servicesReport
	require.NoError(t, json.Unmarshal([]byte(report.body), &got))
	return got
}

// startServiceReporter starts a reporter of the events in dir at level that
// lists services.
func startServiceReporter(t *testing.T, console *fakeConsole, dir *eventDir, services ServiceDAGs, level config.ReportLevel,
	start time.Time,
) (*Reporter, *fakeClock) {
	t.Helper()
	events := dir.events()
	events.Services = services
	r := newReporter(console.credentials, nil, fixedLevel(level))
	r.events = newEventFeed(events, nil)
	clock := startReporterAt(t.Context(), t, r, noJitter, start)
	clock.wait()
	return r, clock
}

// emitService stores the event of a status change of a service DAG's run.
func (d *eventDir) emitService(eventType eventstore.EventType, status *ir.DAGRunStatus) {
	d.t.Helper()
	d.put(eventstore.NewDAGRunEvent(eventstore.Source{Service: eventstore.SourceServiceScheduler}, eventType, status,
		map[string]any{eventstore.ServiceDAGDataKey: true}))
}

// A service DAG's runs never reach a report, finished or in progress, and
// make no report early; another DAG's runs still do.
func TestReportsCarryNoServiceRuns(t *testing.T) {
	t.Parallel()

	dir := newEventDir(t)
	console := newFakeConsole(t)
	_, clock := startServiceReporter(t, console, dir, &fakeServices{}, config.ReportRuns, testClockStart)
	dir.emitService(eventstore.TypeDAGRunRunning, run("loop", "run-1", ir.Running))
	dir.emitService(eventstore.TypeDAGRunFailed, run("loop", "run-1", ir.Failed))
	dir.emit(eventstore.TypeDAGRunSucceeded, etlRun(ir.Succeeded))

	report, passed := clock.nextReport(console)

	assert.Equal(t, maxStartDelay/2, passed, "a service run's failure is not urgent")
	assert.Equal(t, []string{"run-1"}, decodeFinished(t, report).ids(t))
	assert.Equal(t, "etl", decodeReport(t, report).Finished[0].Workflow)
	assert.Empty(t, decodeActive(t, report).ids(t))
}

// A report at runs lists each service DAG with its state, its open outage,
// its events, and its hours; their error text goes only at errors, and a
// report at health lists none.
func TestReportListsServiceDAGs(t *testing.T) {
	t.Parallel()

	history := newServiceHistory(t)
	history.record(testClockStart.Add(-20*time.Minute), 3, always(true))
	report := func(t *testing.T, level config.ReportLevel) servicesReport {
		t.Helper()
		dir := newEventDir(t)
		console := newFakeConsole(t)
		_, clock := startServiceReporter(t, console, dir, loopServices(history.dir), level, testClockStart)
		return decodeServices(t, nextReport(t, clock, console))
	}

	got := report(t, config.ReportRuns)
	require.NotNil(t, got.ServiceDAGs)
	require.Len(t, *got.ServiceDAGs, 1)
	assert.Equal(t, 1, *got.Total)
	loop := (*got.ServiceDAGs)[0]
	assert.Equal(t, "failing", loop.State)
	assert.Equal(t, &serviceOutage{Open: true, FailedCount: 3, Since: "2026-10-10T09:10:00Z", LastFailureAt: "2026-10-10T09:10:20Z"},
		loop.Outage)
	require.Len(t, loop.Events, 1)
	assert.Equal(t, serviceEvent{Type: "failed", At: "2026-10-10T09:10:00Z", DAGRunID: "run-0", FailedCount: 1}, loop.Events[0])
	require.NotEmpty(t, loop.Hours)
	last := loop.Hours[len(loop.Hours)-1]
	assert.Equal(t, "2026-10-10T09:00:00Z", last.Start)
	assert.Equal(t, uint64(3), last.Count)
	assert.Equal(t, int64(6000), last.SumMs)
	assert.Empty(t, loop.LatestRun.Error, "no error text below errors")

	errors := report(t, config.ReportErrors)
	assert.Equal(t, "boom", (*errors.ServiceDAGs)[0].LatestRun.Error)
	assert.Equal(t, "boom", (*errors.ServiceDAGs)[0].Events[0].Message)

	assert.Nil(t, report(t, config.ReportHealth).ServiceDAGs)
}

// With namespaces off, a service DAG names no namespace, so the report stays
// as protocol 2 sends it.
func TestServiceDAGsNameNoNamespaceWhenOff(t *testing.T) {
	t.Parallel()

	history := newServiceHistory(t)
	dir := newEventDir(t)
	console := newFakeConsole(t)
	_, clock := startServiceReporter(t, console, dir, loopServices(history.dir), config.ReportRuns, testClockStart)

	var got struct {
		ServiceDAGs []map[string]json.RawMessage `json:"service_dags"`
	}
	require.NoError(t, json.Unmarshal([]byte(nextReport(t, clock, console).body), &got))
	require.Len(t, got.ServiceDAGs, 1)
	assert.NotContains(t, got.ServiceDAGs[0], "namespace")
}

// With namespaces on, a report lists the service DAGs of every namespace,
// each naming its namespace, so one DAG name in two namespaces is two
// services, each with its own run history.
func TestReportListsServiceDAGsOfEveryNamespace(t *testing.T) {
	t.Parallel()

	defaultWeb, financeWeb := newServiceHistory(t), newServiceHistory(t)
	defaultWeb.record(testClockStart.Add(-20*time.Minute), 1, always(true))
	financeWeb.record(testClockStart.Add(-20*time.Minute), 2, always(true))
	p := newNamespaceStores(t)
	p.add("finance")
	p.serve(namespace.DefaultName, failingService("web", defaultWeb.dir))
	p.serve("finance", failingService("web", financeWeb.dir))
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)

	report := nextReport(t, clock, console)

	entries := serviceEntries(t, report)
	require.Len(t, entries, 2)
	assert.EqualValues(t, 1, entries["default/web"].Outage.FailedCount)
	assert.EqualValues(t, 2, entries["finance/web"].Outage.FailedCount)
	assert.Equal(t, 2, *decodeServices(t, report).Total)
	assert.Contains(t, report.body, `{"namespace":{"id":"id-finance","name":"finance","display_name":"Finance"},"workflow":"web",`)
}

// What accepted reports sent of one DAG name in two namespaces is kept
// apart: after a restart, neither namespace's service sends its events
// again. A namespace listed without its stores keeps what was sent of its
// services, and one no longer listed takes it with it.
func TestServiceMarksOfTwoNamespacesStayApart(t *testing.T) {
	t.Parallel()

	defaultWeb, financeWeb := newServiceHistory(t), newServiceHistory(t)
	defaultWeb.record(testClockStart.Add(-10*time.Minute), 1, always(true))
	financeWeb.record(testClockStart.Add(-30*time.Minute), 1, always(true))
	finance := failingService("web", financeWeb.dir)
	p := newNamespaceStores(t)
	p.add("finance")
	p.serve(namespace.DefaultName, failingService("web", defaultWeb.dir))
	p.serve("finance", finance)
	console := newFakeConsole(t)
	reporter, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	first := serviceEntries(t, nextReport(t, clock, console))
	require.Len(t, first["default/web"].Events, 1)
	require.Len(t, first["finance/web"].Events, 1)
	reporter.Stop()

	reporter, clock = p.start(t.Context(), console.credentials, p.feed(), clock.now())
	again := serviceEntries(t, nextReport(t, clock, console))
	assert.Empty(t, again["default/web"].Events)
	assert.Empty(t, again["finance/web"].Events)

	p.serve("finance", nil)
	assert.NotContains(t, serviceEntries(t, nextReport(t, clock, console)), "finance/web")
	p.serve("finance", finance)
	reopened := serviceEntries(t, nextReport(t, clock, console))
	require.Contains(t, reopened, "finance/web")
	assert.Empty(t, reopened["finance/web"].Events)

	p.remove("finance")
	assert.Equal(t, []string{"default/web"}, slices.Collect(maps.Keys(serviceEntries(t, nextReport(t, clock, console)))))
	reporter.Stop()
	saved, err := os.ReadFile(p.server.stateFile)
	require.NoError(t, err)
	assert.NotContains(t, string(saved), "id-finance/web")
}

// An outage of one DAG name in two namespaces sends a report early for each,
// as each service has its own wait between early reports.
func TestServiceOutagesOfTwoNamespacesReportEarly(t *testing.T) {
	t.Parallel()

	histories := map[string]*serviceHistory{namespace.DefaultName: newServiceHistory(t), "finance": newServiceHistory(t)}
	p := newNamespaceStores(t)
	p.add("finance")
	for name, history := range histories {
		history.record(testClockStart.Add(-20*time.Minute), 3, never)
		p.serve(name, failingService("web", history.dir))
	}
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	nextReport(t, clock, console)

	for _, name := range []string{namespace.DefaultName, "finance"} {
		histories[name].record(clock.now().Add(-time.Second), 1, always(true))
		p.emitService(name, eventstore.TypeDAGRunFailed, run("web", "run-"+name, ir.Failed))
		report, passed := clock.nextReport(console)
		assert.Equal(t, eventCheckInterval, passed, name)
		assert.Len(t, serviceEntries(t, report)[name+"/web"].Events, 1, name)
	}
}

// A new outage of a service DAG whose run just ended sends a report early,
// once per serviceUrgentEvery; a service that keeps failing in the same
// outage, or recovers, waits for the next report.
func TestAServiceOutageReportsEarly(t *testing.T) {
	t.Parallel()

	history := newServiceHistory(t)
	history.record(testClockStart.Add(-20*time.Minute), 3, never)
	dir := newEventDir(t)
	console := newFakeConsole(t)
	_, clock := startServiceReporter(t, console, dir, loopServices(history.dir), config.ReportRuns, testClockStart)
	nextReport(t, clock, console)

	history.record(clock.now().Add(-time.Second), 1, always(true))
	dir.emitService(eventstore.TypeDAGRunFailed, run("loop", "run-10", ir.Failed))
	report, passed := clock.nextReport(console)
	assert.Equal(t, eventCheckInterval, passed)
	events := (*decodeServices(t, report).ServiceDAGs)[0].Events
	require.Len(t, events, 1)
	assert.Equal(t, "failed", events[0].Type)

	history.record(clock.now().Add(-time.Second), 1, always(true))
	dir.emitService(eventstore.TypeDAGRunFailed, run("loop", "run-11", ir.Failed))
	_, passed = clock.nextReport(console)
	assert.Greater(t, passed, eventCheckInterval, "the same outage goes at the normal pace")

	history.record(clock.now().Add(-time.Second), 1, never)
	dir.emitService(eventstore.TypeDAGRunSucceeded, run("loop", "run-12", ir.Succeeded))
	_, passed = clock.nextReport(console)
	assert.Greater(t, passed, eventCheckInterval, "a recovery goes at the normal pace")
	history.record(clock.now().Add(-time.Second), 1, always(true))
	dir.emitService(eventstore.TypeDAGRunFailed, run("loop", "run-13", ir.Failed))
	_, passed = clock.nextReport(console)
	assert.Greater(t, passed, eventCheckInterval, "a new outage within ten minutes of the last early report")
}

// What an accepted report sent of a service DAG holds after the server
// restarts: the next report sends no event again, and its hours start at
// the hour of the last one.
func TestServiceMarksSurviveARestart(t *testing.T) {
	t.Parallel()

	history := newServiceHistory(t)
	history.record(testClockStart.Add(-20*time.Minute), 3, always(true))
	dir := newEventDir(t)
	console := newFakeConsole(t)
	services := loopServices(history.dir)
	reporter, clock := startServiceReporter(t, console, dir, services, config.ReportRuns, testClockStart)
	first := (*decodeServices(t, nextReport(t, clock, console)).ServiceDAGs)[0]
	require.Len(t, first.Events, 1)
	require.NotEmpty(t, first.Hours)
	reporter.Stop()

	_, clock = startServiceReporter(t, console, dir, services, config.ReportRuns, clock.now())
	again := (*decodeServices(t, nextReport(t, clock, console)).ServiceDAGs)[0]
	assert.Empty(t, again.Events)
	require.Len(t, again.Hours, 1)
	assert.Equal(t, "2026-10-10T09:00:00Z", again.Hours[0].Start)
}

// A report that cannot read a service DAG's run history sends none of it,
// and the next report sends the hours it missed.
func TestAnUnreadServiceHistorySendsItsHoursLater(t *testing.T) {
	t.Parallel()

	history := newServiceHistory(t)
	history.record(testClockStart.Add(-20*time.Minute), 3, never)
	// A NUL byte makes every open of the path fail on every platform, as
	// an error rather than as a history that does not exist yet.
	unreadable := filepath.Join(t.TempDir(), "history\x00")
	dir := newEventDir(t)
	console := newFakeConsole(t)
	report := func(services *fakeServices, at time.Time) (serviceDAGEntry, time.Time) {
		t.Helper()
		reporter, clock := startServiceReporter(t, console, dir, services, config.ReportRuns, at)
		defer reporter.Stop()
		return (*decodeServices(t, nextReport(t, clock, console)).ServiceDAGs)[0], clock.now()
	}
	_, now := report(loopServices(history.dir), testClockStart)

	unread, now := report(loopServices(unreadable), now.Add(2*time.Hour))
	assert.Nil(t, unread.Outage)
	assert.Empty(t, unread.Hours)

	later, _ := report(loopServices(history.dir), now)
	assert.Equal(t, uint64(3), hourOf(t, later, "2026-10-10T09:00:00Z").Count)
}

// A run that ends before its run history files its sample has the hour it
// started in sent again until the sample is in.
func TestAnEndedRunsHourWaitsForItsSample(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 10, 10, 7, 40, 0, 0, time.UTC)
	end := testClockStart.Add(4 * time.Minute)
	history := newServiceHistory(t)
	history.record(start.Add(-10*time.Minute), 3, never)
	dir := newEventDir(t)
	console := newFakeConsole(t)
	report := func(status ir.Status, at time.Time) (serviceDAGEntry, time.Time) {
		t.Helper()
		services := loopServices(history.dir)
		latest := run("loop", "long", status)
		latest.StartedAt = formatTime(start)
		if !status.IsActive() {
			latest.FinishedAt = formatTime(end)
		}
		services.dags[0].Latest = latest
		reporter, clock := startServiceReporter(t, console, dir, services, config.ReportRuns, at)
		defer reporter.Stop()
		return (*decodeServices(t, nextReport(t, clock, console)).ServiceDAGs)[0], clock.now()
	}
	report(ir.Running, testClockStart)

	ended, now := report(ir.Succeeded, end.Add(time.Minute))
	assert.Equal(t, uint64(3), hourOf(t, ended, "2026-10-10T07:00:00Z").Count, "before the sample is filed")

	history.recordRun(start, end.Sub(start))
	filed, _ := report(ir.Succeeded, now)
	assert.Equal(t, uint64(4), hourOf(t, filed, "2026-10-10T07:00:00Z").Count)
}

// What a report cut for size records of its service DAGs: a DAG cut whole
// keeps what the last accepted report sent of it, and one whose events were
// all cut keeps its last accepted event.
func TestKeptMarksHoldWhatTheReportCut(t *testing.T) {
	t.Parallel()

	before := time.Date(2026, 10, 10, 8, 0, 0, 0, time.UTC)
	after := before.Add(time.Hour)
	accepted := map[string]serviceMark{"cut": {EventAt: before, Hour: before}, "quiet": {EventAt: before, Hour: before}}
	marks := map[string]serviceMark{
		"cut": {EventAt: after, Hour: after}, "quiet": {EventAt: after, Hour: after}, "sent": {EventAt: after, Hour: after},
	}
	entries := []serviceDAGEntry{{Workflow: "quiet"}, {Workflow: "sent", Events: []serviceEvent{{Type: "failed", At: formatTime(after)}}}}

	kept := keptMarks(entries, marks, accepted)

	assert.Equal(t, map[string]serviceMark{
		"cut":   {EventAt: before, Hour: before},
		"quiet": {EventAt: before, Hour: after},
		"sent":  {EventAt: after, Hour: after},
	}, kept)
}

// Service DAGs past the size of a report lose their oldest hours first, then
// their oldest events, then the last DAGs.
func TestFitServiceDAGsDropsTheOldestHoursFirst(t *testing.T) {
	t.Parallel()

	hours := func(n int, start time.Time) []serviceHour {
		out := make([]serviceHour, n)
		for i := range out {
			out[i] = serviceHour{Start: formatTime(start.Add(time.Duration(i) * time.Hour)), Count: 1}
		}
		return out
	}
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	var entries []serviceDAGEntry
	for i := range 200 {
		entries = append(entries, serviceDAGEntry{Workflow: fmt.Sprintf("dag-%03d", i), State: "running",
			Hours:  hours(24, start.Add(time.Duration(i)*time.Minute)),
			Events: []serviceEvent{{Type: "failed", At: formatTime(start)}}})
	}

	fitted := fitServiceDAGs(entries)

	data, err := json.Marshal(fitted)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(data), maxServiceDAGBytes)
	assert.Len(t, fitted, 200, "hours go before any DAG")
	assert.Len(t, fitted[199].Events, 1, "hours go before events")
	assert.Less(t, len(fitted[0].Hours), len(fitted[199].Hours), "the oldest hours go first")
}

// A list far past the size of a report, as from a server that could not
// report for days, is cut to fit without encoding it again for each cut.
// The list is four times what a report carries, so the cuts run into the
// thousands.
func TestFitServiceDAGsCutsALargeList(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	hour := func(h int) serviceHour {
		return serviceHour{Start: formatTime(start.Add(time.Duration(h) * time.Hour)), Count: 100, Failures: 1}
	}
	perDAG := 4 * maxServiceDAGBytes / maxServiceDAGs / encodedLen(hour(0))
	var entries []serviceDAGEntry
	for i := range maxServiceDAGs {
		hours := make([]serviceHour, perDAG)
		for h := range hours {
			hours[h] = hour(h)
		}
		entries = append(entries, serviceDAGEntry{Workflow: fmt.Sprintf("dag-%03d", i), State: "running", Hours: hours})
	}
	require.Greater(t, encodedLen(entries), 3*maxServiceDAGBytes)

	fitted := fitServiceDAGs(entries)

	data, err := json.Marshal(fitted)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(data), maxServiceDAGBytes)
	assert.Len(t, fitted, maxServiceDAGs)
}
