// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const libraryTestDAG = "steps:\n  - id: from_library\n    run: echo library\n"

// setupLibraryServer is setupNamespaceDAGsServer with a library that holds
// etl, the name of a DAG of infra and of payments.
func setupLibraryServer(t *testing.T) (test.Server, string) {
	t.Helper()
	return setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Paths.AltDAGsDir = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library")
		require.NoError(t, os.MkdirAll(cfg.Paths.AltDAGsDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.AltDAGsDir, "etl.yaml"), []byte(libraryTestDAG), 0o600))
	})
}

// writeLibraryRun records a succeeded run of the library DAG etl in the
// library runs of the namespace called name.
func writeLibraryRun(t *testing.T, server test.Server, name, runID string) {
	t.Helper()
	ctx := context.Background()
	p, err := namespaceregistry.New(server.Config.Paths.DataDir).Get(ctx, name)
	require.NoError(t, err)
	stores, err := file.NewNamespaceStores(ctx, server.Config, file.NewServerStores(server.Config), p, file.NamespaceStoreOptions{})
	require.NoError(t, err)
	attempt, err := stores.Library().DAGRunRepository.CreateAttempt(ctx, &ir.DAG{Name: "etl"}, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: "etl", DAGRunID: runID, Status: ir.Succeeded}))
	require.NoError(t, attempt.Close(ctx))
}

// library=true addresses the library DAG and its runs in the namespace, apart
// from the namespace's DAG of the same name (Spec 102 "Runs of Library
// DAGs").
func TestNamespaceParam_LibraryRuns(t *testing.T) {
	t.Parallel()
	server, token := setupLibraryServer(t)
	writeLibraryRun(t, server, "infra", "lib-1")

	spec := func(path string) string {
		var body api.GetDAGSpec200JSONResponse
		namespaceGet(t, server, token, path).Unmarshal(t, &body)
		return body.Spec
	}
	assert.Contains(t, spec("/api/v1/dags/etl/spec?namespace=infra&library=true"), "from_library")
	assert.NotContains(t, spec("/api/v1/dags/etl/spec?namespace=infra"), "from_library")
	assert.Equal(t, []string{"etl"}, listedDAGNames(t, server, token, "/api/v1/dags?namespace=payments&library=true"))

	// A search with library=true covers the library alone, and marks its
	// results.
	var found api.DAGSearchFeedResponse
	server.Client().Get("/api/v1/search/dags?q=from_library&namespace=infra&library=true").WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &found)
	require.Len(t, found.Results, 1)
	assert.Equal(t, "etl", found.Results[0].FileName)
	require.NotNil(t, found.Results[0].Library)
	assert.True(t, *found.Results[0].Library)
	server.Client().Get("/api/v1/search/dags?q=from_library&namespace=infra").WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &found)
	assert.Empty(t, found.Results)

	server.Client().Get("/api/v1/dag-runs/etl/lib-1?namespace=infra&library=true").WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t)
	for _, path := range []string{
		"/api/v1/dag-runs/etl/lib-1?namespace=infra",
		"/api/v1/dag-runs/etl/lib-1?namespace=payments&library=true",
	} {
		assert.Equal(t, http.StatusNotFound, namespaceGet(t, server, token, path).Response.StatusCode(), path)
	}
	var history api.GetDAGDAGRunHistory200JSONResponse
	server.Client().Get("/api/v1/dags/etl/dag-runs?namespace=infra&library=true").WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &history)
	require.Len(t, history.DagRuns, 1)
	assert.Equal(t, "lib-1", history.DagRuns[0].DagRunId)
}

// A library DAG starts with library=true in a namespace without a DAG of its
// name, runs from the library's file, and its run is read only as a library
// run, and retried there.
func TestNamespaceParam_LibraryStart(t *testing.T) {
	t.Parallel()
	server, token := setupLibraryServer(t)

	resp := server.Client().Post("/api/v1/dags/etl/start?library=true", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var started api.ExecuteDAG200JSONResponse
	resp.Unmarshal(t, &started)
	succeeded := func(details api.DAGRunDetails) bool { return details.Status == api.Status(ir.Succeeded) }
	first := waitNamespaceRun(t, server, token, "default&library=true", "etl", started.DagRunId, succeeded)
	require.NotNil(t, first.AttemptId)
	assert.Equal(t, http.StatusNotFound,
		namespaceGet(t, server, token, "/api/v1/dag-runs/etl/"+started.DagRunId).Response.StatusCode())

	// The retry records a new attempt of the library run.
	server.Client().Post("/api/v1/dag-runs/etl/"+started.DagRunId+"/retry?library=true", api.RetryDAGRunJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	waitNamespaceRun(t, server, token, "default&library=true", "etl", started.DagRunId, func(details api.DAGRunDetails) bool {
		return succeeded(details) && details.AttemptId != nil && *details.AttemptId != *first.AttemptId
	})

	// A file that no longer loads is refused before any retry starts.
	require.NoError(t, os.WriteFile(filepath.Join(server.Config.Paths.AltDAGsDir, "etl.yaml"), []byte("steps: [\n"), 0o600))
	resp = server.Client().Post("/api/v1/dag-runs/etl/"+started.DagRunId+"/retry?library=true", api.RetryDAGRunJSONRequestBody{}).
		WithBearerToken(token).Send(t)
	require.Equal(t, http.StatusConflict, resp.Response.StatusCode(), errorMessage(t, resp))
	assert.Contains(t, errorMessage(t, resp), "does not load")
}

// A library DAG listed through a file symlink inside the library starts
// under the link's name, so its history lists the run and a retry records
// a new attempt of it.
func TestNamespaceParam_LibraryStartThroughLink(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.DAGDiscovery.Symlinks = true
		// The library directory is itself a link.
		files := filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library-files")
		require.NoError(t, os.MkdirAll(files, 0o750))
		cfg.Paths.AltDAGsDir = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library")
		if err := os.Symlink(files, cfg.Paths.AltDAGsDir); err != nil {
			t.Skipf("symlinks are unavailable: %v", err)
		}
		// The link's file lies in a directory that discovery that is not
		// recursive does not list.
		nested := filepath.Join(cfg.Paths.AltDAGsDir, "shared", "nested.yaml")
		require.NoError(t, os.MkdirAll(filepath.Dir(nested), 0o750))
		require.NoError(t, os.WriteFile(nested, []byte(libraryTestDAG), 0o600))
		if err := os.Symlink(nested, filepath.Join(cfg.Paths.AltDAGsDir, "alias.yaml")); err != nil {
			t.Skipf("symlinks are unavailable: %v", err)
		}
	})

	resp := server.Client().Post("/api/v1/dags/alias/start?library=true", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var started api.ExecuteDAG200JSONResponse
	resp.Unmarshal(t, &started)
	succeeded := func(details api.DAGRunDetails) bool { return details.Status == api.Status(ir.Succeeded) }
	first := waitNamespaceRun(t, server, token, "default&library=true", "alias", started.DagRunId, succeeded)
	require.NotNil(t, first.AttemptId)

	var history api.GetDAGDAGRunHistory200JSONResponse
	server.Client().Get("/api/v1/dags/alias/dag-runs?library=true").WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &history)
	require.Len(t, history.DagRuns, 1)
	assert.Equal(t, started.DagRunId, history.DagRuns[0].DagRunId)

	server.Client().Post("/api/v1/dag-runs/alias/"+started.DagRunId+"/retry?library=true", api.RetryDAGRunJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	waitNamespaceRun(t, server, token, "default&library=true", "alias", started.DagRunId, func(details api.DAGRunDetails) bool {
		return succeeded(details) && details.AttemptId != nil && *details.AttemptId != *first.AttemptId
	})
}

// library is refused where it is not taken, and a caller with no role in
// the namespace gets 404 for its library runs.
func TestNamespaceParam_LibraryRefusals(t *testing.T) {
	t.Parallel()
	server, adminToken := setupLibraryServer(t)
	writeLibraryRun(t, server, "infra", "lib-1")

	for _, value := range []string{"true", "false"} {
		resp := server.Client().Post("/api/v1/dags/etl/enqueue?namespace=infra&library="+value, api.EnqueueDAGDAGRunJSONRequestBody{}).
			WithBearerToken(adminToken).Send(t)
		require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode(), value)
		assert.Contains(t, errorMessage(t, resp), "does not take the library parameter")
	}

	for path, message := range map[string]string{
		"/api/v1/dags/etl?namespace=infra&library=maybe":             "must be true or false",
		"/api/v1/dags/etl?namespace=infra&library=true&library=true": "given 2 times",
		"/api/v1/dags/etl?namespace=infra&namespace=payments":        "given 2 times",
	} {
		resp := namespaceGet(t, server, adminToken, path)
		require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode(), path)
		assert.Contains(t, errorMessage(t, resp), message, path)
	}

	// An explicit start of a library DAG is refused in a namespace that has a
	// DAG of the same name (Spec 102 "Runs of Library DAGs").
	resp := server.Client().Post("/api/v1/dags/etl/start?namespace=infra&library=true", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(adminToken).Send(t)
	require.Equal(t, http.StatusConflict, resp.Response.StatusCode(), errorMessage(t, resp))
	assert.Contains(t, errorMessage(t, resp), "which has a DAG named etl")

	// A namespace file of the name that does not load shadows the library
	// DAG too.
	writeNamespaceSpec(t, server, "default", "etl", "steps: [\n")
	resp = server.Client().Post("/api/v1/dags/etl/start?library=true", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(adminToken).Send(t)
	require.Equal(t, http.StatusConflict, resp.Response.StatusCode(), errorMessage(t, resp))
	assert.Contains(t, errorMessage(t, resp), "until its DAG named etl can be read")

	// So does one that migration blocked for its workspace label, which a
	// direct lookup still answers with 404.
	writeNamespaceSpec(t, server, "default", "etl", "labels:\n  - workspace: nowhere\n"+libraryTestDAG)
	etl, err := filepath.EvalSymlinks(filepath.Join(server.Config.Paths.DAGsDir, "etl.yaml"))
	require.NoError(t, err)
	registry := namespaceregistry.New(server.Config.Paths.DataDir)
	require.NoError(t, registry.RecordUnsettled(context.Background(), map[string]string{etl: "workspace=nowhere"}, nil))
	resp = server.Client().Post("/api/v1/dags/etl/start?library=true", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(adminToken).Send(t)
	require.Equal(t, http.StatusConflict, resp.Response.StatusCode(), errorMessage(t, resp))
	assert.Contains(t, errorMessage(t, resp), `could not place its workspace label "workspace=nowhere"`)
	resp = namespaceGet(t, server, adminToken, "/api/v1/dags/etl")
	require.Equal(t, http.StatusNotFound, resp.Response.StatusCode(), errorMessage(t, resp))
	require.NoError(t, registry.RecordUnsettled(context.Background(), nil, nil))
	require.NoError(t, os.Remove(filepath.Join(server.Config.Paths.DAGsDir, "etl.yaml")))

	// Without library, a name the namespace lacks never starts the library
	// DAG of that name.
	resp = server.Client().Post("/api/v1/dags/etl/start", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(adminToken).Send(t)
	require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode(), errorMessage(t, resp))
	assert.Contains(t, errorMessage(t, resp), "etl is a library DAG, not a DAG of namespace default: start it with library=true")

	// A library run keeps its file's name, which its retries read.
	rename := "renamed"
	resp = server.Client().Post("/api/v1/dags/etl/start?library=true", api.ExecuteDAGJSONRequestBody{DagName: &rename}).
		WithBearerToken(adminToken).Send(t)
	require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "dagName cannot rename")

	// A remote node may not keep library runs apart, so library never
	// reaches one.
	resp = namespaceGet(t, server, adminToken, "/api/v1/dag-runs/etl/lib-1?namespace=infra&library=true&remoteNode=other")
	require.Equal(t, http.StatusBadRequest, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "not served through remote nodes")

	viewer := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	resp = namespaceGet(t, server, viewer.Key, "/api/v1/dag-runs/etl/lib-1?namespace=infra&library=true")
	require.Equal(t, http.StatusNotFound, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), `namespace "infra" not found`)
}

// With library=true, a save reaches the library DAG of the name, also in a
// namespace with a DAG of that name, and only an admin's save does.
func TestNamespaceParam_LibrarySave(t *testing.T) {
	t.Parallel()
	server, adminToken := setupLibraryServer(t)
	const saved = "steps:\n  - id: saved\n    run: echo saved\n"
	put := func(token, path string) *test.Response {
		return server.Client().Put(path, api.UpdateDAGSpecJSONRequestBody{Spec: saved}).WithBearerToken(token).Send(t)
	}

	resp := put(adminToken, "/api/v1/dags/etl/spec?namespace=infra&library=true")
	require.Equal(t, http.StatusOK, resp.Response.StatusCode(), errorMessage(t, resp))
	library, err := os.ReadFile(filepath.Join(server.Config.Paths.AltDAGsDir, "etl.yaml"))
	require.NoError(t, err)
	assert.Equal(t, saved, string(library))
	paths, err := server.Config.NamespacePaths("infra")
	require.NoError(t, err)
	own, err := os.ReadFile(filepath.Join(paths.DAGsDir, "etl.yaml"))
	require.NoError(t, err)
	assert.Equal(t, namespaceTestDAG, string(own))

	// A name the library lacks is not found, though the namespace has it.
	resp = put(adminToken, "/api/v1/dags/report/spec?namespace=infra&library=true")
	assert.Equal(t, http.StatusNotFound, resp.Response.StatusCode(), errorMessage(t, resp))

	developer := createAPIKey(t, server, adminToken, newNamespaceAPIKeyRequest("infra-developer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleDeveloper}))
	resp = put(developer.Key, "/api/v1/dags/etl/spec?namespace=infra&library=true")
	require.Equal(t, http.StatusForbidden, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "only an admin changes it")
}

// Without paths.alt_dags_dir, library=true answers 404 and says how to set
// the library up.
func TestNamespaceParam_NoLibrary(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	resp := namespaceGet(t, server, token, "/api/v1/dags?namespace=infra&library=true")
	require.Equal(t, http.StatusNotFound, resp.Response.StatusCode())
	assert.Contains(t, errorMessage(t, resp), "set paths.alt_dags_dir")
}
