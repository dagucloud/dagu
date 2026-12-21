// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestDefaultWikiLeavesOutMigratedNamespace proves Spec 102 "Wiki of Migrated
// Namespaces". Migration made namespace ops from workspace ops, whose pages are
// in ops/ of the default namespace's wiki directory. With namespaces on, the
// default namespace's wiki lists, reads, and writes none of them. With
// namespaces off, the wiki holds them as on v2.
func TestDefaultWikiLeavesOutMigratedNamespace(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	for rel, content := range map[string]string{
		"dags/wiki/home.md":        "home\n",
		"dags/wiki/ops/runbook.md": "runbook\n",
		// The registry is written as migration would write it.
		"data/namespaces.json": `{"schema_version":1,"namespaces":[` +
			`{"id":"7f3e9a1c-2b4d-4e6f-8a0b-1c2d3e4f5a6b","name":"ops","display_name":"ops",` +
			`"created_at":"2026-01-01T00:00:00Z","migrated_from":"ops","slot_seed":"data"}]}`,
	} {
		path := filepath.Join(home, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	env := []string{"DAGU_HOME=" + home}

	t.Run("namespaces on", func(t *testing.T) {
		base := startWikiServer(t, dagu, append(slices.Clone(env), "DAGU_EXPERIMENTAL_NAMESPACES=true"))

		code, body := get(t, base+"/wiki?flat=true")
		require.Equal(t, http.StatusOK, code, "%s", body)
		require.Contains(t, body, `"id":"home"`)
		require.NotContains(t, body, "runbook")

		code, body = get(t, base+"/wiki/page?path=ops/runbook")
		require.Equal(t, http.StatusNotFound, code, "%s", body)

		for _, write := range []struct{ method, path, contentType, body string }{
			{http.MethodPost, "/wiki", "application/json", `{"id":"ops/notes","content":"x"}`},
			{http.MethodPatch, "/wiki/page?path=ops/runbook", "application/json", `{"content":"x"}`},
			{http.MethodPut, "/wiki/page/attachment?path=ops/runbook&name=a.txt", "application/octet-stream", "x"},
			{http.MethodPost, "/wiki/page/rename?path=home", "application/json", `{"newPath":"ops/home"}`},
			{http.MethodDelete, "/wiki/page?path=ops/runbook", "", ""},
		} {
			code, body = request(t, write.method, base+write.path, write.contentType, write.body)
			require.Equal(t, http.StatusConflict, code, "%s %s: %s", write.method, write.path, body)
		}
		require.NoFileExists(t, filepath.Join(home, "dags", "wiki", "ops", "notes.md"))
		require.FileExists(t, filepath.Join(home, "dags", "wiki", "ops", "runbook.md"))
	})

	t.Run("namespaces off", func(t *testing.T) {
		base := startWikiServer(t, dagu, env)

		code, body := get(t, base+"/wiki?flat=true")
		require.Equal(t, http.StatusOK, code, "%s", body)
		require.Contains(t, body, `"id":"ops/runbook"`)
	})
}

// TestStepWritesNamespaceWiki proves Spec 102 "Steps": a step's DAG_WIKI_DIR
// is its DAG's folder in the wiki that the server serves for its run's
// namespace. Namespace ops, which migration made, has no wiki/ of its own, so
// its wiki is ops/ of the default namespace's wiki directory.
func TestStepWritesNamespaceWiki(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the step is a POSIX command")
	}

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	env := []string{"DAGU_HOME=" + home, "DAGU_EXPERIMENTAL_NAMESPACES=true"}
	note := "steps:\n  - run: mkdir -p \"$DAG_WIKI_DIR\" && echo note > \"$DAG_WIKI_DIR/note.md\"\n"
	write := func(rel, content string) {
		path := filepath.Join(home, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	// The registry is written as migration would write it.
	write("data/namespaces.json", `{"schema_version":1,"namespaces":[`+
		`{"id":"7f3e9a1c-2b4d-4e6f-8a0b-1c2d3e4f5a6b","name":"ops","display_name":"ops",`+
		`"created_at":"2026-01-01T00:00:00Z","migrated_from":"ops","slot_seed":"data"}]}`)
	write("namespaces/ops/report.yaml", note)
	dagu.RunWithEnv(env, "namespace", "create", "weather").ExpectExitCode(0)
	write("namespaces/weather/forecast.yaml", note)
	dagu.RunWithEnv(env, "start", "--namespace", "weather", "forecast").ExpectExitCode(0)
	dagu.RunWithEnv(env, "start", "--namespace", "ops", "report").ExpectExitCode(0)

	base := startWikiServer(t, dagu, env)
	for _, page := range []string{"path=forecast/note&namespace=weather", "path=report/note&namespace=ops"} {
		code, body := get(t, base+"/wiki/page?"+page)
		require.Equal(t, http.StatusOK, code, "%s: %s", page, body)
	}
	require.FileExists(t, filepath.Join(home, "dags", "wiki", "ops", "report", "note.md"))
}

// TestMissingNamespaceWiki proves Spec 102 "Changed on Disk": a missing
// namespace has no wiki pages. Its wiki lists none, a wiki search of every
// namespace still covers the others, and creating a page in it fails and
// makes no directory.
func TestMissingNamespaceWiki(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	notes := filepath.Join(in.home, "namespaces", "intraday", "wiki", "notes.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(notes), 0o750))
	require.NoError(t, os.WriteFile(notes, []byte("needle\n"), 0o600))
	dayAhead := filepath.Join(in.home, "namespaces", "day-ahead")
	require.NoError(t, os.Rename(dayAhead, dayAhead+"-renamed"))
	server, base := startNamespacesServer(t, in)
	defer server.Stop()

	code, body := get(t, base+"/wiki?flat=true&namespace=day-ahead")
	require.Equal(t, http.StatusOK, code, "%s", body)
	require.NotContains(t, body, `"id":`)

	code, body = get(t, base+"/search/wiki?q=needle")
	require.Equal(t, http.StatusOK, code, "%s", body)
	require.Contains(t, body, `"namespace":"intraday"`)

	code, body = request(t, http.MethodPost, base+"/wiki?namespace=day-ahead", "application/json", `{"id":"notes","content":"x"}`)
	require.GreaterOrEqual(t, code, http.StatusBadRequest, "%s", body)
	require.NoDirExists(t, dayAhead)
}

// startWikiServer starts a server with env and returns the base URL of its
// API once it is healthy.
func startWikiServer(t *testing.T, dagu *harness.Runner, env []string) string {
	t.Helper()
	port := harness.FreePort(t)
	server := dagu.StartWithEnv(env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	t.Cleanup(server.Stop)
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	return base
}

// request returns the status code and body of a request with a body of
// the given content type.
func request(t *testing.T, method, url, contentType, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(answer)
}
