// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"fmt"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// DAGRepositoryOption configures the file-backed DAG repository.
type DAGRepositoryOption func(*DAGRepositoryOptions)

// DAGRepositoryOptions contains file-backed DAG repository settings.
type DAGRepositoryOptions struct {
	Cache                 *fileutil.Cache[*ir.DAG]
	SearchPaths           []string
	SkipExamples          *bool
	Symlinks              bool
	SkipDirectoryCreation bool
}

// WithDAGFileCache sets the cache used for loading DAG definitions.
func WithDAGFileCache(cache *fileutil.Cache[*ir.DAG]) DAGRepositoryOption {
	return func(o *DAGRepositoryOptions) {
		o.Cache = cache
	}
}

// WithDAGSearchPaths sets additional directories used to resolve DAG definitions.
func WithDAGSearchPaths(paths []string) DAGRepositoryOption {
	return func(o *DAGRepositoryOptions) {
		o.SearchPaths = append([]string{}, paths...)
	}
}

// WithDAGSkipExamples controls whether example DAG files are created.
func WithDAGSkipExamples(skip bool) DAGRepositoryOption {
	return func(o *DAGRepositoryOptions) {
		o.SkipExamples = &skip
	}
}

// WithDAGSymlinks includes file symlinks in recursive discovery and permits external targets.
func WithDAGSymlinks(enabled bool) DAGRepositoryOption {
	return func(o *DAGRepositoryOptions) {
		o.Symlinks = enabled
	}
}

// WithDAGSkipDirectoryCreation controls whether the DAG directory is created on startup.
func WithDAGSkipDirectoryCreation(skip bool) DAGRepositoryOption {
	return func(o *DAGRepositoryOptions) {
		o.SkipDirectoryCreation = skip
	}
}

// NewDAGRepository opens the DAG files of paths.dags_dir with their state in
// the directories the paths settings name, as v2 lays them out. Namespace
// stores open their DAGs with NewNamespaceStores.
func NewDAGRepository(cfg *config.Config, opts ...DAGRepositoryOption) (*persis.DAGRepository, error) {
	src := dagSource{
		paths:      v2NamespacePaths(cfg.Paths),
		baseConfig: cfg.Paths.BaseConfig,
		calendars:  spec.NewCalendarSource(cfg.Paths.CalendarsDir),
	}
	if cfg.Paths.DataDir != "" {
		backend := NewBackend(cfg.Paths)
		src.records = backend.Collection(persis.CollectionSchedulerState)
		src.data = store.NewDAGData(backend, true)
	}
	return newDAGRepository(cfg, src, opts...)
}

// dagSource places the DAG files of one namespace and what goes with them.
type dagSource struct {
	paths      config.NamespacePaths
	baseConfig string
	// baseConfigFallback is the base config while baseConfig does not
	// exist, as v2 read it for a migrated namespace.
	baseConfigFallback []string
	// calendars serves the store and the repository, so every load shares
	// the parsed calendars.
	calendars *spec.CalendarSource
	// records holds the scheduler records that go with a deleted DAG, and data
	// moves what is kept for a DAG that is renamed; nil keeps none.
	records persis.Collection
	data    persis.DAGData
	// library is searched after the search paths of the options.
	library string
	// namespace names the namespace whose lookups the repository resolves,
	// by owners. Both are empty in a repository of v2's directories.
	namespace string
	owners    *filedag.Owners
	// loadDir is the DAG directory that loaded DAGs resolve skills against,
	// when it is not paths.DAGsDir.
	loadDir string
	// confined makes the repository follow no file symlink out of its DAG
	// directory, as a namespace's does.
	confined bool
	// unseeded keeps every repository from making the DAG directory or
	// seeding it with example DAGs, whatever its options say.
	unseeded bool
}

func newDAGRepository(cfg *config.Config, src dagSource, opts ...DAGRepositoryOption) (*persis.DAGRepository, error) {
	options := DAGRepositoryOptions{Symlinks: cfg.DAGDiscovery.Symlinks}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	if src.library != "" {
		options.SearchPaths = append(options.SearchPaths, src.library)
	}

	skipExamples := cfg.Core.SkipExamples
	if options.SkipExamples != nil {
		skipExamples = *options.SkipExamples
	}
	if src.unseeded {
		skipExamples, options.SkipDirectoryCreation = true, true
	}
	// A namespace's Git sync writes publishing files to <dir>/a2a; the library
	// has no such sync, so its DAGs may live in a folder of that name.
	skipRoots := cfg.DiscoverySkipRoots()
	if src.namespace != "" {
		skipRoots = cfg.DiscoverySkipRootsFor(src.paths.DAGsDir)
	}
	storeOpts := []filedag.Option{
		filedag.WithFlagsBaseDir(src.paths.SuspendFlagsDir),
		filedag.WithLegacyFlagsBaseDir(src.paths.LegacySuspendFlagsDir),
		filedag.WithIndexDir(dagIndexDir(src.paths.OtherStateDir)),
		filedag.WithSearchPaths(options.SearchPaths),
		filedag.WithBaseConfig(src.baseConfig),
		filedag.WithBaseConfigFallback(src.baseConfigFallback...),
		filedag.WithCalendars(src.calendars),
		filedag.WithFileCache(options.Cache),
		filedag.WithSkipExamples(skipExamples),
		filedag.WithRecursiveDiscovery(cfg.DAGDiscovery.Recursive),
		filedag.WithSymlinks(options.Symlinks),
		filedag.WithSkipDirs(cfg.DAGDiscovery.SkipDirs),
		filedag.WithSkipRoots(skipRoots),
		filedag.WithSkipDirectoryCreation(options.SkipDirectoryCreation),
		filedag.WithDAGData(src.data),
		filedag.WithDAGRecords(src.records),
		filedag.WithNamespace(src.namespace, src.owners),
	}
	specLockDir, err := dagSpecLockDir(cfg)
	if err != nil {
		return nil, err
	}
	storeOpts = append(storeOpts, filedag.WithSpecLockDir(specLockDir))
	if src.confined {
		storeOpts = append(storeOpts, filedag.WithConfinedSymlinks())
	}
	dagStore := filedag.NewStore(src.paths.DAGsDir, storeOpts...)
	if err := dagStore.Initialize(); err != nil {
		return nil, fmt.Errorf("initialize DAG definition store: %w", err)
	}
	loadDir := src.paths.DAGsDir
	if src.loadDir != "" {
		loadDir = src.loadDir
	}
	return persis.NewDAGRepository(dagStore, persis.DAGRepositoryOptions{
		BaseConfigPath:     src.baseConfig,
		BaseConfigFallback: src.baseConfigFallback,
		DAGsDir:            loadDir,
		Calendars:          src.calendars,
	}), nil
}

// dagIndexDir keeps the rebuildable DAG index out of the DAGs directory, which
// may be read-only. Without a state directory the store's default applies.
func dagIndexDir(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "cache", "dag-index")
}

// dagSpecLockDir returns the directory of the locks that order the writes of
// DAG files. Every namespace's DAG store uses the default namespace's: the
// stores of two namespaces reach the same file in the library, and git_sync
// reaches the files of another namespace that run in place in the default
// namespace's DAG directory. Without a state directory it is "", and the
// store's default applies.
func dagSpecLockDir(cfg *config.Config) (string, error) {
	paths, err := cfg.NamespacePaths(namespace.DefaultName)
	if err != nil {
		return "", err
	}
	indexDir := dagIndexDir(paths.OtherStateDir)
	if indexDir == "" {
		return "", nil
	}
	return filedag.SpecLockDir(indexDir), nil
}

// v2NamespacePaths returns the directories where v2 keeps the stores of its one
// namespace: the paths settings themselves, with paths.data_dir as its state
// directory.
func v2NamespacePaths(paths config.PathsConfig) config.NamespacePaths {
	return config.NamespacePaths{
		DAGsDir:               paths.DAGsDir,
		StateDir:              paths.DataDir,
		LogDir:                paths.LogDir,
		ArtifactDir:           paths.ArtifactDir,
		DAGRunsDir:            paths.DAGRunsDir,
		DAGRunWorkDir:         paths.DAGRunWorkDir,
		EventStoreDir:         paths.EventStoreDir,
		SettingsDir:           paths.DataDir,
		OtherStateDir:         paths.DataDir,
		DAGStateDir:           paths.DAGStateDir,
		QueueDir:              paths.QueueDir,
		ProcDir:               paths.ProcDir,
		SuspendFlagsDir:       paths.SuspendFlagsDir,
		LegacySuspendFlagsDir: paths.SuspendFlagsDirLegacy,
		ViewsDir:              paths.ViewsDir,
		WebhooksDir:           paths.WebhooksDir,
	}
}
