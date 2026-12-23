// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"os"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
)

// SubWorkflowRunner runs child workflows behind a workflow-level interface.
type SubWorkflowRunner interface {
	ShouldRun(ctx context.Context, req SubWorkflowRequest) bool
	Run(ctx context.Context, req SubWorkflowRequest) (*ir.RunStatus, error)
	Retry(ctx context.Context, req SubWorkflowRetryRequest) (*ir.RunStatus, error)
	Cancel(ctx context.Context, req SubWorkflowCancelRequest) error
}

// Enqueuer admits child workflows to the control-plane queue.
type Enqueuer interface {
	Enqueue(ctx context.Context, req EnqueueRequest) (EnqueueResult, error)
}

// EnqueueRequest describes a child workflow queue admission.
type EnqueueRequest struct {
	DAG            *ir.DAG
	RootDAGRun     ir.DAGRunRef
	RunID          string
	QueueName      string
	ProfileName    string
	TriggerActor   string
	ParallelItem   string
	WorkerSelector map[string]string
	// ScheduleTime and ScheduleWindow name the parent's schedule slot, which
	// the child inherits.
	ScheduleTime   string
	ScheduleWindow ir.ScheduleWindow
	// TargetNodes is the parent's node list, which the child keeps.
	TargetNodes []string
	// Location is the file the DAG was written in. DAG.Location is empty.
	Location string
}

// EnqueueResult describes the persisted state after queue admission.
type EnqueueResult struct {
	Status        ir.Status
	AlreadyExists bool
}

// SubWorkflowRequest describes a child workflow invocation.
type SubWorkflowRequest struct {
	DAG               *ir.DAG
	ParentDAG         *ir.DAG
	RootDAGRun        ir.DAGRunRef
	ParentDAGRun      ir.DAGRunRef
	RunID             string
	Params            string
	ParallelItem      string
	ProfileName       string
	TriggerActor      string
	WorkDir           string
	WorkerSelector    map[string]string
	ExternalStepRetry bool
	Reuse             bool
	RetryPath         dagrun.RetryPath
	Workspace         *SubWorkflowWorkspace
	// PassedEnv holds resolved "KEY=value" pairs the parent opted to share
	// with the child run via the step's pass_env field.
	PassedEnv []string
	// ParentSecrets holds the value of each secret of the parent run. The
	// child masks each, and its agent.run steps never get one (Spec 103).
	ParentSecrets []string
	// ScheduleTime and ScheduleWindow name the parent's schedule slot, which
	// the child inherits.
	ScheduleTime   string
	ScheduleWindow ir.ScheduleWindow
	// Node names the node the child run is bound to (RFC 013).
	Node string
	// TargetWorkerID names the worker the child run runs on: the worker node
	// it is bound to. Only a dispatch to that worker runs it.
	TargetWorkerID string
	// NodeStep names the parent's command step that the child runs alone,
	// for a command step with nodes. DAG then holds the parent's definition,
	// which the runner narrows to that step (ir.DAG.NodeStepChild).
	NodeStep string
	// CallName is the name that the calling step gives for DAG, once its
	// expressions are evaluated. It is empty when no name found DAG, as for a
	// command step with nodes or an action.
	CallName string
	// TargetNodes is the parent's node list, which narrows the child's steps
	// with nodes too (RFC 013 §Narrowing a run).
	TargetNodes []string
	// ConfirmRecord asks the runner to name, in RunStatus.AttemptID, the
	// attempt whose status the run lookup reads back after a fresh run. A
	// runner that does not check leaves AttemptID empty.
	ConfirmRecord bool
}

// SubWorkflowRetryRequest describes a child workflow step retry.
type SubWorkflowRetryRequest struct {
	SubWorkflowRequest
	StepName            string
	IncludeDownstream   bool
	BypassPreconditions bool
}

// SubWorkflowCancelMode describes how a child workflow should be stopped.
type SubWorkflowCancelMode string

const (
	// SubWorkflowCancelModeGraceful requests a graceful stop of the child workflow.
	SubWorkflowCancelModeGraceful SubWorkflowCancelMode = "graceful"
	// SubWorkflowCancelModeForce requests a forced stop of the child workflow.
	SubWorkflowCancelModeForce SubWorkflowCancelMode = "force"
)

// SubWorkflowCancelIntent carries runtime-owned cancellation intent.
type SubWorkflowCancelIntent struct {
	Mode   SubWorkflowCancelMode
	Signal os.Signal
}

// SubWorkflowCancelRequest describes a child workflow cancellation.
type SubWorkflowCancelRequest struct {
	DAG        *ir.DAG
	RootDAGRun ir.DAGRunRef
	RunID      string
	Intent     SubWorkflowCancelIntent
}

// SubWorkflowWorkspace carries an immutable child workflow workspace.
type SubWorkflowWorkspace struct {
	Descriptor workspacebundle.Descriptor
	Archive    []byte
}

type subWorkflowRunnerKey struct{}

// WithSubWorkflowRunner injects a child workflow runner into ctx.
func WithSubWorkflowRunner(ctx context.Context, runner SubWorkflowRunner) context.Context {
	if runner == nil {
		return ctx
	}
	return context.WithValue(ctx, subWorkflowRunnerKey{}, runner)
}

// SubWorkflowRunnerFromContext returns the child workflow runner in ctx, if any.
func SubWorkflowRunnerFromContext(ctx context.Context) (SubWorkflowRunner, bool) {
	runner, ok := ctx.Value(subWorkflowRunnerKey{}).(SubWorkflowRunner)
	return runner, ok
}
