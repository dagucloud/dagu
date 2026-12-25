// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v2/internal/backfill"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filebackfill "github.com/dagucloud/dagu/v2/internal/persis/file/backfill"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/file/runpath"
	"github.com/dagucloud/dagu/v2/internal/persis/file/slotindex"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
)

// slotIndexDirName is the slot index directory under the data directory.
const slotIndexDirName = "slot-index"

// resumeWatchesDirName is the resume watch directory under the data directory.
const resumeWatchesDirName = "resume-watches"

// retryMarkersDirName is the directory under the data directory where status
// writes mark the runs that may be retried.
const retryMarkersDirName = "retry-markers"

// DAGRunRepositoryOption configures the file-backed DAG-run repository.
type DAGRunRepositoryOption func(*dagRunRepositoryOptions)

type dagRunRepositoryOptions struct {
	HistoryFileCache  *fileutil.Cache[*ir.DAGRunStatus]
	LatestStatusToday bool
	RemovalEnqueuer   persis.DAGRunRemovalEnqueuer
	// markRetries is whether status writes mark the runs that may be
	// retried, for the retry scan of the history.
	markRetries bool
}

// withDAGRunRetryMarkers has status writes mark the runs that may be retried.
func withDAGRunRetryMarkers() DAGRunRepositoryOption {
	return func(o *dagRunRepositoryOptions) {
		o.markRetries = true
	}
}

// WithDAGRunRemovalEnqueuer records provider resources before DAG-run removal.
func WithDAGRunRemovalEnqueuer(enqueuer persis.DAGRunRemovalEnqueuer) DAGRunRepositoryOption {
	return func(o *dagRunRepositoryOptions) {
		o.RemovalEnqueuer = enqueuer
	}
}

// WithDAGRunHistoryFileCache sets the cache used for reading DAG-run history files.
func WithDAGRunHistoryFileCache(cache *fileutil.Cache[*ir.DAGRunStatus]) DAGRunRepositoryOption {
	return func(o *dagRunRepositoryOptions) {
		o.HistoryFileCache = cache
	}
}

// WithDAGRunLatestStatusToday controls whether latest status lookups are limited to today.
func WithDAGRunLatestStatusToday(latestStatusToday bool) DAGRunRepositoryOption {
	return func(o *dagRunRepositoryOptions) {
		o.LatestStatusToday = latestStatusToday
	}
}

// NewDAGRunRepository connects file storage to the shared DAG-run repository.
func NewDAGRunRepository(cfg *config.Config, opts ...DAGRunRepositoryOption) *persis.DAGRunRepository {
	paths := v2NamespacePaths(cfg.Paths)
	opts = append([]DAGRunRepositoryOption{withDAGRunRetryMarkers()}, opts...)
	return newDAGRunRepository(cfg, paths, EphemeralDAGRunsDir(paths.DAGRunsDir), runPaths(cfg, paths, true), opts...)
}

// newDAGRunRepository opens the runs of the namespace whose directories are p.
// Ephemeral runs live in ephemeralDir, a tree of their own outside the
// history, so no listing, retention pass or index of the history reaches
// them.
func newDAGRunRepository(
	cfg *config.Config,
	p config.NamespacePaths,
	ephemeralDir string,
	paths runpath.Mapper,
	opts ...DAGRunRepositoryOption,
) *persis.DAGRunRepository {
	options := dagRunRepositoryOptions{
		LatestStatusToday: cfg.Server.LatestStatusToday,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}

	storeOpts := []filedagrun.StoreOption{
		filedagrun.WithArtifactDir(p.ArtifactDir),
		filedagrun.WithRunPaths(paths),
		filedagrun.WithRetryCandidateCacheLimit(cfg.Cache.Limits().DAGRun.Limit),
	}
	if options.HistoryFileCache != nil {
		storeOpts = append(storeOpts, filedagrun.WithHistoryFileCache(options.HistoryFileCache))
	}
	ephemeralStore := filedagrun.NewStore(ephemeralDir, storeOpts...)
	if options.markRetries && p.OtherStateDir != "" {
		storeOpts = append(storeOpts, filedagrun.WithRetryMarkerDir(filepath.Join(p.OtherStateDir, retryMarkersDirName)))
	}
	runStore := filedagrun.NewStore(p.DAGRunsDir, storeOpts...)
	workDirs := filedagrun.NewWorkDirStore(p.DAGRunWorkDir, p.DAGRunsDir)
	var (
		slots   persis.SlotIndex
		watches dagrun.ResumeWatchStore
		onRetry func(context.Context, *ir.DAGRunStatus) error
	)
	if p.OtherStateDir != "" {
		slots = slotindex.New(filepath.Join(p.OtherStateDir, slotIndexDirName))
		watches = store.NewResumeWatchStore(NewCollection(filepath.Join(p.OtherStateDir, resumeWatchesDirName)))
		onRetry = followBackfillRetry(filebackfill.New(filebackfill.Dir(p.OtherStateDir)))
	}
	return persis.NewDAGRunRepository(runStore, workDirs, persis.DAGRunRepositoryOptions{
		LatestStatusToday:      options.LatestStatusToday,
		Location:               cfg.Core.Location,
		RetentionDays:          cfg.DAGRuns.RetentionDays,
		RemovalEnqueuer:        options.RemovalEnqueuer,
		EphemeralStore:         ephemeralStore,
		Conversations:          filedagrun.NewConversationStore(runStore, cfg.Conversations.MaxSize),
		EphemeralConversations: filedagrun.NewConversationStore(ephemeralStore, cfg.Conversations.MaxSize),
		ResumeWatches:          watches,
		SlotIndex:              slots,
		CalendarsDir:           cfg.Paths.CalendarsDir,
		OnRetry:                onRetry,
	})
}

// NamespaceRunStores returns the run stores of each of namespaces and of the
// library DAGs that run in it: their histories and their ephemeral runs. It
// fails while namespaces are off.
func NamespaceRunStores(cfg *config.Config, namespaces []namespace.Namespace) ([]persis.DAGRunStore, error) {
	var stores []persis.DAGRunStore
	for _, p := range namespaces {
		paths, err := cfg.NamespacePaths(p.Name)
		if err != nil {
			return nil, err
		}
		library, err := cfg.LibraryPaths(p.Name)
		if err != nil {
			return nil, err
		}
		for _, dirs := range []config.NamespacePaths{paths, library} {
			stores = append(stores,
				filedagrun.NewStore(dirs.DAGRunsDir),
				filedagrun.NewStore(filepath.Join(dirs.OtherStateDir, ephemeralRunsDirName)))
		}
	}
	return stores, nil
}

// runPaths returns how the run records of the namespace whose directories are
// p store the paths of logs, step output, and artifacts. Records store them
// relative to p's log and artifact directories while namespaces are on. With
// v2Runs, an absolute path under a v2 directory reads as the same path under
// p's.
func runPaths(cfg *config.Config, p config.NamespacePaths, v2Runs bool) runpath.Mapper {
	var v2 runpath.Dirs
	if v2Runs {
		v2 = runpath.Dirs{Log: cfg.Paths.LogDir, Artifact: cfg.Paths.ArtifactDir}
	}
	return runpath.New(runpath.Dirs{Log: p.LogDir, Artifact: p.ArtifactDir}, v2, cfg.NamespacesEnabled)
}

// followBackfillRetry has the backfill of a retried run follow the retry.
func followBackfillRetry(store backfill.Store) func(context.Context, *ir.DAGRunStatus) error {
	return func(ctx context.Context, status *ir.DAGRunStatus) error {
		if err := backfill.FollowRetry(ctx, store, status, time.Now()); err != nil {
			return fmt.Errorf("queue the slot of backfill %s again: %w", status.BackfillID, err)
		}
		return nil
	}
}

// EphemeralDAGRunsDir returns the directory that holds ephemeral runs. It is
// a sibling of the history directory, never inside it.
func EphemeralDAGRunsDir(dagRunsDir string) string {
	clean := filepath.Clean(dagRunsDir)
	return filepath.Join(filepath.Dir(clean), filepath.Base(clean)+"-ephemeral")
}
