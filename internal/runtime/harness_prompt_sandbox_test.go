// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A program of a sandbox can put a symbolic link in its working directory,
// a folder that Dagu shared with it, to have Dagu send it a file of the
// folder of the DAG that it does not see, such as the .env of the project.
// The prompt file of a sandboxed step passes through no such link. A link
// of the host in the folder of the DAG still leads to its file, as for any
// step.
func TestSandboxedPromptFileRefusesLink(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	web := filepath.Join(dir, "web")
	require.NoError(t, os.MkdirAll(filepath.Join(web, "docs"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("TOKEN=secret\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(web, "docs", "task.md"), []byte("Fix the tests.\n"), 0o600))
	require.NoError(t, os.Symlink("../.env", filepath.Join(web, "prompt.md")))
	require.NoError(t, os.Symlink("docs", filepath.Join(web, "linked")))
	require.NoError(t, os.Symlink("web/docs/task.md", filepath.Join(dir, "task.md")))
	ctx := config.WithConfig(context.Background(), &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	ctx = NewContextForTest(ctx, &ir.DAG{Name: "test-dag", SourceFile: filepath.Join(dir, "workflow.yaml")}, "run-1", "test.log")
	shared, err := SandboxFolders(ctx).Share(web)
	require.NoError(t, err)
	require.NoError(t, shared.Close())
	step := ir.Step{
		Name: "fix", Dir: web, InheritsSandbox: true,
		ExecutorConfig: ir.ExecutorConfig{Type: "harness"},
	}
	env := NewEnv(ctx, step)
	env.WorkerID = "local"
	ctx = WithEnv(ctx, env)

	for _, name := range []string{"web/prompt.md", "web/linked/task.md"} {
		step.HarnessPromptFiles = []string{name}
		_, err := resolveStepCommandArgs(ctx, step)
		require.ErrorContains(t, err, "is a symbolic link in "+web, name)
	}
	for _, name := range []string{"web/docs/task.md", "task.md"} {
		step.HarnessPromptFiles = []string{name}
		got, err := resolveStepCommandArgs(ctx, step)
		require.NoError(t, err, name)
		require.Equal(t, "Fix the tests.\n", got.Commands[0].CmdWithArgs, name)
	}
}
