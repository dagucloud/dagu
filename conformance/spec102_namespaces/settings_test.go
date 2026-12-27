// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/stretchr/testify/require"
)

// settingsDAG runs in the default namespace under the label of workspace ops.
// Each step runs only when its value is the one expected, and prints the
// secret so the test can see it masked.
const settingsDAG = `name: settings
labels: [workspace=ops]
secrets:
  - name: TOKEN
    ref: api/token
steps:
  - name: token
    preconditions:
      - condition: "${TOKEN}"
        expected: "%[1]s-token"
    run: echo "token ${TOKEN}"
  - name: tier
    preconditions:
      - condition: "${TIER}"
        expected: "%[1]s"
    run: echo "tier ${TIER}"
`

// TestRunUsesNamespaceSettings proves Spec 102 "Settings". The default
// namespace holds a secret and a profile default. A run of a DAG whose label
// names workspace ops reads the namespace's values, and its output masks the
// secret.
func TestRunUsesNamespaceSettings(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	env := []string{"DAGU_HOME=" + home}
	seedSettings(t, dagu, env)
	dagFile := filepath.Join(home, "dags", "settings.yaml")
	require.NoError(t, os.WriteFile(dagFile, fmt.Appendf(nil, settingsDAG, "namespace"), 0o600))
	result := dagu.RunWithEnv(env, "start", dagFile)
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout(), "token *******")
	require.Contains(t, result.Stdout(), "tier namespace")
	require.NotContains(t, result.Stdout()+result.Stderr(), "namespace-token")
}

// seedSettings gives the default namespace the secret api/token and the
// profile default TIER through the API of a server that runs with env.
func seedSettings(t *testing.T, dagu *harness.Runner, env []string) {
	t.Helper()
	port := harness.FreePort(t)
	server := dagu.StartWithEnv(env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	defer server.Stop()
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})

	send(t, http.MethodPost, base+"/secrets", `{"ref":"api/token","providerType":"dagu-managed","value":"namespace-token"}`)
	send(t, http.MethodPut, base+"/profiles/_defaults/variables/TIER", `{"value":"namespace"}`)
}

// send makes a request with a JSON body and requires a 2xx answer that
// names no secret value.
func send(t *testing.T, method, url, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var answer bytes.Buffer
	_, err = answer.ReadFrom(resp.Body)
	require.NoError(t, err)
	require.Less(t, resp.StatusCode, 300, "%s %s: %s", method, url, answer.String())
	require.NotContains(t, answer.String(), "-token")
}

// TestRunUsesNamespaceBaseConfig proves Spec 102 "Base Config". A run of
// weather reads base.yaml in its DAG directory, a run of day-ahead, which
// has none, reads no base config, not even through a library child, and a
// default-namespace DAG whose label names workspace ops reads
// paths.base_config alone, not the workspace's base config.
func TestRunUsesNamespaceBaseConfig(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	in.run(nil, "namespace", "create", "day-ahead").ExpectExitCode(0)
	out := t.TempDir()
	// Each DAG records the base config values its run read.
	record := func(name string) string {
		return fmt.Sprintf("steps:\n  - id: record\n    run: printf '%%s' \"${BASE_MARK:-}${DEFAULT_ONLY:-}\" > '%s'\n",
			filepath.ToSlash(filepath.Join(out, name)))
	}
	in.write(t, "base.yaml", "env:\n  - BASE_MARK: default\n  - DEFAULT_ONLY: \"+server\"\n")
	in.write(t, "dags/workspaces/ops/base.yaml", "env:\n  - BASE_MARK: ops\n")
	in.write(t, "namespaces/weather/base.yaml", "env:\n  - BASE_MARK: weather\n")
	in.write(t, "namespaces/weather/forecast.yaml", record("forecast"))
	in.write(t, "namespaces/day-ahead/auction.yaml", callerOf("report"))
	in.write(t, "library/report.yaml", record("report"))
	labelled := in.write(t, "dags/labelled.yaml", "labels: [workspace=ops]\n"+record("labelled"))
	recorded := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(out, name))
		require.NoError(t, err)
		return string(data)
	}

	in.run(nil, "start", "--namespace", "weather", "forecast").ExpectExitCode(0)
	require.Equal(t, "weather", recorded("forecast"))
	in.run(nil, "start", "--namespace", "day-ahead", "auction").ExpectExitCode(0)
	require.Empty(t, recorded("report"))
	in.run(nil, "start", labelled).ExpectExitCode(0)
	require.Equal(t, "default+server", recorded("labelled"))
}

// TestNamespaceSecretUsesServerKey proves RFC 003 criterion 18 and Spec 102
// "Encryption". A secret saved through namespace weather's API decrypts for
// weather's run with the server's key, and not with another key, though
// the run starts with it. No directory of weather holds a key file.
func TestNamespaceSecretUsesServerKey(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	out := filepath.Join(t.TempDir(), "token")
	in.write(t, "namespaces/weather/plain.yaml", "steps:\n  - run: \"true\"\n")
	in.write(t, "namespaces/weather/reader.yaml", fmt.Sprintf(
		"secrets:\n  - name: TOKEN\n    ref: api/token\nsteps:\n  - run: printf '%%s' \"$TOKEN\" > '%s'\n",
		filepath.ToSlash(out)))
	in.serve(t, nil, func(base string) {
		// The server opens weather's stores after it reports healthy.
		var code int
		var body string
		require.Eventually(t, func() bool {
			code, body = post(t, base+"/secrets?namespace=weather", "",
				`{"ref":"api/token","providerType":"dagu-managed","value":"weather-token"}`)
			return code != http.StatusServiceUnavailable
		}, harness.WaitTimeout(t), 100*time.Millisecond)
		require.Equal(t, http.StatusCreated, code, body)
	})

	in.run(nil, "start", "--namespace", "weather", "reader").ExpectExitCode(0)
	data, err := os.ReadFile(out)
	require.NoError(t, err)
	require.Equal(t, "weather-token", string(data))

	require.NoError(t, os.Remove(out))
	otherKey := []string{"DAGU_ENCRYPTION_KEY=" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))}
	in.run(otherKey, "start", "--namespace", "weather", "plain").ExpectExitCode(0)
	refused := in.run(otherKey, "start", "--namespace", "weather", "reader")
	refused.ExpectNonZeroExitCode()
	requireOutput(t, refused, `registry ref "api/token": secret store: decrypt`)
	require.NoFileExists(t, out)

	for _, dir := range []string{
		filepath.Join(in.home, "namespaces", "weather"),
		filepath.Join(in.home, "data", "namespaces", "weather"),
	} {
		require.NoError(t, filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			require.NotEqual(t, "encryption_key", entry.Name(), path)
			return nil
		}))
	}
}

// TestChannelsAreServerWide proves RFC 003 criterion 48 and Spec 102
// "Settings" for notification channels and settings. Only an admin
// creates or changes a channel or the SMTP settings. A manager of namespace
// weather lists the channel through weather by its name and type alone,
// sees no SMTP host, account, or sender, and names the channel in
// weather's routes.
func TestChannelsAreServerWide(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	auth := []string{
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	}
	const (
		channel = `{"name":"ops-hook","type":"webhook","enabled":true,` +
			`"webhook":{"url":"https://hooks.example.com/services/hook-s3cret","hmacSecret":"hmac-s3cret"}}`
		smtp = `{"smtp":{"host":"smtp.example.com","port":"587","username":"mailer",` +
			`"password":"smtp-s3cret","from":"sender@example.com"}}`
	)

	in.serve(t, auth, func(base string) {
		admin := login(t, base)
		manager := createNamespaceAPIKey(t, base, admin, "weather", "manager")

		code, body := post(t, base+"/notification-channels", manager, channel)
		require.Equal(t, http.StatusForbidden, code, body)
		code, body = post(t, base+"/notification-channels", admin, channel)
		require.Equal(t, http.StatusCreated, code, body)
		var created struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &created))
		code, body = authorized(t, http.MethodPut, base+"/notification-channels/"+created.ID, manager, channel)
		require.Equal(t, http.StatusForbidden, code, body)
		code, body = authorized(t, http.MethodPut, base+"/notification-settings", manager, smtp)
		require.Equal(t, http.StatusForbidden, code, body)
		code, body = authorized(t, http.MethodPut, base+"/notification-settings", admin, smtp)
		require.Equal(t, http.StatusOK, code, body)

		code, body = authorized(t, http.MethodGet, base+"/notification-channels?namespace=weather", manager, "")
		require.Equal(t, http.StatusOK, code, body)
		require.Contains(t, body, `"name":"ops-hook"`)
		require.Contains(t, body, `"type":"webhook"`)
		code, settings := authorized(t, http.MethodGet, base+"/notification-settings?namespace=weather", manager, "")
		require.Equal(t, http.StatusOK, code, settings)
		for _, hidden := range []string{"hooks.example.com", "s3cret", "smtp.example.com", "mailer", "sender@example.com"} {
			require.NotContains(t, body+settings, hidden)
		}

		code, body = authorized(t, http.MethodPut, base+"/notification-routes/namespace?namespace=weather", manager, fmt.Sprintf(
			`{"enabled":true,"routes":[{"channelId":%q,"enabled":true,"events":["dag.run.failed"]}]}`,
			created.ID))
		require.Equal(t, http.StatusOK, code, body)
		code, body = authorized(t, http.MethodGet, base+"/notification-routes/namespace", admin, "")
		require.Equal(t, http.StatusOK, code, body)
		require.NotContains(t, body, created.ID, "the default namespace's routes changed")
	})
}

// TestV2SettingsPathsAreGone proves Spec 102 "API": the workspace paths and
// the v2 paths of the routes, policies, and profile defaults answer 404,
// and the namespace's paths serve. Incident policies need a license, so their
// path answers 403 on this install.
func TestV2SettingsPathsAreGone(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	port := harness.FreePort(t)
	server := dagu.StartWithEnv(env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	defer server.Stop()
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})

	for _, path := range []string{
		"/workspaces",
		"/workspaces/ops",
		"/settings/workspaces/ops/base-config",
		"/notification-routes/global",
		"/notification-routes/workspaces/ops",
		"/incident-policies/global",
		"/incident-policies/workspaces/ops",
		"/profiles/_global",
		"/profiles/_workspaces/ops",
	} {
		code, body := authorized(t, http.MethodGet, base+path, "", "")
		require.Equal(t, http.StatusNotFound, code, "%s: %s", path, body)
	}
	code, body := authorized(t, http.MethodPut, base+"/profiles/_global/variables/TIER", "", `{"value":"v2"}`)
	require.Equal(t, http.StatusNotFound, code, body)
	for path, want := range map[string]int{
		"/notification-routes/namespace": http.StatusOK,
		"/incident-policies/namespace":   http.StatusForbidden,
		"/profiles/_defaults":            http.StatusOK,
	} {
		code, body := authorized(t, http.MethodGet, base+path, "", "")
		require.Equal(t, want, code, "%s: %s", path, body)
	}
}

// TestPagesShowNoWorkspaces proves that a page of the web UI, the
// anonymous login page included, shows none of the v2 workspaces that a
// migrated install keeps on disk.
func TestPagesShowNoWorkspaces(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	v2 := newV2Install(t, home)
	v2.workspace(t, "billing")
	workspaces, err := persisfile.NewServerStores(v2.cfg).WorkspaceStore()
	require.NoError(t, err)
	billing, err := workspaces.GetByName(t.Context(), "billing")
	require.NoError(t, err)

	port := harness.FreePort(t)
	server := dagu.StartWithEnv([]string{"DAGU_HOME=" + home}, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	defer server.Stop()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	waitForHealth(t, server, base+"/api/v1", func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})

	code, body := authorized(t, http.MethodGet, base+"/login", "", "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, "apiURL", "the login page carries the UI's configuration")
	require.NotContains(t, body, billing.ID)
}
