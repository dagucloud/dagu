// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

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

// TestAPIChoosesNamespace proves Spec 102 "Choosing a Namespace", API: a DAG
// path addresses the namespace its namespace parameter names, without regard
// to case, else the default namespace; a run started there runs in that
// namespace and is read only through it; a missing namespace gets 404; and a
// request for a DAG the namespace lacks gets 404 naming the namespaces that
// have one.
func TestAPIChoosesNamespace(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	port := harness.FreePort(t)
	server := in.dagu.StartWithEnv(in.env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	defer server.Stop()
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	// The server opens each namespace's stores once it has read the registry.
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

// TestAPINamespaceSettings proves Spec 102 "Choosing a Namespace", API, for
// settings and the wiki: base config written through a namespace's API is
// that namespace's base.yaml, and its runs use it while the default namespace's
// base config stays as it was; a wiki page written through a namespace's API
// is a page of that namespace's wiki only.
func TestAPINamespaceSettings(t *testing.T) {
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

// TestAPICalendarInUseAcrossNamespaces proves Spec 102 "Server-Wide and
// Namespace State": calendars are server-wide, so a calendar that a DAG of
// another namespace than the default one uses is not deleted, and the
// refusal names the DAG with its namespace.
func TestAPICalendarInUseAcrossNamespaces(t *testing.T) {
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
	server, base := startHealthyServer(t, in, in.env)
	awaitNamespaceStores(t, base, "")
	return server, base
}

// startAuthNamespacesServer is startNamespacesServer with builtin
// authentication. It also returns a session token of the initial admin.
func startAuthNamespacesServer(t *testing.T, in namespacesInstall) (*harness.Process, string, string) {
	t.Helper()
	server, base := startHealthyServer(t, in, append(slices.Clone(in.env),
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	))
	admin := login(t, base)
	awaitNamespaceStores(t, base, admin)
	return server, base, admin
}

// startHealthyServer starts dagu server on in with env and waits until its
// health endpoint reports it healthy.
func startHealthyServer(t *testing.T, in namespacesInstall, env []string) (*harness.Process, string) {
	t.Helper()
	port := harness.FreePort(t)
	server := in.dagu.StartWithEnv(env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	return server, base
}

// awaitNamespaceStores waits until the caller of token reads the DAGs of
// day-ahead and intraday, which the server serves once it has read the
// registry and opened their stores.
func awaitNamespaceStores(t *testing.T, base, token string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, name := range []string{"day-ahead", "intraday"} {
			if code, _ := authorized(t, http.MethodGet, base+"/dags?namespace="+name, token, ""); code != http.StatusOK {
				return false
			}
		}
		return true
	}, harness.WaitTimeout(t), 50*time.Millisecond)
}

// TestAPILibraryRuns proves Spec 102 "Runs of Library DAGs": with library
// beside namespace, the API reads a library DAG's run in the namespace that ran
// it, also after a namespace DAG takes its name; without library, the name
// addresses the namespace's DAG.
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

// TestAPISearchAcrossNamespaces proves Spec 102 "Search": a search that names
// no namespace returns the matches of every namespace, each naming its
// namespace, and one that names a namespace returns that namespace's alone.
func TestAPISearchAcrossNamespaces(t *testing.T) {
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
	return searchHitsAs(t, url, "")
}

// searchHitsAs is searchHits for the caller of token.
func searchHitsAs(t *testing.T, url, token string) []string {
	t.Helper()
	code, body := authorized(t, http.MethodGet, url, token, "")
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

// TestNamespaceHiddenWithoutRole proves Spec 102 "Access": an API key with a
// role in intraday alone gets 404 for the DAGs, run, run log, and wiki page
// of day-ahead that an admin reads, and finds day-ahead in neither the
// namespace list nor a search.
func TestNamespaceHiddenWithoutRole(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	in.run(t, "start", "--namespace", "day-ahead", "--run-id", "auction-1", "auction").ExpectExitCode(0)
	wiki := filepath.Join(in.home, "namespaces", "day-ahead", "wiki", "runbook.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(wiki), 0o750))
	require.NoError(t, os.WriteFile(wiki, []byte("# Runbook\n"), 0o600))
	server, base, admin := startAuthNamespacesServer(t, in)
	defer server.Stop()
	key := createNamespaceAPIKey(t, base, admin, "intraday", "viewer")

	code, body := authorized(t, http.MethodGet, base+"/dags/forecast?namespace=intraday", key, "")
	require.Equal(t, http.StatusOK, code, body)
	for _, path := range []string{
		"/dags?namespace=day-ahead",
		"/dags/auction?namespace=day-ahead",
		"/dag-runs/auction/auction-1?namespace=day-ahead",
		"/dag-runs/auction/auction-1/log?namespace=day-ahead",
		"/wiki/page?namespace=day-ahead&path=runbook",
	} {
		code, body := authorized(t, http.MethodGet, base+path, admin, "")
		require.Equal(t, http.StatusOK, code, "admin GET %s: %s", path, body)
		code, body = authorized(t, http.MethodGet, base+path, key, "")
		require.Equal(t, http.StatusNotFound, code, "key GET %s: %s", path, body)
	}

	require.Equal(t, map[string]string{"intraday": "active"}, listedNamespaces(t, base, key).states())
	require.Equal(t, []string{"intraday/forecast"}, searchHitsAs(t, base+"/search/dags?q=DAGU_NAMESPACE", key))
}

// TestLibraryChangedByAdminsOnly proves Spec 102 "Library Definitions": a
// viewer of intraday reads the library's DAGs through it, a developer of
// intraday, who saves intraday's DAGs, cannot save a library DAG, and an
// admin can.
func TestLibraryChangedByAdminsOnly(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	in.writeDAG(t, "library/report.yaml")
	library := filepath.Join(in.home, "library", "report.yaml")
	server, base, admin := startAuthNamespacesServer(t, in)
	defer server.Stop()
	viewer := createNamespaceAPIKey(t, base, admin, "intraday", "viewer")
	developer := createNamespaceAPIKey(t, base, admin, "intraday", "developer")

	require.Equal(t, []string{"report"}, listedDAGsAs(t, base+"/dags?namespace=intraday&library=true", viewer))
	code, body := authorized(t, http.MethodGet, base+"/dags/report/spec?namespace=intraday&library=true", viewer, "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, "DAGU_NAMESPACE")

	edited := `{"spec":"steps:\n  - id: edited\n    run: \"true\"\n"}`
	code, body = authorized(t, http.MethodPut, base+"/dags/forecast/spec?namespace=intraday", developer, edited)
	require.Equal(t, http.StatusOK, code, body)
	code, body = authorized(t, http.MethodPut, base+"/dags/report/spec?namespace=intraday&library=true", developer, edited)
	require.Equal(t, http.StatusForbidden, code, body)
	content, err := os.ReadFile(library)
	require.NoError(t, err)
	require.NotContains(t, string(content), "edited")

	code, body = authorized(t, http.MethodPut, base+"/dags/report/spec?namespace=intraday&library=true", admin, edited)
	require.Equal(t, http.StatusOK, code, body)
	content, err = os.ReadFile(library)
	require.NoError(t, err)
	require.Contains(t, string(content), "edited")
}

// TestManagerCreatesNamespaceKey proves Spec 102 "Access": an API key that is
// manager of intraday and viewer of day-ahead creates a key limited to
// intraday, and cannot create one with a server-wide role or with a grant
// on day-ahead.
func TestManagerCreatesNamespaceKey(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	server, base, admin := startAuthNamespacesServer(t, in)
	defer server.Stop()
	const noWorkspace = `{"all":false,"grants":[]}`
	code, body := post(t, base+"/api-keys", admin, apiKeyBody("manager", noWorkspace,
		`[{"namespace":"intraday","role":"manager"},{"namespace":"day-ahead","role":"viewer"}]`))
	require.Equal(t, http.StatusCreated, code, body)
	manager := createdKey(t, body)

	for name, request := range map[string]string{
		"server-wide": apiKeyBody("server-wide", `{"all":true,"grants":[]}`, `[]`),
		"day-ahead":   apiKeyBody("day-ahead", noWorkspace, `[{"namespace":"day-ahead","role":"viewer"}]`),
		"both": apiKeyBody("both", noWorkspace,
			`[{"namespace":"intraday","role":"viewer"},{"namespace":"day-ahead","role":"viewer"}]`),
	} {
		code, body := post(t, base+"/api-keys", manager, request)
		require.Equal(t, http.StatusForbidden, code, "%s: %s", name, body)
		require.Contains(t, body, "Only an admin can manage", name)
	}

	code, body = post(t, base+"/api-keys", manager, apiKeyBody("intraday-ci", noWorkspace,
		`[{"namespace":"intraday","role":"developer"}]`))
	require.Equal(t, http.StatusCreated, code, body)
	key := createdKey(t, body)
	require.Equal(t, []string{"forecast"}, listedDAGsAs(t, base+"/dags?namespace=intraday", key))
	for _, namespace := range []string{"day-ahead", "default"} {
		code, body := authorized(t, http.MethodGet, base+"/dags?namespace="+namespace, key, "")
		require.Equal(t, http.StatusNotFound, code, "%s: %s", namespace, body)
	}
}

// apiKeyBody returns a request to create a service-account API key named
// name with the JSON workspaceAccess and namespaceGrants.
func apiKeyBody(name, workspaceAccess, namespaceGrants string) string {
	return fmt.Sprintf(`{"name":%q,"role":"viewer","allowedSurfaces":["rest_api"],"attributionClass":"service_account",`+
		`"workspaceAccess":%s,"namespaceGrants":%s}`, name, workspaceAccess, namespaceGrants)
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
