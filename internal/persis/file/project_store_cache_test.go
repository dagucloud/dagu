// Copyright (C) 2026 Yota Hamada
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
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

var (
	defaultProject = project.Project{ID: "id-default", Name: project.DefaultName}
	weatherProject = project.Project{ID: "id-weather", Name: "weather"}
)

// The cache opens a project's stores when the registry gains it, and
// releases them when the registry marks it deleting or drops it. Each time
// the projects marked deleting change, it records them after releasing
// their stores.
func TestProjectStoreCacheFollowsRegistry(t *testing.T) {
	defaults := &persisfile.ProjectStores{}
	var opened []string
	// recordsAtOpen counts the records made before each open.
	var recordsAtOpen []int
	registry, releases := newFakeRegistry(), &releaseLog{}
	cache := persisfile.NewProjectStoreCache(registry, defaults,
		func(_ context.Context, p project.Project) (*persisfile.ProjectStores, error) {
			opened = append(opened, p.Name)
			recordsAtOpen = append(recordsAtOpen, len(releases.recorded()))
			return &persisfile.ProjectStores{}, nil
		}, releases)
	_, read := cache.Projects()
	assert.False(t, read, "before the registry is read")
	runCache(t, cache)

	registry.show(defaultProject, weatherProject)
	assert.True(t, registry.ensured.Load())
	listed, read := cache.Projects()
	require.True(t, read)
	assert.Equal(t, []project.Project{defaultProject, weatherProject}, listed)
	assert.Same(t, defaults, cache.Default())
	got, ok := cache.Get(defaultProject.ID)
	require.True(t, ok)
	assert.Same(t, defaults, got)
	first, ok := cache.Get(weatherProject.ID)
	require.True(t, ok)
	assert.NotSame(t, defaults, first)
	assert.Empty(t, releases.recorded())

	deleting := weatherProject
	deleting.Deleting, deleting.DeleteMark = true, "mark-1"
	registry.show(defaultProject, deleting)
	_, ok = cache.Get(weatherProject.ID)
	assert.False(t, ok)
	assert.Equal(t, [][]string{{"mark-1"}}, releases.recorded())

	// A refused delete removes the mark, so the stores open again and the
	// release is withdrawn.
	registry.show(defaultProject, weatherProject)
	again, ok := cache.Get(weatherProject.ID)
	require.True(t, ok)
	assert.NotSame(t, first, again)
	assert.Equal(t, [][]string{{"mark-1"}, nil}, releases.recorded())
	assert.Equal(t, []int{0, 2}, recordsAtOpen,
		"the release is withdrawn before the stores open again, so a later delete waits")

	registry.show(defaultProject)
	_, ok = cache.Get(weatherProject.ID)
	assert.False(t, ok)
	assert.Len(t, releases.recorded(), 2, "nothing new to record")
	assert.Equal(t, []string{"weather", "weather"}, opened)
}

// A subscriber added while the cache runs hears the content the cache
// followed last at once, then each later change.
func TestProjectStoreCacheLateSubscriber(t *testing.T) {
	registry := newFakeRegistry()
	cache := persisfile.NewProjectStoreCache(registry, &persisfile.ProjectStores{},
		func(context.Context, project.Project) (*persisfile.ProjectStores, error) {
			return &persisfile.ProjectStores{}, nil
		}, &releaseLog{})
	runCache(t, cache)
	registry.show(defaultProject, weatherProject)

	var heard [][]project.Project
	cache.OnChange(func(projects []project.Project) { heard = append(heard, projects) })
	require.Len(t, heard, 1)
	assert.Equal(t, []project.Project{defaultProject, weatherProject}, heard[0])

	registry.show(defaultProject)
	require.Len(t, heard, 2)
	assert.Equal(t, []project.Project{defaultProject}, heard[1])
}

// Stores that fail to open stay closed until the registry changes again.
func TestProjectStoreCacheRetriesFailedOpen(t *testing.T) {
	fail := true
	registry := newFakeRegistry()
	cache := persisfile.NewProjectStoreCache(registry, &persisfile.ProjectStores{},
		func(context.Context, project.Project) (*persisfile.ProjectStores, error) {
			if fail {
				return nil, errors.New("disk full")
			}
			return &persisfile.ProjectStores{}, nil
		}, &releaseLog{})
	runCache(t, cache)

	registry.show(defaultProject, weatherProject)
	_, ok := cache.Get(weatherProject.ID)
	assert.False(t, ok)

	fail = false
	registry.show(defaultProject, weatherProject, project.Project{ID: "id-billing", Name: "billing"})
	_, ok = cache.Get(weatherProject.ID)
	assert.True(t, ok)
}

// After a failed record, the cache records again even when the projects
// marked deleting are back to the set it recorded last, so the entry does
// not keep a release the process took back.
func TestProjectStoreCacheRetriesFailedRecord(t *testing.T) {
	registry, releases := newFakeRegistry(), &releaseLog{}
	cache := persisfile.NewProjectStoreCache(registry, &persisfile.ProjectStores{},
		func(context.Context, project.Project) (*persisfile.ProjectStores, error) {
			return &persisfile.ProjectStores{}, nil
		}, releases)
	runCache(t, cache)

	deleting := weatherProject
	deleting.Deleting, deleting.DeleteMark = true, "mark-1"
	releases.setFailing(true)
	registry.show(defaultProject, deleting)
	releases.setFailing(false)
	registry.show(defaultProject, weatherProject)
	assert.Equal(t, [][]string{{"mark-1"}, nil}, releases.recorded())
}

// A subscriber hears of each change once the cache serves the stores of
// the projects it lists.
func TestProjectStoreCacheOnChange(t *testing.T) {
	registry := newFakeRegistry()
	cache := persisfile.NewProjectStoreCache(registry, &persisfile.ProjectStores{},
		func(context.Context, project.Project) (*persisfile.ProjectStores, error) {
			return &persisfile.ProjectStores{}, nil
		}, &releaseLog{})
	var heard [][]project.Project
	cache.OnChange(func(projects []project.Project) {
		_, open := cache.Get(weatherProject.ID)
		listed := slices.ContainsFunc(projects, func(p project.Project) bool { return p.ID == weatherProject.ID })
		assert.Equal(t, listed, open)
		heard = append(heard, projects)
	})
	runCache(t, cache)

	registry.show(defaultProject, weatherProject)
	registry.show(defaultProject)
	assert.Equal(t, [][]project.Project{{defaultProject, weatherProject}, {defaultProject}}, heard)
}

// A project marked deleting is recorded as released only after every
// subscriber has returned, so a subscriber stops using its stores first.
func TestProjectStoreCacheRecordsReleaseAfterSubscribers(t *testing.T) {
	registry, releases := newFakeRegistry(), &releaseLog{}
	cache := persisfile.NewProjectStoreCache(registry, &persisfile.ProjectStores{},
		func(context.Context, project.Project) (*persisfile.ProjectStores, error) {
			return &persisfile.ProjectStores{}, nil
		}, releases)
	var recordedWhenHeard [][][]string
	cache.OnChange(func([]project.Project) {
		recordedWhenHeard = append(recordedWhenHeard, releases.recorded())
	})
	runCache(t, cache)

	deleting := weatherProject
	deleting.Deleting, deleting.DeleteMark = true, "mark-1"
	registry.show(defaultProject, weatherProject)
	registry.show(defaultProject, deleting)
	assert.Equal(t, [][][]string{nil, nil}, recordedWhenHeard)
	assert.Equal(t, [][]string{{"mark-1"}}, releases.recorded())
}

// Stores that fail to open are opened again without a registry change, and
// subscribers hear of it.
func TestProjectStoreCacheRetriesFailedOpenWithoutChange(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	registry := newFakeRegistry()
	cache := persisfile.NewProjectStoreCache(registry, &persisfile.ProjectStores{},
		func(context.Context, project.Project) (*persisfile.ProjectStores, error) {
			if fail.Swap(false) {
				return nil, errors.New("disk busy")
			}
			return &persisfile.ProjectStores{}, nil
		}, &releaseLog{})
	cache.SetOpenRetryForTest(10 * time.Millisecond)
	var heard atomic.Int32
	cache.OnChange(func([]project.Project) { heard.Add(1) })
	runCache(t, cache)

	registry.show(defaultProject, weatherProject)
	require.Eventually(t, func() bool {
		_, ok := cache.Get(weatherProject.ID)
		return ok && heard.Load() == 2
	}, 5*time.Second, 10*time.Millisecond)
}

// A process that starts while a project is marked deleting registers the
// default project and records the release in its service registry entry,
// where another process reads it.
func TestProjectStoreCacheRecordsReleaseInServiceRegistry(t *testing.T) {
	ctx := context.Background()
	cfg := projectStoresConfig(t, true)
	server := persisfile.NewServerStores(cfg)
	registry := projectregistry.New(cfg.Paths.DataDir)
	weather, err := registry.Create(ctx, project.CreateInput{Name: "weather"})
	require.NoError(t, err)
	marked, err := registry.SetDeleting(ctx, weather.ID, true)
	require.NoError(t, err)
	require.NoError(t, server.ServiceRegistry.Register(ctx, serviceregistry.ServiceNameScheduler,
		serviceregistry.HostInfo{ID: "scheduler-1", Host: "localhost"}))
	t.Cleanup(func() { server.ServiceRegistry.Unregister(context.Background()) })

	open := func(ctx context.Context, p project.Project) (*persisfile.ProjectStores, error) {
		return persisfile.NewProjectStores(ctx, cfg, server, p, persisfile.ProjectStoreOptions{})
	}
	defaults, err := open(ctx, project.Project{Name: project.DefaultName})
	require.NoError(t, err)
	cache := persisfile.NewProjectStoreCache(registry, defaults, open, server.ProjectReleases)
	runCache(t, cache)

	require.Eventually(t, func() bool {
		members, err := persisfile.NewServiceRegistry(cfg).GetServiceMembers(ctx, serviceregistry.ServiceNameScheduler)
		return err == nil && len(members) == 1 && slices.Equal(members[0].ReleasedProjects, []string{marked.DeleteMark})
	}, 5*time.Second, 20*time.Millisecond)
	registered, err := registry.Get(ctx, project.DefaultName)
	require.NoError(t, err)
	got, ok := cache.Get(registered.ID)
	require.True(t, ok)
	assert.Same(t, defaults, got)
	_, ok = cache.Get(weather.ID)
	assert.False(t, ok)
}

// StoredGitSync reads the git sync settings of every registered project
// from disk, also of one the cache has not heard of, and names the
// directory of settings it cannot read.
func TestProjectStoreCacheStoredGitSync(t *testing.T) {
	ctx := context.Background()
	cfg := projectStoresConfig(t, true)
	server := persisfile.NewServerStores(cfg)
	registry := projectregistry.New(cfg.Paths.DataDir)
	defaults, err := persisfile.NewProjectStores(ctx, cfg, server, project.Project{Name: project.DefaultName}, persisfile.ProjectStoreOptions{})
	require.NoError(t, err)
	// The cache never runs, so it hears of no project.
	cache := persisfile.NewProjectStoreCache(registry, defaults, nil, nil)
	for _, name := range []string{"ops", "web"} {
		_, err := registry.Create(ctx, project.CreateInput{Name: name})
		require.NoError(t, err)
	}
	ops, err := persisfile.NewProjectSettings(cfg, server, "ops")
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
	webPaths, err := persisfile.ProjectStorePaths(cfg, "web")
	require.NoError(t, err)
	dir := filepath.Join(webPaths.SettingsDir, "git-sync")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"enabled":"yes"}`), 0o600))
	_, err = cache.StoredGitSync(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "project web in "+dir)
}

// runCache runs cache until the test ends.
func runCache(t *testing.T, cache *persisfile.ProjectStoreCache) {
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
// before it, reported after, does not undo it: a project marked deleting
// stays released. Once the registry returns to what Watch reported last,
// which Watch does not report again, the cache follows it too.
func TestProjectStoreCacheRefresh(t *testing.T) {
	registry, releases := newFakeRegistry(), &releaseLog{}
	cache := persisfile.NewProjectStoreCache(registry, &persisfile.ProjectStores{},
		func(context.Context, project.Project) (*persisfile.ProjectStores, error) {
			return &persisfile.ProjectStores{}, nil
		}, releases)
	cache.SetOpenRetryForTest(10 * time.Millisecond)
	runCache(t, cache)
	registry.show(defaultProject, weatherProject)

	deleting := weatherProject
	deleting.Deleting, deleting.DeleteMark = true, "mark-1"
	registry.list(defaultProject, deleting)
	require.NoError(t, cache.Refresh(context.Background()))
	_, ok := cache.Get(weatherProject.ID)
	assert.False(t, ok)

	registry.deliver(defaultProject, weatherProject)
	_, ok = cache.Get(weatherProject.ID)
	assert.False(t, ok, "a content read before the refresh")
	assert.Equal(t, []string{"mark-1"}, releases.recorded()[len(releases.recorded())-1])

	registry.list(defaultProject, weatherProject)
	require.Eventually(t, func() bool {
		_, ok := cache.Get(weatherProject.ID)
		return ok
	}, 5*time.Second, 10*time.Millisecond, "the registry as the watch reported it last")
}

// A read of the registry that fails keeps what the cache followed last: a
// content the watch read earlier does not reopen a project released since.
func TestProjectStoreCacheKeepsContentOnFailedRead(t *testing.T) {
	registry, releases := newFakeRegistry(), &releaseLog{}
	cache := persisfile.NewProjectStoreCache(registry, &persisfile.ProjectStores{},
		func(context.Context, project.Project) (*persisfile.ProjectStores, error) {
			return &persisfile.ProjectStores{}, nil
		}, releases)
	runCache(t, cache)
	registry.show(defaultProject, weatherProject)
	deleting := weatherProject
	deleting.Deleting, deleting.DeleteMark = true, "mark-1"
	registry.list(defaultProject, deleting)
	require.NoError(t, cache.Refresh(context.Background()))

	registry.failing.Store(true)
	registry.deliver(defaultProject, weatherProject)
	_, ok := cache.Get(weatherProject.ID)
	assert.False(t, ok)
	assert.Equal(t, []string{"mark-1"}, releases.recorded()[len(releases.recorded())-1])
}

// fakeRegistry hands the cache each registry content a test shows, and
// waits until the cache has followed it. List returns the content last
// shown or listed.
type fakeRegistry struct {
	project.Registry
	contents chan []project.Project
	followed chan struct{}
	ensured  atomic.Bool

	mu     sync.Mutex
	listed []project.Project
	// failing fails each List while set.
	failing atomic.Bool
}

func newFakeRegistry() *fakeRegistry {
	return &fakeRegistry{contents: make(chan []project.Project), followed: make(chan struct{})}
}

func (r *fakeRegistry) show(projects ...project.Project) {
	r.list(projects...)
	r.deliver(projects...)
}

// list sets what List returns, as a change Watch has not reported yet.
func (r *fakeRegistry) list(projects ...project.Project) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listed = projects
}

// deliver reports projects through Watch, as a content Watch read, and
// waits until the cache has followed it.
func (r *fakeRegistry) deliver(projects ...project.Project) {
	r.contents <- projects
	<-r.followed
}

func (r *fakeRegistry) List(context.Context) ([]project.Project, error) {
	if r.failing.Load() {
		return nil, errors.New("registry unreadable")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.listed), nil
}

func (r *fakeRegistry) EnsureDefault(context.Context) (project.Project, error) {
	r.ensured.Store(true)
	return defaultProject, nil
}

func (r *fakeRegistry) Watch(ctx context.Context, onChange func([]project.Project)) {
	for {
		select {
		case <-ctx.Done():
			return
		case projects := <-r.contents:
			onChange(projects)
			r.followed <- struct{}{}
		}
	}
}

// releaseLog keeps each set of released projects the cache tries to record.
type releaseLog struct {
	mu      sync.Mutex
	sets    [][]string
	failing bool
}

func (l *releaseLog) SetReleasedProjects(_ context.Context, ids []string) error {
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
