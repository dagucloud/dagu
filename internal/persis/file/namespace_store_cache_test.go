// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

var (
	defaultNamespace = namespace.Namespace{ID: "id-default", Name: namespace.DefaultName}
	weatherNamespace = namespace.Namespace{ID: "id-weather", Name: "weather"}
)

// The cache opens a namespace's stores when the registry gains it, and
// releases them when the registry marks it deleting or drops it. Each time
// the namespaces marked deleting change, it records them after releasing
// their stores.
func TestNamespaceStoreCacheFollowsRegistry(t *testing.T) {
	defaults := &persisfile.NamespaceStores{}
	var opened []string
	// recordsAtOpen counts the records made before each open.
	var recordsAtOpen []int
	registry, releases := newFakeRegistry(), &releaseLog{}
	cache := persisfile.NewNamespaceStoreCache(registry, defaults,
		func(_ context.Context, p namespace.Namespace) (*persisfile.NamespaceStores, error) {
			opened = append(opened, p.Name)
			recordsAtOpen = append(recordsAtOpen, len(releases.recorded()))
			return &persisfile.NamespaceStores{}, nil
		}, releases)
	_, read := cache.Namespaces()
	assert.False(t, read, "before the registry is read")
	runCache(t, cache)

	registry.show(defaultNamespace, weatherNamespace)
	assert.True(t, registry.ensured.Load())
	listed, read := cache.Namespaces()
	require.True(t, read)
	assert.Equal(t, []namespace.Namespace{defaultNamespace, weatherNamespace}, listed)
	assert.Same(t, defaults, cache.Default())
	got, ok := cache.Get(defaultNamespace.ID)
	require.True(t, ok)
	assert.Same(t, defaults, got)
	first, ok := cache.Get(weatherNamespace.ID)
	require.True(t, ok)
	assert.NotSame(t, defaults, first)
	assert.Empty(t, releases.recorded())

	deleting := weatherNamespace
	deleting.Deleting, deleting.DeleteMark = true, "mark-1"
	registry.show(defaultNamespace, deleting)
	_, ok = cache.Get(weatherNamespace.ID)
	assert.False(t, ok)
	assert.Equal(t, [][]string{{"mark-1"}}, releases.recorded())

	// A refused delete removes the mark, so the stores open again and the
	// release is withdrawn.
	registry.show(defaultNamespace, weatherNamespace)
	again, ok := cache.Get(weatherNamespace.ID)
	require.True(t, ok)
	assert.NotSame(t, first, again)
	assert.Equal(t, [][]string{{"mark-1"}, nil}, releases.recorded())
	assert.Equal(t, []int{0, 2}, recordsAtOpen,
		"the release is withdrawn before the stores open again, so a later delete waits")

	registry.show(defaultNamespace)
	_, ok = cache.Get(weatherNamespace.ID)
	assert.False(t, ok)
	assert.Len(t, releases.recorded(), 2, "nothing new to record")
	assert.Equal(t, []string{"weather", "weather"}, opened)
}

// A subscriber added while the cache runs hears the content the cache
// followed last at once, then each later change.
func TestNamespaceStoreCacheLateSubscriber(t *testing.T) {
	registry := newFakeRegistry()
	cache := persisfile.NewNamespaceStoreCache(registry, &persisfile.NamespaceStores{},
		func(context.Context, namespace.Namespace) (*persisfile.NamespaceStores, error) {
			return &persisfile.NamespaceStores{}, nil
		}, &releaseLog{})
	runCache(t, cache)
	registry.show(defaultNamespace, weatherNamespace)

	var heard [][]namespace.Namespace
	cache.OnChange(func(namespaces []namespace.Namespace) { heard = append(heard, namespaces) })
	require.Len(t, heard, 1)
	assert.Equal(t, []namespace.Namespace{defaultNamespace, weatherNamespace}, heard[0])

	registry.show(defaultNamespace)
	require.Len(t, heard, 2)
	assert.Equal(t, []namespace.Namespace{defaultNamespace}, heard[1])
}

// Stores that fail to open stay closed until the registry changes again.
func TestNamespaceStoreCacheRetriesFailedOpen(t *testing.T) {
	fail := true
	registry := newFakeRegistry()
	cache := persisfile.NewNamespaceStoreCache(registry, &persisfile.NamespaceStores{},
		func(context.Context, namespace.Namespace) (*persisfile.NamespaceStores, error) {
			if fail {
				return nil, errors.New("disk full")
			}
			return &persisfile.NamespaceStores{}, nil
		}, &releaseLog{})
	runCache(t, cache)

	registry.show(defaultNamespace, weatherNamespace)
	_, ok := cache.Get(weatherNamespace.ID)
	assert.False(t, ok)

	fail = false
	registry.show(defaultNamespace, weatherNamespace, namespace.Namespace{ID: "id-billing", Name: "billing"})
	_, ok = cache.Get(weatherNamespace.ID)
	assert.True(t, ok)
}

// After a failed record, the cache records again even when the namespaces
// marked deleting are back to the set it recorded last, so the entry does
// not keep a release the process took back.
func TestNamespaceStoreCacheRetriesFailedRecord(t *testing.T) {
	registry, releases := newFakeRegistry(), &releaseLog{}
	cache := persisfile.NewNamespaceStoreCache(registry, &persisfile.NamespaceStores{},
		func(context.Context, namespace.Namespace) (*persisfile.NamespaceStores, error) {
			return &persisfile.NamespaceStores{}, nil
		}, releases)
	runCache(t, cache)

	deleting := weatherNamespace
	deleting.Deleting, deleting.DeleteMark = true, "mark-1"
	releases.setFailing(true)
	registry.show(defaultNamespace, deleting)
	releases.setFailing(false)
	registry.show(defaultNamespace, weatherNamespace)
	assert.Equal(t, [][]string{{"mark-1"}, nil}, releases.recorded())
}

// A subscriber hears of each change once the cache serves the stores of
// the namespaces it lists.
func TestNamespaceStoreCacheOnChange(t *testing.T) {
	registry := newFakeRegistry()
	cache := persisfile.NewNamespaceStoreCache(registry, &persisfile.NamespaceStores{},
		func(context.Context, namespace.Namespace) (*persisfile.NamespaceStores, error) {
			return &persisfile.NamespaceStores{}, nil
		}, &releaseLog{})
	var heard [][]namespace.Namespace
	cache.OnChange(func(namespaces []namespace.Namespace) {
		_, open := cache.Get(weatherNamespace.ID)
		listed := slices.ContainsFunc(namespaces, func(p namespace.Namespace) bool { return p.ID == weatherNamespace.ID })
		assert.Equal(t, listed, open)
		heard = append(heard, namespaces)
	})
	runCache(t, cache)

	registry.show(defaultNamespace, weatherNamespace)
	registry.show(defaultNamespace)
	assert.Equal(t, [][]namespace.Namespace{{defaultNamespace, weatherNamespace}, {defaultNamespace}}, heard)
}

// A namespace marked deleting is recorded as released only after every
// subscriber has returned, so a subscriber stops using its stores first.
func TestNamespaceStoreCacheRecordsReleaseAfterSubscribers(t *testing.T) {
	registry, releases := newFakeRegistry(), &releaseLog{}
	cache := persisfile.NewNamespaceStoreCache(registry, &persisfile.NamespaceStores{},
		func(context.Context, namespace.Namespace) (*persisfile.NamespaceStores, error) {
			return &persisfile.NamespaceStores{}, nil
		}, releases)
	var recordedWhenHeard [][][]string
	cache.OnChange(func([]namespace.Namespace) {
		recordedWhenHeard = append(recordedWhenHeard, releases.recorded())
	})
	runCache(t, cache)

	deleting := weatherNamespace
	deleting.Deleting, deleting.DeleteMark = true, "mark-1"
	registry.show(defaultNamespace, weatherNamespace)
	registry.show(defaultNamespace, deleting)
	assert.Equal(t, [][][]string{nil, nil}, recordedWhenHeard)
	assert.Equal(t, [][]string{{"mark-1"}}, releases.recorded())
}

// Stores that fail to open are opened again without a registry change, and
// subscribers hear of it.
func TestNamespaceStoreCacheRetriesFailedOpenWithoutChange(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	registry := newFakeRegistry()
	cache := persisfile.NewNamespaceStoreCache(registry, &persisfile.NamespaceStores{},
		func(context.Context, namespace.Namespace) (*persisfile.NamespaceStores, error) {
			if fail.Swap(false) {
				return nil, errors.New("disk busy")
			}
			return &persisfile.NamespaceStores{}, nil
		}, &releaseLog{})
	cache.SetOpenRetryForTest(10 * time.Millisecond)
	var heard atomic.Int32
	cache.OnChange(func([]namespace.Namespace) { heard.Add(1) })
	runCache(t, cache)

	registry.show(defaultNamespace, weatherNamespace)
	require.Eventually(t, func() bool {
		_, ok := cache.Get(weatherNamespace.ID)
		return ok && heard.Load() == 2
	}, 5*time.Second, 10*time.Millisecond)
}

// A process that starts while a namespace is marked deleting registers the
// default namespace and records the release in its service registry entry,
// where another process reads it.
func TestNamespaceStoreCacheRecordsReleaseInServiceRegistry(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t, true)
	server := persisfile.NewServerStores(cfg)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	weather, err := registry.Create(ctx, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	marked, err := registry.SetDeleting(ctx, weather.ID, true)
	require.NoError(t, err)
	require.NoError(t, server.ServiceRegistry.Register(ctx, serviceregistry.ServiceNameScheduler,
		serviceregistry.HostInfo{ID: "scheduler-1", Host: "localhost"}))
	t.Cleanup(func() { server.ServiceRegistry.Unregister(context.Background()) })

	open := func(ctx context.Context, p namespace.Namespace) (*persisfile.NamespaceStores, error) {
		return persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
	}
	defaults, err := open(ctx, namespace.Namespace{Name: namespace.DefaultName})
	require.NoError(t, err)
	cache := persisfile.NewNamespaceStoreCache(registry, defaults, open, server.NamespaceReleases)
	runCache(t, cache)

	require.Eventually(t, func() bool {
		members, err := persisfile.NewServiceRegistry(cfg).GetServiceMembers(ctx, serviceregistry.ServiceNameScheduler)
		return err == nil && len(members) == 1 && slices.Equal(members[0].ReleasedNamespaces, []string{marked.DeleteMark})
	}, 5*time.Second, 20*time.Millisecond)
	registered, err := registry.Get(ctx, namespace.DefaultName)
	require.NoError(t, err)
	got, ok := cache.Get(registered.ID)
	require.True(t, ok)
	assert.Same(t, defaults, got)
	_, ok = cache.Get(weather.ID)
	assert.False(t, ok)
}

// StoredGitSync reads the git sync settings of every registered namespace
// from disk, also of one the cache has not heard of, and names the
// directory of settings it cannot read.
func TestNamespaceStoreCacheStoredGitSync(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t, true)
	server := persisfile.NewServerStores(cfg)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	defaults, err := persisfile.NewNamespaceStores(ctx, cfg, server, namespace.Namespace{Name: namespace.DefaultName}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	// The cache never runs, so it hears of no namespace.
	cache := persisfile.NewNamespaceStoreCache(registry, defaults, nil, nil)
	for _, name := range []string{"ops", "web"} {
		_, err := registry.Create(ctx, namespace.CreateInput{Name: name})
		require.NoError(t, err)
	}
	ops, err := persisfile.NewNamespaceSettings(cfg, server, "ops")
	require.NoError(t, err)
	store, err := ops.GitSyncStore()
	require.NoError(t, err)
	saved := &gitsync.Config{Enabled: true, Repository: "https://github.com/acme/dags.git", Branch: "main", Path: "ops"}
	require.NoError(t, store.Save(ctx, saved))

	stored, err := cache.StoredGitSync(ctx)
	require.NoError(t, err)
	require.Len(t, stored, 1, "web has no settings")
	assert.Equal(t, "ops", stored["ops"].Path)

	// Valid JSON of the wrong shape, whose error names no file.
	webPaths, err := persisfile.NamespaceStorePaths(cfg, "web")
	require.NoError(t, err)
	dir := filepath.Join(webPaths.SettingsDir, "git-sync")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"enabled":"yes"}`), 0o600))
	_, err = cache.StoredGitSync(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "namespace web in "+dir)
}

// runCache runs cache until the test ends.
func runCache(t *testing.T, cache *persisfile.NamespaceStoreCache) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		cache.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// Refresh follows the registry as read now, and a content Watch read
// before it, reported after, does not undo it: a namespace marked deleting
// stays released. Once the registry returns to what Watch reported last,
// which Watch does not report again, the cache follows it too.
func TestNamespaceStoreCacheRefresh(t *testing.T) {
	registry, releases := newFakeRegistry(), &releaseLog{}
	cache := persisfile.NewNamespaceStoreCache(registry, &persisfile.NamespaceStores{},
		func(context.Context, namespace.Namespace) (*persisfile.NamespaceStores, error) {
			return &persisfile.NamespaceStores{}, nil
		}, releases)
	cache.SetOpenRetryForTest(10 * time.Millisecond)
	runCache(t, cache)
	registry.show(defaultNamespace, weatherNamespace)

	deleting := weatherNamespace
	deleting.Deleting, deleting.DeleteMark = true, "mark-1"
	registry.list(defaultNamespace, deleting)
	require.NoError(t, cache.Refresh(context.Background()))
	_, ok := cache.Get(weatherNamespace.ID)
	assert.False(t, ok)

	registry.deliver(defaultNamespace, weatherNamespace)
	_, ok = cache.Get(weatherNamespace.ID)
	assert.False(t, ok, "a content read before the refresh")
	assert.Equal(t, []string{"mark-1"}, releases.recorded()[len(releases.recorded())-1])

	registry.list(defaultNamespace, weatherNamespace)
	require.Eventually(t, func() bool {
		_, ok := cache.Get(weatherNamespace.ID)
		return ok
	}, 5*time.Second, 10*time.Millisecond, "the registry as the watch reported it last")
}

// A read of the registry that fails keeps what the cache followed last: a
// content the watch read earlier does not reopen a namespace released since.
func TestNamespaceStoreCacheKeepsContentOnFailedRead(t *testing.T) {
	registry, releases := newFakeRegistry(), &releaseLog{}
	cache := persisfile.NewNamespaceStoreCache(registry, &persisfile.NamespaceStores{},
		func(context.Context, namespace.Namespace) (*persisfile.NamespaceStores, error) {
			return &persisfile.NamespaceStores{}, nil
		}, releases)
	runCache(t, cache)
	registry.show(defaultNamespace, weatherNamespace)
	deleting := weatherNamespace
	deleting.Deleting, deleting.DeleteMark = true, "mark-1"
	registry.list(defaultNamespace, deleting)
	require.NoError(t, cache.Refresh(context.Background()))

	registry.failing.Store(true)
	registry.deliver(defaultNamespace, weatherNamespace)
	_, ok := cache.Get(weatherNamespace.ID)
	assert.False(t, ok)
	assert.Equal(t, []string{"mark-1"}, releases.recorded()[len(releases.recorded())-1])
}

// fakeRegistry hands the cache each registry content a test shows, and
// waits until the cache has followed it. List returns the content last
// shown or listed.
type fakeRegistry struct {
	namespace.Registry
	contents chan []namespace.Namespace
	followed chan struct{}
	ensured  atomic.Bool

	mu     sync.Mutex
	listed []namespace.Namespace
	// failing fails each List while set.
	failing atomic.Bool
}

func newFakeRegistry() *fakeRegistry {
	return &fakeRegistry{contents: make(chan []namespace.Namespace), followed: make(chan struct{})}
}

func (r *fakeRegistry) show(namespaces ...namespace.Namespace) {
	r.list(namespaces...)
	r.deliver(namespaces...)
}

// list sets what List returns, as a change Watch has not reported yet.
func (r *fakeRegistry) list(namespaces ...namespace.Namespace) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listed = namespaces
}

// deliver reports namespaces through Watch, as a content Watch read, and
// waits until the cache has followed it.
func (r *fakeRegistry) deliver(namespaces ...namespace.Namespace) {
	r.contents <- namespaces
	<-r.followed
}

func (r *fakeRegistry) List(context.Context) ([]namespace.Namespace, error) {
	if r.failing.Load() {
		return nil, errors.New("registry unreadable")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.listed), nil
}

func (r *fakeRegistry) EnsureDefault(context.Context) (namespace.Namespace, error) {
	r.ensured.Store(true)
	return defaultNamespace, nil
}

func (r *fakeRegistry) Watch(ctx context.Context, onChange func([]namespace.Namespace)) {
	for {
		select {
		case <-ctx.Done():
			return
		case namespaces := <-r.contents:
			onChange(namespaces)
			r.followed <- struct{}{}
		}
	}
}

// releaseLog keeps each set of released namespaces the cache tries to record.
type releaseLog struct {
	mu      sync.Mutex
	sets    [][]string
	failing bool
}

func (l *releaseLog) SetReleasedNamespaces(_ context.Context, ids []string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sets = append(l.sets, slices.Clone(ids))
	if l.failing {
		return errors.New("disk full")
	}
	return nil
}

func (l *releaseLog) setFailing(failing bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failing = failing
}

func (l *releaseLog) recorded() [][]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sets)
}
