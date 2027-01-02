// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The step log tells what the agent says and runs while its CLI still runs. It
// hides a secret also where a line is cut or indented, and one that another
// step fetches while the CLI runs. Stdout holds the reply alone, in the form
// that the CLI writes without its events.
func TestLiveView(t *testing.T) {
	t.Parallel()
	const secret, late = "hunter2-hunter2-hunter2", "late-value-late-value"
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	filler := strings.Repeat("x", maxActivityRunes-10)
	agent := writeHarnessTestBinary(t, "claude", `#!/bin/sh
say() { printf '%s\n' "$1"; }
cat > /dev/null
say '{"type":"system","subtype":"init","session_id":"s"}'
say '{"type":"assistant","message":{"content":[{"type":"text","text":"I run\nthe tests."}]},"session_id":"s"}'
say '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"npm test &&\n  echo `+filler[20:]+secret+`"}}]},"session_id":"s"}'
while [ ! -e '`+seen+`' ]; do sleep 0.05; done
say '{"type":"user","message":{"content":[{"type":"tool_result","content":"`+filler+late+`","is_error":true,"tool_use_id":"t1"}]},"session_id":"s"}'
say '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"a.go"}}]},"parent_tool_use_id":"t0","session_id":"s"}'
say '{"type":"assistant","message":{"content":[{"type":"text","text":"It holds alpha-key\nbeta-key."}]},"parent_tool_use_id":"t0","session_id":"s"}'
say '{"type":"assistant","message":{"content":[{"type":"text","text":"All done."}]},"session_id":"s"}'
say '{"type":"result","subtype":"success","result":"All done.","session_id":"s"}'
`)
	step := ir.Step{Name: "agent", ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude"}}}
	ctx := newHarnessTestContext(t, nil, step, "PATH="+filepath.Dir(agent)+":/usr/bin:/bin")
	env := runtime.GetEnv(ctx)
	env.Scope = env.Scope.WithEntries(map[string]string{"TOKEN": secret, "KEY": "alpha-key\nbeta-key"}, cmnvalue.EnvSourceSecret)
	runSecrets, fetch := newLateSecret(t, late)
	env.RunSecrets = runSecrets
	ctx = runtime.WithEnv(ctx, env)

	cfg, err := resolveProvider(map[string]any{"provider": "claude"}, nil)
	require.NoError(t, err)
	var stdout, stepLog lockedBuilder
	exec := &harnessExecutor{step: step, stdout: &stdout, stderr: &stepLog, configs: []providerConfig{cfg}, prompt: "Test.", workDir: dir}
	ran := make(chan error, 1)
	go func() { ran <- exec.Run(ctx) }()

	for timeout := time.After(30 * time.Second); !strings.Contains(stepLog.String(), "[Bash]"); {
		select {
		case err := <-ran:
			require.FailNow(t, "the agent ended before it ran a command", "error: %v\nstep log: %s", err, stepLog.String())
		case <-timeout:
			require.FailNow(t, "the agent ran no command", "step log: %s", stepLog.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
	assert.Empty(t, stdout.String())
	fetch()
	require.NoError(t, os.WriteFile(seen, nil, 0o600))
	require.NoError(t, <-ran)

	assert.Equal(t, "All done.\n", stdout.String())
	lines := strings.Split(strings.TrimSuffix(stepLog.String(), "\n"), "\n")
	require.Len(t, lines, 6, stepLog.String())
	assert.Equal(t, []string{"I run", "the tests."}, lines[:2])
	assert.True(t, strings.HasPrefix(lines[2], "[Bash] npm test && echo xxx"), lines[2])
	assert.NotContains(t, lines[2], "hunter2")
	assert.Equal(t, []string{"[Bash] failed: " + filler + masking.DefaultMaskString, "  [Read] a.go", "  It holds *******."}, lines[3:])
}
