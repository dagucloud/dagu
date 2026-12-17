// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"encoding/json"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
)

// Prepare from the worker's masked nodes. Only the expectation is committed
// with the status; the file is not visible until that commit succeeds.
func prepareWorkerOutputs(status *ir.DAGRunStatus) *ir.DAGRunOutputs {
	status.WorkerHasOutputs = nil
	if !status.Status.IsTerminal() {
		return nil
	}
	outputs := runOutputs(status)
	status.WorkerHasOutputs = new(outputs != nil)
	return outputs
}

func recordRunOutputs(ctx context.Context, attempt dagrun.Attempt, outputs *ir.DAGRunOutputs) error {
	if outputs == nil {
		return nil
	}
	if err := attempt.WriteOutputs(ctx, outputs); err != nil {
		logger.Error(ctx, "Failed to write the outputs of a run finished on a worker",
			tag.RunID(outputs.Metadata.DAGRunID), tag.AttemptID(attempt.ID()), tag.Error(err))
		return err
	}
	return nil
}

// runOutputs returns the outputs of the finished run of status, or nil when
// it has none.
func runOutputs(status *ir.DAGRunStatus) *ir.DAGRunOutputs {
	nodes := status.NodesInRunOrder()
	data := make([]runtime.NodeData, 0, len(nodes))
	for _, node := range nodes {
		// A report may list a node as null, as the log paths allow too.
		if node != nil {
			data = append(data, transform.ToNode(node).NodeData())
		}
	}
	outputs := runtime.RunOutputs(data)
	if len(outputs) == 0 {
		return nil
	}
	var params string
	if len(status.ParamsList) > 0 {
		if encoded, err := json.Marshal(status.ParamsList); err == nil {
			params = string(encoded)
		}
	}
	return &ir.DAGRunOutputs{
		Metadata: ir.OutputsMetadata{
			DAGName:     status.Name,
			DAGRunID:    status.DAGRunID,
			AttemptID:   status.AttemptID,
			Status:      status.Status.String(),
			CompletedAt: status.FinishedAt,
			QueuedAt:    status.QueuedAt,
			Params:      params,
		},
		Outputs: outputs,
	}
}
