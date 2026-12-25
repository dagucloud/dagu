// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSecretMasking(t *testing.T) {
	t.Parallel()

	t.Run("FileProviderMasksInStdout", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		// Create a temporary secret file
		secretValue := "super-secret-token-12345"
		secretFile := th.TempFile(t, "secret.txt", []byte(secretValue))

		dag := th.DAG(t, `
secrets:
  - name: API_TOKEN
    provider: file
    key: `+secretFile+`

steps:
  - name: echo-secret
    run: echo "Token is ${API_TOKEN}"
    output: RESULT
`)
		agent := dag.Agent()
		agent.RunSuccess(t)

		dag.AssertLatestStatus(t, ir.Succeeded)

		// Get the dag-run status to find the stdout file
		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)

		// Read the stdout file - should contain masked value
		node := status.Nodes[0]
		stdoutFile := node.Stdout
		require.NotEmpty(t, stdoutFile, "stdout file should be set")

		stdoutContent, err := os.ReadFile(stdoutFile)
		require.NoError(t, err)

		// The secret value should be masked
		require.NotContains(t, string(stdoutContent), secretValue, "secret should be masked in stdout")
		require.Contains(t, string(stdoutContent), "*******", "masked placeholder should appear")
	})

	t.Run("EnvProviderMasksInOutput", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		secretValue := "my-api-key-67890"

		dag := th.DAG(t, `
env:
  - MY_SECRET=`+secretValue+`

secrets:
  - name: SECRET_FROM_ENV
    provider: env
    key: MY_SECRET

steps:
  - name: use-secret
    run: echo "Secret value is ${SECRET_FROM_ENV}"
    output: OUTPUT
`)
		agent := dag.Agent()
		agent.RunSuccess(t)

		dag.AssertLatestStatus(t, ir.Succeeded)

		// Get stdout file and verify masking
		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)

		node := status.Nodes[0]
		stdoutFile := node.Stdout
		stdoutContent, err := os.ReadFile(stdoutFile)
		require.NoError(t, err)

		require.NotContains(t, string(stdoutContent), secretValue, "secret should be masked")
		require.Contains(t, string(stdoutContent), "*******", "masked value should appear")
	})

	t.Run("EnvSecretFromDotenvFile", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		secretValue := "dotenv-loaded-secret-2468"
		dotenvContent := fmt.Sprintf("DOTENV_SECRET=%s\n", secretValue)
		dotenvPath := th.TempFile(t, ".env", []byte(dotenvContent))
		workDir := filepath.Dir(dotenvPath)

		dag := th.DAG(t, fmt.Sprintf(`
working_dir: %q
dotenv: .env

secrets:
  - name: DOTENV_SECRET
    provider: env
    key: DOTENV_SECRET

steps:
  - name: use-dotenv-secret
    run: echo "Dotenv secret is ${DOTENV_SECRET}"
    output: RESULT
`, workDir))

		agent := dag.Agent()
		agent.RunSuccess(t)

		dag.AssertLatestStatus(t, ir.Succeeded)

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)

		stdoutContent, err := os.ReadFile(status.Nodes[0].Stdout)
		require.NoError(t, err)

		stdout := string(stdoutContent)

		require.NotContains(t, stdout, secretValue, "secret from dotenv should be masked in stdout")
		require.Contains(t, stdout, "*******", "masked value should appear")
		require.Contains(t, stdout, "Dotenv secret is", "expected log message")
	})

	t.Run("MultipleSecretsMaskedCorrectly", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		secret1 := "secret-one-abc"
		secret2 := "secret-two-xyz"
		secretFile1 := th.TempFile(t, "secret1.txt", []byte(secret1))
		secretFile2 := th.TempFile(t, "secret2.txt", []byte(secret2))

		dag := th.DAG(t, `
secrets:
  - name: FIRST_SECRET
    provider: file
    key: `+secretFile1+`
  - name: SECOND_SECRET
    provider: file
    key: `+secretFile2+`

steps:
  - name: echo-both
    run: |
      `+test.LabeledExpandedOutput("First: ", "${FIRST_SECRET}")+`
      `+test.LabeledExpandedOutput("Second: ", "${SECOND_SECRET}")+`
    output: RESULT
`)
		agent := dag.Agent()
		agent.RunSuccess(t)

		dag.AssertLatestStatus(t, ir.Succeeded)

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)

		node := status.Nodes[0]
		stdoutContent, err := os.ReadFile(node.Stdout)
		require.NoError(t, err)

		// Both secrets should be masked
		require.NotContains(t, string(stdoutContent), secret1)
		require.NotContains(t, string(stdoutContent), secret2)
		require.Contains(t, string(stdoutContent), "*******")
	})

	t.Run("SecretMaskedInLogFile", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		secretValue := "log-secret-999"
		secretFile := th.TempFile(t, "log-secret.txt", []byte(secretValue))

		dag := th.DAG(t, `
secrets:
  - name: LOG_SECRET
    provider: file
    key: `+secretFile+`

steps:
  - name: log-step
    run: |
      echo "Before secret"
      echo "The secret is ${LOG_SECRET}"
      echo "After secret"
`)
		agent := dag.Agent()
		agent.RunSuccess(t)

		dag.AssertLatestStatus(t, ir.Succeeded)

		// Get node and read both stdout and the main log
		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)

		node := status.Nodes[0]
		stdoutContent, err := os.ReadFile(node.Stdout)
		require.NoError(t, err)

		// Verify secret is masked in stdout
		require.NotContains(t, string(stdoutContent), secretValue)
		require.Contains(t, string(stdoutContent), "Before secret")
		require.Contains(t, string(stdoutContent), "After secret")
	})

	t.Run("NoSecretsNoMasking", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		normalValue := "not-a-secret"

		dag := th.DAG(t, `
steps:
  - name: normal-output
    run: echo "Value is `+normalValue+`"
    output: RESULT
`)
		agent := dag.Agent()
		agent.RunSuccess(t)

		dag.AssertLatestStatus(t, ir.Succeeded)

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)

		node := status.Nodes[0]
		stdoutContent, err := os.ReadFile(node.Stdout)
		require.NoError(t, err)

		// Normal value should not be masked
		require.Contains(t, string(stdoutContent), normalValue)
		require.NotContains(t, string(stdoutContent), "*******")
	})

	t.Run("RelativePathWithWorkingDir", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		// Keep the working dir under the helper temp root so Windows cleanup
		// does not fail while the runtime is still releasing file handles.
		workDir := filepath.Join(th.Config.Paths.DataDir, "relative-secret-working-dir")
		require.NoError(t, os.MkdirAll(workDir, 0750))
		secretValue := "relative-path-secret-999"

		// Create secret file directly in the working directory
		secretFilePath := workDir + "/secret.txt"
		require.NoError(t, os.WriteFile(secretFilePath, []byte(secretValue), 0600))

		dag := th.DAG(t, `
working_dir: `+workDir+`

secrets:
  - name: RELATIVE_SECRET
    provider: file
    key: secret.txt

steps:
  - name: use-relative-secret
    run: |
      echo "Secret from relative path ${RELATIVE_SECRET}"
    output: OUTPUT
`)
		agent := dag.Agent()
		agent.RunSuccess(t)

		dag.AssertLatestStatus(t, ir.Succeeded)

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)

		node := status.Nodes[0]
		stdoutContent, err := os.ReadFile(node.Stdout)
		require.NoError(t, err)

		// Secret should be masked even when loaded from relative path
		require.NotContains(t, string(stdoutContent), secretValue, "secret loaded from relative path should be masked")
		require.Contains(t, string(stdoutContent), "*******", "masked value should appear")
		require.Contains(t, string(stdoutContent), "Secret from relative path", "log message should be present")
	})

	t.Run("EmptySecretValueDoesNotMaskEverything", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		// Test that empty secret values don't cause masking of all output
		// (which would happen if strings.ReplaceAll is called with empty string)
		normalOutput := "This is normal output that should not be masked"

		dag := th.DAG(t, `
env:
  - EMPTY_SECRET=

secrets:
  - name: EMPTY_SECRET
    provider: env
    key: EMPTY_SECRET

steps:
  - name: test-empty-secret
    run: echo "`+normalOutput+`"
    output: RESULT
`)
		agent := dag.Agent()
		agent.RunSuccess(t)

		dag.AssertLatestStatus(t, ir.Succeeded)

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)

		node := status.Nodes[0]
		stdoutContent, err := os.ReadFile(node.Stdout)
		require.NoError(t, err)

		// The output should NOT be masked (no stream of *******)
		require.Contains(t, string(stdoutContent), normalOutput, "output should not be masked when secret is empty")
		// Should not have replaced every character with *******
		require.NotContains(t, string(stdoutContent), "*******T*******h*******i*******s", "should not mask between every character")
	})

	t.Run("RelativePathFromDAGLocation", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		// Keep the working dir under the helper temp root so Windows cleanup
		// does not fail while the runtime is still releasing file handles.
		workDir := filepath.Join(th.Config.Paths.DataDir, "dag-location-secret-working-dir")
		require.NoError(t, os.MkdirAll(workDir, 0750))

		secretValue := "dag-location-secret-123"

		// Ensure DAGsDir exists
		require.NoError(t, os.MkdirAll(th.Config.Paths.DAGsDir, 0750))

		// Create secret file in the DAG directory (th.Config.Paths.DAGsDir)
		// The DAG method creates DAG files in this directory, so we put the secret there too
		secretFilePath := th.Config.Paths.DAGsDir + "/secret.txt"
		require.NoError(t, os.WriteFile(secretFilePath, []byte(secretValue), 0600))

		// Create DAG with workingDir set to a different directory
		// The secret file is NOT in workingDir, but in the DAG file's directory
		dag := th.DAG(t, `
working_dir: `+workDir+`

secrets:
  - name: DAG_SECRET
    provider: file
    key: secret.txt

steps:
  - name: use-dag-location-secret
    run: |
      echo "Secret from DAG location ${DAG_SECRET}"
    output: OUTPUT
`)
		agent := dag.Agent()
		agent.RunSuccess(t)

		dag.AssertLatestStatus(t, ir.Succeeded)

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)

		node := status.Nodes[0]
		stdoutContent, err := os.ReadFile(node.Stdout)
		require.NoError(t, err)

		// Secret should be found (from DAG location) and masked
		require.NotContains(t, string(stdoutContent), secretValue, "secret loaded from DAG location should be masked")
		require.Contains(t, string(stdoutContent), "*******", "masked value should appear")
		require.Contains(t, string(stdoutContent), "Secret from DAG location", "log message should be present")
	})

	t.Run("SecretsInStepLevelEnv", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		// Create secret file
		secretValue := "super-secret-db-password-789"
		secretFile := th.TempFile(t, "db-password.txt", []byte(secretValue))

		// Set up environment variable for env provider
		apiTokenValue := "api-token-xyz-123"

		dag := th.DAG(t, `
env:
  - PROD_API_TOKEN: `+apiTokenValue+`

secrets:
  - name: API_TOKEN
    provider: env
    key: PROD_API_TOKEN
  - name: DB_PASSWORD
    provider: file
    key: `+secretFile+`

steps:
  - name: use-secrets-in-env
    run: |
      `+test.LabeledExpandedOutput("Auth header: ", "${AUTH_HEADER}")+`
      `+test.LabeledExpandedOutput("DB pass: ", "${DB_PASS}")+`
      `+test.LabeledExpandedOutput("Strict mode: ", "${STRICT_MODE}")+`
    env:
      AUTH_HEADER: "Bearer ${API_TOKEN}"
      DB_PASS: "${DB_PASSWORD}"
      STRICT_MODE: "1"
    output: RESULT
`)
		agent := dag.Agent()
		agent.RunSuccess(t)

		dag.AssertLatestStatus(t, ir.Succeeded)

		// Get stdout file and verify masking
		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)

		node := status.Nodes[0]
		stdoutContent, err := os.ReadFile(node.Stdout)
		require.NoError(t, err)

		stdout := string(stdoutContent)

		// Both secrets should be masked in output
		require.NotContains(t, stdout, apiTokenValue, "API token should be masked")
		require.NotContains(t, stdout, secretValue, "DB password should be masked")
		require.Contains(t, stdout, "*******", "masked value should appear")

		// Non-secret values should appear
		require.Contains(t, stdout, "Strict mode: 1", "non-secret env var should appear")
		require.Contains(t, stdout, "Auth header: Bearer", "prefix should appear")
		require.Contains(t, stdout, "DB pass:", "label should appear")
	})

	// A local child run inherits the secrets of its parent run without
	// declaring them; its stored status masks them as its own.
	t.Run("InheritedSecretMaskedInChildStatus", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("fixture uses POSIX shell commands")
		}
		t.Parallel()

		th := test.Setup(t)

		secretValue := "inherited-secret-7f3a9c"
		secretFile := th.TempFile(t, "inherited-secret.txt", []byte(secretValue))

		dag := th.DAG(t, `
secrets:
  - name: PARENT_TOKEN
    provider: file
    key: `+secretFile+`
steps:
  - name: call-child
    action: dag.run
    with:
      dag: inherits_secret
---
name: inherits_secret
steps:
  - name: publish
    run: echo "token=${PARENT_TOKEN}"
    output: RESULT
  - name: connect
    run: |
      echo "postgres://app:${PARENT_TOKEN}@db" >&2
      exit 1
`)
		dagAgent := dag.Agent()
		dagAgent.RunError(t)

		parent := dagAgent.Status(th.Context)
		require.Len(t, parent.Nodes[0].SubRuns, 1)
		attempt, err := th.DAGRunRepository.FindSubAttempt(th.Context,
			ir.NewDAGRunRef(dag.Name, parent.DAGRunID), parent.Nodes[0].SubRuns[0].DAGRunID)
		require.NoError(t, err)
		child, err := attempt.ReadStatus(th.Context)
		require.NoError(t, err)

		publish, err := child.NodeByName("publish")
		require.NoError(t, err)
		require.NotNil(t, publish.OutputVariables)
		require.Equal(t, "token=*******", publish.OutputVariables.Variables()["RESULT"])
		connect, err := child.NodeByName("connect")
		require.NoError(t, err)
		require.Contains(t, connect.Error, "postgres://app:*******@db")

		statusJSON, err := json.Marshal(child)
		require.NoError(t, err)
		require.NotContains(t, string(statusJSON), secretValue)
	})

	// The error a failed local child run hands back to its parent masks the
	// secrets of the child, which the parent run does not hold.
	t.Run("ChildSecretMaskedInParentStatus", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("fixture uses POSIX shell commands")
		}
		t.Parallel()

		th := test.Setup(t)

		secretValue := "child-secret-4b8e1d"
		secretFile := th.TempFile(t, "child-secret.txt", []byte(secretValue))

		dag := th.DAG(t, `
steps:
  - name: call-child
    action: dag.run
    with:
      dag: owns_secret
---
name: owns_secret
secrets:
  - name: CHILD_TOKEN
    provider: file
    key: `+secretFile+`
steps:
  - name: connect
    run: |
      echo "postgres://app:${CHILD_TOKEN}@db" >&2
      exit 1
`)
		dag.Agent().RunError(t)

		parent, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Contains(t, parent.Nodes[0].Error, "postgres://app:*******@db")

		statusJSON, err := json.Marshal(parent)
		require.NoError(t, err)
		require.NotContains(t, string(statusJSON), secretValue)
	})
}

// The run log holds startup warnings, such as a tracer endpoint that a
// secret expands into, the errors of failed step attempts, and the error of
// the run. It masks the secrets of the run as its stored status does.
func TestSecretMaskedInRunLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	t.Parallel()

	th := test.SetupCommand(t)

	secretValue := "run-log-secret-2c9d5e"
	secretFile := th.TempFile(t, "run-log-secret.txt", []byte(secretValue))
	th.CreateDAGFile(t, "run_log_secret.yaml", `
secrets:
  - name: DB_TOKEN
    provider: file
    key: `+secretFile+`
otel:
  enabled: true
  endpoint: ftp://u:${DB_TOKEN}@host/v1/traces
steps:
  - name: connect
    retry_policy:
      limit: 1
      interval_sec: 0
    run: |
      echo "postgres://app:${DB_TOKEN}@db" >&2
      exit 1
`)
	runID := uuid.Must(uuid.NewV7()).String()
	err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
		Args: []string{"start", "--run-id", runID, "run_log_secret"},
	})
	require.Error(t, err)

	// The harness sends the run log to LoggingOutput.
	runLog := th.LoggingOutput.String()
	require.Contains(t, runLog, "Failed to initialize OpenTelemetry tracer")
	require.Contains(t, runLog, "Step execution failed; retrying")
	require.Contains(t, runLog, "Failed to execute dag-run")
	require.Contains(t, runLog, "postgres://app:*******@db")
	require.NotContains(t, runLog, secretValue)
}

// A value that a path selects from a JSON secret is masked wherever the secret
// is, also in the log of a step or a child run that gets it from another step.
// A short or common one, such as db, stays readable.
func TestSecretPathMasked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	t.Parallel()

	th := test.SetupCommand(t)
	const password, token = "path-password-7f3a", "path-token-91c2"
	th.CreateDAGFile(t, "secret_path.yaml", `
secrets:
  - name: DATA
    provider: file
    key: '`+th.TempFile(t, "data.json", []byte(`{"password":"`+password+`","app":{"token":"`+token+`"},"name":"db","tls":true}`))+`'
steps:
  - id: login
    run: echo "login ${DATA.password}"
    output: LOGIN
  - id: report
    depends: login
    run: echo "report ${LOGIN} ${DATA.name} ${DATA.tls}"
  - id: alias
    depends: report
    env: [{APP: "${DATA.app}"}]
    run: echo "alias ${APP.token}"
  - id: child
    depends: alias
    action: dag.run
    with: {dag: child, params: {LOGIN: "${LOGIN}"}}
  - id: broken
    depends: child
    run: echo "refused ${DATA.password}" >&2; exit 1
---
name: child
params: {LOGIN: ""}
steps:
  - run: echo "child ${LOGIN}"
`)
	runID := uuid.Must(uuid.NewV7()).String()
	require.Error(t, th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
		Args: []string{"start", "--run-id", runID, "secret_path"},
	}))

	var logs strings.Builder
	require.NoError(t, filepath.WalkDir(th.Config.Paths.LogDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		logs.Write(data)
		return err
	}))
	for _, line := range []string{
		"login *******", "report login ******* db true", "alias *******", "child login *******", "refused *******",
	} {
		assert.Contains(t, logs.String(), line+"\n")
	}
	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef("secret_path", runID))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	stored, err := json.Marshal(slices.DeleteFunc(status.Nodes, func(node *ir.Node) bool { return node.Step.Name == "child" }))
	require.NoError(t, err)
	for _, value := range []string{password, token} {
		assert.NotContains(t, logs.String(), value)
		assert.NotContains(t, string(stored), value)
	}
}

// A secret can hold text that looks like a reference. DAG-level and step
// fields get it unchanged, so a login succeeds and its text stays masked.
func TestSecretHoldsDollarSign(t *testing.T) {
	const password = "pa$SUFFIX"
	server := harness.StartSSHServer(t, harness.SSHServerOptions{User: "deploy", Password: password})
	var authorization atomic.Value
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		authorization.Store(r.Header.Get("Authorization"))
	}))
	t.Cleanup(collector.Close)
	th := test.SetupCommand(t)
	th.CreateDAGFile(t, "dollar_secret.yaml", `
env:
  - SUFFIX: expanded
secrets:
  - name: PASSWORD
    provider: file
    key: '`+th.TempFile(t, "dollar-secret.txt", []byte(password))+`'
ssh:
  user: deploy
  host: 127.0.0.1
  port: "`+server.Port+`"
  password: ${PASSWORD}
  strict_host_key: false
otel:
  enabled: true
  endpoint: `+collector.URL+`/v1/traces
  headers:
    Authorization: Bearer ${PASSWORD}
steps:
  - action: log.write
    with:
      message: password ${PASSWORD}
  - action: ssh.run
    with:
      command: "true"
`)
	err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", "dollar_secret"}})
	assert.NoError(t, err)
	assert.Len(t, server.Commands(), 1)
	assert.Equal(t, "Bearer "+password, authorization.Load())

	logs := readLogs(t, th.Config.Paths.LogDir)
	assert.Contains(t, logs, "password *******")
	assert.NotContains(t, logs, "paexpanded")
}

// The DAG's env copies a secret unchanged, whether a profile gives the secret
// to every run or the load reads the process variable of an env secret.
func TestCopiedSecretHoldsDollarSign(t *testing.T) {
	const password = "pa$SUFFIX"
	t.Setenv("HOST_PASSWORD", password)
	t.Setenv("OTHER_PASSWORD", "other")
	resolver := defaultProfile{
		Variables: map[string]string{"SUFFIX": "expanded"},
		Secrets:   map[string]string{"PASSWORD": password},
		Entries: []profile.ResolvedEntry{
			{Key: "SUFFIX", Kind: profile.EntryKindVariable},
			{Key: "PASSWORD", Kind: profile.EntryKindSecret},
		},
	}
	tests := map[string]struct {
		copied  string
		secrets string
	}{
		"DefaultProfile": {copied: "PASSWORD", secrets: `[]`},
		// The DAG env resolves before the DAG's secrets, so it copies the default.
		"HiddenDefaultProfile": {copied: "PASSWORD", secrets: `[{name: PASSWORD, provider: env, key: OTHER_PASSWORD}]`},
		"ProcessVariable":      {copied: "HOST_PASSWORD", secrets: `[{name: HOST_PASSWORD, provider: env, key: HOST_PASSWORD}]`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			th := test.Setup(t)
			dag := th.DAG(t, `
env:
  - SUFFIX: expanded
  - COPY: ${`+tt.copied+`}
  - NESTED: again ${COPY}
secrets: `+tt.secrets+`
steps:
  - action: log.write
    with:
      message: copy ${COPY} ${NESTED}
`)
			dag.Agent(test.WithAgentOptions(agent.Options{ProfileResolver: resolver})).RunSuccess(t)

			logs := readLogs(t, th.Config.Paths.LogDir)
			require.Contains(t, logs, "copy ******* again *******")
			require.NotContains(t, logs, "paexpanded")
		})
	}
}

// The status of a run holds a secret that a step passes to a child only masked.
// A retry gives the child the real value, and finds the child again by its ID.
func TestSecretMaskedInChildParams(t *testing.T) {
	const value = "s3cret-value"
	for name, tc := range map[string]struct {
		step     string
		children int
		newRuns  bool // A repeated call starts a new child run each time.
	}{
		"Call":     {children: 1},
		"Parallel": {step: "parallel: {items: ['${DB_PW}', plain], max_concurrent: 1}", children: 2},
		"Repeat":   {step: "repeat_policy: {repeat: while, exit_code: [1], limit: 2, interval_sec: 0}", children: 2, newRuns: true},
	} {
		t.Run(name, func(t *testing.T) {
			th := test.SetupCommand(t)
			t.Setenv("DB_PW", value)
			seen := filepath.Join(t.TempDir(), "seen")
			child := test.ForOS(
				fmt.Sprintf("echo \"$PW\" >> %s\nexit 1", test.PosixQuote(test.ShellPath(seen))),
				fmt.Sprintf("Add-Content -Path %s -Value $env:PW\nexit 1", test.PowerShellQuote(seen)),
			)
			th.CreateDAGFile(t, "pass_secret.yaml", fmt.Sprintf(`secrets: [{name: DB_PW, provider: env, key: DB_PW}]
steps:
  - name: call
    action: dag.run
    with: {dag: child, params: {PW: "${DB_PW}"}}
    %s
---
name: child
params: [{name: PW, default: ""}]
steps:
  - name: show
    run: |
%s
    with:
      shell: %s
`, tc.step, indentTestScript(child, 6), test.ForOS("sh", "powershell")))

			dagRunID := uuid.Must(uuid.NewV7()).String()
			childIDs := func() []string {
				attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef("pass_secret", dagRunID))
				require.NoError(t, err)
				status, err := attempt.ReadStatus(th.Context)
				require.NoError(t, err)
				stored, err := json.Marshal(status)
				require.NoError(t, err)
				require.NotContains(t, string(stored), value)

				runs := slices.Concat(status.Nodes[0].SubRunsRepeated, status.Nodes[0].SubRuns)
				ids := make([]string, len(runs))
				for i, run := range runs {
					require.Contains(t, run.Params, "*******")
					ids[i] = run.DAGRunID
				}
				return ids
			}

			require.Error(t, th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id", dagRunID, "pass_secret"}}))
			started := childIDs()
			require.Len(t, started, tc.children)
			require.Error(t, th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{Args: []string{"retry", "--run-id", dagRunID, "pass_secret"}}))
			if retried := childIDs(); !tc.newRuns {
				require.Equal(t, started, retried)
			}

			data, err := os.ReadFile(seen)
			require.NoError(t, err)
			require.Equal(t, slices.Repeat([]string{value}, 2*tc.children), strings.Fields(string(data)))
		})
	}
}

// defaultProfile gives every run its values.
type defaultProfile profile.Resolved

func (p defaultProfile) ResolveRuntime(context.Context, profile.RuntimeRequest) (*profile.RuntimeResolved, error) {
	return &profile.RuntimeResolved{Defaults: (*profile.Resolved)(&p)}, nil
}

// readLogs returns the text of every log file of the runs.
func readLogs(t *testing.T, logDir string) string {
	t.Helper()
	var logs strings.Builder
	require.NoError(t, filepath.WalkDir(logDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		logs.Write(data)
		return err
	}))
	return logs.String()
}
