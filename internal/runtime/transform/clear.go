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
		// Keep historical blocks as metadata. Only dependency checks in
		// this attempt may raise an upstream error for run settlement.
		nodes = append(nodes, ToNodeWithStep(previous, step))
	}
	return runtime.NewClearPlan(nodes)
}
