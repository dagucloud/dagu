// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A variable that the CLI needs fails the step before the CLI starts when it
// holds the value of a secret of the run. The error names the variable, never
// the value (Spec 103).
func TestAgentRunNeededVariableSecret(t *testing.T) {
	t.Parallel()
	run := newAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review."}, nil,
		runtime.WithEnvVars("TMPDIR=/tmp/s3cr3t-value"), runtime.WithSecrets([]string{"TOKEN=s3cr3t-value"}))
	require.EqualError(t, run.exec.Run(run.ctx), `agent step "review": the variable TMPDIR that the process needs holds the value of a secret of the run; the process does not start`)
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
}

// An ACP agent of agent.run fails before it starts when one of its prefix
// arguments holds the value of a secret of the run (Spec 103).
func TestAgentRunACPArgumentSecret(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	require.NoError(t, err)
	dag := &ir.DAG{Name: "release", WorkingDir: t.TempDir(), Harnesses: ir.HarnessDefinitions{"agent": {
		Protocol: ir.HarnessProtocolACP, Binary: binary,
		PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", "echo", "s3cr3t-value"},
	}}}
	step := agentRunStepOf("agent", ir.AgentRun{Prompt: "hello"})
	ctx := runtime.NewContext(t.Context(), dag, "run-1", "", runtime.WithSecrets([]string{"TOKEN=s3cr3t-value"}))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var stdout strings.Builder
	exec.SetStdout(&stdout)
	require.ErrorContains(t, exec.Run(ctx), `agent step "review": an argument of the process holds the value of a secret of the run; the process does not start`)
	assert.Empty(t, stdout.String(), "the agent did not start")
}

// An ACP agent of agent.run applies session_config before the prompt and
// fails the attempt for an option that it does not offer.
func TestAgentRunACPSessionConfig(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	require.NoError(t, err)
	for _, tc := range []struct{ value, want, wantError string }{
		{value: "big", want: "reply:model=big;"},
		{value: "huge", wantError: `"model" does not offer value "huge"`},
	} {
		dag := &ir.DAG{Name: "release", WorkingDir: t.TempDir(), Harnesses: ir.HarnessDefinitions{"agent": {
			Protocol: ir.HarnessProtocolACP, Binary: binary,
			PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", "config"},
		}}}
		step := agentRunStepOf("agent", ir.AgentRun{Prompt: "hello"})
		step.ExecutorConfig.Config["session_config"] = []any{map[string]any{"model": tc.value}}
		ctx := runtime.NewContext(t.Context(), dag, "run-1", "")
		ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
		exec, err := newHarness(ctx, step)
		require.NoError(t, err)
		var stdout strings.Builder
		exec.SetStdout(&stdout)
		err = exec.Run(ctx)
		if tc.wantError != "" {
			require.ErrorContains(t, err, tc.wantError)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, tc.want, strings.TrimSpace(stdout.String()))
	}
}

// filterEnv drops the variables of Dagu, but DAGU_OUTPUT_FILE, and never
// returns nil.
func TestFilterEnv(t *testing.T) {
	t.Parallel()

	got := filterEnv([]string{"PATH=/bin", "DAGU_HOME=/root/.dagu", "dagu_lower=x", "DAGU_OUTPUT_FILE=/out", "DAG_RUN_ID=1", "DAGUX=kept"})
	assert.Equal(t, []string{"PATH=/bin", "DAGU_OUTPUT_FILE=/out", "DAG_RUN_ID=1", "DAGUX=kept"}, got)
	assert.NotNil(t, filterEnv(nil))
}

// newTempDir makes an empty private folder in the system temp folder, which
// the remove func removes with all it holds.
func TestNewTempDir(t *testing.T) {
	t.Parallel()

	dir, remove, err := newTempDir("dagu-test-")
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
	if goruntime.GOOS != "windows" {
		info, err := os.Stat(dir)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{}"), 0o600))
	// A process of the step can leave a folder that its owner cannot write.
	locked := filepath.Join(dir, "locked")
	require.NoError(t, os.Mkdir(locked, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(locked, "history.jsonl"), []byte("{}"), 0o600))
	require.NoError(t, os.Chmod(locked, 0o500))
	require.NoError(t, remove())
	assert.NoDirExists(t, dir)
}
