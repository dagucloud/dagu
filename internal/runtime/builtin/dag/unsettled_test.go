// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dag_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A step whose child run failed unsettled fails unsettled itself: running
// the step again would run the child, and its unconfirmed action, again.
func TestUnsettledChildFailsStepUnsettled(t *testing.T) {
	child := &ir.DAG{
		Name:     "child",
		YamlData: []byte("name: child\nsteps:\n  - name: act\n    run: echo child\n"),
		Steps:    []ir.Step{{Name: "act"}},
	}
	parent := &ir.DAG{Name: "root", LocalDAGs: map[string]*ir.DAG{child.Name: child}}
	failed := executor.RunParams{RunID: "child-failed", DAGName: child.Name}

	steps := map[string]struct {
		step ir.Step
		set  func(executor.Executor)
	}{
		"call": {
			step: ir.Step{
				Name:           "call-child",
				ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeDAG},
				SubDAG:         &ir.SubDAG{Name: child.Name},
			},
			set: func(impl executor.Executor) { impl.(executor.DAGExecutor).SetParams(failed) },
		},
		"parallel": {
			step: ir.Step{
				Name:           "parallel-child",
				ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel},
				SubDAG:         &ir.SubDAG{Name: child.Name},
				Parallel:       &ir.ParallelConfig{MaxConcurrent: 2},
			},
			set: func(impl executor.Executor) {
				impl.(executor.ParallelExecutor).SetParamsList([]executor.RunParams{
					{RunID: "child-succeeded", DAGName: child.Name, Params: "ITEM=one"},
					failed,
				})
			},
		},
	}
	for name, tc := range steps {
		for _, unsettled := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/unsettled=%t", name, unsettled), func(t *testing.T) {
				runner := &retryRecorder{
					failed:    map[string]bool{failed.RunID: true},
					unsettled: map[string]bool{failed.RunID: unsettled},
				}
				ctx := runtime.NewContext(
					executor.WithSubWorkflowRunner(context.Background(), runner),
					parent, "root-run", "",
					runtime.WithRootDAGRun(ir.NewDAGRunRef(parent.Name, "root-run")),
				)
				impl, err := executor.NewExecutor(ctx, tc.step)
				require.NoError(t, err)
				tc.set(impl)

				// The step fails with the error of its run, or else with
				// the error of its status.
				err = impl.Run(ctx)
				if err == nil {
					_, err = impl.(executor.NodeStatusDeterminer).DetermineNodeStatus()
				}
				require.Error(t, err)
				assert.Equal(t, unsettled, executor.IsUnsettled(err))
			})
		}
	}
}
