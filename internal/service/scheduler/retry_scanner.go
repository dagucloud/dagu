// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
)

// Between full scans, DAG-run events tell which runs to read: a scan adds
// each top-level run that an event says failed to the scanner's list, and
// reads a listed run only once its retry is due and nothing holds it back,
// such as a suspension of its DAG. The full scan, at start and every
// retryFullScanInterval, replaces the list with what it finds, so a run
// that no event announced, such as one whose events go to another event
// store, waits for it. Without events, or while the list cannot be kept,
// every scan is a full scan.
//
// A listed run is judged from its latest stored status before its retry is
// queued, so the list is only a hint.

const (
	retryScanInterval = 30 * time.Second
	// retryFullScanInterval is how often a scan lists every retry candidate
	// while events are followed. It also bounds how long a run stays listed
	// while its failed status cannot be read, and how soon a scanner that
	// stopped following events tries again.
	retryFullScanInterval = 10 * time.Minute
	// retryListLimit bounds the runs in the list. Above it, every scan lists
	// every candidate until a full scan finds fewer.
	retryListLimit = 10000
)

type retryDecision struct {
	enqueue       bool
	reason        string
	computedDelay time.Duration
	nextRetryAt   time.Time
}

type dagRetryMetadata struct {
	limit       int
	interval    time.Duration
	backoff     float64
	maxInterval time.Duration
}

// RetryScanner periodically discovers failed latest attempts and enqueues
// DAG-level retries once their backoff has elapsed.
type RetryScanner struct {
	dagRunRepository *persis.DAGRunRepository
	queueStore       queuedomain.QueueStore
	processes        queuedomain.RunProcesses
	isSuspended      IsSuspendedFunc
	// isPaused alone holds the retries of a backfill run, which a
	// suspension does not stop.
	isPaused IsPausedFunc
	// isDisabled holds the retries of every run of a disabled DAG.
	isDisabled  IsDisabledFunc
	retryWindow time.Duration
	clock       Clock

	// events is nil when the event store is disabled.
	events dagRunEventReader
	// awaiting lists the runs that await an automatic retry while events
	// are followed. It is nil while every scan lists every candidate.
	awaiting map[ir.DAGRunRef]retryEntry
	// cursor is where the next event read starts while awaiting is set.
	cursor eventstore.DAGRunCursor
	// fullScanAt is when the next scan lists every candidate.
	fullScanAt time.Time
	// followAt is when a full scan may follow events again after the
	// scanner stopped following them.
	followAt time.Time
	// stopped is set once the scanner logged that it stopped following
	// events, until it follows them again.
	stopped bool
	// listLimit bounds awaiting; it is retryListLimit outside tests.
	listLimit int
}

// retryEntry is a listed run: what identifies it beyond its DAG-run ref, and
// when it is read next.
type retryEntry struct {
	// attemptID is the attempt that the event or the full scan saw fail.
	attemptID string
	// due is when the run is read again.
	due time.Time
	// unseenSince is when the scanner began to wait for the failed status of
	// attemptID, which a network file system can show late: when an event
	// announced it, or when a read first found none. It is zero once a read
	// found it.
	unseenSince time.Time
	// hold is what held the retry back at the last read. While it lasts, the
	// run is not read again.
	hold retryHold
}

// retryHold is what holds a run's retry back: the scheduler's pause alone
// for a backfill run, which a suspension does not stop, the suspend flag of
// its DAG for any other run, which a pause sets too, or its DAG being
// disabled. The zero value holds nothing back.
type retryHold struct {
	backfill bool
	flag     string
	disabled bool
}

// retryNext is when a scan reads a failed run again, zero once no automatic
// retry follows the run, and what holds its retry back until then.
type retryNext struct {
	due  time.Time
	hold retryHold
}

func NewRetryScanner(
	dagRunRepository *persis.DAGRunRepository,
	queueStore queuedomain.QueueStore,
	isSuspended IsSuspendedFunc,
	retryWindow time.Duration,
	clock Clock,
) (*RetryScanner, error) {
	if clock == nil {
		clock = time.Now
	}
	if isSuspended == nil {
		isSuspended = func(context.Context, string) (bool, error) { return false, nil }
	}
	return &RetryScanner{
		dagRunRepository: dagRunRepository,
		queueStore:       queueStore,
		isSuspended:      isSuspended,
		retryWindow:      retryWindow,
		clock:            clock,
		listLimit:        retryListLimit,
	}, nil
}

// suspendHold returns what holds the retry of the run of status back while
// its DAG is suspended or the scheduler is paused. dag is the DAG saved with
// the run, or nil.
func suspendHold(status *ir.DAGRunStatus, dag *ir.DAG) retryHold {
	if status.BackfillID != "" {
		return retryHold{backfill: true}
	}
	return retryHold{flag: suspendFlagName(status, dag, "")}
}

// holds reports whether hold holds the retry of the run ref back now.
func (s *RetryScanner) holds(ctx context.Context, ref ir.DAGRunRef, hold retryHold) (bool, error) {
	switch {
	case hold.disabled:
		return s.heldDisabled(ctx, ref, nil), nil
	case hold.backfill:
		if s.isPaused == nil {
			return false, nil
		}
		return s.isPaused(ctx)
	default:
		return isFlagSuspended(ctx, s.isSuspended, hold.flag)
	}
}

// heldDisabled reports whether a due retry must wait because the DAG of the
// run ref is disabled, a backfill run's too. dag is the DAG saved with the
// run, read here when nil. Only a due retry asks, since the answer reads the
// DAG's current definition.
func (s *RetryScanner) heldDisabled(ctx context.Context, ref ir.DAGRunRef, dag *ir.DAG) bool {
	if s.isDisabled == nil {
		return false
	}
	if dag == nil {
		dag = s.savedDAG(ctx, ref)
	}
	if !s.isDisabled(ctx, dag) {
		return false
	}
	logger.Debug(ctx, "Retry scanner skipped DAG run",
		tag.DAG(ref.Name),
		tag.RunID(ref.ID),
		slog.String("skip_reason", "dag_disabled"),
	)
	return true
}

// savedDAG returns the DAG saved with the run ref, or nil when it cannot be
// read.
func (s *RetryScanner) savedDAG(ctx context.Context, ref ir.DAGRunRef) *ir.DAG {
	attempt, err := s.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return nil
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return nil
	}
	return dag
}

func (s *RetryScanner) Start(ctx context.Context) {
	if s == nil || s.retryWindow <= 0 {
		return
	}

	if err := s.scan(ctx); err != nil {
		logger.Error(ctx, "Retry scanner scan failed", tag.Error(err))
	}

	ticker := time.NewTicker(retryScanInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.scan(ctx); err != nil {
				logger.Error(ctx, "Retry scanner scan failed", tag.Error(err))
			}
		}
	}
}

func (s *RetryScanner) scan(ctx context.Context) error {
	now := s.clock().UTC()
	from := persis.NewUTC(now.Add(-s.retryWindow))

	if s.awaiting != nil && now.Before(s.fullScanAt) {
		switch err := s.readEvents(ctx, now); {
		case err != nil:
			s.stopFollowing(ctx, now, "failed to read DAG-run events", err)
		case len(s.awaiting) > s.listLimit:
			s.stopFollowing(ctx, now, "too many runs await a retry", nil)
		default:
			s.retryDue(ctx, now, from)
			return nil
		}
	}
	return s.fullScan(ctx, now, from)
}

// fullScan lists every retry candidate and queues the retries that are due.
// While events are followed, what it lists replaces the list of runs that
// await a retry, and the next scan reads the events recorded since the
// full scan began.
func (s *RetryScanner) fullScan(ctx context.Context, now time.Time, from persis.TimeInUTC) error {
	cursor, follow := s.cursor, s.awaiting != nil
	if !follow && s.events != nil && !now.Before(s.followAt) {
		head, err := s.events.DAGRunHeadCursor(ctx)
		if err != nil {
			s.stopFollowing(ctx, now, "failed to read the DAG-run event cursor", err)
		} else {
			cursor, follow = head, true
		}
	}

	failedRuns, err := s.listFailedRuns(ctx, from)
	if err != nil {
		return err
	}

	var awaiting map[ir.DAGRunRef]retryEntry
	if follow {
		awaiting = s.unseenRuns(now)
	}
	for _, listed := range failedRuns {
		if listed == nil {
			continue
		}
		next, err := s.processFailedRun(ctx, listed, now)
		if err != nil {
			logRetryError(ctx, listed.DAGRun(), err)
		}
		if awaiting == nil {
			continue
		}
		if next.due.IsZero() {
			delete(awaiting, listed.DAGRun())
			continue
		}
		awaiting[listed.DAGRun()] = retryEntry{attemptID: listed.AttemptID, due: next.due, hold: next.hold}
		if len(awaiting) > s.listLimit {
			awaiting = nil
			s.stopFollowing(ctx, now, "too many runs await a retry", nil)
		}
	}
	if awaiting == nil {
		s.awaiting = nil
		return nil
	}
	if s.stopped {
		s.stopped = false
		logger.Info(ctx, "Retry scanner follows DAG-run events again")
	}
	s.awaiting, s.cursor, s.fullScanAt = awaiting, cursor, now.Add(retryFullScanInterval)
	return nil
}

// unseenRuns returns the listed runs whose failed status could not be read
// yet, which the full scan cannot list either, for at most
// retryFullScanInterval since the scanner began to wait for it.
func (s *RetryScanner) unseenRuns(now time.Time) map[ir.DAGRunRef]retryEntry {
	unseen := make(map[ir.DAGRunRef]retryEntry)
	for ref, entry := range s.awaiting {
		if !entry.unseenSince.IsZero() && now.Sub(entry.unseenSince) < retryFullScanInterval {
			unseen[ref] = entry
		}
	}
	return unseen
}

// stopFollowing drops the list, so that every scan lists every candidate
// until a full scan follows events again, no sooner than
// retryFullScanInterval from now. The change is logged once.
func (s *RetryScanner) stopFollowing(ctx context.Context, now time.Time, reason string, err error) {
	s.awaiting = nil
	s.followAt = now.Add(retryFullScanInterval)
	if s.stopped {
		return
	}
	s.stopped = true
	attrs := []slog.Attr{slog.String("reason", reason)}
	if err != nil {
		attrs = append(attrs, tag.Error(err))
	}
	logger.Warn(ctx, "Retry scanner lists every retry candidate at every scan", attrs...)
}

// readEvents lists each top-level run with retries left that an event
// recorded since the last read says failed, due at once: the event does not
// tell when its retry is due. The run's failed status is unseen until a
// read finds it.
func (s *RetryScanner) readEvents(ctx context.Context, now time.Time) error {
	events, cursor, err := s.events.ReadDAGRunEvents(ctx, s.cursor)
	if err != nil {
		return err
	}
	s.cursor = cursor
	for _, event := range events {
		if event.Status != ir.Failed.String() || event.DAGName == "" || event.DAGRunID == "" {
			continue
		}
		if snapshot, err := eventstore.DAGRunSnapshotFromEvent(event); err == nil &&
			(!snapshot.Parent.DAGRunRef().Zero() || snapshot.AutoRetryCount >= snapshot.AutoRetryLimit) {
			continue
		}
		ref := ir.NewDAGRunRef(event.DAGName, event.DAGRunID)
		if entry, ok := s.awaiting[ref]; ok && entry.attemptID == event.AttemptID {
			continue
		}
		s.awaiting[ref] = retryEntry{attemptID: event.AttemptID, due: now, unseenSince: now}
	}
	return nil
}

// retryDue reads each listed run whose retry is due, oldest first, and
// queues the retry while the run still awaits it.
func (s *RetryScanner) retryDue(ctx context.Context, now time.Time, from persis.TimeInUTC) {
	var due []ir.DAGRunRef
	for ref, entry := range s.awaiting {
		if !entry.due.After(now) {
			due = append(due, ref)
		}
	}
	slices.SortFunc(due, func(a, b ir.DAGRunRef) int {
		return cmp.Or(s.awaiting[a].due.Compare(s.awaiting[b].due), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	for _, ref := range due {
		if ctx.Err() != nil {
			return
		}
		if entry, ok := s.retryListed(ctx, ref, s.awaiting[ref], now, from); ok {
			s.awaiting[ref] = entry
		} else {
			delete(s.awaiting, ref)
		}
	}
}

// retryListed judges the listed run ref from its latest stored status, and
// queues its retry when it is due. It returns the entry to keep, and false
// once the run awaits no automatic retry.
func (s *RetryScanner) retryListed(ctx context.Context, ref ir.DAGRunRef, entry retryEntry, now time.Time, from persis.TimeInUTC) (retryEntry, bool) {
	if held, err := s.holds(ctx, ref, entry.hold); err == nil && held {
		return entry, true
	}
	status, err := s.dagRunRepository.LatestRetryStatus(ctx, ref, entry.attemptID, from)
	switch {
	case errors.Is(err, dagrun.ErrDAGRunIDNotFound):
		if entry.unseenSince.IsZero() {
			return entry, false
		}
		// The run that an event announced may not be visible yet.
		return entry.unseen(now)
	case errors.Is(err, dagrun.ErrNoStatusData):
		return entry.unseen(now)
	case err != nil:
		logRetryError(ctx, ref, err)
		entry.due = now
		return entry, true
	case status == nil:
		// A dequeue left the run no automatic retry.
		return entry, false
	case status.Status != ir.Failed:
		if status.AttemptID == entry.attemptID && !status.Status.IsTerminal() {
			return entry.unseen(now)
		}
		return entry, false
	}
	next, err := s.processFailedRun(ctx, status, now)
	if err != nil {
		logRetryError(ctx, ref, err)
	}
	return retryEntry{attemptID: status.AttemptID, due: next.due, hold: next.hold}, !next.due.IsZero()
}

// unseen keeps the entry, read again at the next scan, while its failed
// status cannot be read, for at most retryFullScanInterval since the scanner
// began to wait for it.
func (e retryEntry) unseen(now time.Time) (retryEntry, bool) {
	if e.unseenSince.IsZero() {
		e.unseenSince = now
	}
	e.due = now
	return e, now.Sub(e.unseenSince) < retryFullScanInterval
}

func logRetryError(ctx context.Context, ref ir.DAGRunRef, err error) {
	logger.Error(ctx, "Retry scanner failed to process DAG run",
		tag.DAG(ref.Name),
		tag.RunID(ref.ID),
		tag.Error(err),
	)
}

func (s *RetryScanner) listFailedRuns(ctx context.Context, from persis.TimeInUTC) ([]*ir.DAGRunStatus, error) {
	return s.dagRunRepository.ListRetryCandidates(ctx, from)
}

// processFailedRun queues the retry of a failed run once it is due. It
// returns when the run is read again: when its backoff ends, or now while
// its retry is held back or deferred. It returns zero once no automatic
// retry follows the run, as once its retry is queued.
func (s *RetryScanner) processFailedRun(
	ctx context.Context,
	listed *ir.DAGRunStatus,
	now time.Time,
) (retryNext, error) {
	if listed == nil {
		return retryNext{}, nil
	}
	if metadata, ok := retryMetadataFromStatus(listed); ok {
		return s.processFailedRunFromSummary(ctx, listed, metadata, now)
	}
	return s.processFailedRunLegacy(ctx, listed, now)
}

func (s *RetryScanner) processFailedRunFromSummary(
	ctx context.Context,
	listed *ir.DAGRunStatus,
	metadata dagRetryMetadata,
	now time.Time,
) (retryNext, error) {
	if !listed.Parent.Zero() {
		return retryNext{}, nil
	}
	hold := suspendHold(listed, nil)
	suspended, err := s.holds(ctx, listed.DAGRun(), hold)
	if err != nil {
		return retryNext{due: now}, err
	}
	if suspended {
		logger.Debug(ctx, "Retry scanner skipped DAG run",
			tag.DAG(listed.Name),
			tag.RunID(listed.DAGRunID),
			slog.String("skip_reason", "dag_suspended"),
		)
		return retryNext{due: now, hold: hold}, nil
	}

	decision := s.evaluateRetryDecision(ctx, listed, metadata, now)
	if !decision.enqueue {
		if decision.reason != "" {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(listed.Name),
				tag.RunID(listed.DAGRunID),
				slog.String("skip_reason", decision.reason),
			)
		}
		return retryNext{due: decision.nextRetryAt}, nil
	}
	if s.heldDisabled(ctx, listed.DAGRun(), nil) {
		return retryNext{due: now, hold: retryHold{disabled: true}}, nil
	}

	queued, err := queuedomain.EnqueueRetry(ctx, s.dagRunRepository, s.queueStore, nil, listed, queuedomain.EnqueueRetryOptions{
		AutoRetry: true,
		Processes: s.processes,
	})
	if err != nil {
		if errors.Is(err, queuedomain.ErrRetryDisabled) {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(listed.Name),
				tag.RunID(listed.DAGRunID),
				slog.String("skip_reason", "retry_disabled"),
			)
			return retryNext{}, nil
		}
		if errors.Is(err, queuedomain.ErrAutoRetryUnsettled) {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(listed.Name),
				tag.RunID(listed.DAGRunID),
				slog.String("skip_reason", "unsettled_failure"),
			)
			return retryNext{}, nil
		}
		if errors.Is(err, queuedomain.ErrRetryStaleLatest) {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(listed.Name),
				tag.RunID(listed.DAGRunID),
				slog.String("skip_reason", "stale_latest"),
			)
			return retryNext{}, nil
		}
		return retryNext{due: now}, err
	}
	if !queued {
		return retryNext{due: now}, nil
	}

	logger.Info(ctx, "Retry scanner ensured DAG-level retry is queued",
		tag.DAG(listed.Name),
		tag.RunID(listed.DAGRunID),
		slog.String("next_retry_at", decision.nextRetryAt.Format(time.RFC3339)),
		slog.Duration("computed_delay", decision.computedDelay),
	)
	return retryNext{}, nil
}

func (s *RetryScanner) processFailedRunLegacy(
	ctx context.Context,
	listed *ir.DAGRunStatus,
	now time.Time,
) (retryNext, error) {
	ref := listed.DAGRun()
	attempt, err := s.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return retryNext{due: now}, err
	}

	latestStatus, err := attempt.ReadStatus(ctx)
	if err != nil {
		return retryNext{due: now}, err
	}
	if latestStatus.AttemptID != listed.AttemptID || latestStatus.Status != ir.Failed {
		return retryNext{}, nil
	}
	if !latestStatus.Parent.Zero() {
		return retryNext{}, nil
	}

	dagSnapshot, err := attempt.ReadDAG(ctx)
	if err != nil {
		return retryNext{due: now}, err
	}
	hold := suspendHold(latestStatus, dagSnapshot)
	suspended, err := s.holds(ctx, ref, hold)
	if err != nil {
		return retryNext{due: now}, err
	}
	if suspended {
		logger.Debug(ctx, "Retry scanner skipped DAG run",
			tag.DAG(latestStatus.Name),
			tag.RunID(latestStatus.DAGRunID),
			slog.String("skip_reason", "dag_suspended"),
		)
		return retryNext{due: now, hold: hold}, nil
	}

	metadata, ok := retryMetadataFromDAG(dagSnapshot)
	if !ok {
		logger.Debug(ctx, "Retry scanner skipped DAG run",
			tag.DAG(latestStatus.Name),
			tag.RunID(latestStatus.DAGRunID),
			slog.String("skip_reason", "retry_policy_missing"),
		)
		return retryNext{}, nil
	}

	decision := s.evaluateRetryDecision(ctx, latestStatus, metadata, now)
	if !decision.enqueue {
		if decision.reason != "" {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(latestStatus.Name),
				tag.RunID(latestStatus.DAGRunID),
				slog.String("skip_reason", decision.reason),
			)
		}
		return retryNext{due: decision.nextRetryAt}, nil
	}
	if s.heldDisabled(ctx, ref, dagSnapshot) {
		return retryNext{due: now, hold: retryHold{disabled: true}}, nil
	}

	queued, err := queuedomain.EnqueueRetry(ctx, s.dagRunRepository, s.queueStore, dagSnapshot, latestStatus, queuedomain.EnqueueRetryOptions{
		AutoRetry: true,
		Processes: s.processes,
	})
	if err != nil {
		if errors.Is(err, queuedomain.ErrRetryDisabled) {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(latestStatus.Name),
				tag.RunID(latestStatus.DAGRunID),
				slog.String("skip_reason", "retry_disabled"),
			)
			return retryNext{}, nil
		}
		if errors.Is(err, queuedomain.ErrAutoRetryUnsettled) {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(latestStatus.Name),
				tag.RunID(latestStatus.DAGRunID),
				slog.String("skip_reason", "unsettled_failure"),
			)
			return retryNext{}, nil
		}
		if errors.Is(err, queuedomain.ErrRetryStaleLatest) {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(latestStatus.Name),
				tag.RunID(latestStatus.DAGRunID),
				slog.String("skip_reason", "stale_latest"),
			)
			return retryNext{}, nil
		}
		return retryNext{due: now}, err
	}
	if !queued {
		return retryNext{due: now}, nil
	}

	logger.Info(ctx, "Retry scanner ensured DAG-level retry is queued",
		tag.DAG(latestStatus.Name),
		tag.RunID(latestStatus.DAGRunID),
		slog.String("next_retry_at", decision.nextRetryAt.Format(time.RFC3339)),
		slog.Duration("computed_delay", decision.computedDelay),
	)
	return retryNext{}, nil
}

func (s *RetryScanner) evaluateRetryDecision(
	_ context.Context,
	status *ir.DAGRunStatus,
	metadata dagRetryMetadata,
	now time.Time,
) retryDecision {
	if metadata.limit <= 0 {
		return retryDecision{reason: "retry_policy_missing"}
	}
	if status.HasUnsettledFailure() {
		return retryDecision{reason: "unsettled_failure"}
	}
	if status.AutoRetryCount >= metadata.limit {
		return retryDecision{reason: "retry_exhausted"}
	}

	referenceTime, ok := retryReferenceTime(status)
	if !ok {
		return retryDecision{reason: "missing_retry_reference_time"}
	}

	delay := dagRetryDelay(metadata.interval, metadata.backoff, metadata.maxInterval, status.AutoRetryCount)
	nextRetryAt := referenceTime.Add(delay)
	if now.Before(nextRetryAt) {
		return retryDecision{
			reason:        "backoff_not_elapsed",
			computedDelay: delay,
			nextRetryAt:   nextRetryAt,
		}
	}

	return retryDecision{
		enqueue:       true,
		computedDelay: delay,
		nextRetryAt:   nextRetryAt,
	}
}

func dagRetryDelay(interval time.Duration, backoff float64, maxInterval time.Duration, retryCount int) time.Duration {
	return ir.CalculateBackoffInterval(interval, backoff, maxInterval, retryCount)
}

func retryReferenceTime(status *ir.DAGRunStatus) (time.Time, bool) {
	if status == nil {
		return time.Time{}, false
	}
	if finishedAt, ok := parseRFC3339(status.FinishedAt); ok {
		return finishedAt, true
	}
	if status.CreatedAt > 0 {
		return time.UnixMilli(status.CreatedAt).UTC(), true
	}
	if startedAt, ok := parseRFC3339(status.StartedAt); ok {
		return startedAt, true
	}
	return time.Time{}, false
}

func parseRFC3339(val string) (time.Time, bool) {
	if val == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339, val)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

func retryMetadataFromStatus(status *ir.DAGRunStatus) (dagRetryMetadata, bool) {
	if status == nil || status.ProcGroup == "" {
		return dagRetryMetadata{}, false
	}
	return dagRetryMetadata{
		limit:       status.AutoRetryLimit,
		interval:    status.AutoRetryInterval,
		backoff:     status.AutoRetryBackoff,
		maxInterval: status.AutoRetryMaxInterval,
	}, true
}

func retryMetadataFromDAG(dag *ir.DAG) (dagRetryMetadata, bool) {
	if dag == nil || dag.RetryPolicy == nil {
		return dagRetryMetadata{}, false
	}
	return dagRetryMetadata{
		limit:       dag.RetryPolicy.Limit,
		interval:    dag.RetryPolicy.Interval,
		backoff:     dag.RetryPolicy.Backoff,
		maxInterval: dag.RetryPolicy.MaxInterval,
	}, true
}
