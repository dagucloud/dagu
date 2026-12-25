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

func newChild(t *testing.T, dag *ir.DAG) *executor.SubDAGExecutor {
	t.Helper()
	child, err := executor.NewSubDAGExecutorForDAG(t.Context(), dag)
	require.NoError(t, err)
	return child
}

func TestResolvePlacementSnapshot(t *testing.T) {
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
	params, err := newChild(t, child).ResolvePlacement(t.Context(), executor.RunParams{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"host": "serverA"}, params.WorkerSelector)
	require.Equal(t, `FACILITY="serverA"`, params.Params)
}

func TestResolvePlacementError(t *testing.T) {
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
	_, err := newChild(t, child).ResolvePlacement(t.Context(), executor.RunParams{})
	require.ErrorContains(t, err, "FACILITY")
}

// TestResolvePlacementKeepsTrailingBackslash re-quotes the params that an
// agent tool call sends. A value that ends in a backslash must not end its pair
// early, or the next value could replace the pinned TARGET.
func TestResolvePlacementKeepsTrailingBackslash(t *testing.T) {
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
	params, err := newChild(t, loadRawDAG(t, childYAML)).ResolvePlacement(t.Context(), executor.RunParams{
		Params: `TARGET="prod" QUERY="x\x5c" TEXT=" TARGET=evil "`,
	})
	require.NoError(t, err)

	child, err := spec.LoadYAML(t.Context(), []byte(childYAML), spec.WithParams(params.Params))
	require.NoError(t, err)
	require.Equal(t, []string{`QUERY=x\`, "TEXT= TARGET=evil ", "TARGET=prod"}, child.Params)
}

// A local child is reloaded from a temporary file that also holds its sibling
// DAGs. A skill that only a sibling lists must not refuse the reload.
func TestResolvePlacementLocalChildWithSiblingSkills(t *testing.T) {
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

	params, err := child.ResolvePlacement(ctx, executor.RunParams{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"pool": "gpu"}, params.WorkerSelector)
}
