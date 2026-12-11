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

// loadTaskNeeds reads the needs of the definition of task, with a load that
// does no I/O and has no side effect. A definition that fails to load needs a
// sandbox here, so an unknown need never reads as trusted; preparing its
// attempt reports the failure.
func loadTaskNeeds(ctx context.Context, task *coordinatorv1.Task) taskNeeds {
	dag, err := spec.LoadDispatchDefinition(ctx, taskDefinition(task))
	if err != nil {
		return taskNeeds{sandbox: true}
	}
	return taskNeeds{connectionConsumers: spec.ConnectionConsumers(dag), sandbox: spec.RunNeedsSandbox(dag, task.NodeStep)}
}

// taskDefinition returns the definition that task carries.
func taskDefinition(task *coordinatorv1.Task) spec.DispatchDefinition {
	return spec.DispatchDefinition{
		Name:       task.Target,
		YAML:       []byte(task.Definition),
		BaseConfig: []byte(task.BaseConfig),
		Queue:      task.QueueName,
		NodeStep:   task.NodeStep,
	}
}

// storedTaskNeedsSandbox reports whether a stored task needs a worker with a
// sandbox mode. A task that an older coordinator wrote carries no need, which
// is then read from its definition.
func storedTaskNeedsSandbox(ctx context.Context, task *dispatch.DispatchTask) bool {
	if task.NeedsSandbox != nil {
		return *task.NeedsSandbox
	}
	return spec.DispatchNeedsSandbox(ctx, spec.DispatchDefinition{
		Name:       task.Target,
		YAML:       []byte(task.Definition),
		BaseConfig: []byte(task.BaseConfig),
		Queue:      task.QueueName,
		NodeStep:   task.NodeStep,
	})
}

// apply records the needs on task, where a claim reads them.
func (n taskNeeds) apply(task *coordinatorv1.Task) {
	task.ConnectionConsumers = n.connectionConsumers
	task.NeedsConnectionTokens = len(n.connectionConsumers) > 0
	task.NeedsSandbox = new(n.sandbox)
}

// metBy reports whether a worker that runs consumers and has the sandbox
// mode sandboxMode meets the needs.
func (n taskNeeds) metBy(consumers []string, sandboxMode string) bool {
	return dispatch.RunsConnectionConsumers(consumers, n.connectionConsumers) &&
		dispatch.MeetsSandboxNeed(sandboxMode, n.sandbox)
}
