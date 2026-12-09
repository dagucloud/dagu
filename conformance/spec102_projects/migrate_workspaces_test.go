// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_projects_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestFirstStartMakesWorkspacesProjects proves Spec 102 "What Moves",
// "Files That Run in Place", and "Webhooks" for an install with a
// workspace. On v2, workspace billing has the DAG invoices, which has run
// once and has a webhook. After the first start, billing is a project,
// invoices runs in place as billing's with its past run, and its v2 webhook
// URL reaches it there with its v2 token, while the default project no
// longer reaches it. The DAG file is not changed. It also proves
// "`workspace` Labels After Migration": a default-project DAG labelled
// billing afterwards does not load, and the error names the project.
func TestFirstStartMakesWorkspacesProjects(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	const invoicesSpec = "labels:\n  - workspace: billing\nsteps:\n  - run: echo invoices\n"
	invoices := in.write(t, "dags/invoices.yaml", invoicesSpec)
	in.write(t, "dags/cleanup.yaml", "steps:\n  - run: echo cleanup\n")
	auth := []string{
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass",
	}

	v2 := newV2Install(t, in.home)
	v2.workspace(t, "billing")
	tokens := map[string]string{
		"invoices": v2.webhook(t, "invoices"),
		"cleanup":  v2.webhook(t, "cleanup"),
	}
	v2.run(t, invoices)

	in.serve(t, auth, func(base string) {
		// The v2 URL and the project URL both queue a run of billing's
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
		// The webhook moved with the DAG, so the default project has none.
		requireTrigger(t, base, "default/invoices", tokens["invoices"], http.StatusUnauthorized)
		requireTrigger(t, base, "cleanup", tokens["cleanup"], http.StatusOK)
	})

	history := in.run(nil, "history", "--project", "billing", "invoices")
	history.ExpectExitCode(0)
	require.Contains(t, history.Stdout(), "Succeeded")
	require.DirExists(t, filepath.Join(in.home, "data", "projects", "billing", "runs", "invoices"))
	require.NoDirExists(t, filepath.Join(in.home, "data", "projects", "default", "runs", "invoices"))
	data, err := os.ReadFile(invoices)
	require.NoError(t, err)
	require.Equal(t, invoicesSpec, string(data))

	in.write(t, "dags/late.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo late\n")
	late := in.run(nil, "start", "late")
	require.NotEqual(t, 0, late.ExitCode())
	requireOutput(t, late, `its workspace label names project "billing"`)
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
// Migrated Projects". On v2, workspace billing has its own secret db/pass
// and profile default TIER, and inherits the global secret api/token and
// profile default REGION. After the first start, billing's DAG reads the
// same values in project billing, and its output masks the secrets.
func TestFirstStartGivesWorkspaceSettings(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	v2 := newV2Install(t, home)
	v2.workspace(t, "billing")
	v2.secret(t, "", "api/token", "global-token")
	v2.secret(t, "", "db/pass", "global-pass-token")
	v2.secret(t, "billing", "db/pass", "billing-token")
	v2.profileDefault(t, "", "TIER", "global")
	v2.profileDefault(t, "", "REGION", "eu")
	v2.profileDefault(t, "billing", "TIER", "billing")

	dagFile := writeDAGFile(t, filepath.Join(home, "dags", "invoices.yaml"), migratedSettingsDAG)
	result := dagu.RunWithEnv([]string{"DAGU_HOME=" + home}, "start", "--project", "billing", dagFile)
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout(), "settings billing")
	require.NotContains(t, result.Stdout()+result.Stderr(), "-token")
}

// TestFirstStartKeepsWorkspaceDefaultProfile proves Spec 102 "Settings of
// Migrated Projects" for a default profile. On v2, workspace billing selects
// profile prod as its default. After the first start, a run of billing's DAG
// that selects no profile runs with prod in project billing.
func TestFirstStartKeepsWorkspaceDefaultProfile(t *testing.T) {
	t.Parallel()

	in := newLibraryInstall(t)
	v2 := newV2Install(t, in.home)
	v2.workspace(t, "billing")
	v2.profile(t, "prod", "STAGE", "prod")
	v2.defaultProfile(t, "billing", "prod")
	in.write(t, "dags/invoices.yaml", "labels: [workspace=billing]\nsteps:\n  - run: test \"${STAGE}\" = prod\n")

	in.serve(t, nil, func(base string) {
		code, body := post(t, base+"/dags/invoices/start?project=billing", "", "{}")
		require.Equal(t, http.StatusOK, code, body)
		var started struct {
			DagRunID string `json:"dagRunId"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &started))
		run := base + "/dag-runs/invoices/" + started.DagRunID + "?project=billing"
		var final string
		require.Eventually(t, func() bool {
			code, final = get(t, run)
			return code == http.StatusOK && (strings.Contains(final, `"statusLabel":"succeeded"`) ||
				strings.Contains(final, `"statusLabel":"failed"`))
		}, harness.WaitTimeout(t), 100*time.Millisecond)
		require.Contains(t, final, `"statusLabel":"succeeded"`)
	})
}
