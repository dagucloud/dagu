// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

func TestExecCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		args        []string
		expectErr   string
		expectedOut []string
	}{
		{
			name:        "ExecBasicCommand",
			args:        []string{"exec", "--", "sh", "-c", "echo exec-basic"},
			expectedOut: []string{"Executing inline dag-run"},
		},
		{
			name:      "ExecMissingCommand",
			args:      []string{"exec"},
			expectErr: "command is required",
		},
		{
			name:      "ExecMissingBase",
			args:      []string{"exec", "--base", "missing-base.yaml", "--", "sh", "-c", "echo hi"},
			expectErr: "base DAG file",
		},
		{
			name:      "ExecMissingDotenv",
			args:      []string{"exec", "--dotenv", "missing.env", "--", "sh", "-c", "echo hi"},
			expectErr: "dotenv file",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			th := test.SetupCommand(t)
			run := cmd.Exec()

			if tc.expectErr != "" {
				err := th.RunCommandWithError(t, run, test.CmdTest{
					Name: tc.name,
					Args: tc.args,
				})
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expectErr)
				return
			}

			th.RunCommand(t, run, test.CmdTest{
				Name:        tc.name,
				Args:        tc.args,
				ExpectedOut: tc.expectedOut,
			})
		})
	}
}

// A command run is no run of a DAG file, so a base config that disables DAGs
// leaves it enabled: the command runs, and so does a retry of its run.
func TestExecUnderDisablingBaseConfig(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	base := filepath.Join(t.TempDir(), "base.yaml")
	require.NoError(t, os.WriteFile(base, []byte("disabled: true\n"), 0o600))
	th.RunCommand(t, cmd.Exec(), test.CmdTest{
		Args: []string{"exec", "--run-id=exec-under-base", "--name", "exec-under-base", "--base", base, "--", "sh", "-c", "echo hi"},
	})
	th.RunCommand(t, cmd.Retry(), test.CmdTest{
		Args: []string{"retry", "--run-id=exec-under-base", "exec-under-base"},
	})
}

// The dagu binary runs with queues turned off through its environment, so
// the test runs in parallel.
func TestExecWorkerLabelWithoutQueue(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t, test.WithBuiltExecutable())
	output, err := test.RunBuiltCLICommand(t, th.Helper, []string{"DAGU_QUEUE_ENABLED=false"},
		"exec", "--worker-label", "role=batch", "--", "sh", "-c", "echo hi")
	require.Error(t, err)
	require.Contains(t, string(output), "worker selector requires queues")
}
