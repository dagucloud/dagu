// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cli_test

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type statusJSONResponse struct {
	Name     string                   `json:"name"`
	DAGRunID string                   `json:"dagRunId"`
	Status   string                   `json:"status"`
	Steps    []statusJSONStepResponse `json:"steps"`
}

type statusJSONStepResponse struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Error  string `json:"error"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

func decodeSingleStatusJSON(t *testing.T, stdout string) (statusJSONResponse, map[string]any) {
	t.Helper()

	var raw map[string]any
	dec := json.NewDecoder(strings.NewReader(stdout))
	require.NoError(t, dec.Decode(&raw), "stdout must be valid JSON: %q", stdout)
	var extra any
	require.ErrorIs(t, dec.Decode(&extra), io.EOF, "stdout must contain exactly one JSON object: %q", stdout)

	var resp statusJSONResponse
	require.NoError(t, json.Unmarshal([]byte(stdout), &resp))
	return resp, raw
}

// TestStatusFormatJSON verifies binary-level `dagu status --format json`:
// stdout decodes as exactly one JSON object with no tree or extra text,
// --run-id selects an earlier run rather than latest, failed runs still exit 0
// with step errors and log paths (without log contents or params), and invalid
// flag combinations fail cleanly.
func TestStatusFormatJSON(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := sharedEnv(t)

	dagu.WriteFile("status_json.yaml", `working_dir: .
params:
  - MODE=ok
  - SECRET=unset
steps:
  - name: first
    run: printf 'FIRST_LOG_SECRET\n'
  - name: second
    depends: first
    run: |
      printf 'SECOND_LOG_SECRET\n'
      if [ "${MODE}" = "fail" ]; then
        printf 'boom-stderr\n' >&2
        exit 1
      fi
`)

	const (
		okRunID   = "cli-status-json-1-ok"
		failRunID = "cli-status-json-2-fail"
	)

	okRun := dagu.RunWithEnv(env, "start", "--run-id="+okRunID, "status_json.yaml", "--", "MODE=ok", "SECRET=top-secret-ok")
	okRun.ExpectExitCode(0)

	failRun := dagu.RunWithEnv(env, "start", "--run-id="+failRunID, "status_json.yaml", "--", "MODE=fail", "SECRET=top-secret-fail")
	failRun.ExpectNonZeroExitCode()

	// Selecting the earlier succeeded run proves --run-id does not return latest.
	okStatus := dagu.RunWithEnv(env, "status", "--format", "json", "--run-id="+okRunID, "status_json.yaml")
	okStatus.ExpectExitCode(0)

	okResp, okRaw := decodeSingleStatusJSON(t, okStatus.Stdout())
	assert.Equal(t, "status_json", okResp.Name)
	assert.Equal(t, okRunID, okResp.DAGRunID)
	assert.Equal(t, "succeeded", okResp.Status)
	require.Len(t, okResp.Steps, 2)
	assert.Equal(t, "first", okResp.Steps[0].Name)
	assert.Equal(t, "succeeded", okResp.Steps[0].Status)
	assert.Empty(t, okResp.Steps[0].Error)
	assert.NotEmpty(t, okResp.Steps[0].Stdout)
	assert.NotEmpty(t, okResp.Steps[0].Stderr)
	_, err := os.Stat(okResp.Steps[0].Stdout)
	assert.NoError(t, err)
	assert.Equal(t, "second", okResp.Steps[1].Name)
	assert.Equal(t, "succeeded", okResp.Steps[1].Status)
	assert.Empty(t, okResp.Steps[1].Error)

	assert.Len(t, okRaw, 4, "top-level JSON must only expose name, dagRunId, status, steps")
	assert.NotContains(t, okStatus.Stdout(), "top-secret-ok")
	assert.NotContains(t, okStatus.Stdout(), "FIRST_LOG_SECRET")
	assert.NotContains(t, okStatus.Stdout(), "SECOND_LOG_SECRET")

	// A failed workflow is still a successful status lookup (exit 0).
	failStatus := dagu.RunWithEnv(env, "status", "--format", "json", "--run-id="+failRunID, "status_json.yaml")
	failStatus.ExpectExitCode(0)

	failResp, failRaw := decodeSingleStatusJSON(t, failStatus.Stdout())
	assert.Equal(t, "status_json", failResp.Name)
	assert.Equal(t, failRunID, failResp.DAGRunID)
	assert.Equal(t, "failed", failResp.Status)
	require.Len(t, failResp.Steps, 2)
	assert.Equal(t, "first", failResp.Steps[0].Name)
	assert.Equal(t, "succeeded", failResp.Steps[0].Status)
	assert.Empty(t, failResp.Steps[0].Error)
	assert.Equal(t, "second", failResp.Steps[1].Name)
	assert.Equal(t, "failed", failResp.Steps[1].Status)
	assert.Contains(t, failResp.Steps[1].Error, "exit status 1")
	assert.NotEmpty(t, failResp.Steps[1].Stdout)
	assert.NotEmpty(t, failResp.Steps[1].Stderr)
	assert.Len(t, failRaw, 4)
	assert.NotContains(t, failStatus.Stdout(), "top-secret-fail")
	assert.NotContains(t, failStatus.Stdout(), "FIRST_LOG_SECRET")
	assert.NotContains(t, failStatus.Stdout(), "SECOND_LOG_SECRET")

	// Omitting --run-id selects the latest run and still emits one JSON object.
	latestStatus := dagu.RunWithEnv(env, "status", "--format", "json", "status_json.yaml")
	latestStatus.ExpectExitCode(0)
	latestResp, _ := decodeSingleStatusJSON(t, latestStatus.Stdout())
	assert.Equal(t, failRunID, latestResp.DAGRunID)
	assert.Equal(t, "failed", latestResp.Status)

	// Invalid format, --recursive-output with JSON, and missing runs fail cleanly.
	invalidFmt := dagu.RunWithEnv(env, "status", "--format", "yaml", "--run-id="+okRunID, "status_json.yaml")
	invalidFmt.ExpectNonZeroExitCode()
	invalidFmt.ExpectStderrContains("--format")
	invalidFmt.ExpectStderrContains("use text or json")
	assert.Empty(t, invalidFmt.Stdout())

	recursiveJSON := dagu.RunWithEnv(env, "status", "--format", "json", "--recursive-output", "--run-id="+okRunID, "status_json.yaml")
	recursiveJSON.ExpectNonZeroExitCode()
	recursiveJSON.ExpectStderrContains("--recursive-output")
	assert.Empty(t, recursiveJSON.Stdout())

	missingRun := dagu.RunWithEnv(env, "status", "--format", "json", "--run-id=no-such-run", "status_json.yaml")
	missingRun.ExpectNonZeroExitCode()
	assert.Empty(t, missingRun.Stdout())
}
