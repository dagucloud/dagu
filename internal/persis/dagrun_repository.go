// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// DAGRunRepository provides application-level access to persisted DAG runs.
type DAGRunRepository struct {
	store             DAGRunStore
	workDirs          dagrun.WorkDirStore
	latestStatusToday bool
	location          *time.Location
	now               func() time.Time
	retentionDays     int
	removalEnqueuer   DAGRunRemovalEnqueuer
	ephemeral         DAGRunStore
	conversations     dagrun.ConversationStore
	ephemeralConvs    dagrun.ConversationStore
	resumeWatches     dagrun.ResumeWatchStore
	slotIndex         SlotIndex
	calendars         *spec.CalendarSource
	onRetry           func(context.Context, *ir.DAGRunStatus) error
}

// NewDAGRunRepository creates a repository backed by store.
func NewDAGRunRepository(store DAGRunStore, workDirs dagrun.WorkDirStore, options DAGRunRepositoryOptions) *DAGRunRepository {
	location := options.Location
	if location == nil {
		location = time.Local
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	if workDirs == nil {
		workDirs = noopWorkDirStore{}
	}
	return &DAGRunRepository{
		store:             store,
		workDirs:          workDirs,
		latestStatusToday: options.LatestStatusToday,
		location:          location,
		now:               now,
		retentionDays:     options.RetentionDays,
		removalEnqueuer:   options.RemovalEnqueuer,
		ephemeral:         options.EphemeralStore,
		conversations:     options.Conversations,
		ephemeralConvs:    options.EphemeralConversations,
		resumeWatches:     options.ResumeWatches,
		slotIndex:         options.SlotIndex,
		calendars:         calendarSource(options.CalendarsDir),
		onRetry:           options.OnRetry,
	}
}

// ResumeWatches returns the store of the watches of the resumes under way, or
// nil when the repository keeps none.
func (r *DAGRunRepository) ResumeWatches() dagrun.ResumeWatchStore {
	return r.resumeWatches
}

func calendarSource(dir string) *spec.CalendarSource {
	if dir == "" {
		return nil
	}
	return spec.NewCalendarSource(dir)
}

// CreateAttempt creates an attempt within a DAG run.
func (r *DAGRunRepository) CreateAttempt(
	ctx context.Context,
	dag *ir.DAG,
	timestamp time.Time,
	dagRunID string,
	options DAGRunCreateAttemptOptions,
) (dagrun.Attempt, error) {
	if dagRunID == "" {
		return nil, dagrun.ErrDAGRunIDEmpty
	}
	if !options.RootDAGRun.Zero() && options.RootDAGRun.ID == "" {
		return nil, dagrun.ErrDAGRunIDEmpty
	}
	release, err := r.lockNewRoot(ctx, dag, options)
	if err != nil {
		return nil, err
	}
	defer release()
	store, ephemeral, err := r.createStore(ctx, dag, dagRunID, options)
	if err != nil {
		return nil, err
	}
	attempt, err := store.CreateAttempt(ctx, DAGRunCreateAttemptRequest{
		DAG:        dag,
		RootDAGRun: options.RootDAGRun,
		Timestamp:  timestamp,
		DAGRunID:   dagRunID,
		AttemptID:  options.AttemptID,
		Retry:      options.Retry,

		UniqueAttemptID: options.UniqueAttemptID,
	})
	if err != nil {
		return nil, err
	}
	wrapped := newEventingAttempt(attempt, dag, ephemeral)
	// Only a new top-level run is a run of its slot; a retry is the same run.
	if r.slotIndex != nil && !ephemeral && !options.Retry && options.RootDAGRun.Zero() {
		wrapped.(*eventingAttempt).slots = &slotRecorder{index: r.slotIndex, location: r.location, calendars: r.calendars}
	}
	if r.onRetry != nil && !ephemeral && options.Retry && options.RootDAGRun.Zero() {
		wrapped.(*eventingAttempt).onRetry = r.onRetry
	}
	return wrapped, nil
}

// RecentStatuses returns the newest readable status for recent DAG runs.
func (r *DAGRunRepository) RecentStatuses(ctx context.Context, name string, limit int) ([]ir.DAGRunStatus, error) {
	return r.store.RecentStatuses(ctx, name, recentLimit(ctx, limit))
}

// RunHistoryLocator is implemented by a DAG-run store that keeps the run
// history of a DAG (specs/100-service-run-history.md) in a directory.
type RunHistoryLocator interface {
	// RunHistoryDir returns the directory of the run history of a DAG. The
	// retention of the runs of the DAG never removes it.
	RunHistoryDir(dagName string) string
}

// RunHistoryDir returns the directory of the run history of a DAG. It reports
// false when the store keeps no run history.
func (r *DAGRunRepository) RunHistoryDir(dagName string) (string, bool) {
	locator, ok := r.store.(RunHistoryLocator)
	if !ok || dagName == "" {
		return "", false
	}
	return locator.RunHistoryDir(dagName), true
}

// recentLimit returns limit, or the default for a limit that is not positive.
func recentLimit(ctx context.Context, limit int) int {
	if limit <= 0 {
		logger.Warn(ctx, "Non-positive recent DAG-run limit, using default of 10", slog.Int("limit", limit))
		return 10
	}
	return limit
}

// LatestAttempt returns the newest visible attempt for a DAG.
func (r *DAGRunRepository) LatestAttempt(
	ctx context.Context,
	name string,
	options DAGRunLatestAttemptOptions,
) (dagrun.Attempt, error) {
	query := DAGRunLatestAttemptQuery{Name: name}
	if r.latestStatusToday && !options.AllHistory {
		query.NotBefore = NewUTC(r.startOfDay())
	}
	attempt, err := r.store.LatestAttempt(ctx, query)
	if err != nil {
		return nil, err
	}
	if status, err := attempt.ReadStatus(ctx); err == nil && status.BackfillID != "" {
		if live, err := r.latestLiveStatus(ctx, DAGRunListOptions{ExactName: name, From: query.NotBefore}); err != nil {
			return nil, err
		} else if live != nil {
			if attempt, err = r.store.FindAttempt(ctx, live.DAGRun()); err != nil {
				return nil, err
			}
		}
	}
	return newEventingAttempt(attempt, nil, false), nil
}

// LatestStatuses returns the status of each DAG's newest run when that run
// was created at or after query.NotBefore and matches the query's filters.
// As for LatestAttempt, a DAG's newest run is its newest run that is not a
// backfill run, unless it has none.
func (r *DAGRunRepository) LatestStatuses(ctx context.Context, query DAGRunLatestStatusesQuery) ([]*ir.DAGRunStatus, error) {
	statuses, err := r.store.LatestStatuses(ctx, query)
	if err != nil {
		return nil, err
	}
	for i, status := range statuses {
		if status.BackfillID == "" {
			continue
		}
		live, err := r.latestLiveStatus(ctx, DAGRunListOptions{
			ExactName:       status.Name,
			From:            query.NotBefore,
			Labels:          query.Labels,
			WorkspaceFilter: query.WorkspaceFilter,
		})
		if err != nil {
			return nil, err
		}
		if live != nil {
			statuses[i] = live
		}
	}
	return statuses, nil
}

// latestLiveStatus returns the newest top-level run matching options that is
// not a backfill run, or nil when there is none. A backfill of old slots must
// not decide how a DAG's live state reads.
func (r *DAGRunRepository) latestLiveStatus(ctx context.Context, options DAGRunListOptions) (*ir.DAGRunStatus, error) {
	options.AllHistory = options.From.IsZero()
	options.ExcludeBackfill = true
	options.Limit = 1
	page, err := r.ListStatusesPage(ctx, options)
	if err != nil || len(page.Items) == 0 {
		return nil, err
	}
	return page.Items[0], nil
}

// ListStatuses returns statuses in canonical list order.
func (r *DAGRunRepository) ListStatuses(ctx context.Context, options DAGRunListOptions) ([]*ir.DAGRunStatus, error) {
	page, err := r.store.QueryStatuses(ctx, r.statusQuery(options))
	if err != nil {
		return nil, err
	}
	return page.Items, nil
}

// ListStatusesPage returns one forward-only page in canonical list order.
func (r *DAGRunRepository) ListStatusesPage(ctx context.Context, options DAGRunListOptions) (DAGRunStatusPage, error) {
	return r.store.QueryStatuses(ctx, r.statusQuery(options))
}

func (r *DAGRunRepository) statusQuery(options DAGRunListOptions) DAGRunStatusQuery {
	query := DAGRunStatusQuery{
		DAGRunID:        options.DAGRunID,
		Name:            options.Name,
		ExactName:       options.ExactName,
		From:            options.From,
		To:              options.To,
		Statuses:        options.Statuses,
		Limit:           options.Limit,
		Cursor:          options.Cursor,
		Labels:          options.Labels,
		WorkspaceFilter: options.WorkspaceFilter,
		FullStatus:      options.FullStatus,
		SkipStatusCache: options.SkipStatusCache,
		ExcludeDAGNames: options.ExcludeDAGNames,
		ExcludeBackfill: options.ExcludeBackfill,
		OnlyBackfill:    options.OnlyBackfill,
		BackfillID:      options.BackfillID,
	}
	if !options.AllHistory && query.From.IsZero() && query.To.IsZero() {
		query.From = NewUTC(r.startOfDay())
	}
	if options.Unbounded {
		query.Limit = 0
	} else if query.Limit <= 0 || query.Limit > 1000 {
		query.Limit = 1000
	}
	return query
}

func (r *DAGRunRepository) startOfDay() time.Time {
	now := r.now().In(r.location)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, r.location)
}

// CompareAndSwapLatestAttemptStatus atomically updates a matching latest attempt.
func (r *DAGRunRepository) CompareAndSwapLatestAttemptStatus(
	ctx context.Context,
	dagRun ir.DAGRunRef,
	expectedAttemptID string,
	expectedStatus ir.Status,
	mutate func(*ir.DAGRunStatus) error,
	options DAGRunCompareAndSwapOptions,
) (*ir.DAGRunStatus, bool, error) {
	if dagRun.ID == "" {
		return nil, false, dagrun.ErrDAGRunIDEmpty
	}
	root := options.RootDAGRun
	if root.Zero() {
		root = dagRun
	}
	isSubDAG := root.ID != "" && (root.ID != dagRun.ID || root.Name != dagRun.Name)
	if isSubDAG && root.Name == "" {
		return nil, false, fmt.Errorf("missing root dag-run name for sub dag-run %s", dagRun.ID)
	}
	if root.Name == "" {
		root.Name = dagRun.Name
	}
	if root.ID == "" {
		return nil, false, dagrun.ErrDAGRunIDEmpty
	}

	store, ephemeral := r.storeHolding(ctx, root)
	status, swapped, err := store.CompareAndSwapLatestAttemptStatus(ctx, DAGRunCompareAndSwapStatusRequest{
		DAGRun:             dagRun,
		RootDAGRun:         root,
		ExpectedAttemptID:  expectedAttemptID,
		ExpectedAttemptKey: options.ExpectedAttemptKey,
		RootCheckpoint:     options.RootCheckpoint,
		RootGuard:          options.RootGuard,
		ExpectedStatus:     expectedStatus,
		Mutate: func(status *ir.DAGRunStatus) error {
			wasPending := status.ResumeAdmission != nil && !status.ResumeAdmission.Admitted
			if err := mutate(status); err != nil {
				return err
			}
			ir.NormalizeDAGRunConditions(status)
			if r.onRetry != nil && !isSubDAG && !ephemeral && !status.Ephemeral {
				// A prepared restoration can still roll back. Acknowledge
				// the published queue item before reopening its backfill.
				if status.Status == ir.Queued && status.Resume && status.RestorationPending {
					if wasPending && status.ResumeAdmission != nil && status.ResumeAdmission.Admitted {
						return r.FollowRestoration(ctx, status)
					}
				} else if expectedStatus.IsTerminal() && status.Status.IsActive() {
					return r.onRetry(ctx, status)
				}
			}
			return nil
		},
	})
	if err != nil || !swapped {
		return status, swapped, err
	}
	if !ephemeral && !status.Ephemeral {
		r.emitStatusEventAfterSwap(ctx, root, dagRun, expectedStatus, status)
	}
	return status, true, nil
}

// FollowRestoration reopens a backfill only after a restored root is admitted.
func (r *DAGRunRepository) FollowRestoration(ctx context.Context, status *ir.DAGRunStatus) error {
	if r.onRetry == nil || status.BackfillID == "" || status.Ephemeral || !status.Parent.Zero() {
		return nil
	}
	return r.onRetry(ctx, status)
}

// FindAttempt finds the latest visible attempt for a DAG run.
func (r *DAGRunRepository) FindAttempt(ctx context.Context, ref ir.DAGRunRef) (dagrun.Attempt, error) {
	if ref.ID == "" {
		return nil, dagrun.ErrDAGRunIDEmpty
	}
	if r.ephemeral != nil {
		attempt, err := r.ephemeral.FindAttempt(ctx, ref)
		if err == nil {
			return newEventingAttempt(attempt, nil, true), nil
		}
		if errors.Is(err, dagrun.ErrNoStatusData) {
			return nil, err
		}
	}
	attempt, err := r.store.FindAttempt(ctx, ref)
	if err != nil {
		return nil, err
	}
	return newEventingAttempt(attempt, nil, false), nil
}

// ListAttempts returns the visible attempts of a root DAG run, newest first
// in the order the store created them, including attempts that hold no
// status yet.
func (r *DAGRunRepository) ListAttempts(ctx context.Context, ref ir.DAGRunRef) ([]dagrun.Attempt, error) {
	if ref.ID == "" {
		return nil, dagrun.ErrDAGRunIDEmpty
	}
	store, ephemeral := r.storeHolding(ctx, ref)
	attempts, err := store.ListAttempts(ctx, ref)
	if err != nil {
		return nil, err
	}
	for i, attempt := range attempts {
		attempts[i] = newEventingAttempt(attempt, nil, ephemeral)
	}
	return attempts, nil
}

// FindSubAttempt finds the latest visible attempt for a child DAG run.
func (r *DAGRunRepository) FindSubAttempt(ctx context.Context, root ir.DAGRunRef, childRunID string) (dagrun.Attempt, error) {
	if root.ID == "" {
		return nil, dagrun.ErrDAGRunIDEmpty
	}
	if r.ephemeral != nil {
		attempt, err := r.ephemeral.FindSubAttempt(ctx, root, childRunID)
		if err == nil {
			return newEventingAttempt(attempt, nil, true), nil
		}
		if errors.Is(err, dagrun.ErrNoStatusData) {
			return nil, err
		}
	}
	attempt, err := r.store.FindSubAttempt(ctx, root, childRunID)
	if err != nil {
		return nil, err
	}
	return newEventingAttempt(attempt, nil, false), nil
}

// RemoveOldDAGRuns removes final DAG runs outside the configured retention policy.
func (r *DAGRunRepository) RemoveOldDAGRuns(
	ctx context.Context,
	name string,
	retentionDays int,
	options DAGRunRetentionOptions,
) ([]string, error) {
	request := DAGRunRetentionRequest{Name: name, DryRun: options.DryRun}
	if options.RetentionRuns != nil {
		if *options.RetentionRuns <= 0 {
			logger.Warn(ctx, "Non-positive retentionRuns, no DAG runs will be removed",
				slog.Int("retention-runs", *options.RetentionRuns))
			return nil, nil
		}
		request.KeepRuns = *options.RetentionRuns
		return r.removeOldDAGRuns(ctx, request, options.DropSlots)
	}
	if options.OlderThan != nil {
		request.OlderThan = NewUTC(*options.OlderThan)
		return r.removeOldDAGRuns(ctx, request, options.DropSlots)
	}
	if retentionDays < 0 {
		logger.Warn(ctx, "Negative retentionDays, no DAG runs will be removed",
			slog.Int("retention-days", retentionDays))
		return nil, nil
	}
	request.OlderThan = NewUTC(r.now().AddDate(0, 0, -retentionDays))
	return r.removeOldDAGRuns(ctx, request, options.DropSlots)
}

// HistRetentionDays returns how many days the finished runs of dag are kept:
// its own days, or the server's when those are longer.
func (r *DAGRunRepository) HistRetentionDays(dag *ir.DAG) int {
	return max(dag.HistRetentionDays, r.retentionDays)
}

// SweepExpiredDAGRuns removes the finished runs past retention in every run
// history, whether or not its DAG is among definitions. A history without a
// definition keeps what its newest run recorded. It does nothing while the
// server has no retention.
func (r *DAGRunRepository) SweepExpiredDAGRuns(ctx context.Context, definitions []*ir.DAG) (DAGRunSweepResult, error) {
	if r.retentionDays <= 0 {
		return DAGRunSweepResult{}, nil
	}
	defined := make(map[string]DAGRunRetention, len(definitions))
	for _, dag := range definitions {
		if dag == nil || dag.Name == "" {
			continue
		}
		retention := NewDAGRunRetention(dag, r.retentionDays)
		if known, ok := defined[dag.Name]; ok {
			retention = retention.Merge(known)
		}
		defined[dag.Name] = retention
	}
	return r.store.SweepExpiredDAGRuns(ctx, DAGRunSweepRequest{
		Now:         NewUTC(r.now()),
		ServerDays:  r.retentionDays,
		Definitions: defined,
		Hooks:       r.removalHooks(false),
	})
}

// removalHooks returns what a removal by age does for each run: before the
// run is removed, its agent sessions are queued for cleanup and its slot is
// recorded; after, its work directory is removed.
func (r *DAGRunRepository) removalHooks(dropSlots bool) DAGRunRemovalHooks {
	return DAGRunRemovalHooks{
		Prepare: func(ctx context.Context, removal DAGRunRemoval) error {
			if r.removalEnqueuer != nil {
				if err := r.removalEnqueuer.EnqueueDAGRunRemoval(ctx, removal.DAGRun, removalAgentSessions(removal)); err != nil {
					return fmt.Errorf("enqueue agent session cleanup for dag-run %s: %w", removal.DAGRun.ID, err)
				}
			}
			return r.recordSlotRemovalOf(ctx, removal.Status, dropSlots, true)
		},
		Removed: func(ctx context.Context, removal DAGRunRemoval) error {
			workDirRef, err := normalizeWorkDirRef(dagrun.WorkDirRef{DAGRun: removal.DAGRun})
			if err != nil {
				return err
			}
			if err := r.workDirs.Remove(ctx, workDirRef); err != nil {
				return fmt.Errorf("remove work directory for dag-run %s: %w", removal.DAGRun.ID, err)
			}
			return nil
		},
	}
}

// removalAgentSessions returns the agent sessions of a run and its sub-runs.
func removalAgentSessions(removal DAGRunRemoval) []ir.AgentSessionResource {
	resources := ir.MergeAgentSessionResources(removal.Status.AgentSessions, removal.Status.Nodes)
	for _, sub := range removal.SubStatuses {
		resources = ir.MergeAgentSessionResources(resources, sub.Nodes)
		resources = append(resources, sub.AgentSessions...)
		resources = ir.MergeAgentSessionResources(resources, nil)
	}
	return resources
}

// removeExpiredDAGRuns removes the runs of the request's DAG that are past
// its time, and returns their IDs.
func (r *DAGRunRepository) removeExpiredDAGRuns(ctx context.Context, request DAGRunRetentionRequest, dropSlots bool) ([]string, error) {
	var (
		ids   []string
		hooks DAGRunRemovalHooks
	)
	if !request.DryRun {
		hooks = r.removalHooks(dropSlots)
	}
	removed := hooks.Removed
	hooks.Removed = func(ctx context.Context, removal DAGRunRemoval) error {
		ids = append(ids, removal.DAGRun.ID)
		if removed == nil {
			return nil
		}
		return removed(ctx, removal)
	}
	_, err := r.store.RemoveExpiredDAGRuns(ctx, DAGRunExpiryRequest{
		Name:      request.Name,
		OlderThan: request.OlderThan,
		DryRun:    request.DryRun,
		Hooks:     hooks,
	})
	return ids, err
}

func (r *DAGRunRepository) removeOldDAGRuns(ctx context.Context, request DAGRunRetentionRequest, dropSlots bool) ([]string, error) {
	if request.KeepRuns <= 0 {
		return r.removeExpiredDAGRuns(ctx, request, dropSlots)
	}
	// Each run is removed on its own when something must be done for it
	// first: its agent sessions queued for cleanup, or its slot recorded.
	if !request.DryRun && (r.removalEnqueuer != nil || r.slotIndex != nil) {
		preview := request
		preview.DryRun = true
		refs, err := r.store.RemoveOldDAGRuns(ctx, preview)
		if err != nil {
			return nil, err
		}
		if r.removalEnqueuer != nil {
			if err := r.enqueueDAGRunRemovals(ctx, refs); err != nil {
				return nil, err
			}
		}
		removed := make([]ir.DAGRunRef, 0, len(refs))
		var removeErrs []error
		for _, ref := range refs {
			if err := r.recordSlotRemoval(ctx, ref, dropSlots, true); err != nil {
				removeErrs = append(removeErrs, err)
				continue
			}
			err := r.store.RemoveDAGRun(ctx, DAGRunRemoveRequest{DAGRun: ref, RejectActive: true})
			if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrDAGRunActive) {
				continue
			}
			if err != nil {
				removeErrs = append(removeErrs, err)
				continue
			}
			removed = append(removed, ref)
		}
		return r.finishDAGRunRemovals(ctx, removed, errors.Join(removeErrs...))
	}
	refs, err := r.store.RemoveOldDAGRuns(ctx, request)
	if request.DryRun {
		return dagRunRefIDs(refs), err
	}
	return r.finishDAGRunRemovals(ctx, refs, err)
}

func (r *DAGRunRepository) finishDAGRunRemovals(ctx context.Context, refs []ir.DAGRunRef, err error) ([]string, error) {
	for _, ref := range refs {
		workDirRef, normalizeErr := normalizeWorkDirRef(dagrun.WorkDirRef{DAGRun: ref})
		if normalizeErr != nil {
			err = errors.Join(err, normalizeErr)
			continue
		}
		if removeErr := r.workDirs.Remove(ctx, workDirRef); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("remove work directory for dag-run %s: %w", ref.ID, removeErr))
		}
	}
	return dagRunRefIDs(refs), err
}

func dagRunRefIDs(refs []ir.DAGRunRef) []string {
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		ids = append(ids, ref.ID)
	}
	return ids
}

// RemoveDAGRun removes a DAG run and all of its attempts.
func (r *DAGRunRepository) RemoveDAGRun(ctx context.Context, ref ir.DAGRunRef, options DAGRunRemoveOptions) error {
	if ref.ID == "" {
		return dagrun.ErrDAGRunIDEmpty
	}
	if r.removalEnqueuer != nil {
		if err := r.enqueueDAGRunRemovals(ctx, []ir.DAGRunRef{ref}); err != nil {
			return err
		}
	}
	store, _ := r.storeHolding(ctx, ref)
	// Every caller deletes the run outright, so it stops counting for its
	// slot: an operator's delete, a rollback, or a dequeue before it ran.
	if err := r.recordSlotRemoval(ctx, ref, true, options.RejectActive); err != nil {
		return err
	}
	err := store.RemoveDAGRun(ctx, DAGRunRemoveRequest{
		DAGRun:            ref,
		RejectActive:      options.RejectActive,
		ExpectedAttemptID: options.ExpectedAttemptID,
	})
	if err != nil && !errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return err
	}
	workDirRef, normalizeErr := normalizeWorkDirRef(dagrun.WorkDirRef{DAGRun: ref})
	if normalizeErr != nil {
		return errors.Join(err, normalizeErr)
	}
	removeErr := r.workDirs.Remove(ctx, workDirRef)
	if removeErr != nil {
		removeErr = fmt.Errorf("remove work directory for dag-run %s: %w", ref.ID, removeErr)
	}
	return errors.Join(err, removeErr)
}

// PruneArtifacts removes artifact directories and index records that no
// surviving DAG run points to.
func (r *DAGRunRepository) PruneArtifacts(ctx context.Context, request ArtifactPruneRequest) (*ArtifactPruneResult, error) {
	if r.ephemeral != nil {
		// Ephemeral runs write to the same artifact root as the history.
		request.SharedStores = append(slices.Clip(request.SharedStores), r.ephemeral)
	}
	return r.store.PruneArtifacts(ctx, request)
}

func (r *DAGRunRepository) enqueueDAGRunRemovals(ctx context.Context, refs []ir.DAGRunRef) error {
	for _, ref := range refs {
		resources, err := r.agentSessionResources(ctx, ref)
		if err != nil {
			if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
				continue
			}
			return fmt.Errorf("collect agent sessions for dag-run %s: %w", ref.ID, err)
		}
		if err := r.removalEnqueuer.EnqueueDAGRunRemoval(ctx, ref, resources); err != nil {
			return fmt.Errorf("enqueue agent session cleanup for dag-run %s: %w", ref.ID, err)
		}
	}
	return nil
}

func (r *DAGRunRepository) agentSessionResources(ctx context.Context, root ir.DAGRunRef) ([]ir.AgentSessionResource, error) {
	attempt, err := r.FindAttempt(ctx, root)
	if err != nil {
		return nil, err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, err
	}
	resources := ir.MergeAgentSessionResources(status.AgentSessions, status.Nodes)
	seen := map[string]bool{root.ID: true}
	queue := childDAGRunIDs(status.Nodes)
	for len(queue) > 0 {
		childID := queue[0]
		queue = queue[1:]
		if childID == "" || seen[childID] {
			continue
		}
		seen[childID] = true
		childAttempt, err := r.FindSubAttempt(ctx, root, childID)
		if err != nil {
			if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
				continue
			}
			return nil, err
		}
		childStatus, err := childAttempt.ReadStatus(ctx)
		if err != nil {
			if errors.Is(err, dagrun.ErrNoStatusData) {
				continue
			}
			return nil, err
		}
		resources = ir.MergeAgentSessionResources(resources, childStatus.Nodes)
		resources = append(resources, childStatus.AgentSessions...)
		resources = ir.MergeAgentSessionResources(resources, nil)
		queue = append(queue, childDAGRunIDs(childStatus.Nodes)...)
	}
	return resources, nil
}

func childDAGRunIDs(nodes []*ir.Node) []string {
	var ids []string
	for _, node := range nodes {
		if node == nil {
			continue
		}
		for _, child := range node.SubRuns {
			ids = append(ids, child.DAGRunID)
		}
		for _, child := range node.SubRunsRepeated {
			ids = append(ids, child.DAGRunID)
		}
	}
	return ids
}

// OpenLog reads a regular log file up to its size when opened.
// The caller must close the reader. Missing files return an fs.ErrNotExist error.
func (r *DAGRunRepository) OpenLog(ctx context.Context, path string) (io.ReadCloser, error) {
	return r.store.OpenLog(ctx, path)
}
