// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentsession"
	"github.com/dagucloud/dagu/v2/internal/backfill"
	"github.com/dagucloud/dagu/v2/internal/build"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/incident"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	fileartifact "github.com/dagucloud/dagu/v2/internal/persis/file/artifact"
	filebackfill "github.com/dagucloud/dagu/v2/internal/persis/file/backfill"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	filematerialization "github.com/dagucloud/dagu/v2/internal/persis/file/materialization"
	"github.com/dagucloud/dagu/v2/internal/persis/file/runpath"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

const (
	materializationsDirName = "materializations"
	monitorStateFileName    = "monitor-state.json"
	// ephemeralRunsDirName holds a namespace's ephemeral runs while namespaces
	// are on. Beside a runs directory set apart, as v2 keeps them, they
	// could take the name of another namespace's runs directory.
	ephemeralRunsDirName = "dag-runs-ephemeral"
	// namespaceWikiDirName is the wiki directory in a namespace's DAG directory.
	namespaceWikiDirName = "wiki"
)

// NamespaceStores holds the stores of one namespace, each opened on the
// namespace's paths.
type NamespaceStores struct {
	*NamespaceSettings

	DAGRepository            *persis.DAGRepository
	DAGRunRepository         *persis.DAGRunRepository
	ArtifactRepository       *persis.ArtifactRepository
	ProcRepository           *persis.ProcRepository
	QueueStore               queue.QueueStore
	StateStore               dagrun.StateStore
	SchedulerStateStore      schedulerstate.Store
	PeriodStore              schedulerstate.PeriodStore
	WatchStateStore          schedulerstate.WatchStore
	AgentSessionCleanupQueue *agentsession.CleanupQueue
	BackfillStore            backfill.Store
	MaterializationStore     build.MaterializationStore

	dags dagSource
	// library records the runs of the library DAGs that run in the
	// namespace, with their logs, artifacts, processes, queues, and DAG
	// state, apart from the namespace's DAGs of the same names. Its Paths are
	// the namespace's library paths; its other stores and its settings are
	// the namespace's. It is nil while namespaces are off, and in library
	// itself.
	library *NamespaceStores
	// namespaceState and libraryState hold the namespace's DAG state and its
	// library's. libraryState is nil while namespaces are off.
	namespaceState dagrun.StateStore
	libraryState   dagrun.StateStore
	// namespace is the namespace's stores in Library, and nil in the namespace's.
	namespace *NamespaceStores
	// ownQueues holds the namespace's own queues. QueueStore adds the shared
	// ones to them while namespaces are on.
	ownQueues *store.QueueStore
}

// NamespaceStoreOptions configures NewNamespaceStores. The caches are keyed by
// file path, so the namespaces of one process can share them.
type NamespaceStoreOptions struct {
	DAGCache            *fileutil.Cache[*ir.DAG]
	DAGRunStatusCache   *fileutil.Cache[*ir.DAGRunStatus]
	ArtifactRecordCache *fileutil.Cache[*fileartifact.Record]
}

// NamespaceSettings opens the stores of one namespace's settings and the other
// namespace stores that need no run store. A store opens on each call, since
// opening one may create the server's encryption key or a directory.
type NamespaceSettings struct {
	// Paths are the directories that the namespace's stores open on.
	Paths config.NamespacePaths

	cfg     *config.Config
	server  *ServerStores
	backend *Backend
	// v2Dirs reports that Paths are the directories v2 uses.
	v2Dirs bool
}

// NewNamespaceStores opens the stores of p on its paths. Only the default
// namespace gets example DAGs. The run records of the default namespace and of
// each migrated one map paths under the v2 log and artifact directories to
// the namespace's own.
func NewNamespaceStores(
	ctx context.Context,
	cfg *config.Config,
	server *ServerStores,
	p namespace.Namespace,
	opts NamespaceStoreOptions,
) (*NamespaceStores, error) {
	settings, err := NewNamespaceSettings(cfg, server, p.Name)
	if err != nil {
		return nil, err
	}
	paths, backend := settings.Paths, settings.backend
	isDefault := strings.EqualFold(p.Name, namespace.DefaultName)

	dags := dagSource{
		paths:     paths,
		calendars: server.Calendars,
		records:   backend.Collection(persis.CollectionSchedulerState),
		data:      store.NewDAGData(backend, true),
		library:   cfg.Paths.AltDAGsDir,
		// Creating a namespace makes its DAG directory, and only the default
		// namespace's gets example DAGs. A directory gone later marks the
		// namespace missing, so no repository of its DAGs makes it again.
		unseeded: !isDefault,
	}
	if cfg.NamespacesEnabled {
		dags.namespace, dags.owners = p.Name, server.owners
	}
	switch {
	case cfg.NamespacesEnabled:
		if dags.baseConfig, err = cfg.NamespaceBaseConfig(p.Name); err != nil {
			return nil, err
		}
		if !isDefault && p.MigratedFrom != "" {
			dags.baseConfigFallback = migratedBaseConfig(cfg, p.MigratedFrom)
		}
	case isDefault:
		dags.baseConfig = cfg.Paths.BaseConfig
		dags.workspaceBaseConfigDir = workspace.BaseConfigDir(paths.DAGsDir)
	}

	// A new namespace has no runs from v2.
	runPaths := runPaths(cfg, paths, isDefault || p.MigratedFrom != "")
	ephemeralDir := EphemeralDAGRunsDir(paths.DAGRunsDir)
	if !settings.v2Dirs {
		ephemeralDir = filepath.Join(paths.OtherStateDir, ephemeralRunsDirName)
	}
	schedulerState := backend.Collection(persis.CollectionSchedulerState)
	s := &NamespaceStores{
		NamespaceSettings:   settings,
		SchedulerStateStore: store.NewSchedulerStateStore(schedulerState),
		PeriodStore: store.NewPeriodStore(
			schedulerState,
			server.backend.Collection(persis.CollectionSchedulerProcess),
			server.pauses,
		),
		WatchStateStore:          store.NewWatchStateStore(backend.Collection(persis.CollectionWatchState)),
		AgentSessionCleanupQueue: agentsession.NewCleanupQueue(backend.Collection(persis.CollectionAgentSessionCleanups)),
		BackfillStore:            filebackfill.New(filebackfill.Dir(paths.OtherStateDir)),
		MaterializationStore:     filematerialization.New(filepath.Join(paths.OtherStateDir, materializationsDirName)),
		dags:                     dags,
	}
	// Only this history has a retry scan, which reads and prunes the markers.
	s.openRuns(cfg, paths, backend, runPaths, ephemeralDir, opts, withDAGRunRetryMarkers())
	s.shareQueues(cfg, server, p)
	s.namespaceState = s.StateStore
	if s.DAGRepository, err = s.OpenDAGRepository(WithDAGFileCache(opts.DAGCache)); err != nil {
		return nil, fmt.Errorf("open the DAG store of namespace %s: %w", p.Name, err)
	}
	if cfg.NamespacesEnabled {
		if err := s.openLibrary(cfg, p.Name, opts); err != nil {
			return nil, fmt.Errorf("open the library stores of namespace %s: %w", p.Name, err)
		}
	}
	logger.Debug(ctx, "Opened namespace stores", tag.Name(p.Name), tag.Dir(paths.StateDir))
	return s, nil
}

// shareQueues makes the queues defined in config.yaml, in s's queue store,
// the server-wide ones that every namespace shares while namespaces are on. A
// run of the default namespace records no namespace.
func (s *NamespaceStores) shareQueues(cfg *config.Config, server *ServerStores, p namespace.Namespace) {
	if server.QueueStore == nil {
		return
	}
	id := p.ID
	if strings.EqualFold(p.Name, namespace.DefaultName) {
		id = ""
	}
	s.QueueStore = server.QueueStore.ForNamespace(id, s.ownQueues, serverQueueNames(cfg))
}

// OwnQueueStore returns the namespace's own queues. While namespaces are on, it
// leaves out the queues config.yaml defines, which every namespace shares.
func (s *NamespaceStores) OwnQueueStore() *store.QueueStore {
	return s.ownQueues
}

// serverQueueNames names the queues defined in config.yaml, which every
// namespace shares while namespaces are on.
func serverQueueNames(cfg *config.Config) []string {
	if !cfg.Queues.Enabled {
		return nil
	}
	names := make([]string, 0, len(cfg.Queues.Config))
	for _, q := range cfg.Queues.Config {
		names = append(names, q.Name)
	}
	return names
}

// openRuns opens on paths the stores that record runs: their records and
// logs, artifacts, processes, queues, and DAG state. dagRunOpts configure the
// run records.
func (s *NamespaceStores) openRuns(
	cfg *config.Config,
	paths config.NamespacePaths,
	backend *Backend,
	runPaths runpath.Mapper,
	ephemeralDir string,
	opts NamespaceStoreOptions,
	dagRunOpts ...DAGRunRepositoryOption,
) {
	dagRunOpts = append(dagRunOpts, WithDAGRunRemovalEnqueuer(s.AgentSessionCleanupQueue))
	if opts.DAGRunStatusCache != nil {
		dagRunOpts = append(dagRunOpts, WithDAGRunHistoryFileCache(opts.DAGRunStatusCache))
	}
	var artifactOpts []ArtifactRepositoryOption
	if opts.ArtifactRecordCache != nil {
		artifactOpts = append(artifactOpts, WithArtifactRecordCache(opts.ArtifactRecordCache))
	}
	s.DAGRunRepository = newDAGRunRepository(cfg, paths, ephemeralDir, runPaths, dagRunOpts...)
	s.ArtifactRepository = newArtifactRepository(paths.ArtifactDir, runPaths, artifactOpts...)
	s.ProcRepository = newProcRepository(cfg, paths.ProcDir)
	s.ownQueues = store.NewQueueStore(backend.Collection(persis.CollectionQueue))
	s.QueueStore = s.ownQueues
	s.StateStore = store.NewDAGStateStore(backend.Collection(persis.CollectionDAGState))
}

// openLibrary opens s.library on the library paths of the namespace called
// name. A library DAG runs with the namespace's settings, and its run events
// are the namespace's.
func (s *NamespaceStores) openLibrary(cfg *config.Config, name string, opts NamespaceStoreOptions) error {
	paths, err := cfg.LibraryPaths(name)
	if err != nil {
		return err
	}
	paths.DAGsDir = s.Paths.DAGsDir
	paths.SettingsDir = s.Paths.SettingsDir
	paths.WebhooksDir = s.Paths.WebhooksDir
	paths.EventStoreDir = s.Paths.EventStoreDir

	library := *s
	library.NamespaceSettings = &NamespaceSettings{Paths: paths, cfg: cfg, server: s.server, backend: s.backend}
	library.openRuns(cfg, paths, NewNamespaceBackend(paths), runPaths(cfg, paths, false),
		filepath.Join(paths.OtherStateDir, ephemeralRunsDirName), opts)
	library.libraryState = library.StateStore
	library.StateStore = scopedStateStore{dag: library.libraryState, rootDAG: library.libraryState, other: s.namespaceState}
	library.namespace = s
	s.libraryState = library.libraryState
	s.library = &library
	return nil
}

// RunStores returns the stores that record a run of the DAG file at path
// that starts in the namespace: Library for a library DAG, else the
// namespace's. It returns s while namespaces are off.
func (s *NamespaceStores) RunStores(ctx context.Context, path string) (*NamespaceStores, error) {
	namespace := s
	if s.namespace != nil {
		namespace = s.namespace
	}
	if namespace.library == nil {
		return s, nil
	}
	inLibrary, err := s.isLibraryDAG(ctx, path)
	switch {
	case err != nil:
		return nil, err
	case inLibrary:
		return namespace.library, nil
	default:
		return namespace, nil
	}
}

// LibraryRuns returns the run and process stores of the library DAGs that
// run in the namespace. Both are nil while namespaces are off.
func (s *NamespaceStores) LibraryRuns() (*persis.DAGRunRepository, *persis.ProcRepository) {
	if s.library == nil {
		return nil, nil
	}
	return s.library.DAGRunRepository, s.library.ProcRepository
}

// Library returns the stores that record the runs of the library DAGs that
// run in the namespace. Their settings are the namespace's settings. It returns
// nil while namespaces are off, and in Library itself.
func (s *NamespaceStores) Library() *NamespaceStores {
	return s.library
}

// InLibrary reports whether s records the runs of a namespace's library DAGs.
func (s *NamespaceStores) InLibrary() bool {
	return s.namespace != nil
}

// StateStoreFor returns the DAG state store that a step of the DAG file at
// path uses in a run whose root s records. State that a DAG's name
// namespaces, scope dag by the step's DAG and scope root_dag by the root's,
// is the library's when that DAG is a library DAG. Any other state is the
// namespace's. It returns StateStore while namespaces are off.
func (s *NamespaceStores) StateStoreFor(ctx context.Context, path string) (dagrun.StateStore, error) {
	if s.libraryState == nil {
		return s.StateStore, nil
	}
	inLibrary, err := s.isLibraryDAG(ctx, path)
	if err != nil {
		return nil, err
	}
	dag, rootDAG := s.namespaceState, s.namespaceState
	if inLibrary {
		dag = s.libraryState
	}
	if s.InLibrary() {
		rootDAG = s.libraryState
	}
	if !inLibrary && !s.InLibrary() {
		return s.namespaceState, nil
	}
	return scopedStateStore{dag: dag, rootDAG: rootDAG, other: s.namespaceState}, nil
}

// isLibraryDAG reports whether the DAG file at path is in the library.
func (s *NamespaceStores) isLibraryDAG(ctx context.Context, path string) (bool, error) {
	if path == "" || s.dags.owners == nil {
		return false, nil
	}
	owner, err := s.dags.owners.Of(ctx, path)
	if err != nil {
		return false, fmt.Errorf("find the owner of DAG %s: %w", path, err)
	}
	return owner.Library, nil
}

// BaseConfig returns the namespace's base config file and the directory of
// the base configs of its v2 workspaces. Each is empty when none applies.
func (s *NamespaceStores) BaseConfig() (file, workspaceDir string) {
	return s.dags.baseConfig, s.dags.workspaceBaseConfigDir
}

// BaseConfigFallback returns the base config files that apply, each over
// the one before it, while the file of BaseConfig does not exist: v2's
// order for a namespace made from a v2 workspace. It is empty for any other
// namespace.
func (s *NamespaceStores) BaseConfigFallback() []string {
	return s.dags.baseConfigFallback
}

// migratedBaseConfig returns the base config files that v2 applied to the
// DAGs of the workspace called name: paths.base_config, then the
// workspace's own, which a name that breaks v2's workspace name rules,
// such as default, never had.
func migratedBaseConfig(cfg *config.Config, name string) []string {
	var files []string
	for _, file := range []string{cfg.Paths.BaseConfig, workspace.BaseConfigPath(cfg.Paths.DAGsDir, name)} {
		if file != "" {
			files = append(files, file)
		}
	}
	return files
}

// OpenDAGRepository opens another repository of the namespace's DAG files,
// which also finds DAGs in the library. Options apply as they do to
// NewDAGRepository.
func (s *NamespaceStores) OpenDAGRepository(opts ...DAGRepositoryOption) (*persis.DAGRepository, error) {
	return newDAGRepository(s.cfg, s.dags, opts...)
}

// LibraryDAGRepository opens a repository of the library's DAG files alone,
// loaded with the namespace's base config and skills. It follows no symbolic
// link out of the library. It fails while namespaces are off.
func (s *NamespaceStores) LibraryDAGRepository() (*persis.DAGRepository, error) {
	namespace := s
	if s.namespace != nil {
		namespace = s.namespace
	}
	if namespace.library == nil || s.dags.library == "" {
		return nil, errors.New("the library is served only while namespaces are on")
	}
	src := namespace.dags
	src.paths = namespace.library.Paths
	src.paths.DAGsDir = s.dags.library
	// A library DAG runs with the namespace's skills.
	src.loadDir = namespace.dags.paths.DAGsDir
	src.library, src.namespace, src.owners = "", "", nil
	src.confined = true
	// A library DAG has no scheduler record.
	src.records = nil
	src.data = libraryDAGData{DAGData: store.NewDAGData(namespace.backend, false), namespace: namespace}
	return newDAGRepository(s.cfg, src,
		WithDAGSkipExamples(true),
		WithDAGSkipDirectoryCreation(true),
	)
}

// CheckStart refuses an explicit start of the library DAG file at path in
// the namespace when the namespace has a DAG of the same name, since the name
// there addresses the namespace's own DAG, and a start of a file that does
// not load until its workspace label is settled. Any other file passes. It
// passes everything while namespaces are off.
func (s *NamespaceStores) CheckStart(ctx context.Context, path string) error {
	if s.dags.owners == nil {
		return nil
	}
	owner, err := s.dags.owners.Of(ctx, path)
	if err != nil {
		return err
	}
	if !owner.Library {
		// The lookup refuses a blocked file with the error that says how
		// to settle its label; any other error is the start's to report.
		if _, err := s.DAGRepository.GetMetadata(ctx, path); errors.Is(err, persis.ErrDAGBlocked) {
			return err
		}
		return nil
	}
	name := fileutil.TrimYAMLFileExtension(filepath.Base(path))
	own, err := s.DAGRepository.GetMetadata(ctx, name)
	switch {
	// A blocked file of the name still shadows the library DAG.
	case errors.Is(err, os.ErrNotExist) && !errors.Is(err, persis.ErrDAGBlocked):
		return nil
	case err != nil:
		return fmt.Errorf("library DAG %s cannot start in namespace %q: read its DAG named %s in %s: %w",
			path, s.dags.namespace, name, s.Paths.DAGsDir, err)
	}
	shadow, err := s.dags.owners.Of(ctx, own.Location)
	if err != nil || shadow.Library {
		return err
	}
	return fmt.Errorf("library DAG %s cannot start in namespace %q, which has a DAG named %s", path, s.dags.namespace, name)
}

// hasOwnDAG reports whether the namespace has a DAG file called name that is
// not the library's, also one that does not load. What is kept by the name is
// then that DAG's.
func (s *NamespaceStores) hasOwnDAG(ctx context.Context, name string) (bool, error) {
	path, err := s.DAGRepository.Locate(ctx, name)
	switch {
	case errors.Is(err, persis.ErrDAGBlocked):
		return true, nil
	case errors.Is(err, persis.ErrDAGNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	library, err := s.isLibraryDAG(ctx, path)
	return !library, err
}

// libraryDAGData moves the data that a namespace keeps for a library DAG. The
// data of a name that the namespace has a DAG of its own for stays.
type libraryDAGData struct {
	persis.DAGData
	namespace *NamespaceStores
}

func (d libraryDAGData) Rename(ctx context.Context, oldName, newName string, rename func() error) error {
	for _, name := range []string{oldName, newName} {
		own, err := d.namespace.hasOwnDAG(ctx, name)
		if err != nil {
			return fmt.Errorf("find the DAG that the data of %s is kept for: %w", name, err)
		}
		if own {
			return rename()
		}
	}
	return d.DAGData.Rename(ctx, oldName, newName, rename)
}

// NewNamespaceSettings returns the settings of the namespace called name, for a
// process that opens no run store of the namespace. It does not access the
// filesystem.
func NewNamespaceSettings(cfg *config.Config, server *ServerStores, name string) (*NamespaceSettings, error) {
	paths, v2Dirs, err := namespacePaths(cfg, name)
	if err != nil {
		return nil, err
	}
	return &NamespaceSettings{
		Paths:   paths,
		cfg:     cfg,
		server:  server,
		backend: NewNamespaceBackend(paths),
		v2Dirs:  v2Dirs,
	}, nil
}

// NamespaceStorePaths returns the directories that the stores of the namespace
// called name open on. A process that watches a namespace's state watches
// these directories.
func NamespaceStorePaths(cfg *config.Config, name string) (config.NamespacePaths, error) {
	paths, _, err := namespacePaths(cfg, name)
	return paths, err
}

// NamespaceWikiDir returns the directory that holds the wiki pages of p, a
// registered namespace other than the default one: wiki/ in its DAG
// directory. For a namespace that migration made from a v2 workspace, it is
// the workspace's directory under the default wiki directory until that
// wiki/ exists, and inPlace is set.
func NamespaceWikiDir(cfg *config.Config, p namespace.Namespace) (dir string, inPlace bool, err error) {
	paths, err := NamespaceStorePaths(cfg, p.Name)
	if err != nil {
		return "", false, err
	}
	dir = filepath.Join(paths.DAGsDir, namespaceWikiDirName)
	if p.MigratedFrom == "" {
		return dir, false, nil
	}
	info, err := os.Stat(dir)
	switch {
	case err == nil && info.IsDir():
		return dir, false, nil
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return "", false, fmt.Errorf("inspect %s: %w", dir, err)
	}
	return filepath.Join(cfg.Paths.WikiDir, p.MigratedFrom), true, nil
}

// NamespaceSchedulerStateDir returns the directory of the namespace's scheduler
// state, or "" when the namespace has no state directory.
func NamespaceSchedulerStateDir(p config.NamespacePaths) string {
	if p.OtherStateDir == "" {
		return ""
	}
	return filepath.Join(p.OtherStateDir, schedulerStateDirName)
}

// namespacePaths returns the directories that the stores of the namespace
// called name open on, and whether they are the ones v2 uses. Every store
// of a namespace, in every process, opens on these directories.
func namespacePaths(cfg *config.Config, name string) (config.NamespacePaths, bool, error) {
	paths, err := cfg.NamespacePaths(name)
	return paths, !cfg.NamespacesEnabled, err
}

// SecretStore opens the namespace's secrets, encrypted with the server's key.
// It returns nil, with a warning, when the store cannot open.
func (s *NamespaceSettings) SecretStore(ctx context.Context) secret.Store {
	if s.cfg.Paths.DataDir == "" {
		return nil
	}
	enc, err := s.server.Encryptor()
	if err != nil {
		logger.Warn(ctx, "Failed to prepare encryption for secret store", tag.Error(err))
		return nil
	}
	secrets, err := store.NewSecretStore(s.backend.Collection(persis.CollectionSecrets), enc)
	if err != nil {
		logger.Warn(ctx, "Failed to create secret store", tag.Error(err))
		return nil
	}
	return secrets
}

// ProfileStore opens the namespace's runtime profiles. It returns nil, with a
// warning, when the store cannot open.
func (s *NamespaceSettings) ProfileStore(ctx context.Context) profile.Store {
	return NewProfileStore(ctx, s.cfg, s.backend.Collection(persis.CollectionProfiles))
}

// HostKeyStore opens the host keys the namespace trusts for its nodes.
func (s *NamespaceSettings) HostKeyStore() (*store.HostKeyStore, error) {
	return store.NewHostKeyStore(s.backend.Collection(persis.CollectionHostKeys))
}

// InventoryStore opens the namespace's node inventories.
func (s *NamespaceSettings) InventoryStore() (inventory.Store, error) {
	hostKeys, err := s.HostKeyStore()
	if err != nil {
		return nil, err
	}
	return store.NewInventoryStore(
		s.backend.Collection(persis.CollectionInventories),
		s.backend.Lock(persis.CollectionInventories),
		hostKeys,
	)
}

// CachedInventoryStore opens the namespace's node inventories for a
// long-running process, which keeps them in memory.
func (s *NamespaceSettings) CachedInventoryStore() (*store.InventoryStore, error) {
	hostKeys, err := s.HostKeyStore()
	if err != nil {
		return nil, err
	}
	return store.NewCachedInventoryStore(
		s.backend.Collection(persis.CollectionInventories),
		s.backend.Lock(persis.CollectionInventories),
		hostKeys,
	)
}

// DAGSettingsStore opens the settings of the namespace's DAGs, creating their
// directory.
func (s *NamespaceSettings) DAGSettingsStore() (dagsettings.Store, error) {
	return NewDAGSettingsStore(s.cfg, s.backend.Collection(persis.CollectionDAGSettings))
}

// WebhookStore opens the namespace's DAG webhooks, whose tokens and sender
// secrets enc encrypts. A nil enc leaves them unreadable.
func (s *NamespaceSettings) WebhookStore(enc *crypto.Encryptor) (*store.WebhookStore, error) {
	return store.NewWebhookStore(
		s.backend.Collection(persis.CollectionWebhooks),
		s.backend.Collection(persis.CollectionWebhookDAGClaims),
		enc,
	)
}

// GitSyncStore opens the namespace's git sync settings, whose credentials the
// server's key encrypts. Without the key, settings without credentials
// still read and save, and credentials are refused.
func (s *NamespaceSettings) GitSyncStore() (*store.GitSyncStore, error) {
	enc, err := s.server.Encryptor()
	if err != nil {
		enc = nil
	}
	return store.NewGitSyncStore(s.backend.Collection(persis.CollectionGitSync), enc), nil
}

// DAGPinStore opens the namespace's pinned DAGs.
func (s *NamespaceSettings) DAGPinStore() (*store.DAGPinStore, error) {
	return store.NewDAGPinStore(s.backend.Collection(persis.CollectionDAGPins))
}

// ViewStore opens the namespace's saved views.
func (s *NamespaceSettings) ViewStore() *store.ViewStore {
	return store.NewViewStore(s.backend.Collection(persis.CollectionViews))
}

// NotificationStore opens the namespace's notification routes, which send to
// the server's channels, creating their directories.
func (s *NamespaceSettings) NotificationStore() (notification.Store, error) {
	enc, err := s.server.Encryptor()
	if err != nil {
		return nil, err
	}
	return NewNotificationStore(
		s.backend.Collection(persis.CollectionNotifications),
		s.server.backend.Collection(persis.CollectionNotificationChannels),
		enc,
	)
}

// IncidentStore opens the namespace's incident policies and incidents, which
// name the server's providers, creating their directories.
func (s *NamespaceSettings) IncidentStore() (incident.Store, error) {
	enc, err := s.server.Encryptor()
	if err != nil {
		return nil, err
	}
	return NewIncidentStore(
		s.backend.Collection(persis.CollectionIncidents),
		s.server.backend.Collection(persis.CollectionIncidentProviders),
		enc,
	)
}

// NotificationStateFile returns the file where the namespace's notification
// monitor records its progress through the namespace's run events.
func (s *NamespaceSettings) NotificationStateFile() string {
	return filepath.Join(s.Paths.OtherStateDir, notificationsDirName, monitorStateFileName)
}

// IncidentStateFile returns the file where the namespace's incident monitor
// records its progress through the namespace's run events.
func (s *NamespaceSettings) IncidentStateFile() string {
	return filepath.Join(s.Paths.OtherStateDir, incidentsDirName, monitorStateFileName)
}

// DAGChangeMarkerPath returns this host's file that signals changes to the
// namespace's DAG definitions to readers on other hosts, or "" when the
// namespace has no state directory to keep it in.
func (s *NamespaceSettings) DAGChangeMarkerPath() string {
	return filedag.ChangeMarkerPath(dagIndexDir(s.Paths.OtherStateDir), s.Paths.DAGsDir)
}
