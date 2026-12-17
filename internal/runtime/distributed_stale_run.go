// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const (
	defaultStaleWorkerHeartbeatThreshold = 30 * time.Second
	staleLeaseCleanupTimeout             = 250 * time.Millisecond
)

// StaleRunRepairConfig provides the stores, thresholds, and clock used to
// confirm and repair stale remote runs.
type StaleRunRepairConfig struct {
	DAGRunRepository              *persis.DAGRunRepository
	DAGRunLeaseStore              dispatch.DAGRunLeaseStore
	WorkerHeartbeatStore          dispatch.WorkerHeartbeatStore
	StaleLeaseThreshold           time.Duration
	StaleWorkerHeartbeatThreshold time.Duration
	Now                           func() time.Time
	ExpectedLease                 *dispatch.DAGRunLease
	Project                       dispatch.ProjectScope
	BeforeWrite                   func()
	AfterWrite                    func(*ir.DAGRunStatus)
}

// RepairStaleRemoteRun marks an active remote run failed only when both the
// claim lease and worker evidence confirm that its execution claim is gone.
func RepairStaleRemoteRun(
	ctx context.Context,
	cfg StaleRunRepairConfig,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
	fallbackWorkerID string,
) (*ir.DAGRunStatus, bool, error) {
	if status == nil || cfg.DAGRunRepository == nil || cfg.DAGRunLeaseStore == nil {
		return status, false, nil
	}

	workerID, ok := remoteWorkerIDForStatus(status, fallbackWorkerID)
	if status.Status == ir.Failed && status.WorkerID == "" {
		// Recovery before the first report records the worker in the
		// failure reason, not in the original queued status.
		workerID, ok = fallbackWorkerID, dispatch.IsRemoteWorkerID(fallbackWorkerID)
	}
	cleanup := status.Status == ir.Failed && status.Error == dispatch.DistributedLeaseExpiredReason(workerID)
	if !ok || (!cleanup && !statusRepairable(status.Status)) {
		return status, false, nil
	}

	attemptID := status.AttemptID
	if attemptID == "" {
		attemptID = fallbackAttemptID
	}
	if attemptID == "" {
		return status, false, nil
	}

	attemptKey := dispatch.AttemptKeyForStatus(status, attemptID)
	if attemptKey == "" {
		return status, false, nil
	}

	now := time.Now().UTC()
	if cfg.Now != nil {
		now = cfg.Now().UTC()
	}

	claimKey := status.EffectiveClaimKey()
	if claimKey == "" {
		claimKey = attemptKey
	}
	lease, err := cfg.DAGRunLeaseStore.Get(ctx, claimKey)
	if err != nil && !errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		return status, false, err
	}
	if cfg.ExpectedLease != nil && (lease == nil || *lease != *cfg.ExpectedLease) {
		return status, false, nil
	}
	if cleanup {
		// A previous read committed the failure but may have run out of
		// time removing its fence. Never remove a parent or a new claim.
		if claimKey == attemptKey && lease != nil && lease.Reaping && lease.Project == cfg.Project &&
			lease.MatchesClaim(claimKey, workerID) && dispatch.LeaseIdentityMatchesStatus(lease, status, attemptID) &&
			lease.ClaimToken == status.ClaimToken &&
			(lease.QueuedAt == status.RetryExecution().QueuedAt || (lease.QueuedAt == "" && lease.ClaimToken != "")) {
			return status, false, deleteFencedLease(ctx, cfg.DAGRunLeaseStore, *lease)
		}
		return status, false, nil
	}
	// A queued retry has no token until its worker reports. Only a lease
	// naming that admission can prove it was actually claimed.
	queuedAt := status.RetryExecution().QueuedAt
	if status.Status == ir.Queued && queuedAt != "" && status.ClaimToken == "" &&
		(lease == nil || lease.QueuedAt != queuedAt) {
		return status, false, nil
	}
	if lease != nil {
		if lease.Project != cfg.Project || !lease.MatchesClaim(claimKey, workerID) ||
			lease.IsFresh(now, staleLeaseThresholdOrDefault(cfg.StaleLeaseThreshold)) {
			return status, false, nil
		}
		if status.ClaimToken != "" && lease.ClaimToken != status.ClaimToken {
			return status, false, nil
		}
		if claimKey == attemptKey {
			if !dispatch.LeaseIdentityMatchesStatus(lease, status, attemptID) {
				return status, false, nil
			}
		}
	}

	// A heartbeat can veto a new fence, but cannot revive a sealed claim.
	// On resume we still compare the retry source and the exact fence below.
	resuming := lease != nil && lease.Reaping
	if !resuming {
		live, err := workerConfirmsClaim(ctx, cfg, status, workerID, attemptKey, claimKey, now)
		if err != nil || live {
			return status, false, err
		}
	}
	var fenced *dispatch.DAGRunLease
	reason := dispatch.DistributedLeaseExpiredReason(workerID)
	currentStatus, swapped, err := cfg.DAGRunRepository.CompareAndSwapLatestAttemptStatus(
		ctx, status.DAGRun(), attemptID, status.Status,
		func(current *ir.DAGRunStatus) error {
			if !current.SameRetrySource(*status) || current.ClaimToken != status.ClaimToken ||
				current.EffectiveClaimKey() != status.EffectiveClaimKey() || current.WorkerID != status.WorkerID {
				return errRecoveryMoved
			}
			if !resuming {
				live, err := workerConfirmsClaim(ctx, cfg, current, workerID, attemptKey, claimKey, now)
				if err != nil {
					return err
				}
				if live {
					return errRecoveryMoved
				}
			}
			candidate := dispatch.DAGRunLease{
				AttemptKey: claimKey, DAGRun: current.DAGRun(), Root: current.Root, AttemptID: attemptID,
				WorkerID: workerID, ClaimToken: current.ClaimToken, QueuedAt: current.RetryExecution().QueuedAt, Project: cfg.Project,
			}
			if lease != nil || claimKey == attemptKey {
				var err error
				fenced, err = cfg.DAGRunLeaseStore.FenceForRecovery(ctx, lease, candidate)
				if err != nil {
					return err
				}
				if fenced == nil {
					return errRecoveryMoved
				}
			} else {
				// An inline child must not replace its missing parent's lease.
				if _, err := cfg.DAGRunLeaseStore.Get(ctx, claimKey); err == nil {
					return errRecoveryMoved
				} else if !errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
					return err
				}
			}
			if cfg.BeforeWrite != nil {
				cfg.BeforeWrite()
			}
			// A queued attempt may never have received its first report.
			// Keep the fenced token so a later read can finish cleanup
			// without mistaking another claim for this one.
			if fenced != nil && claimKey == attemptKey {
				current.ClaimToken = fenced.ClaimToken
			}
			markActiveStatusFailed(current, reason, now)
			return nil
		}, persis.DAGRunCompareAndSwapOptions{
			RootDAGRun: status.Root, ExpectedAttemptKey: attemptKey,
			AfterWrite: cfg.AfterWrite,
		},
	)
	if errors.Is(err, errRecoveryMoved) {
		return status, false, nil
	}
	if err != nil || !swapped {
		if currentStatus != nil {
			return currentStatus, false, err
		}
		return status, false, err
	}
	// Deletion can run after another coordinator has begun the next round.
	// Compare the exact fenced record, including its heartbeat revision.
	if fenced != nil && claimKey == attemptKey {
		err = deleteFencedLease(ctx, cfg.DAGRunLeaseStore, *fenced)
	}
	return currentStatus, true, err
}

func deleteFencedLease(ctx context.Context, leases dispatch.DAGRunLeaseStore, fenced dispatch.DAGRunLease) error {
	// Detach from a disconnect after commit, but don't extend a shorter
	// foreground read deadline (for example an MCP wait).
	deadline := time.Now().Add(staleLeaseCleanupTimeout)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	cleanupCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	return leases.DeleteSnapshot(cleanupCtx, fenced)
}

var errRecoveryMoved = errors.New("distributed execution or lease moved on")

func workerConfirmsClaim(ctx context.Context, cfg StaleRunRepairConfig, status *ir.DAGRunStatus, workerID, attemptKey, claimKey string, now time.Time) (bool, error) {
	if cfg.WorkerHeartbeatStore == nil {
		return false, nil
	}
	record, err := cfg.WorkerHeartbeatStore.Get(ctx, workerID)
	if errors.Is(err, dispatch.ErrWorkerHeartbeatNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return workerHeartbeatFresh(record, now, staleWorkerHeartbeatThresholdOrDefault(cfg.StaleWorkerHeartbeatThreshold)) &&
		(record.Stats == nil || workerReportsClaim(record, status, attemptKey, claimKey)), nil
}

func remoteWorkerIDForStatus(status *ir.DAGRunStatus, fallbackWorkerID string) (string, bool) {
	if status == nil {
		return "", false
	}
	if dispatch.IsRemoteWorkerID(status.WorkerID) {
		return status.WorkerID, true
	}
	if status.WorkerID != "" {
		return "", false
	}
	if status.Status != ir.Queued && status.Status != ir.NotStarted {
		return "", false
	}
	if !dispatch.IsRemoteWorkerID(fallbackWorkerID) {
		return "", false
	}
	return fallbackWorkerID, true
}

func statusRepairable(status ir.Status) bool {
	return status == ir.Running || status == ir.Queued || status == ir.NotStarted
}

func workerHeartbeatFresh(record *dispatch.WorkerHeartbeatRecord, now time.Time, threshold time.Duration) bool {
	if record == nil || record.LastHeartbeatAt == 0 || threshold <= 0 {
		return false
	}
	return now.Sub(record.LastHeartbeatTime()) < threshold
}

func workerReportsClaim(record *dispatch.WorkerHeartbeatRecord, status *ir.DAGRunStatus, attemptKey, claimKey string) bool {
	if record == nil || record.Stats == nil {
		return false
	}

	for _, task := range record.Stats.RunningTasks {
		if task == nil {
			continue
		}
		if task.AttemptKey != "" && task.AttemptKey == claimKey {
			return true
		}
		if task.AttemptKey == "" && claimKey == attemptKey && task.DAGRunID == status.DAGRunID && task.DAGName == status.Name {
			return true
		}
	}

	return false
}

func staleLeaseThresholdOrDefault(threshold time.Duration) time.Duration {
	if threshold <= 0 {
		return dagrun.DefaultStaleLeaseThreshold
	}
	return threshold
}

func staleWorkerHeartbeatThresholdOrDefault(threshold time.Duration) time.Duration {
	if threshold <= 0 {
		return defaultStaleWorkerHeartbeatThreshold
	}
	return threshold
}
