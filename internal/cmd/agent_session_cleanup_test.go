// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// cleanupTimeout bounds how long a test waits for a cleanup job to run.
	cleanupTimeout = 15 * time.Second
	// cleanupReleaseWait is how long a test holds an in-flight cleanup job
	// before allowing the namespace to be released.
	cleanupReleaseWait = 200 * time.Millisecond
)

// cleanupFixture holds a namespace cache over the default namespace and the
// namespaces a test registers. Its opener keeps the stores it opened by
// namespace ID, and it records the delete marks the cache reports released.
type cleanupFixture struct {
	ctx      context.Context
	cfg      *config.Config
	server   *file.ServerStores
	registry *namespaceregistry.Registry
	cache    *file.NamespaceStoreCache
	defaults *file.NamespaceStores

	mu       sync.Mutex
	opened   map[string]*file.NamespaceStores
	released []string
}

func newCleanupFixture(t *testing.T) *cleanupFixture {
	t.Helper()
	ctx := t.Context()
	root := t.TempDir()
	cfg := &config.Config{NamespacesEnabled: true}
	cfg.Core.SkipExamples = true
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.NamespacesDir = filepath.Join(root, "namespaces")
	server := file.NewServerStores(cfg)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	defaultNS, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	defaults, err := file.NewNamespaceStores(ctx, cfg, server, defaultNS, file.NamespaceStoreOptions{})
	require.NoError(t, err)
	f := &cleanupFixture{ctx: ctx, cfg: cfg, server: server, registry: registry, defaults: defaults, opened: map[string]*file.NamespaceStores{}}
	f.cache = file.NewNamespaceStoreCache(registry, defaults, f.open, f)
	return f
}

// open opens the stores of a namespace and keeps them for the test.
func (f *cleanupFixture) open(_ context.Context, p namespace.Namespace) (*file.NamespaceStores, error) {
	stores, err := file.NewNamespaceStores(f.ctx, f.cfg, f.server, p, file.NamespaceStoreOptions{})
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.opened[p.ID] = stores
	f.mu.Unlock()
	return stores, nil
}

// SetReleasedNamespaces records marks as the delete marks the cache released.
func (f *cleanupFixture) SetReleasedNamespaces(_ context.Context, marks []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = slices.Clone(marks)
	return nil
}

func (f *cleanupFixture) releasedMarks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.released)
}

func (f *cleanupFixture) stores(id string) *file.NamespaceStores {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opened[id]
}

// writeCleanupRun records root in repository with resource as the managed
// agent session the run retains.
func writeCleanupRun(t *testing.T, repository *persis.DAGRunRepository, root ir.DAGRunRef, resource ir.AgentSessionResource) {
	t.Helper()
	ctx := t.Context()
	dag := &ir.DAG{Name: root.Name}
	attempt, err := repository.CreateAttempt(ctx, dag, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	status := ir.DAGRunStatus{
		Name:      dag.Name,
		DAGRunID:  root.ID,
		AttemptID: attempt.ID(),
		Status:    ir.Succeeded,
	}
	if resource.Provider != "" {
		status.AgentSessions = []ir.AgentSessionResource{resource}
	}
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))
}

// awaitCleanupDeleted waits for deleted to report the resource.
func awaitCleanupDeleted(t *testing.T, deleted <-chan ir.AgentSessionResource, resource ir.AgentSessionResource) {
	t.Helper()
	select {
	case got := <-deleted:
		assert.Equal(t, resource, got)
	case <-time.After(cleanupTimeout):
		t.Fatalf("cleanup of session %s was not drained", resource.SessionID)
	}
}

// A run removed in a namespace other than the default queues the cleanup of
// its managed sessions in that namespace's cleanup store. The local loop
// drains that queue, checking the run against that namespace's run repository
// and not the default namespace's.
func TestLocalAgentSessionCleanupDrainsNamespaceQueue(t *testing.T) {
	ctx := t.Context()
	f := newCleanupFixture(t)
	ops, err := f.registry.Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	require.NoError(t, f.cache.Refresh(ctx))
	opsStores := f.stores(ops.ID)
	require.NotNil(t, opsStores)

	root := ir.NewDAGRunRef("build", "run-1")
	resource := ir.AgentSessionResource{Provider: "opencode", SessionID: "ses-ops", Directory: "/workspace/ops"}
	writeCleanupRun(t, opsStores.DAGRunRepository, root, resource)
	// The default namespace keeps a run with the same name and ID, so a loop
	// that read the default namespace's runs would leave the ops job waiting.
	writeCleanupRun(t, f.defaults.DAGRunRepository, root, ir.AgentSessionResource{})
	require.NoError(t, opsStores.DAGRunRepository.RemoveDAGRun(ctx, root, persis.DAGRunRemoveOptions{}))

	deleted := make(chan ir.AgentSessionResource, 1)
	cleanupCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runLocalAgentSessionCleanup(cleanupCtx, Persistence{}, f.cache, func(_ context.Context, r ir.AgentSessionResource) error {
			deleted <- r
			return nil
		})
	}()
	defer func() {
		cancel()
		<-done
	}()

	awaitCleanupDeleted(t, deleted, resource)
}

// Without namespaces the local loop drains the default namespace's queue with
// the default run repository, as it did before namespaces.
func TestLocalAgentSessionCleanupWithoutNamespacesDrainsDefaultQueue(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	cfg := &config.Config{}
	cfg.Core.SkipExamples = true
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	server := file.NewServerStores(cfg)
	stores, err := file.NewNamespaceStores(ctx, cfg, server, namespace.Namespace{Name: namespace.DefaultName}, file.NamespaceStoreOptions{})
	require.NoError(t, err)
	persistence := newPersistence(server, stores)

	resource := ir.AgentSessionResource{Provider: "opencode", SessionID: "ses-default", Directory: "/workspace/default"}
	require.NoError(t, persistence.AgentSessionCleanupQueue.EnqueueDAGRunRemoval(ctx, ir.NewDAGRunRef("build", "run-1"), []ir.AgentSessionResource{resource}))

	deleted := make(chan ir.AgentSessionResource, 1)
	cleanupCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runLocalAgentSessionCleanup(cleanupCtx, persistence, nil, func(_ context.Context, r ir.AgentSessionResource) error {
			deleted <- r
			return nil
		})
	}()
	defer func() {
		cancel()
		<-done
	}()

	awaitCleanupDeleted(t, deleted, resource)
}

// The local cleanup loops follow the namespace cache: a namespace registered
// while they run gets a loop that drains its queue, and a namespace marked
// deleting stops being drained and is reported released to the cache.
func TestLocalAgentSessionCleanupFollowsNamespaceCache(t *testing.T) {
	ctx := t.Context()
	f := newCleanupFixture(t)
	require.NoError(t, f.cache.Refresh(ctx))

	deleted := make(chan ir.AgentSessionResource, 4)
	cleanupCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runLocalAgentSessionCleanup(cleanupCtx, Persistence{}, f.cache, func(_ context.Context, r ir.AgentSessionResource) error {
			deleted <- r
			return nil
		})
	}()
	defer func() {
		cancel()
		<-done
	}()

	ops, err := f.registry.Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	require.NoError(t, f.cache.Refresh(ctx))
	opsResource := ir.AgentSessionResource{Provider: "opencode", SessionID: "ses-ops", Directory: "/workspace/ops"}
	require.NoError(t, f.stores(ops.ID).AgentSessionCleanupQueue.EnqueueDAGRunRemoval(ctx, ir.NewDAGRunRef("build", "run-1"), []ir.AgentSessionResource{opsResource}))
	awaitCleanupDeleted(t, deleted, opsResource)

	marked, err := f.registry.SetDeleting(ctx, ops.ID, true)
	require.NoError(t, err)
	require.NoError(t, f.cache.Refresh(ctx))
	assert.Equal(t, []string{marked.DeleteMark}, f.releasedMarks())
	_, held := f.cache.Get(ops.ID)
	assert.False(t, held)

	dev, err := f.registry.Create(ctx, namespace.CreateInput{Name: "dev"})
	require.NoError(t, err)
	require.NoError(t, f.cache.Refresh(ctx))
	devResource := ir.AgentSessionResource{Provider: "opencode", SessionID: "ses-dev", Directory: "/workspace/dev"}
	require.NoError(t, f.stores(dev.ID).AgentSessionCleanupQueue.EnqueueDAGRunRemoval(ctx, ir.NewDAGRunRef("build", "run-2"), []ir.AgentSessionResource{devResource}))
	awaitCleanupDeleted(t, deleted, devResource)
}

// A cleanup job queued before a delete of an active library run was rejected
// must not remove the library run's session: the run still exists in the
// namespace's library run repository.
func TestLocalAgentSessionCleanupKeepsLibraryRunSessions(t *testing.T) {
	ctx := t.Context()
	f := newCleanupFixture(t)
	ops, err := f.registry.Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	require.NoError(t, f.cache.Refresh(ctx))
	opsStores := f.stores(ops.ID)
	library, _ := opsStores.LibraryRuns()
	require.NotNil(t, library)

	root := ir.NewDAGRunRef("build", "run-1")
	resource := ir.AgentSessionResource{Provider: "opencode", SessionID: "ses-library", Directory: "/workspace/library"}
	writeCleanupRun(t, library, root, resource)
	require.NoError(t, opsStores.AgentSessionCleanupQueue.EnqueueDAGRunRemoval(ctx, root, []ir.AgentSessionResource{resource}))

	deleted := make(chan ir.AgentSessionResource, 1)
	cleanupCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runLocalAgentSessionCleanup(cleanupCtx, Persistence{}, f.cache, func(_ context.Context, r ir.AgentSessionResource) error {
			deleted <- r
			return nil
		})
	}()
	defer func() {
		cancel()
		<-done
	}()

	require.Never(t, func() bool { return len(deleted) > 0 }, 300*time.Millisecond, 20*time.Millisecond,
		"a library run's session was deleted while the run still exists")
}

// A namespace marked deleting is released only after its cleanup loop has
// stopped, so a job in flight finishes before the cache records the release.
func TestLocalAgentSessionCleanupReleaseWaitsForInFlightJob(t *testing.T) {
	ctx := t.Context()
	f := newCleanupFixture(t)
	ops, err := f.registry.Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	require.NoError(t, f.cache.Refresh(ctx))
	opsResource := ir.AgentSessionResource{Provider: "opencode", SessionID: "ses-ops", Directory: "/workspace/ops"}
	require.NoError(t, f.stores(ops.ID).AgentSessionCleanupQueue.EnqueueDAGRunRemoval(ctx, ir.NewDAGRunRef("build", "run-1"), []ir.AgentSessionResource{opsResource}))

	started := make(chan ir.AgentSessionResource, 1)
	unblock := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(unblock) }) }
	cleanupCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runLocalAgentSessionCleanup(cleanupCtx, Persistence{}, f.cache, func(_ context.Context, r ir.AgentSessionResource) error {
			started <- r
			<-unblock
			return nil
		})
	}()
	defer func() {
		release()
		cancel()
		<-done
	}()
	select {
	case got := <-started:
		require.Equal(t, opsResource, got)
	case <-time.After(cleanupTimeout):
		t.Fatal("the ops namespace's cleanup job did not start")
	}

	marked, err := f.registry.SetDeleting(ctx, ops.ID, true)
	require.NoError(t, err)
	refreshed := make(chan error, 1)
	go func() {
		refreshed <- f.cache.Refresh(ctx)
	}()
	select {
	case err := <-refreshed:
		t.Fatalf("the namespace was released while its cleanup job was in flight: %v", err)
	case <-time.After(cleanupReleaseWait):
	}
	release()
	select {
	case err := <-refreshed:
		require.NoError(t, err)
	case <-time.After(cleanupTimeout):
		t.Fatal("the namespace was not released after its cleanup job finished")
	}
	assert.Equal(t, []string{marked.DeleteMark}, f.releasedMarks())
}
