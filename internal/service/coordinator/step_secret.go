// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Spec 103, "Resolution". In a DAG with step scope, the coordinator gives the
// value of a registry secret only to a step of the DAG of the attempt that
// lists the secret, while neither the attempt nor the step has a final status;
// an action of an agent DAG has no final status while its attempt runs.
// The check of a secret at the start of the run has no value and names no
// step. A secret that a DAG-level field that only Dagu reads refers to
// resolves at the start of the run.

// authorizeStepSecretReference applies the rules of a step to a request that
// passed the checks of the lease, the attempt, the DAG and the workspace.
func (h *Handler) authorizeStepSecretReference(
	ctx context.Context,
	attempt dagrun.Attempt,
	dag *ir.DAG,
	req *coordinatorv1.ResolveSecretReferenceRequest,
	ref secretref.Ref,
) error {
	stepName := req.GetStepName()
	if stepName == "" {
		if req.GetCheckOnly() || !dag.StepFetchesSecret(ref.Name) {
			return nil
		}
		return stepSecretDenied("", ref.Name, "a DAG with step scope gives a registry secret only to a step that lists it, when the step starts; a worker that asks for it at the start of the run needs an upgrade")
	}

	step, ok := dag.SecretStep(stepName)
	if !ok {
		return stepSecretDenied(stepName, ref.Name, fmt.Sprintf("the DAG %q has no such step", dag.Name))
	}
	if !dag.SecretScopeOf(step).Allows(ref.Name) {
		return stepSecretDenied(stepName, ref.Name, "the step does not list the secret")
	}
	if req.GetCheckOnly() {
		return nil
	}

	runStatus, err := attempt.ReadStatusUncached(ctx)
	if err != nil || runStatus == nil {
		return stepSecretDenied(stepName, ref.Name, "the status of the attempt is not available")
	}
	if !attemptMayFetchSecret(runStatus.Status) {
		return stepSecretDenied(stepName, ref.Name, fmt.Sprintf("the attempt has the final status %s", runStatus.Status))
	}
	if final, ended := attemptStepFinalStatus(dag, runStatus, stepName); ended {
		return stepSecretDenied(stepName, ref.Name, fmt.Sprintf("the step has the final status %s", final))
	}
	return nil
}

// attemptStepFinalStatus is stepFinalStatus for the status of an attempt, whose
// process runs dag or its parent.
func attemptStepFinalStatus(dag *ir.DAG, attemptStatus *ir.DAGRunStatus, stepName string) (ir.NodeStatus, bool) {
	// The status of the attempt holds the steps of its own DAG only. A step of a
	// child DAG that runs in the same process has its status in the child run,
	// which the request does not name, so only the attempt is checked for it.
	if attemptStatus.Name != "" && attemptStatus.Name != dag.Name {
		return 0, false
	}
	if !reportedByWorker(attemptStatus) {
		return 0, false
	}
	return stepFinalStatus(dag, attemptStatus, stepName)
}

// stepFinalStatus returns the final status of the step of dag in runStatus, the
// status of a run of dag, and whether the step has one that ends its access.
func stepFinalStatus(dag *ir.DAG, runStatus *ir.DAGRunStatus, stepName string) (ir.NodeStatus, bool) {
	// The agent of an agent DAG can run an action, a step of dag.Steps, again
	// while the attempt runs, and the request comes before the worker reports
	// the new run, so the last status of an action is not final. A handler
	// runs once.
	if dag.IsAgent() && slices.ContainsFunc(dag.Steps, func(s ir.Step) bool { return s.Name == stepName }) {
		return 0, false
	}
	// A step that waits to run again keeps the status of its last execution
	// until the worker reports the new one, which is after the request.
	if node := statusNode(runStatus, stepName); node != nil && !node.RetryQueued && !nodeMayFetchSecret(node.Status) {
		return node.Status, true
	}
	return 0, false
}

// attemptMayFetchSecret reports whether an attempt with the status has no
// final status. An unknown status is final.
func attemptMayFetchSecret(s ir.Status) bool {
	switch s {
	case ir.NotStarted, ir.Queued, ir.Running, ir.Waiting:
		return true
	case ir.Failed, ir.Aborted, ir.Succeeded, ir.PartiallySucceeded, ir.Rejected:
		return false
	}
	return false
}

// nodeMayFetchSecret reports whether a step with the status has no final
// status. A step that waits for an approval can start again after a push back,
// as its attempt can. An unknown status is final.
func nodeMayFetchSecret(s ir.NodeStatus) bool {
	switch s {
	case ir.NodeNotStarted, ir.NodeRunning, ir.NodeRetrying, ir.NodeWaiting, ir.NodeOnHold:
		return true
	case ir.NodeFailed, ir.NodeAborted, ir.NodeSucceeded, ir.NodeSkipped,
		ir.NodePartiallySucceeded, ir.NodeRejected:
		return false
	}
	return false
}

// statusNode returns the node of the step or of the handler with the name.
func statusNode(runStatus *ir.DAGRunStatus, stepName string) *ir.Node {
	for _, node := range runStatus.Nodes {
		if node != nil && node.Step.Name == stepName {
			return node
		}
	}
	for _, node := range []*ir.Node{
		runStatus.OnInit, runStatus.OnSuccess, runStatus.OnFailure,
		runStatus.OnAbort, runStatus.OnExit, runStatus.OnWait,
	} {
		if node != nil && node.Step.Name == stepName {
			return node
		}
	}
	return nil
}

// stepSecretDenied returns the error of a refused request. It names the step
// and the secret and never holds a value.
func stepSecretDenied(stepName, secretName, reason string) error {
	if stepName == "" {
		return status.Error(codes.PermissionDenied, fmt.Sprintf("secret %q: %s", secretName, reason))
	}
	return status.Error(codes.PermissionDenied, fmt.Sprintf("step %q: secret %q: %s", stepName, secretName, reason))
}
