// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// A program of a sandbox can put a symbolic link in place of the output file,
// which must not lead the host to read another of its files. Sandboxes run on
// Linux only.
func TestSandboxedStepOutputRefusesSymbolicLink(t *testing.T) {
	hostFile := filepath.Join(t.TempDir(), "host")
	require.NoError(t, os.WriteFile(hostFile, []byte("image_tag=leaked\n"), 0o600))
	var linked bool
	executorType := registerOutputExecutor(t, registry.ExecutorCapabilities{Sandbox: true}, func(ctx context.Context, _ *declaredOutputExecutor) error {
		outputPath := outputFilePathFromContext(t, ctx)
		if err := os.Remove(outputPath); err != nil {
			return err
		}
		if err := os.Symlink(hostFile, outputPath); err != nil {
			return err
		}
		linked = true
		return nil
	})
	node := newSandboxedOutputNode(t, executorType)
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.True(t, linked)
	require.ErrorContains(t, err, "is a symbolic link")
	require.Nil(t, node.State().StepOutputsValue)
}

// The same holds for the file of an output with `from: file`, which the
// command can link to another file of the host.
func TestSandboxedStructuredOutputRefusesSymbolicLink(t *testing.T) {
	workDir := t.TempDir()
	hostFile := filepath.Join(t.TempDir(), "id_ed25519")
	require.NoError(t, os.WriteFile(hostFile, []byte("host secret"), 0o600))
	executorType := registerOutputExecutor(t, registry.ExecutorCapabilities{Sandbox: true}, func(context.Context, *declaredOutputExecutor) error {
		return os.Symlink(hostFile, filepath.Join(workDir, "result.txt"))
	})
	logDir := t.TempDir()
	node := runtime.NewNode(ir.Step{
		Name:             "publish",
		ID:               "publish",
		ExecutorConfig:   ir.ExecutorConfig{Type: executorType},
		StructuredOutput: map[string]ir.StepOutputEntry{"r": {From: ir.StepOutputSourceFile, Path: "result.txt"}},
		InheritsSandbox:  true,
	}, runtime.NodeState{
		Stdout: filepath.Join(logDir, "publish.out"),
		Stderr: filepath.Join(logDir, "publish.err"),
	})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log", runtime.WithWorkDir(workDir))

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.ErrorContains(t, err, filepath.Join(workDir, "result.txt")+" is a symbolic link")
	require.Nil(t, node.State().OutputsValue)
}
