// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// projectSyncs runs the git sync of each project other than the default
// one, and git_sync, while projects are on. It follows the store cache:
//
//	project's stores open    -> read its git sync settings; when enabled,
//	                            start its service in the background
//	project's stores go      -> stop its service and wait for its pull,
//	  (dropped, deleting)       before the cache records the release
//
// git_sync leaves out what the projects sync, so it refuses to pull or
// write, and does not start, while the settings of a project are unknown.
type projectSyncs struct {
	ctx context.Context
	cfg *config.Config
	// stores is the cache whose changes projectSyncs follows.
	stores *persisfile.ProjectStoreCache
	// global is git_sync's service, or nil.
	global gitsync.Service

	mu sync.Mutex
	// running holds the sync of each project whose stores are open, by
	// project ID, also when it has no git sync. mu guards it.
	running map[string]*projectSync
	// settings holds the git sync settings last read of each registered
	// project, by project ID, kept while its stores are not open or it is
	// marked deleting, so git_sync keeps leaving its path out. mu guards it.
	settings map[string]*gitsync.Config
	// known reports that settings have been read of every project not
	// marked deleting, and globalStarted that git_sync has started. mu
	// guards them.
	known         bool
	globalStarted bool
	// stopped reports that stop was called, and retrying that a retry is
	// due. mu guards them. quit closes on stop.
	stopped  bool
	retrying bool
	quit     chan struct{}
	// synced closes once stop has ended every project's sync.
	synced chan struct{}
	// cancel ends ctx, which the syncs and retries run with, on stop.
	cancel context.CancelFunc
	// starts runs git_sync's start and the retries, and draining the
	// stops of the syncs heard drops.
	starts   sync.WaitGroup
	draining sync.WaitGroup
}

// projectSync is the git sync of one project.
type projectSync struct {
	stores *persisfile.ProjectStores
	// svc is nil when the project has no enabled git sync.
	svc    gitsync.Service
	cancel context.CancelFunc
	// start runs the service's start, whose first pull may take long.
	start sync.WaitGroup
}

// newProjectSyncs returns the git syncs of the projects that stores
// holds. follow starts them.
func newProjectSyncs(ctx context.Context, cfg *config.Config, stores *persisfile.ProjectStoreCache) *projectSyncs {
	ctx, cancel := context.WithCancel(ctx)
	return &projectSyncs{
		ctx:      ctx,
		cancel:   cancel,
		cfg:      cfg,
		stores:   stores,
		running:  make(map[string]*projectSync),
		settings: make(map[string]*gitsync.Config),
		quit:     make(chan struct{}),
		synced:   make(chan struct{}),
	}
}

// follow starts following the store cache. global is git_sync's service,
// or nil, which it starts once the projects are known.
func (p *projectSyncs) follow(global gitsync.Service) {
	p.global = global
	p.stores.OnChange(p.heard)
}

// errSettingsUnknown reports that the git sync settings of a project have
// not been read.
var errSettingsUnknown = errors.New("the git sync settings of a project have not been read yet")

// excluded returns the paths that git_sync, with settings global, leaves
// out.
func (p *projectSyncs) excluded(global *gitsync.Config) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.known {
		return nil, errSettingsUnknown
	}
	projects := make([]*gitsync.Config, 0, len(p.settings))
	for _, settings := range p.settings {
		projects = append(projects, settings)
	}
	return gitsync.ExcludedPaths(p.cfg, global, projects), nil
}

// heard follows projects, the registry's content. It returns once the
// syncs of the projects whose stores the cache no longer holds have
// stopped.
func (p *projectSyncs) heard(projects []project.Project) {
	live := make(map[string]project.Project, len(projects))
	for _, proj := range projects {
		if !proj.Deleting && !strings.EqualFold(proj.Name, project.DefaultName) {
			live[proj.ID] = proj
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
	var gone []*projectSync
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
	// A project marked deleting keeps its path out of git_sync until it
	// leaves the registry, so neither the delete nor a refused one lets
	// git_sync copy its files.
	registered := make(map[string]bool, len(projects))
	for _, proj := range projects {
		registered[proj.ID] = true
	}
	for id := range p.settings {
		if !registered[id] {
			delete(p.settings, id)
		}
	}
	p.mu.Unlock()
	for _, running := range gone {
		running.stop()
		p.draining.Done()
	}

	// The registry always lists the default project, so an empty list is
	// one the cache could not read. A project marked deleting whose
	// settings were never read, as after a restart, is unknown until it
	// leaves the registry or its delete is refused.
	unknown := len(projects) == 0
	retry := false
	p.mu.Lock()
	for _, proj := range projects {
		if _, read := p.settings[proj.ID]; proj.Deleting && !read {
			unknown = true
		}
		// git_sync waits while the settings of a project new to it load.
		if _, read := p.settings[proj.ID]; !read && !strings.EqualFold(proj.Name, project.DefaultName) {
			p.known = false
		}
	}
	p.mu.Unlock()
	for id, proj := range live {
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
		settings, err := p.read(stores)
		if err != nil {
			logger.Warn(p.ctx, "Failed to read the git sync settings of a project",
				slog.String("project", proj.Name), tag.Error(err))
		}
		p.mu.Lock()
		if p.stopped {
			p.mu.Unlock()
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
			continue
		}
		p.settings[id] = settings
		running := &projectSync{stores: stores, cancel: func() {}}
		p.running[id] = running
		// Settings whose credentials did not decrypt name the paths
		// git_sync leaves out, but do not run.
		if err == nil && settings != nil && settings.Enabled {
			p.startLocked(proj, running, settings)
		}
		p.mu.Unlock()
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
func (p *projectSyncs) retryLater() {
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
				logger.Warn(p.ctx, "Failed to read the project registry", tag.Error(err))
				p.retryLater()
			}
		}
	})
}

// read returns the git sync settings of the project whose stores are
// stores, or nil when it has none.
func (p *projectSyncs) read(stores *persisfile.ProjectStores) (*gitsync.Config, error) {
	store, err := stores.GitSyncStore()
	if err != nil {
		return nil, err
	}
	return store.Get(p.ctx)
}

// startLocked starts the sync of proj in the background. The caller holds
// mu.
func (p *projectSyncs) startLocked(proj project.Project, running *projectSync, settings *gitsync.Config) {
	// A missing DAG directory, such as one on a volume not mounted, is
	// not made again by a pull.
	if _, err := os.Stat(running.stores.Paths.DAGsDir); err != nil {
		logger.Warn(p.ctx, "Not starting the git sync of a project whose DAG directory is missing",
			slog.String("project", proj.Name), tag.Error(err))
		return
	}
	var opts []gitsync.ServiceOption
	if inventories, err := running.stores.InventoryStore(); err == nil {
		opts = append(opts, gitsync.WithInventories(inventories))
	} else {
		logger.Warn(p.ctx, "Failed to open the node inventories of a project for git sync",
			slog.String("project", proj.Name), tag.Error(err))
	}
	// The clone and sync state live in the project's state directory, and
	// the files go to its DAG directory, whose wiki is its wiki/ folder.
	paths := running.stores.Paths
	running.svc = gitsync.NewService(settings, paths.DAGsDir, "", "", paths.StateDir, opts...)
	ctx, cancel := context.WithCancel(p.ctx)
	running.cancel = cancel
	svc := running.svc
	running.start.Go(func() {
		if err := svc.Start(ctx); err != nil {
			logger.Error(ctx, "Failed to start the git sync of a project",
				slog.String("project", proj.Name), tag.Error(err))
		}
	})
}

// startGlobal starts git_sync once.
func (p *projectSyncs) startGlobal() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.global == nil || p.globalStarted || p.stopped {
		return
	}
	p.globalStarted = true
	p.starts.Go(func() {
		if err := p.global.Start(p.ctx); err != nil {
			logger.Error(p.ctx, "Failed to start git sync auto-sync", tag.Error(err))
		}
	})
}

// stop stops every sync, git_sync included, and waits until the projects'
// syncs have stopped, and git_sync for at most stopWait.
func (p *projectSyncs) stop() {
	// A pull in flight, git_sync's startup pull included, ends at once.
	p.cancel()
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	close(p.quit)
	p.stopped = true
	running := make([]*projectSync, 0, len(p.running))
	for _, r := range p.running {
		running = append(running, r)
	}
	clear(p.running)
	p.mu.Unlock()
	// The projects' pulls are waited for in full: the server unregisters
	// only after stop returns, and a delete must not overlap their writes.
	for _, r := range running {
		r.stop()
	}
	p.draining.Wait()
	close(p.synced)

	// git_sync's startup pull and loop, and a retry following the cache,
	// touch no project, so a pull stalled where it does not heed its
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

// stop stops the sync and waits for its start and auto-sync loop to end.
func (s *projectSync) stop() {
	s.cancel()
	s.start.Wait()
	if s.svc != nil {
		_ = s.svc.Stop()
	}
}
