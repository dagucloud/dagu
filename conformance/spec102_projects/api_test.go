// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_projects_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestAPIChoosesProject proves Spec 102 "Choosing a Project", API: a DAG
// path addresses the project its project parameter names, without regard
// to case, else the default project; a run started there runs in that
// project and is read only through it; a missing project gets 404; and a
// request for a DAG the project lacks gets 404 naming the projects that
// have one.
func TestAPIChoosesProject(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	port := harness.FreePort(t)
	server := in.dagu.StartWithEnv(in.env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	defer server.Stop()
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	// The server opens each project's stores once it has read the registry.
	require.Eventually(t, func() bool {
		for _, name := range []string{"day-ahead", "intraday"} {
			if code, _ := get(t, base+"/dags?namespace="+name); code != http.StatusOK {
				return false
			}
		}
		return true
	}, harness.WaitTimeout(t), 50*time.Millisecond)

	require.Equal(t, []string{"forecast"}, listedDAGs(t, base+"/dags?namespace=Intraday"))
	require.Contains(t, listedDAGs(t, base+"/dags"), "cleanup")
	require.NotContains(t, listedDAGs(t, base+"/dags"), "forecast")

	code, body := get(t, base+"/dags?namespace=nowhere")
	require.Equal(t, http.StatusNotFound, code, body)
	code, body = get(t, base+"/dags/forecast")
	require.Equal(t, http.StatusNotFound, code, body)
	require.Contains(t, body, "namespaces with a DAG of that name: intraday")

	code, body = post(t, base+"/dags/forecast/start?namespace=intraday", "", "{}")
	require.Equal(t, http.StatusOK, code, body)
	var started struct {
		DagRunID string `json:"dagRunId"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &started))
	run := base + "/dag-runs/forecast/" + started.DagRunID
	require.Eventually(t, func() bool {
		code, body := get(t, run+"?namespace=intraday")
		return code == http.StatusOK && strings.Contains(body, `"statusLabel":"succeeded"`)
	}, harness.WaitTimeout(t), 100*time.Millisecond)
	require.Equal(t, "intraday", in.namespaceOf(t, "forecast"))
	code, body = get(t, run)
	require.Equal(t, http.StatusNotFound, code, body)
}

// listedDAGs returns the file names of the DAGs that a DAG list answers.
func listedDAGs(t *testing.T, url string) []string {
	t.Helper()
	code, body := get(t, url)
	require.Equal(t, http.StatusOK, code, body)
	var list struct {
		DAGs []struct {
			FileName string `json:"fileName"`
		} `json:"dags"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	names := make([]string, 0, len(list.DAGs))
	for _, dag := range list.DAGs {
		names = append(names, dag.FileName)
	}
	return names
}

// TestAPIProjectSettings proves Spec 102 "Choosing a Project", API, for
// settings and the wiki: base config written through a project's API is
// that project's base.yaml, and its runs use it while the default project's
// base config stays as it was; a wiki page written through a project's API
// is a page of that project's wiki only.
func TestAPIProjectSettings(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	out := filepath.ToSlash(filepath.Join(in.out, "region"))
	region := filepath.Join(in.home, "namespaces", "intraday", "region.yaml")
	require.NoError(t, os.WriteFile(region, fmt.Appendf(nil,
		"steps:\n  - id: record\n    run: printf '%%s' \"$REGION\" > '%s'\n", out), 0o600))
	port := harness.FreePort(t)
	server := in.dagu.StartWithEnv(in.env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	defer server.Stop()
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	require.Eventually(t, func() bool {
		code, _ := get(t, base+"/settings/base-config?namespace=intraday")
		return code == http.StatusOK
	}, harness.WaitTimeout(t), 50*time.Millisecond)

	code, body := authorized(t, http.MethodPut, base+"/settings/base-config?namespace=intraday", "",
		`{"spec":"env:\n  - REGION: eu\n"}`)
	require.Equal(t, http.StatusOK, code, body)
	written, err := os.ReadFile(filepath.Join(in.home, "namespaces", "intraday", "base.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(written), "REGION: eu")
	code, body = get(t, base+"/settings/base-config")
	require.Equal(t, http.StatusOK, code, body)
	require.NotContains(t, body, "REGION")

	code, body = post(t, base+"/dags/region/start?namespace=intraday", "", "{}")
	require.Equal(t, http.StatusOK, code, body)
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(filepath.Join(in.out, "region"))
		return err == nil && string(data) == "eu"
	}, harness.WaitTimeout(t), 100*time.Millisecond)

	code, body = post(t, base+"/wiki?namespace=intraday", "", `{"id":"runbook","content":"# Runbook\n"}`)
	require.Equal(t, http.StatusCreated, code, body)
	require.FileExists(t, filepath.Join(in.home, "namespaces", "intraday", "wiki", "runbook.md"))
	code, body = get(t, base+"/wiki/page?namespace=intraday&path=runbook")
	require.Equal(t, http.StatusOK, code, body)
	code, body = get(t, base+"/wiki/page?path=runbook")
	require.Equal(t, http.StatusNotFound, code, body)
}

// TestAPICalendarInUseAcrossProjects proves Spec 102 "Server-Wide and
// Project State": calendars are server-wide, so a calendar that a DAG of
// another project than the default one uses is not deleted, and the
// refusal names the DAG with its project.
func TestAPICalendarInUseAcrossProjects(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	// The install has no library directory, which holds no DAGs then.
	calendars := filepath.Join(in.home, "calendars")
	require.NoError(t, os.MkdirAll(calendars, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(calendars, "trading-days.yaml"), []byte("holidays: []\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(in.home, "namespaces", "intraday", "settle.yaml"),
		[]byte("calendar: trading-days\nschedule: \"0 9 * * *\"\nsteps:\n  - run: \"true\"\n"), 0o600))
	server, base := startNamespacesServer(t, in)
	defer server.Stop()

	code, body := authorized(t, http.MethodDelete, base+"/calendars/trading-days", "", "")
	require.Equal(t, http.StatusConflict, code, body)
	require.Contains(t, body, "used by DAG settle (namespace intraday)")
	require.FileExists(t, filepath.Join(calendars, "trading-days.yaml"))
}

// startNamespacesServer starts dagu server on in and waits until every
// namespace's stores are open.
func startNamespacesServer(t *testing.T, in namespacesInstall) (*harness.Process, string) {
	t.Helper()
	port := harness.FreePort(t)
	server := in.dagu.StartWithEnv(in.env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	require.Eventually(t, func() bool {
		for _, name := range []string{"day-ahead", "intraday"} {
			if code, _ := get(t, base+"/dags?namespace="+name); code != http.StatusOK {
				return false
			}
		}
		return true
	}, harness.WaitTimeout(t), 50*time.Millisecond)
	return server, base
}

// TestAPILibraryRuns proves Spec 102 "Runs of Library DAGs": with library
// beside project, the API reads a library DAG's run in the project that ran
// it, also after a project DAG takes its name; without library, the name
// addresses the project's DAG.
func TestAPILibraryRuns(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	in.writeDAG(t, "library/report.yaml")
	library := filepath.Join(in.home, "library", "report.yaml")
	in.run(t, "start", "--namespace", "intraday", "--run-id", "lib-1", library).ExpectExitCode(0)
	require.NoError(t, os.WriteFile(filepath.Join(in.home, "namespaces", "intraday", "report.yaml"),
		[]byte("steps:\n  - id: own\n    run: \"true\"\n"), 0o600))
	server, base := startNamespacesServer(t, in)
	defer server.Stop()

	code, body := get(t, base+"/dag-runs/report/lib-1?namespace=intraday&library=true")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"statusLabel":"succeeded"`)
	code, body = get(t, base+"/dag-runs/report/lib-1?namespace=intraday")
	require.Equal(t, http.StatusNotFound, code, body)
	code, body = get(t, base+"/dag-runs/report/lib-1?namespace=day-ahead&library=true")
	require.Equal(t, http.StatusNotFound, code, body)

	code, body = get(t, base+"/dags/report/spec?namespace=intraday&library=true")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, "record")
	code, body = get(t, base+"/dags/report/spec?namespace=intraday")
	require.Equal(t, http.StatusOK, code, body)
	require.NotContains(t, body, "record")
}

// TestAPISearchAcrossProjects proves Spec 102 "Search": a search that names
// no project returns the matches of every project, each naming its
// project, and one that names a project returns that project's alone.
func TestAPISearchAcrossProjects(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	server, base := startNamespacesServer(t, in)
	defer server.Stop()

	require.Equal(t, []string{"day-ahead/auction", "default/cleanup", "intraday/forecast"},
		searchHits(t, base+"/search/dags?q=DAGU_NAMESPACE"))
	require.Equal(t, []string{"intraday/forecast"},
		searchHits(t, base+"/search/dags?q=DAGU_NAMESPACE&namespace=intraday"))
}

// searchHits returns the results of a DAG search as namespace/fileName.
func searchHits(t *testing.T, url string) []string {
	t.Helper()
	code, body := get(t, url)
	require.Equal(t, http.StatusOK, code, body)
	var page struct {
		Results []struct {
			FileName  string `json:"fileName"`
			Namespace string `json:"namespace"`
		} `json:"results"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &page))
	hits := make([]string, 0, len(page.Results))
	for _, item := range page.Results {
		hits = append(hits, item.Namespace+"/"+item.FileName)
	}
	return hits
}
