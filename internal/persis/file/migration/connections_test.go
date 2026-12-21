// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

// Each workspace's connections move into the namespace made from it, and
// those of DAGs without a workspace label into the default namespace, with
// their token state and tool catalogs. Each exists once after the move and
// keeps its refresh token; the notification connection stays server-wide.
// The report lists the moves before they are made.
func TestConnectionsPlannerMovesConnections(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := v2Install(t.TempDir())
	v2Conns := v2ConnectionStore(t, cfg)
	add := func(workspace, name string) *connection.Connection {
		t.Helper()
		created, err := v2Conns.Create(ctx, &connection.Connection{
			Workspace: workspace,
			Name:      name,
			Provider:  connection.ProviderGoogle,
			App:       "app-1",
			Grant:     connection.GrantAuthorizationCode,
			Services:  []connection.Service{{Name: "gmail", Access: connection.AccessRead}},
		})
		require.NoError(t, err)
		_, err = v2Conns.UpdateTokenState(ctx, created, func(state *connection.TokenState) error {
			state.RefreshToken, state.Status = "rt-"+name, connection.TokenStatusConnected
			return nil
		})
		require.NoError(t, err)
		return created
	}
	shared := add(secret.GlobalWorkspace, "shared-google")
	work := add("ops", "work-google")
	add("", connection.NotificationName)
	_, err := v2Conns.SaveCatalog(ctx, work, &connection.Catalog{Service: "gmail", Tools: []connection.Tool{{Name: "search"}}})
	require.NoError(t, err)

	report := &Report{}
	require.NoError(t, addConnectionMoves(cfg, workspacePlan{names: map[string]string{"ops": "ops"}}, report))
	data := cfg.Paths.DataDir
	assert.Contains(t, report.Moves, ReportMove{
		From: filepath.Join(data, "connections", "ops"),
		To:   filepath.Join(data, "namespaces", "ops", "settings", "connections"),
	})
	assert.Len(t, report.Moves, 5, "the connections and token state of both owners, and the catalogs of ops")

	// The registry need not list the default namespace yet.
	_, err = namespaceregistry.New(data).Create(ctx, namespace.CreateInput{Name: "ops", MigratedFrom: "ops"})
	require.NoError(t, err)
	moves, err := connectionsPlanner(cfg)(ctx)
	require.NoError(t, err)
	for _, mv := range moves {
		require.NoError(t, newMover().move(ctx, mv, installRecord{}, func() error { return nil }))
	}

	conns, err := persisfile.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	for owner, v2Conn := range map[string]*connection.Connection{namespace.DefaultName: shared, "ops": work} {
		got, err := conns.Get(ctx, connection.Key{Workspace: owner, Name: v2Conn.Name})
		require.NoError(t, err, owner)
		assert.Equal(t, v2Conn.ID, got.ID, "the connection of %s moved with its ID", owner)
		state, err := conns.TokenState(ctx, got)
		require.NoError(t, err)
		assert.Equal(t, "rt-"+v2Conn.Name, state.RefreshToken)
	}
	moved, err := conns.Get(ctx, connection.Key{Workspace: "ops", Name: work.Name})
	require.NoError(t, err)
	_, err = conns.Catalog(ctx, moved, "gmail")
	require.NoError(t, err)
	_, err = conns.Get(ctx, connection.Key{Workspace: secret.GlobalWorkspace, Name: shared.Name})
	require.ErrorIs(t, err, connection.ErrNotFound, ".global owns no connection while namespaces are on")
	_, err = conns.Get(ctx, connection.NotificationKey())
	require.NoError(t, err)
	all, err := conns.ListAll(ctx)
	require.NoError(t, err)
	assert.Len(t, all, 3, "each connection exists once")
}

// A v2 connections directory that is a link is read where it points, so
// the connections it holds move too.
func TestConnectionsPlannerReadsLinkedDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symbolic links needs a privilege on Windows")
	}
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	cfg := v2Install(root)
	data := cfg.Paths.DataDir
	elsewhere := filepath.Join(root, "elsewhere")
	require.NoError(t, os.MkdirAll(elsewhere, 0o750))
	require.NoError(t, os.MkdirAll(data, 0o750))
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(data, "connections")))
	v2Conns := v2ConnectionStore(t, cfg)
	_, err := v2Conns.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "work-google", Provider: connection.ProviderGoogle, App: "app-1",
		Grant: connection.GrantAuthorizationCode, Services: []connection.Service{{Name: "gmail", Access: connection.AccessRead}},
	})
	require.NoError(t, err)

	report := &Report{}
	require.NoError(t, addConnectionMoves(cfg, workspacePlan{names: map[string]string{"ops": "ops"}}, report))
	assert.Contains(t, report.Moves, ReportMove{
		From: filepath.Join(data, "connections", "ops"),
		To:   filepath.Join(data, "namespaces", "ops", "settings", "connections"),
	})
}

// v2ConnectionStore opens the connection store as v2 keeps it, with every
// workspace's connections under <data_dir>/connections.
func v2ConnectionStore(t *testing.T, cfg *config.Config) connection.Store {
	t.Helper()
	enc, err := persisfile.NewServerStores(cfg).Encryptor()
	require.NoError(t, err)
	backend := persisfile.NewBackend(cfg.Paths)
	store, err := persisfile.NewConnectionStore(
		backend.Collection(persis.CollectionOAuthApps),
		backend.Collection(persis.CollectionConnections),
		backend.Collection(persis.CollectionConnectionTokens),
		backend.Collection(persis.CollectionConnectionCatalogs),
		backend.Lock(persis.CollectionConnections),
		enc,
	)
	require.NoError(t, err)
	return store
}
