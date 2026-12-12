// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemoteRunQuotedParams(t *testing.T) {
	t.Parallel()

	const fileName = "remote-input"
	const dagName = "remote-declared"
	server := test.SetupServer(t)
	server.CreateDAGFile(t, server.Config.Paths.DAGsDir, fileName, []byte(fmt.Sprintf(`name: %s
params: default
steps:
  - name: print
    run: echo ok
`, dagName)))
	baseURL := fmt.Sprintf("http://%s:%d/api/v1", server.Config.Server.Host, server.Config.Server.Port)
	test.RunBuiltCLI(t, server.Helper, nil, "context", "add", "review",
		"--server="+baseURL, "--api-key=dagu_reviewtest123456789")
	// A start returns once the run answers on its control socket, which can
	// be before the run saves its first status; a queued run is saved at once.
	savedStatus := func(t *testing.T, command, runID string) *ir.DAGRunStatus {
		t.Helper()
		want := ir.Queued
		if command == "start" {
			want = ir.Succeeded
		}
		var status *ir.DAGRunStatus
		require.Eventually(t, func() bool {
			current, err := server.DAGRunMgr.GetSavedStatus(server.Context, ir.NewDAGRunRef(dagName, runID))
			status = current
			return err == nil && current.Status == want
		}, 10*time.Second, 50*time.Millisecond)
		return status
	}

	for _, command := range []string{"start", "enqueue"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()

			for _, tt := range []struct {
				name       string
				flags      []string
				dash       []string
				stdin      string
				wantParams string
				wantErr    string
			}{
				{name: "Stdin", flags: []string{"--params-stdin"}, stdin: `"hello world"`, wantParams: "1=hello world"},
				{name: "EmptyValue", flags: []string{"--params-stdin"}, stdin: `""`, wantParams: "1="},
				{name: "SpacedValue", flags: []string{"--params-stdin"}, stdin: `" hello world "`, wantParams: "1= hello world "},
				{name: "ExcessValues", flags: []string{"--params-stdin"}, stdin: `"hello world" "second value"`, wantErr: "too many positional params: expected at most 1, got 2"},
				{name: "Flag", flags: []string{`--params="\"hello world\""`}, wantParams: "1=hello world"},
				{name: "Dash", dash: []string{"--", "hello world"}, wantParams: "1=hello world"},
			} {
				t.Run(tt.name, func(t *testing.T) {
					t.Parallel()

					runID := command + "-" + strings.ToLower(tt.name)
					args := []string{command, "--context=review", "--run-id=" + runID}
					args = append(args, tt.flags...)
					args = append(args, fileName)
					args = append(args, tt.dash...)
					ctx, cancel := context.WithTimeout(server.Context, 30*time.Second)
					defer cancel()
					cli := exec.CommandContext(ctx, server.Config.Paths.Executable, test.WithConfigFlag(args, server.Config)...) //nolint:gosec // Executes the binary built by the test harness.
					cli.Env = server.ChildEnv
					cli.Stdin = strings.NewReader(tt.stdin)
					output, err := cli.CombinedOutput()
					if tt.wantErr != "" {
						require.Error(t, err)
						require.Contains(t, string(output), tt.wantErr)
						return
					}
					require.NoError(t, err, "output: %s", output)
					require.Contains(t, string(output), runID)
					require.Equal(t, tt.wantParams, savedStatus(t, command, runID).Params)
				})
			}
		})
	}

	for _, endpoint := range []string{"start", "enqueue"} {
		t.Run("API/"+endpoint, func(t *testing.T) {
			t.Parallel()

			params := `"hello world"`
			runID := "api-" + endpoint
			path := "/api/v1/dags/" + fileName + "/" + endpoint
			if endpoint == "start" {
				server.Client().Post(path, api.ExecuteDAGJSONRequestBody{
					Params: &params, DagRunId: &runID,
				}).ExpectStatus(http.StatusOK).Send(t)
			} else {
				server.Client().Post(path, api.EnqueueDAGDAGRunJSONRequestBody{
					Params: &params, DagRunId: &runID,
				}).ExpectStatus(http.StatusOK).Send(t)
			}
			require.Equal(t, "1=hello world", savedStatus(t, endpoint, runID).Params)
		})
	}
}

// TestRemoteStatusJSONIntegration verifies remote `dagu status --format json`
// against a live HTTP server returning the real dagRunDetails envelope,
// including failed lifecycle handlers and exact --run-id selection.
func TestRemoteStatusJSONIntegration(t *testing.T) {
	t.Parallel()

	const fileName = "remote-status"
	const dagName = "remote-status-dag"
	server := test.SetupServer(t)
	server.CreateDAGFile(t, server.Config.Paths.DAGsDir, fileName, []byte(fmt.Sprintf(`name: %s
params:
  - MODE=ok
steps:
  - name: work
    run: echo working
handler_on:
  exit:
    run: |
      if [ "${MODE}" = "fail-exit" ]; then
        exit 1
      fi
      echo done
`, dagName)))

	baseURL := fmt.Sprintf("http://%s:%d/api/v1", server.Config.Server.Host, server.Config.Server.Port)
	test.RunBuiltCLI(t, server.Helper, nil, "context", "add", "review",
		"--server="+baseURL, "--api-key=dagu_reviewtest123456789")

	runRemoteCLI := func(t *testing.T, args ...string) (string, string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(server.Context, 30*time.Second)
		defer cancel()
		cli := exec.CommandContext(ctx, server.Config.Paths.Executable, test.WithConfigFlag(args, server.Config)...) //nolint:gosec // Executes the binary built by the test harness.
		cli.Env = server.ChildEnv
		var stdout, stderr bytes.Buffer
		cli.Stdout = &stdout
		cli.Stderr = &stderr
		err := cli.Run()
		return stdout.String(), stderr.String(), err
	}

	waitStatus := func(t *testing.T, runID string, want ir.Status) {
		t.Helper()
		require.Eventually(t, func() bool {
			current, err := server.DAGRunMgr.GetSavedStatus(server.Context, ir.NewDAGRunRef(dagName, runID))
			return err == nil && current.Status == want
		}, 10*time.Second, 50*time.Millisecond)
	}

	_, stderr, err := runRemoteCLI(t, "start", "--context=review", "--run-id=remote-1-ok", fileName, "--", "MODE=ok")
	require.NoError(t, err, "stderr: %s", stderr)
	waitStatus(t, "remote-1-ok", ir.Succeeded)

	_, stderr, err = runRemoteCLI(t, "start", "--context=review", "--run-id=remote-2-fail", fileName, "--", "MODE=fail-exit")
	require.NoError(t, err, "stderr: %s", stderr)
	waitStatus(t, "remote-2-fail", ir.Failed)

	okOut, okErr, err := runRemoteCLI(t, "status", "--context=review", "--format", "json", "--run-id=remote-1-ok", fileName)
	require.NoError(t, err, "stderr: %s", okErr)
	okObj := decodeSingleJSONObject(t, okOut)
	assert.Equal(t, dagName, okObj["name"])
	assert.Equal(t, "remote-1-ok", okObj["dagRunId"])
	assert.Equal(t, "succeeded", okObj["status"])
	okSteps, ok := okObj["steps"].([]any)
	require.True(t, ok)
	require.Len(t, okSteps, 2)
	assert.Equal(t, "work", okSteps[0].(map[string]any)["name"])
	assert.Equal(t, "succeeded", okSteps[0].(map[string]any)["status"])
	assert.Equal(t, "onExit", okSteps[1].(map[string]any)["name"])
	assert.Equal(t, "succeeded", okSteps[1].(map[string]any)["status"])

	failOut, failErr, err := runRemoteCLI(t, "status", "--context=review", "--format", "json", "--run-id=remote-2-fail", fileName)
	require.NoError(t, err, "stderr: %s", failErr)
	failObj := decodeSingleJSONObject(t, failOut)
	assert.Equal(t, dagName, failObj["name"])
	assert.Equal(t, "remote-2-fail", failObj["dagRunId"])
	assert.Equal(t, "failed", failObj["status"])
	failSteps, ok := failObj["steps"].([]any)
	require.True(t, ok)
	require.Len(t, failSteps, 2)
	assert.Equal(t, "work", failSteps[0].(map[string]any)["name"])
	assert.Equal(t, "succeeded", failSteps[0].(map[string]any)["status"])
	exitStep := failSteps[1].(map[string]any)
	assert.Equal(t, "onExit", exitStep["name"])
	assert.Equal(t, "failed", exitStep["status"])
	assert.NotEmpty(t, exitStep["error"])
	assert.NotEmpty(t, exitStep["stdout"])
	assert.NotEmpty(t, exitStep["stderr"])
}
