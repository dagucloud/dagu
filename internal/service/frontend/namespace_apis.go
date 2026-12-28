// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/dagucloud/dagu/v3/api/v1"
	authmodel "github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/dagsettings"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/eventstore"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/dagucloud/dagu/v3/internal/incident"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/notification"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v3/internal/persis/file/dag"
	fileeventstore "github.com/dagucloud/dagu/v3/internal/persis/file/eventstore"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	incidentservice "github.com/dagucloud/dagu/v3/internal/service/incident"
	notificationservice "github.com/dagucloud/dagu/v3/internal/service/notification"
	"github.com/dagucloud/dagu/v3/internal/wiki"
)

// namespaceAPIs keeps an API for each namespace other than the default one,
// and a library API for each namespace, built on the stores that the cache
// holds for the namespace. An API lives as long as those stores: a lookup
// drops the API of each namespace whose stores the cache has released.
type namespaceAPIs struct {
	ctx    context.Context
	stores *persisfile.NamespaceStoreCache
	// root is the default namespace's API.
	root func() *apiv1.API
	// build builds the API of a namespace, or its library API when library
	// is set.
	build func(p namespace.Namespace, stores *persisfile.NamespaceStores, library bool) (*apiv1.API, error)

	// builds lets one lookup build a namespace's API while the others of the
	// same namespace wait for it and those of other namespaces go on.
	builds singleflight.Group
	mu     sync.Mutex
	apis   map[namespaceAPIKey]namespaceAPI
	// forgets counts the calls to forget of each namespace, by namespace ID, so
	// that an API whose build began before one is not kept. mu guards it.
	forgets map[string]int
}

// forget drops the API of p, so the next lookup builds it again on p's
// current settings.
func (p *namespaceAPIs) forget(ns namespace.Namespace) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.apis, namespaceAPIKey{id: ns.ID})
	p.forgets[ns.ID]++
}

// connectionsChanged tells the default namespace's API, and each namespace's
// API kept, that a connection's status may have changed.
func (p *namespaceAPIs) connectionsChanged() {
	p.root().ConnectionsChanged()
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, kept := range p.apis {
		if !key.library {
			kept.api.ConnectionsChanged()
		}
	}
}

// namespaceAPIKey names the API of a namespace, or its library API.
type namespaceAPIKey struct {
	id      string
	library bool
}

type namespaceAPI struct {
	namespace namespace.Namespace
	stores    *persisfile.NamespaceStores
	api       *apiv1.API
}

// get returns the API of p, and false while the cache holds no stores of
// p.
func (p *namespaceAPIs) get(ns namespace.Namespace) (*apiv1.API, bool) {
	if isDefaultNamespace(ns) {
		return p.root(), true
	}
	return p.lookup(ns, false)
}

// library returns the API of the library DAGs that run in p, and false
// while the cache holds no stores of p.
func (p *namespaceAPIs) library(ns namespace.Namespace) (*apiv1.API, bool) {
	return p.lookup(ns, true)
}

func (p *namespaceAPIs) lookup(ns namespace.Namespace, library bool) (*apiv1.API, bool) {
	key := namespaceAPIKey{id: ns.ID, library: library}
	stores, ok := p.open(ns)
	if !ok {
		return nil, false
	}
	if api, ok := p.kept(key, stores, false); ok {
		return api, true
	}
	p.mu.Lock()
	forgets := p.forgets[ns.ID]
	p.mu.Unlock()
	// The key names the stores and the forgets too, so a lookup never
	// joins a build on stores that the cache has since replaced, or on
	// settings that a save has since replaced.
	build := fmt.Sprintf("%s\x00%t\x00%p\x00%d", ns.ID, library, stores, forgets)
	built, err, _ := p.builds.Do(build, func() (any, error) {
		if api, ok := p.kept(key, stores, true); ok {
			return api, nil
		}
		api, err := p.build(ns, stores, library)
		if err != nil {
			return nil, err
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		// The cache may have released the stores while the API was built.
		if current, ok := p.open(ns); !ok || current != stores {
			return (*apiv1.API)(nil), nil
		}
		// A save during the build leaves it to serve this lookup alone.
		if p.forgets[ns.ID] != forgets {
			return api, nil
		}
		p.apis[key] = namespaceAPI{namespace: ns, stores: stores, api: api}
		return api, nil
	})
	if err != nil {
		logger.Warn(p.ctx, "Failed to open the API of a namespace", tag.Name(ns.Name), tag.Error(err))
		return nil, false
	}
	api, _ := built.(*apiv1.API)
	return api, api != nil
}

// open returns the stores that the cache holds for p.
func (p *namespaceAPIs) open(ns namespace.Namespace) (*persisfile.NamespaceStores, bool) {
	if isDefaultNamespace(ns) {
		return p.stores.Default(), true
	}
	return p.stores.Get(ns.ID)
}

// kept returns the API kept for key when it was built on stores. With
// evict, it first drops the APIs of the namespaces whose stores the cache
// has released; a lookup evicts only before it builds an API, so a lookup
// of a kept API costs no scan.
func (p *namespaceAPIs) kept(key namespaceAPIKey, stores *persisfile.NamespaceStores, evict bool) (*apiv1.API, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if evict {
		for other, kept := range p.apis {
			if open, ok := p.open(kept.namespace); !ok || open != kept.stores {
				delete(p.apis, other)
			}
		}
	}
	kept, ok := p.apis[key]
	if !ok || kept.stores != stores {
		return nil, false
	}
	return kept.api, true
}

// namespaceOf returns the namespace whose API, not its library API, is api.
// It reports false for the default namespace's API and for an API it does
// not keep.
func (p *namespaceAPIs) namespaceOf(api *apiv1.API) (namespace.Namespace, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, kept := range p.apis {
		if !key.library && kept.api == api {
			return kept.namespace, true
		}
	}
	return namespace.Namespace{}, false
}

func isDefaultNamespace(p namespace.Namespace) bool {
	return strings.EqualFold(p.Name, namespace.DefaultName)
}

// dags returns the DAG store of p, and false while the cache holds no
// stores of p.
func (p *namespaceAPIs) dags(ns namespace.Namespace) (*persis.DAGRepository, bool) {
	if isDefaultNamespace(ns) {
		return p.stores.Default().DAGRepository, true
	}
	stores, ok := p.stores.Get(ns.ID)
	if !ok {
		return nil, false
	}
	return stores.DAGRepository, true
}

// namespaceSnapshot serves the registered namespaces from the list that the
// store cache last read, so a request reads no registry file. Until the
// cache has read the registry, it reads the registry itself.
type namespaceSnapshot struct {
	namespace.Registry
	stores *persisfile.NamespaceStoreCache
}

// List returns every registered namespace, ordered by name.
func (s namespaceSnapshot) List(ctx context.Context) ([]namespace.Namespace, error) {
	namespaces, ok := s.stores.Namespaces()
	if !ok {
		return s.Registry.List(ctx)
	}
	return namespaces, nil
}

// Get returns the namespace whose name matches name without regard to case.
func (s namespaceSnapshot) Get(ctx context.Context, name string) (namespace.Namespace, error) {
	namespaces, ok := s.stores.Namespaces()
	if !ok {
		return s.Registry.Get(ctx, name)
	}
	for _, p := range namespaces {
		if strings.EqualFold(p.Name, name) {
			return p, nil
		}
	}
	return namespace.Namespace{}, fmt.Errorf("%w: %q", namespace.ErrNotFound, name)
}

// followingLifecycle has the server's namespace stores follow each change
// that the lifecycle makes to the registry before it returns. The server
// then serves a namespace it creates or restores, and again one whose delete
// it refused after marking it, from the next request on, rather than from
// its next check of the registry.
type followingLifecycle struct {
	apiv1.NamespaceLifecycle
	stores *persisfile.NamespaceStoreCache
	// wait bounds how long a change waits for the stores to follow it.
	wait time.Duration
}

// followWait is the wait of followingLifecycle. The stores follow the
// registry at its next check anyway, every 5 seconds, so a change made
// while they are busy, as while a namespace's git sync stops for a delete,
// answers without them.
const followWait = 5 * time.Second

func (l followingLifecycle) Create(ctx context.Context, in namespace.CreateInput) (namespace.Namespace, error) {
	defer l.follow(ctx)
	return l.NamespaceLifecycle.Create(ctx, in)
}

func (l followingLifecycle) SetDisplayName(ctx context.Context, id, displayName string) (namespace.Namespace, error) {
	defer l.follow(ctx)
	return l.NamespaceLifecycle.SetDisplayName(ctx, id, displayName)
}

func (l followingLifecycle) Delete(
	ctx context.Context, name string, grantsLock sync.Locker,
) (namespace.Namespace, []authmodel.ServiceAccount, error) {
	defer l.follow(ctx)
	return l.NamespaceLifecycle.Delete(ctx, name, grantsLock)
}

func (l followingLifecycle) RestoreUnattached(ctx context.Context, name string) (namespace.Namespace, error) {
	defer l.follow(ctx)
	return l.NamespaceLifecycle.RestoreUnattached(ctx, name)
}

// follow reads the registry into the stores, waiting at most l.wait. A
// refused or failed change may have written it too, as a refused delete
// removes its mark. The stores follow a registry they fail to read at its
// next check.
func (l followingLifecycle) follow(ctx context.Context) {
	// The read goes on after the request or the wait ends, so that opening
	// a namespace's stores never stops halfway.
	ctx = context.WithoutCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := l.stores.Refresh(ctx); err != nil {
			logger.Warn(ctx, "Failed to read the namespace registry after changing it; the server follows it at its next check",
				tag.Error(err))
		}
	}()
	select {
	case <-done:
	case <-time.After(l.wait):
	}
}

// namespaceConfig returns cfg with the namespace's DAG directory, base config,
// and run, log, and artifact directories in place of the default
// namespace's, since handlers read these paths beside the stores.
func namespaceConfig(cfg *config.Config, stores *persisfile.NamespaceStores) *config.Config {
	namespaceCfg := *cfg
	paths := &namespaceCfg.Paths
	paths.DAGsDir = stores.Paths.DAGsDir
	paths.BaseConfig = stores.BaseConfig()
	paths.DAGRunsDir = stores.Paths.DAGRunsDir
	paths.DAGRunWorkDir = stores.Paths.DAGRunWorkDir
	paths.LogDir = stores.Paths.LogDir
	paths.ArtifactDir = stores.Paths.ArtifactDir
	return &namespaceCfg
}

// namespaceGitSyncMode returns the part of the git sync settings of p, whose
// stores are stores, that decides whether p's API refuses edits of DAGs and
// of the base config: p's own git sync in read-only mode, never git_sync's.
func namespaceGitSyncMode(ctx context.Context, p namespace.Namespace, stores *persisfile.NamespaceStores) config.GitSyncConfig {
	var settings *gitsync.Config
	store, err := stores.GitSyncStore()
	if err == nil {
		// Settings whose credentials do not decrypt still say their mode.
		settings, err = store.Get(ctx)
	}
	if settings == nil {
		if err != nil {
			logger.Warn(ctx, "Failed to read the git sync settings of a namespace; its DAG files and base config stay editable",
				tag.Name(p.Name), tag.Error(err))
		}
		return config.GitSyncConfig{}
	}
	return config.GitSyncConfig{Enabled: settings.Enabled, PushEnabled: settings.PushEnabled}
}

// libraryStores returns the library's DAG store and the stores that record
// the runs of the library DAGs in the namespace of stores.
func libraryStores(stores *persisfile.NamespaceStores) (*persis.DAGRepository, *persisfile.NamespaceStores, error) {
	runs := stores.Library()
	if runs == nil {
		return nil, nil, errors.New("the namespace keeps no library runs")
	}
	dags, err := stores.LibraryDAGRepository()
	if err != nil {
		return nil, nil, fmt.Errorf("open the library's DAG store: %w", err)
	}
	return dags, runs, nil
}

// libraryAPIOptions returns the options that give a namespace's API the run
// logs and artifacts of the library runs that runs records. The namespace's
// settings stay those of the namespace. Library DAGs are not scheduled, so
// the API keeps no backfills, slots, or scheduler state, and never shows a
// namespace DAG's of the same name.
func libraryAPIOptions(runs *persisfile.NamespaceStores) []apiv1.APIOption {
	return []apiv1.APIOption{
		apiv1.WithRunDirs(runs.Paths.LogDir, runs.Paths.ArtifactDir),
		apiv1.WithArtifactRepository(runs.ArtifactRepository),
		apiv1.WithBackfillStore(nil),
		apiv1.WithPeriodStore(nil),
		apiv1.WithSchedulerStateStore(nil),
	}
}

// namespaceAPIOptions returns the options of a namespace's API: base, the
// options of the default namespace's API, with the namespace's own stores in
// place of the default namespace's.
func namespaceAPIOptions(
	ctx context.Context,
	cfg *config.Config,
	stores *persisfile.NamespaceStores,
	base []apiv1.APIOption,
) ([]apiv1.APIOption, error) {
	opts := append(slices.Clone(base),
		apiv1.WithRunDirs(stores.Paths.LogDir, stores.Paths.ArtifactDir),
		apiv1.WithBaseConfigFallback(stores.BaseConfigFallback()...),
		apiv1.WithArtifactRepository(stores.ArtifactRepository),
		apiv1.WithSchedulerStateStore(stores.SchedulerStateStore),
		apiv1.WithBackfillStore(stores.BackfillStore),
		apiv1.WithPeriodStore(stores.PeriodStore),
		apiv1.WithProfileStore(stores.ProfileStore(ctx)),
		apiv1.WithSecretStore(stores.SecretStore(ctx)),
		apiv1.WithViewStore(stores.ViewStore()),
	)
	inventories, err := stores.CachedInventoryStore()
	if err != nil {
		return nil, fmt.Errorf("open the inventory store: %w", err)
	}
	hostKeys, err := stores.HostKeyStore()
	if err != nil {
		return nil, fmt.Errorf("open the host key store: %w", err)
	}
	settings, err := stores.DAGSettingsStore()
	if err != nil {
		return nil, fmt.Errorf("open the DAG settings store: %w", err)
	}
	pins, err := stores.DAGPinStore()
	if err != nil {
		return nil, fmt.Errorf("open the DAG pin store: %w", err)
	}
	opts = append(opts,
		apiv1.WithInventoryStore(inventories),
		apiv1.WithHostKeyStore(hostKeys),
		apiv1.WithDAGSettingsStore(settings),
		apiv1.WithDAGPinStore(pins),
	)
	if cfg.EventStore.Enabled {
		events, err := fileeventstore.New(stores.Paths.EventStoreDir)
		if err != nil {
			return nil, fmt.Errorf("open the event store: %w", err)
		}
		opts = append(opts, apiv1.WithEventService(eventstore.New(events)))
	}
	return opts, nil
}

// namespaceSettingServices builds what serves a namespace's notification routes,
// incident policies, base config, and wiki.
type namespaceSettingServices struct {
	// notifications builds a notification service on a namespace's stores,
	// or is nil when the server serves no notification routes.
	notifications func(notification.Store, *persis.DAGRepository, *persis.DAGRunRepository, string) *notificationservice.Service
	// incidents builds an incident service on a namespace's store, or is nil
	// when the server serves no incident policies.
	incidents func(store incident.Store, namespaceID, namespaceName string) *incidentservice.Service
	publicURL func() string
	// wiki returns a namespace's wiki, or is nil when the server serves no
	// wiki.
	wiki func(namespace.Namespace) wiki.PageStore
	// missing reports whether a namespace is missing.
	missing func(context.Context, namespace.Namespace) (bool, error)
}

// options returns the options that give p's API the services of its own
// settings in place of the default namespace's. syncMode is what
// namespaceGitSyncMode returns for p.
func (s namespaceSettingServices) options(
	ctx context.Context,
	p namespace.Namespace,
	stores *persisfile.NamespaceStores,
	syncMode config.GitSyncConfig,
) []apiv1.APIOption {
	var opts []apiv1.APIOption
	// A store that fails to open leaves only its own paths unavailable, and
	// never falls back to the default namespace's service.
	if s.notifications != nil {
		var notifications apiv1.NotificationService
		if store, err := stores.NotificationStore(); err != nil {
			logger.Warn(ctx, "Failed to open a namespace's notification store", tag.Name(p.Name), tag.Error(err))
		} else {
			svc := s.notifications(store, stores.DAGRepository, stores.DAGRunRepository, p.Name)
			svc.SetPublicURLResolver(s.publicURL)
			notifications = svc
		}
		opts = append(opts, apiv1.WithNotificationService(notifications))
	}
	if s.incidents != nil {
		var incidents apiv1.IncidentService
		if store, err := stores.IncidentStore(); err != nil {
			logger.Warn(ctx, "Failed to open a namespace's incident store", tag.Name(p.Name), tag.Error(err))
		} else {
			svc := s.incidents(store, p.ID, p.Name)
			svc.SetPublicURLResolver(s.publicURL)
			incidents = svc
		}
		opts = append(opts, apiv1.WithIncidentService(incidents))
	}
	opts = append(opts, apiv1.WithBaseConfigStore(namespaceBaseConfigStore(p, stores, s.missing, syncMode)))
	var pages wiki.PageStore
	if s.wiki != nil {
		pages = s.wiki(p)
	}
	return append(opts, apiv1.WithWikiStore(pages))
}

// namespaceBaseConfigStore returns the base config of p, a namespace other than
// the default one, or nil when p has none. missing reports whether p is a
// missing namespace. The base config is read-only when syncMode is, since git
// sync owns the file then.
func namespaceBaseConfigStore(
	p namespace.Namespace,
	stores *persisfile.NamespaceStores,
	missing func(context.Context, namespace.Namespace) (bool, error),
	syncMode config.GitSyncConfig,
) dagsettings.BaseConfigStore {
	file := stores.BaseConfig()
	if file == "" {
		return nil
	}
	return &namespaceBaseConfig{
		namespace: p,
		file:      file,
		// Base config edits change every DAG of the namespace, so they signal
		// the scheduler on other hosts as DAG edits do.
		onChange: filedag.NewChangeMarker(stores.DAGChangeMarkerPath()).Bump,
		missing:  missing,
		locks:    stores.DAGRepository.WithFileLocks,
		readOnly: syncMode.Enabled && !syncMode.PushEnabled,
	}
}

// namespaceMissing returns what reports whether a namespace is missing, by the
// state that lifecycle gives it. Without lifecycle, no namespace is missing.
func namespaceMissing(lifecycle apiv1.NamespaceLifecycle) func(context.Context, namespace.Namespace) (bool, error) {
	return func(ctx context.Context, p namespace.Namespace) (bool, error) {
		if lifecycle == nil {
			return false, nil
		}
		state, err := lifecycle.State(ctx, p)
		return state == api.NamespaceStateMissing, err
	}
}

// baseConfigFileMode is the mode of a namespace's base.yaml, as of the
// default namespace's.
const baseConfigFileMode = 0o600

// namespaceBaseConfig is a namespace's base.yaml in its DAG directory. A read
// never makes that directory. A write makes it for a namespace whose DAGs all
// run in place, which may lack it, and is refused for a missing namespace, so
// a write never brings a missing namespace back.
type namespaceBaseConfig struct {
	namespace namespace.Namespace
	file      string
	onChange  func(context.Context)
	missing   func(context.Context, namespace.Namespace) (bool, error)
	// locks orders writes of the file with git sync's.
	locks gitsync.DAGFileLocks
	// readOnly refuses every write.
	readOnly bool

	// mu serializes writes, which open the store each time, so each sees
	// the DAG directory as it is.
	mu sync.Mutex
}

func (b *namespaceBaseConfig) GetSpec(_ context.Context) (string, error) {
	data, err := fileutil.ReadFile(b.file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the base config: %w", err)
	}
	return string(data), nil
}

func (b *namespaceBaseConfig) UpdateSpec(ctx context.Context, spec []byte) error {
	if b.readOnly {
		return &apiv1.Error{
			HTTPStatus: http.StatusForbidden,
			Code:       api.ErrorCodeForbidden,
			Message:    "Base config changes disabled: Git sync is in read-only mode (pushEnabled: false)",
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	dir := filepath.Dir(b.file)
	_, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		missing, err := b.missing(ctx, b.namespace)
		if err != nil {
			return err
		}
		if missing {
			return &apiv1.Error{
				HTTPStatus: http.StatusConflict,
				Code:       api.ErrorCodeBadRequest,
				Message:    fmt.Sprintf("namespace %s is missing: its DAG directory does not exist", b.namespace.Name),
			}
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("make the DAG directory: %w", err)
		}
	case err != nil:
		return fmt.Errorf("check the DAG directory: %w", err)
	}
	// The write makes no directory, so a DAG directory removed since the
	// check, as by a namespace delete, stays removed and the write fails.
	err = b.locks(ctx, []string{b.file}, func() error {
		return fileutil.WriteFileAtomic(b.file, spec, baseConfigFileMode)
	})
	if err != nil {
		return fmt.Errorf("write the base config: %w", err)
	}
	b.onChange(ctx)
	return nil
}

// namespaceBackoff returns the part of backoff that holds the restart backoff
// of p. It returns nil when backoff keeps no namespace apart, so a namespace's
// API never reports the default namespace's backoff.
func namespaceBackoff(backoff schedulerstate.RestartBackoffStore, p namespace.Namespace) schedulerstate.RestartBackoffStore {
	perNamespace, ok := backoff.(interface {
		ForNamespace(id string) schedulerstate.RestartBackoffStore
	})
	if !ok {
		return nil
	}
	return perNamespace.ForNamespace(p.ID)
}

// namespaceRunManager returns the manager of the runs of p, or of the library
// DAGs that run in p when library is set.
func namespaceRunManager(cfg *config.Config, p namespace.Namespace, stores *persisfile.NamespaceStores, library bool) runtime.Manager {
	opts := []runtime.ManagerOption{runtime.WithManagerNamespace(p)}
	if library {
		opts = append(opts, runtime.WithManagerLibrary())
	}
	return runtime.NewManager(stores.DAGRunRepository, stores.ProcRepository, cfg, opts...)
}

// namespaceCoordinator returns cc addressing the runs of p's own DAGs, or of
// the library DAGs that run in p when library is set, so the runs that p's
// API sends to workers, cancels, or reads are those.
func namespaceCoordinator(cc coordinator.Client, p namespace.Namespace, library bool) coordinator.Client {
	scope := dispatch.NamespaceScope{ID: p.ID, Library: library}
	if isDefaultNamespace(p) {
		// The default namespace is addressed by no ID.
		scope.ID = ""
	}
	return coordinator.InNamespace(cc, scope)
}
