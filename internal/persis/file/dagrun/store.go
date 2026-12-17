// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/runpath"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

var _ persis.DAGRunStore = (*Store)(nil)

const defaultRetryCandidateCacheLimit = 2000

// latestAttemptLookback is how many of the newest runs are searched for the
// latest attempt when the latest-attempt pointer is unusable.
const latestAttemptLookback = 10

// Store manages DAG run status files on the local filesystem.
type Store struct {
	baseDir         string
	artifactDir     string
	paths           runpath.Mapper
	cache           *fileutil.Cache[*ir.DAGRunStatus]
	retryCandidates retryCandidateCache
	listTuning      statusListTuning
}

// StoreOption configures filesystem DAG-run storage.
type StoreOption func(*options)

type options struct {
	fileCache                *fileutil.Cache[*ir.DAGRunStatus]
	artifactDir              string
	paths                    runpath.Mapper
	retryCandidateCacheLimit int
}

// WithHistoryFileCache sets the file cache for Store.
func WithHistoryFileCache(cache *fileutil.Cache[*ir.DAGRunStatus]) StoreOption {
	return func(o *options) {
		o.fileCache = cache
	}
}

// WithArtifactDir sets the trusted root for artifact cleanup operations.
func WithArtifactDir(dir string) StoreOption {
	return func(o *options) {
		o.artifactDir = dir
	}
}

// WithRunPaths sets how run records store the paths of their logs, step
// output, and artifact directories.
func WithRunPaths(paths runpath.Mapper) StoreOption {
	return func(o *options) {
		o.paths = paths
	}
}

// WithRetryCandidateCacheLimit limits retained retry candidate summaries.
func WithRetryCandidateCacheLimit(limit int) StoreOption {
	return func(o *options) {
		o.retryCandidateCacheLimit = limit
	}
}

func newOptions(baseDir string, opts []StoreOption) options {
	cfg := options{
		artifactDir:              filepath.Join(filepath.Dir(filepath.Clean(baseDir)), "artifacts"),
		retryCandidateCacheLimit: defaultRetryCandidateCacheLimit,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// NewStore creates filesystem DAG-run storage.
func NewStore(baseDir string, opts ...StoreOption) *Store {
	cfg := newOptions(baseDir, opts)
	return &Store{
		baseDir:         baseDir,
		artifactDir:     cfg.artifactDir,
		paths:           cfg.paths,
		cache:           cfg.fileCache,
		retryCandidates: retryCandidateCache{limit: cfg.retryCandidateCacheLimit},
		listTuning:      defaultStatusListTuning,
	}
}

// dataRoot opens a DAG's run tree with the configured artifact root attached,
// which every caller needs so that artifact paths resolve against the root the
// deployment configured rather than one inferred from the run directory.
func (store *Store) dataRoot(dagName string) DataRoot {
	root := NewDataRootWithArtifactDir(store.baseDir, dagName, store.artifactDir)
	root.paths = store.paths
	return root
}

// dagRun opens the run in dir with the store's record paths attached. Only
// writes need the artifact root, so it is left out for runs that are read.
func (store *Store) dagRun(dir string) (*DAGRun, error) {
	return newDAGRun(dir, "", store.paths)
}

// runHistoryDirName is the directory of the run history of a DAG, beside the
// dag-runs directory that the retention prunes.
const runHistoryDirName = "run-history"

// RunHistoryDir returns the directory of the run history of a DAG
// (specs/100-service-run-history.md).
func (store *Store) RunHistoryDir(dagName string) string {
	// The directory of the runs: a second directory for the DAG would hide the
	// runs that an earlier version kept under a legacy name.
	return filepath.Join(store.baseDir, existingDAGDirName(store.baseDir, dagName), runHistoryDirName)
}

// queryCache returns the status cache that a query reads through, or nil
// when the query keeps its statuses out of it.
func (store *Store) queryCache(opts persis.DAGRunStatusQuery) *fileutil.Cache[*ir.DAGRunStatus] {
	if opts.SkipStatusCache {
		return nil
	}
	return store.cache
}

// resolveStatus resolves and filters a DAGRunStatus for a single dagRun.
// Uses the index summary for fast filtering when available, falling back to
// reading status.jsonl through cache, or around any cache when it is nil.
func (store *Store) resolveStatus(
	ctx context.Context,
	dagRun *DAGRun,
	cache *fileutil.Cache[*ir.DAGRunStatus],
	labelFilters []ir.LabelFilter,
	workspaceFilter *workspace.WorkspaceFilter,
	statusesFilter map[ir.Status]struct{},
	hasStatusFilter bool,
) *ir.DAGRunStatus {
	// Fast path: use pre-loaded summary for filtering.
	if dagRun.summary != nil {
		if hasStatusFilter {
			if _, ok := statusesFilter[dagRun.summary.Status]; !ok {
				return nil
			}
		}
		if len(labelFilters) > 0 {
			summaryLabels := ir.NewLabels(dagRun.summary.Labels)
			if !summaryLabels.MatchesFilters(labelFilters) {
				return nil
			}
		}
		if !workspaceFilter.MatchesLabels(ir.NewLabels(dagRun.summary.Labels)) {
			return nil
		}

		// Passed filters — construct status directly from index.
		s := dagRun.summary
		return &ir.DAGRunStatus{
			Parent:               ir.NewDAGRunRef(s.ParentName, s.ParentID),
			Name:                 s.Name,
			DAGRunID:             s.DagRunID,
			AttemptID:            s.AttemptID,
			Status:               s.Status,
			Labels:               s.Labels,
			StartedAt:            formatUnixToRFC3339(s.StartedAtUnix),
			FinishedAt:           formatUnixToRFC3339(s.FinishedAtUnix),
			WorkerID:             s.WorkerID,
			LeaseAt:              s.LeaseAt,
			Params:               s.Params,
			QueuedAt:             s.QueuedAt,
			ScheduleTime:         s.ScheduleTime,
			TriggerType:          s.TriggerType,
			TriggerActor:         s.TriggerActor,
			CreatedAt:            s.CreatedAt,
			AutoRetryCount:       s.AutoRetryCount,
			AutoRetryLimit:       s.AutoRetryLimit,
			AutoRetryInterval:    s.AutoRetryInterval,
			AutoRetryBackoff:     s.AutoRetryBackoff,
			AutoRetryMaxInterval: s.AutoRetryMaxInterval,
			ProcGroup:            s.ProcGroup,
			DefinitionID:         s.DefinitionID,
			ArchiveDir:           store.paths.ResolveArtifact(s.ArchiveDir),
			BackfillID:           s.BackfillID,
			RetryDisabled:        s.RetryDisabled,
			Dates:                s.Dates,
		}
	}

	// Standard path: discover latest attempt and read status.
	run, err := dagRun.LatestAttempt(ctx, cache)
	if err != nil {
		if !errors.Is(err, dagrun.ErrNoStatusData) {
			logger.Error(ctx, "Failed to get latest run", tag.Error(err))
		}
		return nil
	}

	status, err := run.ReadStatus(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to read status", tag.Error(err))
		return nil
	}

	if len(labelFilters) > 0 {
		statusLabels := ir.NewLabels(status.Labels)
		if !statusLabels.MatchesFilters(labelFilters) {
			return nil
		}
	}
	if !workspaceFilter.MatchesLabels(ir.NewLabels(status.Labels)) {
		return nil
	}

	if hasStatusFilter {
		if _, ok := statusesFilter[status.Status]; !ok {
			return nil
		}
	}

	return status
}

func (store *Store) CompareAndSwapLatestAttemptStatus(
	ctx context.Context,
	req persis.DAGRunCompareAndSwapStatusRequest,
) (*ir.DAGRunStatus, bool, error) {
	dagRun := req.DAGRun
	rootRef := req.RootDAGRun
	isSubDAG := rootRef.ID != dagRun.ID || rootRef.Name != dagRun.Name

	root := store.dataRoot(rootRef.Name)
	lockCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if err := root.Lock(lockCtx); err != nil {
		return nil, false, fmt.Errorf("failed to acquire lock for dag-run %s: %w", dagRun.ID, err)
	}
	defer func() {
		if err := root.Unlock(); err != nil {
			logger.Error(ctx, "Failed to unlock dag-run", tag.RunID(dagRun.ID), tag.Error(err))
		}
	}()

	run, err := root.FindByDAGRunID(ctx, rootRef.ID)
	if err != nil {
		return nil, false, err
	}
	if isSubDAG {
		run, err = run.FindSubDAGRun(ctx, dagRun.ID)
		if err != nil {
			return nil, false, err
		}
	}

	var attempt *Attempt
	if req.CheckRetryReservation {
		attempt, _, err = store.latestRetryReservation(ctx, run)
		if err == nil && !attempt.Exists() {
			return nil, false, dagrun.ErrRetrySourceChanged
		}
	} else {
		attempt, err = run.LatestAttempt(ctx, store.cache)
	}
	if err != nil {
		return nil, false, err
	}

	// Mutate changes the status in place, so it must not be the one shared
	// through the cache with other readers.
	snapshot, err := attempt.readStatusUncached(ctx)
	if err != nil {
		return nil, false, err
	}
	status := snapshot.Status
	if req.ExpectedAttemptID != "" && status.AttemptID != req.ExpectedAttemptID {
		return status, false, nil
	}
	if req.ExpectedAttemptKey != "" && status.AttemptKey != req.ExpectedAttemptKey {
		return status, false, nil
	}
	if status.DAGRunID != "" && status.DAGRunID != dagRun.ID {
		return status, false, nil
	}
	if status.Status != req.ExpectedStatus {
		return status, false, nil
	}

	// Keep the encoded status from before Mutate, so a Mutate that changes
	// nothing can be told apart from one that does.
	unchanged, err := json.Marshal(status)
	if err != nil {
		return nil, false, fmt.Errorf("encode status: %w", err)
	}
	if err := req.Mutate(status); err != nil {
		return nil, false, err
	}
	mutated, err := json.Marshal(status)
	if err != nil {
		return nil, false, fmt.Errorf("encode status: %w", err)
	}
	// Mutate may wait on side effects, such as a queue publication, past
	// the lock's stale threshold. Both a write and an AfterWrite callback
	// require ownership, even when the status itself needs no rewrite.
	same := bytes.Equal(unchanged, mutated)
	if !same || req.AfterWrite != nil {
		if err := root.Heartbeat(ctx); err != nil {
			return nil, false, fmt.Errorf("lock for dag-run %s was lost before committing the swap: %w", dagRun.ID, err)
		}
	}
	if same {
		if req.AfterWrite != nil {
			req.AfterWrite(status)
		}
		return status, true, nil
	}

	if err := attempt.Open(ctx); err != nil {
		return nil, false, fmt.Errorf("open attempt: %w", err)
	}
	compact := false
	defer func() { _ = attempt.close(ctx, compact) }()

	if err := attempt.Write(ctx, *status); err != nil {
		return nil, false, err
	}
	// Each swap owns a fresh writer. Keep progress append-only until the
	// size limit or a checkpoint. Like compactIfLargeLocked, allow two
	// appends after compaction so an oversized record doesn't force a
	// rewrite on every report. The previous read already counted the base.
	compact = status.Status.IsTerminal() || (status.Status.IsWaiting() && !req.ExpectedStatus.IsWaiting()) ||
		(!snapshot.OnlyRecord && attempt.writer.end > attempt.maxSize)
	if req.AfterWrite != nil {
		if err := root.Heartbeat(ctx); err != nil {
			compact = false
			return status, true, fmt.Errorf("lock for dag-run %s was lost after writing the swap: %w", dagRun.ID, err)
		}
		req.AfterWrite(status)
	}
	return status, true, nil
}

func formatUnixToRFC3339(unix int64) string {
	if unix == 0 {
		return ""
	}
	return time.Unix(unix, 0).UTC().Format(time.RFC3339)
}

// CreateAttempt creates an attempt within a root or child DAG run.
func (store *Store) CreateAttempt(ctx context.Context, req persis.DAGRunCreateAttemptRequest) (dagrun.Attempt, error) {
	if !req.RootDAGRun.Zero() {
		return store.newChildAttempt(ctx, req)
	}

	dataRoot := store.dataRoot(req.DAG.Name)
	ts := persis.NewUTC(req.Timestamp)

	lockCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if err := dataRoot.Lock(lockCtx); err != nil {
		return nil, fmt.Errorf("failed to acquire lock for dag-run %s: %w", req.DAGRunID, err)
	}
	defer func() {
		if err := dataRoot.Unlock(); err != nil {
			logger.Error(ctx, "Failed to unlock dag-run", tag.RunID(req.DAGRunID), tag.Error(err))
		}
	}()

	var run *DAGRun
	if req.Retry {
		r, err := dataRoot.FindByDAGRunID(ctx, req.DAGRunID)
		if err != nil {
			return nil, fmt.Errorf("failed to find execution: %w", err)
		}
		run = r
	} else {
		// Check if the dag-run already exists. A failed lookup must not count as
		// "no such run", or a scheduler could start a slot twice.
		existingRun, err := dataRoot.FindByDAGRunID(ctx, req.DAGRunID)
		if err != nil && !errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
			return nil, fmt.Errorf("failed to check for an existing dag-run: %w", err)
		}
		if existingRun != nil {
			// Error if the dag-run already exists
			return nil, fmt.Errorf("%w: %s", dagrun.ErrDAGRunAlreadyExists, req.DAGRunID)
		}
		r, err := dataRoot.CreateDAGRun(ts, req.DAGRunID)
		if err != nil {
			return nil, fmt.Errorf("failed to create run: %w", err)
		}
		run = r
	}

	if err := run.ensureAttemptIDFree(req); err != nil {
		return nil, err
	}
	var reservation *retryReservation
	if source := req.RetrySource; source != nil {
		latest, createdAt, err := store.latestRetryReservation(ctx, run)
		if err != nil {
			return nil, err
		}
		if latest.ID() != source.AttemptID {
			return nil, dagrun.ErrRetrySourceChanged
		}
		current, err := latest.ReadStatusUncached(ctx)
		if err != nil {
			return nil, err
		}
		if current == nil || !current.SameRetrySource(*source) {
			return nil, dagrun.ErrRetrySourceChanged
		}
		reservation = &retryReservation{root: &dataRoot, run: run, source: latest, snapshot: current, onRetry: req.OnReservedRetry}
		// Directory order is only precise to a millisecond. Reserve a strictly
		// newer name even when the caller's clock ties or lags the source.
		if ts.UnixMilli() <= createdAt.UnixMilli() {
			ts = persis.NewUTC(createdAt.Add(time.Millisecond))
		}
	}
	attempt, err := run.CreateAttempt(ctx, ts, store.cache, req.AttemptID)
	if err != nil {
		return nil, fmt.Errorf("failed to create attempt: %w", err)
	}
	attempt.SetDAG(req.DAG)
	attempt.reservation = reservation

	return attempt, nil
}

// A retry is not visible until its first complete status line. After an empty
// reservation expires another retry may reserve a newer directory or queue
// the source in place. A takeover revokes the staged file before it can admit
// a competitor, even if publication stalls after the last heartbeat.
type retryReservation struct {
	root     *DataRoot
	run      *DAGRun
	source   *Attempt
	snapshot *ir.DAGRunStatus
	onRetry  func(context.Context, *ir.DAGRunStatus) error
}

const stagedRetryStatus = ".retry-status.pending"

func (r *retryReservation) publish(ctx context.Context, attempt *Attempt, status ir.DAGRunStatus) error {
	lockCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := r.root.Lock(lockCtx); err != nil {
		return fmt.Errorf("lock retry reservation: %w", err)
	}
	defer func() {
		if err := r.root.Unlock(); err != nil {
			logger.Error(ctx, "Failed to unlock retry reservation", tag.RunID(r.run.dagRunID), tag.Error(err))
		}
	}()

	latest, err := r.run.latestAttempt(ctx, nil, false)
	if err != nil {
		return err
	}
	// An abandoned reservation's ID can be reused in another directory.
	if latest.file != attempt.file {
		return dagrun.ErrRetrySourceChanged
	}
	current, err := r.source.ReadStatusUncached(ctx)
	if err != nil {
		return err
	}
	if !current.SameRetrySource(*r.snapshot) {
		return dagrun.ErrRetrySourceChanged
	}

	// Close the empty destination for Windows replacement. The next append
	// opens the published file, not the inode of the empty reservation.
	if err := attempt.writer.close(); err != nil {
		return err
	}
	path := filepath.Join(attempt.Dir(), stagedRetryStatus)
	staged := NewWriter(path)
	if err := staged.Open(); err != nil {
		return err
	}
	defer func() { _ = os.Remove(path) }()
	if err := staged.Write(ctx, status); err != nil {
		_ = staged.close()
		return err
	}
	if err := staged.close(); err != nil {
		return err
	}
	if err := r.root.Heartbeat(ctx); err != nil {
		return fmt.Errorf("lost retry reservation lock: %w", err)
	}
	if r.onRetry != nil {
		if err := r.onRetry(ctx, &status); err != nil {
			return err
		}
		r.onRetry = nil
		if err := r.root.Heartbeat(ctx); err != nil {
			return fmt.Errorf("lost retry reservation lock: %w", err)
		}
	}
	if err := fileutil.ReplaceFile(path, attempt.file); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return dagrun.ErrRetrySourceChanged
		}
		return fmt.Errorf("publish retry status: %w", err)
	}
	return nil
}

// latestRetryReservation must be called with the run's data-root lock held.
// A live reservation owns admission before it publishes its first status.
func (store *Store) latestRetryReservation(ctx context.Context, run *DAGRun) (*Attempt, time.Time, error) {
	latest, err := run.latestAttempt(ctx, store.cache, false)
	if err != nil {
		return nil, time.Time{}, err
	}
	createdAt, err := attemptTimestampFromDir(filepath.Base(latest.Dir()))
	if err != nil {
		return nil, time.Time{}, err
	}
	if time.Since(createdAt) >= LockStaleThreshold && !latest.Exists() {
		// Remove and rename race on the same directory entry. If rename won,
		// the fresh lookup sees the committed retry, not its old source.
		if err := os.Remove(filepath.Join(latest.Dir(), stagedRetryStatus)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, time.Time{}, fmt.Errorf("revoke expired retry reservation: %w", err)
		}
		latest, err = run.LatestAttempt(ctx, store.cache)
	}
	return latest, createdAt, err
}

func (store *Store) newChildAttempt(ctx context.Context, req persis.DAGRunCreateAttemptRequest) (dagrun.Attempt, error) {
	dataRoot := store.dataRoot(req.RootDAGRun.Name)
	lockCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := dataRoot.Lock(lockCtx); err != nil {
		return nil, fmt.Errorf("failed to acquire lock for sub dag-run %s: %w", req.DAGRunID, err)
	}
	defer func() {
		if err := dataRoot.Unlock(); err != nil {
			logger.Error(ctx, "Failed to unlock sub dag-run", tag.RunID(req.DAGRunID), tag.Error(err))
		}
	}()

	root, err := dataRoot.FindByDAGRunID(ctx, req.RootDAGRun.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to find root execution: %w", err)
	}

	ts := persis.NewUTC(req.Timestamp)

	var run *DAGRun
	if req.Retry {
		r, err := root.FindSubDAGRun(ctx, req.DAGRunID)
		if err != nil {
			return nil, fmt.Errorf("failed to find sub dag-run attempt: %w", err)
		}
		run = r
	} else {
		r, err := root.CreateSubDAGRun(ctx, req.DAGRunID)
		if err != nil {
			return nil, fmt.Errorf("failed to create sub dag-run: %w", err)
		}
		run = r
	}

	if err := run.ensureAttemptIDFree(req); err != nil {
		return nil, err
	}
	attempt, err := run.CreateAttempt(ctx, ts, store.cache, req.AttemptID)
	if err != nil {
		logger.Error(ctx, "Failed to create sub dag-run attempt", tag.Error(err))
		return nil, err
	}
	attempt.SetDAG(req.DAG)

	return attempt, nil
}

// RecentStatuses returns the newest readable status for recent DAG runs.
func (store *Store) RecentStatuses(ctx context.Context, dagName string, itemLimit int) ([]ir.DAGRunStatus, error) {
	root := store.dataRoot(dagName)
	items, err := root.listRecentDAGRuns(ctx, itemLimit)
	if err != nil {
		return nil, err
	}

	statuses := make([]ir.DAGRunStatus, 0, len(items))
	for _, item := range items {
		attempt, err := item.LatestAttempt(ctx, store.cache)
		if err != nil {
			logger.Error(ctx, "Failed to get latest attempt", tag.Error(err))
			continue
		}
		status, err := attempt.ReadStatus(ctx)
		if err != nil {
			logger.Error(ctx, "Failed to read recent DAG-run status", tag.Error(err))
			continue
		}
		statuses = append(statuses, *status)
	}

	return statuses, nil
}

// LatestAttempt returns the newest visible attempt matching the query.
func (store *Store) LatestAttempt(ctx context.Context, query persis.DAGRunLatestAttemptQuery) (dagrun.Attempt, error) {
	root := store.dataRoot(query.Name)

	if !query.NotBefore.IsZero() {
		if attempt, err := root.latestAttemptFromPointer(ctx, store.cache, query.NotBefore); err == nil {
			return attempt, nil
		}

		attempt, err := store.latestAttemptAfter(ctx, root, query.NotBefore)
		if err != nil {
			return nil, err
		}
		return attempt, nil
	}

	if attempt, err := root.latestAttemptFromPointer(ctx, store.cache, persis.TimeInUTC{}); err == nil {
		return attempt, nil
	}

	runs, err := root.Latest(ctx, latestAttemptLookback)
	if err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return nil, dagrun.ErrDAGRunIDNotFound
	}
	// A run without a visible attempt, such as one whose creation was cut
	// short, does not hide the runs before it.
	for _, run := range runs {
		attempt, err := run.LatestAttempt(ctx, store.cache)
		if errors.Is(err, dagrun.ErrNoStatusData) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if markerErr := updateLatestAttemptPointer(ctx, attempt.file); markerErr != nil {
			logger.Debug(ctx, "Failed to refresh DAG-run latest attempt pointer", tag.Error(markerErr))
		}
		return attempt, nil
	}
	return nil, dagrun.ErrNoStatusData
}

// latestAttemptAfter lists root for its newest run created at or after cutoff
// and points the latest-attempt pointer at that run's newest attempt.
func (store *Store) latestAttemptAfter(ctx context.Context, root DataRoot, cutoff persis.TimeInUTC) (*Attempt, error) {
	exec, err := root.LatestAfter(ctx, cutoff)
	if err != nil {
		return nil, fmt.Errorf("failed to get latest after: %w", err)
	}

	attempt, err := exec.LatestAttempt(ctx, store.cache)
	if err != nil {
		return nil, err
	}
	if markerErr := updateLatestAttemptPointer(ctx, attempt.file); markerErr != nil {
		logger.Debug(ctx, "Failed to refresh DAG-run latest attempt pointer", tag.Error(markerErr))
	}
	return attempt, nil
}

// FindAttempt finds the latest attempt by DAG-run ID.
func (store *Store) FindAttempt(ctx context.Context, ref ir.DAGRunRef) (dagrun.Attempt, error) {
	root := store.dataRoot(ref.Name)
	run, err := root.FindByDAGRunID(ctx, ref.ID)
	if err != nil {
		return nil, err
	}

	return run.LatestAttempt(ctx, store.cache)
}

// ListAttempts returns the visible attempts of a DAG run, newest first,
// including attempts that hold no status yet.
func (store *Store) ListAttempts(ctx context.Context, ref ir.DAGRunRef) ([]dagrun.Attempt, error) {
	root := store.dataRoot(ref.Name)
	run, err := root.FindByDAGRunID(ctx, ref.ID)
	if err != nil {
		return nil, err
	}
	return run.listAttempts(ctx, store.cache)
}

// FindSubAttempt finds a sub dag-run by its ID.
// It returns the latest attempt for the specified sub DAG-run ID.
func (store *Store) FindSubAttempt(ctx context.Context, ref ir.DAGRunRef, subDAGRunID string) (dagrun.Attempt, error) {
	root := store.dataRoot(ref.Name)
	dagRun, err := root.FindByDAGRunID(ctx, ref.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to find execution: %w", err)
	}

	subDAGRun, err := dagRun.FindSubDAGRun(ctx, subDAGRunID)
	if err != nil {
		return nil, fmt.Errorf("failed to find sub dag-run: %w", err)
	}
	return subDAGRun.LatestAttempt(ctx, store.cache)
}

// RemoveOldDAGRuns removes final runs outside a normalized retention policy.
func (store *Store) RemoveOldDAGRuns(ctx context.Context, req persis.DAGRunRetentionRequest) ([]ir.DAGRunRef, error) {
	root := store.dataRoot(req.Name)
	var (
		ids []string
		err error
	)
	if req.KeepRuns > 0 {
		ids, err = root.RemoveOldByRuns(ctx, req.KeepRuns, req.DryRun)
	} else {
		ids, err = root.removeOldBefore(ctx, req.OlderThan, req.DryRun)
	}
	refs := make([]ir.DAGRunRef, 0, len(ids))
	for _, id := range ids {
		refs = append(refs, ir.NewDAGRunRef(req.Name, id))
	}
	return refs, err
}

// RemoveDAGRun removes a DAG run and all of its attempts.
func (store *Store) RemoveDAGRun(ctx context.Context, req persis.DAGRunRemoveRequest) error {
	dagRun := req.DAGRun
	root := store.dataRoot(dagRun.Name)
	if err := root.Lock(ctx); err != nil {
		return fmt.Errorf("failed to acquire lock for dag-run %s: %w", dagRun.ID, err)
	}

	defer func() {
		if err := root.Unlock(); err != nil {
			logger.Error(ctx, "Failed to unlock dag-run", tag.RunID(dagRun.ID), tag.Error(err))
		}
	}()

	run, err := root.FindByDAGRunID(ctx, dagRun.ID)
	if err != nil {
		return fmt.Errorf("failed to find dag-run %s: %w", dagRun.ID, err)
	}

	if req.ExpectedAttemptID != "" {
		newest, err := run.newestAttemptID()
		if err != nil {
			return fmt.Errorf("failed to list attempts of dag-run %s: %w", dagRun.ID, err)
		}
		if newest != req.ExpectedAttemptID {
			return fmt.Errorf("%w: attempt %s is not the newest", dagrun.ErrDAGRunActive, req.ExpectedAttemptID)
		}
	}

	if req.RejectActive {
		attempt, err := run.LatestAttempt(ctx, store.cache)
		if err != nil {
			return fmt.Errorf("failed to find latest attempt for dag-run %s: %w", dagRun.ID, err)
		}
		status, err := attempt.ReadStatus(ctx)
		if err != nil {
			return fmt.Errorf("failed to read dag-run %s status: %w", dagRun.ID, err)
		}
		if status == nil {
			return fmt.Errorf("failed to read dag-run %s status: %w", dagRun.ID, dagrun.ErrNoStatusData)
		}
		if status.Status.IsActive() {
			return fmt.Errorf("%w: %s", dagrun.ErrDAGRunActive, status.Status.String())
		}
	}

	if err := root.removeDAGRun(ctx, run, false); err != nil {
		return fmt.Errorf("failed to remove dag-run %s: %w", dagRun.ID, err)
	}

	return nil
}

// listRoot lists all root directories in the base directory.
func (store *Store) listRoot(_ context.Context, include string) ([]DataRoot, error) {
	rootDirs, err := listDirsSorted(store.baseDir, false, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to list root directories: %w", err)
	}

	var roots []DataRoot
	for _, dir := range rootDirs {
		if include != "" && dir != include {
			continue
		}
		if fileutil.IsDir(filepath.Join(store.baseDir, dir)) {
			root := store.dataRoot(dir)
			roots = append(roots, root)
		}
	}

	return roots, nil
}
