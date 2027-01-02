// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/connection/broker"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
)

// namespaceSyncs runs the git sync of each namespace other than the default
// one, and git_sync. It follows the store cache:
//
//	namespace's stores open    -> read its git sync settings; when enabled,
//	                            start its service in the background
//	namespace's stores go      -> stop its service and wait for its pull,
//	  (dropped, deleting)       before the cache records the release
//
// git_sync leaves out what the namespaces sync, so it refuses to pull or
// write, and does not start, while the settings of a namespace are unknown.
// A namespace whose settings conflict with git_sync's does not run, and
// git_sync does not leave its path out.
type namespaceSyncs struct {
	ctx context.Context
	cfg *config.Config
	// stores is the cache whose changes namespaceSyncs follows.
	stores *persisfile.NamespaceStoreCache
	// defaultStore opens the default namespace's git sync settings, which a
	// save keeps git_sync's in when config.yaml does not set them.
	defaultStore func() (*store.GitSyncStore, error)
	// global is git_sync's service to start, or nil.
	global gitsync.Service
	// gitSyncService is git_sync's service, or nil, whose operation in
	// flight a save waits for before the namespace's sync starts on paths
	// that operation may still use.
	gitSyncService gitsync.Service

	mu sync.Mutex
	// running holds the sync of each namespace whose stores are open, by
	// namespace ID, also when it has no git sync. mu guards it.
	running map[string]*namespaceSync
	// settings holds the git sync settings last read of each registered
	// namespace, by namespace ID, kept while its stores are not open or it is
	// marked deleting, so git_sync keeps leaving its path out. mu guards it.
	settings map[string]*gitsync.Config
	// names holds the name of each registered namespace, by namespace ID. mu
	// guards it.
	names map[string]string
	// blocked holds the IDs of the namespaces whose settings conflict with
	// gitSync and do not run. mu guards it.
	blocked map[string]bool
	// gitSync holds git_sync's settings as this server runs them: those of
	// config.yaml, or those the default namespace kept when this server
	// started, then each save. mu guards it.
	gitSync *gitsync.Config
	// saves lets one settings change at a time pass its checks, so no two
	// changes conflict unseen. heard holds it while it reads and applies a
	// namespace's settings.
	saves sync.Mutex
	// onSave is called for each namespace whose settings a save applied, or
	// is nil.
	onSave func(namespace.Namespace)
	// onGitSyncSave is called with git_sync's settings that a save applied,
	// or is nil.
	onGitSyncSave func(*gitsync.Config)
	// connections and tokens hand out the tokens of the GitHub connections
	// that git syncs authenticate with. Both are nil while the server holds
	// no connections.
	connections connection.Store
	tokens      broker.Source
	// onRelease is called with the IDs of the items whose files git_sync
	// removed from the default namespace when a save handed their path to
	// ns, or is nil.
	onRelease func(ctx context.Context, ns namespace.Namespace, removed []string)
	// known reports that settings have been read of every namespace not
	// marked deleting, and globalStarted that git_sync has started. mu
	// guards them.
	known         bool
	globalStarted bool
	// stopped reports that stop was called, and retrying that a retry is
	// due. mu guards them. quit closes on stop.
	stopped  bool
	retrying bool
	quit     chan struct{}
	// synced closes once stop has ended every namespace's sync.
	synced chan struct{}
	// cancel ends ctx, which the syncs and retries run with, on stop.
	cancel context.CancelFunc
	// starts runs git_sync's start and the retries, and draining the
	// stops of the syncs heard drops.
	starts   sync.WaitGroup
	draining sync.WaitGroup
}

// namespaceSync is the git sync of one namespace.
//
// ops is held shared by each API call to svc, and exclusively while svc
// stops or is replaced, so no call runs on a stopped service and two
// services never work on the clone at once. A write to svc, err, cancel,
// or stopped of a sync in running holds ops and mu.
type namespaceSync struct {
	stores *persisfile.NamespaceStores
	ops    sync.RWMutex
	// svc is nil when the namespace's git sync does not run.
	svc gitsync.Service
	// err says why an enabled git sync does not run, or is nil.
	err    error
	cancel context.CancelFunc
	// start runs the service's start, whose first pull may take long.
	start sync.WaitGroup
	// stopped reports that the sync has stopped for good.
	stopped bool
}

// newNamespaceSyncs returns the git syncs of the namespaces that stores
// holds, with gitSync as git_sync's settings, which a save keeps in the
// store that defaultStore opens. follow starts them.
func newNamespaceSyncs(ctx context.Context, cfg *config.Config, stores *persisfile.NamespaceStoreCache, gitSync *gitsync.Config, defaultStore func() (*store.GitSyncStore, error)) *namespaceSyncs {
	ctx, cancel := context.WithCancel(ctx)
	return &namespaceSyncs{
		ctx:          ctx,
		cancel:       cancel,
		cfg:          cfg,
		stores:       stores,
		defaultStore: defaultStore,
		running:      make(map[string]*namespaceSync),
		settings:     make(map[string]*gitsync.Config),
		names:        make(map[string]string),
		blocked:      make(map[string]bool),
		gitSync:      gitSync,
		quit:         make(chan struct{}),
		synced:       make(chan struct{}),
	}
}

// tokenSource returns the tokens that a git sync of namespace authenticates
// with: those of the namespace's GitHub connection that it names. It is nil
// while the server holds no connections.
func (p *namespaceSyncs) tokenSource(namespace string) gitsync.TokenSource {
	if p.connections == nil || p.tokens == nil {
		return nil
	}
	return gitsync.ConnectionTokens(p.connections, p.tokens, namespace)
}

// follow starts following the store cache. global is git_sync's service,
// or nil, whose auto sync it starts once the namespaces are known.
func (p *namespaceSyncs) follow(global gitsync.Service) {
	p.global = global
	p.stores.OnChange(p.heard)
}

// errSettingsUnknown reports that the git sync settings of a namespace have
// not been read.
var errSettingsUnknown = errors.New("the git sync settings of a namespace have not been read yet")

// excluded returns the paths that git_sync, with settings global, leaves
// out.
func (p *namespaceSyncs) excluded(global *gitsync.Config) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.known {
		return nil, errSettingsUnknown
	}
	namespaces := make([]*gitsync.Config, 0, len(p.settings))
	for id, settings := range p.settings {
		// git_sync keeps the paths of a namespace in conflict, as it did
		// before the namespace had them.
		if !p.blocked[id] {
			namespaces = append(namespaces, settings)
		}
	}
	return gitsync.ExcludedPaths(p.cfg, global, namespaces), nil
}

// heard follows namespaces, the registry's content. It returns once the
// syncs of the namespaces whose stores the cache no longer holds have
// stopped.
func (p *namespaceSyncs) heard(namespaces []namespace.Namespace) {
	live := make(map[string]namespace.Namespace, len(namespaces))
	for _, ns := range namespaces {
		if !ns.Deleting && !strings.EqualFold(ns.Name, namespace.DefaultName) {
			live[ns.ID] = ns
		}
	}

	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		// The release is recorded once heard returns, so it waits until
		// stop has ended every sync.
		<-p.synced
		return
	}
	var gone []*namespaceSync
	for id, running := range p.running {
		stores, ok := p.stores.Get(id)
		if _, wanted := live[id]; !wanted || !ok || stores != running.stores {
			gone = append(gone, running)
			delete(p.running, id)
		}
	}
	// stop waits for these too, so a shutdown during the release does not
	// end before their pulls do.
	p.draining.Add(len(gone))
	// A namespace marked deleting keeps its path out of git_sync until it
	// leaves the registry, so neither the delete nor a refused one lets
	// git_sync copy its files.
	clear(p.names)
	for _, ns := range namespaces {
		p.names[ns.ID] = ns.Name
	}
	for id := range p.settings {
		if _, registered := p.names[id]; !registered {
			delete(p.settings, id)
			delete(p.blocked, id)
		}
	}
	p.mu.Unlock()
	for _, running := range gone {
		running.stop()
		p.draining.Done()
	}

	// The registry always lists the default namespace, so an empty list is
	// one the cache could not read. A namespace marked deleting whose
	// settings were never read, as after a restart, is unknown until it
	// leaves the registry or its delete is refused.
	unknown := len(namespaces) == 0
	retry := false
	p.mu.Lock()
	for _, ns := range namespaces {
		if _, read := p.settings[ns.ID]; ns.Deleting && !read {
			unknown = true
		}
		// git_sync waits while the settings of a namespace new to it load.
		if _, read := p.settings[ns.ID]; !read && !strings.EqualFold(ns.Name, namespace.DefaultName) {
			p.known = false
		}
	}
	p.mu.Unlock()
	// In name order, so of two namespaces whose settings conflict, the same
	// one runs at each start.
	for _, ns := range slices.SortedFunc(maps.Values(live), func(a, b namespace.Namespace) int {
		return strings.Compare(a.Name, b.Name)
	}) {
		id := ns.ID
		stores, ok := p.stores.Get(id)
		if !ok {
			p.mu.Lock()
			_, read := p.settings[id]
			p.mu.Unlock()
			unknown = unknown || !read
			continue
		}
		p.mu.Lock()
		_, known := p.running[id]
		p.mu.Unlock()
		if known {
			continue
		}
		// A save waits while the settings are read and applied, so the
		// sync never runs with settings older than those saved.
		p.saves.Lock()
		settings, err := p.read(stores)
		if err != nil {
			logger.Warn(p.ctx, "Failed to read the git sync settings of a namespace",
				slog.String("namespace", ns.Name), tag.Error(err))
		}
		p.mu.Lock()
		if p.stopped {
			p.mu.Unlock()
			p.saves.Unlock()
			<-p.synced
			return
		}
		if settings == nil && err != nil {
			// The settings are read again on the next retry; until then,
			// the ones read last still apply.
			_, read := p.settings[id]
			unknown = unknown || !read
			retry = true
			p.mu.Unlock()
			p.saves.Unlock()
			continue
		}
		p.settings[id] = settings
		running := &namespaceSync{stores: stores, cancel: func() {}}
		p.running[id] = running
		p.applyLocked(ns, running, settings, err, false)
		p.mu.Unlock()
		p.saves.Unlock()
	}

	p.mu.Lock()
	p.known = !unknown
	p.mu.Unlock()
	if unknown || retry {
		p.retryLater()
	}
	if unknown {
		return
	}
	p.startGlobal()
}

// readRetry is the wait before the settings that could not be read, or
// the stores that did not open, are tried again.
const readRetry = 30 * time.Second

// retryLater follows the cache again after readRetry.
func (p *namespaceSyncs) retryLater() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped || p.retrying {
		return
	}
	p.retrying = true
	p.starts.Go(func() {
		select {
		case <-p.ctx.Done():
		case <-p.quit:
		case <-time.After(readRetry):
			p.mu.Lock()
			p.retrying = false
			p.mu.Unlock()
			if err := p.stores.Refresh(p.ctx); err != nil {
				logger.Warn(p.ctx, "Failed to read the namespace registry", tag.Error(err))
				p.retryLater()
			}
		}
	})
}

// read returns the git sync settings of the namespace whose stores are
// stores, or nil when it has none.
func (p *namespaceSyncs) read(stores *persisfile.NamespaceStores) (*gitsync.Config, error) {
	store, err := stores.GitSyncStore()
	if err != nil {
		return nil, err
	}
	return store.Get(p.ctx)
}

// errUndecryptable says why settings whose credentials did not decrypt do
// not run.
var errUndecryptable = errors.New("its credentials cannot be decrypted with this server's key; an admin sets them again in the namespace's git sync settings")

// applyLocked starts the sync of ns with settings, which read failed to
// decrypt when readErr is set, unless they are off or cannot run, and with
// a pull at once when pull is set. The caller holds mu, and ops of running
// unless running is not in running yet.
func (p *namespaceSyncs) applyLocked(ns namespace.Namespace, running *namespaceSync, settings *gitsync.Config, readErr error, pull bool) {
	delete(p.blocked, ns.ID)
	if settings == nil || !settings.Enabled {
		return
	}
	// Another namespace's settings conflict only when servers sharing the
	// data directory saved them at once; the namespace read first keeps its
	// path.
	others := make(map[string]*gitsync.Config, len(p.settings))
	for id, other := range p.settings {
		if id != ns.ID && !p.blocked[id] {
			others[p.names[id]] = other
		}
	}
	if conflict := gitsync.CheckNamespaceSync(p.gitSync, ns.Name, settings, others); conflict != nil {
		// As when git_sync was turned on in config.yaml after the
		// namespace's settings were saved.
		p.blocked[ns.ID] = true
		running.err = conflict
		logger.Error(p.ctx, "Not starting the git sync of a namespace whose settings conflict with git_sync's or another namespace's",
			slog.String("namespace", ns.Name), tag.Error(conflict))
		return
	}
	if readErr != nil {
		// They still name the paths git_sync leaves out.
		running.err = errUndecryptable
		return
	}
	p.startLocked(ns, running, settings, pull)
}

// startLocked starts the sync of ns in the background, with a pull at
// once when pull is set. The caller holds mu.
func (p *namespaceSyncs) startLocked(ns namespace.Namespace, running *namespaceSync, settings *gitsync.Config, pull bool) {
	// A missing DAG directory, such as one on a volume not mounted, is
	// not made again by a pull.
	if _, err := os.Stat(running.stores.Paths.DAGsDir); err != nil {
		logger.Warn(p.ctx, "Not starting the git sync of a namespace whose DAG directory is missing",
			slog.String("namespace", ns.Name), tag.Error(err))
		running.err = errDAGDirMissing
		return
	}
	opts := []gitsync.ServiceOption{
		gitsync.WithBaseConfig(),
		gitsync.WithDAGFileLocks(running.stores.DAGRepository.WithFileLocks),
		gitsync.WithDAGData(running.stores.DAGRepository),
	}
	if inventories, err := running.stores.InventoryStore(); err == nil {
		opts = append(opts, gitsync.WithInventories(inventories))
	} else {
		logger.Warn(p.ctx, "Failed to open the node inventories of a namespace for git sync",
			slog.String("namespace", ns.Name), tag.Error(err))
	}
	// The clone and sync state live in the namespace's state directory, and
	// the files go to its DAG directory, whose wiki is its wiki/ folder
	// and whose base config is its base.yaml.
	paths := running.stores.Paths
	opts = append(opts, gitsync.WithTokenSource(p.tokenSource(ns.Name)))
	running.svc = gitsync.NewService(settings, paths.DAGsDir, "", "", paths.StateDir, opts...)
	ctx, cancel := context.WithCancel(p.ctx)
	running.cancel = cancel
	svc := running.svc
	running.start.Go(func() {
		// Start pulls itself when the settings say so. The pull records
		// its outcome in the status.
		if pull && !settings.AutoSync.OnStartup {
			_, _ = svc.Pull(ctx)
		}
		if err := svc.Start(ctx); err != nil {
			logger.Error(ctx, "Failed to start the git sync of a namespace",
				slog.String("namespace", ns.Name), tag.Error(err))
		}
	})
}

// startGlobal starts git_sync's auto sync once, when its settings turn
// it on.
func (p *namespaceSyncs) startGlobal() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.global == nil || p.globalStarted || p.stopped {
		return
	}
	p.globalStarted = true
	p.startAutoSyncLocked()
}

// startAutoSyncLocked starts git_sync's auto sync in the background, when
// its settings turn it on. The caller holds mu.
func (p *namespaceSyncs) startAutoSyncLocked() {
	if !autoStarts(p.gitSync) {
		return
	}
	svc := p.global
	p.starts.Go(func() {
		if err := svc.Start(p.ctx); err != nil {
			logger.Error(p.ctx, "Failed to start git sync auto-sync", tag.Error(err))
		}
	})
}

// stop stops every sync, git_sync included, and waits until the namespaces'
// syncs have stopped, and git_sync for at most stopWait.
func (p *namespaceSyncs) stop() {
	// A pull in flight, git_sync's startup pull included, ends at once.
	p.cancel()
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	close(p.quit)
	p.stopped = true
	running := make([]*namespaceSync, 0, len(p.running))
	for _, r := range p.running {
		running = append(running, r)
	}
	clear(p.running)
	p.mu.Unlock()
	// The namespaces' pulls are waited for in full: the server unregisters
	// only after stop returns, and a delete must not overlap their writes.
	for _, r := range running {
		r.stop()
	}
	p.draining.Wait()
	close(p.synced)

	// git_sync's startup pull and loop, and a retry following the cache,
	// touch no namespace, so a pull stalled where it does not heed its
	// context, as in an SSH handshake, holds shutdown at most stopWait.
	done := make(chan struct{})
	go func() {
		if p.global != nil {
			_ = p.global.Stop()
		}
		p.starts.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(stopWait):
		logger.Warn(p.ctx, "Git sync did not stop in time; stopping without it")
	}
}

// stopWait bounds how long stop waits for git_sync.
const stopWait = 10 * time.Second

// errDAGDirMissing says why a sync whose DAG directory is missing does not
// run.
var errDAGDirMissing = errors.New("its DAG directory is missing; once the directory is back, an admin saves the namespace's git sync settings again, or the server restarts")

// stop stops the sync for good, once the API calls in flight have ended,
// and waits for its start and auto-sync loop to end.
func (s *namespaceSync) stop() {
	s.ops.Lock()
	defer s.ops.Unlock()
	s.stopped = true
	s.halt()
}

// halt stops the service and waits for its start and auto-sync loop to
// end. The caller holds ops.
func (s *namespaceSync) halt() {
	s.cancel()
	s.start.Wait()
	if s.svc != nil {
		_ = s.svc.Stop()
	}
}

// errSettingsNotKnown refuses a change of git sync settings while the
// settings of some namespace have not been read, since the change might
// conflict with them.
var errSettingsNotKnown = &apiv1.Error{
	HTTPStatus: http.StatusServiceUnavailable,
	Code:       api.ErrorCodeInternalError,
	Message:    "the git sync settings of every namespace have not been read yet; retry in a few seconds, and see the server log if this persists",
}

// errSyncUnready is the error for a call to the git sync of ns before its
// stores are open and its settings read.
func errSyncUnready(ns namespace.Namespace) *apiv1.Error {
	return &apiv1.Error{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       api.ErrorCodeInternalError,
		Message: fmt.Sprintf("the git sync settings of namespace %s have not been read yet; retry in a few seconds, and see the server log if this persists",
			ns.Name),
	}
}

// lookup returns the sync of ns while its stores are open and its
// settings read.
func (p *namespaceSyncs) lookup(ns namespace.Namespace) (*namespaceSync, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if running, ok := p.running[ns.ID]; ok {
		return running, nil
	}
	return nil, errSyncUnready(ns)
}

// settingsOf returns a copy of the git sync settings of ns, empty when it
// has none.
func (p *namespaceSyncs) settingsOf(ns namespace.Namespace) *gitsync.Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	if settings := p.settings[ns.ID]; settings != nil {
		copied := *settings
		return &copied
	}
	return &gitsync.Config{}
}

// save applies update to the stored git sync settings of ns, read afresh
// so that what another server saved is kept, saves the result, and applies
// it on this server, returning it: it stops the namespace's sync, once the
// API calls in flight have ended, and starts it again with the result. A
// change of repository or branch removes the namespace's clone, which the
// next pull makes again from the new source; the sync state and the DAG
// files stay, so a local edit not yet published is kept. Settings that
// conflict with git_sync's or another namespace's are refused, and a save
// that fails changes nothing.
//
// A path that git_sync syncs goes to the namespace: git_sync removes its
// copies there from the default namespace, and a save that would lose their
// unpublished edits is refused. The returned warnings name the copies
// that could not be removed.
func (p *namespaceSyncs) save(ctx context.Context, ns namespace.Namespace, update func(*gitsync.Config) error) (*gitsync.Config, []string, error) {
	p.saves.Lock()
	defer p.saves.Unlock()

	p.mu.Lock()
	running, open := p.running[ns.ID]
	known, global, previous := p.known, p.gitSync, p.settings[ns.ID]
	// The settings git_sync leaves the paths of out now: none for a namespace
	// in conflict.
	held := previous
	if p.blocked[ns.ID] {
		held = nil
	}
	others := make(map[string]*gitsync.Config, len(p.settings))
	for id, other := range p.settings {
		if id != ns.ID {
			others[p.names[id]] = other
		}
	}
	p.mu.Unlock()
	if !open {
		return nil, nil, errSyncUnready(ns)
	}
	if !known {
		return nil, nil, errSettingsNotKnown
	}
	store, err := running.stores.GitSyncStore()
	if err != nil {
		return nil, nil, fmt.Errorf("open the git sync settings of namespace %s: %w", ns.Name, err)
	}

	// The release of the namespace's stores, before a delete removes its
	// state directory, waits for ops, so no settings are written after it.
	running.ops.Lock()
	defer running.ops.Unlock()
	if running.stopped {
		return nil, nil, errSyncUnready(ns)
	}
	// Servers sharing the data directory take turns from the read of the
	// stored settings to their save, so of two saves at once the later one
	// starts from the earlier one's result.
	lock, err := lockSettings(ctx, p.cfg.Paths.DataDir)
	if err != nil {
		return nil, nil, fmt.Errorf("the settings did not change: lock the git sync settings of namespaces: %w", err)
	}
	unlock := sync.OnceFunc(func() { _ = lock.Unlock() })
	defer unlock()
	settings, err := store.Get(ctx)
	if settings == nil {
		if err != nil {
			return nil, nil, fmt.Errorf("the settings did not change: read the git sync settings of namespace %s: %w", ns.Name, err)
		}
		settings = &gitsync.Config{}
	}
	// A credential that does not decrypt is left empty, for update to set
	// it again.
	if err := update(settings); err != nil {
		return nil, nil, err
	}
	if err := gitsync.CheckNamespaceSync(global, ns.Name, settings, others); err != nil {
		return nil, nil, err
	}
	// Another server may have saved settings, of a namespace this server has
	// not heard of yet too, or of the default namespace, while it held the
	// lock.
	stored, err := p.stores.StoredGitSync(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("the settings did not change: %w", err)
	}
	var storedDefault *gitsync.Config
	if !global.FromConfigFile {
		if storedDefault, err = storedGitSync(ctx, p.defaultStore); err != nil {
			return nil, nil, fmt.Errorf("the settings did not change: %w", err)
		}
	}
	if err := gitsync.CheckNamespaceSync(storedDefault, ns.Name, settings, stored); err != nil {
		return nil, nil, err
	}

	undecryptable := errors.Is(running.err, errUndecryptable)
	running.halt()
	// A clone fetches only the branch it was made for, and refuses to reach
	// another repository than the one it was made from. It is set aside
	// until the settings are saved, so a save that fails keeps it.
	clone := namespaceClone(running.stores)
	aside, setAside := clone+".previous", false
	if previous == nil || previous.Repository != settings.Repository || previous.Branch != settings.Branch {
		err := fileutil.RemoveAll(aside)
		if err == nil {
			err = fileutil.Rename(clone, aside)
			setAside = err == nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			p.restart(ns, running, previous, undecryptable, false)
			return nil, nil, fmt.Errorf("the settings did not change: set aside the clone of namespace %s made from its previous repository or branch: %w",
				ns.Name, err)
		}
	}
	// commit stores the settings. They passed the check against git_sync's,
	// so each git_sync operation that starts from then on leaves their path
	// out.
	committed := false
	commit := func() error {
		if err := store.Save(ctx, settings); err != nil {
			return err
		}
		committed = true
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, registered := p.names[ns.ID]; registered {
			p.settings[ns.ID] = settings
		}
		delete(p.blocked, ns.ID)
		return nil
	}
	var warnings []string
	handoff := handoffPaths(p.cfg, global, held, settings)
	released := len(handoff) > 0 && p.gitSyncService != nil
	if released {
		// git_sync gives the paths up while none of its operations runs,
		// and removes its copies there before the namespace's first pull,
		// so no DAG is in both namespaces at once.
		var removed []string
		removed, err = p.gitSyncService.Release(ctx, handoff, commit)
		if len(removed) > 0 && p.onRelease != nil {
			p.onRelease(ctx, ns, removed)
		}
		if err != nil && committed {
			logger.Warn(ctx, "Failed to remove files of the default namespace whose path a namespace's git sync took over",
				slog.String("namespace", ns.Name), tag.Error(err))
			warnings = append(warnings, fmt.Sprintf("the settings are saved, but these files that git_sync synced to the default namespace could not be removed: %v; delete them, or retry: the next git_sync pull removes those not edited", err))
			err = nil
		}
		quoted := make([]string, len(handoff))
		for i, handed := range handoff {
			quoted[i] = strconv.Quote(handed)
		}
		if unpublished, ok := errors.AsType[*gitsync.UnpublishedEditsError](err); ok {
			err = &apiv1.Error{
				HTTPStatus: http.StatusConflict,
				Code:       api.ErrorCodeConflict,
				Message: fmt.Sprintf("the default namespace has unpublished edits to files under %s that git_sync syncs: %s; publish or discard them, then save",
					strings.Join(quoted, " and "), strings.Join(unpublished.Items, ", ")),
			}
		} else if errors.Is(err, gitsync.ErrPullPending) {
			err = &apiv1.Error{
				HTTPStatus: http.StatusConflict,
				Code:       api.ErrorCodeConflict,
				Message: fmt.Sprintf("the default namespace's git sync cannot hand %s over to namespace %s yet: %v",
					strings.Join(quoted, " and "), ns.Name, err),
			}
		}
	} else {
		err = commit()
	}
	unlock()
	if err != nil {
		if setAside {
			if renameErr := fileutil.Rename(aside, clone); renameErr != nil {
				// The next pull clones the repository again.
				logger.Warn(ctx, "Failed to restore the clone of a namespace's git sync",
					slog.String("namespace", ns.Name), tag.Error(renameErr))
			}
		}
		p.restart(ns, running, previous, undecryptable, false)
		return nil, nil, err
	}
	if setAside {
		if err := fileutil.RemoveAll(aside); err != nil {
			// The next change of repository or branch removes it.
			logger.Warn(ctx, "Failed to remove the previous clone of a namespace's git sync",
				slog.String("namespace", ns.Name), tag.Error(err))
		}
	}
	if !released && p.gitSyncService != nil {
		// git_sync fixes the paths it leaves out for the whole of each
		// operation, so one in flight may still use a path the settings
		// now claim. Reading its settings waits for that operation to end.
		_, _ = p.gitSyncService.GetConfig(ctx)
	}
	// The namespace brings back at once the DAGs that git_sync handed over.
	p.restart(ns, running, settings, false, released)
	if p.onSave != nil {
		p.onSave(ns)
	}
	saved := *settings
	return &saved, warnings, nil
}

// handoffPaths returns the paths, relative to the repository's root, whose
// files git_sync, with settings global, hands to a namespace whose settings
// change from held, those git_sync leaves the paths of out now, to
// settings: those of the namespace's path that git_sync leaves out for
// settings and not yet for held, none while git_sync is off. git_sync
// leaves the namespace's inventory file out too, but its copy there, never a
// DAG the namespace would import, stays.
func handoffPaths(cfg *config.Config, global, held, settings *gitsync.Config) []string {
	if global == nil || !global.Enabled {
		return nil
	}
	base := gitsync.ExcludedPaths(cfg, global, []*gitsync.Config{held})
	dags := *settings
	dags.InventoryPath = ""
	var paths []string
	for _, excluded := range gitsync.ExcludedPaths(cfg, global, []*gitsync.Config{&dags}) {
		if !slices.Contains(base, excluded) {
			paths = append(paths, excluded)
		}
	}
	return paths
}

// settingsLockFile is the file in the data directory that servers sharing
// it lock while one reads, checks, and saves a namespace's git sync settings.
// It keeps its name, since servers of different releases that share the
// directory must take the same lock.
const settingsLockFile = "project-git-sync.lock"

// lockSettings waits, until ctx ends, for the lock of settingsLockFile in
// dataDir.
func lockSettings(ctx context.Context, dataDir string) (*fileutil.FileLock, error) {
	path := filepath.Join(dataDir, settingsLockFile)
	for {
		lock, err := fileutil.TryLockFile(ctx, path, 0o600)
		if !errors.Is(err, fileutil.ErrLocked) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// restart starts the sync of ns again with settings, whose credentials
// did not decrypt when undecryptable is set, and with a pull at once when
// pull is set. The caller holds ops of running, whose service has stopped.
func (p *namespaceSyncs) restart(ns namespace.Namespace, running *namespaceSync, settings *gitsync.Config, undecryptable, pull bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	running.svc, running.err, running.cancel = nil, nil, func() {}
	if p.stopped || p.running[ns.ID] != running {
		return
	}
	var readErr error
	if undecryptable {
		readErr = errUndecryptable
	}
	p.applyLocked(ns, running, settings, readErr, pull)
}

// errGitSyncFromConfig refuses a change through the API of git_sync's
// settings while config.yaml sets them.
var errGitSyncFromConfig = &apiv1.Error{
	HTTPStatus: http.StatusConflict,
	Code:       api.ErrorCodeConflict,
	Message:    "git_sync in the server's config.yaml or the DAGU_GITSYNC_* environment variables set the default namespace's git sync; change them there, or remove them to set it in the UI",
}

// saveGitSync applies update to git_sync's settings that the default
// namespace keeps, saves the result, and applies it to svc, git_sync's
// service, returning it, as saveDefaultGitSync does. Settings that the git
// sync of a namespace, other than one already in conflict, would conflict
// with are refused, as is any change while config.yaml sets git_sync's
// settings.
func (p *namespaceSyncs) saveGitSync(ctx context.Context, svc gitsync.Service, update func(*gitsync.Config) error) (*gitsync.Config, error) {
	p.saves.Lock()
	defer p.saves.Unlock()

	p.mu.Lock()
	known, previous := p.known, *p.gitSync
	namespaces := make(map[string]*gitsync.Config, len(p.settings))
	blocked := make(map[string]bool, len(p.blocked))
	for id, other := range p.settings {
		// A namespace already in conflict does not run, and stays so.
		if p.blocked[id] {
			blocked[p.names[id]] = true
		} else {
			namespaces[p.names[id]] = other
		}
	}
	p.mu.Unlock()
	if previous.FromConfigFile {
		return nil, errGitSyncFromConfig
	}
	saved, err := saveDefaultGitSync(ctx, svc, p.cfg.Paths.DataDir, p.defaultStore, update, func(settings *gitsync.Config) error {
		if settings.Enabled && !known {
			return errSettingsNotKnown
		}
		// Another server may have saved the settings of a namespace, of one
		// this server has not heard of yet too.
		stored, err := p.stores.StoredGitSync(ctx)
		if err != nil {
			return fmt.Errorf("the settings did not change: %w", err)
		}
		// This server runs its namespaces' settings until it hears of those
		// stored, so both count.
		for _, settingsOf := range []map[string]*gitsync.Config{namespaces, stored} {
			for _, name := range slices.Sorted(maps.Keys(settingsOf)) {
				if blocked[name] {
					continue
				}
				if err := gitsync.CheckNamespaceSync(settings, name, settingsOf[name], nil); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		p.restartAutoSync()
		return nil, err
	}
	p.mu.Lock()
	p.gitSync = saved
	p.mu.Unlock()
	p.restartAutoSync()
	if p.onGitSyncSave != nil {
		p.onGitSyncSave(saved)
	}
	result := *saved
	return &result, nil
}

// saveDefaultGitSync applies update to git_sync's settings that the
// default namespace keeps in the store that open opens, read afresh so that
// what another server saved is kept, and lets check, unless nil, refuse
// the result. It stops the auto sync of svc, git_sync's service, saves the
// result, and then applies it to svc, returning it. A change of repository
// or branch removes git_sync's clone, which the next pull makes again.
// Servers sharing dataDir take turns. A save that fails changes nothing,
// and the caller starts the auto sync again either way.
func saveDefaultGitSync(ctx context.Context, svc gitsync.Service, dataDir string,
	open func() (*store.GitSyncStore, error), update, check func(*gitsync.Config) error) (*gitsync.Config, error) {
	store, err := open()
	if err != nil {
		return nil, fmt.Errorf("the settings did not change: open the git sync settings of the default namespace: %w", err)
	}
	lock, err := lockSettings(ctx, dataDir)
	if err != nil {
		return nil, fmt.Errorf("the settings did not change: lock the git sync settings: %w", err)
	}
	defer func() { _ = lock.Unlock() }()
	settings, err := store.Get(ctx)
	if settings == nil {
		if err != nil {
			return nil, fmt.Errorf("the settings did not change: read the git sync settings of the default namespace: %w", err)
		}
		settings = &gitsync.Config{}
	}
	stored := *settings
	// A credential that does not decrypt is left empty, for update to set
	// it again.
	if err := update(settings); err != nil {
		return nil, err
	}
	if check != nil {
		if err := check(settings); err != nil {
			return nil, err
		}
	}

	// An operation in flight ends first, as it holds the service's
	// settings. The settings are saved before svc runs them, so that a
	// save that fails leaves the clone and the DAG files alone.
	_ = svc.Stop()
	if err := store.Save(ctx, settings); err != nil {
		return nil, fmt.Errorf("the settings did not change: save the git sync settings of the default namespace: %w", err)
	}
	if err := svc.UpdateConfig(ctx, settings); err != nil {
		// svc still runs the settings it ran, which stay. A credential
		// that did not decrypt is lost, as this server could not use it.
		if err := store.Save(ctx, &stored); err != nil {
			logger.Warn(ctx, "Failed to restore the git sync settings of the default namespace", tag.Error(err))
		}
		return nil, fmt.Errorf("the settings did not change: %w", err)
	}
	saved := *settings
	return &saved, nil
}

// storedGitSync returns git_sync's settings that the default namespace keeps
// in the store that open opens: empty when there are none, and without the
// credentials that do not decrypt. Settings that cannot be read are an
// error, as running without them would lift their read-only mode.
func storedGitSync(ctx context.Context, open func() (*store.GitSyncStore, error)) (*gitsync.Config, error) {
	gitSyncStore, err := open()
	if err != nil {
		return nil, fmt.Errorf("open the git sync settings of the default namespace: %w", err)
	}
	settings, err := gitSyncStore.Get(ctx)
	if settings == nil {
		if err != nil {
			return nil, fmt.Errorf("read the git sync settings of the default namespace: %w", err)
		}
		return &gitsync.Config{}, nil
	}
	if err != nil {
		logger.Error(ctx, "Failed to decrypt the git sync credentials of the default namespace; an admin sets them again in its git sync settings",
			tag.Error(err))
	}
	return settings, nil
}

// autoStarts reports whether git_sync's service starts with settings cfg,
// to pull and to schedule pulls as they say. Settings that the UI sets,
// as a namespace's, start it whenever git sync is on; git_sync in
// config.yaml, only with auto_sync.
func autoStarts(cfg *gitsync.Config) bool {
	return cfg.Enabled && (cfg.AutoSync.Enabled || !cfg.FromConfigFile)
}

// restartAutoSync starts git_sync's auto sync again with its settings,
// once it has started, when they turn it on.
func (p *namespaceSyncs) restartAutoSync() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.globalStarted && !p.stopped {
		p.startAutoSyncLocked()
	}
}

// namespaceClone returns where the git sync of the namespace whose stores are
// stores keeps its clone: where gitsync.NewService keeps it in the state
// directory that startLocked gives it.
func namespaceClone(stores *persisfile.NamespaceStores) string {
	return filepath.Join(stores.Paths.StateDir, "gitsync", "repo")
}
