// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	rtagent "github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// childRunTimeout is how long the coordinator has to change a child run. The run
// starts no step meanwhile. It gets an unanswered command again.
const childRunTimeout = 5 * time.Second

// remoteCommands connects the runs of a task with the coordinator that owns it.
type remoteCommands struct {
	client coordinator.Client
	owner  serviceregistry.HostInfo
	// caller is the attempt of the task, whose claim the runs in its process share.
	caller *coordinatorv1.CallerAttempt
}

var _ rtagent.Commands = remoteCommands{}

// ChildRefusal implements rtagent.Commands.
func (c remoteCommands) ChildRefusal(ctx context.Context, dagRunID string, cmd dagrun.Command) (reason, blocker string, err error) {
	resp, err := c.changeChildRun(ctx, dagRunID, cmd, true)
	return resp.GetRefusal(), resp.GetBlocker(), err
}

// ChangeChild implements rtagent.Commands.
func (c remoteCommands) ChangeChild(ctx context.Context, dagRunID string, cmd dagrun.Command) (goesOn bool, reason string, err error) {
	resp, err := c.changeChildRun(ctx, dagRunID, cmd, false)
	return resp.GetGoesOn(), resp.GetRefusal(), err
}

func (c remoteCommands) changeChildRun(ctx context.Context, dagRunID string, cmd dagrun.Command, checkOnly bool) (*coordinatorv1.ChangeChildRunResponse, error) {
	unsupported := &coordinatorv1.ChangeChildRunResponse{Refusal: dagrun.RefusedUnsupported}
	client, ok := c.client.(coordinator.ChildRunClient)
	if !ok {
		return unsupported, nil
	}
	ctx, cancel := context.WithTimeout(ctx, childRunTimeout)
	defer cancel()
	req := &coordinatorv1.ChangeChildRunRequest{Caller: c.caller, DagRunId: dagRunID, CommandId: cmd.ID, CheckOnly: checkOnly}
	if cmd.Reruns() {
		sent, err := convert.CommandsToProto("", []dagrun.Command{cmd})
		if err != nil {
			return nil, err
		}
		req.Retry = sent[0]
	}
	resp, err := client.ChangeChildRun(ctx, c.owner, req)
	switch {
	case status.Code(err) == codes.Unimplemented:
		return unsupported, nil // An older coordinator.
	case err != nil:
		return nil, fmt.Errorf("change the child DAG-run at the coordinator: %w", err)
	}
	return resp, nil
}
