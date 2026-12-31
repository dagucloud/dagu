// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schedulerstate

import (
	"context"
	"time"
)

// Period is an ended stretch of time in which start-schedule slots could not
// run. A stored list holds the periods of one reason and leaves Reason
// empty; the list tells why.
type Period struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// WaitSince is when the wait began that held back the slots of a
	// waiting period. It tells one wait from another, and is zero for the
	// other reasons.
	WaitSince time.Time    `json:"waitSince,omitzero"`
	Reason    PeriodReason `json:"-"`
}

// Dismissal is who dismissed a DAG's missed slots for every user, and when.
type Dismissal struct {
	At time.Time `json:"at"`
	By string    `json:"by,omitempty"`
	// WaitSince is when the wait began that a run of the DAG was in at the
	// dismissal, or zero when none was. The slots of a wait show only once
	// it is over.
	WaitSince time.Time `json:"waitSince,omitzero"`
}

// Covers reports whether the dismissal covers a period: the period ended by
// then, and is not of the wait that went on then, whose slots did not show.
func (d Dismissal) Covers(period Period) bool {
	if period.Reason == PeriodWaiting && period.WaitSince.Equal(d.WaitSince) {
		return false
	}
	return !period.To.After(d.At)
}

// PeriodReason is why slots could not run.
type PeriodReason string

const (
	PeriodSuspended PeriodReason = "suspended" // the DAG was suspended
	PeriodPaused    PeriodReason = "paused"    // an operator paused the scheduler
	PeriodDown      PeriodReason = "down"      // no scheduler ran
	PeriodWaiting   PeriodReason = "waiting"   // a run of the DAG waited for a condition of its wait_for
)

// EndedPeriods returns what PeriodStore.Ended does for a DAG, named by its
// file name.
type EndedPeriods func(ctx context.Context, dag string) ([]Period, Dismissal, error)

// PeriodStore records the ended periods in which slots could not run: the
// scheduler's outages, which hold for every DAG, and each DAG's suspensions
// and waits, named by its file name. Each list keeps the 100 that ended last
// within 30 days. Implementations must be safe for concurrent use across
// processes.
type PeriodStore interface {
	// AddDown records a time no scheduler ran.
	AddDown(ctx context.Context, down Period) error
	// AddSuspended records a DAG's ended suspension, or extends the one
	// that began at the same time to its later end.
	AddSuspended(ctx context.Context, dag string, suspended Period) error
	// AddWaiting records a slot that runs of the DAG held back while they
	// waited: held runs to the slot from the fire before it, or from the
	// start of the wait when later. It extends the period of the same wait
	// that held.From falls in, or adds held.
	AddWaiting(ctx context.Context, dag string, held Period) error
	// Dismiss records that the DAG's missed slots were dismissed, unless a
	// later dismissal is recorded.
	Dismiss(ctx context.Context, dag string, dismissal Dismissal) error
	// Ended returns the periods that hold for the DAG: the scheduler's
	// outages, the operator's pauses, and the DAG's suspensions and waits,
	// oldest first; and the DAG's latest dismissal.
	Ended(ctx context.Context, dag string) ([]Period, Dismissal, error)
	// EndedForDAGs is Ended for many DAGs: it reads the scheduler's outages
	// and the operator's pauses once, and the returned function reads only
	// what a DAG has of its own.
	EndedForDAGs(ctx context.Context) (EndedPeriods, error)
}
