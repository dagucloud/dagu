// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// taskNeeds is what the definition of a task needs of the worker that
// claims it. The sandbox need only places the run: a worker without a
// sandbox fails a sandboxed agent step whatever the need says (Spec 103).
type taskNeeds struct {
	// connectionConsumers are the connection consumers that the definition
	// and its local DAGs use.
	connectionConsumers []string
	// sandbox is set when the definition or a local DAG has an agent.run
	// step with sandbox: true (Spec 092).
	sandbox bool
}

// loadTaskNeeds reads the needs of the definition of task. A definition that
// fails to load needs nothing here, so the task is matched as before;
// preparing its attempt reports the failure.
func loadTaskNeeds(ctx context.Context, task *coordinatorv1.Task) taskNeeds {
	dag, err := loadNeedsDAG(ctx, task)
	if err != nil {
		return taskNeeds{}
	}
	return taskNeeds{connectionConsumers: runConnectionConsumers(dag, task.NodeStep), sandbox: runNeedsSandbox(dag, task.NodeStep)}
}

// runConnectionConsumers returns the connection consumers that a run of dag
// uses, or of its command step with nodes nodeStep when one is named. Such a
// run has no agent.run step, so it needs no worker that runs agent.run.
func runConnectionConsumers(dag *ir.DAG, nodeStep string) []string {
	consumers := spec.ConnectionConsumers(dag)
	if nodeStep == "" {
		return consumers
	}
	if child, err := dag.NodeStepChild(nodeStep); err == nil && !child.HasAgentRunStep() {
		consumers = slices.DeleteFunc(consumers, func(consumer string) bool {
			return consumer == spec.ConnectionConsumerAgentRun
		})
	}
	return consumers
}

// loadNeedsDAG loads the definition of task to read what its steps declare.
// The load does no I/O and has no side effect: it runs no eval, reads no
// params schema and no skill, and resolves no queue.
func loadNeedsDAG(ctx context.Context, task *coordinatorv1.Task) (*ir.DAG, error) {
	opts := []spec.LoadOption{
		spec.WithName(task.Target), spec.WithoutEval(), spec.WithoutSchemaFetch(), spec.SkipSkillRead(),
		spec.WithQueue(task.QueueName), spec.DeferQueue(),
	}
	if task.BaseConfig != "" {
		opts = append(opts, spec.WithBaseConfigContent([]byte(task.BaseConfig)))
	}
	return spec.LoadYAML(ctx, []byte(task.Definition), opts...)
}

// runNeedsSandbox reports whether a run of dag, or of its command step with
// nodes nodeStep when one is named, needs a worker with a sandbox. A
// step that dag does not hold needs none here.
func runNeedsSandbox(dag *ir.DAG, nodeStep string) bool {
	if nodeStep == "" {
		return dag.NeedsSandbox()
	}
	child, err := dag.NodeStepChild(nodeStep)
	return err == nil && child.NeedsSandbox()
}

// apply records the needs on task, where a claim reads them. agent.run
// alone needs no connection token.
func (n taskNeeds) apply(task *coordinatorv1.Task) {
	task.ConnectionConsumers = n.connectionConsumers
	task.NeedsConnectionTokens = slices.ContainsFunc(n.connectionConsumers, func(consumer string) bool {
		return consumer != spec.ConnectionConsumerAgentRun
	})
	task.NeedsSandbox = n.sandbox
}

// metByPoller reports whether a waiting poller's worker meets the needs.
func (n taskNeeds) metByPoller(worker *workerInfo) bool {
	return dispatch.RunsConnectionConsumers(worker.connectionConsumers, n.connectionConsumers) &&
		dispatch.MeetsSandboxNeed(worker.sandboxMode, n.sandbox)
}

// metByRecord reports whether the worker of a heartbeat record meets the
// needs.
func (n taskNeeds) metByRecord(record dispatch.WorkerHeartbeatRecord) bool {
	return dispatch.RunsConnectionConsumers(record.ConnectionConsumers, n.connectionConsumers) &&
		dispatch.MeetsSandboxNeed(record.SandboxMode, n.sandbox)
}

// reportedSandboxMode returns the sandbox mode a worker reported, user, or
// empty for any other value.
func reportedSandboxMode(mode string) string {
	if config.SandboxMode(mode) == config.SandboxModeUser {
		return mode
	}
	return ""
}
