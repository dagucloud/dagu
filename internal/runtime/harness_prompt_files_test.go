// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/stretchr/testify/require"
)

func TestResolveHarnessPromptFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "common.md"), []byte("# Common\nKeep this"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "task.md"), []byte("Review ${TARGET}\n"), 0o600))
	step := ir.Step{
		Name: "review", Dir: t.TempDir(),
		HarnessPromptFiles: []string{"common.md", "task.md"},
		ExecutorConfig:     ir.ExecutorConfig{Type: "harness"},
	}
	ctx := NewContextForTest(context.Background(), &ir.DAG{
		Name: "test-dag", SourceFile: filepath.Join(dir, "workflow.yaml"),
	}, "run-1", "test.log")
	env := NewEnv(ctx, step)
	env.Scope = env.Scope.WithEntries(map[string]string{"TARGET": "the patch"}, cmnvalue.EnvSourceStepEnv)
	env.WorkerID = "local"
	ctx = WithEnv(ctx, env)
	got, err := resolveStepCommandArgs(ctx, step)
	require.NoError(t, err)
	require.Empty(t, got.HarnessPromptFiles)
	require.Equal(t, []ir.CommandEntry{{Args: []string{}, CmdWithArgs: "# Common\nKeep this\n\nReview the patch\n"}}, got.Commands)
	require.Len(t, step.HarnessPromptFiles, 2, "the authored step must not be changed")

	step.HarnessPromptFiles = []string{"task.md"}
	got, err = resolveStepCommandArgs(ctx, step)
	require.NoError(t, err)
	require.Equal(t, "Review the patch\n", got.Commands[0].CmdWithArgs)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "empty.md"), []byte(" \n"), 0o600))
	for _, name := range []string{"missing.md", "empty.md", "../task.md"} {
		step.HarnessPromptFiles = []string{"common.md", name}
		_, err := resolveStepCommandArgs(ctx, step)
		require.ErrorContains(t, err, name)
	}
}

func TestResolveHarnessPromptFilesFromWorkspace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "workflows")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "task.md"), []byte("from worker workspace"), 0o600))
	step := ir.Step{
		Name: "review", Dir: t.TempDir(),
		HarnessPromptFiles: []string{"task.md"},
		ExecutorConfig:     ir.ExecutorConfig{Type: "harness"},
	}
	ctx := NewContextForTest(context.Background(), &ir.DAG{
		Name: "test-dag", SourceFile: filepath.Join(t.TempDir(), "workflow.yaml"),
	}, "run-1", "test.log")
	env := NewEnv(ctx, step)
	env.RunWorkDir = root
	env.WorkerID = "worker"
	ctx = WithEnv(ctx, env)
	_, err := resolveStepCommandArgs(ctx, step)
	require.ErrorContains(t, err, "requires file dependencies")

	ctx = executor.WithWorkspaceSeed(ctx, executor.WorkspaceSeed{
		Descriptor: workspacebundle.Descriptor{DAGPath: "workflows/workflow.yaml"},
	})
	got, err := resolveStepCommandArgs(ctx, step)
	require.NoError(t, err)
	require.Equal(t, "from worker workspace", got.Commands[0].CmdWithArgs)
}

func TestHarnessPromptFilesIgnoreInheritedWorkspace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "task.md"), []byte("child prompt"), 0o600))
	ctx := NewContextForTest(context.Background(), &ir.DAG{
		Name: "child", SourceFile: filepath.Join(dir, "child.yaml"),
	}, "child-run", "test.log")
	env := NewEnv(ctx, ir.Step{Name: "review"})
	env.RunWorkDir = t.TempDir()
	ctx = WithEnv(ctx, env)
	ctx = executor.WithWorkspaceSeed(ctx, executor.WorkspaceSeed{
		Descriptor: workspacebundle.Descriptor{DAGPath: "workflows/parent.yaml"},
	})
	ctx = executor.WithoutWorkspaceSeed(ctx)
	_, ok := executor.WorkspaceDAGPath(ctx)
	require.False(t, ok)
	got, err := loadHarnessPromptFiles(ctx, []string{"task.md"})
	require.NoError(t, err)
	require.Equal(t, "child prompt", got)
}

func TestHarnessPromptFilesAggregateLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	part := strings.Repeat("x", int(maxHarnessPromptBytes/2))
	for _, name := range []string{"one.md", "two.md"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(part), 0o600))
	}
	ctx := NewContextForTest(context.Background(), &ir.DAG{
		Name: "test-dag", SourceFile: filepath.Join(dir, "workflow.yaml"),
	}, "run-1", "test.log")
	ctx = WithEnv(ctx, NewEnv(ctx, ir.Step{Name: "review"}))
	_, err := loadHarnessPromptFiles(ctx, []string{"one.md", "two.md"})
	require.ErrorContains(t, err, "combined prompt exceeds")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "two.md"), []byte(part[:len(part)-2]), 0o600))
	got, err := loadHarnessPromptFiles(ctx, []string{"one.md", "two.md"})
	require.NoError(t, err)
	require.Len(t, got, int(maxHarnessPromptBytes))
	_, err = readHarnessPromptFile(dir, filepath.Join(dir, "one.md"), 1)
	require.ErrorContains(t, err, "combined prompt exceeds")
}

func TestHarnessPromptFilesRequireUpstreamProducer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	step := ir.Step{
		Name: "review", ID: "review",
		HarnessPromptFiles: []string{"task.md"},
		ExecutorConfig:     ir.ExecutorConfig{Type: "harness"},
	}
	ctx := NewContextForTest(context.Background(), &ir.DAG{
		Name: "test-dag", SourceFile: filepath.Join(dir, "workflow.yaml"),
		Steps: []ir.Step{{Name: "build", ID: "build"}, step},
	}, "run-1", "test.log")
	env := NewEnv(ctx, step)
	for _, prompt := range []string{"${steps.build.outputs.image}", "${build.stdout}"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "task.md"), []byte(prompt), 0o600))
		_, err := resolveStepCommandArgs(WithEnv(ctx, env), step)
		require.ErrorContains(t, err, "declare depends")
		upstream := env
		declared := `{"image":"image:latest"}`
		upstream.StepMap = map[string]cmnvalue.StepInfo{
			"build": {Stdout: "image:latest", DeclaredOutputs: &declared},
		}
		got, err := resolveStepCommandArgs(WithEnv(ctx, upstream), step)
		require.NoError(t, err)
		require.Len(t, got.Commands, 1)
		require.Equal(t, "image:latest", got.Commands[0].CmdWithArgs)
	}
}

func TestHarnessPromptFilesMatchInlineForProviderModes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "common.md"), []byte("Common"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "task.md"), []byte("Review ${TARGET}"), 0o600))
	for _, managed := range []bool{false, true} {
		step := ir.Step{
			Name:               "review",
			HarnessPromptFiles: []string{"common.md", "task.md"},
			ExecutorConfig: ir.ExecutorConfig{
				Type:   "harness",
				Config: map[string]any{"provider": "opencode", "managed": managed},
			},
		}
		ctx := NewContextForTest(context.Background(), &ir.DAG{
			Name: "test-dag", SourceFile: filepath.Join(dir, "workflow.yaml"),
		}, "run-1", "test.log")
		env := NewEnv(ctx, step)
		env.Scope = env.Scope.WithEntries(map[string]string{"TARGET": "the patch"}, cmnvalue.EnvSourceStepEnv)
		ctx = WithEnv(ctx, env)
		fromFiles, err := resolveStepCommandArgs(ctx, step)
		require.NoError(t, err)
		inline := step
		inline.HarnessPromptFiles = nil
		inline.Commands = []ir.CommandEntry{{CmdWithArgs: "Common\n\nReview ${TARGET}"}}
		fromInline, err := resolveStepCommandArgs(ctx, inline)
		require.NoError(t, err)
		require.Equal(t, fromInline.Commands, fromFiles.Commands)
		require.Equal(t, fromInline.ExecutorConfig, fromFiles.ExecutorConfig)
		require.Equal(t, "Common\n\nReview the patch", fromFiles.Commands[0].CmdWithArgs)
	}
}

func TestHarnessPromptFilesRejectReusableBuildRuntimeOutput(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{
		Type: ir.TypeBuild,
		Steps: []ir.Step{{
			Name: "build", ID: "build",
			Outputs: []ir.StepOutputDeclaration{{Name: "artifact", Path: "artifact.txt"}},
		}},
	}
	ctx := NewContextForTest(context.Background(), dag, "build-run", "test.log")
	env := NewEnv(ctx, ir.Step{Name: "review"})
	env.StepMap = map[string]cmnvalue.StepInfo{"build": {}}
	field := cmnvalue.Field{}
	require.ErrorContains(t, validateHarnessPromptDependencies(env, field, "${build.stdout}"), "unavailable on reuse")
	require.ErrorContains(t, validateHarnessPromptDependencies(env, field, "${build.exitCode}"), "unavailable on reuse")
	require.NoError(t, validateHarnessPromptDependencies(env, field, "${steps.build.outputs.artifact}"))
	dag.Type = "graph"
	require.NoError(t, validateHarnessPromptDependencies(env, field, "${build.stdout}"))
}
