// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package transform

import (
	"encoding/json"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// WorkerOutputs builds the output file from the masked nodes of a terminal
// worker report. Local statuses need a separate secret masker.
func WorkerOutputs(status *ir.DAGRunStatus) *ir.DAGRunOutputs {
	nodes := status.NodesInRunOrder()
	data := make([]runtime.NodeData, 0, len(nodes))
	for _, node := range nodes {
		if node != nil {
			data = append(data, ToNode(node).NodeData())
		}
	}
	outputs := runtime.RunOutputs(data)
	if len(outputs) == 0 {
		return nil
	}
	var params string
	if len(status.ParamsList) > 0 {
		encoded, _ := json.Marshal(status.ParamsList) // []string always marshals
		params = string(encoded)
	}
	return &ir.DAGRunOutputs{
		Metadata: ir.OutputsMetadata{
			DAGName: status.Name, DAGRunID: status.DAGRunID, AttemptID: status.AttemptID,
			Status: status.Status.String(), CompletedAt: status.FinishedAt, QueuedAt: status.QueuedAt, Params: params,
		},
		Outputs: outputs,
	}
}

// WithNodes converts runtime node data into persisted DAG-run nodes.
func WithNodes(nodes []runtime.NodeData) ir.StatusOption {
	return func(status *ir.DAGRunStatus) {
		convertedNodes := make([]*ir.Node, len(nodes))
		for i, node := range nodes {
			convertedNodes[i] = newNode(node)
		}
		status.Nodes = convertedNodes
	}
}

func convertNodeIfPresent(node *runtime.Node) *ir.Node {
	if node == nil {
		return nil
	}
	return newNode(node.NodeData())
}

// WithOnInitNode converts and sets the initialization handler node.
func WithOnInitNode(node *runtime.Node) ir.StatusOption {
	return func(status *ir.DAGRunStatus) {
		status.OnInit = convertNodeIfPresent(node)
	}
}

// WithOnExitNode converts and sets the exit handler node.
func WithOnExitNode(node *runtime.Node) ir.StatusOption {
	return func(status *ir.DAGRunStatus) {
		status.OnExit = convertNodeIfPresent(node)
	}
}

// WithOnSuccessNode converts and sets the success handler node.
func WithOnSuccessNode(node *runtime.Node) ir.StatusOption {
	return func(status *ir.DAGRunStatus) {
		status.OnSuccess = convertNodeIfPresent(node)
	}
}

// WithOnFailureNode converts and sets the failure handler node.
func WithOnFailureNode(node *runtime.Node) ir.StatusOption {
	return func(status *ir.DAGRunStatus) {
		status.OnFailure = convertNodeIfPresent(node)
	}
}

// WithOnAbortNode converts and sets the abort handler node.
func WithOnAbortNode(node *runtime.Node) ir.StatusOption {
	return func(status *ir.DAGRunStatus) {
		status.OnAbort = convertNodeIfPresent(node)
	}
}

// WithOnWaitNode converts and sets the wait handler node.
func WithOnWaitNode(node *runtime.Node) ir.StatusOption {
	return func(status *ir.DAGRunStatus) {
		status.OnWait = convertNodeIfPresent(node)
	}
}
