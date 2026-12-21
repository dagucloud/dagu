// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/skill"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/require"
)

func loadRawDAG(t *testing.T, yaml string) *ir.DAG {
	t.Helper()
	dag, err := spec.LoadYAML(t.Context(), []byte(yaml), spec.WithoutEval())
	require.NoError(t, err)
	return dag
}

func TestResolveChildRunParamsSnapshot(t *testing.T) {
	t.Setenv("SELECTED_FACILITY", "serverA")

	child := loadRawDAG(t, `
name: child
params:
  - name: FACILITY
    eval: "$SELECTED_FACILITY"
worker_selector:
  host: ${FACILITY}
steps:
  - name: step
    command: echo child
`)
	params, err := resolveChildRunParams(t.Context(), child, executor.RunParams{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"host": "serverA"}, params.WorkerSelector)
	require.Equal(t, `FACILITY="serverA"`, params.Params)
}

func TestResolveChildRunParamsError(t *testing.T) {
	t.Parallel()

	child := loadRawDAG(t, `
name: child
params:
  - name: FACILITY
    type: string
    required: true
worker_selector:
  host: ${FACILITY}
steps:
  - name: step
    command: echo child
`)
	_, err := resolveChildRunParams(t.Context(), child, executor.RunParams{})
	require.ErrorContains(t, err, "FACILITY")
}

// TestResolveChildRunParamsKeepsTrailingBackslash re-quotes the params that an
// agent tool call sends. A value that ends in a backslash must not end its pair
// early, or the next value could replace the pinned TARGET.
func TestResolveChildRunParamsKeepsTrailingBackslash(t *testing.T) {
	t.Parallel()

	const childYAML = `
name: child
params:
  - QUERY: ""
  - TEXT: ""
  - TARGET: staging
worker_selector:
  pool: gpu
steps:
  - name: step
    command: echo child
`
	params, err := resolveChildRunParams(t.Context(), loadRawDAG(t, childYAML), executor.RunParams{
		Params: `TARGET="prod" QUERY="x\x5c" TEXT=" TARGET=evil "`,
	})
	require.NoError(t, err)

	child, err := spec.LoadYAML(t.Context(), []byte(childYAML), spec.WithParams(params.Params))
	require.NoError(t, err)
	require.Equal(t, []string{`QUERY=x\`, "TEXT= TARGET=evil ", "TARGET=prod"}, child.Params)
}

// A local child is reloaded from a temporary file that also holds its sibling
// DAGs. A skill that only a sibling lists must not refuse the reload.
func TestResolveChildRunParamsLocalChildWithSiblingSkills(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"tone", "refund"} {
		folder := filepath.Join(dir, spec.SkillsDirName, name)
		require.NoError(t, os.MkdirAll(folder, 0o755))
		content := "---\nname: " + name + "\ndescription: d\n---\nBody.\n"
		require.NoError(t, os.WriteFile(filepath.Join(folder, skill.FileName), []byte(content), 0o600))
	}
	chatStep := func(skillName string) string {
		return `steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      base_url: http://localhost:1
      prompt: hi
      skills: [` + skillName + `]
`
	}
	file := "name: parent\nsteps:\n  - name: step\n    command: echo parent\n" +
		"---\nname: child\nworker_selector:\n  pool: gpu\n" + chatStep("tone") +
		"---\nname: sibling\n" + chatStep("refund")
	parent, err := spec.LoadYAML(t.Context(), []byte(file), spec.WithDAGsDir(dir))
	require.NoError(t, err)

	ctx := runtime.NewContext(t.Context(), parent, "run-1", "")
	child, err := executor.NewSubDAGExecutor(ctx, "child")
	require.NoError(t, err)
	t.Cleanup(func() { _ = child.Cleanup(context.Background()) })

	params, err := resolveChildRunParams(ctx, child.DAG, executor.RunParams{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"pool": "gpu"}, params.WorkerSelector)
}

// A sub-DAG with chat steps runs only on the server's host.
func TestValidateChatHost(t *testing.T) {
	t.Parallel()

	child := &ir.DAG{Name: "child", Steps: []ir.Step{{Name: "plan", Chat: true}}}
	onWorker := func(workerID string) context.Context {
		return runtime.NewContext(t.Context(), &ir.DAG{Name: "parent"}, "run-1", "", runtime.WithWorkerID(workerID))
	}

	require.NoError(t, validateChatHost(onWorker("local"), child, "child", executor.RunParams{}))
	require.NoError(t, validateChatHost(onWorker("worker-1"), &ir.DAG{Name: "plain"}, "plain", executor.RunParams{}))
	require.ErrorIs(t, validateChatHost(onWorker("worker-1"), child, "child", executor.RunParams{}), errChatStepsWithWorker)
	require.ErrorIs(t, validateChatHost(onWorker("local"), child, "child", executor.RunParams{TargetWorkerID: "tokyo-gw"}), errChatStepsWithWorker)
}
