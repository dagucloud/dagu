// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/google/uuid"
)

// NewAdmission returns the admission of a new run's queued status for an
// item on queueName. enqueuedAt is the time the run is created with.
func NewAdmission(queueName string, status *ir.DAGRunStatus, enqueuedAt time.Time) Admission {
	return Admission{
		Queue:    queueName,
		Priority: PriorityOf(status),
		DAGRun:   status.DAGRun(),
		Identity: RetryAdmissionIdentity{
			ID: uuid.NewString(), AttemptID: status.AttemptID,
			AttemptKey: status.AttemptKey, QueuedAt: status.QueuedAt,
		},
		EnqueuedAt: enqueuedAt,
	}
}

// PublishAdmission puts a run's admission on its queue as an item and
// forgets the admission. It writes nothing to the run. Publishing again
// after a dispatcher took the item puts it back, and the dispatcher discards
// it once the attempt it admits is no longer queued.
func PublishAdmission(ctx context.Context, store AdmissionStore, admission Admission) error {
	if err := store.EnsureAdmissionItem(ctx, admission); err != nil {
		return err
	}
	if err := store.ForgetAdmission(ctx, admission); err != nil {
		return fmt.Errorf("forget published admission: %w", err)
	}
	return nil
}

// RepairAdmissions publishes each recorded admission whose run is visible,
// and forgets each whose run is not. An admission is recorded before its run
// becomes visible, and the store reports a run absent only once no creation
// that began earlier can make it visible, so a run reported absent never
// needs its item. An admission that cannot be read does not keep the others
// from being repaired.
func RepairAdmissions(ctx context.Context, repository *persis.DAGRunRepository, store AdmissionStore) error {
	admissions, err := store.Admissions(ctx)
	var errs []error
	if err != nil {
		errs = append(errs, fmt.Errorf("list queue admissions: %w", err))
	}
	for _, admission := range admissions {
		if err := ctx.Err(); err != nil {
			return err
		}
		visible, err := repository.CreatedRunVisible(ctx, admission.DAGRun, admission.EnqueuedAt)
		switch {
		case err != nil:
		case visible:
			err = PublishAdmission(ctx, store, admission)
		default:
			err = store.ForgetAdmission(ctx, admission)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("repair admission of dag-run %s: %w", admission.DAGRun, err))
		}
	}
	return errors.Join(errs...)
}

// MatchesRunAdmission rejects a new run's item once the attempt it admits is
// no longer the run's queued attempt, as when the item is published again
// after the run moved on. Any other item matches.
func MatchesRunAdmission(item QueuedItemData, status *ir.DAGRunStatus) bool {
	admitted, ok := item.(RunAdmissionItem)
	if !ok || admitted.RunAdmission() == nil {
		return true
	}
	identity := admitted.RunAdmission()
	return status != nil && status.AttemptID == identity.AttemptID &&
		status.AttemptKey == identity.AttemptKey && status.QueuedAt == identity.QueuedAt
}
