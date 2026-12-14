// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"os"
	"path/filepath"
	goruntime "runtime"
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
