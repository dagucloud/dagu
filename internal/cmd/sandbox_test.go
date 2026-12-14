// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// A range of restricted users that the process cannot use stops only the
// commands that can run steps in their process (Spec 103): config,
// validate, dry and status still run, while start, a start of selected
// steps, exec, retry and test fail with the range error and admit no run.
func TestSandboxCheckedAtExecution(t *testing.T) {
	t.Parallel()

	block, rangeErr := ownUIDSandbox(t)
	th := test.SetupCommand(t)
	dag := th.DAG(t, "steps:\n  - id: note\n    action: log.write\n    with:\n      message: hi\n")
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id=sandbox-run", dag.Location}})
	testFile := strings.TrimSuffix(dag.Location, filepath.Ext(dag.Location)) + ".test.yaml"
	require.NoError(t, os.WriteFile(testFile, []byte("cases:\n  - name: smoke\n    expect:\n      status: succeeded\n"), 0o600))
	appendConfig(t, th, block)

	for _, tc := range []struct {
		command func() *cobra.Command
		args    []string
	}{
		{cmd.Config, []string{"config"}},
		{cmd.Validate, []string{"validate", dag.Location}},
		{cmd.Dry, []string{"dry", dag.Location}},
		{cmd.Status, []string{"status", "--run-id=sandbox-run", dag.Location}},
	} {
		th.RunCommand(t, tc.command(), test.CmdTest{Args: tc.args})
	}

	for _, tc := range []struct {
		command func() *cobra.Command
		args    []string
	}{
		{cmd.Start, []string{"start", dag.Location}},
		{cmd.Start, []string{"start", "--only", "note", dag.Location}},
		{cmd.Exec, []string{"exec", "--", "echo", "hi"}},
		{cmd.Retry, []string{"retry", "--run-id=sandbox-run", dag.Location}},
		{cmd.Test, []string{"test", dag.Location}},
	} {
		err := th.RunCommandWithError(t, tc.command(), test.CmdTest{Args: tc.args})
		require.ErrorContains(t, err, rangeErr, "%v", tc.args)
	}
	dag.AssertDAGRunCount(t, 1)
}

// A command that can run steps in its process checks the sandbox at its
// entry, before its first side effect, also when a coordinator could take
// its run: start and exec before a load evaluates a parameter that runs a
// command, and retry before it writes the log path of a queued catchup run
// to the status of the run.
func TestSandboxCheckedBeforeSideEffects(t *testing.T) {
	t.Parallel()

	block, rangeErr := ownUIDSandbox(t)
	th := test.SetupCommand(t, test.WithCoordinatorEnabled())
	marker := filepath.Join(t.TempDir(), "evaluated")
	evalParam := fmt.Sprintf("params:\n  - name: stamp\n    eval: $(touch %s)\n", test.PosixQuote(marker))
	// Written without a load, which would evaluate the parameter.
	evalDAG := th.CreateDAGFile(t, "eval.yaml", evalParam+"steps:\n  - run: echo hi\n")
	base := filepath.Join(t.TempDir(), "base.yaml")
	require.NoError(t, os.WriteFile(base, []byte(evalParam), 0o600))
	catchup := th.DAG(t, "steps:\n  - run: echo hi\n")
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, catchup.DAG, time.Now(), "catchup-run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	queued := ir.NewStatusBuilder(catchup.DAG).Create("catchup-run", ir.Queued, 0, time.Time{},
		ir.WithAttemptID(attempt.ID()),
		ir.WithTriggerType(ir.TriggerTypeCatchUp),
		ir.WithQueuedAt(stringutil.FormatTime(time.Now())),
	)
	writeStatus(t, th.Context, attempt, queued)
	appendConfig(t, th, block)

	for _, tc := range []struct {
		command func() *cobra.Command
		args    []string
	}{
		{cmd.Start, []string{"start", evalDAG}},
		{cmd.Exec, []string{"exec", "--base", base, "--", "echo", "hi"}},
		{cmd.Retry, []string{"retry", "--run-id=catchup-run", catchup.Location}},
	} {
		err := th.RunCommandWithError(t, tc.command(), test.CmdTest{Args: tc.args})
		require.ErrorContains(t, err, rangeErr, "%v", tc.args)
	}
	assert.NoFileExists(t, marker, "no parameter was evaluated")
	status, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	assert.Empty(t, status.Log, "the status was not changed")
}

// On a host without a sandbox, an agent.run step with sandbox: true fails,
// and the message names the configuration file that the command read.
func TestSandboxedStepNamesConfigFile(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	addModelConnection(t, th)
	dag := th.DAG(t, "steps:\n  - id: verify\n    action: agent.run\n"+
		"    with: {provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, prompt: hi, sandbox: true}\n")
	err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})
	require.ErrorContains(t, err, `agent step "verify": with.sandbox: true needs a sandbox on this host: `+
		`set "sandbox: {mode: user}" in `+strconv.Quote(th.Config.Paths.ConfigFileUsed)+` on Linux, or set with.sandbox: false`)
}

// addModelConnection adds the connected model connection anthropic-main to
// the global workspace of th, so that an agent.run step on it passes
// admission. Its model API is never called.
func addModelConnection(t *testing.T, th test.Command) {
	t.Helper()
	store, err := file.NewServerStores(th.Config).ConnectionStore()
	require.NoError(t, err)
	endpoints := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: "http://127.0.0.1:1", Auth: connection.AuthXAPIKey},
	}
	conn, err := store.Create(th.Context, &connection.Connection{
		Workspace: secret.GlobalWorkspace, Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "custom", Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(th.Context, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: "sk-ant-test-key", Endpoints: endpoints}
		return nil
	})
	require.NoError(t, err)
}

// A restart that would start its run in this process checks the sandbox
// before it stops the running run, so a sandbox it cannot use leaves that
// run to finish.
func TestRestartChecksSandboxBeforeStop(t *testing.T) {
	t.Parallel()

	block, rangeErr := ownUIDSandbox(t)
	th := test.SetupCommand(t)
	release := newHoldFile(t)
	dag := th.DAG(t, fmt.Sprintf("steps:\n  - name: hold\n    run: %q\n", holdUntilFileExistsCommand(release)))

	done := make(chan error, 1)
	go func() {
		done <- th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})
	}()
	dag.AssertCurrentStatus(t, ir.Running)

	appendConfig(t, th, block)
	err := th.RunCommandWithError(t, cmd.Restart(), test.CmdTest{Args: []string{"restart", dag.Location}})
	require.ErrorContains(t, err, rangeErr)

	releaseHoldFile(t, release)
	require.NoError(t, <-done)
	dag.AssertLatestStatus(t, ir.Succeeded)
	dag.AssertDAGRunCount(t, 1)
}

// dagu sandbox check prints the range of restricted user IDs and the result,
// and exits nonzero when the check fails. Without a sandbox it says what an
// agent step with sandbox: true does. It reads only the configuration, so the home holds
// nothing new afterwards: no state is opened, migrated or changed.
func TestSandboxCheckCommand(t *testing.T) {
	t.Parallel()

	t.Run("None", func(t *testing.T) {
		t.Parallel()

		out, err := runSandboxCheck(t, "")
		require.NoError(t, err)
		assert.Equal(t, "Sandbox: none, an agent step with sandbox: true fails before it starts\n", out)
	})

	// A block without a mode is no host without a sandbox: the command fails.
	t.Run("BlockWithoutMode", func(t *testing.T) {
		t.Parallel()

		_, err := runSandboxCheck(t, "sandbox: {}\n")
		require.ErrorContains(t, err, `config: key "sandbox.mode" is required in the block sandbox: set it to "user", or remove the block`)
	})

	t.Run("RangeHoldsOwnID", func(t *testing.T) {
		t.Parallel()

		block, rangeErr := ownUIDSandbox(t)
		out, err := runSandboxCheck(t, block)
		require.ErrorContains(t, err, rangeErr)
		assert.Equal(t, "Sandbox: user, check failed ("+err.Error()+")\n", out)
	})
}

// runSandboxCheck runs dagu sandbox check with a config file of content in a
// new home and returns its standard output. It fails the test when the
// command leaves anything in the home besides the config file.
func runSandboxCheck(t *testing.T, content string) (string, error) {
	t.Helper()
	home := t.TempDir()
	configPath := filepath.Join(home, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("auth:\n  mode: none\n"+content), 0o600))
	command := cmd.Sandbox()
	var out bytes.Buffer
	command.SetOut(&out)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"check", "--dagu-home", home, "--config", configPath})
	err := command.ExecuteContext(t.Context())
	entries, readErr := os.ReadDir(home)
	require.NoError(t, readErr)
	require.Len(t, entries, 1, "the command left %v in the home", entries)
	return out.String(), err
}

// ownUIDSandbox returns a block sandbox whose range of restricted users holds
// the user ID of the process, and the error of its range check. It skips the
// test where that user ID cannot be a sandbox.uid.
func ownUIDSandbox(t *testing.T) (block, rangeErr string) {
	t.Helper()
	own := os.Getuid()
	if own < 1 {
		t.Skip("the test needs a process whose user ID can be a sandbox.uid")
	}
	return fmt.Sprintf("sandbox:\n  mode: user\n  uid: %d\n", own),
		fmt.Sprintf("the range of restricted user IDs %d-%d (sandbox.uid %d, sandbox.size 128) holds %d, a user ID of the process", own, own+127, own, own)
}

// appendConfig appends content to the config file that the commands of th
// read.
func appendConfig(t *testing.T, th test.Command, content string) {
	t.Helper()
	file, err := os.OpenFile(th.Config.Paths.ConfigFileUsed, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = file.WriteString(content)
	require.NoError(t, errors.Join(err, file.Close()))
}
