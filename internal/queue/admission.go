// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/google/uuid"
)

// NewAdmission gives a new run's queued status an admission for an item on
// queueName and returns that admission. enqueuedAt is the time the run is
// created with.
func NewAdmission(queueName string, status *ir.DAGRunStatus, enqueuedAt time.Time) Admission {
	status.ResumeAdmission = &ir.ResumeAdmission{ID: uuid.NewString()}
	return Admission{
		Queue:      queueName,
		DAGRun:     status.DAGRun(),
		Identity:   resumeAdmissionIdentity(status),
		EnqueuedAt: enqueuedAt,
	}
}

// PublishAdmission puts a run's admission on its queue and records it as
// published in the run's status, under the lock that every run of the DAG
// shares: publishers that race create one item, and none creates one after a
// dispatcher acknowledged it. Publishing an admission that is published
// already, or that the run's latest attempt no longer holds, does nothing.
func PublishAdmission(ctx context.Context, repository *persis.DAGRunRepository, store AdmissionStore, admission Admission) error {
	identity := admission.Identity
	_, _, err := repository.CompareAndSwapLatestAttemptStatus(
		ctx, admission.DAGRun, identity.AttemptID, ir.Queued,
		func(latest *ir.DAGRunStatus) error {
			if !admissionPending(latest) || latest.ResumeAdmission.ID != identity.ID {
				return errAdmissionUnchanged
			}
			if _, err := store.EnsureAdmissionItem(ctx, PriorityOf(latest), admission); err != nil {
				return err
			}
			// A crash before this write leaves the same deterministic item, and
			// the dispatcher acknowledges an item before removing it.
			latest.ResumeAdmission = &ir.ResumeAdmission{ID: identity.ID, Admitted: true}
			return nil
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: identity.Root, ExpectedAttemptKey: identity.AttemptKey, CreatedAt: admission.EnqueuedAt},
	)
	if errors.Is(err, errAdmissionUnchanged) {
		return nil
	}
	return err
}

// RepairAdmissions publishes each recorded admission that its publisher left
// unpublished, and forgets each admission that needs nothing more. A run's
// admission is recorded under the lock that publication takes, before the run
// becomes visible, and publication finds the run by its creation time, so an
// admission whose run publication finds absent belongs to a run that never
// became visible, will not, or is gone. An admission that cannot be read does
// not keep the others from being published.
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
		err := PublishAdmission(ctx, repository, store, admission)
		if err != nil && !errors.Is(err, dagrun.ErrDAGRunIDNotFound) && !errors.Is(err, dagrun.ErrCorruptedStatusData) {
			errs = append(errs, fmt.Errorf("publish admission of dag-run %s: %w", admission.DAGRun, err))
			continue
		}
		if err := store.ForgetAdmission(ctx, admission); err != nil {
			errs = append(errs, fmt.Errorf("forget admission of dag-run %s: %w", admission.DAGRun, err))
		}
	}
	return errors.Join(errs...)
}
