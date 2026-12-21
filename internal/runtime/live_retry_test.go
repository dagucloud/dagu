// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/stretchr/testify/require"
)

func TestLiveRetryOwnerAbort(t *testing.T) {
	t.Parallel()
	fanout := ir.Step{Name: "fanout", SubDAG: &ir.SubDAG{Name: "child"}, Parallel: &ir.ParallelConfig{}}
	steps := []ir.Step{fanout, {Name: "unrelated"}, {Name: "optional"}}
	steps[2].ContinueOn.Failure = true
	ctx := runctx.WithContext(t.Context(), runctx.Context{DAG: &ir.DAG{Steps: steps}})
	plan, err := NewPlan(steps...)
	require.NoError(t, err)
	runner := New(&Config{})
	runner.handleNodeExecutionError(ctx, plan, plan.GetNodeByName("unrelated"), context.DeadlineExceeded, false)
	failed := plan.GetNodeByName("fanout")
	failed.SetSubRuns([]SubDAGRun{{DAGRunID: "child"}})
	runner.handleNodeExecutionError(ctx, plan, failed, errors.New("child failed"), false)
	receive := runner.ReceiveLiveRetry(ctx, plan)
	err = receive(ctx, dagrun.LiveRetryDelivery{Request: dagrun.LiveRetry{Path: dagrun.RetryPath{
		Hops: []dagrun.RetryHop{{Step: "fanout", RunID: "child"}}, Step: "work",
	}}})
	require.ErrorContains(t, err, "no longer running")
	require.Equal(t, ir.NodeAborted, plan.GetNodeByName("unrelated").Status())
	optional := plan.GetNodeByName("optional")
	optional.SetStatus(ir.NodeSucceeded)
	require.ErrorContains(t, runner.lastError, "child failed")
	require.Equal(t, ir.Failed, runner.Status(ctx, plan))
	optional.SetStatus(ir.NodeFailed)
	require.Equal(t, ir.Failed, runner.Status(ctx, plan))
}

func TestLiveRetryFinishedInvocation(t *testing.T) {
	t.Parallel()
	fanout := ir.Step{Name: "fanout", SubDAG: &ir.SubDAG{Name: "child"}, Parallel: &ir.ParallelConfig{}}
	report := ir.Step{Name: "report", Depends: []string{"fanout"}}
	for _, tc := range []struct {
		name     string
		consumed bool
		stopping bool
	}{
		{name: "keeps blocked dependents"},
		{name: "rejects consumed result", consumed: true},
		{name: "rejects while stopping", stopping: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := NewPlan(fanout, report)
			require.NoError(t, err)
			failed := plan.GetNodeByName("fanout")
			failed.SetSubRuns([]SubDAGRun{{DAGRunID: "child"}})
			failed.SetStatus(ir.NodeFailed)
			failure := errors.New("child failed")
			failed.SetError(failure)
			dependent := plan.GetNodeByName("report")
			dependent.SetStatus(ir.NodeAborted)
			dependent.SetError(ErrUpstreamFailed)
			if tc.consumed {
				dependent.SetStatus(ir.NodeSucceeded)
			}

			runner := New(&Config{})
			runner.setLastError(failure)
			if tc.stopping {
				plan.requestCancel()
			}
			ctx := runctx.WithContext(t.Context(), runctx.Context{DAG: &ir.DAG{Steps: []ir.Step{fanout, report}}})
			req := dagrun.LiveRetry{Path: dagrun.RetryPath{
				Hops: []dagrun.RetryHop{{Step: "fanout", RunID: "child"}}, Step: "work",
			}}
			var accepted bool
			err = runner.ReceiveLiveRetry(ctx, plan)(ctx, dagrun.LiveRetryDelivery{
				Request: req,
				Accept: func(context.Context) error {
					accepted = true
					return nil
				},
			})
			if tc.stopping {
				require.ErrorContains(t, err, "stopping")
			} else {
				require.ErrorContains(t, err, `step "fanout" is no longer running`)
			}
			require.False(t, accepted)
			require.ErrorIs(t, runner.lastError, failure)
			if tc.consumed {
				require.Equal(t, ir.NodeSucceeded, dependent.Status())
			} else {
				require.Equal(t, ir.NodeAborted, dependent.Status())
			}
			require.Equal(t, ir.NodeFailed, failed.State().Status)
		})
	}
}
