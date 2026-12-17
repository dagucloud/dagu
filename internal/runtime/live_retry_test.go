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

func TestLiveRetryReopen(t *testing.T) {
	t.Parallel()
	fanout := ir.Step{Name: "fanout", SubDAG: &ir.SubDAG{Name: "child"}}
	report := ir.Step{Name: "report", Depends: []string{"fanout"}}
	for _, tc := range []struct {
		name     string
		consumed bool
		stopping bool
	}{
		{name: "reopens blocked dependents"},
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
			call := liveRetryCall{ctx: ctx, delivery: dagrun.LiveRetryDelivery{
				Request: req,
				Accept: func(context.Context) error {
					accepted = true
					return nil
				},
			}}
			ready := make(chan *Node, 1)
			retries := make(map[*Node]dagrun.LiveRetry)
			err = runner.applyLiveRetry(ctx, plan, call, nil, func(node *Node) { ready <- node }, retries)
			switch {
			case tc.consumed:
				require.ErrorContains(t, err, `step "report" already used the result of "fanout"`)
			case tc.stopping:
				require.ErrorContains(t, err, "stopping")
			default:
				require.NoError(t, err)
				require.True(t, accepted)
				require.Len(t, ready, 1)
				require.Same(t, failed, <-ready)
				require.Equal(t, req, retries[failed])
				require.Equal(t, ir.NodeNotStarted, dependent.State().Status)
				require.False(t, runner.isError())
				return
			}
			require.False(t, accepted)
			require.Empty(t, ready)
			require.Equal(t, ir.NodeFailed, failed.State().Status)
		})
	}
}
