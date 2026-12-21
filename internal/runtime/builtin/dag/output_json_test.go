// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The status of a called child run keeps &, < and > in the step's output.
func TestCallOutputKeepsHTMLCharacters(t *testing.T) {
	child := &ir.DAG{
		Name:     "child",
		YamlData: []byte("name: child\nsteps:\n  - name: act\n    run: echo child\n"),
		Steps:    []ir.Step{{Name: "act"}},
	}
	parent := &ir.DAG{Name: "root", LocalDAGs: map[string]*ir.DAG{child.Name: child}}
	ctx := runtime.NewContext(
		executor.WithSubWorkflowRunner(context.Background(), &retryRecorder{}),
		parent, "root-run", "",
		runtime.WithRootDAGRun(ir.NewDAGRunRef(parent.Name, "root-run")),
	)
	impl, err := executor.NewExecutor(ctx, ir.Step{
		Name:           "call-child",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeDAG},
		SubDAG:         &ir.SubDAG{Name: child.Name},
	})
	require.NoError(t, err)
	impl.(executor.DAGExecutor).SetParams(executor.RunParams{
		RunID: "child-run", DAGName: child.Name, Params: "q=a&b <x>",
	})
	var out bytes.Buffer
	impl.SetStdout(&out)
	require.NoError(t, impl.Run(ctx))

	assert.Contains(t, out.String(), `"params": "q=a&b <x>"`)
}
