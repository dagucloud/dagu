// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"encoding/json"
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
	"github.com/dagucloud/dagu/v2/internal/persis/store"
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
	var v2Conns connection.Store
	add := func(workspace, name string) *connection.Connection {
		t.Helper()
		v2Conns = v2ConnectionStore(t, cfg, workspace)
		created, err := v2Conns.Create(ctx, &connection.Connection{
			Name:     name,
			Provider: connection.ProviderGoogle,
			App:      "app-1",
			Grant:    connection.GrantAuthorizationCode,
			Services: []connection.Service{{Name: "gmail", Access: connection.AccessRead}},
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
	_, err := v2Conns.SaveCatalog(ctx, work, &connection.Catalog{Service: "gmail", Tools: []connection.Tool{{Name: "search"}}})
	require.NoError(t, err)
	add("", connection.NotificationName)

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
		got, err := conns.Get(ctx, connection.Key{Namespace: owner, Name: v2Conn.Name})
		require.NoError(t, err, owner)
		assert.Equal(t, v2Conn.ID, got.ID, "the connection of %s moved with its ID", owner)
		state, err := conns.TokenState(ctx, got)
		require.NoError(t, err)
		assert.Equal(t, "rt-"+v2Conn.Name, state.RefreshToken)
	}
	moved, err := conns.Get(ctx, connection.Key{Namespace: "ops", Name: work.Name})
	require.NoError(t, err)
	_, err = conns.Catalog(ctx, moved, "gmail")
	require.NoError(t, err)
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
	_, err := v2ConnectionStore(t, cfg, "ops").Create(ctx, &connection.Connection{
		Name: "work-google", Provider: connection.ProviderGoogle, App: "app-1",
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

// v2ConnectionStore opens the connections of workspace as v2 keeps them:
// below the workspace's name in each collection under <data_dir>, each
// record naming the workspace. The empty workspace holds the notification
// connection, which v3.0 keeps in the same place.
func v2ConnectionStore(t *testing.T, cfg *config.Config, workspace string) connection.Store {
	t.Helper()
	enc, err := persisfile.NewServerStores(cfg).Encryptor()
	require.NoError(t, err)
	backend := persisfile.NewBackend(cfg.Paths)
	apps, lock := backend.Collection(persis.CollectionOAuthApps), backend.Lock(persis.CollectionConnections)
	if workspace == "" {
		server, err := persisfile.NewConnectionStore(apps, backend.Collection(persis.CollectionConnections),
			backend.Collection(persis.CollectionConnectionTokens), backend.Collection(persis.CollectionConnectionCatalogs), lock, enc)
		require.NoError(t, err)
		return server
	}
	under := func(dir string) persis.Collection {
		return persisfile.NewCollection(filepath.Join(cfg.Paths.DataDir, dir, workspace))
	}
	// A namespace's store names records by name alone, as v2 does below the
	// workspace. It takes a namespace name, which .global is not.
	owner := workspace
	if owner == secret.GlobalWorkspace {
		owner = namespace.DefaultName
	}
	conns := under("connections")
	s, err := store.NewNamespaceConnectionStore(owner, apps, conns, under("connection-tokens"), under("connection-catalogs"), lock, enc)
	require.NoError(t, err)
	return v2Store{Store: s, conns: conns, owner: owner, workspace: workspace}
}

// v2Store creates connections whose records name their v2 workspace.
type v2Store struct {
	connection.Store
	conns            persis.Collection
	owner, workspace string
}

func (s v2Store) Create(ctx context.Context, conn *connection.Connection) (*connection.Connection, error) {
	in := *conn
	in.Namespace = s.owner
	created, err := s.Store.Create(ctx, &in)
	if err != nil {
		return nil, err
	}
	rec, err := s.conns.Get(ctx, created.Name)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	if err := json.Unmarshal(rec.Data, &fields); err != nil {
		return nil, err
	}
	fields["workspace"] = s.workspace
	if rec.Data, err = json.Marshal(fields); err != nil {
		return nil, err
	}
	return created, s.conns.Put(ctx, rec)
}
