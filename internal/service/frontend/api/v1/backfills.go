// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/backfill"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
	"github.com/dagucloud/dagu/v3/internal/service/scheduler"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

const (
	defaultBackfillSlotPage = 100
	maxBackfillSlotPage     = 1000
)

func (a *API) SubmitBackfill(ctx context.Context, request api.SubmitBackfillRequestObject) (api.SubmitBackfillResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	// A dry run admits nothing.
	if !valueOf(request.Body.DryRun) {
		if err := a.requireAdmission(); err != nil {
			return nil, err
		}
	}
	store, err := a.requireBackfillStore()
	if err != nil {
		return nil, err
	}
	dag, sched, err := a.backfillDAG(ctx, request.FileName)
	if err != nil {
		return nil, err
	}
	profile, err := a.backfillProfile(ctx, request.FileName, valueOf(request.Body.Profile))
	if err != nil {
		return nil, err
	}
	sched.Profile = profile
	body := request.Body
	dryRun := valueOf(body.DryRun)
	if !dryRun && !a.config.Queues.Enabled {
		return nil, badRequest("a backfill runs through the DAG's queue; set queues.enabled to true")
	}
	breq := backfill.Request{
		From:           valueOf(body.From),
		To:             valueOf(body.To),
		By:             valueOf(body.By),
		Rerun:          string(valueOf(body.Rerun)),
		MaxConcurrency: valueOf(body.MaxConcurrency),
		OnFailure:      string(valueOf(body.OnFailure)),
		Params:         valueOf(body.Params),
		Profile:        profile,
	}
	if body.Slots != nil {
		breq.Slots = *body.Slots
	}
	planReq, options, err := breq.Resolve(dag, sched, a.config.Scheduler.BackfillMaxSlots, time.Now())
	if err != nil {
		return nil, backfillError(err)
	}
	result, err := a.backfillService(store).Submit(ctx, backfill.SubmitRequest{
		Plan:     planReq,
		Options:  options,
		DAGFile:  dag.SubjectFile(),
		Actor:    triggerActorFromContext(ctx),
		DryRun:   dryRun,
		Revision: valueOf(body.Revision),
	})
	response, respErr := a.backfillSubmitResponse(ctx, store, dag, options.MaxConcurrency, options.Params, result)
	if respErr != nil {
		return nil, respErr
	}
	if errors.Is(err, backfill.ErrStalePlan) {
		return api.SubmitBackfill409JSONResponse(response), nil
	}
	if err != nil {
		return nil, backfillError(err)
	}
	if result.Record != nil && !result.Existing && !dryRun {
		a.logAudit(ctx, audit.CategoryDAG, "backfill_submit", map[string]any{
			"dag_name":    dag.Name,
			"backfill_id": result.Record.ID,
			"slots":       len(result.Record.Slots),
		})
	}
	return api.SubmitBackfill200JSONResponse(response), nil
}

func (a *API) ListDAGSlots(ctx context.Context, request api.ListDAGSlotsRequestObject) (api.ListDAGSlotsResponseObject, error) {
	dag, sched, err := a.backfillDAG(ctx, request.FileName)
	if err != nil {
		return nil, err
	}
	// The slot list names no profile. It shows the slots the scheduler
	// would run, under the DAG's default profile.
	sched.Profile, err = a.defaultRunProfileName(ctx, request.FileName)
	if err != nil {
		return nil, err
	}
	planReq, _, err := backfill.Request{From: request.Params.From, To: valueOf(request.Params.To)}.Resolve(dag, sched, a.config.Scheduler.BackfillMaxSlots, time.Now())
	if err != nil {
		return nil, backfillError(err)
	}
	rng, err := backfill.SlotsOf(planReq)
	if err != nil {
		return nil, backfillError(err)
	}
	slots := make([]api.DAGSlot, 0, len(rng.Slots))
	if len(rng.Slots) > 0 {
		history, err := backfill.LoadHistory(ctx, a.dagRunRepository, dag, sched, rng.Slots[0], rng.Slots[len(rng.Slots)-1])
		if err != nil {
			return nil, err
		}
		for _, state := range backfill.SlotStates(rng.Slots, sched, history) {
			window := ir.ScheduleWindowAt(sched.Schedules, sched.Profile, sched.Location, state.At)
			slots = append(slots, api.DAGSlot{
				Slot:        state.At,
				WindowStart: timeOrNil(window.Start),
				Status:      dagSlotStatus(state.Status),
				RunId:       stringOrNil(state.RunID),
				CoveredBy:   timeOrNil(state.CoveredAt),
				Trigger:     toTriggerType(state.Trigger),
				Dates:       toAPIRunDates(slotDates(dag, sched, state)),
			})
		}
	}
	return api.ListDAGSlots200JSONResponse{Slots: slots}, nil
}

// GetDAGMissedSlots returns the slots that came due while a DAG was
// suspended, the scheduler paused, no scheduler ran, or the DAG's latest run
// waited. It reads the ended periods and the scheduler state, and the latest
// run of a DAG with a wait among them, never the DAG's slot or run history.
func (a *API) GetDAGMissedSlots(ctx context.Context, request api.GetDAGMissedSlotsRequestObject) (api.GetDAGMissedSlotsResponseObject, error) {
	dag, err := a.dagRepository.GetDetails(ctx, request.FileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}
	if err := a.requireWorkspaceVisible(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}
	none := api.GetDAGMissedSlots200JSONResponse{}
	if a.periodStore == nil || !canMissSlots(dag) {
		return none, nil
	}
	periods, err := undismissedPeriods(ctx, a.periodStore.Ended, request.FileName)
	if err != nil || len(periods) == 0 {
		return none, err
	}
	missed, err := a.missedSlots(ctx, request.FileName, dag, periods, a.dagFirstSeen(ctx, dag.Name))
	if err != nil {
		return nil, err
	}
	return api.GetDAGMissedSlots200JSONResponse{MissedSlots: missed}, nil
}

// GetDAGListMissedSlots returns each DAG that fileName names and the caller
// can see, in request order, with its missed slots as GetDAGMissedSlots gives
// them. The periods that hold for every DAG and the scheduler state are read
// at most once.
func (a *API) GetDAGListMissedSlots(ctx context.Context, request api.GetDAGListMissedSlotsRequestObject) (api.GetDAGListMissedSlotsResponseObject, error) {
	ctx = persis.WithDAGLookupScope(ctx)
	names, err := dagListFileNames(request.Params.FileName)
	if err != nil {
		return nil, err
	}
	page := api.GetDAGListMissedSlots200JSONResponse{Dags: []api.DAGListMissedSlotsEntry{}, Errors: []string{}}
	if a.periodStore == nil {
		return page, nil
	}
	dags, err := a.visibleDAGsByFile(ctx, names)
	if err != nil {
		return nil, err
	}
	ended, err := a.periodStore.EndedForDAGs(ctx)
	if err != nil {
		return nil, fmt.Errorf("error reading the periods without runs: %w", err)
	}
	state := sync.OnceValue(func() *schedulerstate.State { return a.missedSlotsState(ctx) })
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		listed, ok := dags[name]
		if !ok {
			continue
		}
		missed, err := a.listedMissedSlots(ctx, name, listed, ended, state)
		if err != nil {
			page.Errors = append(page.Errors, fmt.Sprintf("read the missed slots of %s: %v", name, err))
			continue
		}
		page.Dags = append(page.Dags, api.DAGListMissedSlotsEntry{FileName: name, MissedSlots: missed})
	}
	return page, nil
}

// listedMissedSlots returns the missed slots of a listed DAG, or nil. The
// listing holds the DAG's schedule, and what only the definition holds can
// only leave slots out: catch-up, slot retention, build errors, and runs that
// do not read their slot. So the definition is loaded only when the listed
// schedule came due in a period.
func (a *API) listedMissedSlots(ctx context.Context, fileName string, listed *ir.DAG, ended schedulerstate.EndedPeriods, state func() *schedulerstate.State) (*api.MissedSlots, error) {
	if len(listed.Schedule) == 0 {
		return nil, nil
	}
	periods, err := undismissedPeriods(ctx, ended, fileName)
	if err != nil || len(periods) == 0 {
		return nil, err
	}
	sched, err := a.slotSchedule(ctx, fileName, listed)
	if err != nil {
		return nil, err
	}
	firstSeen := state().DAGs[listed.Name].FirstSeen
	if backfill.FindMissed(listed, sched, periods, backfill.Catchup{}, firstSeen, time.Now()).Slots == 0 {
		return nil, nil
	}
	dag, err := a.dagRepository.GetDetails(ctx, fileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, err
	}
	// The file may have moved to another workspace since it was listed.
	if !a.workspaceFilterForContext(ctx).MatchesLabels(dag.Labels) {
		return nil, nil
	}
	if !canMissSlots(dag) {
		return nil, nil
	}
	return a.missedSlots(ctx, fileName, dag, periods, firstSeen)
}

// undismissedPeriods returns the ended periods of a DAG that count: a
// dismissal covers every period that ended by then.
func undismissedPeriods(ctx context.Context, ended schedulerstate.EndedPeriods, fileName string) ([]schedulerstate.Period, error) {
	periods, dismissal, err := ended(ctx, fileName)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(periods, func(period schedulerstate.Period) bool { return !period.To.After(dismissal.At) }), nil
}

// canMissSlots reports whether a DAG can miss slots: it builds, and its runs
// read their slot. The runs of any other DAG all do the same work.
func canMissSlots(dag *ir.DAG) bool {
	return len(dag.BuildErrors) == 0 && backfill.ReadsSlot(dag)
}

// missedSlots returns the slots that came due in periods for a DAG that can
// miss slots, or nil when none did. The DAG's page and the DAG list both tell
// missed slots by it.
func (a *API) missedSlots(ctx context.Context, fileName string, dag *ir.DAG, periods []schedulerstate.Period, firstSeen time.Time) (*api.MissedSlots, error) {
	periods = a.withoutOngoingWait(ctx, dag, periods)
	sched, err := a.slotSchedule(ctx, fileName, dag)
	if err != nil {
		return nil, err
	}
	catchup := scheduler.CatchupAfterOutage(dag, a.config.Queues.Enabled)
	missed := backfill.FindMissed(dag, sched, periods, catchup, firstSeen, time.Now())
	if missed.Slots == 0 {
		return nil, nil
	}
	reasons := make([]api.MissedSlotsReason, 0, len(missed.Reasons))
	for _, reason := range missed.Reasons {
		reasons = append(reasons, api.MissedSlotsReason(reason))
	}
	return &api.MissedSlots{
		Slots: missed.Slots, First: missed.First, Last: missed.Last, Reasons: reasons, Until: missed.Until,
	}, nil
}

// withoutOngoingWait leaves out the waiting periods whose slots do not count
// yet: the slots of a wait count once it is over, so while the DAG's latest
// run waits, a waiting period that ends after its wait began does not.
func (a *API) withoutOngoingWait(ctx context.Context, dag *ir.DAG, periods []schedulerstate.Period) []schedulerstate.Period {
	if !slices.ContainsFunc(periods, isWaiting) {
		return periods
	}
	status, err := a.dagRunMgr.GetLatestStatus(ctx, dag)
	since := backfill.WaitSince(&status)
	if err != nil || since.IsZero() {
		return periods
	}
	return slices.DeleteFunc(slices.Clone(periods), func(period schedulerstate.Period) bool {
		return isWaiting(period) && period.To.After(since)
	})
}

func isWaiting(period schedulerstate.Period) bool {
	return period.Reason == schedulerstate.PeriodWaiting
}

// slotSchedule returns the schedule whose slots the runs of a DAG read.
func (a *API) slotSchedule(ctx context.Context, fileName string, dag *ir.DAG) (backfill.SlotSchedule, error) {
	var profile string
	if slices.ContainsFunc(dag.Schedule, func(s ir.Schedule) bool { return s.Profile != "" }) {
		var err error
		if profile, err = a.defaultRunProfileName(ctx, fileName); err != nil {
			return backfill.SlotSchedule{}, err
		}
	}
	schedules := slices.Clone(dag.Schedule)
	spec.BindScheduleCalendars(schedules, a.calendarSource())
	return backfill.SlotSchedule{Schedules: schedules, Profile: profile, Location: a.serverLocation()}, nil
}

// DismissDAGMissedSlots hides a DAG's missed slots from every user until a
// period that ends after the dismissal adds missed slots. A user who may
// suspend the DAG may dismiss them; one who cannot see it gets not found.
func (a *API) DismissDAGMissedSlots(ctx context.Context, request api.DismissDAGMissedSlotsRequestObject) (api.DismissDAGMissedSlotsResponseObject, error) {
	dag, err := a.dagRepository.GetMetadata(ctx, request.FileName)
	if err != nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", request.FileName),
		}
	}
	if err := a.requireWorkspaceVisible(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireExecuteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}
	if a.periodStore == nil {
		return api.DismissDAGMissedSlots204Response{}, nil
	}
	dismissal := schedulerstate.Dismissal{At: time.Now().UTC(), By: triggerActorFromContext(ctx)}
	if err := a.periodStore.Dismiss(ctx, request.FileName, dismissal); err != nil {
		return nil, fmt.Errorf("error dismissing the missed slots of %s: %w", request.FileName, err)
	}
	a.logAudit(ctx, audit.CategoryDAG, "dag_missed_slots_dismiss", map[string]any{"dag_name": request.FileName})
	return api.DismissDAGMissedSlots204Response{}, nil
}

// dagFirstSeen returns when the scheduler first tracked a DAG, from its
// cached state, or zero when that is unknown.
func (a *API) dagFirstSeen(ctx context.Context, dagName string) time.Time {
	if a.schedulerStateStore == nil {
		return time.Time{}
	}
	watermark, err := a.schedulerStateStore.LoadDAG(ctx, dagName)
	if err != nil {
		logger.Warn(ctx, "Failed to load scheduler state for missed slots", tag.Error(err))
	}
	return watermark.FirstSeen
}

// missedSlotsState returns the scheduler state, empty when it is unknown.
func (a *API) missedSlotsState(ctx context.Context) *schedulerstate.State {
	if a.schedulerStateStore == nil {
		return &schedulerstate.State{}
	}
	state, err := a.schedulerStateStore.Load(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to load scheduler state for missed slots", tag.Error(err))
		return &schedulerstate.State{}
	}
	return state
}

// recordSuspension records the suspension of a DAG that is to resume as a
// period in which its slots did not run. It runs before the resume clears the
// suspension, so a resume never holds without its period; a resume retried
// after the clear failed records the same period, extended to the retry.
func (a *API) recordSuspension(ctx context.Context, fileName string) error {
	if a.periodStore == nil {
		return nil
	}
	since, suspended, err := a.dagRepository.SuspendedSince(ctx, fileName)
	if err != nil {
		return fmt.Errorf("error reading the suspension of %s: %w", fileName, err)
	}
	if !suspended {
		return nil
	}
	if err := a.periodStore.AddSuspended(ctx, fileName, schedulerstate.Period{From: since, To: time.Now()}); err != nil {
		return fmt.Errorf("error recording the suspension of %s: %w", fileName, err)
	}
	return nil
}

// slotDates returns the dates a slot's run recorded, or, for a slot without
// a run, whose run is no longer in history, or whose run recorded none, the
// dates the DAG would give it now.
func slotDates(dag *ir.DAG, sched backfill.SlotSchedule, state backfill.Slot) []ir.DateValue {
	if state.RunRecorded && len(state.Dates) > 0 {
		return state.Dates
	}
	return backfill.SlotDates(dag, sched, state.At)
}

func (a *API) ListBackfills(ctx context.Context, request api.ListBackfillsRequestObject) (api.ListBackfillsResponseObject, error) {
	store, err := a.requireBackfillStore()
	if err != nil {
		return nil, err
	}
	records, err := store.List(ctx, valueOf(request.Params.Dag))
	if err != nil {
		return nil, err
	}
	backfills := make([]api.Backfill, 0, len(records))
	running := a.schedulerActive(ctx)
	for _, record := range records {
		if !a.canAccessWorkspace(ctx, backfillWorkspace(record)) {
			continue
		}
		report, err := backfill.Describe(ctx, store, a.readRun, record)
		if err != nil {
			return nil, err
		}
		backfills = append(backfills, toAPIBackfill(report, running))
	}
	return api.ListBackfills200JSONResponse{Backfills: backfills}, nil
}

func (a *API) GetBackfill(ctx context.Context, request api.GetBackfillRequestObject) (api.GetBackfillResponseObject, error) {
	item, err := a.backfillDetails(ctx, request.BackfillId)
	if err != nil {
		return nil, err
	}
	return api.GetBackfill200JSONResponse(item), nil
}

// GetBackfillData returns a backfill for SSE.
// Identifier format: the backfill ID.
func (a *API) GetBackfillData(ctx context.Context, id string) (any, error) {
	return a.backfillDetails(ctx, id)
}

// backfillDetails reports one backfill with why it waits.
func (a *API) backfillDetails(ctx context.Context, id string) (api.Backfill, error) {
	_, report, err := a.backfillReport(ctx, id)
	if err != nil {
		return api.Backfill{}, err
	}
	item := toAPIBackfill(report, a.schedulerActive(ctx))
	if a.queueStore != nil && a.procRepository != nil {
		wait, err := backfill.WaitReason(ctx, report, backfill.QueueView{
			Items: a.queueStore,
			Procs: aliveRuns{a.procRepository},
			Limit: a.config.QueueLimit,
		}, a.config.Core.Location)
		if err != nil {
			return api.Backfill{}, err
		}
		item.Waiting = stringOrNil(wait.Reason)
		item.WaitingRunId = stringOrNil(wait.RunID)
	}
	return item, nil
}

// aliveRuns counts a queue's runs in progress on this server's processes.
type aliveRuns struct{ procs processRepository }

func (r aliveRuns) CountAlive(ctx context.Context, groupName string) (int, error) {
	alive, err := r.procs.ListAllAlive(ctx)
	return len(alive[groupName]), err
}

func (a *API) ListBackfillSlots(ctx context.Context, request api.ListBackfillSlotsRequestObject) (api.ListBackfillSlotsResponseObject, error) {
	_, report, err := a.backfillReport(ctx, request.BackfillId)
	if err != nil {
		return nil, err
	}
	var matching []backfill.SlotReport
	for _, slot := range report.Slots {
		if request.Params.State == nil || string(*request.Params.State) == string(slot.State) {
			matching = append(matching, slot)
		}
	}
	offset := min(max(valueOf(request.Params.Offset), 0), len(matching))
	limit := valueOf(request.Params.Limit)
	if limit <= 0 {
		limit = defaultBackfillSlotPage
	}
	limit = min(limit, maxBackfillSlotPage)
	page := matching[offset:min(offset+limit, len(matching))]
	slots := make([]api.BackfillSlot, 0, len(page))
	for _, slot := range page {
		item := api.BackfillSlot{Slot: slot.At, State: api.BackfillSlotState(slot.State), RunId: stringOrNil(slot.RunID)}
		if slot.OtherDefinition {
			item.OtherDefinition = ptrOf(true)
		}
		slots = append(slots, item)
	}
	return api.ListBackfillSlots200JSONResponse{Slots: slots, Total: len(matching)}, nil
}

func (a *API) DismissBackfill(ctx context.Context, request api.DismissBackfillRequestObject) (api.DismissBackfillResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	store, err := a.requireBackfillStore()
	if err != nil {
		return nil, err
	}
	if err := a.requireBackfillExecute(ctx, store, request.BackfillId); err != nil {
		return nil, err
	}
	record, changed, err := a.backfillService(store).Dismiss(ctx, request.BackfillId, triggerActorFromContext(ctx))
	// A dismissal stays recorded when a later step fails, so it is audited
	// before the error is answered.
	if changed {
		a.logAudit(ctx, audit.CategoryDAG, "backfill_dismiss", map[string]any{
			"dag_name":    record.DAGName,
			"backfill_id": record.ID,
		})
	}
	switch {
	case errors.Is(err, backfill.ErrNotFound):
		return nil, backfillNotFound(request.BackfillId)
	case errors.Is(err, backfill.ErrOpen):
		return api.DismissBackfill409JSONResponse{Code: api.ErrorCodeConflict, Message: err.Error()}, nil
	case err != nil:
		return nil, err
	}
	return api.DismissBackfill204Response{}, nil
}

func (a *API) CancelBackfill(ctx context.Context, request api.CancelBackfillRequestObject) (api.CancelBackfillResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	store, err := a.requireBackfillStore()
	if err != nil {
		return nil, err
	}
	if err := a.requireBackfillExecute(ctx, store, request.BackfillId); err != nil {
		return nil, err
	}
	stopRunning := request.Body != nil && valueOf(request.Body.StopRunning)
	record, err := a.backfillService(store).Cancel(ctx, request.BackfillId, a.backfillRunControl(), stopRunning)
	switch {
	case errors.Is(err, backfill.ErrNotFound):
		return nil, backfillNotFound(request.BackfillId)
	case errors.Is(err, backfill.ErrEnded):
		return api.CancelBackfill409JSONResponse{Code: api.ErrorCodeBadRequest, Message: fmt.Sprintf("backfill %s has already ended %s", record.ID, record.Status)}, nil
	case err != nil:
		return nil, err
	}
	a.logAudit(ctx, audit.CategoryDAG, "backfill_cancel", map[string]any{
		"dag_name":     record.DAGName,
		"backfill_id":  record.ID,
		"stop_running": stopRunning,
	})
	report, err := backfill.Describe(ctx, store, a.readRun, record)
	if err != nil {
		return nil, err
	}
	return api.CancelBackfill200JSONResponse(toAPIBackfill(report, a.schedulerActive(ctx))), nil
}

func (a *API) ResumeBackfill(ctx context.Context, request api.ResumeBackfillRequestObject) (api.ResumeBackfillResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	// A dry run admits nothing.
	if request.Body == nil || !valueOf(request.Body.DryRun) {
		if err := a.requireAdmission(); err != nil {
			return nil, err
		}
	}
	store, err := a.requireBackfillStore()
	if err != nil {
		return nil, err
	}
	if err := a.requireBackfillExecute(ctx, store, request.BackfillId); err != nil {
		return nil, err
	}
	record, err := store.Get(ctx, request.BackfillId)
	if err != nil {
		return nil, err
	}
	dag, sched, err := a.backfillDAG(ctx, backfillFileName(record))
	if err != nil {
		return nil, err
	}
	sched.Profile = record.Options.Profile
	req := backfill.ResumeRequest{ID: record.ID, DAG: dag, Schedule: sched, MaxSlots: a.config.Scheduler.BackfillMaxSlots}
	if body := request.Body; body != nil {
		req.MaxConcurrency = valueOf(body.MaxConcurrency)
		req.OnFailure = backfill.OnFailure(valueOf(body.OnFailure))
		req.DryRun = valueOf(body.DryRun)
		req.Revision = valueOf(body.Revision)
	}
	if !req.DryRun && !a.config.Queues.Enabled {
		return nil, badRequest("a backfill runs through the DAG's queue; set queues.enabled to true")
	}
	result, err := a.backfillService(store).Resume(ctx, req, a.backfillRunControl())
	maxConcurrency := record.Options.MaxConcurrency
	if req.MaxConcurrency > 0 {
		maxConcurrency = req.MaxConcurrency
	}
	response, respErr := a.backfillSubmitResponse(ctx, store, dag, maxConcurrency, record.Options.Params, result)
	if respErr != nil {
		return nil, respErr
	}
	if errors.Is(err, backfill.ErrStalePlan) {
		return api.ResumeBackfill409JSONResponse(response), nil
	}
	if err != nil {
		return nil, backfillError(err)
	}
	if result.Record != nil && !req.DryRun {
		a.logAudit(ctx, audit.CategoryDAG, "backfill_resume", map[string]any{
			"dag_name":    record.DAGName,
			"backfill_id": record.ID,
			"slots":       len(result.Record.Slots),
		})
	}
	return api.ResumeBackfill200JSONResponse(response), nil
}

// backfillProfile is the profile a backfill runs under, chosen as for a
// single run. A requested profile needs an administrator when it is
// protected. An empty request is the DAG's saved default, the profile the
// scheduler uses, which needs none.
func (a *API) backfillProfile(ctx context.Context, fileName string, requested string) (string, error) {
	if strings.TrimSpace(requested) == "" {
		return a.defaultRunProfileName(ctx, fileName)
	}
	return a.ensureRunnableRuntimeProfile(ctx, requested)
}

// backfillDAG loads the DAG of a backfill, checks the caller may run it, and
// returns how its slots fire. The caller sets the profile of the schedule.
func (a *API) backfillDAG(ctx context.Context, fileName string) (*ir.DAG, backfill.SlotSchedule, error) {
	dag, err := a.dagRepository.GetDetails(ctx, fileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, backfill.SlotSchedule{}, &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("DAG %s not found", fileName),
		}
	}
	if err := a.requireExecuteForWorkspace(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, backfill.SlotSchedule{}, err
	}
	// A backfill queues its runs in the namespace, and library runs are never
	// queued.
	if err := a.checkNamespaceDAGRun(ctx, fileName, dag); err != nil {
		return nil, backfill.SlotSchedule{}, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("%s is a library DAG, and a backfill queues its runs, which library runs never are: "+
				"start one slot of it with library=true and scheduleTime, or move it into the namespace to backfill it", fileName),
		}
	}
	if err := buildErrorsToAPIError(dag.BuildErrors); err != nil {
		return nil, backfill.SlotSchedule{}, err
	}
	schedules := slices.Clone(dag.Schedule)
	spec.BindScheduleCalendars(schedules, a.calendarSource())
	return dag, backfill.SlotSchedule{Schedules: schedules, Location: a.serverLocation()}, nil
}

// requireBackfillExecute allows changes to a backfill to a user who may run
// DAGs in the workspace its labels name. The record keeps them, so a
// backfill whose DAG is gone or does not build is checked alike.
func (a *API) requireBackfillExecute(ctx context.Context, store backfill.Store, id string) error {
	record, err := store.Get(ctx, id)
	if errors.Is(err, backfill.ErrNotFound) {
		return backfillNotFound(id)
	}
	if err != nil {
		return err
	}
	if err := a.requireWorkspaceVisible(ctx, backfillWorkspace(record)); err != nil {
		return err
	}
	return a.requireExecuteForWorkspace(ctx, backfillWorkspace(record))
}

// backfillWorkspace returns the workspace a backfill belongs to.
func backfillWorkspace(record *backfill.Record) string {
	return dagWorkspaceName(&ir.DAG{Labels: record.Labels})
}

func (a *API) backfillReport(ctx context.Context, id string) (backfill.Store, backfill.Report, error) {
	store, err := a.requireBackfillStore()
	if err != nil {
		return nil, backfill.Report{}, err
	}
	record, err := store.Get(ctx, id)
	if errors.Is(err, backfill.ErrNotFound) {
		return nil, backfill.Report{}, backfillNotFound(id)
	}
	if err != nil {
		return nil, backfill.Report{}, err
	}
	if err := a.requireWorkspaceVisible(ctx, backfillWorkspace(record)); err != nil {
		return nil, backfill.Report{}, err
	}
	report, err := backfill.Describe(ctx, store, a.readRun, record)
	return store, report, err
}

// backfillSubmitResponse reports a submit's plan, with how it would run at
// maxConcurrency with params, and the backfill it created or found.
func (a *API) backfillSubmitResponse(ctx context.Context, store backfill.Store, dag *ir.DAG, maxConcurrency int, params string, result backfill.SubmitResult) (api.BackfillSubmitResponse, error) {
	outlook, err := backfill.LoadOutlook(ctx, a.dagRunRepository, dag, maxConcurrency, a.config.QueueLimit(dag.ProcGroup()))
	if err != nil {
		return api.BackfillSubmitResponse{}, err
	}
	suspended, err := a.dagRepository.IsSuspended(ctx, dag.SuspendFlagName())
	given, _ := spec.ParamNames(params)
	warnings := result.Plan.Warnings(backfill.WarningInput{
		SchedulerRunning: a.schedulerActive(ctx),
		Suspended:        err == nil && suspended,
		DAG:              dag,
		Outlook:          outlook,
		GivenParams:      given,
	})
	response := api.BackfillSubmitResponse{Plan: toAPIBackfillPlan(result.Plan, outlook, warnings)}
	if result.Record != nil {
		report, err := backfill.Describe(ctx, store, a.readRun, result.Record)
		if err != nil {
			return response, err
		}
		item := toAPIBackfill(report, a.schedulerActive(ctx))
		response.Backfill = &item
		response.Existing = &result.Existing
	}
	return response, nil
}

// latestBackfill reports the backfill of a DAG an operator should see, as
// backfill.Latest picks it, or nil.
func (a *API) latestBackfill(ctx context.Context, fileName string) (*api.LatestBackfill, error) {
	if a.backfillStore == nil {
		return nil, nil
	}
	dag, err := a.dagRepository.GetDetails(ctx, fileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil {
		return nil, err
	}
	schedules := slices.Clone(dag.Schedule)
	spec.BindScheduleCalendars(schedules, a.calendarSource())
	sched := backfill.SlotSchedule{Schedules: schedules, Location: a.serverLocation()}
	report, err := backfill.Latest(ctx, a.backfillStore, a.readRun, a.dagRunRepository, dag, sched)
	if err != nil || report == nil {
		return nil, err
	}
	item := toAPIBackfill(*report, a.schedulerActive(ctx))
	return &item, nil
}

// scopeToBackfill narrows a list of a backfill's runs to its DAG and, unless
// the list names a range, to the runs created since the backfill was
// submitted. The list then reaches runs from before today without scanning
// the history of every DAG. A backfill without a record keeps the list as
// it is.
func (a *API) scopeToBackfill(ctx context.Context, query *persis.DAGRunListOptions) error {
	if query.BackfillID == "" || a.backfillStore == nil {
		return nil
	}
	record, err := a.backfillStore.Get(ctx, query.BackfillID)
	if errors.Is(err, backfill.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if query.Name == "" && query.ExactName == "" {
		query.ExactName = record.DAGName
	}
	if query.From.IsZero() && query.To.IsZero() {
		// A run is listed by its creation to the second.
		query.From = persis.NewUTC(record.CreatedAt.Truncate(time.Second))
	}
	return nil
}

// backfillFileName returns the API name of the DAG file a backfill records
// by its path.
func backfillFileName(record *backfill.Record) string {
	return fileutil.TrimYAMLFileExtension(filepath.Base(record.DAGFile))
}

func (a *API) requireBackfillStore() (backfill.Store, error) {
	if a.backfillStore == nil {
		return nil, &Error{HTTPStatus: http.StatusServiceUnavailable, Code: api.ErrorCodeInternalError, Message: "backfills are not available on this server"}
	}
	return a.backfillStore, nil
}

func (a *API) backfillService(store backfill.Store) *backfill.Service {
	return &backfill.Service{Store: store, History: a.dagRunRepository}
}

func (a *API) readRun(ctx context.Context, ref ir.DAGRunRef) (*ir.DAGRunStatus, error) {
	attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return nil, err
	}
	return attempt.ReadStatus(ctx)
}

// backfillRunControl withdraws a queued run as the dequeue endpoint does
// and stops an active run as the stop endpoint does.
func (a *API) backfillRunControl() backfill.RunControl {
	return backfill.RunControl{
		ReadRun: a.readRun,
		Withdraw: func(ctx context.Context, ref ir.DAGRunRef) error {
			queueName, err := a.queueNameForDAGRun(ctx, ref)
			if err != nil {
				return err
			}
			return a.procRepository.WithLock(ctx, queueName, func() error {
				if err := queue.AbortQueuedDAGRun(ctx, a.dagRunRepository, ref); err != nil {
					return err
				}
				if _, err := a.queueStore.DequeueByDAGRunID(ctx, queueName, ref); err != nil && !errors.Is(err, queue.ErrQueueItemNotFound) {
					return err
				}
				return nil
			})
		},
		Stop: func(ctx context.Context, ref ir.DAGRunRef) error {
			attempt, err := a.dagRunRepository.FindAttempt(ctx, ref)
			if err != nil {
				return err
			}
			dag, err := attempt.ReadDAG(ctx)
			if err != nil {
				return err
			}
			return a.dagRunMgr.Stop(ctx, dag, ref.ID)
		},
	}
}

// schedulerActive reports whether a scheduler is known to run backfills.
func (a *API) schedulerActive(ctx context.Context) bool {
	running, _ := a.schedulerRunning(ctx)
	return running
}

func toAPIBackfill(report backfill.Report, schedulerRunning bool) api.Backfill {
	record := report.Record
	status := api.BackfillStatus(record.Status)
	if record.Open() {
		status = api.BackfillStatusRunning
		if !schedulerRunning {
			status = api.BackfillStatusWaitingForScheduler
		}
	}
	counts := make(map[string]int, len(report.Counts))
	for state, n := range report.Counts {
		counts[string(state)] = n
	}
	return api.Backfill{
		Id:             record.ID,
		Dag:            record.DAGName,
		FileName:       stringOrNil(backfillFileName(record)),
		Status:         status,
		SubmittedAt:    record.CreatedAt,
		EndedAt:        timeOrNil(record.EndedAt),
		Actor:          stringOrNil(record.Actor),
		Generation:     &record.Generation,
		Rerun:          api.BackfillRerun(record.Options.Rerun),
		MaxConcurrency: record.Options.MaxConcurrency,
		OnFailure:      api.BackfillOnFailure(record.Options.OnFailure),
		SlotCount:      len(record.Slots),
		Counts:         counts,
		SecondsLeft:    secondsOrNil(report.Estimate),
		Failures:       toAPIBackfillFailures(report.Failures),
	}
}

// secondsOrNil is d in whole seconds, or nil when it is zero.
func secondsOrNil(d time.Duration) *int {
	if d <= 0 {
		return nil
	}
	return new(int(d.Round(time.Second) / time.Second))
}

func toAPIBackfillFailures(failures []backfill.Failure) *[]api.BackfillFailure {
	if len(failures) == 0 {
		return nil
	}
	out := make([]api.BackfillFailure, len(failures))
	for i, failure := range failures {
		out[i] = api.BackfillFailure{
			Step:  stringOrNil(failure.Step),
			Error: stringOrNil(failure.Error),
			Slots: failure.Slots,
			Slot:  failure.At,
			RunId: failure.RunID,
		}
	}
	return &out
}

func toAPIBackfillPlan(plan backfill.Plan, outlook backfill.Outlook, warnings []string) api.BackfillPlan {
	out := api.BackfillPlan{
		Dag:         plan.DAGName,
		From:        timeOrNil(plan.From),
		To:          timeOrNil(plan.To),
		Clamped:     &plan.Clamped,
		By:          stringOrNil(plan.By),
		FromDate:    stringOrNil(dateText(plan.FromDate)),
		ToDate:      stringOrNil(dateText(plan.ToDate)),
		Rerun:       api.BackfillRerun(plan.Rerun),
		Concurrency: outlook.Concurrency,
		QueueLimit:  outlook.QueueLimit,
		Revision:    plan.Revision,
		Slots:       make([]api.BackfillPlanSlot, 0, len(plan.Slots)),
	}
	if estimate := outlook.Estimate(len(plan.Runs())); estimate > 0 {
		out.EstimateSeconds = new(int(estimate.Round(time.Second).Seconds()))
	}
	if out.Rerun == "" {
		out.Rerun = api.BackfillRerun(backfill.RerunNone)
	}
	out.RunCounts.None = plan.RunCounts[backfill.RerunNone]
	out.RunCounts.Failed = plan.RunCounts[backfill.RerunFailed]
	out.RunCounts.All = plan.RunCounts[backfill.RerunAll]
	if plan.OtherCadence > 0 {
		out.OtherCadence = &plan.OtherCadence
	}
	if plan.DefinitionChanged {
		out.DefinitionChanged = ptrOf(true)
	}
	if len(warnings) > 0 {
		out.Warnings = &warnings
	}
	for _, slot := range plan.Slots {
		out.Slots = append(out.Slots, api.BackfillPlanSlot{
			Slot:        slot.At,
			WindowStart: timeOrNil(slot.Window.Start),
			WindowEnd:   slot.At,
			Action:      api.BackfillPlanSlotAction(slot.Action),
			RunId:       stringOrNil(slot.RunID),
			CoveredBy:   timeOrNil(slot.CoveredAt),
			Dates:       toAPIRunDates(slot.Dates),
		})
	}
	return out
}

// toAPIRunDates converts a run's dates, or returns nil when there are none.
func toAPIRunDates(dates []ir.DateValue) *[]api.RunDateValue {
	if len(dates) == 0 {
		return nil
	}
	out := make([]api.RunDateValue, 0, len(dates))
	for _, date := range dates {
		value := api.RunDateValue{Name: date.Name}
		if date.List {
			value.List = new(true)
			value.Values = new(slices.Clone(date.Values))
		} else {
			value.Value = new(date.Value)
		}
		out = append(out, value)
	}
	return &out
}

func dateText(d ir.CivilDate) string {
	if d.IsZero() {
		return ""
	}
	return d.String()
}

func dagSlotStatus(status backfill.SlotStatus) api.DAGSlotStatus {
	switch status {
	case backfill.SlotSucceeded:
		return api.DAGSlotStatusSucceeded
	case backfill.SlotFailed:
		return api.DAGSlotStatusFailed
	case backfill.SlotActive:
		return api.DAGSlotStatusActive
	case backfill.SlotMissing:
		return api.DAGSlotStatusMissing
	}
	return api.DAGSlotStatusMissing
}

func backfillError(err error) error {
	if errors.Is(err, backfill.ErrInvalidRequest) {
		return badRequest("%s", err.Error())
	}
	return err
}

func backfillNotFound(id string) error {
	return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: fmt.Sprintf("backfill %s not found", id)}
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func stringOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
