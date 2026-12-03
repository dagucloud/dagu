// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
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
