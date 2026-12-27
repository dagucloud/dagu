// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const (
	// eventCheckInterval is how often the event store is checked for events
	// that call for an early report.
	eventCheckInterval = 5 * time.Second
	maxFinishedRuns    = 500
	// maxFinishedBytes bounds the encoded finished runs of one report. With
	// at most maxActiveRuns runs in progress, about 250 KiB, and their steps,
	// at most maxActiveStepsBytes, the report stays under the 2 MiB that
	// Dagu Console accepts.
	maxFinishedBytes = 512 << 10
	maxFailedSteps   = 50
	// maxStepNameBytes is the longest step name Dagu Console keeps.
	maxStepNameBytes = 512
	// maxRunErrors and maxErrorBytes bound the errors a finished run carries
	// at the errors level, as Dagu Console keeps them.
	maxRunErrors  = 5
	maxErrorBytes = 2048
	// maxNameBytes and maxIDBytes are the longest DAG name and run or
	// attempt ID Dagu Console keeps; reports leave out a run with a longer
	// one. With them, its steps, and its model usage, a finished run
	// encodes to about 85 KiB at most, and about 320 KiB even if JSON
	// escapes every byte: always inside a batch.
	maxNameBytes = 512
	maxIDBytes   = 256
	// maxRunModels and maxStepModels are the most models a finished run
	// and each of its steps report the usage of. maxProviderBytes and
	// maxModelBytes are the longest provider and model Dagu Console keeps;
	// reports leave out the usage of a longer one.
	maxRunModels     = 20
	maxStepModels    = eventstore.MaxSnapshotStepModels
	maxProviderBytes = 64
	maxModelBytes    = 256
	// caughtUpSaveInterval is how often an idle reporter records that it has
	// seen every event, so that a restart does not take idleness for a gap.
	caughtUpSaveInterval = time.Hour
	eventStateVersion    = 2
	// namespacesStateVersion is the version of the state while namespaces are
	// on, which holds where each namespace's events stand.
	namespacesStateVersion = 3
)

const (
	warnRead            = "Failed to read DAG-run events; reports to Dagu Console carry health only"
	warnReadNamespace   = "Failed to read a namespace's DAG-run events; reports to Dagu Console leave its new runs out until reading succeeds"
	warnSave            = "Failed to save which DAG-run events Dagu Console has acknowledged"
	warnStateUnreadable = "Unreadable Dagu Console report state; reporting DAG-run events from the newest one"
	warnLease           = "Failed to take the lease to report DAG-run events to Dagu Console"
	warnLeaseLost       = "Lost the lease to report DAG-run events to Dagu Console"
	warnActive          = "Failed to list the DAG runs in progress; reports to Dagu Console leave them out until listing succeeds"
	warnMarkStale       = "Failed to record that DAG-run events stopped being reported to Dagu Console"
	warnClearStale      = "Failed to clear the record that DAG-run events stopped being reported to Dagu Console"
	warnServices        = "Failed to read the service DAGs; reports to Dagu Console leave them out until reading succeeds"
	// warnRunKeyOnServer names the setting, never the value.
	warnRunKeyOnServer = "cloud.run_key (DAGU_CLOUD_RUN_KEY) is set, but this server reports its DAG runs to Dagu Console, so the runs report through it; a run key is for machines without a Dagu server"
)

// Events configures the DAG runs that reports carry: the runs that finish,
// read from the event store, and the runs in progress.
type Events struct {
	// Reader is the event store. A nil Reader leaves runs out of reports.
	// While namespaces are on, reports read each namespace's own events,
	// runs, and service DAGs in place of Reader, Statuses, Runs, and
	// Services.
	Reader eventstore.DAGRunReader
	// RetentionDays is how many days the event store keeps events; 0 keeps
	// them forever.
	RetentionDays int
	// State persists which events Dagu Console has acknowledged.
	State StateStore
	// Stale persists, without the lease, that the position in State predates
	// a period below runs, so that the next process to take the lease
	// discards it. It must be set when Reader is.
	Stale StateStore
	// Lease lets one process at a time report the events of a shared data
	// directory.
	Lease Lease
	// Statuses lists the runs in progress when they are not known from the
	// events: when the reporter starts without a saved list of them, and
	// after events were lost. It must be set when Reader is.
	Statuses RunStatuses
	// Runs reads the steps of the runs in progress. A nil Runs sends them
	// without steps.
	Runs RunFinder
	// Services reads the service DAGs, which reports list as services and
	// whose runs they never carry. A nil Services lists none.
	Services ServiceDAGs
	// RunKeySet says the configuration sets a run key. Taking the lease then
	// warns that the key goes unused, since the data directory's runs report
	// through this process.
	RunKeySet bool
}

// StateStore persists encoded reporter state.
type StateStore interface {
	Load(ctx context.Context) (data []byte, found bool, err error)
	Save(ctx context.Context, data []byte) error
}

// Lease is a lock shared by processes. TryLock fails with
// dirlock.ErrLockConflict while another process holds it, and Heartbeat fails
// once the lease is lost.
type Lease interface {
	TryLock() error
	Heartbeat(ctx context.Context) error
	Unlock() error
}

type eventTraits struct {
	// finished events end a DAG-run attempt.
	finished bool
	// urgent events are reported early.
	urgent bool
}

// reportedEventTypes lists the event types that change what reports carry.
var reportedEventTypes = map[eventstore.EventType]eventTraits{
	eventstore.TypeDAGRunQueued:             {},
	eventstore.TypeDAGRunRunning:            {},
	eventstore.TypeDAGRunWaiting:            {},
	eventstore.TypeDAGRunSucceeded:          {finished: true},
	eventstore.TypeDAGRunPartiallySucceeded: {finished: true},
	eventstore.TypeDAGRunFailed:             {finished: true, urgent: true},
	eventstore.TypeDAGRunAborted:            {finished: true, urgent: true},
	eventstore.TypeDAGRunRejected:           {finished: true, urgent: true},
}

// finishedRun is a top-level DAG-run attempt that ended, as a report carries
// it.
type finishedRun struct {
	// Namespace is zero while namespaces are off.
	Namespace   reportedNamespace `json:"namespace,omitzero"`
	Workflow    string            `json:"workflow"`
	DAGRunID    string            `json:"dag_run_id"`
	AttemptID   string            `json:"attempt_id"`
	Status      string            `json:"status"`
	TriggerType string            `json:"trigger_type"`
	QueuedAt    reportTime        `json:"queued_at"`
	StartedAt   reportTime        `json:"started_at"`
	FinishedAt  string            `json:"finished_at"`
	FailedSteps []string          `json:"failed_steps"`
	// Errors say why the run failed; reports carry them only at the errors
	// level.
	Errors []stepError `json:"errors,omitempty"`
	// ModelUsage is what the run used on models, by model.
	ModelUsage []reportedModelUsage `json:"model_usage,omitempty"`
	reportedSteps
}

// reportedModelUsage is what a run's calls to one model used. InputTokens
// counts the cached and the cache-write tokens; OutputTokens counts the
// reasoning tokens.
type reportedModelUsage struct {
	Provider          string `json:"provider"`
	Model             string `json:"model"`
	Calls             int64  `json:"calls"`
	InputTokens       int64  `json:"input_tokens,omitempty"`
	CachedInputTokens int64  `json:"cached_input_tokens,omitempty"`
	CacheWriteTokens  int64  `json:"cache_write_tokens,omitempty"`
	OutputTokens      int64  `json:"output_tokens,omitempty"`
	ReasoningTokens   int64  `json:"reasoning_tokens,omitempty"`
}

// stepError is why a run failed: a failed step's error, or the run's own
// when Step is empty.
type stepError struct {
	Step    string `json:"step"`
	Message string `json:"message"`
}

// reportGap tells Dagu Console that events after Since were lost.
type reportGap struct {
	Since string `json:"since"`
}

// reportedEvent is what an event changes in reports.
type reportedEvent struct {
	change runChange
	// finished is set for an event that ends an attempt.
	finished *finishedRun
	urgent   bool
	// service is set for the end of a run of a service DAG, which reports
	// never carry: it only takes the run out of the runs in progress.
	service bool
}

// newReportedEvent describes event, of a run of namespace, for Dagu Console.
// It reports false for an event that reports leave out: an unreported type,
// a sub-DAG run, an event without a valid status snapshot, one with a name
// or ID longer than Dagu Console keeps, or one of a service DAG's run other
// than its end.
func newReportedEvent(event *eventstore.Event, namespace reportedNamespace) (reportedEvent, bool) {
	traits, ok := reportedEventTypes[event.Type]
	if !ok {
		return reportedEvent{}, false
	}
	snapshot, err := eventstore.DAGRunSnapshotFromEvent(event)
	if err != nil {
		return reportedEvent{}, false
	}
	status := snapshot.DAGRunStatus()
	if !reportable(status) {
		return reportedEvent{}, false
	}

	run := newActiveRun(status)
	run.Namespace = namespace
	if eventstore.IsServiceDAGEvent(event) {
		// A run of a DAG that became a service while it ran may be in
		// progress, so its end still takes it out.
		if !traits.finished {
			return reportedEvent{}, false
		}
		return reportedEvent{change: runChange{run: run, ended: true}, service: true}, true
	}
	reported := reportedEvent{change: runChange{run: run, ended: traits.finished}, urgent: traits.urgent}
	if traits.finished {
		finished := newFinishedRun(status, snapshot.ModelUsage, event.OccurredAt)
		finished.Namespace = namespace
		reported.finished = &finished
	}
	return reported, true
}

// newFinishedRun is the run that status ended, as a report carries it, with
// its errors when it failed and its model usage. A status without a finish
// time takes occurredAt.
func newFinishedRun(status *ir.DAGRunStatus, usage []ir.ModelUsage, occurredAt time.Time) finishedRun {
	run := newActiveRun(status)
	finishedAt := snapshotTime(status.FinishedAt)
	if finishedAt == "" {
		finishedAt = formatTime(occurredAt)
	}
	finished := finishedRun{
		Workflow:    run.Workflow,
		DAGRunID:    run.DAGRunID,
		AttemptID:   run.AttemptID,
		Status:      run.Status,
		TriggerType: run.TriggerType,
		QueuedAt:    run.QueuedAt,
		StartedAt:   run.StartedAt,
		FinishedAt:  finishedAt,
		FailedSteps: failedSteps(status),
		ModelUsage:  reportedUsage(usage, maxRunModels),
	}
	finished.reportedSteps = runSteps(status, true)
	if runFailed(status.Status) {
		finished.Errors = runErrors(status)
	}
	return finished
}

// reportedUsage is usage as a report carries it: the limit models that used
// the most tokens among those with a provider and a model that Dagu Console
// keeps, most first.
func reportedUsage(usage []ir.ModelUsage, limit int) []reportedModelUsage {
	var reported []reportedModelUsage
	for _, u := range slices.SortedStableFunc(slices.Values(usage), ir.MoreTokensFirst) {
		if len(reported) == limit {
			break
		}
		if len(u.Provider) > maxProviderBytes || len(u.Model) > maxModelBytes {
			continue
		}
		reported = append(reported, reportedModelUsage{
			Provider: u.Provider, Model: u.Model, Calls: u.Calls,
			InputTokens: u.InputTokens, CachedInputTokens: u.CachedInputTokens, CacheWriteTokens: u.CacheWriteTokens,
			OutputTokens: u.OutputTokens, ReasoningTokens: u.ReasoningTokens,
		})
	}
	return reported
}

// failedSteps names the failed steps of status, handlers included.
func failedSteps(status *ir.DAGRunStatus) []string {
	names := []string{}
	for _, node := range status.NodesInRunOrder() {
		if node.Status != ir.NodeFailed || node.Step.Name == "" {
			continue
		}
		names = append(names, truncateBytes(node.Step.Name, maxStepNameBytes))
		if len(names) == maxFailedSteps {
			break
		}
	}
	return names
}

// runFailed reports whether a run ended without succeeding: failed,
// aborted, or rejected. A run that partly succeeded did not fail.
func runFailed(status ir.Status) bool {
	return status == ir.Failed || status == ir.Aborted || status == ir.Rejected
}

// runErrors returns why status failed: the errors of its failed steps,
// handlers included, in run order, else the run's own, at most maxRunErrors
// of them. Each is without terminal escapes and cut to its last
// maxErrorBytes, where an error says what went wrong. A step's error is
// masked as the run's status is, and ends with the tail of its stderr.
func runErrors(status *ir.DAGRunStatus) []stepError {
	var errs []stepError
	for _, node := range status.NodesInRunOrder() {
		if node.Status != ir.NodeFailed {
			continue
		}
		if message := errorMessage(node.Error); message != "" {
			errs = append(errs, stepError{Step: truncateBytes(node.Step.Name, maxStepNameBytes), Message: message})
			if len(errs) == maxRunErrors {
				return errs
			}
		}
	}
	if message := errorMessage(status.Error); len(errs) == 0 && message != "" {
		errs = append(errs, stepError{Message: message})
	}
	return errs
}

// tokenMasker masks common token formats, which a program can print without
// the token being a secret of the workflow.
var tokenMasker = masking.NewValueMasker(nil, masking.CommonTokens)

// errorMessage is an error as reports carry it: trimmed, without terminal
// escapes, with common token formats masked, and then cut to its last
// maxErrorBytes after an ellipsis.
func errorMessage(text string) string {
	text = tokenMasker.MaskString(strings.TrimSpace(stringutil.StripANSI(text)))
	if len(text) <= maxErrorBytes {
		return text
	}
	const ellipsis = "…"
	i := len(text) - (maxErrorBytes - len(ellipsis))
	for i < len(text) && !utf8.RuneStart(text[i]) {
		i++
	}
	return ellipsis + text[i:]
}

// withoutErrors returns runs as a level that sends no errors carries them.
func withoutErrors(runs []finishedRun) []finishedRun {
	out := make([]finishedRun, len(runs))
	for i, run := range runs {
		run.Errors = nil
		out[i] = run
	}
	return out
}

// truncateBytes shortens s to at most n bytes without splitting a character.
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// snapshotTime formats a time from a status snapshot, or returns "" when the
// value is empty or unparseable.
func snapshotTime(value string) string {
	t, ok := snapshotSecond(value)
	if !ok {
		return ""
	}
	return formatTime(t)
}

// snapshotSecond parses a time from a status snapshot to the second, as
// reports carry times, or returns false when the value is empty or
// unparseable.
func snapshotSecond(value string) (time.Time, bool) {
	t, err := stringutil.ParseTime(value)
	if err != nil || t.IsZero() {
		return time.Time{}, false
	}
	return t.UTC().Truncate(time.Second), true
}

// position is a point in the event store. Dagu Console has acknowledged the
// events before Cursor and the events named in Acked.
type position struct {
	Cursor eventstore.DAGRunCursor `json:"cursor"`
	// Acked names acknowledged events after Cursor. It is set while a backlog
	// is reported in several batches, because a cursor cannot point between
	// the events of one read.
	Acked []string `json:"acked,omitempty"`
}

// token identifies the position to Dagu Console. It is a digest because a
// cursor can outgrow what the console keeps.
func (p position) token() string {
	data, _ := json.Marshal(p)
	return digest(data)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// stream is where the reports of one event store stand.
type stream struct {
	position
	// CaughtUpAt is when the position last covered every event in the store.
	CaughtUpAt time.Time `json:"caught_up_at"`
	// LastEventAt is when the latest acknowledged event occurred.
	LastEventAt time.Time `json:"last_event_at,omitzero"`
	// Unstarted reports that the store could not be read when reports
	// began, so it starts at its newest event once it can be, leaving out
	// the runs that ended before.
	Unstarted bool `json:"unstarted,omitempty"`
}

// gapStart returns when events lost after the position may start: after
// the latest acknowledged event, or after the position last caught up when
// no event was acknowledged.
func (s stream) gapStart() time.Time {
	if !s.LastEventAt.IsZero() {
		return s.LastEventAt
	}
	return s.CaughtUpAt
}

// eventState is the persisted part of eventFeed.
type eventState struct {
	Version int `json:"version"`
	// ServerID is the server that the position is reported for.
	ServerID string `json:"server_id"`
	// stream is where the server's events stand while namespaces are off.
	stream
	// GapSince marks lost events that no accepted report has mentioned yet.
	GapSince time.Time `json:"gap_since,omitzero"`
	// Active holds the runs in progress as of the position. It is nil while
	// they are unknown.
	Active activeSet `json:"active,omitzero"`
	// Services holds what the last accepted report sent of each service DAG,
	// by serviceKey.
	Services map[string]serviceMark `json:"services,omitempty"`
	// Namespaces holds where each namespace's events stand, by namespace ID,
	// while namespaces are on. Its key keeps the name that earlier releases
	// stored.
	Namespaces map[string]stream `json:"projects,omitempty"`
}

// streams returns where each event store stands: each namespace's by its ID
// while namespaces are on, else the server's by "".
func (s eventState) streams() map[string]stream {
	if s.Version == namespacesStateVersion {
		return s.Namespaces
	}
	return map[string]stream{"": s.stream}
}

// withStreams returns s with streams, keyed as streams keys them.
func (s eventState) withStreams(streams map[string]stream) eventState {
	if s.Version == namespacesStateVersion {
		s.Namespaces = streams
	} else {
		s.stream = streams[""]
	}
	return s
}

// token identifies where the event stores stand to Dagu Console: a digest
// of their positions, so its length does not grow with the number of
// namespaces.
func (s eventState) token() string {
	if s.Version != namespacesStateVersion {
		return s.position.token()
	}
	positions := make(map[string]position, len(s.Namespaces))
	for id, p := range s.Namespaces {
		positions[id] = p.position
	}
	data, _ := json.Marshal(positions)
	return digest(data)
}

// eventBatch is what the next report carries from the event store.
type eventBatch struct {
	finished []finishedRun
	// changes are how the events of the batch change the runs in progress,
	// in order.
	changes []runChange
	// next is where the event stores stand after the batch, keyed as
	// eventState.streams keys them, and token identifies it.
	next  map[string]stream
	token string
	// capped reports that more events wait after the batch.
	capped bool
	// size is the encoded size of finished.
	size   int
	readAt time.Time
	// urgent names the events in the batch that call for an early report.
	urgent []string
}

// fits reports whether a finished run encoded in size bytes can join the
// batch of at most maxRuns finished runs.
func (b *eventBatch) fits(size, maxRuns int) bool {
	return len(b.finished) < maxRuns && b.size+size <= maxFinishedBytes
}

func (b *eventBatch) add(event *eventstore.Event, reported reportedEvent, size int) {
	if reported.finished != nil {
		b.finished = append(b.finished, *reported.finished)
		b.size += size
	}
	if reported.urgent {
		b.urgent = append(b.urgent, event.ID)
	}
	b.changes = append(b.changes, reported.change)
}

// eventFeed reads the events that reports carry, tracks which of them Dagu
// Console has acknowledged, and follows the runs in progress. The report loop
// owns it.
type eventFeed struct {
	// server is the server's event store, read while namespaces are off.
	server eventSource
	// namespaces lists the namespaces while namespaces are on; nil while they
	// are off.
	namespaces    func() ([]Namespace, bool)
	retentionDays int
	store         StateStore
	stale         StateStore
	lease         Lease
	steps         *stepReader
	now           func() time.Time
	// spawn runs a rebuild in the background.
	spawn func(func())
	// maxRuns is the most finished runs a report carries.
	maxRuns int

	held bool
	// loaded reports that state was read or written under the lease.
	loaded bool
	state  eventState
	// sources are the event stores the last poll listed, keyed as
	// eventState.streams keys them.
	sources map[string]eventSource
	// unread is why a namespace is left unread in this poll.
	unread error
	batch  *eventBatch
	// fresh reports that the event store was read for the next report.
	fresh bool
	// sent is the cursor the last prepared report carried, which its
	// acknowledgement must name, and sentActive is what it said about the
	// runs in progress.
	sent       string
	sentActive activeReport
	// accepted is what the last accepted report said about the runs in
	// progress, or nil before the first.
	accepted *activeReport
	// notified holds urgent events that accepted reports carried without
	// moving the position, so that they call for no more early reports.
	notified map[string]struct{}
	// rebuild lists the runs in progress while they are unknown, and
	// rebuildAfter delays the next attempt after one failed.
	rebuild      *rebuild
	rebuildAfter time.Time
	standby      bool
	warning      string
	// runKeySet warns, on taking the lease, that a run key goes unused.
	runKeySet bool
	// serviceWatch counts down the checks that read a service DAG whose run
	// ended for a new failed or recovered event, and sentServices is what
	// the prepared report sent of each, by serviceKey, nil when it listed
	// none.
	serviceWatch map[serviceRef]int
	sentServices map[string]serviceMark
	// serviceUrgent is when each service DAG last called for an early
	// report, by serviceKey.
	serviceUrgent map[string]time.Time
}

// newEventFeed returns nil when events has no Reader. While namespaces are
// on, namespaces lists them; it is nil while they are off.
func newEventFeed(events Events, namespaces func() ([]Namespace, bool)) *eventFeed {
	if events.Reader == nil {
		return nil
	}
	f := &eventFeed{
		server:        eventSource{reader: events.Reader, statuses: events.Statuses, runs: events.Runs, services: events.Services},
		namespaces:    namespaces,
		retentionDays: events.RetentionDays,
		store:         events.State,
		stale:         events.Stale,
		lease:         events.Lease,
		runKeySet:     events.RunKeySet,
		maxRuns:       maxFinishedRuns,
		now:           time.Now,
		spawn:         func(fn func()) { go fn() },
	}
	f.steps = &stepReader{runs: func(id string) RunFinder { return f.sources[id].runs }}
	return f
}

// stateVersion is the version of the state the feed saves.
func (f *eventFeed) stateVersion() int {
	if f.namespaces != nil {
		return namespacesStateVersion
	}
	return eventStateVersion
}

// listSources returns the event stores to read, keyed as
// eventState.streams keys them, or false while the namespaces are unknown.
func (f *eventFeed) listSources() (map[string]eventSource, bool) {
	if f.namespaces == nil {
		return map[string]eventSource{"": f.server}, true
	}
	namespaces, ok := f.namespaces()
	if !ok {
		return nil, false
	}
	return sourcesOf(namespaces), true
}

// poll prepares the next report of serverID. It reads the event store only
// when read is set, and reports whether the report calls for sending early:
// it carries an urgent event that no accepted report has carried, or the
// runs in progress differ from what the last accepted report said.
func (f *eventFeed) poll(ctx context.Context, serverID string, read bool) bool {
	f.batch, f.fresh = nil, false
	if !f.hold(ctx) {
		return false
	}
	sources, ok := f.listSources()
	if !ok {
		return false
	}
	f.sources, f.unread = sources, nil
	if !f.load(ctx, serverID) {
		return false
	}
	f.rebuildActive(ctx)
	if !read {
		return false
	}
	urgent := f.read(ctx)
	return urgent || f.serviceNews(ctx) || f.activeChanged()
}

// hold takes or keeps the lease.
func (f *eventFeed) hold(ctx context.Context) bool {
	if f.held {
		err := f.lease.Heartbeat(ctx)
		if err == nil {
			return true
		}
		f.warn(ctx, warnLeaseLost, err)
		// Another process owns the lease now; Unlock releases only what this
		// process still holds.
		_ = f.lease.Unlock()
		f.drop()
		return false
	}

	err := f.lease.TryLock()
	switch {
	case err == nil:
		f.held, f.standby = true, false
		f.recovered(warnLease, warnLeaseLost)
		logger.Info(ctx, "This process reports DAG-run events to Dagu Console")
		if f.runKeySet {
			logger.Warn(ctx, warnRunKeyOnServer)
		}
		return true
	case errors.Is(err, dirlock.ErrLockConflict):
		if !f.standby {
			f.standby = true
			logger.Info(ctx, "Another process reports DAG-run events to Dagu Console")
		}
	default:
		f.warn(ctx, warnLease, err)
	}
	return false
}

// load reads the persisted state of serverID and makes it follow the
// sources. It moves to the newest events when there is no state, when the
// state is marked stale, and when it was saved while namespaces were turned
// the other way.
func (f *eventFeed) load(ctx context.Context, serverID string) bool {
	if !f.loaded && f.isStale(ctx) {
		if !f.restart(ctx, eventState{ServerID: serverID}) {
			return false
		}
		// Cleared only after the restart, so that a failure in between
		// leaves out more events rather than reporting stale ones.
		if err := f.saveStale(ctx, false); err != nil {
			f.warn(ctx, warnClearStale, err)
		}
		return true
	}
	if !f.loaded {
		state, err := f.readState(ctx)
		if err != nil {
			f.warn(ctx, warnStateUnreadable, err)
		}
		if state != nil {
			f.state, f.loaded = *state, true
		}
	}

	switch {
	case !f.loaded || f.state.ServerID != serverID:
		return f.restart(ctx, eventState{ServerID: serverID})
	case f.state.Version != f.stateVersion():
		// Saved while namespaces were turned the other way, its positions are
		// not those of the stores read now, so the runs that finished after
		// its last report are lost.
		var since time.Time
		for _, s := range f.state.streams() {
			if gap := f.gapSince(s); since.IsZero() || gap.Before(since) {
				since = gap
			}
		}
		return f.restart(ctx, eventState{ServerID: serverID, GapSince: since, Services: f.state.Services})
	default:
		return f.follow(ctx)
	}
}

// follow makes the state cover the sources. A namespace the state lacks is
// new, and is read from its oldest event. A namespace no longer listed is
// dropped with its runs in progress. A store that may have removed events
// after its position, or that could not be read when reports began, moves
// to its newest event with a gap, and the runs in progress become unknown.
func (f *eventFeed) follow(ctx context.Context) bool {
	streams := f.state.streams()
	next := f.state
	nextStreams := make(map[string]stream, len(f.sources))
	changed, started := len(streams) != len(f.sources), false
	for id, source := range f.sources {
		s, ok := streams[id]
		switch {
		case !ok:
			s, changed = stream{CaughtUpAt: f.now()}, true
		case source.reader != nil && (s.Unstarted || f.expired(s)):
			cursor, ok := f.head(ctx, id)
			if !ok {
				if f.namespaces == nil {
					return false
				}
				break
			}
			if gap := f.gapSince(s); next.GapSince.IsZero() || gap.Before(next.GapSince) {
				next.GapSince = gap
			}
			s = stream{position: position{Cursor: cursor}, CaughtUpAt: f.now(), LastEventAt: s.LastEventAt}
			changed, started = true, true
		}
		nextStreams[id] = s
	}
	if started {
		f.stopRebuild()
		next.Active = nil
	}
	active, moved := next.Active.following(f.sources)
	if !changed && !moved {
		return true
	}
	next = next.withStreams(nextStreams)
	next.Active = active
	return f.save(ctx, next)
}

func (f *eventFeed) readState(ctx context.Context) (*eventState, error) {
	data, found, err := f.store.Load(ctx)
	if err != nil || !found {
		return nil, err
	}
	var state eventState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}
	// load moves past a state saved while namespaces were turned the other
	// way.
	if state.Version != eventStateVersion && state.Version != namespacesStateVersion {
		return nil, fmt.Errorf("unsupported version %d", state.Version)
	}
	return &state, nil
}

// expired reports whether the event store of s may have removed events
// after its position. The store removes the events that occurred before the
// UTC day that began RetentionDays days ago.
func (f *eventFeed) expired(s stream) bool {
	if f.retentionDays <= 0 {
		return false
	}
	now := f.now().UTC()
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -f.retentionDays)
	return s.CaughtUpAt.Before(cutoff)
}

// gapSince returns when the events lost after the position of s may start.
// A gap that is not reported yet keeps its start, unless s lost events from
// before it.
func (f *eventFeed) gapSince(s stream) time.Time {
	since := s.gapStart()
	if gap := f.state.GapSince; !gap.IsZero() && !since.Before(gap) {
		return gap
	}
	return since
}

// restart saves next at the newest event in each store, with the runs in
// progress unknown. A namespace whose events cannot be read is left
// unstarted until they can be.
func (f *eventFeed) restart(ctx context.Context, next eventState) bool {
	f.stopRebuild()
	streams := make(map[string]stream, len(f.sources))
	for id, source := range f.sources {
		s := stream{CaughtUpAt: f.now(), Unstarted: true}
		if source.reader != nil {
			cursor, ok := f.head(ctx, id)
			switch {
			case ok:
				s.position, s.Unstarted = position{Cursor: cursor}, false
			case f.namespaces == nil:
				return false
			}
		}
		streams[id] = s
	}
	next.Version = f.stateVersion()
	return f.save(ctx, next.withStreams(streams))
}

// head returns the position after the newest event in the store keyed id.
// While namespaces are on, a namespace whose events cannot be read is left
// unread until the next poll.
func (f *eventFeed) head(ctx context.Context, id string) (eventstore.DAGRunCursor, bool) {
	source := f.sources[id]
	cursor, err := source.reader.DAGRunHeadCursor(ctx)
	if err == nil {
		return cursor, true
	}
	if f.namespaces == nil {
		f.warn(ctx, warnRead, err)
		return eventstore.DAGRunCursor{}, false
	}
	f.unread = fmt.Errorf("namespace %s: %w", source.namespace.Name, err)
	f.warn(ctx, warnReadNamespace, f.unread)
	source.reader = nil
	f.sources[id] = source
	return eventstore.DAGRunCursor{}, false
}

// sourcedEvent is an event and the key of the store it was read from.
type sourcedEvent struct {
	event  *eventstore.Event
	source string
}

// read prepares a batch of the events after the positions, oldest first
// whatever their store, and reports whether it includes an urgent event
// that no accepted report has carried. A namespace whose events cannot be
// read keeps its position.
func (f *eventFeed) read(ctx context.Context) bool {
	streams := f.state.streams()
	cursors := make(map[string]eventstore.DAGRunCursor, len(f.sources))
	var events []sourcedEvent
	failed := f.unread
	for _, id := range slices.Sorted(maps.Keys(f.sources)) {
		source := f.sources[id]
		if source.reader == nil {
			continue
		}
		read, cursor, err := source.reader.ReadDAGRunEvents(ctx, streams[id].Cursor)
		if err != nil {
			if f.namespaces == nil {
				f.warn(ctx, warnRead, err)
				return false
			}
			failed = fmt.Errorf("namespace %s: %w", source.namespace.Name, err)
			continue
		}
		cursors[id] = cursor
		acked := make(map[string]struct{}, len(streams[id].Acked))
		for _, eventID := range streams[id].Acked {
			acked[eventID] = struct{}{}
		}
		for _, event := range read {
			if _, ok := acked[event.ID]; !ok {
				events = append(events, sourcedEvent{event: event, source: id})
			}
		}
	}
	if failed != nil {
		f.warn(ctx, warnReadNamespace, failed)
	} else {
		f.recovered(warnRead, warnReadNamespace)
	}
	f.fresh = true
	readAt := f.now()
	if len(events) == 0 {
		f.advance(ctx, cursors, readAt)
		return false
	}

	// Each store lists its events in this order.
	slices.SortStableFunc(events, func(a, b sourcedEvent) int {
		return cmp.Or(a.event.RecordedAt.Compare(b.event.RecordedAt), cmp.Compare(a.event.ID, b.event.ID))
	})
	batch := &eventBatch{finished: []finishedRun{}, readAt: readAt}
	added := make(map[string][]string)
	lastEventAt := make(map[string]time.Time)
	capped := make(map[string]bool)
	for i, e := range events {
		source := f.sources[e.source]
		reported, ok := newReportedEvent(e.event, source.namespace)
		if !ok {
			continue
		}
		if reported.service && source.services != nil {
			f.watchService(e.source, reported.change.run.Workflow)
		}
		size := 0
		if reported.finished != nil {
			size = encodedSize(*reported.finished)
			if !batch.fits(size, f.maxRuns) {
				batch.capped = true
				for _, rest := range events[i:] {
					capped[rest.source] = true
				}
				break
			}
		}
		batch.add(e.event, reported, size)
		added[e.source] = append(added[e.source], e.event.ID)
		if e.event.OccurredAt.After(lastEventAt[e.source]) {
			lastEventAt[e.source] = e.event.OccurredAt
		}
	}

	batch.next = make(map[string]stream, len(streams))
	for id, s := range streams {
		cursor, read := cursors[id]
		switch {
		case !read:
		case capped[id]:
			// The events after the cap are read again, so the position
			// names every event the batch applies, not only those it
			// reports.
			s.position = position{Cursor: s.Cursor, Acked: slices.Concat(s.Acked, added[id])}
		default:
			s.position, s.CaughtUpAt = position{Cursor: cursor}, readAt
		}
		if lastEventAt[id].After(s.LastEventAt) {
			s.LastEventAt = lastEventAt[id]
		}
		batch.next[id] = s
	}
	batch.token = f.state.withStreams(batch.next).token()
	f.batch = batch
	return slices.ContainsFunc(batch.urgent, func(id string) bool {
		_, ok := f.notified[id]
		return !ok
	})
}

// encodedSize is how many bytes run adds to a report's finished runs.
func encodedSize(run finishedRun) int {
	data, _ := json.Marshal(run)
	return len(data) + len(",")
}

// advance moves the positions of the stores read to cursors, past changes
// that hold no event to report. Unchanged positions are saved only now and
// then, to record that nothing was missed.
func (f *eventFeed) advance(ctx context.Context, cursors map[string]eventstore.DAGRunCursor, readAt time.Time) {
	streams := f.state.streams()
	due := false
	for id, cursor := range cursors {
		s := streams[id]
		if len(s.Acked) > 0 || !s.Cursor.Equal(cursor) || readAt.Sub(s.CaughtUpAt) >= caughtUpSaveInterval {
			due = true
			break
		}
	}
	if !due {
		return
	}
	next := maps.Clone(streams)
	for id, cursor := range cursors {
		s := next[id]
		s.position, s.CaughtUpAt = position{Cursor: cursor}, readAt
		next[id] = s
	}
	f.save(ctx, f.state.withStreams(next))
}

// activeReport returns what the next report says about the runs in
// progress: nothing unless the event store was read for it.
func (f *eventFeed) activeReport() activeReport {
	if !f.fresh {
		return activeReport{}
	}
	set := f.state.Active
	if f.batch != nil {
		set = set.with(f.batch.changes)
	}
	return newActiveReport(set)
}

// activeChanged reports whether the runs in progress differ from what the
// last accepted report said about them.
func (f *eventFeed) activeChanged() bool {
	current := f.activeReport()
	return current.known && f.accepted != nil && !current.equal(*f.accepted)
}

// rebuildActive starts listing the runs in progress while they are unknown,
// and makes them known once the listing is done.
func (f *eventFeed) rebuildActive(ctx context.Context) {
	if f.state.Active != nil {
		return
	}
	if f.rebuild == nil {
		if f.now().Before(f.rebuildAfter) {
			return
		}
		f.startRebuild(ctx)
	}
	select {
	case <-f.rebuild.done:
	default:
		return
	}
	done := f.rebuild
	f.rebuild = nil
	if done.err != nil {
		f.warn(ctx, warnActive, done.err)
		f.rebuildAfter = f.now().Add(rebuildRetryInterval)
		return
	}
	f.recovered(warnActive)
	next := f.state
	// A namespace dropped while the rebuild ran takes its runs with it.
	next.Active, _ = done.runs.with(done.pending).following(f.sources)
	f.save(ctx, next)
}

// startRebuild lists the runs in progress in the background. The changes
// that reports apply meanwhile are kept to apply on top of what it finds.
func (f *eventFeed) startRebuild(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	r := &rebuild{cancel: cancel, done: make(chan struct{})}
	since := f.now().Add(-activeLookback)
	f.rebuild = r
	sources := maps.Clone(f.sources)
	f.spawn(func() {
		defer close(r.done)
		runs := make(activeSet)
		for _, source := range sources {
			if source.statuses == nil {
				continue
			}
			statuses, err := source.statuses.ListStatuses(ctx, persis.DAGRunListOptions{
				Statuses:  activeStatuses,
				From:      persis.NewUTC(since),
				Unbounded: true,
			})
			// A namespace lists no run of its service DAGs.
			if err == nil && source.services != nil && f.namespaces == nil {
				// Reports carry no run of a service DAG.
				var names []string
				if names, err = source.services.Names(ctx); err == nil {
					statuses = slices.DeleteFunc(statuses, func(s *ir.DAGRunStatus) bool { return slices.Contains(names, s.Name) })
				}
			}
			if err != nil {
				r.err = err
				return
			}
			runs.addStatuses(statuses, source.namespace)
		}
		r.runs = runs
	})
}

// stopRebuild cancels the rebuild in progress and waits for it to end.
func (f *eventFeed) stopRebuild() {
	if f.rebuild == nil {
		return
	}
	f.rebuild.cancel()
	<-f.rebuild.done
	f.rebuild = nil
}

// reports reports whether this process reports the events, holding their
// lease.
func (f *eventFeed) reports() bool {
	return f != nil && f.loaded
}

// fill adds the prepared finished runs, the runs in progress with their
// steps, and any gap to req.
func (f *eventFeed) fill(ctx context.Context, req *reportRequest) {
	if f == nil || !f.loaded {
		return
	}
	f.sentServices = nil
	if f.batch != nil {
		req.Finished = f.batch.finished
		if req.Level != config.ReportErrors {
			req.Finished = withoutErrors(req.Finished)
		}
		req.Cursor = f.batch.token
	}
	if !f.state.GapSince.IsZero() {
		req.Gap = &reportGap{Since: formatTime(f.state.GapSince)}
		if req.Cursor == "" {
			// A gap carries the position it was found at, so that an
			// acknowledgement can confirm Dagu Console recorded it.
			req.Cursor = f.state.token()
		}
	}
	f.sent = req.Cursor
	f.sentActive = f.activeReport()
	if f.sentActive.known {
		total := f.sentActive.total
		req.Active, req.ActiveTotal = f.steps.entries(ctx, f.sentActive.runs, f.now()), &total
	}
}

// acknowledge applies Dagu Console's acceptance of a report that fill
// prepared. The position moves only when ack names the position the report
// carried. It reports whether more events wait to be reported.
func (f *eventFeed) acknowledge(ctx context.Context, ack string) bool {
	if f == nil || !f.loaded {
		return false
	}
	batch, sent := f.batch, f.sent
	f.batch, f.sent = nil, ""
	accepted := f.sentActive
	f.accepted = &accepted
	// What the report sent of the service DAGs counts once Dagu Console
	// accepts it, whatever else it carried.
	if services := f.sentServices; services != nil {
		f.sentServices = nil
		next := f.state
		next.Services = services
		if !f.save(ctx, next) {
			return false
		}
	}
	// Only an acknowledgement of the cursor the report carried confirms its
	// events and gap.
	confirmed := sent != "" && ack == sent
	moved := batch != nil && confirmed
	if batch != nil && !moved {
		if f.notified == nil {
			f.notified = make(map[string]struct{})
		}
		for _, id := range batch.urgent {
			f.notified[id] = struct{}{}
		}
	}
	if !confirmed {
		return false
	}

	next := f.state
	next.GapSince = time.Time{}
	if moved {
		next = next.withStreams(batch.next)
		next.Active = f.state.Active.with(batch.changes)
	}
	if !f.save(ctx, next) {
		return false
	}
	if moved {
		f.notified = nil
		if next.Active == nil && f.rebuild != nil {
			f.rebuild.pending = append(f.rebuild.pending, batch.changes...)
		}
	}
	return moved && batch.capped
}

// save makes next the state if it persists while the lease is held.
func (f *eventFeed) save(ctx context.Context, next eventState) bool {
	if !f.hold(ctx) {
		return false
	}
	data, err := json.Marshal(next)
	if err == nil {
		err = f.store.Save(ctx, data)
	}
	if err != nil {
		f.warn(ctx, warnSave, err)
		return false
	}
	f.recovered(warnSave)
	f.state, f.loaded = next, true
	return true
}

// forget discards the saved position and gives up the lease, so that
// reporting events again later, in this process or another, leaves out the
// events in between. Without the lease, it marks a saved position stale for
// the next process that takes the lease to discard.
func (f *eventFeed) forget(ctx context.Context) {
	if f == nil {
		return
	}
	if !f.held || !f.save(ctx, eventState{Version: f.stateVersion()}) {
		f.markStale(ctx)
	}
	f.close(ctx)
}

// staleMark is the persisted record that the saved position predates a
// period below runs.
type staleMark struct {
	Stale bool `json:"stale"`
}

// markStale marks the saved position stale. It writes nothing while no
// position is saved, so that a server that never reported runs creates no
// files, or while the position is already marked.
func (f *eventFeed) markStale(ctx context.Context) {
	state, err := f.readState(ctx)
	if err == nil && (state == nil || state.ServerID == "") {
		return
	}
	if f.isStale(ctx) {
		return
	}
	if err := f.saveStale(ctx, true); err != nil {
		f.warn(ctx, warnMarkStale, err)
		return
	}
	f.recovered(warnMarkStale)
}

// isStale reports whether the saved position is marked stale. A mark that
// cannot be read counts as one, so that stale events are never reported.
func (f *eventFeed) isStale(ctx context.Context) bool {
	data, found, err := f.stale.Load(ctx)
	if err != nil {
		return true
	}
	if !found {
		return false
	}
	var mark staleMark
	return json.Unmarshal(data, &mark) != nil || mark.Stale
}

func (f *eventFeed) saveStale(ctx context.Context, stale bool) error {
	data, err := json.Marshal(staleMark{Stale: stale})
	if err != nil {
		return err
	}
	return f.stale.Save(ctx, data)
}

// close gives up the lease.
func (f *eventFeed) close(ctx context.Context) {
	if f == nil || !f.held {
		return
	}
	if err := f.lease.Unlock(); err != nil {
		logger.Warn(ctx, "Failed to release the lease to report DAG-run events to Dagu Console", tag.Error(err))
	}
	f.drop()
}

// drop forgets the lease and everything read under it.
func (f *eventFeed) drop() {
	f.stopRebuild()
	f.held, f.loaded, f.fresh = false, false, false
	f.state, f.batch, f.notified, f.accepted = eventState{}, nil, nil, nil
	f.serviceWatch, f.sentServices, f.serviceUrgent = nil, nil, nil
	f.rebuildAfter = time.Time{}
}

// warn logs a failure unless it repeats the previous one.
func (f *eventFeed) warn(ctx context.Context, msg string, err error) {
	if f.warning == msg {
		return
	}
	f.warning = msg
	logger.Warn(ctx, msg, tag.Error(err))
}

// recovered lets the failures in msgs be logged again.
func (f *eventFeed) recovered(msgs ...string) {
	if slices.Contains(msgs, f.warning) {
		f.warning = ""
	}
}
