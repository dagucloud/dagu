// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
)

// gatedRegistry is a namespace registry whose Get, once armed, waits until
// the test releases it.
type gatedRegistry struct {
	namespace.Registry
	mu      sync.Mutex
	entered chan struct{}
	release chan struct{}
}

func (r *gatedRegistry) arm() (entered, release chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entered, r.release = make(chan struct{}), make(chan struct{})
	return r.entered, r.release
}

func (r *gatedRegistry) Get(ctx context.Context, name string) (namespace.Namespace, error) {
	r.mu.Lock()
	entered, release := r.entered, r.release
	r.entered, r.release = nil, nil
	r.mu.Unlock()
	if entered != nil {
		close(entered)
		<-release
	}
	return r.Registry.Get(ctx, name)
}

// sharedKeyFixture is a data directory with namespaces on, the namespace
// weather, and the connection store of the namespaces.
type sharedKeyFixture struct {
	cfg      *config.Config
	registry *gatedRegistry
	store    *namespaceConnections
}

func newSharedKeyFixture(t *testing.T) *sharedKeyFixture {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{ConnectionsEnabled: true, Paths: config.PathsConfig{
		DAGsDir:       filepath.Join(root, "dags"),
		NamespacesDir: filepath.Join(root, "namespaces"),
		DataDir:       filepath.Join(root, "data"),
	}}
	registry := &gatedRegistry{Registry: namespaceregistry.New(cfg.Paths.DataDir)}
	_, err := CreateNamespace(context.Background(), cfg, registry, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	store, err := NewServerStores(cfg).namespaceConnectionStore(registry)
	require.NoError(t, err)
	return &sharedKeyFixture{cfg: cfg, registry: registry, store: store}
}

func (f *sharedKeyFixture) createKey(t *testing.T, name string) *connection.App {
	t.Helper()
	endpoints := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolOpenAIResponses: {BaseURL: "https://api.openai.com/v1", Auth: connection.AuthBearer},
	}
	app, err := f.store.CreateApp(context.Background(), &connection.App{
		Name: name, Provider: connection.ProviderModel,
		Model:           &connection.ModelSettings{Preset: "openai", Protocols: connection.ModelProtocols(endpoints)},
		ModelCredential: &connection.ModelCredential{Key: "sk-key", Endpoints: endpoints},
	})
	require.NoError(t, err)
	return app
}

// A share creates a connected connection on the key in each picked
// namespace, and refuses the whole share for a namespace that does not exist
// or one with a connection of the key's name, also one on the key. A share
// with all namespaces reaches a namespace created later.
func TestShareApp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSharedKeyFixture(t)
	app := f.createKey(t, "openai-team")

	_, err := f.store.ShareApp(ctx, app.ID, []string{namespace.DefaultName, "absent"}, false)
	require.ErrorIs(t, err, connection.ErrInvalid)
	created, err := f.store.ShareApp(ctx, app.ID, []string{namespace.DefaultName, "weather"}, false)
	require.NoError(t, err)
	require.Len(t, created, 2)
	for _, conn := range created {
		state, err := f.store.TokenState(ctx, conn)
		require.NoError(t, err)
		assert.Equal(t, connection.TokenStatusConnected, state.Status)
		assert.Nil(t, state.ModelCredential, "a connection on a shared key holds no key")
	}
	_, err = f.store.ShareApp(ctx, app.ID, []string{"weather"}, false)
	conflict, ok := errors.AsType[*connection.ShareConflictError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, []string{"weather"}, conflict.Owners)

	all := f.createKey(t, "everyone")
	created, err = f.store.ShareApp(ctx, all.ID, nil, true)
	require.NoError(t, err)
	assert.Len(t, created, 2)
	stored, err := f.store.GetApp(ctx, all.ID)
	require.NoError(t, err)
	assert.True(t, stored.SharedWithAll)
	_, err = CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "rain"})
	require.NoError(t, err)
	conn, err := f.store.Get(ctx, connection.Key{Namespace: "rain", Name: "everyone"})
	require.NoError(t, err)
	assert.Equal(t, all.ID, conn.App)
	_, err = f.store.Get(ctx, connection.Key{Namespace: "rain", Name: "openai-team"})
	require.ErrorIs(t, err, connection.ErrNotFound, "a key shared with picked namespaces reaches no later one")
	owners, shared, err := f.store.SharedKeyOwners(ctx, all.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{namespace.DefaultName, "rain", "weather"}, owners)
	assert.True(t, shared)
}

// registryWithWatcher runs a watcher as soon as a namespace is registered.
type registryWithWatcher struct {
	namespace.Registry
	onCreate func()
}

func (r registryWithWatcher) Create(ctx context.Context, in namespace.CreateInput) (namespace.Namespace, error) {
	created, err := r.Registry.Create(ctx, in)
	if err == nil {
		r.onCreate()
	}
	return created, err
}

// A create of a namespace that fails to get the connections of the keys
// shared with all namespaces removes the namespace and its records, so a
// retry succeeds.
func TestCreateNamespaceRollsBackShare(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSharedKeyFixture(t)
	app := f.createKey(t, "everyone")
	_, err := f.store.ShareApp(ctx, app.ID, nil, true)
	require.NoError(t, err)
	paths, err := f.cfg.NamespacePaths("rain")
	require.NoError(t, err)
	connsDir, _, _ := namespaceConnectionDirs(paths)
	leftover := filepath.Join(paths.StateDir, "leftover")
	require.NoError(t, os.MkdirAll(paths.StateDir, 0o750))
	require.NoError(t, os.WriteFile(leftover, nil, 0o600))
	// A watcher sees no old state. A file it writes where the connections
	// directory goes fails the connection.
	registry := registryWithWatcher{Registry: f.registry, onCreate: func() {
		assert.NoFileExists(t, leftover)
		require.NoError(t, os.MkdirAll(filepath.Dir(connsDir), 0o750))
		require.NoError(t, os.WriteFile(connsDir, nil, 0o600))
	}}

	_, err = CreateNamespace(ctx, f.cfg, registry, namespace.CreateInput{Name: "rain"})
	require.Error(t, err)
	_, err = f.registry.Get(ctx, "rain")
	require.ErrorIs(t, err, namespace.ErrNotFound)

	require.NoError(t, os.Remove(connsDir))
	_, err = CreateNamespace(ctx, f.cfg, f.registry, namespace.CreateInput{Name: "rain"})
	require.NoError(t, err)
	conn, err := f.store.Get(ctx, connection.Key{Namespace: "rain", Name: "everyone"})
	require.NoError(t, err)
	assert.Equal(t, app.ID, conn.App)
}

// A delete of a key waits for a share in progress, then finds the
// connections that the share created and refuses.
func TestDeleteAppWaitsForShare(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSharedKeyFixture(t)
	app := f.createKey(t, "openai-team")

	entered, release := f.registry.arm()
	shared := make(chan error, 1)
	go func() {
		_, err := f.store.ShareApp(ctx, app.ID, []string{"weather"}, false)
		shared <- err
	}()
	<-entered
	deleted := make(chan error, 1)
	go func() { deleted <- f.store.DeleteApp(ctx, app.ID) }()
	assert.Never(t, func() bool { return len(deleted) > 0 }, 300*time.Millisecond, 20*time.Millisecond,
		"the delete waits while the share holds the lock")
	close(release)

	require.NoError(t, <-shared)
	require.ErrorIs(t, <-deleted, connection.ErrAppInUse)
	_, err := f.store.GetApp(ctx, app.ID)
	require.NoError(t, err)
	conn, err := f.store.Get(ctx, connection.Key{Namespace: "weather", Name: "openai-team"})
	require.NoError(t, err)
	assert.Equal(t, app.ID, conn.App)
}
