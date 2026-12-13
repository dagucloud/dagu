// Copyright (C) 2026 Yota Hamada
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
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// A range of restricted users that the process cannot use stops only the
// commands that run steps in this process (Spec 103): config, validate, dry
// and status still run, while start, a start of selected steps, exec, retry
// and test fail with the range error and admit no run. Without a
// coordinator, the command knows when it starts that it runs its run here;
// with one, it knows once the run is placed.
func TestSandboxCheckedAtExecution(t *testing.T) {
	t.Parallel()

	block, rangeErr := ownUIDSandbox(t)
	for name, opts := range coordinatorModes() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			th := test.SetupCommand(t, opts...)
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
		})
	}
}

// A process that runs its run itself checks the sandbox before its first
// side effect: before the load of a DAG evaluates a parameter that runs a
// command, and before a retry of a queued catchup run writes its log path
// to the status of the run.
func TestSandboxCheckedBeforeSideEffects(t *testing.T) {
	t.Parallel()

	block, rangeErr := ownUIDSandbox(t)
	for name, opts := range coordinatorModes() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			th := test.SetupCommand(t, opts...)
			marker := filepath.Join(t.TempDir(), "evaluated")
			// Written without a load, which would evaluate the parameter.
			evalDAG := th.CreateDAGFile(t, "eval.yaml", fmt.Sprintf("params:\n  - name: stamp\n    eval: $(touch %s)\nsteps:\n  - run: echo hi\n", test.PosixQuote(marker)))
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

			err = th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", evalDAG}})
			require.ErrorContains(t, err, rangeErr)
			assert.NoFileExists(t, marker, "the parameter was not evaluated")

			err = th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{Args: []string{"retry", "--run-id=catchup-run", catchup.Location}})
			require.ErrorContains(t, err, rangeErr)
			status, err := attempt.ReadStatus(th.Context)
			require.NoError(t, err)
			assert.Empty(t, status.Log, "the status was not changed")
		})
	}
}

// Without sandbox.mode, an untrusted step fails with sandbox_required, and
// the message names the configuration file that the command read.
func TestSandboxRequiredNamesConfigFile(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dag := th.DAG(t, "steps:\n  - id: verify\n    run: echo hi\n    untrusted: true\n")
	err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})
	require.ErrorContains(t, err, `untrusted step "verify": sandbox_required: this step needs a sandbox. `+
		`To run it as the Dagu user, set "sandbox: {mode: off}" in `+strconv.Quote(th.Config.Paths.ConfigFileUsed)+
		`; to isolate it as a restricted user, run Dagu in a container with mode: user instead.`)
}

// coordinatorModes returns the setups of a command test without and with a
// coordinator.
func coordinatorModes() map[string][]test.HelperOption {
	return map[string][]test.HelperOption{
		"CoordinatorOff": nil,
		"CoordinatorOn":  {test.WithCoordinatorEnabled()},
	}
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
// and exits nonzero when the check fails. Without a sandbox user it says what
// an untrusted step does. It reads only the configuration, so the home holds
// nothing new afterwards: no state is opened, migrated or changed.
func TestSandboxCheckCommand(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		config string
		want   string
	}{
		{"None", "", "Sandbox: none, an untrusted step fails with sandbox_required\n"},
		{"Off", "sandbox:\n  mode: off\n", "Sandbox: off, an untrusted step runs as the Dagu user\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			out, err := runSandboxCheck(t, tc.config)
			require.NoError(t, err)
			assert.Equal(t, tc.want, out)
		})
	}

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
		fmt.Sprintf("the range of restricted user IDs %d-%d (sandbox.uid %d) holds %d, a user ID of the process", own, own, own, own)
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
