// Copyright The Dagu Authors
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
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

// NamespaceStoreCache holds the stores of every registered namespace, keyed by
// namespace ID, and follows the registry as it changes:
//
//	registry drops P, or marks  -> release P's stores, withdraw the release
//	  it deleting                  of each namespace no longer marked deleting,
//	                               tell subscribers, then record the delete
//	                               mark of every namespace marked deleting as
//	                               released
//	registry gains P            -> after the withdrawal, open P's stores
//
// Stores that fail to open are opened again after a wait that grows from
// openRetryMin to openRetryMax, until they open.
//
// File stores hold no file open between calls, so releasing a namespace's
// stores frees its directories once the calls in flight end.
type NamespaceStoreCache struct {
	registry namespace.Registry
	defaults *NamespaceStores
	open     NamespaceStoreOpener
	releases serviceregistry.NamespaceReleaseRecorder

	mu     sync.RWMutex
	stores map[string]*NamespaceStores
	// listed is the registry's content as last read, and read reports that
	// it has been read. mu guards them.
	listed []namespace.Namespace
	read   bool
	// released is the last set of marks recorded, and unrecorded reports
	// that a later record failed. changeMu guards them.
	released   []string
	unrecorded bool
	// onChange is called after each change the cache follows.
	onChange []func([]namespace.Namespace)

	// changeMu makes the follow of a change and the retry of failed opens
	// one at a time, and guards namespaces and failed: the registry's content
	// last followed, and whether a store of it failed to open. It guards
	// heard, the content the registry's watch last reported, and diverged,
	// which reports that namespaces differs from it.
	changeMu   sync.Mutex
	namespaces []namespace.Namespace
	failed     bool
	heard      []namespace.Namespace
	diverged   bool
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

// NamespaceStoreOpener opens the stores of a namespace other than the default
// one.
type NamespaceStoreOpener func(context.Context, namespace.Namespace) (*NamespaceStores, error)

// NewNamespaceStoreCache returns a cache that serves defaults for the default
// namespace, which is never released, opens every other namespace with open,
// and records released namespaces with releases.
func NewNamespaceStoreCache(
	registry namespace.Registry,
	defaults *NamespaceStores,
	open NamespaceStoreOpener,
	releases serviceregistry.NamespaceReleaseRecorder,
) *NamespaceStoreCache {
	return &NamespaceStoreCache{
		registry: registry,
		defaults: defaults,
		open:     open,
		releases: releases,
		stores:   make(map[string]*NamespaceStores),
		retry:    make(chan struct{}, 1),
		retryMin: openRetryMin,
	}
}

// Run registers the default namespace when the registry lacks it, then keeps
// the cache in step with the registry until ctx ends.
func (c *NamespaceStoreCache) Run(ctx context.Context) {
	if _, err := c.registry.EnsureDefault(ctx); err != nil {
		logger.Warn(ctx, "Failed to register the default namespace", tag.Error(err))
	}
	var wg sync.WaitGroup
	wg.Go(func() { c.retryOpens(ctx) })
	c.registry.Watch(ctx, func(heard []namespace.Namespace) {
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
func (c *NamespaceStoreCache) reread(ctx context.Context) {
	namespaces, err := c.registry.List(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to read the namespace registry", tag.Error(err))
		c.diverged = true
		return
	}
	c.namespaces = namespaces
	c.diverged = !reflect.DeepEqual(c.namespaces, c.heard)
}

// Refresh reads the registry and follows its content as it follows a
// change of it: it returns once the subscribers have heard the content and
// the release of each namespace marked deleting is recorded. A process calls
// it after it is listed in the service registry, before it uses the
// stores, so that a namespace marked deleting before then is not used from
// what the cache read earlier.
func (c *NamespaceStoreCache) Refresh(ctx context.Context) error {
	c.changeMu.Lock()
	defer c.changeMu.Unlock()
	namespaces, err := c.registry.List(ctx)
	if err != nil {
		return fmt.Errorf("read the namespace registry: %w", err)
	}
	c.namespaces = namespaces
	c.diverged = !reflect.DeepEqual(c.namespaces, c.heard)
	c.change(ctx)
	return nil
}

// change follows the registry's content last heard, tells subscribers, and
// then records the namespaces marked deleting as released. The caller holds
// changeMu.
func (c *NamespaceStoreCache) change(ctx context.Context) {
	var deleting []string
	deleting, c.failed = c.follow(ctx, c.namespaces)
	for _, fn := range c.onChange {
		fn(c.namespaces)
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
func (c *NamespaceStoreCache) retryOpens(ctx context.Context) {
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
func (c *NamespaceStoreCache) retryFailed(ctx context.Context, wait time.Duration) bool {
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

// OnChange calls fn with every registered namespace each time the cache has
// followed a change of the registry, or tried again to open stores that
// had failed to open, once Get serves the stores of the namespaces it
// opened. A try that opens nothing calls fn too. Calls are
// made one at a time. The cache records a namespace marked deleting as
// released only after fn returns, so fn returns once it has stopped using
// the stores of the namespaces the registry drops or marks deleting.
// Called while the cache runs, OnChange first calls fn with the content
// the cache followed last, if any.
func (c *NamespaceStoreCache) OnChange(fn func([]namespace.Namespace)) {
	c.changeMu.Lock()
	defer c.changeMu.Unlock()
	c.onChange = append(c.onChange, fn)
	if c.namespaces != nil {
		fn(c.namespaces)
	}
}

// Default returns the default namespace's stores.
func (c *NamespaceStoreCache) Default() *NamespaceStores {
	return c.defaults
}

// Get returns the stores of the namespace with the given ID. It reports false
// while the cache holds none: the registry lacks the namespace or marks it
// deleting, or its stores failed to open and are to be opened again.
func (c *NamespaceStoreCache) Get(id string) (*NamespaceStores, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	stores, ok := c.stores[id]
	return stores, ok
}

// IDs returns the IDs of the namespaces whose stores the cache holds, in
// order.
func (c *NamespaceStoreCache) IDs() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ids := make([]string, 0, len(c.stores))
	for id := range c.stores {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Namespaces returns every registered namespace, ordered by name, as the cache
// last read the registry. It reports false until the cache has read the
// registry. The list may lag a change to the registry by the time the
// registry takes to report it.
func (c *NamespaceStoreCache) Namespaces() ([]namespace.Namespace, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return slices.Clone(c.listed), c.read
}

// StoredGitSync reads the registry and returns, by namespace name, the git
// sync settings stored for each namespace it lists other than the default
// one, as every process sharing the data directory saved them, whether or
// not the cache has heard of the namespace yet. It leaves the cache as it
// is. Settings whose credentials do not decrypt are returned without them.
func (c *NamespaceStoreCache) StoredGitSync(ctx context.Context) (map[string]*gitsync.Config, error) {
	namespaces, err := c.registry.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the namespace registry: %w", err)
	}
	stored := make(map[string]*gitsync.Config, len(namespaces))
	for _, p := range namespaces {
		if p.Name == namespace.DefaultName {
			continue
		}
		settings, err := NewNamespaceSettings(c.defaults.cfg, c.defaults.server, p.Name)
		if err != nil {
			return nil, fmt.Errorf("read the git sync settings of namespace %s: %w", p.Name, err)
		}
		// The directory holds the one file of the settings, which an
		// admin repairs or removes.
		dir := namespaceCollectionSpecs(settings.Paths)[persis.CollectionGitSync].dir
		store, err := settings.GitSyncStore()
		if err != nil {
			return nil, fmt.Errorf("read the git sync settings of namespace %s in %s: %w", p.Name, dir, err)
		}
		cfg, err := store.Get(ctx)
		if cfg == nil && err != nil {
			return nil, fmt.Errorf("read the git sync settings of namespace %s in %s: %w", p.Name, dir, err)
		}
		if cfg != nil {
			stored[p.Name] = cfg
		}
	}
	return stored, nil
}

// follow opens and releases stores to match namespaces, the registry's
// content. It returns the delete marks of the namespaces marked deleting, and
// whether stores failed to open.
func (c *NamespaceStoreCache) follow(ctx context.Context, namespaces []namespace.Namespace) (deleting []string, failed bool) {
	live := make(map[string]bool, len(namespaces))
	for _, p := range namespaces {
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
	// Withdrawn before any store opens, so that a namespace whose delete was
	// refused is no longer recorded as released once its stores are open
	// again, and a later delete waits for this process again. New releases
	// are recorded only after the subscribers return.
	c.recordReleased(ctx, stillDeleting(c.released, deleting))

	for _, p := range namespaces {
		if !live[p.ID] {
			continue
		}
		if _, ok := c.Get(p.ID); ok {
			continue
		}
		stores := c.defaults
		if p.Name != namespace.DefaultName {
			var err error
			if stores, err = c.open(ctx, p); err != nil {
				logger.Warn(ctx, "Failed to open the stores of a namespace",
					slog.String("namespace", p.Name), tag.Error(err))
				failed = true
				continue
			}
		}
		c.mu.Lock()
		c.stores[p.ID] = stores
		c.mu.Unlock()
	}

	c.mu.Lock()
	c.listed, c.read = slices.Clone(namespaces), true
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

// recordReleased records marks, the delete marks of namespaces whose stores
// the cache holds none of, unless they are the marks recorded last. After a
// failed record, the next change records its marks whatever they are.
func (c *NamespaceStoreCache) recordReleased(ctx context.Context, marks []string) {
	slices.Sort(marks)
	if !c.unrecorded && slices.Equal(marks, c.released) {
		return
	}
	if err := c.releases.SetReleasedNamespaces(ctx, marks); err != nil {
		c.unrecorded = true
		logger.Warn(ctx, "Failed to record released namespaces", tag.Error(err))
		return
	}
	c.released, c.unrecorded = marks, false
}
