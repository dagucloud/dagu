// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"fmt"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

func (svc *Service) restoreStep(ctx context.Context, input executeInput) (bool, error) {
	body := &api.RestoreStepRequest{AttemptId: input.AttemptID, RootAttemptId: input.RootAttemptID,
		Reason: input.Reason, Outputs: input.Outputs, Stdout: input.Stdout, Resume: &input.Resume}
	var response any
	var err error
	if input.SubDAGRunID == "" {
		response, err = svc.apiIn(ctx).RestoreDAGRunStep(ctx, api.RestoreDAGRunStepRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, StepName: input.StepName, Body: body,
		})
	} else {
		response, err = svc.apiIn(ctx).RestoreSubDAGRunStep(ctx, api.RestoreSubDAGRunStepRequestObject{
			Name: input.Name, DagRunId: input.DAGRunID, SubDAGRunId: input.SubDAGRunID, StepName: input.StepName, Body: body,
		})
	}
	if err != nil {
		return false, err
	}
	switch result := response.(type) {
	case api.RestoreDAGRunStep200JSONResponse:
		return result.Resumed, nil
	case api.RestoreSubDAGRunStep200JSONResponse:
		return result.Resumed, nil
	default:
		return false, fmt.Errorf("unexpected step restoration response: %T", response)
	}
}
