// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
)

const (
	periodRetention = 30 * 24 * time.Hour // how long after its end a period is kept
	maxPeriods      = 100                 // the most periods a list keeps
	downRecordID    = "down"
)

// downRecord is the scheduler's outages, in the order they ended.
type downRecord struct {
	Down []schedulerstate.Period `json:"down,omitempty"`
}

// dagRecord is a DAG's suspensions and waits, each in the order they ended,
// and the latest dismissal of its missed slots.
type dagRecord struct {
	Suspended []schedulerstate.Period   `json:"suspended,omitempty"`
	Waiting   []schedulerstate.Period   `json:"waiting,omitempty"`
	Dismissed *schedulerstate.Dismissal `json:"dismissed,omitempty"`
}

// PeriodStore keeps the ended periods in which slots could not run: each
// DAG's suspensions and waits in a record of its own in the scheduler state
// collection, and the scheduler's outages in one record of the scheduler
// process collection. It gives with them the operator's pauses the pause
// record keeps.
type PeriodStore struct {
	col     persis.Collection
	process persis.Collection
	pauses  *SchedulerPauseStore
}

var _ schedulerstate.PeriodStore = (*PeriodStore)(nil)

// NewPeriodStore creates a period store that keeps DAG records in the
// scheduler state collection col and outages in the scheduler process
// collection process. It also gives the ended pauses of pauses, when pauses
// is not nil.
func NewPeriodStore(col, process persis.Collection, pauses *SchedulerPauseStore) *PeriodStore {
	return &PeriodStore{col: col, process: process, pauses: pauses}
}

// AddDown records a time no scheduler ran.
func (s *PeriodStore) AddDown(ctx context.Context, down schedulerstate.Period) error {
	return changeRecord(ctx, s.process, downRecordID, func(record *downRecord) bool {
		var added bool
		record.Down, added = appendPeriod(record.Down, down, time.Now())
		return added
	})
}

// AddSuspended records a DAG's ended suspension, or extends the one that
// began at the same time to its later end.
func (s *PeriodStore) AddSuspended(ctx context.Context, dag string, suspended schedulerstate.Period) error {
	return changeRecord(ctx, s.col, persis.SchedulerDAGRecordID(dag), func(record *dagRecord) bool {
		var added bool
		record.Suspended, added = appendPeriod(record.Suspended, suspended, time.Now())
		return added
	})
}

// AddWaiting records a slot that runs of the DAG held back while they
// waited. It extends the period of the same wait that held.From falls in,
// or adds held.
func (s *PeriodStore) AddWaiting(ctx context.Context, dag string, held schedulerstate.Period) error {
	return changeRecord(ctx, s.col, persis.SchedulerDAGRecordID(dag), func(record *dagRecord) bool {
		var added bool
		record.Waiting, added = joinPeriod(record.Waiting, held, time.Now(), func(stored schedulerstate.Period) bool {
			return stored.WaitSince.Equal(held.WaitSince) && !held.From.Before(stored.From) && !held.From.After(stored.To)
		})
		return added
	})
}

// Dismiss records that the DAG's missed slots were dismissed, unless a
// later dismissal is recorded.
func (s *PeriodStore) Dismiss(ctx context.Context, dag string, dismissal schedulerstate.Dismissal) error {
	return changeRecord(ctx, s.col, persis.SchedulerDAGRecordID(dag), func(record *dagRecord) bool {
		if record.Dismissed != nil && !dismissal.At.After(record.Dismissed.At) {
			return false
		}
		record.Dismissed = &dismissal
		return true
	})
}

// Ended returns the periods of the scheduler's outages, the operator's pauses,
// and the DAG's suspensions that ended within periodRetention, oldest first,
// in that order of reasons where bounds are equal, and the DAG's latest
// dismissal. It reads each record once.
func (s *PeriodStore) Ended(ctx context.Context, dag string) ([]schedulerstate.Period, schedulerstate.Dismissal, error) {
	ended, err := s.EndedForDAGs(ctx)
	if err != nil {
		return nil, schedulerstate.Dismissal{}, err
	}
	return ended(ctx, dag)
}

// EndedForDAGs reads the scheduler's outages and the operator's pauses, and
// returns Ended over them, which reads the DAG's own record only.
func (s *PeriodStore) EndedForDAGs(ctx context.Context) (schedulerstate.EndedPeriods, error) {
	var down downRecord
	if _, err := loadRecord(ctx, s.process, downRecordID, &down); err != nil {
		return nil, err
	}
	var pauses []schedulerstate.Period
	if s.pauses != nil {
		var err error
		if pauses, err = s.pauses.endedPauses(ctx); err != nil {
			return nil, err
		}
	}
	return func(ctx context.Context, dag string) ([]schedulerstate.Period, schedulerstate.Dismissal, error) {
		var own dagRecord
		if _, err := loadRecord(ctx, s.col, persis.SchedulerDAGRecordID(dag), &own); err != nil {
			return nil, schedulerstate.Dismissal{}, err
		}
		ended, dismissal := mergeEnded(down.Down, pauses, own)
		return ended, dismissal, nil
	}, nil
}

// mergeEnded returns the periods of the outages, the pauses, and the DAG's
// own suspensions as Ended does, and the DAG's latest dismissal.
func mergeEnded(down, pauses []schedulerstate.Period, own dagRecord) ([]schedulerstate.Period, schedulerstate.Dismissal) {
	var ended []schedulerstate.Period
	cutoff := time.Now().Add(-periodRetention)
	for _, list := range []struct {
		reason  schedulerstate.PeriodReason
		periods []schedulerstate.Period
	}{
		{schedulerstate.PeriodDown, down},
		{schedulerstate.PeriodPaused, pauses},
		{schedulerstate.PeriodSuspended, own.Suspended},
		{schedulerstate.PeriodWaiting, own.Waiting},
	} {
		for _, period := range list.periods {
			if !period.To.Before(cutoff) {
				period.Reason = list.reason
				ended = append(ended, period)
			}
		}
	}
	slices.SortStableFunc(ended, func(a, b schedulerstate.Period) int {
		if c := a.From.Compare(b.From); c != 0 {
			return c
		}
		return a.To.Compare(b.To)
	})
	if own.Dismissed != nil {
		return ended, *own.Dismissed
	}
	return ended, schedulerstate.Dismissal{}
}

// appendPeriod appends period to periods, or extends the one that began at
// the same time to its later end, and keeps the maxPeriods that ended last
// within periodRetention before now, in the order they ended. It reports
// whether periods changed.
func appendPeriod(periods []schedulerstate.Period, period schedulerstate.Period, now time.Time) ([]schedulerstate.Period, bool) {
	return joinPeriod(periods, period, now, func(held schedulerstate.Period) bool { return held.From.Equal(period.From) })
}

// joinPeriod is appendPeriod that extends the first period for which joins
// reports true.
func joinPeriod(periods []schedulerstate.Period, period schedulerstate.Period, now time.Time, joins func(schedulerstate.Period) bool) ([]schedulerstate.Period, bool) {
	periods = slices.Clone(periods)
	if i := slices.IndexFunc(periods, joins); i >= 0 {
		if !period.To.After(periods[i].To) {
			return periods, false
		}
		periods[i].To = period.To
	} else {
		periods = append(periods, period)
	}
	slices.SortStableFunc(periods, func(a, b schedulerstate.Period) int { return a.To.Compare(b.To) })
	periods = slices.DeleteFunc(periods, func(held schedulerstate.Period) bool { return now.Sub(held.To) > periodRetention })
	return periods[max(0, len(periods)-maxPeriods):], true
}

// changeRecord applies change to a record of col and writes it through a
// compare and swap, unless change reports it left the record as it was.
func changeRecord[T any](ctx context.Context, col persis.Collection, id string, change func(*T) bool) error {
	return retryConflict(ctx, func(ctx context.Context) error {
		var record T
		current, err := loadRecord(ctx, col, id, &record)
		if err != nil || !change(&record) {
			return err
		}
		data, err := persis.Encode(&record)
		if err != nil {
			return err
		}
		stamp := time.Now().UTC()
		return createOrSwap(ctx, col, current, &persis.Record{ID: id, Data: data, CreatedAt: stamp, UpdatedAt: stamp})
	})
}

// loadRecord decodes a record of col into dst and returns what it was read
// from. A record that cannot be decoded leaves dst empty, so the next write
// replaces it.
func loadRecord[T any](ctx context.Context, col persis.Collection, id string, dst *T) (*persis.Record, error) {
	current, err := col.Get(ctx, id)
	if errors.Is(err, persis.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("period store: get %s: %w", id, err)
	}
	if err := persis.Decode(current, dst); err != nil {
		var empty T
		*dst = empty
	}
	return current, nil
}
