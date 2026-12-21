// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"context"
	"encoding/hex"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// unlabeledExport is token_export.yaml without the workspace label, a DAG
// of the default namespace.
const unlabeledExport = `working_dir: .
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
// start with namespaces on, ops's is namespace ops's, and the other is the
// default namespace's. Each exists once, in its namespace's settings, and a
// run in its namespace refreshes its token.
func TestConnectionsMoveIntoNamespaces(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell snippets")
	}

	env, store := connections(t)
	data := dataDir(env)
	workspaces, err := file.NewServerStores(&config.Config{Paths: config.PathsConfig{
		DataDir: data, WorkspacesDir: filepath.Join(data, "workspaces"),
	}}).WorkspaceStore()
	require.NoError(t, err)
	require.NoError(t, workspaces.Create(context.Background(), workspace.NewWorkspace("ops", "")))
	endpoint, refreshes := newRefreshEndpoint(t)
	for _, owner := range []string{"ops", secret.GlobalWorkspace} {
		addExportConnection(t, store, owner, endpoint.URL, true, 2*time.Hour)
	}

	dagu := harness.NewRunner(t)
	env = append(slices.Clone(env), "DAGU_EXPERIMENTAL_NAMESPACES=true")
	dagu.RunWithEnv(env, "start", "--namespace", "ops", "token_export.yaml").ExpectExitCode(0)
	dagu.ExpectFileContent("token.hex", hex.EncodeToString([]byte(refreshedToken)))
	require.EqualValues(t, 1, refreshes.Load())

	dagu.WriteFile("unlabeled_export.yaml", unlabeledExport)
	dagu.RunWithEnv(env, "start", "unlabeled_export.yaml").ExpectExitCode(0)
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
