// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// taskNeeds is what the definition of a task needs of the worker that
// claims it.
type taskNeeds struct {
	// connectionConsumers are the connection consumers that the definition
	// and its local DAGs use, and that of the held steps of the run.
	connectionConsumers []string
}

// loadTaskNeeds reads the needs of the definition of task, and of the steps
// that are held in the run that it continues. A definition that fails to load
// needs nothing here, so the task is matched as before; preparing its attempt
// reports the failure.
func loadTaskNeeds(ctx context.Context, task *coordinatorv1.Task) taskNeeds {
	dag, err := loadNeedsDAG(ctx, task)
	if err != nil {
		return taskNeeds{}
	}
	needs := taskNeeds{connectionConsumers: runConnectionConsumers(dag, task.NodeStep)}
	if continuesHeldStep(task) {
		needs.connectionConsumers = append(needs.connectionConsumers, spec.ConnectionConsumerHold)
	}
	if task.LiveRetry {
		needs.connectionConsumers = append(needs.connectionConsumers, spec.ConnectionConsumerLiveRetry)
	}
	return needs
}

// continuesHeldStep reports whether a step of the run that task continues is held.
func continuesHeldStep(task *coordinatorv1.Task) bool {
	if task.PreviousStatus == nil {
		return false
	}
	previous, err := convert.ProtoToDAGRunStatus(task.PreviousStatus)
	return err == nil && slices.ContainsFunc(previous.Nodes, func(node *ir.Node) bool { return node.Hold != nil })
}

// runConnectionConsumers returns the connection consumers that a run of dag
// uses, or of its command step with nodes nodeStep when one is named. Such a
// run has no agent.run or chat step, and a sandboxed one only when that step
// is, so it needs no worker that runs what it lacks. The consumer of the key
// identity stays, whichever step has the key, since the worker loads the
// whole definition.
func runConnectionConsumers(dag *ir.DAG, nodeStep string) []string {
	consumers := spec.ConnectionConsumers(dag)
	if nodeStep == "" {
		return consumers
	}
	child, err := dag.NodeStepChild(nodeStep)
	if err != nil {
		return consumers
	}
	return slices.DeleteFunc(consumers, func(consumer string) bool {
		return spec.IsAgentRunConsumer(consumer) && !child.HasAgentRunStep() ||
			consumer == spec.ConnectionConsumerChat && !child.HasChatSteps() ||
			consumer == spec.ConnectionConsumerSandbox && !child.HasSandboxedStep()
	})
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

// apply records the needs on task, where a claim reads them. The consumers
// of agent.run, of chat steps, of sandboxed steps, and of held steps alone
// need no connection token.
func (n taskNeeds) apply(task *coordinatorv1.Task) {
	task.ConnectionConsumers = n.connectionConsumers
	task.NeedsConnectionTokens = slices.ContainsFunc(n.connectionConsumers, func(consumer string) bool {
		return !spec.IsAgentRunConsumer(consumer) && consumer != spec.ConnectionConsumerChat &&
			consumer != spec.ConnectionConsumerSandbox && consumer != spec.ConnectionConsumerHold &&
			consumer != spec.ConnectionConsumerLiveRetry
	})
}

// metByPoller reports whether a waiting poller's worker meets the needs.
func (n taskNeeds) metByPoller(worker *workerInfo) bool {
	return dispatch.RunsConnectionConsumers(worker.connectionConsumers, n.connectionConsumers)
}

// metByRecord reports whether the worker of a heartbeat record meets the
// needs.
func (n taskNeeds) metByRecord(record dispatch.WorkerHeartbeatRecord) bool {
	return dispatch.RunsConnectionConsumers(record.ConnectionConsumers, n.connectionConsumers)
}
