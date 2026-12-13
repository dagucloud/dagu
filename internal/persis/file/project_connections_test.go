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

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// gatedRegistry is a project registry whose Get, once armed, waits until
// the test releases it.
type gatedRegistry struct {
	project.Registry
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

func (r *gatedRegistry) Get(ctx context.Context, name string) (project.Project, error) {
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

// sharedKeyFixture is a data directory with projects on, the project
// weather, and the connection store of the projects.
type sharedKeyFixture struct {
	cfg      *config.Config
	registry *gatedRegistry
	store    *projectConnections
}

func newSharedKeyFixture(t *testing.T) *sharedKeyFixture {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{ProjectsEnabled: true, ConnectionsEnabled: true, Paths: config.PathsConfig{
		DAGsDir:     filepath.Join(root, "dags"),
		ProjectsDir: filepath.Join(root, "projects"),
		DataDir:     filepath.Join(root, "data"),
	}}
	registry := &gatedRegistry{Registry: projectregistry.New(cfg.Paths.DataDir)}
	_, err := CreateProject(context.Background(), cfg, registry, project.CreateInput{Name: "weather"})
	require.NoError(t, err)
	store, err := NewServerStores(cfg).projectConnectionStore(registry)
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
// project, and refuses the whole share for a project that does not exist
// or one with a connection of the key's name, also one on the key. A share
// with all projects reaches a project created later.
func TestShareApp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSharedKeyFixture(t)
	app := f.createKey(t, "openai-team")

	_, err := f.store.ShareApp(ctx, app.ID, []string{project.DefaultName, "absent"}, false)
	require.ErrorIs(t, err, connection.ErrInvalid)
	created, err := f.store.ShareApp(ctx, app.ID, []string{project.DefaultName, "weather"}, false)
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
	_, err = CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "rain"})
	require.NoError(t, err)
	conn, err := f.store.Get(ctx, connection.Key{Workspace: "rain", Name: "everyone"})
	require.NoError(t, err)
	assert.Equal(t, all.ID, conn.App)
	_, err = f.store.Get(ctx, connection.Key{Workspace: "rain", Name: "openai-team"})
	require.ErrorIs(t, err, connection.ErrNotFound, "a key shared with picked projects reaches no later one")
	owners, shared, err := f.store.SharedKeyOwners(ctx, all.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{project.DefaultName, "rain", "weather"}, owners)
	assert.True(t, shared)
}

// A create of a project that fails to get the connections of the keys
// shared with all projects removes the project and its records, so a
// retry succeeds.
func TestCreateProjectRollsBackShare(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSharedKeyFixture(t)
	app := f.createKey(t, "everyone")
	_, err := f.store.ShareApp(ctx, app.ID, nil, true)
	require.NoError(t, err)
	paths, err := f.cfg.ProjectPaths("rain")
	require.NoError(t, err)
	connsDir, _, _ := projectConnectionDirs(paths)
	// A file where the connections directory goes fails the connection.
	require.NoError(t, os.MkdirAll(filepath.Dir(connsDir), 0o750))
	require.NoError(t, os.WriteFile(connsDir, nil, 0o600))

	_, err = CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "rain"})
	require.Error(t, err)
	_, err = f.registry.Get(ctx, "rain")
	require.ErrorIs(t, err, project.ErrNotFound)

	require.NoError(t, os.Remove(connsDir))
	_, err = CreateProject(ctx, f.cfg, f.registry, project.CreateInput{Name: "rain"})
	require.NoError(t, err)
	conn, err := f.store.Get(ctx, connection.Key{Workspace: "rain", Name: "everyone"})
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
	conn, err := f.store.Get(ctx, connection.Key{Workspace: "weather", Name: "openai-team"})
	require.NoError(t, err)
	assert.Equal(t, app.ID, conn.App)
}
