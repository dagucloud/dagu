// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package backfill

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Request is a backfill as an operator asks for it, with its times not yet
// resolved against the schedule.
type Request struct {
	// From and To bound a range: dates, times without an offset, or
	// RFC 3339 times. To defaults to now.
	From, To string
	// By names a dates entry. From and To are then dates of that entry
	// rather than fire times.
	By string
	// Slots names slots to run instead of a range.
	Slots []string
	// Rerun defaults to none, MaxConcurrency to 1, and OnFailure to stop.
	Rerun          string
	MaxConcurrency int
	OnFailure      string
	Params         string
	Profile        string
}

// ErrInvalidRequest marks an error in what an operator asked for.
var ErrInvalidRequest = errors.New("invalid backfill request")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRequest, fmt.Sprintf(format, args...))
}

// refuseDisabled refuses a backfill of a DAG that gets no new run.
func refuseDisabled(dag *ir.DAG) error {
	if err := dag.DisabledError(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	return nil
}

// Resolve checks a request and resolves its times against the DAG's
// schedule. It returns the plan request and the options to record.
func (r Request) Resolve(dag *ir.DAG, sched SlotSchedule, maxSlots int, now time.Time) (PlanRequest, Options, error) {
	if len(dag.Schedule) == 0 {
		return PlanRequest{}, Options{}, invalid("DAG %q has no schedule to backfill", dag.Name)
	}
	if !ir.HasRecurringSchedule(sched.Schedules, sched.Profile) {
		return PlanRequest{}, Options{}, invalid("DAG %q has no recurring schedule for profile %q to backfill", dag.Name, sched.Profile)
	}
	named := len(r.Slots) > 0
	switch {
	case named && (r.From != "" || r.To != "" || r.Rerun != ""):
		return PlanRequest{}, Options{}, invalid("slots cannot be combined with from, to, or rerun")
	case !named && r.From == "":
		return PlanRequest{}, Options{}, invalid("give from, or name slots")
	case named && r.By != "":
		return PlanRequest{}, Options{}, invalid("by selects a range, so it cannot be combined with slots")
	}
	rerun := RerunNone
	if r.Rerun != "" {
		parsed, err := ParseRerun(r.Rerun)
		if err != nil {
			return PlanRequest{}, Options{}, invalid("%s", err)
		}
		rerun = parsed
	}
	options := Options{Rerun: rerun, MaxConcurrency: 1, OnFailure: OnFailureStop, Params: r.Params, Profile: strings.TrimSpace(r.Profile)}
	if r.MaxConcurrency < 0 {
		return PlanRequest{}, Options{}, invalid("max concurrency must be a positive integer")
	}
	if r.MaxConcurrency > 0 {
		options.MaxConcurrency = r.MaxConcurrency
	}
	if r.OnFailure != "" {
		onFailure, err := ParseOnFailure(r.OnFailure)
		if err != nil {
			return PlanRequest{}, Options{}, invalid("%s", err)
		}
		options.OnFailure = onFailure
	}

	req := PlanRequest{DAG: dag, Schedule: sched, Rerun: rerun, MaxSlots: maxSlots, Now: now}
	if named {
		for _, value := range r.Slots {
			slot, err := ir.ResolveScheduleSlot(ir.ScheduleSlotRequest{
				Value:     value,
				Schedules: sched.Schedules,
				Profile:   sched.Profile,
				Location:  sched.Location,
				Now:       now,
			})
			if err != nil {
				return PlanRequest{}, Options{}, invalid("slot %s: %s", value, err)
			}
			if slot.Warning != "" {
				return PlanRequest{}, Options{}, invalid("slot %s: %s", value, slot.Warning)
			}
			req.Slots = append(req.Slots, slot.At)
		}
	} else if r.By != "" {
		if err := req.resolveByDates(r); err != nil {
			return PlanRequest{}, Options{}, err
		}
		options.By, options.FromDate, options.ToDate = r.By, req.FromDate.String(), dateOrEmpty(req.ToDate)
	} else {
		from, err := ir.ResolveRangeBound(r.From, sched.Schedules, sched.Profile, sched.Location, ir.RangeStart)
		if err != nil {
			return PlanRequest{}, Options{}, invalid("from: %s", err)
		}
		req.From = from
		if r.To != "" {
			if req.To, err = ir.ResolveRangeBound(r.To, sched.Schedules, sched.Profile, sched.Location, ir.RangeEnd); err != nil {
				return PlanRequest{}, Options{}, invalid("to: %s", err)
			}
		}
	}
	// The range as given identifies the backfill; To stays zero when it
	// defaulted to now.
	options.From, options.To, options.Slots = req.From, req.To, req.Slots
	return req, options, nil
}

// resolveByDates reads a range of an entry's dates.
func (req *PlanRequest) resolveByDates(r Request) error {
	if !slices.ContainsFunc(req.DAG.Dates, func(spec ir.DateSpec) bool { return spec.Name == r.By }) {
		return invalid("by: DAG %q has no date %q", req.DAG.Name, r.By)
	}
	req.By = r.By
	from, err := ir.ParseCivilDate(r.From)
	if err != nil {
		return invalid("from: %s: by takes dates", err)
	}
	req.FromDate = from
	if r.To != "" {
		if req.ToDate, err = ir.ParseCivilDate(r.To); err != nil {
			return invalid("to: %s: by takes dates", err)
		}
		if req.ToDate.Before(from) {
			return invalid("to is before from")
		}
	}
	return nil
}

func dateOrEmpty(d ir.CivilDate) string {
	if d.IsZero() {
		return ""
	}
	return d.String()
}

// WarningInput is what the warnings of a plan depend on beyond the plan.
type WarningInput struct {
	SchedulerRunning bool
	Suspended        bool
	DAG              *ir.DAG
	Outlook          Outlook
	// GivenParams names the params the backfill gives every run.
	GivenParams []string
}

// Warnings lists what an operator should know before starting a plan.
func (p Plan) Warnings(in WarningInput) []string {
	var warnings []string
	if !in.SchedulerRunning {
		warnings = append(warnings, "No scheduler is running; the backfill starts when dagu scheduler or dagu start-all runs.")
	}
	if in.Suspended {
		warnings = append(warnings, "The DAG is suspended; its backfill runs still run.")
	}
	if in.DAG != nil && !ReadsSlot(in.DAG) {
		warnings = append(warnings, "The DAG does not read the slot it runs for, so every run does the same work.")
	}
	if out := in.Outlook; out.MaxConcurrency > out.Concurrency {
		warnings = append(warnings, fmt.Sprintf("The queue %s runs %d at once, so the backfill runs %d at a time.", out.QueueName, out.QueueLimit, out.Concurrency))
	}
	if out := in.Outlook; out.FillsQueue() && len(p.Runs()) > 0 {
		if out.RunDuration > 0 {
			warnings = append(warnings, fmt.Sprintf("Live runs may wait behind an executing backfill run, which typically takes %s.", roughDuration(out.RunDuration)))
		} else {
			warnings = append(warnings, "Live runs may wait behind an executing backfill run.")
		}
	}
	if handlers := handlerNames(in.DAG); len(handlers) > 0 {
		warnings = append(warnings, fmt.Sprintf("handler_on steps run once per slot: %s.", strings.Join(handlers, ", ")))
	}
	if p.DefinitionChanged {
		warnings = append(warnings, "The DAG's definition changed since the backfill started: new runs run the current one, and active runs keep theirs.")
	}
	if p.OtherCadence > 0 {
		warnings = append(warnings, fmt.Sprintf("%d slots run because the schedule's cadence changed since their runs.", p.OtherCadence))
	}
	if names := givenDateParams(in.DAG, in.GivenParams); len(names) > 0 {
		warnings = append(warnings, fmt.Sprintf("The params give %s one value for every slot, in place of the dates its eval reads from each slot.", strings.Join(names, ", ")))
	}
	return warnings
}

// givenDateParams returns the given params whose eval reads the run's
// dates: a value given to them holds for every slot.
func givenDateParams(dag *ir.DAG, given []string) []string {
	if dag == nil {
		return nil
	}
	var names []string
	for _, def := range dag.ParamDefs {
		if slices.Contains(given, def.Name) && cmnvalue.HasReferenceToNamespace(def.Eval, "dates") {
			names = append(names, def.Name)
		}
	}
	return names
}

func handlerNames(dag *ir.DAG) []string {
	if dag == nil {
		return nil
	}
	var names []string
	for _, step := range []*ir.Step{dag.HandlerOn.Init, dag.HandlerOn.Success, dag.HandlerOn.Failure, dag.HandlerOn.Abort, dag.HandlerOn.Exit, dag.HandlerOn.Wait} {
		if step != nil {
			names = append(names, step.Name)
		}
	}
	return names
}
