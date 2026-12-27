// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// newStepSandboxes returns, by action, the key sandbox that the editor writes
// on a new step of dag (Spec 117, "UI and REST API"). An action is not in it
// where no host of the runs of dag can run the sandbox of its step now, nor
// where the check of the hosts fails, since that must not fail the
// validation that carries the result. It is nil without an action.
func (a *API) newStepSandboxes(ctx context.Context, dag *ir.DAG) map[string]api.NewStepSandbox {
	values := make(map[string]api.NewStepSandbox)
	for action, s := range spec.NewStepSandboxes(dag) {
		canRun, err := a.runsCanSandbox(ctx, dag, s.Sandbox)
		if err != nil {
			logger.Warn(ctx, "Could not tell whether the runs of a DAG can run a sandbox", tag.DAG(dag.Name), tag.Error(err))
			continue
		}
		if canRun {
			values[action] = s.Value
		}
	}
	if len(values) == 0 {
		return nil
	}
	return values
}

// runsCanSandbox reports whether a host where the runs of dag go can run sb
// now: the host of the server, as its check says and its limits admit sb,
// or a connected worker that takes the runs of dag and can run a sandbox. A
// worker does not report its limits.
func (a *API) runsCanSandbox(ctx context.Context, dag *ir.DAG, sb ir.Sandbox) (bool, error) {
	if !dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode) {
		if !a.sandboxesOn() {
			return false, nil
		}
		lim, err := a.sandboxes.Limits()
		if err != nil {
			return false, fmt.Errorf("read the limits of the host: %w", err)
		}
		if lim.Admit(sb.CPUs, sb.Memory) != nil {
			return false, nil
		}
		err = a.sandboxes.Check(ctx)
		if _, lacks := errors.AsType[*sandbox.HostError](err); lacks {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("check the host: %w", err)
		}
		return true, nil
	}
	if a.workerHeartbeatStore == nil {
		return false, nil
	}
	records, err := a.workerHeartbeatStore.List(ctx)
	if err != nil {
		return false, fmt.Errorf("list the workers: %w", err)
	}
	workers := a.workers()
	need := workers.Need(dag, nil)
	if !slices.Contains(need.Consumers, spec.ConnectionConsumerSandbox) {
		need.Consumers = append(need.Consumers, spec.ConnectionConsumerSandbox)
	}
	err = workers.Missing(ctx, records, nil, need)
	if _, lacks := errors.AsType[*queue.NoWorkerError](err); lacks {
		return false, nil
	}
	return err == nil, err
}
