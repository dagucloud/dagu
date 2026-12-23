// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package backfill

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Service submits backfills.
type Service struct {
	Store   Store
	History HistoryReader
	Now     func() time.Time
}

// SubmitRequest is a backfill to plan and, unless DryRun, submit.
type SubmitRequest struct {
	Plan    PlanRequest
	Options Options
	DAGFile string
	Actor   string
	DryRun  bool
	// Revision, when set, is the revision of the plan the operator saw. A
	// submit whose plan has changed since starts nothing.
	Revision string
}

// SubmitResult is the outcome of a submit.
type SubmitResult struct {
	Plan Plan
	// Record is the backfill the submit created, or the open backfill with
	// the same options, which a dry run also reports. It is nil when no slot
	// needs a run.
	Record *Record
	// Existing reports that Record was open before the submit.
	Existing bool
}

// ErrStalePlan is returned when a submit's revision no longer matches its
// plan. The result carries the new plan.
var ErrStalePlan = errors.New("the plan changed since it was shown")

// Submit plans a backfill and records it. Planning and recording happen
// under the DAG's lock, so two submits never select the same slot. A DAG
// that sets disabled: true is refused with ErrInvalidRequest.
func (s *Service) Submit(ctx context.Context, req SubmitRequest) (SubmitResult, error) {
	if err := refuseDisabled(req.Plan.DAG); err != nil {
		return SubmitResult{}, err
	}
	if req.Plan.Now.IsZero() {
		req.Plan.Now = s.now()
	}
	unlock, err := s.Store.LockDAG(ctx, req.Plan.DAG.Name)
	if err != nil {
		return SubmitResult{}, err
	}
	defer unlock()

	records, err := s.Store.Open(ctx)
	if err != nil {
		return SubmitResult{}, err
	}
	pending := make(map[time.Time]bool)
	var existing *Record
	for _, record := range records {
		if record.DAGName != req.Plan.DAG.Name {
			continue
		}
		if existing == nil && record.Options.Equal(req.Options) {
			if !req.DryRun {
				return SubmitResult{Record: record, Existing: true}, nil
			}
			existing = record
		}
		for _, slot := range record.Slots {
			pending[slot.At.UTC()] = true
		}
	}

	plan, err := s.plan(ctx, req.Plan, pending, nil)
	if err != nil {
		return SubmitResult{}, err
	}
	result := SubmitResult{Plan: plan}
	if req.DryRun {
		result.Record, result.Existing = existing, existing != nil
		return result, nil
	}
	if req.Revision != "" && req.Revision != plan.Revision {
		return result, ErrStalePlan
	}
	if err := s.removeExpired(ctx, req.Plan.DAG, req.Plan.Now); err != nil {
		logger.Warn(ctx, "Failed to remove backfills past their retention",
			tag.DAG(req.Plan.DAG.Name), tag.Error(err))
	}
	runs := plan.Runs()
	if len(runs) == 0 {
		return result, nil
	}

	record := &Record{
		ID:         NewID(),
		DAGName:    req.Plan.DAG.Name,
		DAGFile:    req.DAGFile,
		Definition: req.Plan.DAG.YamlData,
		SourceFile: req.Plan.DAG.SubjectFile(),
		Labels:     req.Plan.DAG.Labels,
		Options:    req.Options,
		Actor:      req.Actor,
		CreatedAt:  req.Plan.Now.UTC(),
		PlannedAt:  req.Plan.Now.UTC(),
		Revision:   plan.Revision,
	}
	for _, slot := range runs {
		record.Slots = append(record.Slots, RecordSlot{At: slot.At.UTC(), Window: slot.Window})
	}
	if err := s.Store.Create(ctx, record); err != nil {
		return result, fmt.Errorf("record backfill: %w", err)
	}
	result.Record = record
	return result, nil
}

// removeExpired removes the DAG's backfills that ended more than its slot
// retention ago: a backfill is kept as long as the slots it ran. Backfills
// gather only as they are submitted, so a submit removes them.
func (s *Service) removeExpired(ctx context.Context, dag *ir.DAG, now time.Time) error {
	if dag.SlotRetentionDays <= 0 {
		return nil
	}
	cutoff := now.AddDate(0, 0, -dag.SlotRetentionDays)
	records, err := s.Store.List(ctx, dag.Name)
	if err != nil {
		return err
	}
	var errs []error
	for _, record := range records {
		if expired(record, cutoff) {
			errs = append(errs, s.removeIfExpired(ctx, record.ID, cutoff))
		}
	}
	return errors.Join(errs...)
}

// removeIfExpired removes a backfill that is still expired under its lock,
// so a retry that opens it again keeps it.
func (s *Service) removeIfExpired(ctx context.Context, id string, cutoff time.Time) error {
	unlock, err := s.Store.LockRecord(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	record, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !expired(record, cutoff) {
		return nil
	}
	return s.Store.Delete(ctx, id)
}

// expired reports whether a backfill ended before cutoff.
func expired(record *Record, cutoff time.Time) bool {
	return !record.Open() && record.EndedAt.Before(cutoff)
}

// plan makes the plan of a request. Runs named in ignore are left out of the
// slots' history, as a resume leaves out the queued runs it withdraws.
func (s *Service) plan(ctx context.Context, req PlanRequest, pending map[time.Time]bool, ignore map[string]bool) (Plan, error) {
	rng, err := SlotsOf(req)
	if err != nil {
		return Plan{}, err
	}
	if len(rng.Slots) == 0 {
		return MakePlan(req, rng, nil, pending), nil
	}
	history, err := LoadHistory(ctx, s.History, req.DAG, req.Schedule, rng.Slots[0], rng.Slots[len(rng.Slots)-1])
	if err != nil {
		return Plan{}, err
	}
	if len(ignore) > 0 {
		kept := history.Events[:0]
		for _, event := range history.Events {
			if !ignore[event.RunID] {
				kept = append(kept, event)
			}
		}
		history.Events = kept
	}
	return MakePlan(req, rng, SlotStates(rng.Slots, req.Schedule, history), pending), nil
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
