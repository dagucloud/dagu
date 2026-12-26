// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// newStepSandboxes returns, by action, the key sandbox that the editor writes
// on a new step of dag (Spec 117, "UI and REST API"), or nil where no host of
// the runs of dag can run a sandbox now. A failed check of the hosts gives
// nil too, since it must not fail the validation that carries the result.
func (a *API) newStepSandboxes(ctx context.Context, dag *ir.DAG) map[string]any {
	sandboxes := spec.NewStepSandboxes(dag)
	if len(sandboxes) == 0 {
		return nil
	}
	canRun, err := a.runsCanSandbox(ctx, dag)
	if err != nil {
		logger.Warn(ctx, "Could not tell whether the runs of a DAG can run a sandbox", tag.DAG(dag.Name), tag.Error(err))
		return nil
	}
	if !canRun {
		return nil
	}
	return sandboxes
}

// runsCanSandbox reports whether a host where the runs of dag go can run a
// sandbox now: the host of the server, as its check says, or a connected
// worker that takes the runs of dag and can run one.
func (a *API) runsCanSandbox(ctx context.Context, dag *ir.DAG) (bool, error) {
	if !dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode) {
		if !a.sandboxesOn() {
			return false, nil
		}
		err := a.sandboxes.Check(ctx)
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
