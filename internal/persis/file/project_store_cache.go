// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

// ProjectStoreCache holds the stores of every registered project, keyed by
// project ID, and follows the registry as it changes:
//
//	registry drops P, or marks  -> release P's stores, withdraw the release
//	  it deleting                  of each project no longer marked deleting,
//	                               tell subscribers, then record the delete
//	                               mark of every project marked deleting as
//	                               released
//	registry gains P            -> after the withdrawal, open P's stores
//
// Stores that fail to open are opened again after a wait that grows from
// openRetryMin to openRetryMax, until they open.
//
// File stores hold no file open between calls, so releasing a project's
// stores frees its directories once the calls in flight end.
type ProjectStoreCache struct {
	registry project.Registry
	defaults *ProjectStores
	open     ProjectStoreOpener
	releases serviceregistry.ProjectReleaseRecorder

	mu     sync.RWMutex
	stores map[string]*ProjectStores
	// listed is the registry's content as last read, and read reports that
	// it has been read. mu guards them.
	listed []project.Project
	read   bool
	// released is the last set of marks recorded, and unrecorded reports
	// that a later record failed. changeMu guards them.
	released   []string
	unrecorded bool
	// onChange is called after each change the cache follows.
	onChange []func([]project.Project)

	// changeMu makes the follow of a change and the retry of failed opens
	// one at a time, and guards projects and failed: the registry's content
	// last followed, and whether a store of it failed to open. It guards
	// heard, the content the registry's watch last reported, and diverged,
	// which reports that projects differs from it.
	changeMu sync.Mutex
	projects []project.Project
	failed   bool
	heard    []project.Project
	diverged bool
	// retry wakes the loop that opens failed stores, or reads the registry
	// again while diverged, which first waits retryMin.
	retry    chan struct{}
	retryMin time.Duration
}

// openRetryMin and openRetryMax bound the wait before stores that failed
// to open are opened again.
const (
	openRetryMin = 5 * time.Second
	openRetryMax = 5 * time.Minute
)

// ProjectStoreOpener opens the stores of a project other than the default
// one.
type ProjectStoreOpener func(context.Context, project.Project) (*ProjectStores, error)

// NewProjectStoreCache returns a cache that serves defaults for the default
// project, which is never released, opens every other project with open,
// and records released projects with releases.
func NewProjectStoreCache(
	registry project.Registry,
	defaults *ProjectStores,
	open ProjectStoreOpener,
	releases serviceregistry.ProjectReleaseRecorder,
) *ProjectStoreCache {
	return &ProjectStoreCache{
		registry: registry,
		defaults: defaults,
		open:     open,
		releases: releases,
		stores:   make(map[string]*ProjectStores),
		retry:    make(chan struct{}, 1),
		retryMin: openRetryMin,
	}
}

// Run registers the default project when the registry lacks it, then keeps
// the cache in step with the registry until ctx ends.
func (c *ProjectStoreCache) Run(ctx context.Context) {
	if _, err := c.registry.EnsureDefault(ctx); err != nil {
		logger.Warn(ctx, "Failed to register the default project", tag.Error(err))
	}
	var wg sync.WaitGroup
	wg.Go(func() { c.retryOpens(ctx) })
	c.registry.Watch(ctx, func(heard []project.Project) {
		c.changeMu.Lock()
		defer c.changeMu.Unlock()
		// Read again under changeMu, as Refresh reads, so that contents
		// apply in the order they were read and none read before a Refresh
		// applies after it.
		c.heard = heard
		c.reread(ctx)
		c.change(ctx)
	})
	wg.Wait()
}

// reread follows the registry as read now. A read that fails keeps the
// content followed last, which no content read earlier replaces. The
// watch reports only content that differs from what it reported last, so
// while the content followed differs from that, or the read failed, the
// retry loop reads the registry again. The caller holds changeMu.
func (c *ProjectStoreCache) reread(ctx context.Context) {
	projects, err := c.registry.List(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to read the project registry", tag.Error(err))
		c.diverged = true
		return
	}
	c.projects = projects
	c.diverged = !reflect.DeepEqual(c.projects, c.heard)
}

// Refresh reads the registry and follows its content as it follows a
// change of it: it returns once the subscribers have heard the content and
// the release of each project marked deleting is recorded. A process calls
// it after it is listed in the service registry, before it uses the
// stores, so that a project marked deleting before then is not used from
// what the cache read earlier.
func (c *ProjectStoreCache) Refresh(ctx context.Context) error {
	c.changeMu.Lock()
	defer c.changeMu.Unlock()
	projects, err := c.registry.List(ctx)
	if err != nil {
		return fmt.Errorf("read the project registry: %w", err)
	}
	c.projects = projects
	c.diverged = !reflect.DeepEqual(c.projects, c.heard)
	c.change(ctx)
	return nil
}

// change follows the registry's content last heard, tells subscribers, and
// then records the projects marked deleting as released. The caller holds
// changeMu.
func (c *ProjectStoreCache) change(ctx context.Context) {
	var deleting []string
	deleting, c.failed = c.follow(ctx, c.projects)
	for _, fn := range c.onChange {
		fn(c.projects)
	}
	c.recordReleased(ctx, deleting)
	if c.failed || c.diverged {
		select {
		case c.retry <- struct{}{}:
		default:
		}
	}
}

// retryOpens opens again the stores that failed to open, after a growing
// wait, until ctx ends.
func (c *ProjectStoreCache) retryOpens(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.retry:
		}
		wait := c.retryMin
		for c.retryFailed(ctx, wait) {
			wait = min(2*wait, openRetryMax)
		}
	}
}

// retryFailed waits, then follows the registry's content again if a store
// of it has not opened, reading the registry again first while diverged.
// It reports whether a store still has not opened or the content still
// differs from what the watch reported.
func (c *ProjectStoreCache) retryFailed(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
	}
	c.changeMu.Lock()
	defer c.changeMu.Unlock()
	reread := c.diverged
	if reread {
		c.reread(ctx)
	}
	if c.failed || reread {
		c.change(ctx)
	}
	return c.failed || c.diverged
}

// OnChange calls fn with every registered project each time the cache has
// followed a change of the registry, or tried again to open stores that
// had failed to open, once Get serves the stores of the projects it
// opened. A try that opens nothing calls fn too. Calls are
// made one at a time. The cache records a project marked deleting as
// released only after fn returns, so fn returns once it has stopped using
// the stores of the projects the registry drops or marks deleting.
// Called while the cache runs, OnChange first calls fn with the content
// the cache followed last, if any.
func (c *ProjectStoreCache) OnChange(fn func([]project.Project)) {
	c.changeMu.Lock()
	defer c.changeMu.Unlock()
	c.onChange = append(c.onChange, fn)
	if c.projects != nil {
		fn(c.projects)
	}
}

// Default returns the default project's stores.
func (c *ProjectStoreCache) Default() *ProjectStores {
	return c.defaults
}

// Get returns the stores of the project with the given ID. It reports false
// while the cache holds none: the registry lacks the project or marks it
// deleting, or its stores failed to open and are to be opened again.
func (c *ProjectStoreCache) Get(id string) (*ProjectStores, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	stores, ok := c.stores[id]
	return stores, ok
}

// IDs returns the IDs of the projects whose stores the cache holds, in
// order.
func (c *ProjectStoreCache) IDs() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ids := make([]string, 0, len(c.stores))
	for id := range c.stores {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Projects returns every registered project, ordered by name, as the cache
// last read the registry. It reports false until the cache has read the
// registry. The list may lag a change to the registry by the time the
// registry takes to report it.
func (c *ProjectStoreCache) Projects() ([]project.Project, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return slices.Clone(c.listed), c.read
}

// StoredGitSync reads the registry and returns, by project name, the git
// sync settings stored for each project it lists other than the default
// one, as every process sharing the data directory saved them, whether or
// not the cache has heard of the project yet. It leaves the cache as it
// is. Settings whose credentials do not decrypt are returned without them.
func (c *ProjectStoreCache) StoredGitSync(ctx context.Context) (map[string]*gitsync.Config, error) {
	projects, err := c.registry.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the project registry: %w", err)
	}
	stored := make(map[string]*gitsync.Config, len(projects))
	for _, p := range projects {
		if p.Name == project.DefaultName {
			continue
		}
		settings, err := NewProjectSettings(c.defaults.cfg, c.defaults.server, p.Name)
		if err != nil {
			return nil, fmt.Errorf("read the git sync settings of project %s: %w", p.Name, err)
		}
		// The directory holds the one file of the settings, which an
		// admin repairs or removes.
		dir := projectCollectionSpecs(settings.Paths)[persis.CollectionGitSync].dir
		store, err := settings.GitSyncStore()
		if err != nil {
			return nil, fmt.Errorf("read the git sync settings of project %s in %s: %w", p.Name, dir, err)
		}
		cfg, err := store.Get(ctx)
		if cfg == nil && err != nil {
			return nil, fmt.Errorf("read the git sync settings of project %s in %s: %w", p.Name, dir, err)
		}
		if cfg != nil {
			stored[p.Name] = cfg
		}
	}
	return stored, nil
}

// follow opens and releases stores to match projects, the registry's
// content. It returns the delete marks of the projects marked deleting, and
// whether stores failed to open.
func (c *ProjectStoreCache) follow(ctx context.Context, projects []project.Project) (deleting []string, failed bool) {
	live := make(map[string]bool, len(projects))
	for _, p := range projects {
		if p.Deleting {
			deleting = append(deleting, p.DeleteMark)
		} else {
			live[p.ID] = true
		}
	}

	c.mu.Lock()
	for id := range c.stores {
		if !live[id] {
			delete(c.stores, id)
		}
	}
	c.mu.Unlock()
	// Withdrawn before any store opens, so that a project whose delete was
	// refused is no longer recorded as released once its stores are open
	// again, and a later delete waits for this process again. New releases
	// are recorded only after the subscribers return.
	c.recordReleased(ctx, stillDeleting(c.released, deleting))

	for _, p := range projects {
		if !live[p.ID] {
			continue
		}
		if _, ok := c.Get(p.ID); ok {
			continue
		}
		stores := c.defaults
		if p.Name != project.DefaultName {
			var err error
			if stores, err = c.open(ctx, p); err != nil {
				logger.Warn(ctx, "Failed to open the stores of a project",
					slog.String("project", p.Name), tag.Error(err))
				failed = true
				continue
			}
		}
		c.mu.Lock()
		c.stores[p.ID] = stores
		c.mu.Unlock()
	}

	c.mu.Lock()
	c.listed, c.read = slices.Clone(projects), true
	c.mu.Unlock()
	return deleting, failed
}

// stillDeleting returns the marks of recorded that deleting still holds.
func stillDeleting(recorded, deleting []string) []string {
	var marks []string
	for _, mark := range recorded {
		if slices.Contains(deleting, mark) {
			marks = append(marks, mark)
		}
	}
	return marks
}

// recordReleased records marks, the delete marks of projects whose stores
// the cache holds none of, unless they are the marks recorded last. After a
// failed record, the next change records its marks whatever they are.
func (c *ProjectStoreCache) recordReleased(ctx context.Context, marks []string) {
	slices.Sort(marks)
	if !c.unrecorded && slices.Equal(marks, c.released) {
		return
	}
	if err := c.releases.SetReleasedProjects(ctx, marks); err != nil {
		c.unrecorded = true
		logger.Warn(ctx, "Failed to record released projects", tag.Error(err))
		return
	}
	c.released, c.unrecorded = marks, false
}
