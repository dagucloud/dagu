// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

func TestMCPDiagnoseParallelRun(t *testing.T) {
	t.Parallel()
	server, token := setupProjectDAGsServer(t)
	command := test.ForOS(
		"if [ '${params.branch}' = bad ]; then echo 'syntax error' >&2; printf '%05000d\\n' 0 >&2; echo 'permission denied credential=fixture-secret' >&2; exit 42; fi",
		"if ('${params.branch}' -eq 'bad') { [Console]::Error.WriteLine('syntax error'); [Console]::Error.WriteLine(('x' * 5000)); [Console]::Error.WriteLine('permission denied credential=fixture-secret'); exit 42 }",
	)
	spec := fmt.Sprintf(`type: graph
steps:
  - name: fan-out
    action: dag.run
    with:
      dag: diagnosis-branch
      params:
        branch: ${ITEM}
    parallel:
      items: [good, bad]
  - name: after
    depends: [fan-out]
    run: exit 0

---
name: diagnosis-branch
params:
  - branch
steps:
  - name: call-leaf
    action: dag.run
    with:
      dag: diagnosis-leaf
      params:
        branch: ${params.branch}

---
name: diagnosis-leaf
params:
  - branch
steps:
  - name: work
    run: |
%s
`, indentCommandBlock(command, 6))
	server.Client().Post("/api/v1/dags?project=infra", api.CreateNewDAGJSONRequestBody{
		Name: "diagnosis-root",
		Spec: &spec,
	}).WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

	const runID = "diagnosis-fixture"
	paths, err := server.Config.ProjectPaths("infra")
	require.NoError(t, err)
	cmd := exec.CommandContext(t.Context(), server.Config.Paths.Executable, "start",
		"--config", server.Config.Paths.ConfigFileUsed, "--project", "infra", "--run-id", runID,
		filepath.Join(paths.DAGsDir, "diagnosis-root.yaml"))
	// The local subprocess initializes a dispatcher for child workflows.
	cmd.Env = append(server.ChildEnv, "DAGU_PEER_INSECURE=true")
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, string(output))
	require.Equal(t, 1, exitErr.ExitCode(), string(output))

	args := map[string]any{"target": "diagnose", "project": "infra", "name": "diagnosis-root", "dagRunId": runID}
	viewer := createAPIKey(t, server, token, newProjectAPIKeyRequest("diagnosis-viewer",
		api.ProjectGrant{Project: "infra", Role: api.UserRoleViewer}))
	viewerSession := connectMCP(t, server, viewer.Key)
	rootRead := readMCP(t, viewerSession, map[string]any{
		"target": "run", "project": "infra", "name": "diagnosis-root", "dagRunId": runID,
	})
	steps := rootRead["data"].(map[string]any)["steps"].([]any)
	subRuns := steps[0].(map[string]any)["subRuns"].([]any)
	require.Len(t, subRuns, 2)
	var statuses []any
	for _, sub := range subRuns {
		child := readMCP(t, viewerSession, map[string]any{"uri": sub.(map[string]any)["uri"]})
		statuses = append(statuses, child["data"].(map[string]any)["statusLabel"])
	}
	require.ElementsMatch(t, []any{"succeeded", "failed"}, statuses)

	result := readMCP(t, viewerSession, args)
	data := result["data"].(map[string]any)
	root := data["root"].(map[string]any)
	require.Equal(t, "failed", root["status"], data)
	failures := data["failures"].([]any)
	require.Len(t, failures, 1, data)
	leaf := failures[0].(map[string]any)
	require.Equal(t, float64(42), leaf["exitCode"], leaf)
	path := leaf["path"].([]any)
	require.Len(t, path, 3, leaf)
	require.Equal(t, "fan-out", path[0].(map[string]any)["step"])
	require.Equal(t, "call-leaf", path[1].(map[string]any)["step"])
	require.Equal(t, "work", path[2].(map[string]any)["step"])
	stderr := leaf["stderr"].(map[string]any)
	require.Equal(t, []any{"permission denied"}, stderr["matched"])
	require.Equal(t, float64(4096), stderr["bytesInspected"])
	require.Equal(t, true, stderr["truncated"])
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "fixture-secret")
	require.NotEmpty(t, data["rootAttempts"].(map[string]any)["items"])
	require.Equal(t, "execution_not_permitted", data["operations"].(map[string]any)["retry"].(map[string]any)["blockedBy"])

	outsider := createAPIKey(t, server, token, newProjectAPIKeyRequest("diagnosis-outsider",
		api.ProjectGrant{Project: "payments", Role: api.UserRoleViewer}))
	denied, failed := callMCP(t, connectMCP(t, server, outsider.Key), "dagu_read", args)
	require.True(t, failed, denied)
	require.Equal(t, "resource_not_found", denied["code"])
	require.NotContains(t, denied, "data")
}

func TestMCPDiagnoseLibraryRun(t *testing.T) {
	t.Parallel()
	server, token := setupLibraryServer(t)
	writeLibraryRun(t, server, "infra", "library-run")
	session := connectMCP(t, server, token)
	args := map[string]any{
		"target": "diagnose", "project": "infra", "library": true, "name": "etl", "dagRunId": "latest",
	}
	out := readMCP(t, session, args)
	data := out["data"].(map[string]any)
	require.Equal(t, "library-run", data["root"].(map[string]any)["dagRunId"])
	require.Len(t, data["rootAttempts"].(map[string]any)["items"], 1)

	args["library"] = false
	args["dagRunId"] = "library-run"
	denied, failed := callMCP(t, session, "dagu_read", args)
	require.True(t, failed, denied)
	require.Equal(t, "resource_not_found", denied["code"])
}

func TestMCPDiagnoseActionRun(t *testing.T) {
	t.Parallel()
	server, token := setupProjectDAGsServer(t)
	session := connectMCP(t, server, token)
	paths, err := server.Config.ProjectPaths("infra")
	require.NoError(t, err)

	for _, tc := range []struct {
		name         string
		outerOutputs bool
		nested       bool
		expected     [][]string
	}{
		{name: "propagated", expected: [][]string{{"call-action", "work"}}},
		{name: "invalid-outputs", outerOutputs: true, expected: [][]string{{"call-action", "work"}, {"call-action"}}},
		{name: "nested-propagated", nested: true, expected: [][]string{{"call-action", "call-inner"}}},
		{name: "nested-independent", nested: true, outerOutputs: true, expected: [][]string{{"call-action", "call-inner"}, {"call-action"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := "  - name: work\n    run: exit 42\n"
			if tc.nested {
				inner := writeDiagnosisAction(t, "inner", "  - name: work\n    run: exit 0\n", true)
				steps = "  - name: call-inner\n    action: " + inner + "\n"
			}
			outer := writeDiagnosisAction(t, "outer", steps, tc.outerOutputs)
			name := "diagnosis-action-" + tc.name
			spec := "steps:\n  - name: call-action\n    action: " + outer + "\n"
			server.Client().Post("/api/v1/dags?project=infra", api.CreateNewDAGJSONRequestBody{
				Name: name,
				Spec: &spec,
			}).WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

			const runID = "diagnosis-action"
			cmd := exec.CommandContext(t.Context(), server.Config.Paths.Executable, "start",
				"--config", server.Config.Paths.ConfigFileUsed, "--project", "infra", "--run-id", runID,
				filepath.Join(paths.DAGsDir, name+".yaml"))
			cmd.Env = append(server.ChildEnv, "DAGU_PEER_INSECURE=true")
			output, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			require.ErrorAs(t, err, &exitErr, string(output))
			require.Equal(t, 1, exitErr.ExitCode(), string(output))
			if tc.nested || tc.outerOutputs {
				require.Contains(t, string(output), "action output does not match outputs schema")
			}

			data := readMCP(t, session, map[string]any{
				"target": "diagnose", "project": "infra", "name": name, "dagRunId": runID,
			})["data"].(map[string]any)
			if tc.nested {
				require.Equal(t, float64(2), data["examined"].(map[string]any)["childReferences"])
			}
			failures := data["failures"].([]any)
			require.Len(t, failures, len(tc.expected), data)
			require.Empty(t, data["gaps"])
			for i, finding := range failures {
				failure := finding.(map[string]any)
				path := failure["path"].([]any)
				require.Len(t, path, len(tc.expected[i]))
				for j, hop := range path {
					require.Equal(t, tc.expected[i][j], hop.(map[string]any)["step"])
				}
				require.Equal(t, "failed", failure["reason"])
				if i == 0 && !tc.nested {
					require.Equal(t, float64(42), failure["exitCode"])
				} else {
					require.NotContains(t, failure, "exitCode")
				}
			}
		})
	}
}

func writeDiagnosisAction(t *testing.T, name, steps string, requireOutput bool) string {
	t.Helper()
	dir := t.TempDir()
	manifest := "apiVersion: v1alpha1\nname: " + name + "\ndag: workflow.yaml\n"
	if requireOutput {
		manifest += "outputs:\n  type: object\n  required: [missing]\n"
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "dagu-action.yaml"), []byte(manifest), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte("name: "+name+"-child\nsteps:\n"+steps), 0o600))
	return strconv.Quote("source:" + dir + "@local")
}
