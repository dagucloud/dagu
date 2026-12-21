// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

func TestMCPDiagnoseParallelRun(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	command := test.ForOS(
		"if [ '${params.branch}' = bad ]; then exit 42; fi",
		"if ('${params.branch}' -eq 'bad') { exit 42 }",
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
	server.Client().Post("/api/v1/dags?namespace=infra", api.CreateNewDAGJSONRequestBody{
		Name: "diagnosis-root",
		Spec: &spec,
	}).WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

	const runID = "diagnosis-fixture"
	paths, err := server.Config.NamespacePaths("infra")
	require.NoError(t, err)
	cmd := exec.CommandContext(t.Context(), server.Config.Paths.Executable, "start",
		"--config", server.Config.Paths.ConfigFileUsed, "--namespace", "infra", "--run-id", runID,
		filepath.Join(paths.DAGsDir, "diagnosis-root.yaml"))
	// The local subprocess initializes a dispatcher for child workflows.
	cmd.Env = append(server.ChildEnv, "DAGU_PEER_INSECURE=true")
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, string(output))
	require.Equal(t, 1, exitErr.ExitCode(), string(output))

	args := map[string]any{"target": "diagnose", "namespace": "infra", "name": "diagnosis-root", "dagRunId": runID}
	viewer := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("diagnosis-viewer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleViewer}))
	data := readMCP(t, connectMCP(t, server, viewer.Key), args)["data"].(map[string]any)
	require.Equal(t, "failed", data["root"].(map[string]any)["statusLabel"], data)
	require.Empty(t, data["aborts"], data)
	require.Empty(t, data["gaps"], data)
	failures := data["failures"].([]any)
	require.Len(t, failures, 1, data)
	failure := failures[0].(map[string]any)
	require.Equal(t, []any{"fan-out", "call-leaf", "work"}, diagnosisPathSteps(failure))
	require.Contains(t, failure["error"], "exit status 42")
	logURI := failure["logUri"].(string)
	require.True(t, strings.HasPrefix(logURI, "dagu://runs/diagnosis-root/"+runID+"/sub/"), logURI)
	require.True(t, strings.HasSuffix(logURI, "/steps/work/logs?namespace=infra"), logURI)

	outsider := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("diagnosis-outsider",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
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
		"target": "diagnose", "namespace": "infra", "library": true, "name": "etl", "dagRunId": "latest",
	}
	out := readMCP(t, session, args)
	root := out["data"].(map[string]any)["root"].(map[string]any)
	require.Equal(t, "library-run", root["dagRunId"])
	require.Equal(t, "dagu://runs/etl/library-run?namespace=infra&library=true", root["uri"])

	args["library"] = false
	args["dagRunId"] = "library-run"
	denied, failed := callMCP(t, session, "dagu_read", args)
	require.True(t, failed, denied)
	require.Equal(t, "resource_not_found", denied["code"])
}

// An action runs its workflow as a child run. A failure inside that workflow
// is reported at its step; an action that fails on its own outputs is
// reported at the step that calls it.
func TestMCPDiagnoseActionRun(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	session := connectMCP(t, server, token)
	paths, err := server.Config.NamespacePaths("infra")
	require.NoError(t, err)

	for _, tc := range []struct {
		name         string
		outerOutputs bool
		nested       bool
		expected     []any
	}{
		{name: "propagated", expected: []any{"call-action", "work"}},
		{name: "invalid-outputs", outerOutputs: true, expected: []any{"call-action", "work"}},
		{name: "nested-propagated", nested: true, expected: []any{"call-action", "call-inner"}},
		{name: "nested-independent", nested: true, outerOutputs: true, expected: []any{"call-action", "call-inner"}},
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
			server.Client().Post("/api/v1/dags?namespace=infra", api.CreateNewDAGJSONRequestBody{
				Name: name,
				Spec: &spec,
			}).WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

			const runID = "diagnosis-action"
			cmd := exec.CommandContext(t.Context(), server.Config.Paths.Executable, "start",
				"--config", server.Config.Paths.ConfigFileUsed, "--namespace", "infra", "--run-id", runID,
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
				"target": "diagnose", "namespace": "infra", "name": name, "dagRunId": runID,
			})["data"].(map[string]any)
			require.Empty(t, data["gaps"], data)
			failures := data["failures"].([]any)
			require.Len(t, failures, 1, data)
			require.Equal(t, tc.expected, diagnosisPathSteps(failures[0].(map[string]any)))
		})
	}
}

// diagnosisPathSteps returns the step of each hop on a finding's path.
func diagnosisPathSteps(finding map[string]any) []any {
	var steps []any
	for _, hop := range finding["path"].([]any) {
		steps = append(steps, hop.(map[string]any)["step"])
	}
	return steps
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
