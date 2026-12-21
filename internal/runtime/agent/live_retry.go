// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

func (a *Agent) localLiveRetryInbox() *persis.LiveRetryInbox {
	if !a.parentDAGRun.Zero() || dispatch.IsRemoteWorkerID(a.workerID) || !a.runsChildDAGs() {
		return nil
	}
	if store, ok := a.runStateStore.(interface{ LiveRetryInbox() *persis.LiveRetryInbox }); ok {
		return store.LiveRetryInbox()
	}
	return nil
}

func (a *Agent) runsChildDAGs() bool {
	if a.dag.Type == ir.TypeAgent {
		return false
	}
	for _, step := range a.dag.Steps {
		if step.SubDAG != nil && step.Nodes == nil && step.RepeatPolicy.RepeatMode == "" {
			return true
		}
	}
	return false
}

func (a *Agent) registerLiveRetry(ctx context.Context, inbox *persis.LiveRetryInbox) (context.Context, func()) {
	registry := dagrun.LiveRetryRegistryFrom(ctx)
	if registry == nil && inbox != nil {
		registry = &dagrun.LiveRetryRegistry{}
		ctx = dagrun.WithLiveRetryRegistry(ctx, registry)
	}
	if registry == nil || !a.runsChildDAGs() {
		return ctx, func() {}
	}
	ref := ir.NewDAGRunRef(a.dag.Name, a.dagRunID)
	return ctx, registry.Register(ctx, a.rootDAGRun, ref, a.dagRunAttemptID, a.runner.ReceiveLiveRetry(ctx, a.plan))
}

func (a *Agent) pickUpLiveRetries(ctx context.Context, inbox *persis.LiveRetryInbox, registry *dagrun.LiveRetryRegistry) {
	ctx, cancel := context.WithTimeout(ctx, cancelRequestPollInterval)
	defer cancel()
	pending, err := inbox.Pending(ctx, a.rootDAGRun)
	if err != nil {
		logger.Warn(ctx, "Failed to read live child retries", tag.Error(err))
		return
	}
	for _, request := range pending {
		if request.OwnerWorker != "" {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		inbox.Deliver(ctx, request, registry)
	}
}
