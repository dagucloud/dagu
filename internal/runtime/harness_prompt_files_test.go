// Copyright The Dagu Authors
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
	got, err := loadHarnessPromptFiles(ctx, []string{"task.md"}, nil)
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
	_, err := loadHarnessPromptFiles(ctx, []string{"one.md", "two.md"}, nil)
	require.ErrorContains(t, err, "combined prompt exceeds")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "two.md"), []byte(part[:len(part)-2]), 0o600))
	got, err := loadHarnessPromptFiles(ctx, []string{"one.md", "two.md"}, nil)
	require.NoError(t, err)
	require.Len(t, got, int(maxHarnessPromptBytes))
	_, err = readHarnessPromptFile(dir, filepath.Join(dir, "one.md"), 1, nil)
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
	require.ErrorContains(t, validateHarnessPromptDependencies(ctx, env, field, "${build.stdout}"), "unavailable on reuse")
	require.ErrorContains(t, validateHarnessPromptDependencies(ctx, env, field, "${build.exitCode}"), "unavailable on reuse")
	require.NoError(t, validateHarnessPromptDependencies(ctx, env, field, "${steps.build.outputs.artifact}"))
	dag.Type = "graph"
	require.NoError(t, validateHarnessPromptDependencies(ctx, env, field, "${build.stdout}"))
}

func TestHarnessPromptFilesLocalWithSeparateDependencyWorkspace(t *testing.T) {
	t.Parallel()
	sourceDir := t.TempDir()
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "task.md"), []byte("authored prompt"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "task.md"), []byte("unrelated workspace prompt"), 0o600))
	ctx := NewContextForTest(context.Background(), &ir.DAG{
		Name: "test-dag", SourceFile: filepath.Join(sourceDir, "workflow.yaml"),
	}, "run-1", "test.log")
	env := NewEnv(ctx, ir.Step{Name: "review"})
	env.WorkerID = "local"
	env.RunWorkDir = root
	ctx = WithEnv(ctx, env)
	ctx = executor.WithWorkspaceSeed(ctx, executor.WorkspaceSeed{
		Descriptor: workspacebundle.Descriptor{DAGPath: ".dagu-workflow.yaml"},
	})
	got, err := loadHarnessPromptFiles(ctx, []string{"task.md"}, nil)
	require.NoError(t, err)
	require.Equal(t, "authored prompt", got)
}

func TestHarnessPromptFilesLegacyJSONReference(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	step := ir.Step{
		Name: "review", ID: "review",
		HarnessPromptFiles: []string{"task.md"},
		ExecutorConfig:     ir.ExecutorConfig{Type: "harness"},
	}
	dag := &ir.DAG{
		Name: "test-dag", SourceFile: filepath.Join(dir, "workflow.yaml"),
		Steps: []ir.Step{
			{Name: "build", ID: "build"},
			{Name: "each", ID: "each", Foreach: &ir.ForeachConfig{
				Steps: []ir.Step{{Name: "record", ID: "record"}},
			}},
			step,
		},
	}
	ctx := NewContextForTest(context.Background(), dag, "run-1", "test.log")
	plan, err := NewPlan(dag.Steps...)
	require.NoError(t, err)
	env := NewPlanEnvForNode(ctx, plan.GetNodeByName("review"), plan)
	env.Scope = env.Scope.WithEntries(map[string]string{
		"build":  `{"stdout":"from environment"}`,
		"record": `{"stdout":"from JSON"}`,
	}, cmnvalue.EnvSourceStepEnv)
	prompt := "${build.stdout} / ${record.stdout}"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "task.md"), []byte(prompt), 0o600))
	got, err := resolveStepCommandArgs(WithEnv(ctx, env), step)
	require.NoError(t, err)
	require.Equal(t, "from environment / from JSON", got.Commands[0].CmdWithArgs)

	// A producer that is actually upstream takes precedence over JSON.
	env.StepMap["build"] = cmnvalue.StepInfo{Stdout: "from step"}
	got, err = resolveStepCommandArgs(WithEnv(ctx, env), step)
	require.NoError(t, err)
	require.Equal(t, "from step / from JSON", got.Commands[0].CmdWithArgs)

	// An invalid JSON value cannot supply the missing step reference.
	delete(env.StepMap, "build")
	env.Scope = env.Scope.WithEntries(map[string]string{"build": "not JSON"}, cmnvalue.EnvSourceStepEnv)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "task.md"), []byte("${build.stdout}"), 0o600))
	_, err = resolveStepCommandArgs(WithEnv(ctx, env), step)
	require.ErrorContains(t, err, "declare depends")
}

func TestHarnessPromptFilesForeachProducerScope(t *testing.T) {
	t.Parallel()
	producer := ir.Step{Name: "record", ID: "record"}
	consumer := ir.Step{
		Name: "review", ID: "review",
		HarnessPromptFiles: []string{"task.md"},
		ExecutorConfig:     ir.ExecutorConfig{Type: "harness"},
	}
	dir := t.TempDir()
	dag := &ir.DAG{
		Name: "test-dag", SourceFile: filepath.Join(dir, "workflow.yaml"),
		Steps: []ir.Step{{Name: "each", ID: "each", Foreach: &ir.ForeachConfig{
			Steps: []ir.Step{producer, consumer},
		}}},
	}
	ctx := NewContextForTest(context.Background(), dag, "run-1", "test.log")
	plan, err := NewPlan(producer, consumer)
	require.NoError(t, err)
	env := NewPlanEnvForNode(ctx, plan.GetNodeByName("review"), plan)
	field := cmnvalue.Field{}
	require.ErrorContains(t, validateHarnessPromptDependencies(ctx, env, field, "${record.stdout}"), "declare depends")
	env.StepMap["record"] = cmnvalue.StepInfo{Stdout: "upstream"}
	require.NoError(t, validateHarnessPromptDependencies(ctx, env, field, "${record.stdout}"))
}

func TestHarnessPromptFilesHandlerForeachProducerScope(t *testing.T) {
	t.Parallel()
	producer := ir.Step{
		Name: "build", ID: "build",
		Outputs: []ir.StepOutputDeclaration{{Name: "artifact", Path: "artifact.txt"}},
	}
	consumer := ir.Step{
		Name: "review", ID: "review",
		HarnessPromptFiles: []string{"task.md"},
		ExecutorConfig:     ir.ExecutorConfig{Type: "harness"},
	}
	handler := ir.Step{
		Name:    "success",
		Foreach: &ir.ForeachConfig{Steps: []ir.Step{consumer}},
	}
	for _, dagType := range []string{ir.TypeBuild, "graph"} {
		t.Run(dagType, func(t *testing.T) {
			t.Parallel()
			dag := &ir.DAG{
				Name: "test-dag", Type: dagType,
				Steps: []ir.Step{producer},
			}
			ctx := NewContextForTest(context.Background(), dag, "run-1", "test.log")
			top, err := NewPlan(producer)
			require.NoError(t, err)
			env, err := NewPlanEnvWithError(ctx, handler, top)
			require.NoError(t, err)
			disableDeclaredStepOutputs(&env)
			require.Contains(t, env.promptProducerSteps, "build")
			env.ForeachItem = "success[0]"
			ctx = WithEnv(ctx, env)
			body, err := NewPlan(consumer)
			require.NoError(t, err)
			child := NewPlanEnvForNode(ctx, body.GetNodeByName("review"), body)
			require.Contains(t, child.promptProducerSteps, "build")
			field := cmnvalue.Field{}
			err = validateHarnessPromptDependencies(ctx, child, field, "${build.exitCode}")
			if dagType == ir.TypeBuild {
				require.ErrorContains(t, err, "unavailable on reuse")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestHarnessPromptDependencyReferenceScan(t *testing.T) {
	t.Parallel()
	field := cmnvalue.Field{}
	refs := field.StepDependencyReferences(`\${escaped.stdout} ${steps.build.outputs.artifact} ${build.stdout} ${build.exitCode} ${other.value}`)
	require.Equal(t, []cmnvalue.StepDependencyReference{
		{StepName: "build"},
		{StepName: "build", RuntimePath: ".stdout"},
		{StepName: "build", RuntimePath: ".exitCode"},
	}, refs)
}

func TestHarnessPromptFilesNestedForeachProducerIdentity(t *testing.T) {
	t.Parallel()
	outer := ir.Step{
		Name: "outer build", ID: "build",
		Outputs: []ir.StepOutputDeclaration{{Name: "artifact", Path: "artifact.txt"}},
	}
	inner := ir.Step{Name: "inner build", ID: "build"}
	consumer := ir.Step{
		Name: "review", ID: "review",
		HarnessPromptFiles: []string{"task.md"},
		ExecutorConfig:     ir.ExecutorConfig{Type: "harness"},
	}
	dag := &ir.DAG{
		Name: "test-dag", Type: ir.TypeBuild,
		Steps: []ir.Step{outer},
	}
	ctx := NewContextForTest(context.Background(), dag, "run-1", "test.log")
	parent := NewEnv(ctx, ir.Step{Name: "nested foreach"})
	parent.ForeachItem = "outer[0]/inner[0]"
	parent.StepMap = map[string]cmnvalue.StepInfo{"build": {Stdout: "outer"}}
	parent.promptProducerSteps = map[string]ir.Step{"build": outer}
	ctx = WithEnv(ctx, parent)

	plan, err := NewPlan(inner, consumer)
	require.NoError(t, err)
	env := NewPlanEnvForNode(ctx, plan.GetNodeByName("review"), plan)
	require.Equal(t, "outer", env.StepMap["build"].Stdout)
	require.Equal(t, outer.Name, env.promptProducerSteps["build"].Name)
	field := cmnvalue.Field{}
	require.ErrorContains(t, validateHarnessPromptDependencies(ctx, env, field, "${build.exitCode}"), "unavailable on reuse")

	// An actual local predecessor replaces both the inherited value and
	// its declaration, so the non-reusable inner step may be referenced.
	consumer.Depends = []string{inner.Name}
	plan, err = NewPlan(inner, consumer)
	require.NoError(t, err)
	env = NewPlanEnvForNode(ctx, plan.GetNodeByName("review"), plan)
	require.Equal(t, inner.Name, env.promptProducerSteps["build"].Name)
	require.NoError(t, validateHarnessPromptDependencies(ctx, env, field, "${build.exitCode}"))
}
