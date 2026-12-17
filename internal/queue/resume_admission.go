// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package queue

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

var (
	errAdmissionUnchanged = errors.New("resume admission is already acknowledged or no longer current")
	// errAdmissionPublished aborts CompareAndSwapLatestAttemptStatus once the
	// queue item is visible so the publisher writes nothing to the run's status
	// or attempt files after hand-off.
	errAdmissionPublished = errors.New("resume admission published")
)

// ResumeAdmissionPending reports a recoverable queue publication, rather than
// an ordinary queued retry or a legacy admission with no durable identity.
func ResumeAdmissionPending(status *ir.DAGRunStatus) bool {
	return status != nil && status.Status == ir.Queued && status.Resume &&
		status.ResumeAdmission != nil && status.ResumeAdmission.ID != "" && !status.ResumeAdmission.Admitted
}

// ResumeAdmissionUnpublished reports whether status holds an unacknowledged
// resume admission whose deterministic item is not yet discoverable in store.
func ResumeAdmissionUnpublished(ctx context.Context, store QueueStore, dag *ir.DAG, status *ir.DAGRunStatus) (bool, error) {
	if !ResumeAdmissionPending(status) {
		return false, nil
	}
	admissionStore, ok := store.(RetryAdmissionStore)
	if !ok {
		return true, nil
	}
	name := retryProcGroup(dag, status)
	if name == "" {
		return true, nil
	}
	state, err := admissionStore.RetryAdmissionState(ctx, name, PriorityOf(status), status.DAGRun(), resumeAdmissionIdentity(status))
	if err != nil {
		return true, err
	}
	return state != RetryAdmissionIndexed, nil
}

func resumeAdmissionIdentity(status *ir.DAGRunStatus) RetryAdmissionIdentity {
	return RetryAdmissionIdentity{
		ID: status.ResumeAdmission.ID, AttemptID: status.AttemptID,
		AttemptKey: status.AttemptKey, QueuedAt: status.QueuedAt, Root: status.Root,
	}
}

func ensureResumeAdmission(
	ctx context.Context,
	repository *persis.DAGRunRepository,
	store RetryAdmissionStore,
	dag *ir.DAG,
	status *ir.DAGRunStatus,
	root ir.DAGRunRef,
) (bool, error) {
	created := false
	_, swapped, err := repository.CompareAndSwapLatestAttemptStatus(
		ctx, status.DAGRun(), status.AttemptID, ir.Queued,
		func(latest *ir.DAGRunStatus) error {
			if !ResumeAdmissionPending(latest) {
				return errAdmissionUnchanged
			}
			if status.Status == ir.Queued && (status.QueuedAt != latest.QueuedAt ||
				status.ResumeAdmission == nil || status.ResumeAdmission.ID != latest.ResumeAdmission.ID) {
				return ErrRetryStaleLatest
			}
			name := retryProcGroup(dag, latest)
			if name == "" {
				return errors.New("proc group is empty")
			}
			var err error
			created, err = store.EnsureRetryAdmission(ctx, name, PriorityOf(latest), latest.DAGRun(), resumeAdmissionIdentity(latest))
			if err != nil {
				return err
			}
			// Hand-off is complete once the queue item is visible. Abort the
			// swap without writing status so a stalled publisher cannot
			// overwrite a status the dispatcher or running attempt advanced.
			return errAdmissionPublished
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: root, ExpectedAttemptKey: status.AttemptKey},
	)
	if errors.Is(err, errAdmissionPublished) {
		return created, nil
	}
	if errors.Is(err, errAdmissionUnchanged) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !swapped {
		return false, ErrRetryStaleLatest
	}
	return created, nil
}

// MatchesRetryAdmission rejects an old item from a superseded attempt or
// retry generation. An acknowledged item remains runnable until dispatch
// succeeds; acknowledgement is not an execution claim.
func MatchesRetryAdmission(item QueuedItemData, status *ir.DAGRunStatus) bool {
	identity := itemRetryAdmission(item)
	return (status == nil || status.PendingRetryID == "") && (identity == nil || identity.matches(status))
}

func (identity *RetryAdmissionIdentity) matches(status *ir.DAGRunStatus) bool {
	if status == nil || status.AttemptID != identity.AttemptID ||
		status.AttemptKey != identity.AttemptKey || status.QueuedAt != identity.QueuedAt {
		return false
	}
	if identity.Ordinary {
		return !status.Resume && status.ResumeAdmission == nil
	}
	return status.Resume && status.ResumeAdmission != nil && status.ResumeAdmission.ID == identity.ID
}

// AcknowledgeRetryAdmission records dispatcher acknowledgement before the
// dispatcher dispatches or deletes an item, including a distributed handoff
// that leaves status Queued. A failure must leave the item in the queue for
// the next dispatch pass.
func AcknowledgeRetryAdmission(ctx context.Context, repository *persis.DAGRunRepository, item QueuedItemData) error {
	identity := itemRetryAdmission(item)
	if identity == nil {
		return nil
	}
	ref, err := item.Data()
	if err != nil {
		return nil // Invalid items are discarded, never admitted by recovery.
	}
	saved, readErr := readAdmissionStatus(ctx, repository, *ref, identity.Root)
	if identity.Ordinary {
		if readErr != nil && !errors.Is(readErr, dagrun.ErrDAGRunIDNotFound) &&
			!errors.Is(readErr, dagrun.ErrNoStatusData) && !errors.Is(readErr, dagrun.ErrCorruptedStatusData) {
			return readErr
		}
		if saved != nil && saved.Status == ir.Queued && saved.PendingRetryID == identity.ID {
			return errors.New("retry publication has not committed")
		}
		return nil
	}
	if readErr == nil && MatchesRetryAdmission(item, saved) && saved.ResumeAdmission.Admitted {
		return nil
	}
	_, _, err = repository.CompareAndSwapLatestAttemptStatus(
		ctx, *ref, identity.AttemptID, ir.Queued,
		func(latest *ir.DAGRunStatus) error {
			if !MatchesRetryAdmission(item, latest) || latest.ResumeAdmission.Admitted {
				return errAdmissionUnchanged
			}
			latest.ResumeAdmission = &ir.ResumeAdmission{ID: identity.ID, Admitted: true}
			return nil
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: identity.Root, ExpectedAttemptKey: identity.AttemptKey},
	)
	if errors.Is(err, errAdmissionUnchanged) || errors.Is(err, dagrun.ErrDAGRunIDNotFound) ||
		errors.Is(err, dagrun.ErrNoStatusData) || errors.Is(err, dagrun.ErrCorruptedStatusData) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("acknowledge resume admission: %w", err)
	}
	return nil
}

// readAdmissionStatus bypasses the cache: a pending publication and its
// commit share the same attempt and queue timestamp.
func readAdmissionStatus(ctx context.Context, repository *persis.DAGRunRepository, ref, root ir.DAGRunRef) (*ir.DAGRunStatus, error) {
	var (
		attempt dagrun.Attempt
		err     error
	)
	if root.Zero() || root == ref {
		attempt, err = repository.FindAttempt(ctx, ref)
	} else {
		attempt, err = repository.FindSubAttempt(ctx, root, ref.ID)
	}
	if err != nil {
		return nil, err
	}
	return attempt.ReadStatusUncached(ctx)
}

func itemRetryAdmission(item QueuedItemData) *RetryAdmissionIdentity {
	if item, ok := item.(RetryAdmissionItem); ok {
		return item.RetryAdmission()
	}
	return nil
}
