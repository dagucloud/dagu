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

// ErrRetryLeaseOutstanding means a previous claim still uses the attempt key
// that the queue would reuse.
var ErrRetryLeaseOutstanding = errors.New("a previous distributed claim still holds this attempt; verify the previous execution has stopped and wait for the lease to clear")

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
	// Resume preserves partially succeeded nodes and completed manual gates in
	// a checkpoint resume. Ordinary retries leave this false.
	Resume bool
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
	// Leases prevents reusing a physical attempt while an earlier claim still
	// occupies its dispatch key. The check runs under the retry admission lock.
	Leases dispatch.DAGRunLeaseStore

	requireNewAdmission bool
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
	queued, _, err := enqueueRetry(ctx, dagRunRepository, queueStore, dag, status, opts)
	return queued, err
}

// EnqueueRetryWithReceipt returns the generation this call queued. It fails
// when another retry already owns the source, so a waiter cannot adopt it.
func EnqueueRetryWithReceipt(
	ctx context.Context,
	dagRunRepository *persis.DAGRunRepository,
	queueStore QueueStore,
	dag *ir.DAG,
	status *ir.DAGRunStatus,
	opts EnqueueRetryOptions,
) (string, error) {
	opts.requireNewAdmission = true
	_, receipt, err := enqueueRetry(ctx, dagRunRepository, queueStore, dag, status, opts)
	return receipt, err
}

func enqueueRetry(
	ctx context.Context,
	dagRunRepository *persis.DAGRunRepository,
	queueStore QueueStore,
	dag *ir.DAG,
	status *ir.DAGRunStatus,
	opts EnqueueRetryOptions,
) (bool, string, error) {
	if queueStore == nil {
		return false, "", errors.New("enqueue retry: queue store is not configured")
	}
	admissionStore, supportsIdentity := queueStore.(RetryAdmissionStore)
	if opts.requireNewAdmission && opts.Resume {
		return false, "", errors.New("a retry receipt requires an ordinary retry")
	}
	if opts.requireNewAdmission && !supportsIdentity {
		return false, "", errors.New("a retry receipt requires a queue store with retry admission support")
	}
	recoverable := supportsIdentity && opts.Resume
	admission, err := prepareRetry(ctx, dagRunRepository, dag, status, opts, recoverable)
	if err != nil {
		return false, "", err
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
		queued, enqueueErr := ensureResumeAdmission(ctx, dagRunRepository, admissionStore, dag, target, opts.RootDAGRun)
		if enqueueErr == nil {
			return queued, "", nil
		}
		if admission != nil {
			if rollbackErr := admission.Rollback(ctx); rollbackErr != nil {
				return false, "", fmt.Errorf("enqueue retry: %w; rollback queued retry status: %w", enqueueErr, rollbackErr)
			}
		}
		return false, "", fmt.Errorf("enqueue retry: %w", enqueueErr)
	}
	if admission == nil {
		if opts.requireNewAdmission {
			return false, "", ErrRetryStaleLatest
		}
		return false, "", nil
	}
	var receipt string
	var enqueueErr error
	if procGroup := retryProcGroup(dag, admission.Status); procGroup == "" {
		enqueueErr = errors.New("proc group is empty")
	} else if opts.requireNewAdmission {
		receipt, enqueueErr = admission.publishWithReceipt(ctx, queueStore, admissionStore, procGroup)
		if errors.Is(enqueueErr, ErrRetryStaleLatest) {
			return false, "", enqueueErr
		}
	} else {
		enqueueErr = queueStore.Enqueue(ctx, procGroup, PriorityOf(admission.Status), admission.Status.DAGRun())
	}
	if enqueueErr == nil {
		return true, receipt, nil
	}
	if rollbackErr := admission.Rollback(ctx); rollbackErr != nil {
		return false, "", fmt.Errorf("enqueue retry: %w; rollback queued retry status: %w", enqueueErr, rollbackErr)
	}
	return false, "", fmt.Errorf("enqueue retry: %w", enqueueErr)
}

// The index can become visible before EnsureRetryAdmission returns. Only the
// status swap clearing PendingRetryID makes the item runnable; no callback
// or further lock renewal is required to return its receipt after that commit.
func (a *RetryAdmission) publishWithReceipt(ctx context.Context, items QueueStore, store RetryAdmissionStore, name string) (string, error) {
	queued := &a.queued
	identity := RetryAdmissionIdentity{
		ID: queued.PendingRetryID, Ordinary: true, AttemptID: queued.AttemptID,
		AttemptKey: queued.AttemptKey, QueuedAt: queued.QueuedAt, Root: queued.Root,
	}
	var publishing bool
	_, swapped, err := a.repository.CompareAndSwapLatestAttemptStatus(
		ctx, queued.DAGRun(), queued.AttemptID, ir.Queued,
		func(latest *ir.DAGRunStatus) error {
			if latest.PendingRetryID != identity.ID || !identity.matches(latest) {
				return ErrRetryStaleLatest
			}
			publishing = true
			if _, err := store.EnsureRetryAdmission(ctx, name, PriorityOf(latest), latest.DAGRun(), identity); err != nil {
				return err
			}
			latest.PendingRetryID = ""
			return nil
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: a.root, ExpectedAttemptKey: queued.AttemptKey},
	)
	if swapped {
		return queued.QueuedAt, nil
	}
	if err == nil {
		return "", ErrRetryStaleLatest
	}
	if !publishing {
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
			return "", ErrRetryStaleLatest
		}
		return "", err
	}

	// A sync error can follow a visible commit. Only remove an item we
	// know is still staged or was invalidated before publication.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), retryEnqueueRollbackTimeout)
	defer cancel()
	latest, readErr := readAdmissionStatus(cleanupCtx, a.repository, queued.DAGRun(), a.root)
	// A stop can hide the only attempt and remove its run while the
	// publisher is stalled. That invalidates the staged item too.
	if readErr != nil && !errors.Is(readErr, dagrun.ErrDAGRunIDNotFound) && !errors.Is(readErr, dagrun.ErrNoStatusData) {
		return "", errors.Join(err, readErr)
	}
	if readErr == nil && latest.QueuedAt == queued.QueuedAt && latest.PendingRetryID == "" {
		return queued.QueuedAt, nil
	}
	candidates, cleanupErr := items.ListByDAGName(cleanupCtx, name, queued.Name)
	if cleanupErr == nil {
		for _, item := range candidates {
			if id := itemRetryAdmission(item); id != nil && *id == identity {
				_, cleanupErr = items.DeleteByItemIDs(cleanupCtx, name, []string{item.ID()})
				break
			}
		}
	}
	return "", errors.Join(err, cleanupErr)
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
	if opts.AutoRetry && status.HasUnsettledFailure() {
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
			if opts.requireNewAdmission && !latest.SameRetrySource(*status) {
				return ErrRetryStaleLatest
			}
			// The caller's status may be a summary without the attribute or nodes.
			if err := CheckRetryable(latest); err != nil {
				return err
			}
			if opts.AutoRetry && latest.HasUnsettledFailure() {
				return ErrAutoRetryUnsettled
			}
			if opts.Leases != nil {
				key := dispatch.AttemptKeyForStatus(latest, status.AttemptID)
				if key != "" {
					_, err := opts.Leases.Get(ctx, key)
					if err == nil {
						return ErrRetryLeaseOutstanding
					}
					if !errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
						return fmt.Errorf("check previous distributed claim: %w", err)
					}
				}
			}
			snapshot := *latest
			originalStatus = &snapshot
			now := time.Now()
			latest.Status = ir.Queued
			latest.QueuedAt = nextRetryQueuedAt(latest.QueuedAt, now)
			latest.DispatchHeld = false
			latest.Conditions = nil
			// The queued attempt belongs to no process or worker until the next
			// execution claims it; a stale owner would make it look abandoned.
			latest.WorkerID = ""
			latest.ClaimToken = ""
			latest.PID = 0
			latest.PIDStartedAt = 0
			latest.LeaseAt = 0
			latest.TriggerType = ir.TriggerTypeRetry
			latest.Resume = opts.Resume
			latest.ResumeAdmission = nil
			latest.PendingRetryID = ""
			if opts.requireNewAdmission {
				latest.PendingRetryID = uuid.NewString()
			}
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
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: opts.RootDAGRun, CheckRetryReservation: true},
	)
	if errors.Is(err, dagrun.ErrRetrySourceChanged) {
		return nil, ErrRetryStaleLatest
	}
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
		if updatedStatus != nil &&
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
	if prior, err := time.Parse(time.RFC3339Nano, previous); err == nil && !now.After(prior) {
		now = prior.Add(time.Nanosecond)
	}
	return now.UTC().Format(time.RFC3339Nano)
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
			if latest.QueuedAt != queued.QueuedAt || latest.PendingRetryID != queued.PendingRetryID || !ownsAdmission {
				return ErrRetryStaleLatest
			}
			if rollbackGuard != nil {
				if err := rollbackGuard(ctx, latest); err != nil {
					return err
				}
			}
			latest.Status = original.Status
			latest.QueuedAt = original.QueuedAt
			latest.DispatchHeld = original.DispatchHeld
			latest.Conditions = original.Conditions
			latest.WorkerID = original.WorkerID
			latest.ClaimToken = original.ClaimToken
			latest.PID = original.PID
			latest.PIDStartedAt = original.PIDStartedAt
			latest.LeaseAt = original.LeaseAt
			latest.TriggerType = original.TriggerType
			latest.TriggerActor = original.TriggerActor
			latest.Resume = original.Resume
			latest.ResumeAdmission = original.ResumeAdmission
			latest.PendingRetryID = original.PendingRetryID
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
