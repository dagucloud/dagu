// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/google/uuid"
)

// ErrRetryStaleLatest indicates the caller tried to retry a non-latest attempt.
var ErrRetryStaleLatest = errors.New("retry target is no longer the latest attempt")

// ErrRetryDisabled indicates the run is terminal and does not accept retries.
var ErrRetryDisabled = errors.New("this run cannot be retried; start a new run instead")

// ErrAutoRetryUnsettled indicates an automatic DAG-level retry was refused
// because a failed step left an unconfirmed action unsettled. Manual retries
// remain allowed.
var ErrAutoRetryUnsettled = errors.New("automatic retry skipped: failed step is unsettled")

var errRetryAdmissionExists = errors.New("retry admission item already exists")

// CheckRetryable returns ErrRetryDisabled for a terminal run that disables
// retries. Active runs, such as one waiting for a human task, pass.
func CheckRetryable(status *ir.DAGRunStatus) error {
	if status != nil && status.RetryDisabled && status.Status.IsTerminal() {
		return ErrRetryDisabled
	}
	return nil
}

const (
	retryEnqueueRollbackTimeout = 10 * time.Second
	sourceReleaseTimeout        = 2 * time.Second
	sourceReleasePollInterval   = 25 * time.Millisecond
)

// RetryAdmission is an accepted retry of a specific run checkpoint.
type RetryAdmission struct {
	// Status is the accepted checkpoint for the retry. Callers must not mutate it.
	Status *ir.DAGRunStatus

	repository *persis.DAGRunRepository
	root       ir.DAGRunRef
	original   ir.DAGRunStatus
	queued     ir.DAGRunStatus
	// rollbackGuard, when set, runs inside the rollback CAS lock to refuse
	// reverting an admission whose queue item already exists.
	rollbackGuard func(context.Context, *ir.DAGRunStatus) error
}

// Rollback restores the checkpoint only if this admission still owns the run.
func (a *RetryAdmission) Rollback(ctx context.Context) error {
	root := a.root
	if root.Zero() {
		root = a.queued.DAGRun()
	}
	return rollbackQueuedRetry(ctx, a.repository, a.queued.DAGRun(), root, &a.queued, &a.original, a.rollbackGuard)
}

// RunProcesses reports whether the execution that recorded an attempt still
// owns its dag-run.
type RunProcesses interface {
	IsAttemptAlive(ctx context.Context, procGroup string, dagRun ir.DAGRunRef, attemptID string) (bool, error)
}

// EnqueueRetryOptions configure a retry enqueue.
type EnqueueRetryOptions struct {
	// RootDAGRun identifies the root storage tree when admitting a child
	// attempt. Empty preserves root DAG-run behavior.
	RootDAGRun ir.DAGRunRef
	// AdmissionGuard checks related checkpoints under the run tree lock
	// before this retry is admitted. It must not acquire that lock again.
	AdmissionGuard func(context.Context, *ir.DAGRunStatus) error
	// BeforePublish runs immediately before publishing a queue item,
	// including recovery of an earlier unpublished admission.
	BeforePublish func() error
	// Resume preserves partially succeeded nodes and completed manual gates in
	// a checkpoint resume. Ordinary retries leave this false.
	Resume bool
	// Restore marks a retry of an operator-restored checkpoint, including a root resuming a child.
	Restore bool
	// AutoRetry marks scheduler-issued DAG auto-retries. These consume the
	// DAG-level retry budget at enqueue time.
	AutoRetry bool
	// TriggerActor replaces the attributable actor for a user-issued retry.
	// Nil preserves the actor already recorded on the run.
	TriggerActor *string
	// Processes verifies that the execution which produced the status released
	// the run. User retries wait briefly; automatic retries defer immediately.
	// Nil skips the check.
	Processes RunProcesses
}

// WaitForAttemptRelease waits for a terminal attempt's closing write and
// process lease to finish before its checkpoint is changed.
func WaitForAttemptRelease(ctx context.Context, processes RunProcesses, dag *ir.DAG, status *ir.DAGRunStatus) error {
	_, err := awaitSourceRelease(ctx, processes, dag, status, true)
	return err
}

// Settle waits until the attempt that recorded a waiting status has
// finalized it, and returns the status it finalized. A local attempt is
// finalized once its process has exited. It waits at most timeout, checking
// every poll.
func Settle(
	ctx context.Context,
	processes RunProcesses,
	attempt dagrun.Attempt,
	status *ir.DAGRunStatus,
	timeout, poll time.Duration,
) (*ir.DAGRunStatus, error) {
	if status == nil {
		return nil, errors.New("status to settle is nil")
	}
	if status.Status != ir.Waiting || status.AttemptID == "" {
		return status, nil
	}
	if attempt == nil {
		return nil, errors.New("attempt to settle is nil")
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	pause := func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("DAG-run attempt %s did not finish within %s", status.AttemptID, timeout)
		case <-ticker.C:
			return nil
		}
	}
	if !dispatch.IsRemoteWorkerID(status.WorkerID) {
		if processes == nil {
			return nil, errors.New("process store is unavailable")
		}
		dag, err := attempt.ReadDAG(ctx)
		if err != nil {
			return nil, fmt.Errorf("read DAG: %w", err)
		}
		for {
			alive, err := processes.IsAttemptAlive(ctx, dag.ProcGroup(), status.DAGRun(), status.AttemptID)
			if err != nil {
				return nil, fmt.Errorf("check attempt liveness: %w", err)
			}
			if !alive {
				break
			}
			if err := pause(); err != nil {
				return nil, err
			}
		}
	}
	for {
		latest, err := attempt.ReadStatus(ctx)
		if err != nil {
			return nil, fmt.Errorf("reload status: %w", err)
		}
		if latest == nil {
			return nil, errors.New("reloaded status is nil")
		}
		if latest.Status != ir.Waiting || latest.AttemptID != status.AttemptID || latest.FinishedAt != "" {
			return latest, nil
		}
		if err := pause(); err != nil {
			return nil, err
		}
	}
}

// awaitSourceRelease reports whether the execution that recorded status has
// released the dag-run. Its final write could otherwise overwrite the queued
// state. Automatic retries can defer to the next scan instead of polling.
func awaitSourceRelease(
	ctx context.Context,
	processes RunProcesses,
	dag *ir.DAG,
	status *ir.DAGRunStatus,
	waitForRelease bool,
) (bool, error) {
	procGroup := retryProcGroup(dag, status)
	if processes == nil || procGroup == "" || status.AttemptID == "" {
		return true, nil
	}
	// Only a finished run has a closing write left to land.
	if status.Status == ir.NotStarted || status.Status.IsActive() {
		return true, nil
	}
	dagRun := status.DAGRun()
	if dagRun.ID == "" {
		return true, nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, sourceReleaseTimeout)
	defer cancel()
	alive, err := processes.IsAttemptAlive(waitCtx, procGroup, dagRun, status.AttemptID)
	if err != nil {
		return false, fmt.Errorf("check whether previous dag-run %s is still finalizing: %w", dagRun, err)
	}
	if !alive {
		return true, nil
	}
	if !waitForRelease {
		return false, nil
	}

	ticker := time.NewTicker(sourceReleasePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-waitCtx.Done():
			return false, fmt.Errorf("previous dag-run %s is still finalizing: %w", dagRun, waitCtx.Err())
		case <-ticker.C:
		}
		alive, err = processes.IsAttemptAlive(waitCtx, procGroup, dagRun, status.AttemptID)
		if err != nil {
			return false, fmt.Errorf("check whether previous dag-run %s is still finalizing: %w", dagRun, err)
		}
		if !alive {
			return true, nil
		}
	}
}

// EnqueueRetry queues a DAG run for retry and records its Queued status.
// It restores the previous status if enqueueing fails and reports whether this
// call added the queue item.
func EnqueueRetry(
	ctx context.Context,
	dagRunRepository *persis.DAGRunRepository,
	queueStore QueueStore,
	dag *ir.DAG,
	status *ir.DAGRunStatus,
	opts EnqueueRetryOptions,
) (bool, error) {
	if queueStore == nil {
		return false, errors.New("enqueue retry: queue store is not configured")
	}
	admissionStore, recoverable := queueStore.(RetryAdmissionStore)
	recoverable = recoverable && opts.Resume
	admission, err := prepareRetry(ctx, dagRunRepository, dag, status, opts, recoverable)
	if err != nil {
		return false, err
	}
	if recoverable {
		target := status
		if admission != nil {
			target = admission.Status
			admission.rollbackGuard = func(guardCtx context.Context, latest *ir.DAGRunStatus) error {
				name := retryProcGroup(dag, latest)
				if name == "" {
					return nil
				}
				state, err := admissionStore.RetryAdmissionState(guardCtx, name, PriorityOf(latest), latest.DAGRun(), resumeAdmissionIdentity(latest))
				if err != nil {
					return fmt.Errorf("check retry admission before rollback: %w", err)
				}
				switch state {
				case RetryAdmissionAbsent:
					return nil
				case RetryAdmissionIndexed:
					return ErrRetryStaleLatest
				case RetryAdmissionPresent:
					return errRetryAdmissionExists
				default:
					return nil
				}
			}
		}
		queued, enqueueErr := ensureResumeAdmission(ctx, dagRunRepository, admissionStore, dag, target, opts)
		if enqueueErr == nil {
			return queued, nil
		}
		if admission != nil {
			if rollbackErr := admission.Rollback(ctx); rollbackErr != nil {
				return false, fmt.Errorf("enqueue retry: %w; rollback queued retry status: %w", enqueueErr, rollbackErr)
			}
		}
		return false, fmt.Errorf("enqueue retry: %w", enqueueErr)
	}
	if admission == nil {
		return false, nil
	}
	var enqueueErr error
	if procGroup := retryProcGroup(dag, admission.Status); procGroup == "" {
		enqueueErr = errors.New("proc group is empty")
	} else {
		if opts.BeforePublish != nil {
			enqueueErr = opts.BeforePublish()
		}
		if enqueueErr == nil {
			enqueueErr = queueStore.Enqueue(ctx, procGroup, PriorityOf(admission.Status), admission.Status.DAGRun())
		}
	}
	if enqueueErr == nil {
		if opts.Restore {
			return true, dagRunRepository.FollowRestoration(ctx, admission.Status)
		}
		return true, nil
	}
	if rollbackErr := admission.Rollback(ctx); rollbackErr != nil {
		return false, fmt.Errorf("enqueue retry: %w; rollback queued retry status: %w", enqueueErr, rollbackErr)
	}
	return false, fmt.Errorf("enqueue retry: %w", enqueueErr)
}

// PrepareRetry accepts a retry only while the caller's attempt and status still
// match. It returns nil for an already accepted retry or a deferred auto-retry.
// The caller must queue or dispatch the admission, or roll it back on failure.
func PrepareRetry(
	ctx context.Context,
	dagRunRepository *persis.DAGRunRepository,
	dag *ir.DAG,
	status *ir.DAGRunStatus,
	opts EnqueueRetryOptions,
) (*RetryAdmission, error) {
	return prepareRetry(ctx, dagRunRepository, dag, status, opts, false)
}

func prepareRetry(
	ctx context.Context,
	dagRunRepository *persis.DAGRunRepository,
	dag *ir.DAG,
	status *ir.DAGRunStatus,
	opts EnqueueRetryOptions,
	recoverable bool,
) (*RetryAdmission, error) {
	if dagRunRepository == nil {
		return nil, errors.New("enqueue retry: DAG-run repository is not configured")
	}
	if status == nil {
		return nil, errors.New("enqueue retry: DAG-run status is nil")
	}
	if err := CheckRetryable(status); err != nil {
		return nil, err
	}
	if opts.AutoRetry && (status.HasUnsettledFailure() || status.RestorationPending) {
		return nil, ErrAutoRetryUnsettled
	}
	if status.Status == ir.Queued {
		return nil, nil
	}
	released, err := awaitSourceRelease(ctx, opts.Processes, dag, status, !opts.AutoRetry)
	if err != nil {
		return nil, fmt.Errorf("enqueue retry: %w", err)
	}
	if !released {
		return nil, nil
	}

	dagRun := status.DAGRun()
	var originalStatus *ir.DAGRunStatus
	updatedStatus, swapped, err := dagRunRepository.CompareAndSwapLatestAttemptStatus(
		ctx,
		dagRun,
		status.AttemptID,
		status.Status,
		func(latest *ir.DAGRunStatus) error {
			if opts.Restore && (!status.SameExecutionCheckpoint(latest) ||
				status.RestorationPending != latest.RestorationPending) {
				return ErrRetryStaleLatest
			}
			if opts.AdmissionGuard != nil {
				if err := opts.AdmissionGuard(ctx, latest); err != nil {
					return err
				}
			}
			// The caller's status may be a summary without the attribute or nodes.
			if err := CheckRetryable(latest); err != nil {
				return err
			}
			if opts.AutoRetry && (latest.HasUnsettledFailure() || latest.RestorationPending) {
				return ErrAutoRetryUnsettled
			}
			snapshot := *latest
			originalStatus = &snapshot
			now := time.Now()
			latest.Status = ir.Queued
			latest.QueuedAt = nextRetryQueuedAt(latest.QueuedAt, now)
			latest.Conditions = nil
			// The queued attempt belongs to no process or worker until the next
			// execution claims it; a stale owner would make it look abandoned.
			latest.WorkerID = ""
			latest.PID = 0
			latest.PIDStartedAt = 0
			latest.LeaseAt = 0
			latest.TriggerType = ir.TriggerTypeRetry
			latest.Resume = opts.Resume
			latest.RestorationPending = latest.RestorationPending || opts.Restore
			latest.ResumeAdmission = nil
			if recoverable {
				latest.ResumeAdmission = &ir.ResumeAdmission{ID: uuid.NewString()}
			}
			if opts.TriggerActor != nil {
				latest.TriggerActor = *opts.TriggerActor
			}
			if opts.AutoRetry {
				latest.AutoRetryCount++
			}
			if latest.Root.Zero() && !status.Root.Zero() {
				latest.Root = status.Root
			}
			return nil
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: opts.RootDAGRun},
	)
	if errors.Is(err, ErrRetryDisabled) {
		return nil, ErrRetryDisabled
	}
	if errors.Is(err, ErrAutoRetryUnsettled) {
		return nil, ErrAutoRetryUnsettled
	}
	if err != nil {
		return nil, fmt.Errorf("persist queued retry status: %w", err)
	}
	if !swapped {
		// A restoration with a stopped snapshot cannot publish a queue
		// admission created by a later execution of the same attempt.
		if !opts.Restore && updatedStatus != nil &&
			updatedStatus.AttemptID == status.AttemptID &&
			updatedStatus.Status == ir.Queued {
			return nil, nil
		}
		return nil, ErrRetryStaleLatest
	}
	return &RetryAdmission{Status: updatedStatus, repository: dagRunRepository, root: opts.RootDAGRun,
		original: *originalStatus, queued: *updatedStatus}, nil
}

func nextRetryQueuedAt(previous string, now time.Time) string {
	now = now.UTC()
	queuedAt := now.Format(time.RFC3339Nano)
	if queuedAt == previous {
		queuedAt = now.Add(time.Nanosecond).Format(time.RFC3339Nano)
	}
	return queuedAt
}

func rollbackQueuedRetry(
	ctx context.Context,
	dagRunRepository *persis.DAGRunRepository,
	dagRun ir.DAGRunRef,
	root ir.DAGRunRef,
	queued *ir.DAGRunStatus,
	original *ir.DAGRunStatus,
	rollbackGuard func(context.Context, *ir.DAGRunStatus) error,
) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), retryEnqueueRollbackTimeout)
	defer cancel()
	_, swapped, err := dagRunRepository.CompareAndSwapLatestAttemptStatus(
		ctx,
		dagRun,
		queued.AttemptID,
		ir.Queued,
		func(latest *ir.DAGRunStatus) error {
			ownsAdmission := latest.ResumeAdmission == nil && queued.ResumeAdmission == nil
			if latest.ResumeAdmission != nil && queued.ResumeAdmission != nil {
				ownsAdmission = latest.ResumeAdmission.ID == queued.ResumeAdmission.ID && !latest.ResumeAdmission.Admitted
			}
			if latest.QueuedAt != queued.QueuedAt || !ownsAdmission {
				return ErrRetryStaleLatest
			}
			if rollbackGuard != nil {
				if err := rollbackGuard(ctx, latest); err != nil {
					return err
				}
			}
			latest.Status = original.Status
			latest.QueuedAt = original.QueuedAt
			latest.Conditions = original.Conditions
			latest.WorkerID = original.WorkerID
			latest.PID = original.PID
			latest.PIDStartedAt = original.PIDStartedAt
			latest.LeaseAt = original.LeaseAt
			latest.TriggerType = original.TriggerType
			latest.TriggerActor = original.TriggerActor
			latest.Resume = original.Resume
			latest.RestorationPending = original.RestorationPending
			latest.ResumeAdmission = original.ResumeAdmission
			latest.AutoRetryCount = original.AutoRetryCount
			latest.Root = original.Root
			return nil
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: root, ExpectedAttemptKey: queued.AttemptKey},
	)
	if err != nil {
		return err
	}
	if !swapped {
		return ErrRetryStaleLatest
	}
	return nil
}

func retryProcGroup(dag *ir.DAG, status *ir.DAGRunStatus) string {
	if status != nil && status.ProcGroup != "" {
		return status.ProcGroup
	}
	if dag != nil {
		return dag.ProcGroup()
	}
	if status != nil {
		return status.Name
	}
	return ""
}
