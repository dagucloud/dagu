// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package runtime_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
)

// In a child run that an untrusted step started, a step file cannot pass a
// symbolic link in the work directory of the parent run, nor, when the child
// run has an untrusted step of its own, in its own work directory outside
// that of the parent (Spec 103).
func TestOpenStepFileInChildRun(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "worker.txt")
	require.NoError(t, os.WriteFile(target, []byte("worker"), 0o600))
	parentDir, childDir := t.TempDir(), t.TempDir()
	for _, dir := range []string{parentDir, childDir} {
		require.NoError(t, os.Symlink(target, filepath.Join(dir, "result.txt")))
	}

	parent := runtime.NewContext(context.Background(), &ir.DAG{Name: "agent"}, "run-1", "")
	step, err := untrusted.Begin(parent, untrusted.Request{StepName: "ask", Config: config.SandboxConfig{Mode: config.SandboxModeOff}, Log: io.Discard})
	require.NoError(t, err)
	childOf := func(dag *ir.DAG) context.Context {
		ctx := untrusted.ForChildRun(untrusted.WithStep(parent, step), parentDir)
		return runtime.NewContext(ctx, dag, "child-1", "", runtime.WithWorkDir(childDir))
	}
	trusted := childOf(&ir.DAG{Name: "tool", Steps: []ir.Step{{Name: "a"}}})
	withAgent := childOf(&ir.DAG{Name: "tool", Steps: []ir.Step{{Name: "a", AgentRun: &ir.AgentRun{Provider: "claude"}}}})

	for _, tc := range []struct {
		name string
		ctx  context.Context
		dir  string
	}{
		{"parent work dir", trusted, parentDir},
		{"own work dir", withAgent, childDir},
		{"parent work dir beside its own", withAgent, parentDir},
	} {
		_, err := runtime.OpenStepFile(tc.ctx, filepath.Join(tc.dir, "result.txt"), os.O_WRONLY|os.O_APPEND, 0o600)
		require.ErrorContains(t, err, "symbolic link", tc.name)
		file, err := runtime.OpenStepFile(tc.ctx, filepath.Join(tc.dir, "plain.txt"), os.O_CREATE|os.O_WRONLY, 0o600)
		require.NoError(t, err, tc.name)
		assert.NoError(t, file.Close())
	}
}
