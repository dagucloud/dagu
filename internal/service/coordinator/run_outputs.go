// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
)

// Prepare from the worker's masked nodes. Only the expectation is committed
// with the status; the file is not visible until that commit succeeds.
func prepareWorkerOutputs(status *ir.DAGRunStatus) *ir.DAGRunOutputs {
	status.WorkerHasOutputs = nil
	if !status.Status.IsTerminal() {
		return nil
	}
	outputs := transform.WorkerOutputs(status)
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
