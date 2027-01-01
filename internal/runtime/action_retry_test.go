// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin/action"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type actionChildRuns struct {
	result ir.RunStatus
	err    error
	calls  atomic.Int32
}

func (*actionChildRuns) ShouldRun(context.Context, executor.SubWorkflowRequest) bool { return true }
func (c *actionChildRuns) Run(_ context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	c.calls.Add(1)
	result := c.result
	result.Name, result.DAGRunID = req.DAG.Name, req.RunID
	return &result, c.err
}
func (c *actionChildRuns) Retry(ctx context.Context, req executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	return c.Run(ctx, req.SubWorkflowRequest)
}
func (*actionChildRuns) Cancel(context.Context, executor.SubWorkflowCancelRequest) error { return nil }

// Rejected and unsettled children must not be repeated by an action step's retry policy.
func TestActionChildRetryPolicy(t *testing.T) {
	t.Parallel()
	failed := errors.New("child failed")
	for _, tc := range []struct {
		name       string
		result     ir.RunStatus
		err        error
		wantStatus ir.Status
		unsettled  bool
		calls      int32
	}{
		{"unsettled", ir.RunStatus{Status: ir.Failed, Unsettled: true}, failed, ir.Failed, true, 1},
		{"rejected", ir.RunStatus{Status: ir.Rejected}, nil, ir.Failed, true, 1},
		{"settled", ir.RunStatus{Status: ir.Failed}, failed, ir.Failed, false, 3},
		{"success", ir.RunStatus{Status: ir.Succeeded}, nil, ir.Succeeded, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			actionDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(actionDir, "dagu-action.yaml"), []byte("apiVersion: v1alpha1\nname: child\ndag: workflow.yaml\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(actionDir, "workflow.yaml"), []byte("name: child\nsteps:\n  - run: echo ok\n"), 0o600))
			r := setupRunner(t)
			runs := &actionChildRuns{result: tc.result, err: tc.err}
			r.Context = executor.WithSubWorkflowRunner(r.Context, runs)
			step := newStep("call", withExecutorType(ir.ExecutorTypeAction), withRetryPolicy(2, time.Millisecond), func(step *ir.Step) {
				step.ExecutorConfig.Config = map[string]any{"ref": "source:" + actionDir + "@local"}
			})
			plan := r.newPlan(t, step)
			plan.steps = []ir.Step{step}
			plan.contextOpts = []runtime.ContextOption{
				runtime.WithRootDAGRun(runtime.NewDAGRunRef("test_dag", r.cfg.DAGRunID)),
			}
			result := plan.assertRun(t, tc.wantStatus)
			assert.Equal(t, tc.unsettled, result.nodeByName(t, "call").State().Unsettled)
			assert.Equal(t, tc.calls, runs.calls.Load())
		})
	}
}
