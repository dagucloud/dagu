// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package transform

import (
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
)

// Decide applies the decision of cmd to a copy of the steps of a running run. It
// returns the next states of those that the decision changes, by step name.
func Decide(cmd dagrun.Command, nodes []runtime.NodeData) (map[string]runtime.NodeState, error) {
	status := &ir.DAGRunStatus{}
	WithNodes(nodes)(status)
	changed, err := cmd.Decide(status)
	if err != nil {
		return nil, err
	}
	previous := make(map[string]runtime.NodeState, len(nodes))
	for _, node := range nodes {
		previous[node.Step.Name] = node.State
	}
	states := make(map[string]runtime.NodeState, len(changed))
	for _, node := range changed {
		name := node.Step.Name
		states[name] = nextState(previous[name], ToNode(node).State())
	}
	return states, nil
}

// nextState returns next, the state of a decided step, with what its record does
// not restore from previous.
func nextState(previous, next runtime.NodeState) runtime.NodeState {
	next.Epoch = previous.Epoch
	if next.Status == ir.NodeNotStarted {
		if !previous.StartedAt.IsZero() {
			next.Epoch = max(previous.Epoch, 1) + 1
		}
		return next
	}
	next.StdoutStart, next.StderrStart = previous.StdoutStart, previous.StderrStart
	next.StartedAt = previous.StartedAt
	next.ToolProgress = previous.ToolProgress
	if !next.Chat.Ended() {
		// An ended chat has the result of its last reply, not of a turn that
		// failed after it.
		next.ExitCode = previous.ExitCode
	}
	next.ChatMessages = previous.ChatMessages
	return next
}
