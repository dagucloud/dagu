// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_projects_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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
	in := newProjectsInstall(t)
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
			if code, _ := get(t, base+"/dags?project="+name); code != http.StatusOK {
				return false
			}
		}
		return true
	}, harness.WaitTimeout(t), 50*time.Millisecond)

	require.Equal(t, []string{"forecast"}, listedDAGs(t, base+"/dags?project=Intraday"))
	require.Contains(t, listedDAGs(t, base+"/dags"), "cleanup")
	require.NotContains(t, listedDAGs(t, base+"/dags"), "forecast")

	code, body := get(t, base+"/dags?project=nowhere")
	require.Equal(t, http.StatusNotFound, code, body)
	code, body = get(t, base+"/dags/forecast")
	require.Equal(t, http.StatusNotFound, code, body)
	require.Contains(t, body, "projects with a DAG of that name: intraday")

	code, body = post(t, base+"/dags/forecast/start?project=intraday", "", "{}")
	require.Equal(t, http.StatusOK, code, body)
	var started struct {
		DagRunID string `json:"dagRunId"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &started))
	run := base + "/dag-runs/forecast/" + started.DagRunID
	require.Eventually(t, func() bool {
		code, body := get(t, run+"?project=intraday")
		return code == http.StatusOK && strings.Contains(body, `"statusLabel":"succeeded"`)
	}, harness.WaitTimeout(t), 100*time.Millisecond)
	require.Equal(t, "intraday", in.projectOf(t, "forecast"))
	code, body = get(t, run)
	require.Equal(t, http.StatusNotFound, code, body)
}

// listedDAGs returns the file names of the DAGs that a DAG list answers.
func listedDAGs(t *testing.T, url string) []string {
	t.Helper()
	return listedDAGsAs(t, url, "")
}

// listedDAGsAs is listedDAGs for the caller of token.
func listedDAGsAs(t *testing.T, url, token string) []string {
	t.Helper()
	code, body := authorized(t, http.MethodGet, url, token, "")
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
	in := newProjectsInstall(t)
	out := filepath.ToSlash(filepath.Join(in.out, "region"))
	region := filepath.Join(in.home, "projects", "intraday", "region.yaml")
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
		code, _ := get(t, base+"/settings/base-config?project=intraday")
		return code == http.StatusOK
	}, harness.WaitTimeout(t), 50*time.Millisecond)

	code, body := authorized(t, http.MethodPut, base+"/settings/base-config?project=intraday", "",
		`{"spec":"env:\n  - REGION: eu\n"}`)
	require.Equal(t, http.StatusOK, code, body)
	written, err := os.ReadFile(filepath.Join(in.home, "projects", "intraday", "base.yaml"))
	require.NoError(t, err)
	require.Contains(t, string(written), "REGION: eu")
	code, body = get(t, base+"/settings/base-config")
	require.Equal(t, http.StatusOK, code, body)
	require.NotContains(t, body, "REGION")

	code, body = post(t, base+"/dags/region/start?project=intraday", "", "{}")
	require.Equal(t, http.StatusOK, code, body)
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(filepath.Join(in.out, "region"))
		return err == nil && string(data) == "eu"
	}, harness.WaitTimeout(t), 100*time.Millisecond)

	code, body = post(t, base+"/wiki?project=intraday", "", `{"id":"runbook","content":"# Runbook\n"}`)
	require.Equal(t, http.StatusCreated, code, body)
	require.FileExists(t, filepath.Join(in.home, "projects", "intraday", "wiki", "runbook.md"))
	code, body = get(t, base+"/wiki/page?project=intraday&path=runbook")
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
	in := newProjectsInstall(t)
	// The install has no library directory, which holds no DAGs then.
	calendars := filepath.Join(in.home, "calendars")
	require.NoError(t, os.MkdirAll(calendars, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(calendars, "trading-days.yaml"), []byte("holidays: []\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(in.home, "projects", "intraday", "settle.yaml"),
		[]byte("calendar: trading-days\nschedule: \"0 9 * * *\"\nsteps:\n  - run: \"true\"\n"), 0o600))
	server, base := startProjectsServer(t, in)
	defer server.Stop()

	code, body := authorized(t, http.MethodDelete, base+"/calendars/trading-days", "", "")
	require.Equal(t, http.StatusConflict, code, body)
	require.Contains(t, body, "used by DAG settle (project intraday)")
	require.FileExists(t, filepath.Join(calendars, "trading-days.yaml"))
}

// startProjectsServer starts dagu server on in and waits until every
// project's stores are open.
func startProjectsServer(t *testing.T, in projectsInstall) (*harness.Process, string) {
	t.Helper()
	server, base := startHealthyServer(t, in, in.env)
	awaitProjectStores(t, base, "")
	return server, base
}

// startAuthProjectsServer is startProjectsServer with builtin
// authentication. It also returns a session token of the initial admin.
func startAuthProjectsServer(t *testing.T, in projectsInstall) (*harness.Process, string, string) {
	t.Helper()
	server, base := startHealthyServer(t, in, append(slices.Clone(in.env),
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	))
	admin := login(t, base)
	awaitProjectStores(t, base, admin)
	return server, base, admin
}

// startHealthyServer starts dagu server on in with env and waits until its
// health endpoint reports it healthy.
func startHealthyServer(t *testing.T, in projectsInstall, env []string) (*harness.Process, string) {
	t.Helper()
	port := harness.FreePort(t)
	server := in.dagu.StartWithEnv(env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	return server, base
}

// awaitProjectStores waits until the caller of token reads the DAGs of
// day-ahead and intraday, which the server serves once it has read the
// registry and opened their stores.
func awaitProjectStores(t *testing.T, base, token string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, name := range []string{"day-ahead", "intraday"} {
			if code, _ := authorized(t, http.MethodGet, base+"/dags?project="+name, token, ""); code != http.StatusOK {
				return false
			}
		}
		return true
	}, harness.WaitTimeout(t), 50*time.Millisecond)
}

// TestAPILibraryRuns proves Spec 102 "Runs of Library DAGs": with library
// beside project, the API reads a library DAG's run in the project that ran
// it, also after a project DAG takes its name; without library, the name
// addresses the project's DAG.
func TestAPILibraryRuns(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	in.writeDAG(t, "library/report.yaml")
	library := filepath.Join(in.home, "library", "report.yaml")
	in.run(t, "start", "--project", "intraday", "--run-id", "lib-1", library).ExpectExitCode(0)
	require.NoError(t, os.WriteFile(filepath.Join(in.home, "projects", "intraday", "report.yaml"),
		[]byte("steps:\n  - id: own\n    run: \"true\"\n"), 0o600))
	server, base := startProjectsServer(t, in)
	defer server.Stop()

	code, body := get(t, base+"/dag-runs/report/lib-1?project=intraday&library=true")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"statusLabel":"succeeded"`)
	code, body = get(t, base+"/dag-runs/report/lib-1?project=intraday")
	require.Equal(t, http.StatusNotFound, code, body)
	code, body = get(t, base+"/dag-runs/report/lib-1?project=day-ahead&library=true")
	require.Equal(t, http.StatusNotFound, code, body)

	code, body = get(t, base+"/dags/report/spec?project=intraday&library=true")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, "record")
	code, body = get(t, base+"/dags/report/spec?project=intraday")
	require.Equal(t, http.StatusOK, code, body)
	require.NotContains(t, body, "record")
}

// TestAPISearchAcrossProjects proves Spec 102 "Search": a search that names
// no project returns the matches of every project, each naming its
// project, and one that names a project returns that project's alone.
func TestAPISearchAcrossProjects(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	server, base := startProjectsServer(t, in)
	defer server.Stop()

	require.Equal(t, []string{"day-ahead/auction", "default/cleanup", "intraday/forecast"},
		searchHits(t, base+"/search/dags?q=DAGU_PROJECT"))
	require.Equal(t, []string{"intraday/forecast"},
		searchHits(t, base+"/search/dags?q=DAGU_PROJECT&project=intraday"))
}

// searchHits returns the results of a DAG search as project/fileName.
func searchHits(t *testing.T, url string) []string {
	t.Helper()
	return searchHitsAs(t, url, "")
}

// searchHitsAs is searchHits for the caller of token.
func searchHitsAs(t *testing.T, url, token string) []string {
	t.Helper()
	code, body := authorized(t, http.MethodGet, url, token, "")
	require.Equal(t, http.StatusOK, code, body)
	var page struct {
		Results []struct {
			FileName string `json:"fileName"`
			Project  string `json:"project"`
		} `json:"results"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &page))
	hits := make([]string, 0, len(page.Results))
	for _, item := range page.Results {
		hits = append(hits, item.Project+"/"+item.FileName)
	}
	return hits
}

// TestProjectHiddenWithoutRole proves Spec 102 "Access": an API key with a
// role in intraday alone gets 404 for the DAGs, run, run log, and wiki page
// of day-ahead that an admin reads, and finds day-ahead in neither the
// project list nor a search.
func TestProjectHiddenWithoutRole(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	in.run(t, "start", "--project", "day-ahead", "--run-id", "auction-1", "auction").ExpectExitCode(0)
	wiki := filepath.Join(in.home, "projects", "day-ahead", "wiki", "runbook.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(wiki), 0o750))
	require.NoError(t, os.WriteFile(wiki, []byte("# Runbook\n"), 0o600))
	server, base, admin := startAuthProjectsServer(t, in)
	defer server.Stop()
	key := createProjectAPIKey(t, base, admin, "intraday", "viewer")

	code, body := authorized(t, http.MethodGet, base+"/dags/forecast?project=intraday", key, "")
	require.Equal(t, http.StatusOK, code, body)
	for _, path := range []string{
		"/dags?project=day-ahead",
		"/dags/auction?project=day-ahead",
		"/dag-runs/auction/auction-1?project=day-ahead",
		"/dag-runs/auction/auction-1/log?project=day-ahead",
		"/wiki/page?project=day-ahead&path=runbook",
	} {
		code, body := authorized(t, http.MethodGet, base+path, admin, "")
		require.Equal(t, http.StatusOK, code, "admin GET %s: %s", path, body)
		code, body = authorized(t, http.MethodGet, base+path, key, "")
		require.Equal(t, http.StatusNotFound, code, "key GET %s: %s", path, body)
	}

	require.Equal(t, map[string]string{"intraday": "active"}, listedProjects(t, base, key).states())
	require.Equal(t, []string{"intraday/forecast"}, searchHitsAs(t, base+"/search/dags?q=DAGU_PROJECT", key))
}

// TestLibraryChangedByAdminsOnly proves Spec 102 "Library Definitions": a
// viewer of intraday reads the library's DAGs through it, a developer of
// intraday, who saves intraday's DAGs, cannot save a library DAG, and an
// admin can.
func TestLibraryChangedByAdminsOnly(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	in.writeDAG(t, "library/report.yaml")
	library := filepath.Join(in.home, "library", "report.yaml")
	server, base, admin := startAuthProjectsServer(t, in)
	defer server.Stop()
	viewer := createProjectAPIKey(t, base, admin, "intraday", "viewer")
	developer := createProjectAPIKey(t, base, admin, "intraday", "developer")

	require.Equal(t, []string{"report"}, listedDAGsAs(t, base+"/dags?project=intraday&library=true", viewer))
	code, body := authorized(t, http.MethodGet, base+"/dags/report/spec?project=intraday&library=true", viewer, "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, "DAGU_PROJECT")

	edited := `{"spec":"steps:\n  - id: edited\n    run: \"true\"\n"}`
	code, body = authorized(t, http.MethodPut, base+"/dags/forecast/spec?project=intraday", developer, edited)
	require.Equal(t, http.StatusOK, code, body)
	code, body = authorized(t, http.MethodPut, base+"/dags/report/spec?project=intraday&library=true", developer, edited)
	require.Equal(t, http.StatusForbidden, code, body)
	content, err := os.ReadFile(library)
	require.NoError(t, err)
	require.NotContains(t, string(content), "edited")

	code, body = authorized(t, http.MethodPut, base+"/dags/report/spec?project=intraday&library=true", admin, edited)
	require.Equal(t, http.StatusOK, code, body)
	content, err = os.ReadFile(library)
	require.NoError(t, err)
	require.Contains(t, string(content), "edited")
}

// TestManagerCreatesProjectKey proves Spec 102 "Access": an API key that is
// manager of intraday and viewer of day-ahead creates a key limited to
// intraday, and cannot create one with a server-wide role or with a grant
// on day-ahead.
func TestManagerCreatesProjectKey(t *testing.T) {
	t.Parallel()
	in := newProjectsInstall(t)
	server, base, admin := startAuthProjectsServer(t, in)
	defer server.Stop()
	const noWorkspace = `{"all":false,"grants":[]}`
	code, body := post(t, base+"/api-keys", admin, apiKeyBody("manager", noWorkspace,
		`[{"project":"intraday","role":"manager"},{"project":"day-ahead","role":"viewer"}]`))
	require.Equal(t, http.StatusCreated, code, body)
	manager := createdKey(t, body)

	for name, request := range map[string]string{
		"server-wide": apiKeyBody("server-wide", `{"all":true,"grants":[]}`, `[]`),
		"day-ahead":   apiKeyBody("day-ahead", noWorkspace, `[{"project":"day-ahead","role":"viewer"}]`),
		"both": apiKeyBody("both", noWorkspace,
			`[{"project":"intraday","role":"viewer"},{"project":"day-ahead","role":"viewer"}]`),
	} {
		code, body := post(t, base+"/api-keys", manager, request)
		require.Equal(t, http.StatusForbidden, code, "%s: %s", name, body)
		require.Contains(t, body, "Only an admin can manage", name)
	}

	code, body = post(t, base+"/api-keys", manager, apiKeyBody("intraday-ci", noWorkspace,
		`[{"project":"intraday","role":"developer"}]`))
	require.Equal(t, http.StatusCreated, code, body)
	key := createdKey(t, body)
	require.Equal(t, []string{"forecast"}, listedDAGsAs(t, base+"/dags?project=intraday", key))
	for _, project := range []string{"day-ahead", "default"} {
		code, body := authorized(t, http.MethodGet, base+"/dags?project="+project, key, "")
		require.Equal(t, http.StatusNotFound, code, "%s: %s", project, body)
	}
}

// apiKeyBody returns a request to create a service-account API key named
// name with the JSON workspaceAccess and projectGrants.
func apiKeyBody(name, workspaceAccess, projectGrants string) string {
	return fmt.Sprintf(`{"name":%q,"role":"viewer","allowedSurfaces":["rest_api"],"attributionClass":"service_account",`+
		`"workspaceAccess":%s,"projectGrants":%s}`, name, workspaceAccess, projectGrants)
}

// createdKey returns the key that an API key create answered with.
func createdKey(t *testing.T, body string) string {
	t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.NotEmpty(t, created.Key)
	return created.Key
}
