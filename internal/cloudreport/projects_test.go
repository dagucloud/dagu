// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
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
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With projects, reports speak protocol 3: every project's runs, oldest
// first whatever their project, each naming its project, so that one DAG
// name in two projects is two workflows.
func TestReportProjectRuns(t *testing.T) {
	t.Parallel()

	p := newProjectStores(t)
	p.add("weather")
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	p.emit(project.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", "run-1", ir.Succeeded))
	p.emit("weather", eventstore.TypeDAGRunRunning, run("etl", "run-2", ir.Running))
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-3", ir.Succeeded))
	p.emit(project.DefaultName, eventstore.TypeDAGRunQueued, run("etl", "run-4", ir.Queued))
	p.emit(project.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", "run-5", ir.Succeeded))

	report := nextReport(t, clock, console)

	assert.Equal(t, protocolVersion, decodeReport(t, report).Protocol)
	assert.Equal(t, []string{"default/run-1", "weather/run-3", "default/run-5"}, finishedProjectRuns(t, report))
	assert.Equal(t, []string{"weather/run-2", "default/run-4"}, activeProjectRuns(t, report))
	assert.Contains(t, report.body, `"project":{"id":"id-weather","name":"weather","display_name":"Weather"}`)
}

// A project whose events cannot be read is left out of reports, and logged
// once, while the other projects' runs are reported.
func TestReportProjectUnreadable(t *testing.T) {
	t.Parallel()

	p := newProjectStores(t)
	p.list = append(p.list, Project{ID: "id-broken", Name: "broken", Events: failingReader{}})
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
		p.emit(project.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", fmt.Sprintf("run-%d", i), ir.Succeeded))
		finished = append(finished, finishedProjectRuns(t, nextReport(t, clock, console)))
	}

	assert.Equal(t, [][]string{{"default/run-0"}, {"default/run-1"}, {"default/run-2"}}, finished)
	assert.Equal(t, 1, strings.Count(logs.String(), warnReadProject))
	assert.Contains(t, logs.String(), "project broken")
}

// A project that lost events while the others kept up is reported as a gap
// from where it stood, and the other projects' runs are still reported.
func TestReportProjectGap(t *testing.T) {
	t.Parallel()

	p := newProjectStores(t)
	p.add("weather")
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-0", ir.Succeeded))
	require.Equal(t, []string{"weather/run-0"}, finishedProjectRuns(t, nextReport(t, clock, console)))

	// The weather project's stores close for longer than events are kept.
	p.closeStores("weather")
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-1", ir.Succeeded))
	for range 3 {
		clock.shift(23 * time.Hour)
		assert.Nil(t, decodeFinished(t, nextReport(t, clock, console)).Gap)
	}
	p.openStores("weather")
	p.emit(project.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", "run-2", ir.Succeeded))
	gap := nextReport(t, clock, console)
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-3", ir.Succeeded))
	after := nextReport(t, clock, console)

	assert.Equal(t, &reportGap{Since: "2026-10-10T09:05:00Z"}, decodeFinished(t, gap).Gap)
	assert.Equal(t, []string{"default/run-2"}, finishedProjectRuns(t, gap))
	assert.Equal(t, []string{"weather/run-3"}, finishedProjectRuns(t, after))
	assert.Nil(t, decodeFinished(t, after).Gap, "a gap is reported once")
}

// A project whose stores are closed when reports begin starts at its newest
// event once they open, so the runs that ended before reports began are
// never sent. The events in between are reported as a gap, and its runs in
// progress are listed anew.
func TestReportProjectClosedAtStart(t *testing.T) {
	t.Parallel()

	p := newProjectStores(t)
	p.add("weather")
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-0", ir.Succeeded))
	p.closeStores("weather")
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	closed := nextReport(t, clock, console)

	p.dirs["weather"].statuses.set(run("etl", "run-1", ir.Running))
	p.openStores("weather")
	opened := nextReport(t, clock, console)

	assert.Nil(t, finishedProjectRuns(t, closed))
	assert.Nil(t, finishedProjectRuns(t, opened))
	assert.Equal(t, &reportGap{Since: formatTime(testClockStart)}, decodeFinished(t, opened).Gap)
	assert.Equal(t, []string{"weather/run-1"}, activeProjectRuns(t, opened))
}

// Projects that all lost events while the reporter was away are reported as
// one gap from the earliest of their last acknowledged events.
func TestReportProjectsGapEarliest(t *testing.T) {
	t.Parallel()

	p := newProjectStores(t)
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

// A server whose last report spoke protocol 2 starts every project at its
// newest event, and reports the runs that finished since that report as a
// gap.
func TestReportProjectsTurnedOn(t *testing.T) {
	t.Parallel()

	p := newProjectStores(t)
	p.add("weather")
	// The state that the server's last report of protocol 2 left, after
	// Dagu Console acknowledged an event that occurred at 09:05.
	last := `{"version":2,"server_id":"srv-1","cursor":{},` +
		`"caught_up_at":"2026-10-10T09:05:00Z","last_event_at":"2026-10-10T09:05:00Z"}`
	require.NoError(t, p.server.events().State.Save(t.Context(), []byte(last)))
	p.emit(project.DefaultName, eventstore.TypeDAGRunSucceeded, run("etl", "run-2", ir.Succeeded))
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-3", ir.Succeeded))
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	gap := nextReport(t, clock, console)
	p.emit("weather", eventstore.TypeDAGRunSucceeded, run("etl", "run-4", ir.Succeeded))
	after := nextReport(t, clock, console)

	assert.Equal(t, &reportGap{Since: "2026-10-10T09:05:00Z"}, decodeFinished(t, gap).Gap)
	assert.Nil(t, finishedProjectRuns(t, gap))
	assert.Equal(t, []string{"weather/run-4"}, finishedProjectRuns(t, after))
}

// Reports follow the projects listed: a new project is read from its oldest
// event, a project no longer listed takes its runs in progress with it, and
// a renamed project is named anew.
func TestReportProjectsFollowList(t *testing.T) {
	t.Parallel()

	p := newProjectStores(t)
	p.add("weather")
	console := newFakeConsole(t)
	_, clock := p.start(t.Context(), console.credentials, p.feed(), testClockStart)
	p.emit(project.DefaultName, eventstore.TypeDAGRunRunning, run("etl", "run-1", ir.Running))
	p.emit("weather", eventstore.TypeDAGRunRunning, run("etl", "run-2", ir.Running))
	before := nextReport(t, clock, console)

	p.remove("weather")
	p.add("sales")
	p.emit("sales", eventstore.TypeDAGRunSucceeded, run("etl", "run-3", ir.Succeeded))
	p.rename(project.DefaultName, "Main")
	after := nextReport(t, clock, console)

	assert.Equal(t, []string{"default/run-1", "weather/run-2"}, activeProjectRuns(t, before))
	assert.Equal(t, []string{"sales/run-3"}, finishedProjectRuns(t, after))
	runs := decodeActive(t, after).runs(t)
	require.Len(t, runs, 1)
	assert.Equal(t, reportedProject{ID: "id-default", Name: project.DefaultName, DisplayName: "Main"}, runs[0].Project)
}

// A backlog across projects drains oldest first and sends each run once,
// whether or not more of its project's events wait after a report.
func TestReportProjectsBacklog(t *testing.T) {
	t.Parallel()

	p := newProjectStores(t)
	p.add("weather")
	console := newFakeConsole(t)
	feed := p.feed()
	feed.maxRuns = 3
	_, clock := p.start(t.Context(), console.credentials, feed, testClockStart)
	for i, name := range []string{project.DefaultName, "weather", project.DefaultName, project.DefaultName, project.DefaultName} {
		p.emit(name, eventstore.TypeDAGRunSucceeded, run("etl", fmt.Sprintf("run-%d", i), ir.Succeeded))
	}

	var batches [][]string
	for range 3 {
		batches = append(batches, finishedProjectRuns(t, nextReport(t, clock, console)))
	}

	assert.Equal(t, [][]string{
		{"default/run-0", "weather/run-1", "default/run-2"},
		{"default/run-3", "default/run-4"},
		nil,
	}, batches)
}

// The cursor of any number of projects fits what Dagu Console keeps, and
// changes with any project's position.
func TestProjectsCursorSize(t *testing.T) {
	t.Parallel()

	state := eventState{Version: projectsStateVersion, Projects: make(map[string]stream)}
	for i := range 1000 {
		state.Projects[fmt.Sprintf("project-%04d", i)] = stream{position: position{
			Cursor: eventstore.DAGRunCursor{
				LastInboxFile:    strings.Repeat("i", 100),
				CommittedOffsets: map[string]int64{strings.Repeat("c", 100): int64(i)},
			},
			Acked: slices.Repeat([]string{strings.Repeat("e", 36)}, 10),
		}}
	}
	token := state.token()

	moved := state
	moved.Projects = maps.Clone(state.Projects)
	moved.Projects["project-0999"] = stream{}

	assert.LessOrEqual(t, len(token), 4096)
	assert.NotEqual(t, token, moved.token())
}

// A Dagu Console that does not speak protocol 3 refuses each report. The
// reporter keeps its schedule and its place in the events, logs the refusal
// once, and monitoring says why until a report is accepted.
func TestReportProjectsRefused(t *testing.T) {
	t.Parallel()

	refused := consoleResponse{status: http.StatusBadRequest, body: `{"error":"bad_request","message":"unsupported report protocol 3"}`}
	console := newFakeConsole(t, refused, refused, refused)
	var logs bytes.Buffer
	ctx := logger.WithLogger(t.Context(), logger.NewLogger(
		logger.WithFormat("text"),
		logger.WithWriter(&logs),
		logger.WithQuiet(),
	))
	p := newProjectStores(t)
	reporter, clock := p.start(ctx, console.credentials, p.feed(), testClockStart)
	// A failed run calls for an early report.
	p.emit(project.DefaultName, eventstore.TypeDAGRunFailed, run("etl", "run-1", ir.Failed))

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
	assert.Equal(t, "unsupported report protocol 3 (HTTP 400)", refusedStatus.LastRefusal)
	assert.Equal(t, refusedAt, refusedStatus.LastRefusalAt)
	assert.Equal(t, []string{"default/run-1"}, finishedProjectRuns(t, accepted))
	assert.Empty(t, acceptedStatus.LastRefusal)
	assert.True(t, acceptedStatus.LastRefusalAt.IsZero())
	assert.Equal(t, 1, strings.Count(logs.String(), "Dagu Console rejected the server report"))
	assert.Contains(t, logs.String(), "protocol=3")
}

// projectStores are projects, each with an event store and run history, and
// the server's data directory, which holds the reports' state and the
// default project's events.
type projectStores struct {
	t      *testing.T
	server *eventDir
	// dirs holds each project's data directory by its name.
	dirs map[string]*eventDir
	// recorded counts the events stored in any project.
	recorded int

	mu   sync.Mutex
	list []Project
}

func newProjectStores(t *testing.T) *projectStores {
	t.Helper()
	server := newEventDir(t)
	p := &projectStores{t: t, server: server, dirs: map[string]*eventDir{project.DefaultName: server}}
	p.list = []Project{testProject(project.DefaultName, server)}
	return p
}

// testProject is the project called name whose events and runs dir holds.
func testProject(name string, dir *eventDir) Project {
	return Project{
		ID:          "id-" + name,
		Name:        name,
		DisplayName: strings.ToUpper(name[:1]) + name[1:],
		Events:      dir.store,
		Statuses:    dir.statuses,
		Runs:        dir.runs,
	}
}

// inDefault is the default project as reports name it when testProject
// lists it.
var inDefault = reportedProject{ID: "id-default", Name: project.DefaultName, DisplayName: "Default"}

// add lists a new project called name.
func (p *projectStores) add(name string) {
	p.t.Helper()
	dir := newEventDir(p.t)
	p.dirs[name] = dir
	p.update(func(list []Project) []Project { return append(list, testProject(name, dir)) })
}

// remove stops listing the project called name.
func (p *projectStores) remove(name string) {
	p.update(func(list []Project) []Project {
		return slices.DeleteFunc(list, func(proj Project) bool { return proj.Name == name })
	})
}

// rename gives the project called name displayName.
func (p *projectStores) rename(name, displayName string) {
	p.change(name, func(proj *Project) { proj.DisplayName = displayName })
}

// closeStores lists the project called name without its stores, as while
// they are closed.
func (p *projectStores) closeStores(name string) {
	p.change(name, func(proj *Project) { proj.Events, proj.Statuses = nil, nil })
}

// openStores lists the project called name with its stores again.
func (p *projectStores) openStores(name string) {
	dir := p.dirs[name]
	p.change(name, func(proj *Project) { proj.Events, proj.Statuses = dir.store, dir.statuses })
}

func (p *projectStores) change(name string, fn func(*Project)) {
	p.update(func(list []Project) []Project {
		i := slices.IndexFunc(list, func(proj Project) bool { return proj.Name == name })
		fn(&list[i])
		return list
	})
}

func (p *projectStores) update(fn func([]Project) []Project) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.list = fn(slices.Clone(p.list))
}

func (p *projectStores) projects() ([]Project, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.list), true
}

// emit stores the event of a status change in the project called name,
// recorded after the events stored before it in any project.
func (p *projectStores) emit(name string, eventType eventstore.EventType, status *ir.DAGRunStatus) {
	p.t.Helper()
	dir := p.dirs[name]
	dir.recorded = p.recorded
	dir.emit(eventType, status)
	p.recorded = dir.recorded
}

// feed is a feed of the projects' events.
func (p *projectStores) feed() *eventFeed {
	return newEventFeed(p.server.events(), p.projects)
}

// start starts a reporter of feed at the runs level with p's projects, and
// returns it and its clock once it waits.
func (p *projectStores) start(
	ctx context.Context,
	credentials func() (license.CloudCredentials, bool),
	feed *eventFeed,
	start time.Time,
) (*Reporter, *fakeClock) {
	p.t.Helper()
	r := newReporter(credentials, nil, fixedLevel(config.ReportRuns))
	r.events, r.projects = feed, p.projects
	clock := startReporterAt(ctx, p.t, r, noJitter, start)
	clock.wait()
	return r, clock
}

// finishedProjectRuns returns the finished runs in report as their
// project's name and run ID, or nil when it has none.
func finishedProjectRuns(t *testing.T, report receivedReport) []string {
	t.Helper()
	finished := decodeFinished(t, report).Finished
	if finished == nil {
		return nil
	}
	var runs []finishedRun
	require.NoError(t, json.Unmarshal(finished, &runs))
	var names []string
	for _, run := range runs {
		names = append(names, run.Project.Name+"/"+run.DAGRunID)
	}
	return names
}

// activeProjectRuns returns the runs in progress in report as their
// project's name and run ID.
func activeProjectRuns(t *testing.T, report receivedReport) []string {
	t.Helper()
	names := []string{}
	for _, run := range decodeActive(t, report).runs(t) {
		names = append(names, run.Project.Name+"/"+run.DAGRunID)
	}
	return names
}
