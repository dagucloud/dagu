// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package cloudreport reports the health and DAG runs of a server with an
// online license to Dagu Console.
package cloudreport

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cloudaccess"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	"github.com/dagucloud/dagu/v2/internal/service/resource"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

const (
	reportPath      = "/api/v1/servers/report"
	protocolVersion = 2

	defaultInterval = time.Minute
	minInterval     = 30 * time.Second
	maxInterval     = time.Hour
	// maxStartDelay spreads the first reports of servers started together.
	maxStartDelay = time.Minute
	// intervalJitter is the largest fraction by which a wait varies.
	intervalJitter    = 0.1
	defaultRetryAfter = time.Minute
	initialBackoff    = time.Minute
	maxBackoff        = 5 * time.Minute
	// refreshEvery is the least time between two license check-ins that
	// Dagu Console asks for.
	refreshEvery = 5 * time.Minute
	// credentialsCheckInterval is how often a server that is to report
	// checks for a license, so that its first report follows an approval in
	// Dagu Console within seconds rather than an interval later.
	credentialsCheckInterval = 5 * time.Second

	requestTimeout  = 30 * time.Second
	maxResponseSize = 1 << 20
)

const warnOff = "Failed to tell Dagu Console that this server no longer reports"

// processStartedAt approximates when this process started.
var processStartedAt = time.Now()

// Reporter sends reports to Dagu Console until stopped.
type Reporter struct {
	credentials func() (license.CloudCredentials, bool)
	registry    serviceregistry.ServiceRegistry
	monitoring  *Monitoring
	// events is nil when reports carry no runs.
	events *eventFeed
	// projects is set while projects are on; reports then speak protocol 3.
	projects func() ([]Project, bool)
	// dags lists the DAGs while projects are off; nil leaves them out.
	dags      DAGFiles
	scheduler Scheduler
	queues    Queues
	// workers is nil when reports leave distributed workers out.
	workers Workers
	// remote is nil when reports leave remote access out.
	remote RemoteAccess
	// resources is nil when reports leave the machine's resources out.
	resources Resources
	audit     Audit
	// refresh checks in for the license now; nil leaves a license change to
	// the license manager's own check-ins.
	refresh   func(context.Context) error
	client    *http.Client
	startedAt time.Time

	// after and random decide when reports are sent, and now when they are
	// built; tests replace them.
	after  func(time.Duration) <-chan time.Time
	random func() float64
	now    func() time.Time

	cancel context.CancelFunc
	done   chan struct{}
	// changes wakes the report loop when an administrator changes the level.
	changes chan struct{}

	sendMu sync.Mutex
	// stopSend cancels the report in flight; it is nil between reports.
	stopSend context.CancelFunc

	// The report loop owns the fields below.
	interval time.Duration
	backoff  time.Duration
	last     outcome
	// level is the level the loop last read.
	level config.ReportLevel
	// reported is the level of the last report sent, or off once Dagu Console
	// has been told that reporting stopped; empty when unknown.
	reported config.ReportLevel
	// levelWarned records that the level could not be read.
	levelWarned bool
	// noEventsLogged records that reports were said to carry no runs.
	noEventsLogged bool
	// refreshedAt is when the license was last checked in for at Dagu
	// Console's request, and refreshWarned records that it failed.
	refreshedAt   time.Time
	refreshWarned bool
	// queueRead is the last read of the queues, which reports reuse for
	// queuesEvery.
	queueRead queueRead
	// scheduleRead is the last read of every project's schedules, which
	// reports reuse for projectSchedulesEvery.
	scheduleRead scheduleRead
	// inventory is the DAGs listed for reports, and what Dagu Console holds
	// of them.
	inventory dagInventory
	// cpuFrom is when the newest CPU sample the last accepted report
	// averaged was taken, so the next one averages the samples after it;
	// cpuBuilt is that time for the report in flight.
	cpuFrom  time.Time
	cpuBuilt time.Time
}

// Start reports in the background until Stop is called or ctx is done.
// Reports authenticate with what credentials returns and are skipped while it
// returns false. Services are counted in registry; a nil registry leaves them
// out of reports. Each report sends what the level in monitoring allows at the
// time: health at health, with the scheduler's last tick and pause from
// scheduler, unless remote is nil, how far calls from Dagu Cloud may go, and,
// unless resources is nil or the license is on free monitoring, whose Dagu
// Console keeps none of it, how busy the machine is, and, unless workers is
// nil or the license is on free monitoring, how many distributed workers
// send heartbeats; and also, at runs, the finished and in-progress DAG runs
// that events configures, the scheduled DAGs with what came of their latest
// slots, the queues that queues reads, and those workers, and, when Dagu
// Console holds a different list or one an hour old, every DAG with the
// SHA-256 of its file. Schedules and DAGs are sent by the process that
// reports the events. Choosing off stops a report in flight. Finished runs
// are sent even while Dagu Console pauses storing them; monitoring shows
// until when.
//
// Runs that finish below runs are never sent, even when runs is chosen again
// after a restart. When Dagu Console answers that the server's license
// changed, refresh checks in for it, at most every five minutes.
//
// While projects are on, projects lists them, and false until they are
// known: reports then speak protocol 3, read each project's run events, and
// name each run's project. projects is nil while projects are off. A report
// that Dagu Console refuses is logged once, and monitoring shows why until a
// report is accepted.
//
// When the level is off, while running or at a later start, and the last
// report sent was at a level that reports, one report tells Dagu Console that
// the server no longer reports. It is retried until Dagu Console answers
// other than with 429 or 5xx, and nothing is sent after it. A level that
// cannot be read sends nothing. When configuration fixes off, reporting ends
// once no such report is due.
func Start(
	ctx context.Context,
	credentials func() (license.CloudCredentials, bool),
	registry serviceregistry.ServiceRegistry,
	events Events,
	projects func() ([]Project, bool),
	scheduler Scheduler,
	queues Queues,
	workers Workers,
	monitoring *Monitoring,
	remote RemoteAccess,
	resources Resources,
	audit Audit,
	refresh func(context.Context) error,
) *Reporter {
	r := newReporter(credentials, registry, monitoring)
	r.events = newEventFeed(events, projects)
	r.projects = projects
	r.dags = events.DAGs
	r.scheduler = scheduler
	r.queues = queues
	r.workers = workers
	r.remote = remote
	r.resources = resources
	r.audit = audit
	r.refresh = refresh
	r.start(ctx)
	return r
}

// Audit is what reports say about sending audit entries to Dagu Console.
type Audit struct {
	// Level is cloud.audit; empty is off.
	Level config.AuditLevel
	// Backlog is nil while no audit shipper runs in this process; reports
	// then carry the level alone.
	Backlog AuditBacklog
}

// AuditBacklog reports the audit entries waiting to be sent: the bytes on
// disk past what Console has stored, and when the oldest entry that waits was
// written, zero while none does. ok is false while unknown.
type AuditBacklog interface {
	Backlog(ctx context.Context) (unsentBytes int64, oldestUnsent time.Time, ok bool)
}

// RemoteAccess reads how far calls from Dagu Cloud may go on the server.
type RemoteAccess interface {
	Status(ctx context.Context) (cloudaccess.Status, error)
}

// Resources reads how busy the machine the server runs on is, or its
// container when that has limits.
type Resources interface {
	// Since returns the latest sample with CPU use averaged, and its peak
	// taken, over the samples after since, with when the newest of them was
	// taken as CPUThrough; false before a sample.
	Since(since time.Time) (resource.Sample, bool)
}

// Stop ends reporting and waits for a report in flight to finish.
func (r *Reporter) Stop() {
	r.cancel()
	<-r.done
}

func newReporter(
	credentials func() (license.CloudCredentials, bool),
	registry serviceregistry.ServiceRegistry,
	monitoring *Monitoring,
) *Reporter {
	return &Reporter{
		credentials: credentials,
		registry:    registry,
		monitoring:  monitoring,
		client:      &http.Client{Timeout: requestTimeout},
		startedAt:   processStartedAt,
		after:       time.After,
		random:      rand.Float64,
		now:         time.Now,
		changes:     make(chan struct{}, 1),
		interval:    defaultInterval,
	}
}

func (r *Reporter) start(ctx context.Context) {
	ctx, r.cancel = context.WithCancel(ctx)
	r.done = make(chan struct{})
	r.monitoring.watch(r.levelChanged)
	go r.run(ctx)
}

// levelChanged stops a report in flight when level is off, and wakes the
// report loop to apply level.
func (r *Reporter) levelChanged(level config.ReportLevel) {
	if !level.Reports() {
		r.sendMu.Lock()
		if r.stopSend != nil {
			r.stopSend()
		}
		r.sendMu.Unlock()
	}
	select {
	case r.changes <- struct{}{}:
	default:
	}
}

func (r *Reporter) run(ctx context.Context) {
	defer close(r.done)
	defer r.events.close(ctx)
	// A record that cannot be read leaves the last level reported unknown,
	// and no report then says that reporting stopped.
	r.reported, _ = r.monitoring.reportedLevel(ctx)
	// until is the time left before the next scheduled report.
	until := time.Duration(r.random() * float64(maxStartDelay))
	r.pollEvents(ctx, r.readLevel(ctx), false)
	// Off fixed by configuration never changes.
	for r.monitoring.configured != config.ReportOff || r.offDue() {
		wait := until
		if r.events != nil && r.level.ReportsRuns() {
			wait = min(wait, eventCheckInterval)
		}
		live, turnedOn := r.sleep(ctx, wait)
		if !live {
			return
		}
		if turnedOn {
			until = 0
		} else {
			until -= wait
		}
		if early := r.pollEvents(ctx, r.readLevel(ctx), until <= 0); until > 0 && !early {
			continue
		}
		until = r.report(ctx)
	}
}

// sleep waits for d and reports whether ctx is still live. A level changed
// meanwhile is applied at once, without changing when the wait ends, unless
// it turns reporting on: then the wait ends early and turnedOn is set, so
// that a server connecting to Dagu Console reports without delay.
func (r *Reporter) sleep(ctx context.Context, d time.Duration) (live, turnedOn bool) {
	timer := r.after(d)
	for {
		select {
		case <-ctx.Done():
			return false, false
		case <-timer:
			return true, false
		case <-r.changes:
			before := r.level
			if r.readLevel(ctx).Reports() && !before.Reports() {
				return true, true
			}
		}
	}
}

// readLevel returns the level in effect, reading it as off when it cannot be
// read. Below runs, it discards where DAG-run events stopped being reported
// and gives up the lease to report them, so that the events that occur until
// runs is chosen again are never reported, even after a restart.
func (r *Reporter) readLevel(ctx context.Context) config.ReportLevel {
	level, err := r.monitoring.level(ctx)
	switch {
	case err != nil:
		if !r.levelWarned {
			logger.Warn(ctx, "Failed to read what to report to Dagu Console; reporting nothing", tag.Error(err))
		}
		r.levelWarned = true
		level = config.ReportOff
	case !level.Reports():
		r.levelWarned = false
		level = config.ReportOff
	default:
		r.levelWarned = false
	}

	if !level.ReportsRuns() {
		r.events.forget(ctx)
		r.inventory.forget()
	}
	if level != r.level {
		if r.level != "" {
			logger.Info(ctx, "Changed what this server reports to Dagu Console", slog.String("level", string(level)))
		}
		r.level = level
		if !level.Reports() {
			// Reporting again later logs that it works.
			r.last = outcome{kind: outcomeNone}
		}
	}
	return level
}

// pollEvents prepares the events of the next report and reports whether one
// calls for an early report. It reads the event store only when the report is
// due or could be sent early, so that a console that fails or throttles
// reports does not cause a read every few seconds.
func (r *Reporter) pollEvents(ctx context.Context, level config.ReportLevel, due bool) bool {
	if r.events == nil || !level.ReportsRuns() {
		return false
	}
	creds, ok := r.credentials()
	if !ok {
		return false
	}
	early := r.last.kind == outcomeNone || r.last.kind == outcomeAccepted
	more := r.events.poll(ctx, creds.ServerID, due || early)
	if !r.events.reports() {
		// A lease lost, even if taken again before the next report, leaves
		// what Dagu Console holds of the DAGs unknown.
		r.inventory.forget()
	}
	return more && early
}

// outcome classifies a report so that each change is logged once.
type outcome struct {
	kind   outcomeKind
	status int
}

type outcomeKind int

const (
	outcomeNone outcomeKind = iota // nothing was sent
	outcomeAccepted
	outcomeThrottled
	outcomeRejected
	outcomeUnavailable
)

// report sends one report, unless the level is off, and returns how long to
// wait before the next.
func (r *Reporter) report(ctx context.Context) time.Duration {
	sendCtx, stop := context.WithCancel(ctx)
	r.sendMu.Lock()
	r.stopSend = stop
	r.sendMu.Unlock()
	defer func() {
		r.sendMu.Lock()
		r.stopSend = nil
		r.sendMu.Unlock()
		stop()
	}()

	// The level is read after stopSend is set, so that choosing off either
	// comes before the read or stops the report.
	level := r.readLevel(ctx)
	creds, ok := r.credentials()
	if ok && r.offDue() {
		return r.reportOff(ctx, creds)
	}
	if !ok || !level.Reports() {
		r.last = outcome{kind: outcomeNone}
		if level.Reports() {
			return credentialsCheckInterval
		}
		return r.jitter(r.interval)
	}

	// Recorded before sending: a report that fails or is cut short may still
	// have reached Dagu Console, and a needless off report costs less than
	// a missing one, which looks like an outage.
	r.setReported(ctx, level)
	res, err := r.send(sendCtx, creds, level)
	switch {
	case err != nil && ctx.Err() == nil && sendCtx.Err() != nil:
		// Reporting was turned off; nothing is retried.
		return r.jitter(r.interval)

	case err != nil:
		// A report cut short by Stop is not a failure worth logging.
		if ctx.Err() == nil && r.changed(outcome{kind: outcomeUnavailable}) {
			logger.Warn(ctx, "Failed to report server health to Dagu Console", tag.Error(err))
		}
		return r.jitter(r.nextBackoff())

	case res.status >= http.StatusInternalServerError:
		if r.changed(outcome{kind: outcomeUnavailable}) {
			logger.Warn(ctx, "Failed to report server health to Dagu Console",
				slog.Int("status", res.status), tag.Error(res.message()))
		}
		return r.jitter(r.nextBackoff())

	case res.status == http.StatusTooManyRequests:
		// Backoff counts only consecutive failures to reach the console.
		r.backoff = 0
		wait := retryAfter(res.retryAfter)
		if r.changed(outcome{kind: outcomeThrottled}) {
			logger.Info(ctx, "Dagu Console asked to delay the server report", tag.Interval(wait))
		}
		return wait

	case res.status < http.StatusOK || res.status >= http.StatusMultipleChoices:
		// The license manager acts on rejected activations through its own
		// heartbeat, so the reporter keeps its schedule.
		r.backoff = 0
		r.monitoring.recordRefusal(r.now(), res.status, res.message())
		if r.changed(outcome{kind: outcomeRejected, status: res.status}) {
			logger.Warn(ctx, "Dagu Console rejected the server report",
				slog.Int("status", res.status), slog.Int("protocol", r.protocol()), tag.Error(res.message()))
		}
		return r.jitter(r.interval)

	default:
		r.backoff = 0
		r.cpuFrom = r.cpuBuilt
		var accepted acceptance
		// A body that is not JSON asks for nothing.
		_ = json.Unmarshal(res.body, &accepted)
		r.interval = accepted.interval()
		r.monitoring.recordPause(accepted.runsPausedUntil())
		if accepted.LicenseRefresh {
			r.refreshLicense(ctx)
		}
		r.inventory.accept(creds.ServerID, r.now())
		more := r.events.acknowledge(ctx, accepted.Ack)
		if r.changed(outcome{kind: outcomeAccepted}) {
			logger.Info(ctx, "Reporting server health to Dagu Console", tag.URL(creds.CloudURL))
		}
		if r.events == nil && level.ReportsRuns() && !r.noEventsLogged {
			r.noEventsLogged = true
			logger.Info(ctx, "Reports to Dagu Console carry no DAG runs because the event store is disabled")
		}
		if more {
			return eventCheckInterval
		}
		return r.jitter(r.interval)
	}
}

// refreshLicense checks in for the license, unless it did within
// refreshEvery.
func (r *Reporter) refreshLicense(ctx context.Context) {
	if r.refresh == nil || (!r.refreshedAt.IsZero() && r.now().Sub(r.refreshedAt) < refreshEvery) {
		return
	}
	r.refreshedAt = r.now()
	if err := r.refresh(ctx); err != nil {
		if !r.refreshWarned {
			r.refreshWarned = true
			logger.Warn(ctx, "Failed to check in for the license Dagu Console changed", tag.Error(err))
		}
		return
	}
	r.refreshWarned = false
	logger.Info(ctx, "Checked in for the license Dagu Console changed")
}

// offDue reports whether Dagu Console is still to be told that this server
// no longer reports: the level was read as off, and the last report sent was
// at a level that reports.
func (r *Reporter) offDue() bool {
	return r.level == config.ReportOff && !r.levelWarned && r.reported.Reports()
}

// reportOff tells Dagu Console that this server no longer reports, and
// returns how long to wait before the next report. It sends with ctx, which
// choosing off does not cancel.
func (r *Reporter) reportOff(ctx context.Context, creds license.CloudCredentials) time.Duration {
	res, err := r.send(ctx, creds, config.ReportOff)
	switch {
	case err != nil:
		if ctx.Err() == nil && r.changed(outcome{kind: outcomeUnavailable}) {
			logger.Warn(ctx, warnOff, tag.Error(err))
		}
		return r.jitter(r.nextBackoff())

	case res.status >= http.StatusInternalServerError:
		if r.changed(outcome{kind: outcomeUnavailable}) {
			logger.Warn(ctx, warnOff, slog.Int("status", res.status), tag.Error(res.message()))
		}
		return r.jitter(r.nextBackoff())

	case res.status == http.StatusTooManyRequests:
		r.backoff = 0
		wait := retryAfter(res.retryAfter)
		if r.changed(outcome{kind: outcomeThrottled}) {
			logger.Info(ctx, "Dagu Console asked to delay the server report", tag.Interval(wait))
		}
		return wait

	case res.status < http.StatusOK || res.status >= http.StatusMultipleChoices:
		// Dagu Console would reject it again.
		logger.Warn(ctx, "Dagu Console rejected the server report",
			slog.Int("status", res.status), tag.Error(res.message()))

	default:
		logger.Info(ctx, "Told Dagu Console that this server no longer reports")
	}
	r.backoff = 0
	r.last = outcome{kind: outcomeNone}
	r.setReported(ctx, config.ReportOff)
	return r.jitter(r.interval)
}

// setReported records level as that of the last report sent, saving it when
// it changes so that a restart knows whether reporting stopped unannounced.
func (r *Reporter) setReported(ctx context.Context, level config.ReportLevel) {
	if level == r.reported {
		return
	}
	r.reported = level
	if err := r.monitoring.saveReportedLevel(ctx, level); err != nil {
		logger.Warn(ctx, "Failed to save the level reported to Dagu Console", tag.Error(err))
	}
}

// changed records o as the latest outcome and reports whether it differs from
// the previous one.
func (r *Reporter) changed(o outcome) bool {
	if o == r.last {
		return false
	}
	r.last = o
	return true
}

// nextBackoff doubles the wait after consecutive failures, up to maxBackoff.
func (r *Reporter) nextBackoff() time.Duration {
	r.backoff = min(max(2*r.backoff, initialBackoff), maxBackoff)
	return r.backoff
}

// jitter varies d randomly by up to intervalJitter in either direction.
func (r *Reporter) jitter(d time.Duration) time.Duration {
	return d + time.Duration((2*r.random()-1)*intervalJitter*float64(d))
}

// acceptance is the body of a successful response.
type acceptance struct {
	NextReportSeconds float64 `json:"next_report_seconds"`
	// Ack is the cursor that Dagu Console stored.
	Ack string `json:"ack"`
	// RunsPausedUntil is when Dagu Console stores finished runs again after
	// the workspace reached its daily limit; it is empty when not paused.
	RunsPausedUntil string `json:"runs_paused_until"`
	// LicenseRefresh asks the server to check in for its license now, as
	// after the workspace started a trial.
	LicenseRefresh bool `json:"license_refresh"`
}

// runsPausedUntil returns when storing finished runs resumes, or zero when
// it is not paused or the time is not RFC 3339.
func (a acceptance) runsPausedUntil() time.Time {
	t, err := time.Parse(time.RFC3339, a.RunsPausedUntil)
	if err != nil {
		return time.Time{}
	}
	return t
}

// interval returns the interval the response asks for, within
// [minInterval, maxInterval], or defaultInterval when it asks for none.
func (a acceptance) interval() time.Duration {
	if a.NextReportSeconds <= 0 {
		return defaultInterval
	}
	seconds := min(a.NextReportSeconds, maxInterval.Seconds())
	return max(time.Duration(seconds*float64(time.Second)), minInterval)
}

// retryAfter returns the wait a Retry-After header in seconds asks for, up to
// maxInterval, or defaultRetryAfter when the header is missing or invalid.
func retryAfter(header string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || seconds <= 0 {
		return defaultRetryAfter
	}
	return time.Duration(min(seconds, int(maxInterval/time.Second))) * time.Second
}

// reportRequest is the body of POST /api/v1/servers/report.
type reportRequest struct {
	Protocol  int    `json:"protocol"`
	LicenseID string `json:"license_id"`
	ServerID  string `json:"server_id"`
	// Level is the level the report was sent at. A report at off says that
	// the server no longer reports, and carries nothing else.
	Level config.ReportLevel `json:"level"`
	// SentAt is when the report was built.
	SentAt string `json:"sent_at,omitempty"`
	Health health `json:"health,omitzero"`
	// Finished is set whenever Cursor is; it is empty when the report moves
	// past events that end no run.
	Finished []finishedRun `json:"finished,omitzero"`
	// Active lists the runs in progress, newest first, and ActiveTotal
	// counts them all. Both are left out while the runs are unknown.
	Active      []activeEntry `json:"active,omitzero"`
	ActiveTotal *int          `json:"active_total,omitempty"`
	// Cursor identifies the position after Finished.
	Cursor string     `json:"cursor,omitempty"`
	Gap    *reportGap `json:"gap,omitempty"`
	// Schedules lists the scheduled DAGs and SchedulesTotal counts them all.
	// Both are left out while unknown; an empty list says none is scheduled.
	Schedules      []schedule `json:"schedules,omitzero"`
	SchedulesTotal *int       `json:"schedules_total,omitempty"`
	// ServiceDAGs lists the service DAGs as services and ServiceDAGsTotal
	// counts them all. Both are left out while unknown; an empty list says
	// the server has none.
	ServiceDAGs      *[]serviceDAGEntry `json:"service_dags,omitempty"`
	ServiceDAGsTotal *int               `json:"service_dags_total,omitempty"`
	Audit            *auditReport       `json:"audit,omitempty"`
	// DAGs lists every DAG, up to the limits, and DAGsTotal counts them all.
	// Both are left out while Dagu Console holds the same list, and while
	// the DAGs are unknown; an empty list says the server has none.
	DAGs      []inventoryEntry `json:"dags,omitzero"`
	DAGsTotal *int             `json:"dags_total,omitempty"`
}

// auditReport is what waits to go to Dagu Console at the audit level. The
// figures are left out while unknown, and OldestUnsentAt while nothing waits.
type auditReport struct {
	Level          config.AuditLevel `json:"level"`
	UnsentBytes    *int64            `json:"unsent_bytes,omitempty"`
	OldestUnsentAt string            `json:"oldest_unsent_at,omitempty"`
}

type health struct {
	Version   string           `json:"version"`
	OS        string           `json:"os"`
	Arch      string           `json:"arch"`
	StartedAt string           `json:"started_at"`
	Services  []service        `json:"services,omitempty"`
	Scheduler *schedulerHealth `json:"scheduler,omitempty"`
	// Queues are the queues that hold queued or running runs, up to
	// maxQueues, and QueuesTotal counts them all; both are left out below
	// runs, and while the queues or the runs in progress cannot be read.
	Queues      []queueHealth `json:"queues,omitzero"`
	QueuesTotal *int          `json:"queues_total,omitempty"`
	// RemoteAccess is the highest role calls from Dagu Cloud get, and
	// RemoteApprovals whether they may decide waiting steps. Both are left
	// out while unknown.
	RemoteAccess    config.RemoteAccessLevel `json:"remote_access,omitempty"`
	RemoteApprovals *bool                    `json:"remote_approvals,omitempty"`
	// Resources is the latest sample of the machine's resources, with CPU
	// use since the last accepted report, left out before one is taken.
	Resources *resources `json:"resources,omitempty"`
	// Workers are the distributed workers with a fresh heartbeat, up to
	// maxWorkers, and WorkersTotal counts them all. Both are left out on
	// free monitoring and while the workers are unknown; Workers is also
	// left out below runs.
	Workers      []workerHealth `json:"workers,omitzero"`
	WorkersTotal *int           `json:"workers_total,omitempty"`
}

// resources is a sample of the machine's resources, or its container's when
// that has limits. A part whose reading failed is left out.
type resources struct {
	CPUs           int          `json:"cpus,omitempty"`
	CPULimit       float64      `json:"cpu_limit,omitempty"`
	CPUPercent     *float64     `json:"cpu_percent,omitempty"`
	CPUPeakPercent *float64     `json:"cpu_peak_percent,omitempty"`
	Load           *loadAverage `json:"load,omitempty"`
	Memory         *usage       `json:"memory,omitempty"`
	Disk           *usage       `json:"disk,omitempty"`
	LogDisk        *usage       `json:"log_disk,omitempty"`
}

type loadAverage struct {
	Load1  float64 `json:"load1"`
	Load5  float64 `json:"load5"`
	Load15 float64 `json:"load15"`
}

type usage struct {
	UsedPercent       float64  `json:"used_percent"`
	UsedBytes         uint64   `json:"used_bytes"`
	TotalBytes        uint64   `json:"total_bytes"`
	Limited           bool     `json:"limited,omitempty"`
	InodesUsedPercent *float64 `json:"inodes_used_percent,omitempty"`
}

// resourcesOf is the report's form of sample.
func resourcesOf(sample resource.Sample) *resources {
	r := &resources{CPUs: sample.CPUs, CPULimit: sample.CPULimit, CPUPercent: sample.CPUPercent,
		CPUPeakPercent: sample.CPUPeak}
	if l := sample.Load; l != nil {
		r.Load = &loadAverage{Load1: l.Load1, Load5: l.Load5, Load15: l.Load15}
	}
	r.Memory, r.Disk, r.LogDisk = usageOf(sample.Memory), usageOf(sample.Disk), usageOf(sample.LogDisk)
	return r
}

func usageOf(u *resource.Usage) *usage {
	if u == nil {
		return nil
	}
	return &usage{UsedPercent: u.UsedPercent, UsedBytes: u.UsedBytes, TotalBytes: u.TotalBytes, Limited: u.Limited,
		InodesUsedPercent: u.InodesUsedPercent}
}

type service struct {
	Name      string `json:"name"`
	Instances int    `json:"instances"`
	Standby   int    `json:"standby,omitempty"`
}

type response struct {
	status     int
	retryAfter string
	body       []byte
}

// message returns the explanation in an error response from Dagu Console.
func (r *response) message() string {
	var body struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(r.body, &body) == nil {
		if body.Message != "" {
			return body.Message
		}
		if body.Error != "" {
			return body.Error
		}
	}
	return strings.TrimSpace(string(r.body))
}

// protocol is the report protocol the server speaks.
func (r *Reporter) protocol() int {
	if r.projects != nil {
		return projectsProtocolVersion
	}
	return protocolVersion
}

// send sends a report at level.
func (r *Reporter) send(ctx context.Context, creds license.CloudCredentials, level config.ReportLevel) (*response, error) {
	report := reportRequest{
		Protocol:  r.protocol(),
		LicenseID: creds.LicenseID,
		ServerID:  creds.ServerID,
		Level:     level,
	}
	if level.Reports() {
		now := r.now()
		state, read := r.scheduler.load(ctx)
		report.SentAt = formatTime(now)
		report.Health = health{
			Version:   config.Version,
			OS:        runtime.GOOS,
			Arch:      runtime.GOARCH,
			StartedAt: r.startedAt.UTC().Format(time.RFC3339),
			Services:  r.services(ctx),
			Scheduler: r.scheduler.health(ctx, state, read),
		}
		if r.remote != nil {
			if status, err := r.remote.Status(ctx); err == nil {
				report.Health.RemoteAccess, report.Health.RemoteApprovals = status.Level, &status.Approvals
			}
		}
		// A report that carries no CPU samples leaves the window where it
		// was, whatever an earlier attempt built.
		r.cpuBuilt = r.cpuFrom
		if r.resources != nil && !creds.Free {
			if sample, ok := r.resources.Since(r.cpuFrom); ok {
				report.Health.Resources = resourcesOf(sample)
				if !sample.CPUThrough.IsZero() {
					r.cpuBuilt = sample.CPUThrough
				}
			}
		}
		r.events.fill(ctx, &report)
		if level.ReportsRuns() && r.events.reports() {
			report.Schedules, report.SchedulesTotal = r.readSchedules(ctx, state, read, now)
		}
		if level.ReportsRuns() && r.events.reports() {
			report.ServiceDAGs, report.ServiceDAGsTotal = r.events.serviceDAGs(ctx, level == config.ReportErrors, now)
		}
		if level.ReportsRuns() {
			report.Health.Queues, report.Health.QueuesTotal = r.readQueues(ctx, now)
		}
		if !creds.Free {
			report.Health.Workers, report.Health.WorkersTotal = r.readWorkers(ctx, now, report.Health.Services,
				level.ReportsRuns())
		}
		report.Audit = r.readAudit(ctx)
		// Last, so the DAGs take the room the rest of the report leaves.
		if level.ReportsRuns() && r.events.reports() {
			if err := r.fillInventory(ctx, &report, now); err != nil {
				return nil, fmt.Errorf("failed to marshal report: %w", err)
			}
		} else {
			r.inventory.forget()
		}
	} else {
		r.inventory.forget()
	}
	data, err := json.Marshal(report)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal report: %w", err)
	}
	body, err := gzipped(data)
	if err != nil {
		return nil, fmt.Errorf("failed to compress report: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, creds.CloudURL+reportPath, body)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Authorization", "Bearer "+creds.HeartbeatSecret)
	req.Header.Set("User-Agent", "dagu-oss/"+config.Version)

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		r.monitoring.recordSent(time.Now(), report)
	}

	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	return &response{
		status:     resp.StatusCode,
		retryAfter: resp.Header.Get("Retry-After"),
		body:       answer,
	}, nil
}

// gzipped is data compressed with gzip, as Dagu Console reads a request
// body sent with Content-Encoding: gzip.
func gzipped(data []byte) (*bytes.Buffer, error) {
	var body bytes.Buffer
	zw := gzip.NewWriter(&body)
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return &body, nil
}

// readSchedules lists the scheduled DAGs for a report: those of state, as
// read, while projects are off, and else those of every project, read at
// most every projectSchedulesEvery. It returns nil while they cannot be
// read.
func (r *Reporter) readSchedules(ctx context.Context, state *schedulerstate.State, read bool, now time.Time) ([]schedule, *int) {
	if r.projects == nil {
		if !read {
			return nil, nil
		}
		schedules, total := schedulesOf(state, now)
		return schedules, &total
	}
	if r.scheduleRead.at.IsZero() || now.Sub(r.scheduleRead.at) >= projectSchedulesEvery {
		projects, ok := r.projects()
		if !ok {
			return nil, nil
		}
		listed, ok := readProjectSchedules(ctx, projects, now)
		if !ok {
			return nil, nil
		}
		r.scheduleRead = listed
	}
	// The total is copied, so the report sent keeps its own as the next
	// read replaces this one.
	total := r.scheduleRead.total
	return r.scheduleRead.schedules, &total
}

// readQueues reads the queues for a report, at most every queuesEvery, and
// returns nil while they cannot be read or are not reported.
func (r *Reporter) readQueues(ctx context.Context, now time.Time) ([]queueHealth, *int) {
	if r.queues.Store == nil {
		return nil, nil
	}
	if r.queueRead.at.IsZero() || now.Sub(r.queueRead.at) >= queuesEvery {
		queues := r.queues
		queues.projects = r.projects
		read, ok := queues.read(ctx, now, r.queueRead.checks)
		if !ok {
			return nil, nil
		}
		r.queueRead = read
	}
	// The total is copied, so the report sent keeps its own as the next
	// read replaces this one.
	total := r.queueRead.total
	return r.queueRead.queues, &total
}

// services counts the schedulers holding the scheduler lock, those waiting for
// it, and the registered coordinators. It returns nil when the registry cannot be read.
func (r *Reporter) services(ctx context.Context) []service {
	if r.registry == nil {
		return nil
	}
	schedulers, err := r.registry.GetServiceMembers(ctx, serviceregistry.ServiceNameScheduler)
	if err != nil {
		logger.Debug(ctx, "Failed to read schedulers for the server report", tag.Error(err))
		return nil
	}
	coordinators, err := r.registry.GetServiceMembers(ctx, serviceregistry.ServiceNameCoordinator)
	if err != nil {
		logger.Debug(ctx, "Failed to read coordinators for the server report", tag.Error(err))
		return nil
	}

	activeSchedulers, standbySchedulers := 0, 0
	for _, member := range schedulers {
		switch member.Status {
		case serviceregistry.ServiceStatusActive:
			activeSchedulers++
		case serviceregistry.ServiceStatusInactive:
			standbySchedulers++
		case serviceregistry.ServiceStatusUnknown:
		}
	}
	return []service{
		{Name: string(serviceregistry.ServiceNameScheduler), Instances: activeSchedulers, Standby: standbySchedulers},
		{Name: string(serviceregistry.ServiceNameCoordinator), Instances: len(coordinators)},
	}
}

// readAudit returns the audit level, and what waits to be sent when an audit
// shipper runs in this process.
func (r *Reporter) readAudit(ctx context.Context) *auditReport {
	report := &auditReport{Level: r.audit.Level}
	if report.Level == "" {
		report.Level = config.AuditOff
	}
	if r.audit.Backlog == nil {
		return report
	}
	if unsent, oldest, ok := r.audit.Backlog.Backlog(ctx); ok {
		report.UnsentBytes = &unsent
		if !oldest.IsZero() {
			report.OldestUnsentAt = formatTime(oldest)
		}
	}
	return report
}
