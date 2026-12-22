// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package transform

import (
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// RestoreClearPlan reconstructs the graph without the retry planner's selection,
// expansion or side-prerequisite skipping. Only NotStarted work is dispatched.
func RestoreClearPlan(dag *ir.DAG, status *ir.DAGRunStatus) (*runtime.Plan, error) {
	if status == nil || len(status.Nodes) == 0 || len(status.Nodes) != len(dag.Steps) {
		return nil, fmt.Errorf("incomplete Clear source")
	}
	byName := make(map[string]*ir.Node, len(status.Nodes))
	for _, n := range status.Nodes {
		if n != nil {
			byName[n.Step.Name] = n
		}
	}
	nodes := make([]*runtime.Node, 0, len(dag.Steps))
	for _, step := range dag.Steps {
		previous := byName[step.Name]
		if previous == nil {
			return nil, runtime.ErrMissingNode
		}
		if previous.ExecutionID != "" || previous.Status == ir.NodeNotStarted {
			step.RetryPolicy.Limit = previous.Step.RetryPolicy.Limit
			step.RetryPolicy.LimitStr = previous.Step.RetryPolicy.LimitStr
		}
		n := ToNodeWithStep(previous, step)
		if previous.UpstreamBlock != "" {
			switch previous.UpstreamBlock {
			case runtime.ErrUpstreamFailed.Error():
				n.SetError(runtime.ErrUpstreamFailed)
			case runtime.ErrUpstreamAborted.Error():
				n.SetError(runtime.ErrUpstreamAborted)
			case runtime.ErrUpstreamSkipped.Error():
				n.SetError(runtime.ErrUpstreamSkipped)
			default:
				return nil, fmt.Errorf("unknown upstream block")
			}
		}
		nodes = append(nodes, n)
	}
	return runtime.NewClearPlan(nodes)
}
