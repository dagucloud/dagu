// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// taskNeeds is what the definition of a task needs of the worker that
// claims it.
type taskNeeds struct {
	// connectionConsumers are the connection consumers that the definition
	// and its local DAGs use.
	connectionConsumers []string
	// sandbox is set when the definition or a local DAG has an untrusted
	// step (Spec 103).
	sandbox bool
}

// loadTaskNeeds reads the needs of the definition of task. The load runs no
// eval, so it has no side effect, and reads no skill. It takes the admitted
// queue, as preparing the attempt does, so a definition loads here whenever
// it loads there. A definition that fails to load needs nothing here;
// preparing its attempt reports the failure.
func loadTaskNeeds(ctx context.Context, task *coordinatorv1.Task) taskNeeds {
	loadOpts := []spec.LoadOption{spec.WithName(task.Target), spec.WithoutEval(), spec.SkipSkillRead(), spec.WithQueue(task.QueueName)}
	if task.BaseConfig != "" {
		loadOpts = append(loadOpts, spec.WithBaseConfigContent([]byte(task.BaseConfig)))
	}
	dag, err := spec.LoadYAML(ctx, []byte(task.Definition), loadOpts...)
	if err != nil {
		return taskNeeds{}
	}
	needs := taskNeeds{connectionConsumers: spec.ConnectionConsumers(dag), sandbox: dag.NeedsSandbox()}
	// A run of one command step with nodes runs that step alone.
	if task.NodeStep != "" {
		child, err := dag.NodeStepChild(task.NodeStep)
		needs.sandbox = err == nil && child.NeedsSandbox()
	}
	return needs
}

// apply records the needs on task, where a claim reads them.
func (n taskNeeds) apply(task *coordinatorv1.Task) {
	task.ConnectionConsumers = n.connectionConsumers
	task.NeedsConnectionTokens = len(n.connectionConsumers) > 0
	task.NeedsSandbox = n.sandbox
}

// metBy reports whether a worker that runs consumers and has the sandbox
// mode sandboxMode meets the needs.
func (n taskNeeds) metBy(consumers []string, sandboxMode string) bool {
	return dispatch.RunsConnectionConsumers(consumers, n.connectionConsumers) &&
		dispatch.MeetsSandboxNeed(sandboxMode, n.sandbox)
}
