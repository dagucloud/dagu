// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v3/internal/backfill"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
)

// DAGChangeType identifies the kind of DAG lifecycle event.
type DAGChangeType = persis.DAGChangeType

const (
	DAGChangeAdded   = persis.DAGChangeAdded
	DAGChangeUpdated = persis.DAGChangeUpdated
	DAGChangeDeleted = persis.DAGChangeDeleted
)

// DAGChangeEvent represents a DAG lifecycle event.
type DAGChangeEvent = persis.DAGChangeEvent

// DAGEntry pairs a DAG definition with its stable persistence identity.
type DAGEntry = persis.DAGEntry

const deletedWatermarkGrace = 2 * time.Minute

// PlannedRun represents a run that the TickPlanner has decided should be dispatched.
type PlannedRun struct {
	DAGEntry
	RunID         string
	ScheduledTime time.Time
	TriggerType   ir.TriggerType
	ScheduleType  ScheduleType
	Schedule      ir.Schedule
	Fingerprint   string
}

// DispatchFunc dispatches a catch-up or scheduled run for the given DAG.
type DispatchFunc func(ctx context.Context, entry DAGEntry, runID string, triggerType ir.TriggerType, scheduleTime time.Time, params string) error

// IsRunningFunc checks if a DAG has any active run.
type IsRunningFunc func(ctx context.Context, dag *ir.DAG) (bool, error)

// GetLatestStatusFunc retrieves the latest status of a DAG.
type GetLatestStatusFunc func(ctx context.Context, dag *ir.DAG) (ir.DAGRunStatus, error)

// IsSuspendedFunc checks whether a DAG is currently suspended.
type IsSuspendedFunc func(ctx context.Context, dagName string) (bool, error)

// SuspensionSnapshotFunc reads the suspensions once and returns a check that
// answers as an IsSuspendedFunc would at that read.
type SuspensionSnapshotFunc func(ctx context.Context) (IsSuspendedFunc, error)

// StopFunc stops a running DAG.
type StopFunc func(ctx context.Context, dag *ir.DAG) error

// RestartFunc restarts a DAG unconditionally.
type RestartFunc func(ctx context.Context, entry DAGEntry, scheduleTime time.Time) error

// EnqueueFunc enqueues a catchup run for the given DAG.
type EnqueueFunc func(ctx context.Context, entry DAGEntry, runID string, triggerType ir.TriggerType, scheduleTime time.Time, params string) error

// IsQueuedFunc checks if a DAG has any pending queued items.
type IsQueuedFunc func(ctx context.Context, dag *ir.DAG) (bool, error)

// HasGlobalQueueFunc reports whether a run of a DAG with params is admitted
// to a configured queue.
type HasGlobalQueueFunc func(ctx context.Context, dag *ir.DAG, params string) (bool, error)

// RunExistsFunc checks whether a durable dag-run record already exists.
type RunExistsFunc func(ctx context.Context, dag *ir.DAG, runID string) (bool, error)

// BackfillGuardFunc runs enqueue for a catchup slot unless a backfill holds
// the slot: its latest backfill run is active or succeeded. The check and
// enqueue are serialized with the backfill's own dispatch, so the two never
// both run a slot. It reports whether a backfill holds the slot.
type BackfillGuardFunc func(ctx context.Context, entry DAGEntry, slot time.Time, enqueue func() error) (bool, error)

// RecordSkippedSlotFunc records that a schedule slot was not run, and why.
type RecordSkippedSlotFunc func(ctx context.Context, dagName string, slot time.Time, schedule, reason string) error

// WaitingSinceFunc returns when the wait began that holds back a DAG's live
// slots: every run that holds them back waits for a condition of its
// wait_for, and the earliest of these waits began then. It returns zero when
// one of these runs works.
type WaitingSinceFunc func(ctx context.Context, dag *ir.DAG) (time.Time, error)

// TickPlannerConfig holds the dependencies for creating a TickPlanner.
type TickPlannerConfig struct {
	StateStore      schedulerstate.Store
	IsSuspended     IsSuspendedFunc
	GetLatestStatus GetLatestStatusFunc
	IsRunning       IsRunningFunc
	Dispatch        DispatchFunc
	Stop            StopFunc
	Restart         RestartFunc
	Clock           Clock
	Location        *time.Location // timezone for cron schedule evaluation
	SlotSeed        string         // seed of each slot's run ID; see GenerateSlotRunID
	Events          <-chan DAGChangeEvent
	ProfileResolver DAGProfileResolver

	// SuspensionSnapshot decides the suspension of every DAG of a tick from
	// one read. Nil checks each DAG with IsSuspended.
	SuspensionSnapshot SuspensionSnapshotFunc
	// QueuesEnabled indicates whether the queue subsystem is active.
	// When false, catchup buffers are not populated.
	QueuesEnabled bool
	// Enqueue enqueues a catchup run. Nil when queues are disabled.
	Enqueue EnqueueFunc
	// IsQueued checks if a DAG has any pending queued items.
	IsQueued IsQueuedFunc
	// HasGlobalQueue reports a scheduled run whose queue is configured. The
	// run waits for queue capacity instead of starting as its schedule fires.
	HasGlobalQueue HasGlobalQueueFunc
	// RunExists checks whether a durable dag-run record already exists.
	RunExists RunExistsFunc
	// RecordSkippedSlot records a slot the planner declined to run. Nil
	// records nothing.
	RecordSkippedSlot RecordSkippedSlotFunc
	// BackfillGuard keeps catchup off a slot a backfill holds. Nil holds
	// none.
	BackfillGuard BackfillGuardFunc
	// RecoveryWindow returns how far back startup replays slots missed while
	// the lock passed from a failed scheduler, or 0 after a normal start.
	RecoveryWindow func() time.Duration
	// Periods records the time no scheduler ran, and the slots that waits
	// held back. Nil records none.
	Periods schedulerstate.PeriodStore
	// WaitingSince tells whether the runs that hold back a slot wait. Nil
	// records no slot as held back by a wait.
	WaitingSince WaitingSinceFunc
	// BeforeFlush reports whether Init and Stop may save the state, as each
	// is about to. Nil allows every save.
	BeforeFlush func(ctx context.Context) bool

	// scheduledSince is when the planner's DAGs came to be scheduled, such
	// as when their namespace was created. A planner that finds no saved
	// last tick replays no slot before it. Zero replays the whole catch-up
	// window.
	scheduledSince time.Time
}

// TickPlanner is the unified scheduling decision module.
// Given the current time, it determines which start-schedule runs should dispatch,
// tracks progress via watermarks, and reacts to DAG lifecycle changes.
//
// Thread safety:
//   - entries, buffers, deletedGrace, pendingOutages, and outageWarnedAt are
//     protected by entryMu (accessed from drainEvents goroutine and cronLoop's
//     Plan).
//   - watermarkState and the saved catch-up slots are shared with the flusher
//     goroutine and protected by mu.
//   - flushMu spans a flush's snapshot and save, so a later snapshot is never
//     overwritten by an earlier one. Lock order: entryMu, flushMu, mu.
//   - Plan() holds entryMu during I/O calls (IsSuspended, IsRunning,
//     GetLatestStatus). This is intentional: the lock prevents
//     event processing during planning, ensuring a consistent snapshot of
//     entries for the entire plan cycle.
//   - Plan() resolves DAG profiles before the main planning lock, then
//     revalidates the entry snapshot under entryMu before producing work.
//   - lastPlanResult is accessed only from cronLoop (Plan writes, Advance reads)
//     and requires no lock. See field comment for details.
type TickPlanner struct {
	cfg TickPlannerConfig

	// watermark state (protected by mu)
	mu             sync.RWMutex
	watermarkState *schedulerstate.State
	// catchup holds the catch-up slots saved for a restart to replay, by
	// DAG, catchupDirty whether Flush has yet to write them, catchupGen
	// counts the changes to them, and catchupStored whether the record last
	// written holds any.
	catchup       map[string][]time.Time
	catchupDirty  bool
	catchupGen    uint64
	catchupStored bool
	// firstTick is the minute Init counted the first tick to run, until a
	// tick is planned, resumed, or advanced (protected by mu).
	firstTick time.Time
	// replayFloor is cfg.scheduledSince when Init found no saved last tick,
	// and zero otherwise; catch-up replays no slot before it (protected by
	// mu).
	replayFloor time.Time
	flushMu     sync.Mutex
	// saved is the snapshot Flush last wrote. It is never modified.
	saved atomic.Pointer[schedulerstate.State]

	// per-DAG tracking (protected by entryMu)
	entryMu      sync.Mutex
	entries      map[string]*plannerEntry
	buffers      map[string]*ScheduleBuffer
	deletedGrace map[string]time.Time
	// pendingOutages are the outages whose periods failed to record, retried
	// as each tick is planned.
	pendingOutages []schedulerstate.Period
	// outageWarnedAt is when the planner last warned that outages failed to
	// record, or zero while they record.
	outageWarnedAt time.Time

	// lastPlanResult holds the runs from the most recent Plan() call.
	// It is written by Plan() and read by Advance(). Both are called
	// sequentially from the same goroutine (cronLoop in scheduler.go),
	// so no lock is needed. Do NOT call Plan() or Advance() from
	// different goroutines without external synchronization.
	lastPlanResult []PlannedRun

	// lifecycle
	lifecycleMu sync.Mutex
	started     atomic.Bool
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}

type latestScheduledSlotState int

const (
	latestScheduledSlotUnknown latestScheduledSlotState = iota
	latestScheduledSlotCurrent
	latestScheduledSlotStale
)

// plannerEntry tracks a single DAG's scheduling metadata.
type plannerEntry struct {
	DAGEntry
}

type plannerEntrySnapshot struct {
	dagName string
	DAGEntry
}

type activeDAGSchedules struct {
	profile string
	start   []ir.Schedule
	stop    []ir.Schedule
	restart []ir.Schedule
}

// NewTickPlanner creates a new TickPlanner with the given configuration.
// Nil config fields are replaced with no-op defaults, except RunExists which
// fails closed when it is not configured.
func NewTickPlanner(cfg TickPlannerConfig) *TickPlanner {
	if cfg.StateStore == nil {
		cfg.StateStore = noopStateStore{}
	}
	if cfg.IsSuspended == nil {
		cfg.IsSuspended = func(context.Context, string) (bool, error) { return false, nil }
	}
	if cfg.IsRunning == nil {
		cfg.IsRunning = func(context.Context, *ir.DAG) (bool, error) { return false, nil }
	}
	if cfg.GetLatestStatus == nil {
		cfg.GetLatestStatus = func(context.Context, *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		}
	}
	if cfg.Stop == nil {
		cfg.Stop = func(context.Context, *ir.DAG) error { return nil }
	}
	if cfg.Restart == nil {
		cfg.Restart = func(context.Context, DAGEntry, time.Time) error { return nil }
	}
	if cfg.IsQueued == nil {
		cfg.IsQueued = func(context.Context, *ir.DAG) (bool, error) { return false, nil }
	}
	if cfg.RunExists == nil {
		cfg.RunExists = func(context.Context, *ir.DAG, string) (bool, error) {
			return false, fmt.Errorf("runExists not configured")
		}
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Location == nil {
		cfg.Location = time.Local
	}
	if cfg.RecoveryWindow == nil {
		cfg.RecoveryWindow = func() time.Duration { return 0 }
	}
	if cfg.Dispatch == nil {
		cfg.Dispatch = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error {
			return fmt.Errorf("dispatch not configured")
		}
	}
	return &TickPlanner{
		cfg:          cfg,
		entries:      make(map[string]*plannerEntry),
		buffers:      make(map[string]*ScheduleBuffer),
		deletedGrace: make(map[string]time.Time),
		catchup:      make(map[string][]time.Time),
	}
}

func (tp *TickPlanner) activeDAGSchedules(ctx context.Context, entry DAGEntry) (activeDAGSchedules, bool) {
	dag := entry.DAG
	if dag == nil {
		return activeDAGSchedules{}, true
	}
	if !hasProfileScopedSchedules(dag.Schedule, dag.StopSchedule, dag.RestartSchedule) {
		return activeDAGSchedules{
			start:   dag.Schedule,
			stop:    dag.StopSchedule,
			restart: dag.RestartSchedule,
		}, true
	}
	profile, ok := tp.resolveDAGProfile(ctx, entry.DefinitionID, dag)
	if !ok {
		return activeDAGSchedules{}, false
	}
	return activeDAGSchedules{
		profile: profile,
		start:   filterSchedulesByProfile(dag.Schedule, profile),
		stop:    filterSchedulesByProfile(dag.StopSchedule, profile),
		restart: filterSchedulesByProfile(dag.RestartSchedule, profile),
	}, true
}

func hasProfileScopedSchedules(scheduleGroups ...[]ir.Schedule) bool {
	for _, schedules := range scheduleGroups {
		for _, schedule := range schedules {
			if schedule.Profile != "" {
				return true
			}
		}
	}
	return false
}

func (tp *TickPlanner) resolveDAGProfile(ctx context.Context, definitionID string, dag *ir.DAG) (string, bool) {
	if tp.cfg.ProfileResolver == nil {
		return "", true
	}
	if definitionID == "" {
		logger.Error(ctx, "Failed to resolve DAG profile: definition ID is empty",
			tag.DAG(dag.Name),
		)
		return "", false
	}
	profile, err := tp.cfg.ProfileResolver.ResolveProfile(ctx, definitionID)
	if err != nil {
		logger.Error(ctx, "Failed to resolve DAG profile",
			tag.DAG(dag.Name),
			tag.Error(err),
		)
		return "", false
	}
	return profile, true
}

func filterSchedulesByProfile(schedules []ir.Schedule, profile string) []ir.Schedule {
	filtered := make([]ir.Schedule, 0, len(schedules))
	for _, schedule := range schedules {
		if scheduleMatchesProfile(schedule, profile) {
			filtered = append(filtered, schedule)
		}
	}
	return filtered
}

func scheduleMatchesProfile(schedule ir.Schedule, profile string) bool {
	return schedule.Profile == "" || schedule.Profile == profile
}

// Init loads watermark state and computes catchup buffers for existing definitions.
func (tp *TickPlanner) Init(ctx context.Context, entries []DAGEntry) error {
	tp.entryMu.Lock()
	defer tp.entryMu.Unlock()

	validEntries := make([]DAGEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.DAG != nil {
			validEntries = append(validEntries, entry)
		}
	}
	entries = validEntries

	for _, entry := range entries {
		tp.entries[entry.DAG.Name] = &plannerEntry{DAGEntry: entry}
	}

	state, err := tp.cfg.StateStore.Load(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to load watermark state", tag.Error(err))
		state = &schedulerstate.State{DAGs: make(map[string]schedulerstate.DAGWatermark)}
	}
	if state.DAGs == nil {
		state.DAGs = make(map[string]schedulerstate.DAGWatermark)
	}
	catchup, err := tp.cfg.StateStore.LoadCatchup(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to load saved catch-up slots", tag.Error(err))
	}
	if catchup == nil {
		catchup = make(map[string][]time.Time)
	}
	catchupStored := len(catchup) > 0
	catchupDirty := false

	// Prune stale DAG entries that no longer exist on disk.
	activeDags := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		activeDags[entry.DAG.Name] = struct{}{}
	}
	pruned := 0
	for name := range state.DAGs {
		if _, ok := activeDags[name]; !ok {
			delete(state.DAGs, name)
			pruned++
		}
	}
	observedAt := tp.cfg.Clock().In(tp.cfg.Location)
	activeByDAG := make(map[string]activeDAGSchedules, len(entries))
	for _, entry := range entries {
		dag := entry.DAG
		active, ok := tp.activeDAGSchedules(ctx, entry)
		if !ok {
			state.DAGs[dag.Name] = reconcileNextRunState(state.DAGs[dag.Name], nil, observedAt, true)
			continue
		}
		activeByDAG[dag.Name] = active
		current := state.DAGs[dag.Name]
		next, _ := reconcileOneOffState(current, active.start, observedAt)
		next, _ = reconcileStartScheduleState(next, active.start, dag.SkipIfSuccessful, observedAt)
		next = reconcileNextRunState(next, active.start, observedAt, false)
		state.DAGs[dag.Name] = next
		// Slots queued under other schedules may not be fires of these.
		if _, ok := catchup[dag.Name]; ok && next.StartScheduleFingerprint != current.StartScheduleFingerprint {
			delete(catchup, dag.Name)
			catchupDirty = true
		}
	}

	for _, entry := range entries {
		state.DAGs[entry.DAG.Name] = withFirstSeen(state.DAGs[entry.DAG.Name], observedAt)
	}

	if pruned > 0 {
		logger.Info(ctx, "Pruned stale watermark entries",
			slog.Int("pruned", pruned),
		)
	}

	tp.mu.Lock()
	tp.watermarkState = state
	tp.catchup = catchup
	tp.catchupDirty = catchupDirty
	tp.catchupStored = catchupStored
	// A saved tick is a scheduler's own record of what it ran, so the slots
	// after it were missed whenever the DAGs came to be scheduled.
	tp.replayFloor = time.Time{}
	if state.LastTick.IsZero() {
		tp.replayFloor = tp.cfg.scheduledSince
	}
	tp.mu.Unlock()

	logger.Info(ctx, "Loaded scheduler watermark",
		slog.Time("lastTick", state.LastTick),
		slog.Int("dagCount", len(state.DAGs)),
	)

	tp.settlePlannedSlots(ctx, entries)
	var recovery time.Duration
	if tp.cfg.QueuesEnabled {
		recovery = tp.cfg.RecoveryWindow()
	}
	// The first tick takes the current minute's slots, and recovery replays
	// the slots inside its window. Both count from one reading of the clock.
	now := tp.cfg.Clock()
	firstTick := now.Truncate(time.Minute)
	tp.mu.Lock()
	tp.firstTick = firstTick
	tp.mu.Unlock()
	missedBefore := firstTick
	if recovery > 0 {
		missedBefore = now.Add(-recovery)
	}
	tp.recordOutage(ctx, state.LastTick, missedBefore)
	for _, entry := range entries {
		if active, ok := activeByDAG[entry.DAG.Name]; ok {
			tp.recordMissedSlot(ctx, entry, active, state.LastTick, missedBefore)
		}
	}
	tp.initBuffers(ctx, entries, activeByDAG, recovery, now)
	tp.mu.Lock()
	tp.saveQueues()
	tp.mu.Unlock()
	if ctx.Err() == nil && (tp.cfg.BeforeFlush == nil || tp.cfg.BeforeFlush(ctx)) {
		tp.Flush(ctx)
	}
	return nil
}

// maxPendingOutages bounds the outages kept while their periods fail to record.
const maxPendingOutages = 10

// outageWarnInterval spaces the warnings while outages keep failing to record.
const outageWarnInterval = 10 * time.Minute

// recordOutage records the time from the last tick to to as a period in which
// no scheduler ran, when a minute or more passed between them. A period that
// fails to record is kept until a later tick records it, as the tick moves
// the last tick past it: the newest maxPendingOutages, an outage that begins
// where the last one kept ends joining it. Caller must hold entryMu.
func (tp *TickPlanner) recordOutage(ctx context.Context, lastTick, to time.Time) {
	if tp.cfg.Periods == nil || lastTick.IsZero() || !to.After(lastTick.Add(time.Minute)) {
		return
	}
	if n := len(tp.pendingOutages); n > 0 && !lastTick.After(tp.pendingOutages[n-1].To) {
		if to.After(tp.pendingOutages[n-1].To) {
			tp.pendingOutages[n-1].To = to
		}
	} else {
		tp.pendingOutages = append(tp.pendingOutages, schedulerstate.Period{From: lastTick, To: to})
		tp.pendingOutages = tp.pendingOutages[max(0, len(tp.pendingOutages)-maxPendingOutages):]
	}
	tp.recordPendingOutages(ctx)
}

// recordPendingOutages records the periods of the outages kept, and keeps
// those that fail again. It warns at the first failure and then at most once
// per outageWarnInterval while they fail, and logs once when they record
// again. Caller must hold entryMu.
func (tp *TickPlanner) recordPendingOutages(ctx context.Context) {
	if len(tp.pendingOutages) == 0 {
		return
	}
	var failure error
	tp.pendingOutages = slices.DeleteFunc(tp.pendingOutages, func(outage schedulerstate.Period) bool {
		err := tp.cfg.Periods.AddDown(ctx, outage)
		if err != nil {
			failure = err
		}
		return err == nil
	})
	now := tp.cfg.Clock()
	switch {
	case failure == nil:
		if !tp.outageWarnedAt.IsZero() {
			logger.Info(ctx, "Recorded the time no scheduler ran after earlier failures")
			tp.outageWarnedAt = time.Time{}
		}
	case tp.outageWarnedAt.IsZero() || now.Sub(tp.outageWarnedAt) >= outageWarnInterval:
		logger.Warn(ctx, "Failed to record the time no scheduler ran; retrying on later ticks",
			slog.Int("pending", len(tp.pendingOutages)),
			tag.Error(failure),
		)
		tp.outageWarnedAt = now
	}
}

// settlePlannedSlots settles each slot left planned, as when the scheduler
// stopped between planning and dispatching it: dispatched when the DAG's
// latest run is of that slot. Otherwise the slot stays planned.
func (tp *TickPlanner) settlePlannedSlots(ctx context.Context, entries []DAGEntry) {
	for _, entry := range entries {
		tp.mu.RLock()
		slot := tp.watermarkState.DAGs[entry.DAG.Name].LastSlot
		tp.mu.RUnlock()
		if slot == nil || slot.Outcome != schedulerstate.SlotPlanned {
			continue
		}
		status, err := tp.cfg.GetLatestStatus(ctx, entry.DAG)
		if err != nil {
			logger.Warn(ctx, "Failed to read the latest run of a planned slot",
				tag.DAG(entry.DAG.Name), tag.Error(err))
			continue
		}
		scheduledAt, ok := scheduledSlotOf(status)
		if ok && scheduledAt.Equal(slot.At.Truncate(time.Minute)) {
			tp.recordSlot(entry.DAG.Name, slot.At, schedulerstate.SlotDispatched)
		}
	}
}

// recordMissedSlot records as missed the latest start slot of a DAG that is
// not caught up which came due after from and before to, while no tick ran.
// A suspended DAG records none.
func (tp *TickPlanner) recordMissedSlot(ctx context.Context, entry DAGEntry, active activeDAGSchedules, from, to time.Time) {
	if from.IsZero() || (tp.cfg.QueuesEnabled && entry.DAG.CatchupWindow > 0) {
		return
	}
	slot, ok := latestCronSlot(active.start, from.In(tp.cfg.Location), to.In(tp.cfg.Location))
	if !ok {
		return
	}
	suspended, err := isSuspendedDAG(ctx, tp.cfg.IsSuspended, entry.DAG, entry.DefinitionID)
	if err != nil || suspended {
		return
	}
	tp.recordSlot(entry.DAG.Name, slot, schedulerstate.SlotMissed)
}

// latestCronSlot returns the latest fire time of the cron schedules after
// from and before to.
func latestCronSlot(schedules []ir.Schedule, from, to time.Time) (time.Time, bool) {
	var parsed []ir.Schedule
	for _, schedule := range schedules {
		if schedule.IsCron() && schedule.Parsed != nil {
			parsed = append(parsed, schedule)
		}
	}
	latest := ir.PreviousFire(parsed, to)
	if latest.IsZero() || !latest.After(from) {
		return time.Time{}, false
	}
	return latest, true
}

// recordSlot keeps what came of a start slot as the DAG's latest, unless a
// later slot is kept, the same slot was dispatched, or it is only planned
// again. It reports whether the state changed.
// declinedSlot is a due cron slot a guard held back.
type declinedSlot struct {
	at       time.Time
	schedule ir.Schedule
	outcome  schedulerstate.SlotOutcome
}

// recordSkippedSlot adds a slot the planner declined to run to the slot
// index. A failed check is not a decision, and a slot that already has a run
// is recorded by that run.
func (tp *TickPlanner) recordSkippedSlot(ctx context.Context, dagName string, slot time.Time, schedule ir.Schedule, outcome schedulerstate.SlotOutcome) {
	if tp.cfg.RecordSkippedSlot == nil {
		return
	}
	switch outcome {
	case schedulerstate.SlotSucceeded, schedulerstate.SlotRunning, schedulerstate.SlotQueued, schedulerstate.SlotOverlap:
	case schedulerstate.SlotFailed, schedulerstate.SlotDone, schedulerstate.SlotDispatched,
		schedulerstate.SlotPlanned, schedulerstate.SlotMissed:
		return
	}
	if err := tp.cfg.RecordSkippedSlot(ctx, dagName, slot, schedule.Expression, string(outcome)); err != nil {
		logger.Warn(ctx, "Failed to record a skipped schedule slot",
			tag.DAG(dagName),
			tag.ScheduledTime(slot),
			tag.Error(err),
		)
	}
}

func (tp *TickPlanner) recordSlot(dagName string, at time.Time, outcome schedulerstate.SlotOutcome) bool {
	tp.mu.Lock()
	defer tp.mu.Unlock()

	if tp.watermarkState == nil {
		return false
	}
	dagState := schedulerstate.CloneDAGWatermark(tp.watermarkState.DAGs[dagName])
	if last := dagState.LastSlot; last != nil {
		same := at.Equal(last.At) && (last.Outcome == outcome || last.Outcome == schedulerstate.SlotDispatched ||
			outcome == schedulerstate.SlotPlanned)
		if at.Before(last.At) || same {
			return false
		}
	}
	dagState.LastSlot = &schedulerstate.ScheduleSlot{At: at, Outcome: outcome}
	tp.watermarkState.DAGs[dagName] = dagState
	return true
}

// replayAfter returns the time after which catch-up looks for missed slots:
// lastTick, or the replay floor when it is later. Outages are still
// recorded from lastTick alone. Caller must hold tp.mu.
func (tp *TickPlanner) replayAfter(lastTick time.Time) time.Time {
	if tp.replayFloor.After(lastTick) {
		return tp.replayFloor
	}
	return lastTick
}

// includeUnstartedSlot moves replayFrom back to cover a slot that a failed
// scheduler planned but never started, unless the slot is older than earliest.
func includeUnstartedSlot(replayFrom time.Time, slot *schedulerstate.ScheduleSlot, earliest time.Time) time.Time {
	if slot == nil || slot.Outcome != schedulerstate.SlotPlanned || slot.At.Before(earliest) || slot.At.After(replayFrom) {
		return replayFrom
	}
	return slot.At.Add(-time.Second)
}

// initBuffers creates per-DAG queues for DAGs with CatchupWindow > 0
// and enqueues the catch-up items due by now. Requires QueuesEnabled; when
// disabled, catchup buffers are not populated and a warning is logged per DAG.
func (tp *TickPlanner) initBuffers(ctx context.Context, entries []DAGEntry, activeByDAG map[string]activeDAGSchedules, recovery time.Duration, now time.Time) {
	if !tp.cfg.QueuesEnabled {
		for _, entry := range entries {
			dag := entry.DAG
			if dag.CatchupWindow > 0 {
				logger.Warn(ctx, "DAG has catchup enabled but queues are disabled; catchup will not run",
					tag.DAG(dag.Name),
				)
			}
		}
		return
	}

	// Snapshot watermark state under the lock. Although initBuffers is only
	// called from Init (before Start), we snapshot defensively to avoid
	// reading the shared DAGs map outside the lock.
	tp.mu.RLock()
	lastTick := tp.replayAfter(tp.watermarkState.LastTick)
	dagWatermarks := make(map[string]schedulerstate.DAGWatermark, len(tp.watermarkState.DAGs))
	maps.Copy(dagWatermarks, tp.watermarkState.DAGs)
	savedSlots := maps.Clone(tp.catchup)
	tp.mu.RUnlock()

	var totalMissed int

	for _, entry := range entries {
		dag := entry.DAG
		window := max(dag.CatchupWindow, recovery)
		if window <= 0 {
			continue
		}
		active, ok := activeByDAG[dag.Name]
		if !ok && activeByDAG == nil {
			active, ok = tp.activeDAGSchedules(ctx, entry)
		}
		if !ok || len(active.start) == 0 {
			continue
		}

		wm := dagWatermarks[dag.Name]
		replayFrom := ComputeReplayFrom(window, lastTick, wm.LastScheduledTime, now)
		if recovery > 0 {
			replayFrom = includeUnstartedSlot(replayFrom, wm.LastSlot, now.Add(-recovery))
		}
		replayTo := now
		if dag.CatchupWindow <= 0 {
			// The first tick runs the current minute's slots as usual.
			replayTo = now.Truncate(time.Minute).Add(-time.Second)
		}
		missed := computeMissedScheduleIntervals(active.start, replayFrom.In(tp.cfg.Location), replayTo)
		// The previous scheduler's ticks may have passed slots it queued. A
		// slot by LastScheduledTime was settled, though a flush before the
		// tick's Advance may have saved it still queued.
		savedAfter := now.Add(-window)
		if wm.LastScheduledTime.After(savedAfter) {
			savedAfter = wm.LastScheduledTime
		}
		saved := savedCatchupIntervals(active.start, savedSlots[dag.Name], savedAfter, replayTo, tp.cfg.Location)
		missed = mergeIntervals(saved, missed)

		if len(missed) == 0 {
			continue
		}

		totalMissed += len(missed)

		logger.Info(ctx, "Catch-up planned",
			tag.DAG(dag.Name),
			slog.Int("missedCount", len(missed)),
			slog.Time("replayFrom", replayFrom),
			slog.Time("replayTo", now),
		)

		q := NewScheduleBuffer(dag.Name, dag.OverlapPolicy)
		tp.buffers[dag.Name] = q

		for _, interval := range missed {
			if !q.Send(QueueItem{
				DAGEntry:      entry,
				ScheduledTime: interval.ScheduledTime,
				TriggerType:   ir.TriggerTypeCatchUp,
				ScheduleType:  ScheduleTypeStart,
				Schedule:      interval.Schedule,
			}) {
				logger.Error(ctx, "Catch-up buffer full, dropping remaining items",
					tag.DAG(dag.Name),
					slog.Int("buffered", q.Len()),
					slog.Int("dropped", len(missed)-q.Len()),
				)
				break
			}
		}

		if dag.OverlapPolicy == ir.OverlapPolicyLatest && q.Len() > 1 {
			dropped := q.DropAllButLast()
			totalMissed -= len(dropped)
			tp.advanceDAGWatermark(dag.Name, dropped[len(dropped)-1].ScheduledTime)
		}
	}

	if totalMissed > 0 {
		logger.Info(ctx, "Catch-up initialization complete",
			slog.Int("dagCount", len(tp.buffers)),
			slog.Int("totalMissedRuns", totalMissed),
		)
	}
}

// Plan drains queued DAG events, then returns ordered runs to dispatch this tick.
// Includes live scheduled runs and catchup runs. Only returns runs that pass
// all guards (not running, not suspended, not finished, not skipped).
// The caller just dispatches.
func (tp *TickPlanner) Plan(ctx context.Context, now time.Time) []PlannedRun {
	// A startup that ran past the minute Init counted on makes the first
	// tick late, and the slots between came due while no tick ran. Resuming
	// ends startup as this tick does.
	tp.mu.Lock()
	late := !tp.firstTick.IsZero() && now.Truncate(time.Minute).After(tp.firstTick)
	if !late {
		tp.firstTick = time.Time{}
	}
	tp.mu.Unlock()
	if late {
		tp.resume(ctx, now)
	}

	tp.entryMu.Lock()
	tp.recordPendingOutages(ctx)
	flushState := tp.pruneExpiredDeletedWatermarks(now)
	snapshots := make([]plannerEntrySnapshot, 0, len(tp.entries))
	for dagName, entry := range tp.entries {
		snapshots = append(snapshots, plannerEntrySnapshot{
			dagName:  dagName,
			DAGEntry: entry.DAGEntry,
		})
	}
	tp.entryMu.Unlock()

	activeByDAG := make(map[string]activeDAGSchedules, len(snapshots))
	for _, snapshot := range snapshots {
		active, ok := tp.activeDAGSchedules(ctx, snapshot.DAGEntry)
		if ok {
			activeByDAG[snapshot.dagName] = active
			continue
		}
		flushState = tp.reconcileNextRun(snapshot.dagName, nil, now, true) || flushState
	}
	if flushState {
		tp.Flush(ctx)
	}

	tp.entryMu.Lock()
	defer tp.entryMu.Unlock()

	tickSuspended := tp.tickSuspension(ctx)
	var candidates []PlannedRun

	for _, snapshot := range snapshots {
		dagName := snapshot.dagName
		entry, ok := tp.entries[dagName]
		if !ok || entry.DAG != snapshot.DAG {
			continue
		}
		// Suspension is keyed by the persisted definition identity. A
		// suspension or a pause holds every schedule of the DAG. Stop and
		// restart runs start with no check of their own, so a DAG with one
		// due is checked now.
		isSuspended := tickSuspended
		if active, ok := activeByDAG[dagName]; ok && anyScheduleDue(now.In(tp.cfg.Location), active.stop, active.restart) {
			isSuspended = tp.cfg.IsSuspended
		}
		suspended, err := isFlagSuspended(ctx, isSuspended, suspendFlagName(nil, entry.DAG, entry.DefinitionID))
		if err != nil {
			logger.Error(ctx, "Failed to check DAG suspension; skipping this cycle",
				tag.DAG(dagName), tag.Error(err))
			continue
		}
		if suspended || entry.DAG.Disabled {
			tp.reconcileNextRun(dagName, nil, now, true)
			tp.dropSuspendedCatchupState(dagName, entry.DAG, now)
			// A disabled DAG starts no run, but its stop schedule still
			// ends a run in progress.
			if active, ok := activeByDAG[dagName]; ok && !suspended {
				candidates = append(candidates, tp.dueStops(ctx, entry.DAGEntry, active.stop, now.In(tp.cfg.Location))...)
			}
			continue
		}
		active, ok := activeByDAG[dagName]
		if !ok {
			continue
		}
		tp.reconcileNextRun(dagName, active.start, now.In(tp.cfg.Location), false)

		// Check catchup buffer first (catchup has priority over live)
		catchupProduced := false
		catchupDeferred := false
		if buf, ok := tp.buffers[dagName]; ok {
			tp.dropInactiveCatchupItems(ctx, dagName, buf, active.profile)
			item, hasItem := buf.Peek()
			if !hasItem {
				delete(tp.buffers, dagName)
			} else {
				running, err := tp.cfg.IsRunning(ctx, item.DAG)
				if err != nil {
					logger.Error(ctx, "Failed to check if DAG is running, assuming not running",
						tag.DAG(dagName),
						tag.Error(err),
					)
					running = false
				}

				queued, qErr := tp.cfg.IsQueued(ctx, item.DAG)
				if qErr != nil {
					logger.Error(ctx, "Failed to check if DAG is queued; deferring catch-up item",
						tag.DAG(dagName),
						tag.Error(qErr),
					)
					catchupDeferred = true
				} else {
					busy := running || queued
					if !busy {
						// For "latest", collapse to most recent before popping.
						if buf.overlapPolicy == ir.OverlapPolicyLatest && buf.Len() > 1 {
							dropped := buf.DropAllButLast()
							tp.advanceDAGWatermark(dagName, dropped[len(dropped)-1].ScheduledTime)
							// Re-peek: front changed from oldest to latest
							item, _ = buf.Peek()
						}
						buf.Pop()
						candidates = append(candidates, tp.createPlannedRun(item.DAGEntry, item.Schedule, item.ScheduledTime, item.TriggerType))
						catchupProduced = true
					} else {
						switch buf.overlapPolicy {
						case ir.OverlapPolicySkip:
							popped, _ := buf.Pop()
							logger.Info(ctx, "Catch-up run skipped (overlap policy: skip)",
								tag.DAG(dagName),
							)
							tp.advanceDAGWatermark(dagName, popped.ScheduledTime)
							tp.recordSlot(dagName, popped.ScheduledTime, schedulerstate.SlotOverlap)
							tp.recordSkippedSlot(ctx, dagName, popped.ScheduledTime, popped.Schedule, schedulerstate.SlotOverlap)
							if running {
								tp.recordWaitingSlot(ctx, entry.DAGEntry, active.start, popped.ScheduledTime)
							}
						case ir.OverlapPolicyAll:
							// leave in buffer, retry next tick
						case ir.OverlapPolicyLatest:
							// Collapse to latest, advance watermark past discarded items.
							dropped := buf.DropAllButLast()
							if len(dropped) > 0 {
								tp.advanceDAGWatermark(dagName, dropped[len(dropped)-1].ScheduledTime)
							}
							// Leave the single remaining (latest) item for retry next tick.
						default:
							popped, _ := buf.Pop()
							logger.Warn(ctx, "Unknown overlap policy, treating as skip",
								tag.DAG(dagName),
								slog.String("overlapPolicy", string(buf.overlapPolicy)),
							)
							tp.advanceDAGWatermark(dagName, popped.ScheduledTime)
						}
					}

					// Clean up empty buffers
					if buf.Len() == 0 {
						delete(tp.buffers, dagName)
					}
				}
			}
		}

		// If catchup produced a run or was deferred, skip live evaluation.
		if catchupProduced || catchupDeferred {
			continue
		}

		var (
			startCandidate    PlannedRun
			hasStartCandidate bool
		)

		// All schedule evaluations use the configured Location so that
		// cron evaluation matches the wall-clock time the user expects.
		evalTime := now.In(tp.cfg.Location)

		// Evaluate pending one-off schedules.
		for _, schedule := range active.start {
			if !schedule.IsOneOff() {
				continue
			}

			fingerprint := schedule.Fingerprint()
			if fingerprint == "" {
				continue
			}

			oneOffState, ok := tp.pendingOneOffState(entry.DAG.Name, fingerprint)
			if !ok || oneOffState.ScheduledTime.After(evalTime) {
				continue
			}

			if !tp.shouldRunOneOff(ctx, entry.DAG) {
				continue
			}

			run := tp.createPlannedRun(entry.DAGEntry, schedule, oneOffState.ScheduledTime, ir.TriggerTypeScheduler)
			if shouldPreferStartCandidate(run, startCandidate, hasStartCandidate) {
				startCandidate = run
				hasStartCandidate = true
			}
		}

		// Evaluate cron schedules for live start runs. A declined slot is
		// recorded as skipped once the candidate is chosen, since another
		// schedule firing at the same time may still run it.
		var declined []declinedSlot
		for _, schedule := range active.start {
			if !schedule.IsCron() {
				continue
			}
			next, due := scheduleDueAt(schedule, evalTime)
			if !due {
				continue
			}
			if ok, skipped := tp.shouldRun(ctx, entry.DAG, next, schedule); !ok {
				tp.recordSlot(dagName, next, skipped)
				declined = append(declined, declinedSlot{at: next, schedule: schedule, outcome: skipped})
				continue
			}
			run := tp.createPlannedRun(entry.DAGEntry, schedule, next, ir.TriggerTypeScheduler)
			if shouldPreferStartCandidate(run, startCandidate, hasStartCandidate) {
				startCandidate = run
				hasStartCandidate = true
			}
		}

		if hasStartCandidate {
			// Recorded before dispatch starts: a dispatch that settles first
			// is never overwritten.
			if startCandidate.Schedule.IsCron() {
				tp.recordSlot(dagName, startCandidate.ScheduledTime, schedulerstate.SlotPlanned)
			}
			candidates = append(candidates, startCandidate)
		}
		// The schedules that fire at once share one slot, which is read once.
		var heldBack time.Time
		for _, slot := range declined {
			if hasStartCandidate && slot.at.Equal(startCandidate.ScheduledTime) {
				continue
			}
			tp.recordSkippedSlot(ctx, dagName, slot.at, slot.schedule, slot.outcome)
			if slot.outcome == schedulerstate.SlotRunning && !tp.queuedForCatchup(dagName, slot.at) {
				heldBack = slot.at
			}
		}
		if !heldBack.IsZero() {
			tp.recordWaitingSlot(ctx, entry.DAGEntry, active.start, heldBack)
		}

		candidates = append(candidates, tp.dueStops(ctx, entry.DAGEntry, active.stop, evalTime)...)

		// Evaluate restart schedules (no guard -- fires unconditionally).
		for _, schedule := range active.restart {
			next, due := scheduleDueAt(schedule, evalTime)
			if !due {
				continue
			}
			candidates = append(candidates, PlannedRun{
				DAGEntry:      entry.DAGEntry,
				ScheduledTime: next,
				ScheduleType:  ScheduleTypeRestart,
				Schedule:      schedule,
			})
		}
	}

	tp.lastPlanResult = candidates
	return candidates
}

// tickSuspension returns the check that decides the suspension of the DAGs
// of one tick: one read of them all, or the check of each DAG when that read
// fails.
func (tp *TickPlanner) tickSuspension(ctx context.Context) IsSuspendedFunc {
	if tp.cfg.SuspensionSnapshot == nil {
		return tp.cfg.IsSuspended
	}
	isSuspended, err := tp.cfg.SuspensionSnapshot(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to read the suspension of all DAGs; checking each DAG", tag.Error(err))
		return tp.cfg.IsSuspended
	}
	return isSuspended
}

// anyScheduleDue reports whether a schedule of lists is due at evalTime.
func anyScheduleDue(evalTime time.Time, lists ...[]ir.Schedule) bool {
	for _, schedules := range lists {
		for _, schedule := range schedules {
			if _, due := scheduleDueAt(schedule, evalTime); due {
				return true
			}
		}
	}
	return false
}

// dueStops returns a stop run for each schedule in stops that is due at
// evalTime while the DAG of entry runs.
func (tp *TickPlanner) dueStops(ctx context.Context, entry DAGEntry, stops []ir.Schedule, evalTime time.Time) []PlannedRun {
	var runs []PlannedRun
	for _, schedule := range stops {
		next, due := scheduleDueAt(schedule, evalTime)
		if !due {
			continue
		}

		// Guard: DAG must be running before issuing a stop
		latestStatus, err := tp.cfg.GetLatestStatus(ctx, entry.DAG)
		if err != nil {
			logger.Error(ctx, "Failed to fetch DAG status for stop schedule",
				tag.DAG(entry.DAG.Name), tag.Error(err))
			continue
		}
		if latestStatus.Status != ir.Running {
			continue
		}

		runs = append(runs, PlannedRun{
			DAGEntry:      entry,
			ScheduledTime: next,
			ScheduleType:  ScheduleTypeStop,
			Schedule:      schedule,
		})
	}
	return runs
}

func (tp *TickPlanner) dropInactiveCatchupItems(ctx context.Context, dagName string, buf *ScheduleBuffer, profile string) {
	for {
		item, ok := buf.Peek()
		if !ok {
			return
		}
		if item.Schedule.GetKind() == "" || scheduleMatchesProfile(item.Schedule, profile) {
			return
		}
		popped, _ := buf.Pop()
		logger.Info(ctx, "Catch-up run skipped because schedule profile is inactive",
			tag.DAG(dagName),
			slog.String("schedule_profile", popped.Schedule.Profile),
		)
		tp.advanceDAGWatermark(dagName, popped.ScheduledTime)
	}
}

// queuedForCatchup reports whether a DAG's catch-up queue holds slot, so
// that catch-up decides what comes of it.
func (tp *TickPlanner) queuedForCatchup(dagName string, slot time.Time) bool {
	buf, ok := tp.buffers[dagName]
	return ok && slices.ContainsFunc(buf.items, func(item QueueItem) bool {
		return item.ScheduledTime.Equal(slot)
	})
}

// recordWaitingSlot records a start slot that runs of a DAG held back, when
// the DAG reads its slot and the runs all wait for conditions of their
// wait_for. The period runs to the slot from the fire before it, or from the
// start of the wait when later, so it holds no slot that a working step, an
// outage, a pause, or a suspension held back, and the period of a wait that
// held back the slot before grows by it.
func (tp *TickPlanner) recordWaitingSlot(ctx context.Context, entry DAGEntry, schedules []ir.Schedule, slot time.Time) {
	if tp.cfg.Periods == nil || tp.cfg.WaitingSince == nil || !backfill.ReadsSlot(entry.DAG) {
		return
	}
	since, err := tp.cfg.WaitingSince(ctx, entry.DAG)
	if err != nil {
		logger.Warn(ctx, "Failed to read whether the runs that hold back a slot wait",
			tag.DAG(entry.DAG.Name),
			tag.ScheduledTime(slot),
			tag.Error(err),
		)
		return
	}
	if since.IsZero() {
		return
	}
	from := ir.PreviousFire(schedules, slot)
	if since.After(from) {
		from = since
	}
	held := schedulerstate.Period{From: from, To: slot, WaitSince: since}
	// Periods are kept by file name, as suspensions are.
	if err := tp.cfg.Periods.AddWaiting(ctx, suspendFlagName(nil, entry.DAG, entry.DefinitionID), held); err != nil {
		logger.Warn(ctx, "Failed to record a slot that a wait held back",
			tag.DAG(entry.DAG.Name),
			tag.ScheduledTime(slot),
			tag.Error(err),
		)
	}
}

// shouldRun checks all guards for a live scheduled run. When a guard holds
// the run back, it returns what came of the slot.
func (tp *TickPlanner) shouldRun(ctx context.Context, dag *ir.DAG, scheduledTime time.Time, schedule ir.Schedule) (bool, schedulerstate.SlotOutcome) {
	// Guard 1: isRunning (uses process-level check)
	running, err := tp.cfg.IsRunning(ctx, dag)
	if err != nil {
		logger.Error(ctx, "Failed to check if DAG is running",
			tag.DAG(dag.Name),
			tag.Error(err),
		)
		return false, schedulerstate.SlotFailed
	}
	if running {
		logger.Info(ctx, "Skipping job because the DAG is running",
			tag.DAG(dag.Name),
			tag.ScheduledTime(scheduledTime),
		)
		return false, schedulerstate.SlotRunning
	}

	// Guard 1b: isQueued, a queued run of any trigger keeps the DAG busy, as a running one does.
	// On error, conservatively skip (assume busy) to avoid duplicates.
	queued, qErr := tp.cfg.IsQueued(ctx, dag)
	if qErr != nil {
		logger.Error(ctx, "Failed to check if DAG is queued; assuming busy",
			tag.DAG(dag.Name),
			tag.Error(qErr),
		)
		return false, schedulerstate.SlotFailed
	}
	if queued {
		logger.Info(ctx, "Skipping job because a run of the DAG is queued",
			tag.DAG(dag.Name),
			tag.ScheduledTime(scheduledTime),
		)
		return false, schedulerstate.SlotQueued
	}

	latestStatus, err := tp.cfg.GetLatestStatus(ctx, dag)
	if err != nil {
		logger.Error(ctx, "Failed to fetch latest DAG status",
			tag.DAG(dag.Name),
			tag.Error(err),
		)
		return false, schedulerstate.SlotFailed
	}

	// Also check status-based running (belt and suspenders). A backfill run
	// is the latest run only of a DAG without another run, and it holds no
	// live slot back.
	if latestStatus.Status == ir.Running && latestStatus.BackfillID == "" {
		return false, schedulerstate.SlotRunning
	}

	latestScheduleTime, slotState := latestScheduledSlot(latestStatus, schedule)
	switch slotState {
	case latestScheduledSlotCurrent:
		// Guard 2: alreadyFinished — exact scheduled slot already completed.
		if !latestScheduleTime.Before(scheduledTime) {
			return false, schedulerstate.SlotDone
		}

		// Guard 3: skipIfSuccessful — only the current schedule's own slots may suppress.
		if dag.SkipIfSuccessful && latestStatus.Status == ir.Succeeded && schedule.Parsed != nil {
			if tp.isPreEditSuccess(dag.Name, latestStatus) {
				return true, ""
			}
			prevExecTime := computePrevExecTime(scheduledTime, schedule)
			if !latestScheduleTime.Before(prevExecTime) && latestScheduleTime.Before(scheduledTime) {
				logger.Info(ctx, "Skipping job due to successful prior run",
					tag.DAG(dag.Name),
					slog.String("schedule-time", latestScheduleTime.Format(time.RFC3339)),
				)
				return false, schedulerstate.SlotSucceeded
			}
		}

		return true, ""
	case latestScheduledSlotStale:
		// The latest run belongs to a removed/edited slot. Do not let its runtime
		// timestamps suppress the current schedule.
		return true, ""
	case latestScheduledSlotUnknown:
		// Fall back to runtime-based suppression when the latest run does not carry
		// a trustworthy scheduled slot identity.
	}

	// Guard 2 fallback: legacy/manual runs without an authoritative schedule slot.
	latestStartedAt, ok := latestRunReferenceTime(latestStatus)
	if ok {
		if !latestStartedAt.Before(scheduledTime) {
			return false, schedulerstate.SlotDone
		}

		// Guard 3 fallback: preserve manual-run semantics when no slot identity exists.
		if dag.SkipIfSuccessful && latestStatus.Status == ir.Succeeded && schedule.Parsed != nil {
			if tp.isPreEditSuccess(dag.Name, latestStatus) {
				return true, ""
			}
			prevExecTime := computePrevExecTime(scheduledTime, schedule)
			if !latestStartedAt.Before(prevExecTime) && latestStartedAt.Before(scheduledTime) {
				logger.Info(ctx, "Skipping job due to successful prior run",
					tag.DAG(dag.Name),
					slog.String("start-time", latestStartedAt.Format(time.RFC3339)),
				)
				return false, schedulerstate.SlotSucceeded
			}
		}
	}

	return true, ""
}

func latestRunReferenceTime(status ir.DAGRunStatus) (time.Time, bool) {
	latestStartedAt, err := stringutil.ParseTime(status.StartedAt)
	if err != nil {
		return time.Time{}, false
	}
	if status.QueuedAt != "" {
		queuedAt, parseErr := stringutil.ParseTime(status.QueuedAt)
		if parseErr == nil && queuedAt.Before(latestStartedAt) {
			latestStartedAt = queuedAt
		}
	}
	return latestStartedAt.Truncate(time.Minute), true
}

func latestSuccessReferenceTime(status ir.DAGRunStatus) (time.Time, bool) {
	if finishedAt, err := stringutil.ParseTime(status.FinishedAt); err == nil && !finishedAt.IsZero() {
		return finishedAt, true
	}
	if startedAt, err := stringutil.ParseTime(status.StartedAt); err == nil && !startedAt.IsZero() {
		return startedAt, true
	}
	return time.Time{}, false
}

// scheduledSlotOf returns the slot the scheduler ran a run for. A manual run
// started for a slot is not the scheduler's run of it and is read by when it
// ran, so it cannot suppress or settle a scheduled fire.
func scheduledSlotOf(status ir.DAGRunStatus) (time.Time, bool) {
	if status.ScheduleTime == "" || status.TriggerType == ir.TriggerTypeManual {
		return time.Time{}, false
	}
	scheduledAt, err := stringutil.ParseTime(status.ScheduleTime)
	if err != nil {
		return time.Time{}, false
	}
	return scheduledAt.Truncate(time.Minute), true
}

func latestScheduledSlot(status ir.DAGRunStatus, schedule ir.Schedule) (time.Time, latestScheduledSlotState) {
	scheduledAt, ok := scheduledSlotOf(status)
	if !ok {
		return time.Time{}, latestScheduledSlotUnknown
	}

	if !scheduleMatchesFireTime(schedule, scheduledAt) {
		return scheduledAt, latestScheduledSlotStale
	}

	return scheduledAt, latestScheduledSlotCurrent
}

func scheduleMatchesFireTime(schedule ir.Schedule, scheduledTime time.Time) bool {
	next, due := scheduleDueAt(schedule, scheduledTime)
	return due && next.Equal(scheduledTime)
}

func (tp *TickPlanner) isPreEditSuccess(dagName string, status ir.DAGRunStatus) bool {
	resetAt := tp.skipSuccessResetAt(dagName)
	if resetAt.IsZero() {
		return false
	}

	successAt, ok := latestSuccessReferenceTime(status)
	return ok && successAt.Before(resetAt)
}

func (tp *TickPlanner) skipSuccessResetAt(dagName string) time.Time {
	tp.mu.RLock()
	defer tp.mu.RUnlock()

	if tp.watermarkState == nil {
		return time.Time{}
	}
	return tp.watermarkState.DAGs[dagName].SkipSuccessResetAt
}

func (tp *TickPlanner) shouldRunOneOff(ctx context.Context, dag *ir.DAG) bool {
	running, err := tp.cfg.IsRunning(ctx, dag)
	if err != nil {
		logger.Error(ctx, "Failed to check if DAG is running",
			tag.DAG(dag.Name),
			tag.Error(err),
		)
		return false
	}
	if running {
		return false
	}

	queued, qErr := tp.cfg.IsQueued(ctx, dag)
	if qErr != nil {
		logger.Error(ctx, "Failed to check if DAG is queued; assuming busy",
			tag.DAG(dag.Name),
			tag.Error(qErr),
		)
		return false
	}
	if queued {
		return false
	}

	latestStatus, err := tp.cfg.GetLatestStatus(ctx, dag)
	if err != nil {
		logger.Error(ctx, "Failed to fetch latest DAG status",
			tag.DAG(dag.Name),
			tag.Error(err),
		)
		return false
	}

	return latestStatus.Status != ir.Running
}

func (tp *TickPlanner) pendingOneOffState(dagName, fingerprint string) (schedulerstate.OneOffScheduleState, bool) {
	tp.mu.RLock()
	defer tp.mu.RUnlock()

	dagState, ok := tp.watermarkState.DAGs[dagName]
	if !ok || dagState.OneOffs == nil {
		return schedulerstate.OneOffScheduleState{}, false
	}
	oneOff, ok := dagState.OneOffs[fingerprint]
	if !ok || oneOff.Status != schedulerstate.OneOffStatusPending {
		return schedulerstate.OneOffScheduleState{}, false
	}
	return oneOff, true
}

// computePrevExecTime returns the schedule's latest fire before next. When the
// schedule has not fired within the lookback of ir.PreviousFire, it assumes
// the interval between next and the fire after it.
func computePrevExecTime(next time.Time, schedule ir.Schedule) time.Time {
	if schedule.Parsed == nil {
		return next
	}
	if prev := ir.PreviousFire([]ir.Schedule{schedule}, next); !prev.IsZero() {
		return prev
	}
	nextNext := schedule.Parsed.Next(next.Add(time.Second))
	return next.Add(-(nextNext.Sub(next)))
}

// scheduleDueAt returns the next fire time if the schedule is due at the given
// time, or the zero value if the schedule should not fire.
func scheduleDueAt(schedule ir.Schedule, now time.Time) (time.Time, bool) {
	if schedule.Parsed == nil {
		return time.Time{}, false
	}
	next := schedule.Parsed.Next(now.Add(-time.Second))
	// A zero time means the schedule never fires again, such as a calendar
	// schedule whose expression matches no business day.
	if next.IsZero() || next.After(now) {
		return time.Time{}, false
	}
	return next, true
}

// createPlannedRun generates a run ID and constructs a PlannedRun. Every ID is
// deterministic, so a slot planned twice, as around a failover, names one run.
func (tp *TickPlanner) createPlannedRun(entry DAGEntry, schedule ir.Schedule, scheduledTime time.Time, triggerType ir.TriggerType) PlannedRun {
	dag := entry.DAG
	runID := GenerateSlotRunID(tp.cfg.SlotSeed, dag.Name, scheduledTime)
	if triggerType != ir.TriggerTypeCatchUp && schedule.IsOneOff() {
		runID = GenerateOneOffRunID(dag.Name, schedule.Fingerprint(), scheduledTime)
	}

	return PlannedRun{
		DAGEntry:      entry,
		RunID:         runID,
		ScheduledTime: scheduledTime,
		TriggerType:   triggerType,
		ScheduleType:  ScheduleTypeStart,
		Schedule:      schedule,
		Fingerprint:   schedule.Fingerprint(),
	}
}

// Advance records that this tick was processed. Updates global and per-DAG watermarks.
func (tp *TickPlanner) Advance(now time.Time) {
	tp.entryMu.Lock()
	defer tp.entryMu.Unlock()
	tp.mu.Lock()
	defer tp.mu.Unlock()

	tp.watermarkState.LastTick = now
	tp.firstTick = time.Time{}
	// Saved with LastTick, so a restart replays the queued slots it passed.
	tp.saveQueues()

	for _, run := range tp.lastPlanResult {
		if run.ScheduleType != ScheduleTypeStart {
			continue
		}
		if run.TriggerType == ir.TriggerTypeCatchUp {
			continue // watermark updated in DispatchRun on success
		}
		if !run.Schedule.IsCron() {
			continue
		}
		dagState := schedulerstate.CloneDAGWatermark(tp.watermarkState.DAGs[run.DAG.Name])
		dagState.LastScheduledTime = run.ScheduledTime
		tp.watermarkState.DAGs[run.DAG.Name] = dagState
	}

	tp.lastPlanResult = nil
}

// saveQueues updates the saved catch-up slots wherever a restart would not
// replay a DAG's queue from them, so a restart replays the queued slots
// though LastTick has passed them. Caller must hold entryMu and mu.
func (tp *TickPlanner) saveQueues() {
	for dagName := range tp.catchup {
		if _, ok := tp.buffers[dagName]; !ok {
			tp.saveQueue(dagName)
		}
	}
	for dagName := range tp.buffers {
		tp.saveQueue(dagName)
	}
}

// saveQueue updates a DAG's saved catch-up slots when a restart would not
// replay its queue from them. The saved slots of a queue that ran out are
// dropped without a write, as a restart replays none of them, until the
// last queue runs out: the record is then written once, empty. Caller must
// hold entryMu and mu.
func (tp *TickPlanner) saveQueue(dagName string) {
	var queued []QueueItem
	if buffer := tp.buffers[dagName]; buffer != nil {
		queued = buffer.items
	}
	saved, ok := tp.catchup[dagName]
	replayed := replaysQueue(saved, queued, tp.watermarkState.DAGs[dagName].LastScheduledTime)
	if replayed && (len(queued) > 0 || !ok) {
		return
	}
	tp.catchupGen++
	if !replayed {
		tp.catchupDirty = true
	}
	if len(queued) == 0 {
		delete(tp.catchup, dagName)
		if len(tp.catchup) == 0 && tp.catchupStored {
			tp.catchupDirty = true
		}
		return
	}
	slots := make([]time.Time, len(queued))
	for i, item := range queued {
		slots[i] = item.ScheduledTime.UTC()
	}
	tp.catchup[dagName] = slots
}

// replaysQueue reports whether a restart from the saved slots replays the
// queued ones, also after catch-up moves lastScheduled back to a queued
// slot: the saved slots end with the queued ones, and any before them are
// at or before lastScheduled.
func replaysQueue(saved []time.Time, queued []QueueItem, lastScheduled time.Time) bool {
	extra := len(saved) - len(queued)
	if extra < 0 {
		return false
	}
	for i, item := range queued {
		if !saved[extra+i].Equal(item.ScheduledTime) {
			return false
		}
	}
	// saved is ascending, as every change to a queue keeps it sorted, so the
	// newest extra slot bounds them all.
	return extra == 0 || !saved[extra-1].After(lastScheduled)
}

func (tp *TickPlanner) dropSuspendedCatchupState(dagName string, dag *ir.DAG, now time.Time) {
	if _, ok := tp.buffers[dagName]; ok {
		delete(tp.buffers, dagName)
		tp.advanceDAGWatermark(dagName, now)
		return
	}
	if dag != nil && dag.CatchupWindow > 0 {
		tp.advanceDAGWatermark(dagName, now)
	}
}

// markFirstSeen records now as when the planner first tracked a DAG, unless
// it has. Caller must NOT hold tp.mu.
func (tp *TickPlanner) markFirstSeen(dagName string, now time.Time) bool {
	tp.mu.Lock()
	defer tp.mu.Unlock()

	current := tp.watermarkState.DAGs[dagName]
	next := withFirstSeen(current, now)
	if next.FirstSeen.Equal(current.FirstSeen) {
		return false
	}
	tp.watermarkState.DAGs[dagName] = next
	return true
}

// withFirstSeen returns the watermark with now as when the DAG was first
// seen, unless it holds a time already.
func withFirstSeen(watermark schedulerstate.DAGWatermark, now time.Time) schedulerstate.DAGWatermark {
	if !watermark.FirstSeen.IsZero() {
		return watermark
	}
	next := schedulerstate.CloneDAGWatermark(watermark)
	next.FirstSeen = now.UTC()
	return next
}

// advanceDAGWatermark updates the per-DAG watermark to the given time.
// Caller must NOT hold tp.mu.
func (tp *TickPlanner) advanceDAGWatermark(dagName string, scheduledTime time.Time) bool {
	tp.mu.Lock()
	defer tp.mu.Unlock()

	dagState := schedulerstate.CloneDAGWatermark(tp.watermarkState.DAGs[dagName])
	if dagState.LastScheduledTime.Equal(scheduledTime) {
		return false
	}
	dagState.LastScheduledTime = scheduledTime
	tp.watermarkState.DAGs[dagName] = dagState
	return true
}

func (tp *TickPlanner) markOneOffConsumed(dagName, fingerprint string, scheduledTime time.Time) bool {
	if fingerprint == "" {
		return false
	}

	tp.mu.Lock()
	defer tp.mu.Unlock()

	dagState := schedulerstate.CloneDAGWatermark(tp.watermarkState.DAGs[dagName])
	if dagState.OneOffs == nil {
		dagState.OneOffs = make(map[string]schedulerstate.OneOffScheduleState)
	}

	state := dagState.OneOffs[fingerprint]
	if state.ScheduledTime.IsZero() {
		state.ScheduledTime = scheduledTime
	}
	if state.Status == schedulerstate.OneOffStatusConsumed {
		return false
	}

	state.Status = schedulerstate.OneOffStatusConsumed
	dagState.OneOffs[fingerprint] = state
	tp.watermarkState.DAGs[dagName] = dagState
	return true
}

// Flush writes the current scheduler state snapshot to durable storage.
// Safe for concurrent use; concurrent flushes save in snapshot order.
func (tp *TickPlanner) Flush(ctx context.Context) {
	tp.flushMu.Lock()
	defer tp.flushMu.Unlock()

	// Snapshot under read lock to avoid holding the lock during I/O.
	tp.mu.RLock()
	if tp.watermarkState == nil {
		tp.mu.RUnlock()
		return
	}
	snapshot := &schedulerstate.State{
		LastTick: tp.watermarkState.LastTick,
		DAGs:     make(map[string]schedulerstate.DAGWatermark, len(tp.watermarkState.DAGs)),
	}
	for dagName, dagState := range tp.watermarkState.DAGs {
		snapshot.DAGs[dagName] = schedulerstate.CloneDAGWatermark(dagState)
	}
	saveCatchup, catchupGen := tp.catchupDirty, tp.catchupGen
	var catchup map[string][]time.Time
	if saveCatchup {
		catchup = maps.Clone(tp.catchup)
	}
	tp.mu.RUnlock()

	// The catch-up slots are saved first, so a saved LastTick never passes
	// slots they lack. When they fail to save, the state is saved anyway:
	// an older saved LastTick would replay slots that already ran.
	if saveCatchup {
		if err := tp.cfg.StateStore.SaveCatchup(ctx, catchup); err != nil {
			logger.Warn(ctx, "Failed to save catch-up slots; retrying on the next flush", tag.Error(err))
		} else {
			// Slots changed since the snapshot are saved by the next flush.
			tp.mu.Lock()
			tp.catchupStored = len(catchup) > 0
			if tp.catchupGen == catchupGen {
				tp.catchupDirty = false
			}
			tp.mu.Unlock()
		}
	}
	// The flusher runs every few seconds; the state is written only once a
	// watermark or the last tick changed.
	if reflect.DeepEqual(snapshot, tp.saved.Load()) {
		return
	}
	if err := tp.cfg.StateStore.Save(ctx, snapshot); err != nil {
		logger.Error(ctx, "Failed to flush watermark state", tag.Error(err))
		return
	}
	tp.saved.Store(snapshot)
}

// Start launches the internal goroutines (event drainer + watermark flusher).
func (tp *TickPlanner) Start(ctx context.Context) {
	tp.lifecycleMu.Lock()
	defer tp.lifecycleMu.Unlock()

	if !tp.started.CompareAndSwap(false, true) {
		return
	}
	ctx, tp.cancel = context.WithCancel(ctx)
	tp.wg.Add(2)
	go func() {
		defer tp.wg.Done()
		tp.drainEvents(ctx)
	}()
	go func() {
		defer tp.wg.Done()
		tp.startFlusher(ctx)
	}()
}

// Stop cancels internal goroutines, waits for them, and performs a final flush.
func (tp *TickPlanner) Stop(ctx context.Context) {
	tp.lifecycleMu.Lock()
	cancel := tp.cancel
	tp.cancel = nil
	tp.lifecycleMu.Unlock()

	if cancel != nil {
		cancel()
	}
	tp.wg.Wait()
	if tp.cfg.BeforeFlush == nil || tp.cfg.BeforeFlush(ctx) {
		tp.Flush(ctx)
	}
}

// startFlusher runs the periodic watermark flusher. Blocks until ctx is done.
func (tp *TickPlanner) startFlusher(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tp.Flush(ctx)
		}
	}
}

// drainEvents continuously processes DAG change events. Blocks until ctx is done.
// A change sent as several events, such as one directory refresh, is saved
// once after its last event, together with any events queued behind it; a
// lone event is saved at once. State a restart cannot rebuild is saved
// before the next event (see restartCannotRebuild).
func (tp *TickPlanner) drainEvents(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-tp.cfg.Events:
			if !ok {
				return
			}
			if tp.applyQueuedEvents(ctx, event) {
				tp.Flush(ctx)
			}
		}
	}
}

// applyQueuedEvents applies event, the rest of its change, and the events
// queued behind them, and reports whether watermark state changed. Each
// event takes entryMu on its own, so Plan can run between them.
func (tp *TickPlanner) applyQueuedEvents(ctx context.Context, event DAGChangeEvent) bool {
	changed := false
	for {
		tp.entryMu.Lock()
		save := tp.applyEvent(ctx, event)
		tp.entryMu.Unlock()
		switch save {
		case eventSaveNow:
			tp.Flush(ctx)
			changed = false
		case eventSaveWithChange:
			changed = true
		case eventSaveNone:
		}

		next, ok := tp.nextQueuedEvent(ctx, event.More)
		if !ok {
			return changed
		}
		event = next
	}
}

// nextQueuedEvent returns the next event if one is queued. With wait, more
// events of the current change follow, so it waits for the next one. Changes
// left unsaved while it waits are still saved by the periodic flusher.
func (tp *TickPlanner) nextQueuedEvent(ctx context.Context, wait bool) (DAGChangeEvent, bool) {
	if ctx.Err() != nil {
		return DAGChangeEvent{}, false
	}
	if wait {
		select {
		case <-ctx.Done():
			return DAGChangeEvent{}, false
		case event, ok := <-tp.cfg.Events:
			return event, ok
		}
	}
	select {
	case event, ok := <-tp.cfg.Events:
		return event, ok
	default:
		return DAGChangeEvent{}, false
	}
}

// eventSave is when the watermark changes of a DAG change event must be
// saved.
type eventSave int

const (
	// eventSaveNone means the event changed no watermark.
	eventSaveNone eventSave = iota
	// eventSaveWithChange means a restart rebuilds the changes from the DAG
	// files, so they can wait until the whole change is applied.
	eventSaveWithChange
	// eventSaveNow means a restart cannot rebuild the changes, so they are
	// saved before the next event.
	eventSaveNow
)

// applyEvent processes a single DAG change event and reports when its
// watermark changes must be saved.
func (tp *TickPlanner) applyEvent(ctx context.Context, event DAGChangeEvent) eventSave {
	if event.DAG == nil {
		return eventSaveNone
	}
	flushNow := false

	switch event.Type {
	case DAGChangeAdded:
		dagName := event.DAG.Name
		active, activeOK := tp.activeDAGSchedules(ctx, event.DAGEntry)
		delete(tp.deletedGrace, dagName)
		tp.entries[dagName] = &plannerEntry{DAGEntry: event.DAGEntry}
		flushNow = tp.markFirstSeen(dagName, tp.cfg.Clock())
		// Set watermark to now (new DAGs have no catchup)
		flushNow = tp.advanceDAGWatermark(dagName, tp.cfg.Clock()) || flushNow
		if activeOK {
			flushNow = tp.reconcileStartScheduleState(event.DAG, active) || flushNow
			flushNow = tp.reconcileOneOffSchedules(event.DAG, active) || flushNow
			flushNow = tp.reconcileNextRun(dagName, active.start, tp.cfg.Clock().In(tp.cfg.Location), false) || flushNow
		} else {
			flushNow = tp.reconcileNextRun(dagName, nil, tp.cfg.Clock().In(tp.cfg.Location), true) || flushNow
		}
		logger.Info(ctx, "Planner: DAG added", tag.DAG(dagName))

	case DAGChangeUpdated:
		dagName := event.DAG.Name
		active, activeOK := tp.activeDAGSchedules(ctx, event.DAGEntry)
		delete(tp.deletedGrace, dagName)
		tp.entries[dagName] = &plannerEntry{DAGEntry: event.DAGEntry}
		if activeOK && event.DAG.CatchupWindow > 0 {
			flushNow = tp.recomputeBuffer(ctx, event.DAGEntry, active)
		} else {
			delete(tp.buffers, dagName)
		}
		if activeOK {
			flushNow = tp.reconcileStartScheduleState(event.DAG, active) || flushNow
			flushNow = tp.reconcileOneOffSchedules(event.DAG, active) || flushNow
			flushNow = tp.reconcileNextRun(dagName, active.start, tp.cfg.Clock().In(tp.cfg.Location), false) || flushNow
		} else {
			flushNow = tp.reconcileNextRun(dagName, nil, tp.cfg.Clock().In(tp.cfg.Location), true) || flushNow
		}
		logger.Info(ctx, "Planner: DAG updated", tag.DAG(dagName))

	case DAGChangeDeleted:
		dagName := event.DAG.Name
		delete(tp.entries, dagName)
		delete(tp.buffers, dagName)
		if tp.hasDAGWatermark(dagName) {
			tp.deletedGrace[dagName] = tp.cfg.Clock().Add(deletedWatermarkGrace)
		}
		// Preserve watermark state briefly across delete+add rewrite cycles so
		// the re-added DAG can detect schedule edits before its next slot.
		logger.Info(ctx, "Planner: DAG deleted", tag.DAG(dagName))
	}
	// The event may have rebuilt or dropped the DAG's catch-up queue.
	tp.mu.Lock()
	tp.saveQueue(event.DAG.Name)
	tp.mu.Unlock()

	// Checked even when this event changed nothing, since it can make
	// earlier unsaved state matter, as when it enables catch-up.
	if restartCannotRebuild(event.DAG, tp.savedWatermark(event.DAG.Name), tp.dagWatermark(event.DAG.Name)) {
		return eventSaveNow
	}
	if flushNow {
		return eventSaveWithChange
	}
	return eventSaveNone
}

// restartCannotRebuild reports whether a DAG's current watermark differs from
// its saved one in state that depends on what the scheduler saw over time
// rather than on the DAG files alone, so a restart from the saved state would
// not rebuild it: one-off state, which depends on when each one-off was
// registered and removed; where a new catch-up DAG starts catching up; and
// when skip_if_successful stopped counting earlier runs.
func restartCannotRebuild(dag *ir.DAG, saved, current schedulerstate.DAGWatermark) bool {
	if dag.CatchupWindow > 0 && !current.LastScheduledTime.Equal(saved.LastScheduledTime) {
		return true
	}
	if dag.SkipIfSuccessful && !current.SkipSuccessResetAt.Equal(saved.SkipSuccessResetAt) {
		return true
	}
	return !maps.EqualFunc(saved.OneOffs, current.OneOffs, func(a, b schedulerstate.OneOffScheduleState) bool {
		return a.Status == b.Status && a.ScheduledTime.Equal(b.ScheduledTime)
	})
}

// savedWatermark returns a DAG's watermark as Flush last wrote it.
func (tp *TickPlanner) savedWatermark(dagName string) schedulerstate.DAGWatermark {
	if saved := tp.saved.Load(); saved != nil {
		return saved.DAGs[dagName]
	}
	return schedulerstate.DAGWatermark{}
}

func (tp *TickPlanner) dagWatermark(dagName string) schedulerstate.DAGWatermark {
	tp.mu.RLock()
	defer tp.mu.RUnlock()
	return schedulerstate.CloneDAGWatermark(tp.watermarkState.DAGs[dagName])
}

func (tp *TickPlanner) reconcileOneOffSchedules(dag *ir.DAG, active activeDAGSchedules) bool {
	if dag == nil {
		return false
	}

	tp.mu.Lock()
	defer tp.mu.Unlock()

	current := tp.watermarkState.DAGs[dag.Name]
	next, changed := reconcileOneOffState(current, active.start, tp.cfg.Clock())
	if !changed {
		return false
	}

	if isZeroDAGWatermark(next) {
		delete(tp.watermarkState.DAGs, dag.Name)
	} else {
		tp.watermarkState.DAGs[dag.Name] = next
	}
	return true
}

func (tp *TickPlanner) reconcileNextRun(dagName string, schedules []ir.Schedule, now time.Time, suspended bool) bool {
	if dagName == "" {
		return false
	}

	tp.mu.Lock()
	defer tp.mu.Unlock()

	current := tp.watermarkState.DAGs[dagName]
	next := reconcileNextRunState(current, schedules, now, suspended)
	if sameTimePtr(current.NextRun, next.NextRun) {
		if _, ok := tp.watermarkState.DAGs[dagName]; ok {
			return false
		}
	}
	tp.watermarkState.DAGs[dagName] = next
	return true
}

func (tp *TickPlanner) recomputeDAGProjection(ctx context.Context, dag *ir.DAG) bool {
	if dag == nil {
		return false
	}
	entry, exists := tp.entries[dag.Name]
	if !exists {
		return false
	}
	active, ok := tp.activeDAGSchedules(ctx, entry.DAGEntry)
	if !ok {
		return tp.reconcileNextRun(dag.Name, nil, tp.cfg.Clock().In(tp.cfg.Location), true)
	}
	return tp.reconcileNextRun(
		dag.Name,
		active.start,
		tp.cfg.Clock().In(tp.cfg.Location),
		false,
	)
}

func (tp *TickPlanner) reconcileStartScheduleState(dag *ir.DAG, active activeDAGSchedules) bool {
	if dag == nil {
		return false
	}

	tp.mu.Lock()
	defer tp.mu.Unlock()

	current := tp.watermarkState.DAGs[dag.Name]
	next, changed := reconcileStartScheduleState(current, active.start, dag.SkipIfSuccessful, tp.cfg.Clock())
	if !changed {
		return false
	}

	if isZeroDAGWatermark(next) {
		delete(tp.watermarkState.DAGs, dag.Name)
	} else {
		tp.watermarkState.DAGs[dag.Name] = next
	}
	return true
}

func (tp *TickPlanner) hasDAGWatermark(dagName string) bool {
	tp.mu.RLock()
	defer tp.mu.RUnlock()

	if tp.watermarkState == nil {
		return false
	}
	_, ok := tp.watermarkState.DAGs[dagName]
	return ok
}

func (tp *TickPlanner) pruneExpiredDeletedWatermarks(now time.Time) bool {
	if len(tp.deletedGrace) == 0 {
		return false
	}

	tp.mu.Lock()
	defer tp.mu.Unlock()

	if tp.watermarkState == nil || tp.watermarkState.DAGs == nil {
		return false
	}

	changed := false
	for dagName, expiresAt := range tp.deletedGrace {
		if now.Before(expiresAt) {
			continue
		}
		delete(tp.deletedGrace, dagName)
		if _, active := tp.entries[dagName]; active {
			continue
		}
		if _, ok := tp.watermarkState.DAGs[dagName]; !ok {
			continue
		}
		delete(tp.watermarkState.DAGs, dagName)
		changed = true
	}
	return changed
}

// reinsertCatchupItem puts a failed catchup run back at the front of the
// DAG's schedule buffer so it retries on the next tick. If the buffer was
// already cleaned up, a new one is created.
func (tp *TickPlanner) reinsertCatchupItem(ctx context.Context, run PlannedRun) {
	tp.entryMu.Lock()
	defer tp.entryMu.Unlock()

	buf, ok := tp.buffers[run.DAG.Name]
	if !ok {
		buf = NewScheduleBuffer(run.DAG.Name, run.DAG.OverlapPolicy)
		tp.buffers[run.DAG.Name] = buf
	}
	if !buf.Prepend(QueueItem{
		DAGEntry:      run.DAGEntry,
		ScheduledTime: run.ScheduledTime,
		TriggerType:   run.TriggerType,
		ScheduleType:  run.ScheduleType,
		Schedule:      run.Schedule,
	}) {
		logger.Error(ctx, "Failed to re-insert catchup item; buffer full",
			tag.DAG(run.DAG.Name),
		)
	}
}

// resume retains pending work and adds slots missed while the scheduler was paused.
// A DAG that is not caught up records its latest skipped slot as missed.
func (tp *TickPlanner) resume(ctx context.Context, now time.Time) {
	tp.entryMu.Lock()
	defer tp.entryMu.Unlock()
	tp.mu.Lock()
	lastTick := tp.watermarkState.LastTick
	// Before the first tick, Init has settled the slots up to the minute
	// before the one it counted that tick on, by outage or replay.
	if !tp.firstTick.IsZero() {
		if settled := tp.firstTick.Add(-time.Minute); settled.After(lastTick) {
			lastTick = settled
		}
	}
	tp.firstTick = time.Time{}
	tp.mu.Unlock()
	tp.recordOutage(ctx, lastTick, now)
	for name, entry := range tp.entries {
		dag := entry.DAG
		active, ok := tp.activeDAGSchedules(ctx, entry.DAGEntry)
		if !ok {
			continue
		}
		if !tp.cfg.QueuesEnabled || dag.CatchupWindow <= 0 {
			tp.recordMissedSlot(ctx, entry.DAGEntry, active, lastTick, now)
			continue
		}
		tp.mu.RLock()
		from := ComputeReplayFrom(dag.CatchupWindow, tp.replayAfter(lastTick),
			tp.watermarkState.DAGs[name].LastScheduledTime, now)
		tp.mu.RUnlock()
		buffer := tp.buffers[name]
		if buffer != nil && buffer.Len() > 0 {
			// Pending buffers already cover their interval, including gaps between cron slots.
			last := buffer.items[len(buffer.items)-1].ScheduledTime
			if last.After(from) {
				from = last
			}
		}
		missed := computeMissedScheduleIntervals(active.start, from.In(tp.cfg.Location), now)
		if len(missed) == 0 {
			continue
		}
		if buffer == nil {
			buffer = NewScheduleBuffer(name, dag.OverlapPolicy)
			tp.buffers[name] = buffer
		}
		for _, interval := range missed {
			buffer.items = append(buffer.items, QueueItem{DAGEntry: entry.DAGEntry, ScheduledTime: interval.ScheduledTime,
				TriggerType: ir.TriggerTypeCatchUp, ScheduleType: ScheduleTypeStart, Schedule: interval.Schedule})
		}
		tp.trimBuffer(buffer)
	}
}

// trimBuffer retains the newest slots after pending and recovered work are merged.
func (tp *TickPlanner) trimBuffer(buffer *ScheduleBuffer) bool {
	slices.SortFunc(buffer.items, func(a, b QueueItem) int {
		return a.ScheduledTime.Compare(b.ScheduledTime)
	})
	if buffer.overlapPolicy == ir.OverlapPolicyLatest && buffer.Len() > 1 {
		dropped := buffer.DropAllButLast()
		return tp.advanceDAGWatermark(buffer.dagName, dropped[len(dropped)-1].ScheduledTime)
	}
	if buffer.maxItems > 0 && buffer.Len() > buffer.maxItems {
		dropped := buffer.Len() - buffer.maxItems
		lastDropped := buffer.items[dropped-1].ScheduledTime
		buffer.items = slices.Delete(buffer.items, 0, dropped)
		return tp.advanceDAGWatermark(buffer.dagName, lastDropped)
	}
	return false
}

// recomputeBuffer refreshes pending runs and adds missed slots from the watermark.
func (tp *TickPlanner) recomputeBuffer(ctx context.Context, entry DAGEntry, active activeDAGSchedules) bool {
	dag := entry.DAG
	if !tp.cfg.QueuesEnabled || len(active.start) == 0 {
		delete(tp.buffers, dag.Name)
		return false
	}

	// Snapshot needed values under the lock to avoid reading the shared map
	// after releasing it (Advance and applyEvent can modify DAGs concurrently).
	tp.mu.RLock()
	lastTick := tp.replayAfter(tp.watermarkState.LastTick)
	var lastScheduledTime time.Time
	if wm, ok := tp.watermarkState.DAGs[dag.Name]; ok {
		lastScheduledTime = wm.LastScheduledTime
	}
	tp.mu.RUnlock()

	now := tp.cfg.Clock().In(tp.cfg.Location)

	replayFrom := ComputeReplayFrom(dag.CatchupWindow, lastTick, lastScheduledTime, now)
	missed := computeMissedScheduleIntervals(active.start, replayFrom.In(tp.cfg.Location), now)

	q := NewScheduleBuffer(dag.Name, dag.OverlapPolicy)
	seen := make(map[time.Time]bool)
	if pending := tp.buffers[dag.Name]; pending != nil {
		// Keep compatible pending slots and execute the updated definition.
		schedules := make(map[string]ir.Schedule, len(active.start))
		for _, schedule := range active.start {
			fingerprint := schedule.Fingerprint()
			if _, exists := schedules[fingerprint]; !exists {
				schedules[fingerprint] = schedule
			}
		}
		for _, item := range pending.items {
			// A calendar edit keeps the fingerprint but can drop the slot's
			// date, so the slot must still be a fire of the schedule.
			if schedule, ok := schedules[item.Schedule.Fingerprint()]; ok && scheduleMatchesFireTime(schedule, item.ScheduledTime) {
				item.DAGEntry = entry
				// Re-select the first active entry in case the order or overlap changed.
				if candidate, ok := firstCronFiring(active.start, item.ScheduledTime); ok {
					item.Schedule = candidate
				}
				q.items = append(q.items, item)
				seen[item.ScheduledTime.UTC()] = true
			}
		}
	}
	for _, interval := range missed {
		if seen[interval.ScheduledTime.UTC()] {
			continue
		}
		q.items = append(q.items, QueueItem{
			DAGEntry:      entry,
			ScheduledTime: interval.ScheduledTime,
			TriggerType:   ir.TriggerTypeCatchUp,
			ScheduleType:  ScheduleTypeStart,
			Schedule:      interval.Schedule,
		})
	}
	if q.Len() == 0 {
		delete(tp.buffers, dag.Name)
		return false
	}
	watermarkAdvanced := tp.trimBuffer(q)

	tp.buffers[dag.Name] = q

	logger.Info(ctx, "Recomputed catch-up buffer",
		tag.DAG(dag.Name),
		slog.Int("missedCount", len(missed)),
	)
	return watermarkAdvanced
}

// queuesRun reports a scheduled run the queue admits rather than one the
// scheduler starts as its schedule fires, so the queue's capacity paces every
// run of the DAGs that share it.
func (tp *TickPlanner) queuesRun(ctx context.Context, run PlannedRun) (bool, error) {
	if !tp.cfg.QueuesEnabled || tp.cfg.Enqueue == nil || tp.cfg.HasGlobalQueue == nil {
		return false, nil
	}
	return tp.cfg.HasGlobalQueue(ctx, run.DAG, string(run.Schedule.Params))
}

// DispatchRun dispatches a PlannedRun using the configured dispatch functions.
func (tp *TickPlanner) DispatchRun(ctx context.Context, run PlannedRun) {
	logger.Info(ctx, "Dispatching planned run",
		tag.DAG(run.DAG.Name),
		slog.String("scheduleType", run.ScheduleType.String()),
		slog.String("scheduledTime", run.ScheduledTime.Format(time.RFC3339)),
	)

	if run.ScheduleType == ScheduleTypeStart &&
		isSchedulerManagedTriggerType(run.TriggerType) {
		suspended, err := isSuspendedDAG(ctx, tp.cfg.IsSuspended, run.DAG, run.DefinitionID)
		if err != nil {
			logger.Error(ctx, "Failed to check DAG suspension; skipping dispatch",
				tag.DAG(run.DAG.Name), tag.Error(err))
			tp.recordStartSlot(run, schedulerstate.SlotFailed)
			if run.TriggerType == ir.TriggerTypeCatchUp {
				tp.reinsertCatchupItem(ctx, run)
			}
			return
		}
		if suspended {
			logger.Info(ctx, "Skipping suspended scheduler-managed run dispatch",
				tag.DAG(run.DAG.Name),
				slog.String("trigger_type", run.TriggerType.String()),
			)
			if run.TriggerType == ir.TriggerTypeCatchUp {
				tp.advanceDAGWatermark(run.DAG.Name, run.ScheduledTime)
			}
			return
		}
	}

	if run.ScheduleType == ScheduleTypeStart && run.Schedule.IsOneOff() {
		exists, err := tp.cfg.RunExists(ctx, run.DAG, run.RunID)
		if err != nil {
			logger.Error(ctx, "Failed to check for existing one-off dag-run",
				tag.DAG(run.DAG.Name),
				tag.RunID(run.RunID),
				tag.Error(err),
			)
			return
		}
		if !exists {
			legacyRunID := generateLegacyOneOffRunID(run.DAG.Name, run.Fingerprint, run.ScheduledTime)
			exists, err = tp.cfg.RunExists(ctx, run.DAG, legacyRunID)
			if err != nil {
				logger.Error(ctx, "Failed to check for existing one-off dag-run",
					tag.DAG(run.DAG.Name),
					tag.RunID(legacyRunID),
					tag.Error(err),
				)
				return
			}
		}
		if exists {
			if tp.markOneOffConsumed(run.DAG.Name, run.Fingerprint, run.ScheduledTime) {
				tp.recomputeDAGProjection(ctx, run.DAG)
				tp.Flush(ctx)
			}
			return
		}
	}

	var err error
	switch run.ScheduleType {
	case ScheduleTypeStart:
		if run.TriggerType == ir.TriggerTypeCatchUp {
			if tp.cfg.Enqueue == nil {
				logger.Error(ctx, "Catchup dispatch requires queues to be enabled; skipping",
					tag.DAG(run.DAG.Name),
				)
				return
			}
			// A slot replayed by an earlier release has one of these IDs.
			for _, earlierRunID := range []string{
				generateLegacyCatchupRunID(run.DAG.Name, run.ScheduledTime),
				GenerateCatchupRunID(run.DAG.Name, run.ScheduledTime),
			} {
				exists, existsErr := tp.cfg.RunExists(ctx, run.DAG, earlierRunID)
				if existsErr != nil {
					logger.Error(ctx, "Failed to check for existing catchup dag-run",
						tag.DAG(run.DAG.Name),
						tag.RunID(earlierRunID),
						tag.Error(existsErr),
					)
					tp.reinsertCatchupItem(ctx, run)
					return
				}
				if exists {
					tp.advanceDAGWatermark(run.DAG.Name, run.ScheduledTime)
					tp.recordStartSlot(run, schedulerstate.SlotDone)
					return
				}
			}
			enqueue := func() error {
				err = tp.cfg.Enqueue(ctx, run.DAGEntry, run.RunID, run.TriggerType, run.ScheduledTime, string(run.Schedule.Params))
				// An enqueue error is handled below as for any dispatch.
				return nil
			}
			if tp.cfg.BackfillGuard == nil {
				_ = enqueue()
			} else {
				held, guardErr := tp.cfg.BackfillGuard(ctx, run.DAGEntry, run.ScheduledTime, enqueue)
				if guardErr != nil {
					logger.Error(ctx, "Failed to check whether a backfill holds the catchup slot",
						tag.DAG(run.DAG.Name),
						tag.ScheduledTime(run.ScheduledTime),
						tag.Error(guardErr),
					)
					tp.reinsertCatchupItem(ctx, run)
					return
				}
				if held {
					tp.advanceDAGWatermark(run.DAG.Name, run.ScheduledTime)
					tp.recordStartSlot(run, schedulerstate.SlotDone)
					return
				}
			}
		} else if queued, queueErr := tp.queuesRun(ctx, run); queueErr != nil {
			err = queueErr
		} else if queued {
			err = tp.cfg.Enqueue(ctx, run.DAGEntry, run.RunID, run.TriggerType, run.ScheduledTime, string(run.Schedule.Params))
		} else {
			err = tp.cfg.Dispatch(ctx, run.DAGEntry, run.RunID, run.TriggerType, run.ScheduledTime, string(run.Schedule.Params))
		}
	case ScheduleTypeStop:
		err = tp.cfg.Stop(ctx, run.DAG)
	case ScheduleTypeRestart:
		err = tp.cfg.Restart(ctx, run.DAGEntry, run.ScheduledTime)
	}

	if err != nil {
		if run.ScheduleType == ScheduleTypeStart && run.Schedule.IsOneOff() {
			exists, existsErr := tp.cfg.RunExists(ctx, run.DAG, run.RunID)
			if existsErr != nil {
				logger.Error(ctx, "Failed to re-check one-off dag-run after dispatch error",
					tag.DAG(run.DAG.Name),
					tag.RunID(run.RunID),
					tag.Error(existsErr),
				)
				return
			}
			if !exists {
				legacyRunID := generateLegacyOneOffRunID(run.DAG.Name, run.Fingerprint, run.ScheduledTime)
				exists, existsErr = tp.cfg.RunExists(ctx, run.DAG, legacyRunID)
				if existsErr != nil {
					logger.Error(ctx, "Failed to re-check one-off dag-run after dispatch error",
						tag.DAG(run.DAG.Name),
						tag.RunID(legacyRunID),
						tag.Error(existsErr),
					)
					return
				}
			}
			if exists {
				if tp.markOneOffConsumed(run.DAG.Name, run.Fingerprint, run.ScheduledTime) {
					tp.recomputeDAGProjection(ctx, run.DAG)
					tp.Flush(ctx)
				}
				return
			}
		}
		if run.ScheduleType == ScheduleTypeStart && !run.Schedule.IsOneOff() {
			exists, existsErr := tp.cfg.RunExists(ctx, run.DAG, run.RunID)
			if existsErr != nil {
				logger.Error(ctx, "Failed to re-check dag-run after dispatch error",
					tag.DAG(run.DAG.Name),
					tag.RunID(run.RunID),
					tag.Error(existsErr),
				)
				// The slot may have started, so its outcome stays unsettled.
				if run.TriggerType == ir.TriggerTypeCatchUp {
					tp.reinsertCatchupItem(ctx, run)
				}
				return
			}
			if exists {
				if run.TriggerType == ir.TriggerTypeCatchUp {
					tp.advanceDAGWatermark(run.DAG.Name, run.ScheduledTime)
				}
				tp.recordStartSlot(run, schedulerstate.SlotDispatched)
				return
			}
		}

		logger.Error(ctx, "Failed to dispatch run",
			tag.DAG(run.DAG.Name),
			slog.String("scheduleType", run.ScheduleType.String()),
			tag.Error(err),
		)
		tp.recordStartSlot(run, schedulerstate.SlotFailed)

		// For catchup runs: the item was already popped from the buffer by
		// Plan(). Re-insert it at the front so it retries on the next tick
		// instead of being lost until scheduler restart.
		if run.TriggerType == ir.TriggerTypeCatchUp && run.ScheduleType == ScheduleTypeStart {
			tp.reinsertCatchupItem(ctx, run)
		}
		return
	}

	// On successful catchup dispatch, advance the per-DAG watermark.
	if run.TriggerType == ir.TriggerTypeCatchUp && run.ScheduleType == ScheduleTypeStart {
		tp.advanceDAGWatermark(run.DAG.Name, run.ScheduledTime)
	}
	tp.recordStartSlot(run, schedulerstate.SlotDispatched)
	if run.ScheduleType == ScheduleTypeStart && run.Schedule.IsOneOff() {
		if tp.markOneOffConsumed(run.DAG.Name, run.Fingerprint, run.ScheduledTime) {
			tp.recomputeDAGProjection(ctx, run.DAG)
			tp.Flush(ctx)
		}
	}
}

// recordStartSlot records what came of the slot of a cron start run.
func (tp *TickPlanner) recordStartSlot(run PlannedRun, outcome schedulerstate.SlotOutcome) {
	if run.ScheduleType == ScheduleTypeStart && run.Schedule.IsCron() {
		tp.recordSlot(run.DAG.Name, run.ScheduledTime, outcome)
	}
}

func shouldPreferStartCandidate(candidate, current PlannedRun, hasCurrent bool) bool {
	if !hasCurrent {
		return true
	}
	if candidate.ScheduledTime.Before(current.ScheduledTime) {
		return true
	}
	if candidate.ScheduledTime.Equal(current.ScheduledTime) && candidate.Schedule.IsOneOff() && !current.Schedule.IsOneOff() {
		return true
	}
	return false
}
