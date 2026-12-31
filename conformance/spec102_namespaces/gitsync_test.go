// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/require"
)

// gitSyncToken is the token the test's repository server takes.
const gitSyncToken = "s3cret-git-token"

// TestNamespaceGitSync proves RFC 003 criterion 44 and Spec 102 "Git Sync".
// An admin gives namespace intraday a git sync of path intraday of a
// repository served over HTTP with a token, and a developer of the namespace
// pulls and pushes. The files come from and go to that path, the clone is
// in the namespace's state directory, and the DAG directory holds no .git.
// The namespace's base config comes with its DAG files.
// The developer cannot change the settings and reads them with only
// whether the token is set. No response, file, or log holds the token.
func TestNamespaceGitSync(t *testing.T) {
	t.Parallel()

	remote, repoURL := serveGitRepository(t, map[string]string{
		"intraday/base.yaml":    "env:\n  - REGION: eu\n",
		"intraday/etl.yaml":     "steps:\n  - run: echo etl\n",
		"day-ahead/report.yaml": "steps:\n  - run: echo report\n",
	})
	in := newNamespacesInstall(t)
	env := append(slices.Clone(in.env),
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	)
	port := harness.FreePort(t)
	server := in.dagu.StartWithEnv(env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	defer server.Stop()
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	admin := login(t, base)
	developer := createNamespaceAPIKey(t, base, admin, "intraday", "developer")

	settings := fmt.Sprintf(`{"enabled":true,"repository":%q,"branch":"main","path":"intraday","pushEnabled":true,`+
		`"auth":{"type":"token","token":%q},"commit":{"authorName":"Dagu","authorEmail":"dagu@example.com"}}`,
		repoURL, gitSyncToken)
	code, body := authorized(t, http.MethodPut, base+"/sync/config?namespace=intraday", developer, settings)
	require.Equal(t, http.StatusForbidden, code, body)
	code, body = authorized(t, http.MethodPut, base+"/sync/config?namespace=intraday", admin, settings)
	require.Equal(t, http.StatusOK, code, body)
	require.NotContains(t, body, gitSyncToken)

	code, body = authorized(t, http.MethodGet, base+"/sync/config?namespace=intraday", developer, "")
	require.Equal(t, http.StatusOK, code, body)
	require.NotContains(t, body, gitSyncToken)
	var saved struct {
		Repository string `json:"repository"`
		Auth       struct {
			TokenSet bool `json:"tokenSet"`
		} `json:"auth"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &saved))
	require.Equal(t, repoURL, saved.Repository)
	require.True(t, saved.Auth.TokenSet)
	code, body = authorized(t, http.MethodGet, base+"/sync/config", admin, "")
	require.Equal(t, http.StatusOK, code, body)
	require.NotContains(t, body, repoURL, "the default namespace's git sync is git_sync's")

	code, body = post(t, base+"/sync/pull?namespace=intraday", developer, "")
	require.Equal(t, http.StatusOK, code, body)
	dagDir := filepath.Join(in.home, "namespaces", "intraday")
	require.FileExists(t, filepath.Join(dagDir, "etl.yaml"))
	code, body = authorized(t, http.MethodGet, base+"/settings/base-config?namespace=intraday", developer, "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, "REGION")
	require.NoFileExists(t, filepath.Join(dagDir, "report.yaml"))
	require.NoFileExists(t, filepath.Join(in.home, "namespaces", "day-ahead", "report.yaml"))
	require.NoDirExists(t, filepath.Join(dagDir, ".git"))
	require.DirExists(t, filepath.Join(in.home, "data", "namespaces", "intraday", "gitsync", "repo", ".git"))

	// forecast.yaml is a DAG of the namespace that the repository lacks.
	code, body = post(t, base+"/sync/publish-all?namespace=intraday", developer, `{"message":"Add forecast"}`)
	require.Equal(t, http.StatusOK, code, body)
	pushed := runGitOutput(t, remote, "show", "main:intraday/forecast.yaml")
	require.Contains(t, pushed, "DAGU_NAMESPACE")

	server.Stop()
	require.NotContains(t, server.Output(), gitSyncToken)
	require.NoError(t, filepath.WalkDir(in.home, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path) // #nosec G304 -- a file of the test's own install.
		if err != nil {
			return err
		}
		require.NotContains(t, string(data), gitSyncToken, path)
		return nil
	}))
}

// TestGitSyncKeepsFilesInPlace proves RFC 003 criterion 45 and Spec 102
// "Files That Run in Place". On v2, git_sync pulled workspace billing's
// DAG invoices into dags_dir. After the first start, git_sync still pulls a
// change of that file to its v2 path, where it runs in place as billing's.
func TestGitSyncKeepsFilesInPlace(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "invoices")
	invoices := func(version string) string {
		return fmt.Sprintf("labels: [workspace=billing]\nsteps:\n  - run: printf %s > '%s'\n",
			version, filepath.ToSlash(marker))
	}
	remote, repoURL := serveGitRepository(t, map[string]string{"invoices.yaml": invoices("v1")})
	in := newLibraryInstall(t)
	in.write(t, "config.yaml", fmt.Sprintf(
		"git_sync:\n  enabled: true\n  repository: %q\n  branch: main\n  auth:\n    type: token\n    token: %q\n",
		repoURL, gitSyncToken))
	v2 := newV2Install(t, in.home)
	v2.workspace(t, "billing")
	v2.gitSyncPull(t)
	inPlace := filepath.Join(in.home, "dags", "invoices.yaml")
	require.FileExists(t, inPlace)

	pushFile(t, remote, "invoices.yaml", invoices("v2"))
	in.run(nil, "sync", "pull").ExpectExitCode(0)
	data, err := os.ReadFile(inPlace)
	require.NoError(t, err)
	require.Equal(t, invoices("v2"), string(data))
	require.NoFileExists(t, filepath.Join(in.home, "namespaces", "billing", "invoices.yaml"))

	in.run(nil, "start", "--namespace", "billing", inPlace).ExpectExitCode(0)
	ran, err := os.ReadFile(marker)
	require.NoError(t, err)
	require.Equal(t, "v2", string(ran))
}

// TestGitSyncPublishesNewFiles proves Spec 102 "New files": dagu sync
// publish --all publishes a new script in a subfolder with its execute bit,
// and leaves out a .env, a file that the .gitignore at the top of the
// repository ignores while only dags/ is synced, and a file of the name of a
// DAG, which it names. A pull on another server keeps the bit.
func TestGitSyncPublishesNewFiles(t *testing.T) {
	t.Parallel()

	remote, repoURL := serveGitRepository(t, map[string]string{
		".gitignore":       "out/\n",
		"dags/report.yaml": "steps:\n  - run: echo report\n",
	})
	// install pulls the branch into a new Dagu home, and returns its DAG
	// directory and a runner of dagu there.
	install := func() (string, func(args ...string) *harness.Result) {
		home := filepath.Join(t.TempDir(), "dagu")
		dagu := harness.NewRunner(t)
		env := []string{
			"DAGU_HOME=" + home,
			"DAGU_GITSYNC_ENABLED=true",
			"DAGU_GITSYNC_REPOSITORY=" + repoURL,
			"DAGU_GITSYNC_BRANCH=main",
			"DAGU_GITSYNC_PATH=dags",
			"DAGU_GITSYNC_AUTH_TOKEN=" + gitSyncToken,
			"DAGU_GITSYNC_PUSH_ENABLED=true",
		}
		run := func(args ...string) *harness.Result { return dagu.RunWithEnv(env, args...) }
		run("sync", "pull").ExpectExitCode(0)
		return filepath.Join(home, "dags"), run
	}
	dags, run := install()
	for rel, perm := range map[string]os.FileMode{"scripts/load.sh": 0o755, "out/result.csv": 0o600, ".env": 0o600, "report": 0o600} {
		path := filepath.Join(dags, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\necho load\n"), perm))
		require.NoError(t, os.Chmod(path, perm))
	}

	status := run("sync", "status")
	status.ExpectExitCode(0)
	require.Contains(t, status.Stdout(), "scripts/load.sh")
	publish := run("sync", "publish", "--all", "-m", "Add the load script")
	publish.ExpectExitCode(0)
	require.Contains(t, publish.Stdout(), "scripts/load.sh (untracked)")
	require.Contains(t, publish.Stdout(), "Same name, so a pull would fail; rename one: report, report.yaml")

	work := t.TempDir()
	runGitOutput(t, work, "clone", "-q", remote, ".")
	require.Equal(t, "dags/report.yaml\ndags/scripts/load.sh\n", runGitOutput(t, work, "ls-files", "dags"))
	require.True(t, strings.HasPrefix(runGitOutput(t, work, "ls-files", "-s", "dags/scripts/load.sh"), "100755 "))

	other, _ := install()
	info, err := os.Stat(filepath.Join(other, "scripts", "load.sh"))
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.NotZero(t, info.Mode().Perm()&0o111, "the script stays executable")
	}
}

// pushFile commits content as the file name on branch main of the bare
// repository remote.
func pushFile(t *testing.T, remote, name, content string) {
	t.Helper()
	work := t.TempDir()
	runGitOutput(t, work, "clone", "-q", remote, ".")
	require.NoError(t, os.WriteFile(filepath.Join(work, filepath.FromSlash(name)), []byte(content), 0o600))
	runGitOutput(t, work, "add", "-A")
	runGitOutput(t, work, "-c", "user.name=Test", "-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false", "commit", "-q", "-m", "update "+name)
	runGitOutput(t, work, "push", "-q", "origin", "main")
}

// TestDefaultNamespaceGitSync proves Spec 102 "Git Sync" for the default
// namespace. Without git_sync in config.yaml, an admin sets its git sync
// through the API as any namespace's: a pull brings the repository's files
// into the default namespace, and the settings hold after a restart. With
// git_sync set, the settings say they come from config.yaml, and a change
// through the API is refused.
func TestDefaultNamespaceGitSync(t *testing.T) {
	t.Parallel()

	_, repoURL := serveGitRepository(t, map[string]string{
		"dags/report.yaml": "steps:\n  - run: echo report\n",
	})
	in := newNamespacesInstall(t)
	env := append(slices.Clone(in.env),
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	)
	start := func(env []string) (*harness.Process, string) {
		port := harness.FreePort(t)
		server := in.dagu.StartWithEnv(env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
		base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
		waitForHealth(t, server, base, func(body string) bool {
			return strings.Contains(body, `"status":"healthy"`)
		})
		return server, base
	}

	server, base := start(env)
	admin := login(t, base)
	settings := fmt.Sprintf(`{"enabled":true,"repository":%q,"branch":"main","path":"dags","auth":{"type":"token","token":%q}}`,
		repoURL, gitSyncToken)
	code, body := authorized(t, http.MethodPut, base+"/sync/config", admin, settings)
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"source":"settings"`)
	code, body = post(t, base+"/sync/pull", admin, "")
	require.Equal(t, http.StatusOK, code, body)
	require.FileExists(t, filepath.Join(in.home, "dags", "report.yaml"))
	server.Stop()

	server, base = start(env)
	admin = login(t, base)
	code, body = authorized(t, http.MethodGet, base+"/sync/config", admin, "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, repoURL, "the settings hold after a restart")
	server.Stop()

	server, base = start(append(slices.Clone(env),
		"DAGU_GITSYNC_ENABLED=true", "DAGU_GITSYNC_REPOSITORY="+repoURL, "DAGU_GITSYNC_BRANCH=main"))
	defer server.Stop()
	admin = login(t, base)
	code, body = authorized(t, http.MethodGet, base+"/sync/config", admin, "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"source":"config"`)
	code, body = authorized(t, http.MethodPut, base+"/sync/config", admin, `{"branch":"release"}`)
	require.Equal(t, http.StatusConflict, code, body)
	require.Contains(t, body, "config.yaml")
}

// createNamespaceAPIKey returns an API key whose only role is role in
// namespace.
func createNamespaceAPIKey(t *testing.T, base, admin, namespace, role string) string {
	t.Helper()
	code, body := post(t, base+"/api-keys", admin, fmt.Sprintf(
		`{"name":"%[1]s-%[2]s","allowedSurfaces":["rest_api"],"attributionClass":"service_account",`+
			`"namespaceGrants":[{"namespace":%[1]q,"role":%[2]q}]}`,
		namespace, role))
	require.Equal(t, http.StatusCreated, code, body)
	var created struct {
		Key string `json:"key"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.NotEmpty(t, created.Key)
	return created.Key
}

// serveGitRepository serves a bare repository whose branch main holds
// files, over smart HTTP that takes gitSyncToken as the password. It
// returns the repository's directory and URL.
func serveGitRepository(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	require.NoError(t, err, "the test serves its repository with git http-backend")

	work := t.TempDir()
	runGitOutput(t, work, "init", "-q", "-b", "main")
	for name, content := range files {
		full := filepath.Join(work, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	runGitOutput(t, work, "add", "-A")
	runGitOutput(t, work, "-c", "user.name=Test", "-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false", "commit", "-q", "-m", "initial")
	root := t.TempDir()
	runGitOutput(t, root, "clone", "-q", "--bare", work, "dags.git")
	remote := filepath.Join(root, "dags.git")
	runGitOutput(t, remote, "config", "http.receivepack", "true")

	backend := &cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		Env:  append(slices.Clone(cleanGitEnv), "GIT_PROJECT_ROOT="+root, "GIT_HTTP_EXPORT_ALL=1"),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, password, ok := r.BasicAuth(); !ok || password != gitSyncToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return remote, server.URL + "/dags.git"
}

// cleanGitEnv keeps this machine's git configuration out of the test's git
// commands.
var cleanGitEnv = []string{
	"GIT_CONFIG_NOSYSTEM=1",
	"GIT_CONFIG_GLOBAL=" + os.DevNull,
}

// runGitOutput runs git with args in dir and returns its output.
func runGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...) // #nosec G204 -- fixed test arguments.
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), cleanGitEnv...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return string(out)
}
