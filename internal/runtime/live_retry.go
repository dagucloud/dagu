// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ReceiveLiveRetry routes requests directly to the current parallel executor.
// Waiting for a child result or authorization must not stall the graph loop.
func (r *Runner) ReceiveLiveRetry(runCtx context.Context, plan *Plan) dagrun.LiveRetryReceiver {
	stopping := func() bool {
		return runCtx.Err() != nil || r.isCanceled() || plan.isCancelRequested() || r.isTimeout(plan.StartAt())
	}
	return func(ctx context.Context, delivery dagrun.LiveRetryDelivery) error {
		if stopping() {
			return errors.New("the DAG-run is stopping")
		}
		name := delivery.Request.Path.RootStep()
		node := plan.GetNodeByName(name)
		if node == nil || node.Status() != ir.NodeRunning {
			return fmt.Errorf("step %q is no longer running; retry after the root DAG-run finishes", name)
		}
		step := node.Step()
		if step.Parallel == nil || step.SubDAG == nil || step.Nodes != nil || step.RepeatPolicy.RepeatMode != "" {
			return fmt.Errorf("step %q does not support a live child retry", name)
		}
		node.mu.RLock()
		cmd, ok := node.cmd.(interface {
			RetryLiveChild(context.Context, dagrun.LiveRetryDelivery) error
		})
		returned := node.cmdReturned
		node.mu.RUnlock()
		if !ok || returned {
			return fmt.Errorf("step %q has no running parallel executor", name)
		}
		accept := delivery.Accept
		delivery.Accept = func(ctx context.Context) error {
			if stopping() {
				return errors.New("the DAG-run is stopping")
			}
			return accept(ctx)
		}
		return cmd.RetryLiveChild(ctx, delivery)
	}
}
