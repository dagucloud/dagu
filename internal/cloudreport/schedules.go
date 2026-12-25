// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
)

// Limits on the schedules one report lists; schedules_total counts them all.
const (
	maxSchedules      = 500
	maxSchedulesBytes = 128 << 10
	// unticked is how long after a DAG's next run passes without a tick
	// before the slot counts as missed.
	unticked = time.Minute
	// namespaceSchedulesEvery is how long one read of every namespace's
	// scheduler state serves reports, so reports sent early do not read
	// them again.
	namespaceSchedulesEvery = time.Minute
)

// Scheduler is what the scheduler keeps, for reports. A nil store leaves
// out what it holds.
type Scheduler struct {
	// State holds each DAG's next run and latest start slot, and the last
	// tick.
	State schedulerstate.Store
	// Pause says whether the scheduler is paused.
	Pause schedulerstate.PauseStore
}

// schedulerHealth is the scheduler's state in a report's health.
type schedulerHealth struct {
	LastTick string `json:"last_tick,omitempty"`
	Paused   bool   `json:"paused"`
}

// schedule is a scheduled DAG in a report: its next run, and the latest
// slot that came due with what came of it.
type schedule struct {
	// Namespace is zero in a report of protocol 2.
	Namespace   reportedNamespace `json:"namespace,omitzero"`
	Workflow    string            `json:"workflow"`
	NextRun     string            `json:"next_run"`
	LastSlot    string            `json:"last_slot,omitempty"`
	LastOutcome string            `json:"last_outcome,omitempty"`
}

// scheduleRead is one read of every namespace's schedules, and when it was
// made.
type scheduleRead struct {
	schedules []schedule
	total     int
	at        time.Time
}

// scheduledDAG is a DAG the scheduler will start, in its namespace.
type scheduledDAG struct {
	namespace reportedNamespace
	name      string
	next      time.Time
	slot      *schedulerstate.ScheduleSlot
}

// load reads the scheduler's state once for a report; false when there is
// none to read or it cannot be read.
func (s Scheduler) load(ctx context.Context) (*schedulerstate.State, bool) {
	if s.State == nil {
		return nil, false
	}
	state, err := s.State.Load(ctx)
	if err != nil {
		logger.Debug(ctx, "Failed to read the scheduler state for the server report", tag.Error(err))
		return nil, false
	}
	return state, true
}

// health is the scheduler's state as read, or nil when nothing could be
// read of it.
func (s Scheduler) health(ctx context.Context, state *schedulerstate.State, read bool) *schedulerHealth {
	if (s.State == nil && s.Pause == nil) || (s.State != nil && !read) {
		return nil
	}
	var out schedulerHealth
	if state != nil && !state.LastTick.IsZero() {
		out.LastTick = formatTime(state.LastTick)
	}
	if s.Pause != nil {
		paused, err := s.Pause.IsPaused(ctx)
		if err != nil {
			logger.Debug(ctx, "Failed to read the scheduler pause for the server report", tag.Error(err))
			return nil
		}
		out.Paused = paused
	}
	return &out
}

// schedulesOf lists the DAGs the scheduler will start as of now, as
// listSchedules orders and limits them.
func schedulesOf(state *schedulerstate.State, now time.Time) ([]schedule, int) {
	return listSchedules(scheduledIn(state, reportedNamespace{}, now))
}

// readNamespaceSchedules lists the DAGs each namespace's scheduler will start as
// of now, as listSchedules orders and limits them across namespaces. It
// returns false when the namespaces or a namespace's state cannot be read.
func readNamespaceSchedules(ctx context.Context, namespaces []Namespace, now time.Time) (scheduleRead, bool) {
	var dags []scheduledDAG
	for _, p := range namespaces {
		if p.Schedules == nil {
			continue
		}
		state, err := p.Schedules.Load(ctx)
		if err != nil {
			logger.Debug(ctx, "Failed to read a namespace's scheduler state for the server report",
				tag.Name(p.Name), tag.Error(err))
			return scheduleRead{}, false
		}
		dags = append(dags, scheduledIn(state, reportedNamespace{ID: p.ID, Name: p.Name, DisplayName: p.DisplayName}, now)...)
	}
	schedules, total := listSchedules(dags)
	return scheduleRead{schedules: schedules, total: total, at: now}, true
}

// scheduledIn returns the DAGs of state, in namespace, that the scheduler will
// start as of now. A next run that passed with no tick since is taken as a
// missed slot.
func scheduledIn(state *schedulerstate.State, namespace reportedNamespace, now time.Time) []scheduledDAG {
	var dags []scheduledDAG
	for name, dag := range state.DAGs {
		if dag.NextRun == nil {
			continue
		}
		next, slot := *dag.NextRun, dag.LastSlot
		if now.Sub(next) > unticked && state.LastTick.Before(next) && (slot == nil || slot.At.Before(next)) {
			slot = &schedulerstate.ScheduleSlot{At: next, Outcome: schedulerstate.SlotMissed}
		}
		dags = append(dags, scheduledDAG{namespace: namespace, name: name, next: next, slot: slot})
	}
	return dags
}

// listSchedules lists dags, those whose latest slot did not settle first,
// then the latest slots first, up to the limits, and counts them all.
func listSchedules(dags []scheduledDAG) ([]schedule, int) {
	slices.SortFunc(dags, func(a, b scheduledDAG) int {
		return cmp.Or(
			cmp.Compare(settledRank(a.slot), settledRank(b.slot)),
			slotTime(b.slot).Compare(slotTime(a.slot)),
			cmp.Compare(a.name, b.name),
			cmp.Compare(a.namespace.Name, b.namespace.Name),
		)
	})

	out := make([]schedule, 0, min(len(dags), maxSchedules))
	size := 0
	for _, d := range dags {
		if len(out) == maxSchedules {
			break
		}
		s := schedule{Namespace: d.namespace, Workflow: d.name, NextRun: formatTime(d.next)}
		if d.slot != nil {
			s.LastSlot, s.LastOutcome = formatTime(d.slot.At), string(d.slot.Outcome)
		}
		encoded, err := json.Marshal(s)
		if err != nil || size+len(encoded)+1 > maxSchedulesBytes {
			break
		}
		size += len(encoded) + 1
		out = append(out, s)
	}
	return out, len(dags)
}

// settledRank orders a slot that did not settle before any other.
func settledRank(slot *schedulerstate.ScheduleSlot) int {
	if slot != nil && !slot.Outcome.Settled() {
		return 0
	}
	return 1
}

func slotTime(slot *schedulerstate.ScheduleSlot) time.Time {
	if slot == nil {
		return time.Time{}
	}
	return slot.At
}
