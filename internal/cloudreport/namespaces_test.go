// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With namespaces, reports speak protocol 4: every namespace's runs, oldest
// first whatever their namespace, each naming its namespace, so that one DAG
// name in two namespaces is two workflows.
func TestReportNamespaceRuns(t *testing.T) {
	t.Parallel()

	p := newNamespaceStores(t)
	p.add("weather")
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	p.emit(namespace.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", "run-1", ir.Succeeded))
	p.emit("weather", eventstore.TypeDAGRunRunning, run("etl", "run-2", ir.Running))
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-3", ir.Succeeded))
	p.emit(namespace.DefaultName, eventstore.TypeDAGRunQueued, run("etl", "run-4", ir.Queued))
	p.emit(namespace.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", "run-5", ir.Succeeded))

	report := nextReport(t, clock, console)

	assert.Equal(t, protocolVersion, decodeReport(t, report).Protocol)
	assert.Equal(t, []string{"default/run-1", "weather/run-3", "default/run-5"}, finishedNamespaceRuns(t, report))
	assert.Equal(t, []string{"weather/run-2", "default/run-4"}, activeNamespaceRuns(t, report))
	assert.Contains(t, report.body, `"namespace":{"id":"id-weather","name":"weather","display_name":"Weather"}`)
}

// A release with projects saved each run in progress under project, and
// reads only that key. Runs saved under either key are reported with their
// namespace after a restart.
func TestReportNamespaceRunsSavedAsProject(t *testing.T) {
	t.Parallel()

	p := newNamespaceStores(t)
	p.add("weather")
	console := newFakeConsole(t)
	reporter, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	p.emit("weather", eventstore.TypeDAGRunRunning, run("etl", "run-1", ir.Running))
	nextReport(t, clock, console)
	reporter.Stop()

	saved, err := os.ReadFile(p.server.stateFile)
	require.NoError(t, err)
	require.Contains(t, string(saved), `"namespace":{`)
	require.Contains(t, string(saved), `"project":{"id":"id-weather"`)
	saved = bytes.ReplaceAll(saved, []byte(`"namespace":{`), []byte(`"unknown":{`))
	require.NoError(t, os.WriteFile(p.server.stateFile, saved, 0o600))

	_, clock = p.start(t.Context(), console.credentials, p.feed(), clock.now())
	p.emit(namespace.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", "run-2", ir.Succeeded))
	report := nextReport(t, clock, console)

	assert.Equal(t, []string{"weather/run-1"}, activeNamespaceRuns(t, report))
}

// A namespace whose events cannot be read is left out of reports, and logged
// once, while the other namespaces' runs are reported.
func TestReportNamespaceUnreadable(t *testing.T) {
	t.Parallel()

	p := newNamespaceStores(t)
	p.list = append(p.list, Namespace{ID: "id-broken", Name: "broken", Events: failingReader{}})
	console := newFakeConsole(t)
	var logs bytes.Buffer
	ctx := logger.WithLogger(t.Context(), logger.NewLogger(
		logger.WithFormat("text"),
		logger.WithWriter(&logs),
		logger.WithQuiet(),
	))
	_, clock := p.start(ctx, console.credentials, p.feed(), testClockStart)

	var finished [][]string
	for i := range 3 {
		p.emit(namespace.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", fmt.Sprintf("run-%d", i), ir.Succeeded))
		finished = append(finished, finishedNamespaceRuns(t, nextReport(t, clock, console)))
	}

	assert.Equal(t, [][]string{{"default/run-0"}, {"default/run-1"}, {"default/run-2"}}, finished)
	assert.Equal(t, 1, strings.Count(logs.String(), warnReadNamespace))
	assert.Contains(t, logs.String(), "namespace broken")
}

// A namespace that lost events while the others kept up is reported as a gap
// from where it stood, and the other namespaces' runs are still reported.
func TestReportNamespaceGap(t *testing.T) {
	t.Parallel()

	p := newNamespaceStores(t)
	p.add("weather")
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-0", ir.Succeeded))
	require.Equal(t, []string{"weather/run-0"}, finishedNamespaceRuns(t, nextReport(t, clock, console)))

	// The weather namespace's stores close for longer than events are kept.
	p.closeStores("weather")
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-1", ir.Succeeded))
	for range 3 {
		clock.shift(23 * time.Hour)
		assert.Nil(t, decodeFinished(t, nextReport(t, clock, console)).Gap)
	}
	p.openStores("weather")
	p.emit(namespace.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", "run-2", ir.Succeeded))
	gap := nextReport(t, clock, console)
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-3", ir.Succeeded))
	after := nextReport(t, clock, console)

	assert.Equal(t, &reportGap{Since: "2026-10-10T09:05:00Z"}, decodeFinished(t, gap).Gap)
	assert.Equal(t, []string{"default/run-2"}, finishedNamespaceRuns(t, gap))
	assert.Equal(t, []string{"weather/run-3"}, finishedNamespaceRuns(t, after))
	assert.Nil(t, decodeFinished(t, after).Gap, "a gap is reported once")
}

// A namespace whose stores are closed when reports begin starts at its newest
// event once they open, so the runs that ended before reports began are
// never sent. The events in between are reported as a gap, and its runs in
// progress are listed anew.
func TestReportNamespaceClosedAtStart(t *testing.T) {
	t.Parallel()

	p := newNamespaceStores(t)
	p.add("weather")
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-0", ir.Succeeded))
	p.closeStores("weather")
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	closed := nextReport(t, clock, console)

	p.dirs["weather"].statuses.set(run("etl", "run-1", ir.Running))
	p.openStores("weather")
	opened := nextReport(t, clock, console)

	assert.Nil(t, finishedNamespaceRuns(t, closed))
	assert.Nil(t, finishedNamespaceRuns(t, opened))
	assert.Equal(t, &reportGap{Since: formatTime(testClockStart)}, decodeFinished(t, opened).Gap)
	assert.Equal(t, []string{"weather/run-1"}, activeNamespaceRuns(t, opened))
}

// Namespaces that all lost events while the reporter was away are reported as
// one gap from the earliest of their last acknowledged events.
func TestReportNamespacesGapEarliest(t *testing.T) {
	t.Parallel()

	p := newNamespaceStores(t)
	for _, name := range []string{"billing", "sales", "weather"} {
		p.add(name)
	}
	console := newFakeConsole(t)
	reporter, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	early := run("etl", "run-1", ir.Succeeded)
	early.FinishedAt = "2026-10-10T09:01:00Z"
	p.emit("sales", eventstore.TypeDAGRunSucceeded, early)
	p.emit("billing", eventstore.TypeDAGRunSucceeded, run("etl", "run-2", ir.Succeeded))
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-3", ir.Succeeded))
	nextReport(t, clock, console)
	reporter.Stop()

	_, clock = p.start(t.Context(), console.credentials, p.feed(), testClockStart.Add(72*time.Hour))
	gap := nextReport(t, clock, console)

	assert.Equal(t, &reportGap{Since: "2026-10-10T09:01:00Z"}, decodeFinished(t, gap).Gap)
}

// A server whose last report spoke protocol 2 starts every namespace at its
// newest event, and reports the runs that finished since that report as a
// gap.
func TestReportNamespacesTurnedOn(t *testing.T) {
	t.Parallel()

	p := newNamespaceStores(t)
	p.add("weather")
	// The state that the server's last report of protocol 2 left, after
	// Dagu Console acknowledged an event that occurred at 09:05.
	last := `{"version":2,"server_id":"srv-1","cursor":{},` +
		`"caught_up_at":"2026-10-10T09:05:00Z","last_event_at":"2026-10-10T09:05:00Z"}`
	require.NoError(t, p.server.events().State.Save(t.Context(), []byte(last)))
	p.emit(namespace.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", "run-2", ir.Succeeded))
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-3", ir.Succeeded))
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	gap := nextReport(t, clock, console)
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-4", ir.Succeeded))
	after := nextReport(t, clock, console)

	assert.Equal(t, &reportGap{Since: "2026-10-10T09:05:00Z"}, decodeFinished(t, gap).Gap)
	assert.Nil(t, finishedNamespaceRuns(t, gap))
	assert.Equal(t, []string{"weather/run-4"}, finishedNamespaceRuns(t, after))
}

// Reports follow the namespaces listed: a new namespace is read from its oldest
// event, a namespace no longer listed takes its runs in progress with it, and
// a renamed namespace is named anew.
func TestReportNamespacesFollowList(t *testing.T) {
	t.Parallel()

	p := newNamespaceStores(t)
	p.add("weather")
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	p.emit(namespace.DefaultName, eventstore.TypeDAGRunRunning, run("etl", "run-1", ir.Running))
	p.emit("weather", eventstore.TypeDAGRunRunning, run("etl", "run-2", ir.Running))
	before := nextReport(t, clock, console)

	p.remove("weather")
	p.add("sales")
	p.emit("sales", eventstore.TypeDAGRunSucceeded, run("etl", "run-3", ir.Succeeded))
	p.rename(namespace.DefaultName, "Main")
	after := nextReport(t, clock, console)

	assert.Equal(t, []string{"default/run-1", "weather/run-2"}, activeNamespaceRuns(t, before))
	assert.Equal(t, []string{"sales/run-3"}, finishedNamespaceRuns(t, after))
	runs := decodeActive(t, after).runs(t)
	require.Len(t, runs, 1)
	assert.Equal(t, reportedNamespace{ID: "id-default", Name: namespace.DefaultName, DisplayName: "Main"}, runs[0].Namespace)
}

// A backlog across namespaces drains oldest first and sends each run once,
// whether or not more of its namespace's events wait after a report.
func TestReportNamespacesBacklog(t *testing.T) {
	t.Parallel()

	p := newNamespaceStores(t)
	p.add("weather")
	console := newFakeConsole(t)
	feed := p.feed()
	feed.maxRuns = 3
	_, clock := p.start(t.Context(), console.credentials, feed, testClockStart)
	for i, name := range []string{namespace.DefaultName, "weather", namespace.DefaultName, namespace.DefaultName, namespace.DefaultName} {
		p.emit(name, eventstore.TypeDAGRunSucceeded, run("etl", fmt.Sprintf("run-%d", i), ir.Succeeded))
	}

	var batches [][]string
	for range 3 {
		batches = append(batches, finishedNamespaceRuns(t, nextReport(t, clock, console)))
	}

	assert.Equal(t, [][]string{
		{"default/run-0", "weather/run-1", "default/run-2"},
		{"default/run-3", "default/run-4"},
		nil,
	}, batches)
}

// The cursor of any number of namespaces fits what Dagu Console keeps, and
// changes with any namespace's position.
func TestNamespacesCursorSize(t *testing.T) {
	t.Parallel()

	state := eventState{Version: namespacesStateVersion, Namespaces: make(map[string]stream)}
	for i := range 1000 {
		state.Namespaces[fmt.Sprintf("namespace-%04d", i)] = stream{position: position{
			Cursor: eventstore.DAGRunCursor{
				LastInboxFile:    strings.Repeat("i", 100),
				CommittedOffsets: map[string]int64{strings.Repeat("c", 100): int64(i)},
			},
			Acked: slices.Repeat([]string{strings.Repeat("e", 36)}, 10),
		}}
	}
	token := state.token()

	moved := state
	moved.Namespaces = maps.Clone(state.Namespaces)
	moved.Namespaces["namespace-0999"] = stream{}

	assert.LessOrEqual(t, len(token), 4096)
	assert.NotEqual(t, token, moved.token())
}

// A Dagu Console that does not speak protocol 4 refuses each report. The
// reporter keeps its schedule and its place in the events, logs the refusal
// once, and monitoring says why until a report is accepted.
func TestReportNamespacesRefused(t *testing.T) {
	t.Parallel()

	refused := consoleResponse{status: http.StatusBadRequest, body: `{"error":"bad_request","message":"unsupported report protocol 4"}`}
	console := newFakeConsole(t, refused, refused, refused)
	var logs bytes.Buffer
	ctx := logger.WithLogger(t.Context(), logger.NewLogger(
		logger.WithFormat("text"),
		logger.WithWriter(&logs),
		logger.WithQuiet(),
	))
	p := newNamespaceStores(t)
	reporter, clock := p.start(ctx, console.credentials, p.feed(), testClockStart)
	// A failed run calls for an early report.
	p.emit(namespace.DefaultName, eventstore.TypeDAGRunFailed, run("etl", "run-1", ir.Failed))

	var waits []time.Duration
	for range 3 {
		report, waited := clock.nextReport(console)
		assert.Equal(t, protocolVersion, decodeReport(t, report).Protocol)
		waits = append(waits, waited)
	}
	refusedStatus, err := reporter.monitoring.Status(ctx)
	require.NoError(t, err)
	refusedAt := clock.now()
	accepted, waited := clock.nextReport(console)
	acceptedStatus, err := reporter.monitoring.Status(ctx)
	require.NoError(t, err)

	assert.Equal(t, []time.Duration{time.Minute, time.Minute}, waits[1:], "a refused report is not retried sooner")
	assert.Equal(t, time.Minute, waited)
	assert.Equal(t, "unsupported report protocol 4 (HTTP 400)", refusedStatus.LastRefusal)
	assert.Equal(t, refusedAt, refusedStatus.LastRefusalAt)
	assert.Equal(t, []string{"default/run-1"}, finishedNamespaceRuns(t, accepted))
	assert.Empty(t, acceptedStatus.LastRefusal)
	assert.True(t, acceptedStatus.LastRefusalAt.IsZero())
	assert.Equal(t, 1, strings.Count(logs.String(), "Dagu Console rejected the server report"))
	assert.Contains(t, logs.String(), "protocol=4")
}

// namespaceStores are namespaces, each with an event store and run history, and
// the server's data directory, which holds the reports' state and the
// default namespace's events.
type namespaceStores struct {
	t      *testing.T
	server *eventDir
	// dirs holds each namespace's data directory by its name.
	dirs map[string]*eventDir
	// recorded counts the events stored in any namespace.
	recorded int

	mu   sync.Mutex
	list []Namespace
}

func newNamespaceStores(t *testing.T) *namespaceStores {
	t.Helper()
	server := newEventDir(t)
	p := &namespaceStores{t: t, server: server, dirs: map[string]*eventDir{namespace.DefaultName: server}}
	p.list = []Namespace{testNamespace(namespace.DefaultName, server)}
	return p
}

// testNamespace is the namespace called name whose events and runs dir holds.
func testNamespace(name string, dir *eventDir) Namespace {
	return Namespace{
		ID:          "id-" + name,
		Name:        name,
		DisplayName: strings.ToUpper(name[:1]) + name[1:],
		Events:      dir.store,
		Statuses:    dir.statuses,
		Runs:        dir.runs,
	}
}

// inDefault is the default namespace as reports name it when testNamespace
// lists it.
var inDefault = reportedNamespace{ID: "id-default", Name: namespace.DefaultName, DisplayName: "Default"}

// add lists a new namespace called name.
func (p *namespaceStores) add(name string) {
	p.t.Helper()
	dir := newEventDir(p.t)
	p.dirs[name] = dir
	p.update(func(list []Namespace) []Namespace { return append(list, testNamespace(name, dir)) })
}

// remove stops listing the namespace called name.
func (p *namespaceStores) remove(name string) {
	p.update(func(list []Namespace) []Namespace {
		return slices.DeleteFunc(list, func(ns Namespace) bool { return ns.Name == name })
	})
}

// rename gives the namespace called name displayName.
func (p *namespaceStores) rename(name, displayName string) {
	p.change(name, func(ns *Namespace) { ns.DisplayName = displayName })
}

// closeStores lists the namespace called name without its stores, as while
// they are closed.
func (p *namespaceStores) closeStores(name string) {
	p.change(name, func(ns *Namespace) { ns.Events, ns.Statuses = nil, nil })
}

// serve gives the namespace called name the service DAGs that services read.
func (p *namespaceStores) serve(name string, services ServiceDAGs) {
	p.change(name, func(ns *Namespace) { ns.Services = services })
}

// openStores lists the namespace called name with its stores again.
func (p *namespaceStores) openStores(name string) {
	dir := p.dirs[name]
	p.change(name, func(ns *Namespace) { ns.Events, ns.Statuses = dir.store, dir.statuses })
}

func (p *namespaceStores) change(name string, fn func(*Namespace)) {
	p.update(func(list []Namespace) []Namespace {
		i := slices.IndexFunc(list, func(ns Namespace) bool { return ns.Name == name })
		fn(&list[i])
		return list
	})
}

func (p *namespaceStores) update(fn func([]Namespace) []Namespace) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.list = fn(slices.Clone(p.list))
}

func (p *namespaceStores) namespaces() ([]Namespace, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.list), true
}

// emit stores the event of a status change in the namespace called name,
// recorded after the events stored before it in any namespace.
func (p *namespaceStores) emit(name string, eventType eventstore.EventType, status *ir.DAGRunStatus) {
	p.t.Helper()
	dir := p.dirs[name]
	dir.recorded = p.recorded
	dir.emit(eventType, status)
	p.recorded = dir.recorded
}

// emitService stores the event of a status change of a service DAG's run in
// the namespace called name, as emit stores it.
func (p *namespaceStores) emitService(name string, eventType eventstore.EventType, status *ir.DAGRunStatus) {
	p.t.Helper()
	dir := p.dirs[name]
	dir.recorded = p.recorded
	dir.emitService(eventType, status)
	p.recorded = dir.recorded
}

// feed is a feed of the namespaces' events.
func (p *namespaceStores) feed() *eventFeed {
	return newEventFeed(p.server.events(), p.namespaces)
}

// start starts a reporter of feed at the runs level with p's namespaces, and
// returns it and its clock once it waits.
func (p *namespaceStores) start(
	ctx context.Context,
	credentials func() (license.CloudCredentials, bool),
	feed *eventFeed,
	start time.Time,
) (*Reporter, *fakeClock) {
	p.t.Helper()
	r := newReporter(credentials, nil, fixedLevel(config.ReportRuns))
	r.events, r.namespaces = feed, p.namespaces
	clock := startReporterAt(ctx, p.t, r, noJitter, start)
	clock.wait()
	return r, clock
}

// finishedNamespaceRuns returns the finished runs in report as their
// namespace's name and run ID, or nil when it has none.
func finishedNamespaceRuns(t *testing.T, report receivedReport) []string {
	t.Helper()
	finished := decodeFinished(t, report).Finished
	if finished == nil {
		return nil
	}
	var runs []finishedRun
	require.NoError(t, json.Unmarshal(finished, &runs))
	var names []string
	for _, run := range runs {
		names = append(names, run.Namespace.Name+"/"+run.DAGRunID)
	}
	return names
}

// activeNamespaceRuns returns the runs in progress in report as their
// namespace's name and run ID.
func activeNamespaceRuns(t *testing.T, report receivedReport) []string {
	t.Helper()
	names := []string{}
	for _, run := range decodeActive(t, report).runs(t) {
		names = append(names, run.Namespace.Name+"/"+run.DAGRunID)
	}
	return names
}
