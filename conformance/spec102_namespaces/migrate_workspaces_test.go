// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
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

// TestFirstStartMakesWorkspacesNamespaces proves Spec 102 "What Moves",
// "Files That Run in Place", and "Webhooks" for an install with a
// workspace. On v2, workspace billing has the DAG invoices, which has run
// once and has a webhook. After the first start with namespaces on, billing is
// a namespace, invoices runs in place as billing's with its past run, and its
// v2 webhook URL reaches it there with its v2 token, while the default
// namespace no longer reaches it. The DAG file is not changed. The run of
// retired, a DAG of billing whose file is gone by then, moves to billing by
// its own label. It also proves "`workspace` Labels After Migration": a
// default-namespace DAG labelled billing afterwards does not load, and the
// error names the namespace.
func TestFirstStartMakesWorkspacesNamespaces(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	const invoicesSpec = "labels:\n  - workspace: billing\nsteps:\n  - run: echo invoices\n"
	invoices := in.write(t, "dags/invoices.yaml", invoicesSpec)
	in.write(t, "dags/cleanup.yaml", "steps:\n  - run: echo cleanup\n")
	retired := in.write(t, "dags/retired.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo retired\n")
	auth := []string{
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	}

	var tokens map[string]string
	in.serve(t, false, auth, func(base string) {
		session := login(t, base)
		code, body := post(t, base+"/workspaces", session, `{"name":"billing"}`)
		require.Equal(t, http.StatusCreated, code, body)
		tokens = map[string]string{
			"invoices": createWebhook(t, base, session, "invoices"),
			"cleanup":  createWebhook(t, base, session, "cleanup"),
		}
	})
	in.run(false, nil, "start", invoices).ExpectExitCode(0)
	in.run(false, nil, "start", retired).ExpectExitCode(0)
	require.NoError(t, os.Remove(retired))

	in.serve(t, true, auth, func(base string) {
		// The v2 URL and the namespace URL both queue a run of billing's
		// invoices with the token v2 gave the webhook. The server opens
		// billing's stores after it reports healthy, and a request for
		// billing gets 503, which a sender retries, until then.
		for _, path := range []string{"invoices", "billing/invoices"} {
			var code int
			var body string
			require.Eventually(t, func() bool {
				code, body = post(t, base+"/webhooks/"+path, tokens["invoices"], `{}`)
				return code != http.StatusServiceUnavailable
			}, harness.WaitTimeout(t), 100*time.Millisecond, "billing did not open")
			require.Equal(t, http.StatusOK, code, "POST /webhooks/%s: %s", path, body)
			require.Contains(t, body, `"dagName":"invoices"`)
		}
		// The webhook moved with the DAG, so the default namespace has none.
		requireTrigger(t, base, "default/invoices", tokens["invoices"], http.StatusUnauthorized)
		requireTrigger(t, base, "cleanup", tokens["cleanup"], http.StatusOK)
	})

	history := in.run(true, nil, "history", "--namespace", "billing", "invoices")
	history.ExpectExitCode(0)
	require.Contains(t, history.Stdout(), "Succeeded")
	require.DirExists(t, filepath.Join(in.home, "data", "namespaces", "billing", "runs", "invoices"))
	require.NoDirExists(t, filepath.Join(in.home, "data", "namespaces", "default", "runs", "invoices"))
	history = in.run(true, nil, "history", "--namespace", "billing", "retired")
	history.ExpectExitCode(0)
	require.Contains(t, history.Stdout(), "Succeeded")
	history = in.run(true, nil, "history", "retired")
	history.ExpectExitCode(0)
	require.NotContains(t, history.Stdout(), "Succeeded")
	data, err := os.ReadFile(invoices)
	require.NoError(t, err)
	require.Equal(t, invoicesSpec, string(data))

	in.write(t, "dags/late.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo late\n")
	late := in.run(true, nil, "start", "late")
	require.NotEqual(t, 0, late.ExitCode())
	requireOutput(t, late, `its workspace label names namespace "billing"`)
}

// migratedSettingsDAG is workspace billing's DAG on v2. Its step runs only
// when the run reads billing's own db/pass, the global api/token billing
// inherited, and billing's profile default TIER over the global one.
const migratedSettingsDAG = `name: invoices
labels: [workspace=billing]
secrets:
  - name: TOKEN
    ref: api/token
  - name: PASS
    ref: db/pass
steps:
  - name: check
    preconditions:
      - condition: "${TOKEN}/${PASS}/${TIER}/${REGION}"
        expected: "global-token/billing-token/billing/eu"
    run: echo "settings ${TIER}"
`

// TestFirstStartGivesWorkspaceSettings proves Spec 102 "Settings of
// Migrated Namespaces". On v2, workspace billing has its own secret db/pass
// and profile default TIER, and inherits the global secret api/token and
// profile default REGION. After the first start with namespaces on, billing's
// DAG reads the same values in namespace billing, and its output masks the
// secrets.
func TestFirstStartGivesWorkspaceSettings(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	env := []string{"DAGU_HOME=" + home}
	port := harness.FreePort(t)
	server := dagu.StartWithEnv(env, "server", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)
	waitForHealth(t, server, base, func(body string) bool {
		return strings.Contains(body, `"status":"healthy"`)
	})
	send(t, http.MethodPost, base+"/workspaces", `{"name":"billing"}`)
	for _, secret := range []struct{ workspace, ref, value string }{
		{"", "api/token", "global-token"},
		{"", "db/pass", "global-pass-token"},
		{"billing", "db/pass", "billing-token"},
	} {
		send(t, http.MethodPost, base+"/secrets", fmt.Sprintf(
			`{"workspace":%q,"ref":%q,"providerType":"dagu-managed","value":%q}`, secret.workspace, secret.ref, secret.value))
	}
	send(t, http.MethodPut, base+"/profiles/_global/variables/TIER", `{"value":"global"}`)
	send(t, http.MethodPut, base+"/profiles/_global/variables/REGION", `{"value":"eu"}`)
	send(t, http.MethodPut, base+"/profiles/_workspaces/billing/variables/TIER", `{"value":"billing"}`)
	server.Stop()

	dagFile := filepath.Join(home, "dags", "invoices.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte(migratedSettingsDAG), 0o600))
	result := dagu.RunWithEnv(append(env, "DAGU_EXPERIMENTAL_NAMESPACES=true"), "start", "--namespace", "billing", dagFile)
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout(), "settings billing")
	require.NotContains(t, result.Stdout()+result.Stderr(), "-token")
}
