// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/replaycache"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The cache is keyed by the DAG name, which differs from the file name here.
func TestClearDAGBrowserCache(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t)
	dag := server.DAG(t, `name: billing
steps:
  - name: "1"
    run: echo "hello"
`)
	fileName := strings.TrimSuffix(filepath.Base(dag.Location), filepath.Ext(dag.Location))
	seedBrowserReplayCache(t, server, "billing", "login", "download")

	assert.Equal(t, []string{"login"}, clearBrowserCache(t, server, fileName+"/browser-cache?step=login", ""))
	assert.Equal(t, []string{"download"}, clearBrowserCache(t, server, fileName+"/browser-cache", ""))
	assert.Empty(t, clearBrowserCache(t, server, fileName+"/browser-cache", ""))
}

func TestClearDAGBrowserCacheUnknownDAG(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t)
	server.Client().Delete("/api/v1/dags/missing/browser-cache").
		ExpectStatus(http.StatusNotFound).
		Send(t)
}

func TestClearDAGBrowserCacheRequiresExecute(t *testing.T) {
	t.Parallel()

	server := setupBuiltinAuthServer(t)
	adminToken := getAdminToken(t, server)
	viewerKey := createAPIKeyForRole(t, server, adminToken, "viewer-browser-cache", api.UserRoleViewer)
	operatorKey := createAPIKeyForRole(t, server, adminToken, "operator-browser-cache", api.UserRoleOperator)

	spec := fmt.Sprintf(`
steps:
  - %s
`, test.ShellQuote("exit 0"))
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: "billing",
		Spec: &spec,
	}).
		WithBearerToken(adminToken).
		ExpectStatus(http.StatusCreated).
		Send(t)
	seedBrowserReplayCache(t, server, "billing", "login")

	server.Client().Delete("/api/v1/dags/billing/browser-cache").
		WithBearerToken(viewerKey).
		ExpectStatus(http.StatusForbidden).
		Send(t)
	assert.Equal(t, []string{"login"}, clearBrowserCache(t, server, "billing/browser-cache", operatorKey))
}

// Clearing a DAG's browser cache in a namespace keeps the recordings of the
// DAGs of the same name in other namespaces and in the library (Spec 102).
func TestClearDAGBrowserCacheInNamespace(t *testing.T) {
	t.Parallel()

	server, token := setupLibraryServer(t)
	type scope struct {
		namespace string
		library   bool
	}
	scopes := []scope{{"infra", false}, {"payments", false}, {"infra", true}, {"", false}}
	for _, s := range scopes {
		seedBrowserReplayCacheIn(t, server, s.namespace, s.library, "etl", "login")
	}

	// Each request clears the scope at its position and keeps those after it.
	for i, name := range []string{"infra", "payments"} {
		assert.Equal(t, []string{"login"}, clearBrowserCache(t, server, "etl/browser-cache?namespace="+name, token), name)
		for j, other := range scopes {
			var want []string
			if j > i {
				want = []string{"login"}
			}
			assert.Equal(t, want, browserReplayCacheSteps(t, server, other.namespace, other.library, "etl"),
				"after clearing in %s, %+v", name, other)
		}
	}
}

// A name that only the library holds is not found: the operation addresses
// the recordings of the namespace's own DAGs, not those of a library DAG.
func TestClearDAGBrowserCacheOfLibraryDAG(t *testing.T) {
	t.Parallel()

	server, token := setupLibraryServer(t)
	require.NoError(t, os.WriteFile(filepath.Join(server.Config.Paths.AltDAGsDir, "trial.yaml"), []byte(libraryTestDAG), 0o600))

	server.Client().Delete("/api/v1/dags/trial/browser-cache?namespace=infra").
		WithBearerToken(token).
		ExpectStatus(http.StatusNotFound).
		Send(t)
}

func seedBrowserReplayCache(t *testing.T, server test.Server, dagName string, steps ...string) {
	t.Helper()
	seedBrowserReplayCacheIn(t, server, "", false, dagName, steps...)
}

// seedBrowserReplayCacheIn records steps of the DAG called dagName in the
// namespace called namespaceName, or in its library when library is set.
func seedBrowserReplayCacheIn(t *testing.T, server test.Server, namespaceName string, library bool, dagName string, steps ...string) {
	t.Helper()
	cache := browserReplayCacheIn(t, server, namespaceName, library)
	for _, step := range steps {
		path := cache.Path(dagName, step)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))
	}
}

// clearBrowserCache sends the request under /api/v1/dags/ and returns the
// removed steps. An empty token sends no credentials.
func clearBrowserCache(t *testing.T, server test.Server, path, token string) []string {
	t.Helper()
	req := server.Client().Delete("/api/v1/dags/" + path)
	if token != "" {
		req = req.WithBearerToken(token)
	}
	resp := req.ExpectStatus(http.StatusOK).Send(t)

	var body api.DAGBrowserCacheClearResult
	resp.Unmarshal(t, &body)
	return body.Steps
}

func browserReplayCacheIn(t *testing.T, server test.Server, namespaceName string, library bool) *replaycache.Store {
	t.Helper()
	dir, err := server.Config.RecordingsDir(namespaceName, library)
	require.NoError(t, err)
	return replaycache.New(filepath.Join(dir, browserhost.DataDirName))
}

func browserReplayCacheSteps(t *testing.T, server test.Server, namespaceName string, library bool, dagName string) []string {
	t.Helper()
	steps, err := browserReplayCacheIn(t, server, namespaceName, library).Steps(dagName)
	require.NoError(t, err)
	return steps
}
