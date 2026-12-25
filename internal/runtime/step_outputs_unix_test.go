// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// A program of a sandbox can put a symbolic link in place of the output file
// in the folder that Dagu shared with it, which must not lead the host to
// read another of its files.
func TestSandboxedStepOutputRefusesSymbolicLink(t *testing.T) {
	hostFile := filepath.Join(t.TempDir(), "host")
	require.NoError(t, os.WriteFile(hostFile, []byte("image_tag=leaked\n"), 0o600))
	var outputDir, link string
	executorType := registerOutputExecutor(t, registry.ExecutorCapabilities{Sandbox: true}, func(ctx context.Context, _ *declaredOutputExecutor) error {
		outputPath := outputFilePathFromContext(t, ctx)
		dir, err := filepath.EvalSymlinks(filepath.Dir(outputPath))
		if err != nil {
			return err
		}
		outputDir, link = dir, filepath.Join(dir, filepath.Base(outputPath))
		shareFolder(ctx, t, outputDir)
		if err := os.Remove(link); err != nil {
			return err
		}
		return os.Symlink(hostFile, link)
	})
	node := newSandboxedOutputNode(t, executorType)
	ctx := runtime.NewContext(withSandboxHost(t), &ir.DAG{}, "run-1", "dag.log")

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.NotEmpty(t, link)
	require.ErrorContains(t, err, link+" is a symbolic link in "+outputDir)
	require.Nil(t, node.State().StepOutputsValue)
}

// The same holds for the file of an output with `from: file`, which the
// command can link to another file of the host.
func TestSandboxedStructuredOutputRefusesSymbolicLink(t *testing.T) {
	ctx := withSandboxHost(t)
	workDir := linkFreeTempDir(t)
	shareFolder(ctx, t, workDir)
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
	ctx = runtime.NewContext(ctx, &ir.DAG{}, "run-1", "dag.log", runtime.WithWorkDir(workDir))

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.ErrorContains(t, err, filepath.Join(workDir, "result.txt")+" is a symbolic link in "+workDir)
	require.Nil(t, node.State().OutputsValue)
}

// withSandboxHost returns a context whose configuration has a data
// directory of its own, which holds the list of the folders that Dagu shared
// with a sandbox.
func withSandboxHost(t *testing.T) context.Context {
	t.Helper()
	return config.WithConfig(context.Background(), &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
}

// shareFolder shares the folder at path as Dagu does with a sandbox.
func shareFolder(ctx context.Context, t *testing.T, path string) {
	t.Helper()
	file, err := runtime.SandboxFolders(ctx).Share(path)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

// linkFreeTempDir returns a new folder with no symbolic link in its path, as
// /tmp is one on macOS.
func linkFreeTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}
