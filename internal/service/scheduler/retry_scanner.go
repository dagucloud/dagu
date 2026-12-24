// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
)

const (
	retryScanInterval = 30 * time.Second
	// retryFullScanInterval is how often a scan lists every retry candidate
	// rather than only the runs marked for retry. Only the full scan finds a
	// candidate whose marker write failed or whose writer marks no run.
	retryFullScanInterval = 10 * time.Minute
	// retryMarkedScansPerFullScan is how many scans list only the marked runs
	// between two full scans.
	retryMarkedScansPerFullScan = int(retryFullScanInterval/retryScanInterval) - 1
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

	// markedScansLeft is how many scans list only the marked runs before the
	// next full scan. It is 0 until a full scan succeeds.
	markedScansLeft int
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
	}, nil
}

// held reports whether a run's retry must wait: a backfill run's while the
// scheduler is paused, any other run's while its DAG is suspended or the
// scheduler is paused.
func (s *RetryScanner) held(ctx context.Context, status *ir.DAGRunStatus, dag *ir.DAG) (bool, error) {
	if status.BackfillID != "" {
		if s.isPaused == nil {
			return false, nil
		}
		return s.isPaused(ctx)
	}
	return isSuspendedRun(ctx, s.isSuspended, status, dag)
}

// heldDisabled reports whether a due retry must wait because the DAG of the
// run is disabled, a backfill run's too. dag is the DAG saved with the run,
// read here when nil. Only a due retry asks, since the answer reads the
// DAG's current definition.
func (s *RetryScanner) heldDisabled(ctx context.Context, status *ir.DAGRunStatus, dag *ir.DAG) bool {
	if s.isDisabled == nil {
		return false
	}
	if dag == nil {
		dag = s.savedDAG(ctx, status)
	}
	if !s.isDisabled(ctx, dag) {
		return false
	}
	logger.Debug(ctx, "Retry scanner skipped DAG run",
		tag.DAG(status.Name),
		tag.RunID(status.DAGRunID),
		slog.String("skip_reason", "dag_disabled"),
	)
	return true
}

// savedDAG returns the DAG saved with the run of status, or nil when it
// cannot be read.
func (s *RetryScanner) savedDAG(ctx context.Context, status *ir.DAGRunStatus) *ir.DAG {
	attempt, err := s.dagRunRepository.FindAttempt(ctx, status.DAGRun())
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

	failedRuns, err := s.listFailedRuns(ctx, from)
	if err != nil {
		return err
	}

	for _, listed := range failedRuns {
		if listed == nil {
			continue
		}
		if err := s.processFailedRun(ctx, listed, now); err != nil {
			logger.Error(ctx, "Retry scanner failed to process DAG run",
				tag.DAG(listed.Name),
				tag.RunID(listed.DAGRunID),
				tag.Error(err),
			)
		}
	}
	return nil
}

func (s *RetryScanner) listFailedRuns(ctx context.Context, from persis.TimeInUTC) ([]*ir.DAGRunStatus, error) {
	if s.markedScansLeft > 0 {
		s.markedScansLeft--
		runs, err := s.dagRunRepository.ListMarkedRetryCandidates(ctx, from)
		if err == nil {
			return runs, nil
		}
		logger.Warn(ctx, "Failed to list runs marked for retry; listing every candidate", tag.Error(err))
	}
	runs, err := s.dagRunRepository.ListRetryCandidates(ctx, from)
	if err == nil {
		s.markedScansLeft = retryMarkedScansPerFullScan
	}
	return runs, err
}

func (s *RetryScanner) processFailedRun(
	ctx context.Context,
	listed *ir.DAGRunStatus,
	now time.Time,
) error {
	if listed == nil {
		return nil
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
) error {
	if !listed.Parent.Zero() {
		return nil
	}
	suspended, err := s.held(ctx, listed, nil)
	if err != nil {
		return err
	}
	if suspended {
		logger.Debug(ctx, "Retry scanner skipped DAG run",
			tag.DAG(listed.Name),
			tag.RunID(listed.DAGRunID),
			slog.String("skip_reason", "dag_suspended"),
		)
		return nil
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
		return nil
	}
	if s.heldDisabled(ctx, listed, nil) {
		return nil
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
			return nil
		}
		if errors.Is(err, queuedomain.ErrAutoRetryUnsettled) {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(listed.Name),
				tag.RunID(listed.DAGRunID),
				slog.String("skip_reason", "unsettled_failure"),
			)
			return nil
		}
		if errors.Is(err, queuedomain.ErrRetryStaleLatest) {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(listed.Name),
				tag.RunID(listed.DAGRunID),
				slog.String("skip_reason", "stale_latest"),
			)
			return nil
		}
		return err
	}
	if !queued {
		return nil
	}

	logger.Info(ctx, "Retry scanner ensured DAG-level retry is queued",
		tag.DAG(listed.Name),
		tag.RunID(listed.DAGRunID),
		slog.String("next_retry_at", decision.nextRetryAt.Format(time.RFC3339)),
		slog.Duration("computed_delay", decision.computedDelay),
	)
	return nil
}

func (s *RetryScanner) processFailedRunLegacy(
	ctx context.Context,
	listed *ir.DAGRunStatus,
	now time.Time,
) error {
	ref := listed.DAGRun()
	attempt, err := s.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return err
	}

	latestStatus, err := attempt.ReadStatus(ctx)
	if err != nil {
		return err
	}
	if latestStatus.AttemptID != listed.AttemptID || latestStatus.Status != ir.Failed {
		return nil
	}
	if !latestStatus.Parent.Zero() {
		return nil
	}

	dagSnapshot, err := attempt.ReadDAG(ctx)
	if err != nil {
		return err
	}
	suspended, err := s.held(ctx, latestStatus, dagSnapshot)
	if err != nil {
		return err
	}
	if suspended {
		logger.Debug(ctx, "Retry scanner skipped DAG run",
			tag.DAG(latestStatus.Name),
			tag.RunID(latestStatus.DAGRunID),
			slog.String("skip_reason", "dag_suspended"),
		)
		return nil
	}

	metadata, ok := retryMetadataFromDAG(dagSnapshot)
	if !ok {
		logger.Debug(ctx, "Retry scanner skipped DAG run",
			tag.DAG(latestStatus.Name),
			tag.RunID(latestStatus.DAGRunID),
			slog.String("skip_reason", "retry_policy_missing"),
		)
		return nil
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
		return nil
	}
	if s.heldDisabled(ctx, latestStatus, dagSnapshot) {
		return nil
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
			return nil
		}
		if errors.Is(err, queuedomain.ErrAutoRetryUnsettled) {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(latestStatus.Name),
				tag.RunID(latestStatus.DAGRunID),
				slog.String("skip_reason", "unsettled_failure"),
			)
			return nil
		}
		if errors.Is(err, queuedomain.ErrRetryStaleLatest) {
			logger.Debug(ctx, "Retry scanner skipped DAG run",
				tag.DAG(latestStatus.Name),
				tag.RunID(latestStatus.DAGRunID),
				slog.String("skip_reason", "stale_latest"),
			)
			return nil
		}
		return err
	}
	if !queued {
		return nil
	}

	logger.Info(ctx, "Retry scanner ensured DAG-level retry is queued",
		tag.DAG(latestStatus.Name),
		tag.RunID(latestStatus.DAGRunID),
		slog.String("next_retry_at", decision.nextRetryAt.Format(time.RFC3339)),
		slog.Duration("computed_delay", decision.computedDelay),
	)
	return nil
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
