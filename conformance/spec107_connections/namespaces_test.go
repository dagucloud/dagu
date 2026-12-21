// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"context"
	"encoding/hex"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// defaultExport is token_export.yaml writing default.hex, for the run in
// the default namespace.
const defaultExport = `working_dir: .
secrets:
  - name: API_TOKEN
    provider: connection
    key: work-api
steps:
  - id: export
    run: printf %s "$API_TOKEN" | od -An -tx1 | tr -d ' \n' > default.hex
`

// TestConnectionsMoveIntoNamespaces proves RFC 025 criterion 10 and Spec 107
// "v3.0". On v2, workspace ops and the DAGs without a workspace label each
// have a connection work-api whose token needs a refresh. After the first
// start, ops's is namespace ops's, and the other is the default namespace's.
// Each exists once, in its namespace's settings, and a run in its namespace
// refreshes its token.
func TestConnectionsMoveIntoNamespaces(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell snippets")
	}

	_, env, _ := newHome(t)
	data := dataDir(env)
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: data, WorkspacesDir: filepath.Join(data, "workspaces")}}
	workspaces, err := file.NewServerStores(cfg).WorkspaceStore()
	require.NoError(t, err)
	require.NoError(t, workspaces.Create(context.Background(), workspace.NewWorkspace("ops", "")))
	store := v2ConnectionStore(t, cfg)
	endpoint, refreshes := newRefreshEndpoint(t)
	for _, owner := range []string{"ops", secret.GlobalWorkspace} {
		addExportConnection(t, store, owner, endpoint.URL, true, 2*time.Hour)
	}

	dagu := harness.NewRunner(t)
	dagu.RunWithEnv(env, inOps("start", "token_export.yaml")...).ExpectExitCode(0)
	dagu.ExpectFileContent("token.hex", hex.EncodeToString([]byte(refreshedToken)))
	require.EqualValues(t, 1, refreshes.Load())

	dagu.WriteFile("default_export.yaml", defaultExport)
	dagu.RunWithEnv(env, "start", "default_export.yaml").ExpectExitCode(0)
	dagu.ExpectFileContent("default.hex", hex.EncodeToString([]byte(refreshedToken)))
	require.EqualValues(t, 2, refreshes.Load())

	for _, namespace := range []string{"ops", "default"} {
		require.FileExists(t, filepath.Join(data, "namespaces", namespace, "settings", "connections", "work-api.json"))
	}
	for _, v2 := range []string{"connections", "connection-tokens"} {
		for _, workspace := range []string{"ops", secret.GlobalWorkspace} {
			require.NoDirExists(t, filepath.Join(data, v2, workspace), "no connection stays in v2's place")
		}
	}
}

// v2ConnectionStore opens the connection store of the home that cfg
// describes as v2 keeps it, with every workspace's connections under
// <data_dir>/connections.
func v2ConnectionStore(t *testing.T, cfg *config.Config) connection.Store {
	t.Helper()
	enc, err := file.NewServerStores(cfg).Encryptor()
	require.NoError(t, err)
	backend := file.NewBackend(cfg.Paths)
	store, err := file.NewConnectionStore(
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
