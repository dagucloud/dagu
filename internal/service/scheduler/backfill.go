// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/backfill"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/intake"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/proc"
	queuedomain "github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// liveRunChecker reports whether a run counts for a DAG's live schedule. A
// backfill run does not: a live slot is queued ahead of it instead of
// skipped. A run whose status cannot be found yet counts.
func liveRunChecker(repository *persis.DAGRunRepository) func(context.Context, ir.DAGRunRef) (bool, error) {
	return func(ctx context.Context, ref ir.DAGRunRef) (bool, error) {
		attempt, err := repository.FindAttempt(ctx, ref)
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		status, err := attempt.ReadStatus(ctx)
		if err != nil {
			return false, err
		}
		return status.BackfillID == "", nil
	}
}

// liveQueuedChecker reports whether a DAG has a queued run that counts for
// its live schedule.
func liveQueuedChecker(queueStore queuedomain.QueueStore, live func(context.Context, ir.DAGRunRef) (bool, error)) IsQueuedFunc {
	return func(ctx context.Context, dag *ir.DAG) (bool, error) {
		items, err := queuedItemsOfDAG(ctx, queueStore, dag)
		if err != nil {
			return false, err
		}
		for _, item := range items {
			ref, err := item.Data()
			if err != nil {
				return true, nil
			}
			if counts, err := live(ctx, *ref); err != nil || counts {
				return true, err
			}
		}
		return false, nil
	}
}

// queuedItemsOfDAG returns the queued items of the DAG's runs: those in its
// queue, or in every queue when each run resolves its own.
func queuedItemsOfDAG(ctx context.Context, queueStore queuedomain.QueueStore, dag *ir.DAG) ([]queuedomain.QueuedItemData, error) {
	if !dag.QueuePerRun() {
		return queueStore.ListByDAGName(ctx, dag.ProcGroup(), dag.Name)
	}
	items, err := queueStore.All(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(items, func(item queuedomain.QueuedItemData) bool {
		ref, err := item.Data()
		return err != nil || ref.Name != dag.Name
	}), nil
}

// liveRunningChecker reports whether a DAG has a running run that counts
// for its live schedule.
func liveRunningChecker(procRepository processRepository, live func(context.Context, ir.DAGRunRef) (bool, error)) IsRunningFunc {
	return func(ctx context.Context, dag *ir.DAG) (bool, error) {
		// A DAG whose runs resolve their own queues has no one group to count.
		if !dag.QueuePerRun() {
			count, err := procRepository.CountAliveByDAGName(ctx, dag.ProcGroup(), dag.Name)
			if err != nil || count == 0 {
				return false, err
			}
		}
		entries, err := freshRunEntries(ctx, procRepository, dag)
		if err != nil {
			return false, err
		}
		for _, entry := range entries {
			if counts, err := live(ctx, entry.Meta.DAGRun()); err != nil || counts {
				return true, err
			}
		}
		return false, nil
	}
}

// freshRunEntries returns the fresh process entries of a DAG's runs on this
// host: in its queue, or in any queue when each run resolves its own.
func freshRunEntries(ctx context.Context, procRepository processRepository, dag *ir.DAG) ([]proc.ProcEntry, error) {
	entries, err := procRepository.ListAllEntries(ctx)
	if err != nil {
		return nil, err
	}
	perRun := dag.QueuePerRun()
	var fresh []proc.ProcEntry
	for _, entry := range entries {
		if entry.Fresh && entry.Meta.Name == dag.Name && (perRun || entry.GroupName == dag.ProcGroup()) {
			fresh = append(fresh, entry)
		}
	}
	return fresh, nil
}

// liveWaitChecker returns when the wait began that holds back a DAG's live
// slots, from the stored status of each of its runs that live here and are
// not of a backfill. A run on a worker lives elsewhere, so without such a run
// the latest run stands for them, as it does for the live schedule.
func liveWaitChecker(procRepository processRepository, repository *persis.DAGRunRepository, latest GetLatestStatusFunc) WaitingSinceFunc {
	return func(ctx context.Context, dag *ir.DAG) (time.Time, error) {
		entries, err := freshRunEntries(ctx, procRepository, dag)
		if err != nil {
			return time.Time{}, err
		}
		var statuses []*ir.DAGRunStatus
		for _, entry := range entries {
			attempt, err := repository.FindAttempt(ctx, entry.Meta.DAGRun())
			if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
				// A run that has written no status yet holds the slot back
				// and does not wait.
				return time.Time{}, nil
			}
			if err != nil {
				return time.Time{}, err
			}
			status, err := attempt.ReadStatus(ctx)
			if err != nil {
				return time.Time{}, err
			}
			if status.BackfillID == "" {
				statuses = append(statuses, status)
			}
		}
		if len(statuses) == 0 {
			status, err := latest(ctx, dag)
			if err != nil {
				return time.Time{}, err
			}
			statuses = append(statuses, &status)
		}
		var earliest time.Time
		for _, status := range statuses {
			since := backfill.WaitSince(status)
			if since.IsZero() {
				return time.Time{}, nil
			}
			if earliest.IsZero() || since.Before(earliest) {
				earliest = since
			}
		}
		return earliest, nil
	}
}

// backfillDispatchInterval is how often the active scheduler advances open
// backfills. The end of a backfill's run advances them sooner, when the event
// store reports it; the interval covers a missed or unreported end.
const backfillDispatchInterval = 10 * time.Second

// newBackfillDispatcher returns the dispatcher of the scheduler's backfills,
// or nil when there is no backfill store.
func (s *Scheduler) newBackfillDispatcher(store backfill.Store) *backfill.Dispatcher {
	if store == nil {
		return nil
	}
	return &backfill.Dispatcher{
		Store:   store,
		History: s.dagRunRepository,
		ReadRun: func(ctx context.Context, ref ir.DAGRunRef) (*ir.DAGRunStatus, error) {
			attempt, err := s.dagRunRepository.FindAttempt(ctx, ref)
			if err != nil {
				return nil, err
			}
			return attempt.ReadStatus(ctx)
		},
		Target:       s.backfillTarget,
		Enqueue:      s.enqueueBackfillRun,
		ReadDAGState: s.backfillDAGState,
		RetryWindow:  s.config.Scheduler.RetryFailureWindow,
		Now:          s.clock,
	}
}

// backfillDAGState reports whether the file a backfill's DAG was submitted
// from still defines that DAG, and whether that definition disables it. A
// delete, a rename of the file, or a rename of the DAG inside it makes the
// DAG gone.
func (s *Scheduler) backfillDAGState(ctx context.Context, record *backfill.Record) (backfill.DAGState, error) {
	path := record.DAGFile
	if path == "" {
		return backfill.DAGPresent, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.scope.dagsDir, path)
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return backfill.DAGGone, nil
		}
		return backfill.DAGPresent, err
	}
	// The base configs count, since one may disable the DAG.
	dag, err := spec.Load(ctx, path, append(s.scope.dagLoadOptions(), spec.OnlyMetadata())...)
	switch {
	case err != nil:
		// A file that does not load may be mid-edit, which says nothing
		// about the DAG it defines.
		return backfill.DAGPresent, nil
	case dag.Name != record.DAGName:
		return backfill.DAGGone, nil
	case dag.Disabled:
		return backfill.DAGDisabled, nil
	default:
		return backfill.DAGPresent, nil
	}
}

// guardCatchupSlot runs the enqueue of a catchup slot unless a backfill
// holds the slot. It holds the lock under which the dispatcher queues the
// DAG's backfill runs, so catchup and a backfill never both run a slot.
func (s *Scheduler) guardCatchupSlot(ctx context.Context, entry DAGEntry, slot time.Time, enqueue func() error) (bool, error) {
	dag := entry.DAG
	profile, err := s.dagExecutor.defaultProfileName(ctx, entry.DefinitionID, dag)
	if err != nil {
		return false, fmt.Errorf("resolve the DAG's profile: %w", err)
	}
	unlock, err := s.backfills.Store.LockDAG(ctx, dag.Name)
	if err != nil {
		return false, err
	}
	defer unlock()
	sched := backfill.SlotSchedule{Schedules: dag.Schedule, Profile: profile, Location: s.config.Core.Location}
	history, err := backfill.LoadHistory(ctx, s.dagRunRepository, dag, sched, slot, slot)
	if err != nil {
		return false, err
	}
	if backfill.HeldByBackfill(slot, sched, history) {
		return true, nil
	}
	return false, enqueue()
}

// backfillTarget loads a backfill's DAG from the definition pinned at submit.
func (s *Scheduler) backfillTarget(ctx context.Context, record *backfill.Record) (backfill.Target, error) {
	opts := append(s.scope.dagLoadOptions(), spec.WithCalendarsDir(s.config.Paths.CalendarsDir), spec.WithName(record.DAGName))
	dag, err := spec.LoadYAML(ctx, record.Definition, opts...)
	if err != nil {
		return backfill.Target{}, fmt.Errorf("load the pinned definition: %w", err)
	}
	dag.IdentityFile = record.SourceFile
	return backfill.Target{
		DAG: dag,
		Schedule: backfill.SlotSchedule{
			Schedules: dag.Schedule,
			Profile:   record.Options.Profile,
			Location:  s.config.Core.Location,
		},
	}, nil
}

// enqueueBackfillRun queues the run of one slot with the backfill's params,
// profile, and identity.
func (s *Scheduler) enqueueBackfillRun(ctx context.Context, record *backfill.Record, target backfill.Target, slot backfill.RecordSlot, runID string) error {
	var params any
	if record.Options.Params != "" {
		params = record.Options.Params
	} else if sched, ok := ir.FiringSchedule(
		target.Schedule.Schedules, target.Schedule.Profile, target.Schedule.Location, slot.At,
	); ok && len(sched.Params) > 0 {
		params = string(sched.Params)
	}
	dag, err := rehydrateExecutionDAG(ctx, target.DAG, params, s.scope.baseConfig, s.scope.dagsDir)
	if err != nil {
		return err
	}
	_, err = intake.EnqueueRun(ctx, intake.QueueRequest{
		DAGRunRepository: s.dagRunRepository,
		QueueStore:       s.queueStore,
		DAG:              dag,
		DAGRunID:         runID,
		LogBaseDir:       s.scope.logDir,
		ArtifactBaseDir:  s.scope.artifactDir,
		TriggerType:      ir.TriggerTypeBackfill,
		TriggerActor:     record.Actor,
		ScheduleTime:     stringutil.FormatTime(slot.At),
		ScheduleWindow:   slot.Window,
		ProfileName:      record.Options.Profile,
		DefinitionID:     s.definitionID(record.DAGName),
		BackfillID:       record.ID,
	})
	if err != nil {
		return err
	}
	logger.Info(ctx, "Backfill run enqueued", tag.DAG(record.DAGName), tag.RunID(runID))
	return nil
}

// definitionID returns the definition ID of a DAG the scheduler knows by
// name, or empty.
func (s *Scheduler) definitionID(dagName string) string {
	if s.entryReader == nil {
		return ""
	}
	for _, entry := range s.entryReader.Entries() {
		if entry.DAG != nil && entry.DAG.Name == dagName {
			return entry.DefinitionID
		}
	}
	return ""
}

// startBackfillDispatcher advances open backfills until the scheduler
// stops. It dispatches nothing while the lease is lost or the scheduler is
// paused.
func (s *Scheduler) startBackfillDispatcher(ctx context.Context) {
	if s.backfills == nil {
		return
	}
	ticker := time.NewTicker(backfillDispatchInterval)
	defer ticker.Stop()
	var ended time.Time
	var took time.Duration
	advance := func(dagNames []string) {
		start := time.Now()
		s.advanceBackfills(ctx, dagNames)
		ended = time.Now()
		took = ended.Sub(start)
	}
	advance(nil)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.quit:
			return
		case <-ticker.C:
			// A full advance covers the DAGs a run end woke.
			s.backfillWakes.take()
			advance(nil)
		case <-s.backfillWakes.ch:
			// Run ends can keep coming, so an advance they wake waits at
			// least as long as the last advance took, and a second at least.
			// Wakes then hold the loop at most half of the time.
			select {
			case <-ctx.Done():
				return
			case <-s.quit:
				return
			case <-time.After(time.Until(ended.Add(max(took, backfillWakeGap)))):
			}
			if dagNames := s.backfillWakes.take(); len(dagNames) > 0 {
				advance(dagNames)
			}
		}
	}
}

// backfillWakeGap is the least time between an advance and the next one that
// a run end wakes.
const backfillWakeGap = time.Second

// backfillWakes collects the DAGs whose backfills a run end should advance
// before the next dispatch interval.
type backfillWakes struct {
	ch   chan struct{}
	mu   sync.Mutex
	dags map[string]struct{}
}

func newBackfillWakes() *backfillWakes {
	return &backfillWakes{ch: make(chan struct{}, 1), dags: make(map[string]struct{})}
}

// add notes a DAG to advance and wakes the dispatch loop without waiting.
func (w *backfillWakes) add(dagName string) {
	w.mu.Lock()
	w.dags[dagName] = struct{}{}
	w.mu.Unlock()
	select {
	case w.ch <- struct{}{}:
	default:
	}
}

// take returns the DAGs noted since the last take and forgets them.
func (w *backfillWakes) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	dagNames := slices.Sorted(maps.Keys(w.dags))
	clear(w.dags)
	return dagNames
}

// wakeBackfills advances the open backfills of a DAG soon after one of its
// runs ends, so the backfill's next slot does not wait for the dispatch
// interval. A run of a DAG without an open backfill wakes nothing.
func (s *Scheduler) wakeBackfills(dagName string) {
	if s.backfills.HasOpen(dagName) {
		s.backfillWakes.add(dagName)
	}
}

// advanceBackfills advances the open backfills of dagNames, or of every DAG
// when dagNames is nil.
func (s *Scheduler) advanceBackfills(ctx context.Context, dagNames []string) {
	if s.leaseExpired(ctx) {
		return
	}
	paused, err := newPauseChecker(s.pauseStore)(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to read the scheduler pause", tag.Error(err))
		return
	}
	if paused {
		return
	}
	if dagNames == nil {
		err = s.backfills.Tick(ctx)
	} else {
		err = s.backfills.TickDAGs(ctx, dagNames)
	}
	if err != nil {
		logger.Error(ctx, "Failed to advance backfills", tag.Error(err))
	}
}
