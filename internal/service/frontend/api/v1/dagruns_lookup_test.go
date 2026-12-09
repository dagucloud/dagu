// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A 404 tells a client that a run does not exist, so a run that is stored but
// cannot be read must answer a 5xx instead.
func TestDAGRunLookupStatus(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	ctx := t.Context()
	const name = "lookup_dag"
	// statusless is a DAG whose only run holds no status yet.
	const statusless = "statusless_dag"
	spec := "steps:\n  - name: s\n    run: echo ok\n"
	for _, dagName := range []string{name, statusless} {
		_ = server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
			Name: dagName, Spec: &spec,
		}).ExpectStatus(http.StatusCreated).Send(t)
	}

	create := func(dagName, runID string, root ir.DAGRunRef, write bool) {
		dag := &ir.DAG{Name: dagName, YamlData: []byte(spec)}
		attempt, err := server.DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), runID,
			persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		if write {
			status := ir.InitialStatus(dag)
			status.DAGRunID = runID
			status.AttemptID = attempt.ID()
			status.Status = ir.Succeeded
			status.Root = root
			require.NoError(t, attempt.Write(ctx, status))
		}
		require.NoError(t, attempt.Close(ctx))
	}
	// corrupt replaces the status of a run with a line that cannot be parsed.
	corrupt := func(runID string) {
		var found bool
		require.NoError(t, filepath.WalkDir(server.Config.Paths.DAGRunsDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() != "status.jsonl" || !strings.Contains(path, runID) {
				return err
			}
			found = true
			return os.WriteFile(path, []byte("{broken\n"), 0o600)
		}))
		require.True(t, found)
	}

	create(name, "no-status", ir.DAGRunRef{}, false)
	create(name, "corrupt", ir.DAGRunRef{}, true)
	corrupt("corrupt")
	create(name, "parent", ir.DAGRunRef{}, true)
	create(name, "sub-no-status", ir.NewDAGRunRef(name, "parent"), false)
	create(name, "sub-corrupt", ir.NewDAGRunRef(name, "parent"), true)
	corrupt("sub-corrupt")
	create(statusless, "only", ir.DAGRunRef{}, false)

	// Suffixes of the read routes that depend on the run status.
	statusRoutes := []string{
		"", "/log", "/log/download", "/steps/s/log", "/steps/s/log/download",
		"/steps/log/download", "/steps/s/messages", "/steps/s/foreach",
		"/node-runs", "/artifacts", "/artifacts/preview?path=a", "/artifacts/download?path=a",
	}
	rootRoutes := append([]string{
		"/sub-dag-runs", "/steps/s/outputs", "/steps/s/samples", "/steps/s/events", "/steps/s/availability",
		"/dequeue",
	}, statusRoutes...)

	// Suffixes of the routes that accept "latest" for the run ID.
	latestRoutes := []string{"", "/spec", "/outputs", "/artifacts", "/steps/s/outputs", "/steps/s/samples"}

	check := func(t *testing.T, path string, want int) {
		t.Helper()
		resp := server.Client().Get(path).Send(t)
		assert.Equal(t, want, resp.Response.StatusCode(), path)
	}
	retry := func(t *testing.T, dagName, runID string, want int) {
		t.Helper()
		path := "/api/v1/dag-runs/" + dagName + "/" + runID + "/retry"
		resp := server.Client().Post(path, api.RetryDAGRunJSONRequestBody{DagRunId: runID}).Send(t)
		assert.Equal(t, want, resp.Response.StatusCode(), path)
	}
	root := "/api/v1/dag-runs/" + name + "/"
	sub := root + "parent/sub-dag-runs/"

	t.Run("Absent", func(t *testing.T) {
		for _, route := range append([]string{"/spec", "/outputs"}, rootRoutes...) {
			check(t, root+"absent"+route, http.StatusNotFound)
		}
		for _, route := range append([]string{"/spec"}, statusRoutes...) {
			check(t, sub+"absent"+route, http.StatusNotFound)
		}
		check(t, "/api/v1/dags/"+name+"/dag-runs/absent", http.StatusNotFound)
		// "latest" of a DAG that never ran is absent too.
		for _, route := range latestRoutes {
			check(t, "/api/v1/dag-runs/never_ran/latest"+route, http.StatusNotFound)
		}
		assert.Equal(t, http.StatusNotFound, server.Client().Delete(root+"absent").Send(t).Response.StatusCode())
		retry(t, name, "absent", http.StatusNotFound)
		retry(t, "never_ran", "latest", http.StatusNotFound)
	})

	t.Run("NoStatus", func(t *testing.T) {
		for _, route := range append([]string{"/spec", "/outputs"}, rootRoutes...) {
			check(t, root+"no-status"+route, http.StatusInternalServerError)
		}
		for _, route := range append([]string{"/spec"}, statusRoutes...) {
			check(t, sub+"sub-no-status"+route, http.StatusInternalServerError)
		}
		check(t, "/api/v1/dags/"+name+"/dag-runs/no-status", http.StatusInternalServerError)
		assert.Equal(t, http.StatusInternalServerError, server.Client().Delete(root+"no-status").Send(t).Response.StatusCode())
		retry(t, name, "no-status", http.StatusInternalServerError)
		// The latest run of a DAG that has a run is not absent, even before
		// that run writes its first status.
		for _, route := range latestRoutes {
			check(t, "/api/v1/dag-runs/"+statusless+"/latest"+route, http.StatusInternalServerError)
		}
		check(t, "/api/v1/dags/"+statusless+"/dag-runs/latest", http.StatusInternalServerError)
		retry(t, statusless, "latest", http.StatusInternalServerError)
	})

	t.Run("Corrupt", func(t *testing.T) {
		for _, route := range rootRoutes {
			check(t, root+"corrupt"+route, http.StatusInternalServerError)
		}
		for _, route := range statusRoutes {
			check(t, sub+"sub-corrupt"+route, http.StatusInternalServerError)
		}
		check(t, "/api/v1/dags/"+name+"/dag-runs/corrupt", http.StatusInternalServerError)
		// The parent may record the child under its own DAG name, so a child
		// is not known to be absent while the parent cannot be read.
		check(t, root+"corrupt/sub-dag-runs/absent", http.StatusInternalServerError)
		check(t, root+"corrupt/sub-dag-runs/absent/spec", http.StatusInternalServerError)
	})
}
