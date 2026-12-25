// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// DispatchOperation identifies the operation requested for a distributed DAG run.
type DispatchOperation int32

const (
	DispatchOperationUnspecified DispatchOperation = iota
	DispatchOperationStart
	DispatchOperationRetry
)

func (o DispatchOperation) String() string {
	switch o {
	case DispatchOperationStart:
		return "start"
	case DispatchOperationRetry:
		return "retry"
	case DispatchOperationUnspecified:
		return "unspecified"
	default:
		return fmt.Sprintf("DispatchOperation(%d)", o)
	}
}

// DispatchTask describes a DAG run request for a distributed executor.
type DispatchTask struct {
	RootDAGRunName string
	RootDAGRunID   string

	ParentDAGRunName string
	ParentDAGRunID   string

	Operation    DispatchOperation
	DAGRunID     string
	Target       string
	Definition   string
	AttemptID    string
	AttemptKey   string
	Step         string
	Params       string
	ParallelItem string
	// PassedEnv carries resolved "KEY=value" pairs the parent opted to share
	// with the child run via the step's pass_env field.
	PassedEnv []string
	// ParentSecrets holds the values of the secrets of the parent run that
	// Params, PassedEnv or PreviousStatus carry. The child masks each, and
	// its agent.run steps never get one.
	ParentSecrets  []string
	QueueName      string
	WorkerID       string
	TargetWorkerID string
	ProfileName    string
	DefinitionID   string
	TriggerActor   string
	TriggerType    ir.TriggerType

	PreviousStatus *ir.DAGRunStatus

	BaseConfig          string
	BaseConfigWorkspace *string
	Labels              string
	ScheduleTime        string
	// ScheduleWindow is the window the slot at ScheduleTime owns.
	ScheduleWindow ir.ScheduleWindow
	// Dates are the run's dates, or nil when the run resolves them as it
	// starts.
	Dates      []ir.DateValue
	SourceFile string
	// IdentityFile is DAG.IdentityFile of the DAG of SourceFile.
	IdentityFile  string `json:",omitempty"`
	SourceWorkDir string
	// Skills are the skills that the steps of Definition list, as the run
	// received them when it was admitted. The worker and the coordinator
	// take them instead of reading a skills directory.
	Skills []ir.SkillEntry `json:",omitempty"`

	WorkerSelector map[string]string
	// TargetNodes are the node names the run is narrowed to (RFC 013).
	TargetNodes []string
	// BoundNode names the worker node the run is bound to (RFC 013), which
	// TargetWorkerID names too.
	BoundNode string
	// NodeStep names the command step with nodes of Definition that the run
	// runs alone, or is empty.
	NodeStep string
	// CallPath is how a child run comes about, as its dispatcher says.
	CallPath ir.CallPath `json:",omitzero"`

	// HoldUntil is set when the task was accepted with no healthy worker
	// matching it. Until then the task waits for one to register; after it
	// the coordinator fails the run instead.
	HoldUntil time.Time
	// ExpiredReason is the run error the coordinator records when it ends
	// the wait of a pending task before a worker took it, as when the worker
	// the run is bound to is gone. Empty for a task that waits for HoldUntil.
	ExpiredReason string `json:",omitempty"`
	// NeedsConnectionTokens is set when the run's DAG declares connections,
	// so only a worker that asks for connection tokens may claim the task.
	NeedsConnectionTokens bool `json:",omitempty"`
	// ConnectionConsumers are the connection consumers the run's DAG uses,
	// so only a worker that runs each of them may claim the task.
	ConnectionConsumers []string `json:",omitempty"`
	// Starter is DAGRunLease.Starter of the lease that a claim of the task
	// gets.
	Starter *RunStarter `json:",omitempty"`

	ExternalStepRetry   bool
	IncludeDownstream   bool
	BypassPreconditions bool
	RetryPath           string
	// LiveRetry and LiveRetryActor are Live and Actor of the dagrun.RetryPath that
	// leads to the step to retry.
	LiveRetry      bool   `json:",omitempty"`
	LiveRetryActor string `json:",omitempty"`

	WorkspaceBundleDigest      string
	WorkspaceBundleSize        int64
	WorkspaceBundleDAGPath     string
	WorkspaceBundleOriginalRef string
	WorkspaceBundleResolvedRef string

	Owner      CoordinatorEndpoint
	ClaimToken string

	// Namespace is the namespace whose run the task starts or retries. Its
	// key keeps its old name, which stored tasks and older releases use.
	Namespace NamespaceScope `json:"Project,omitzero"`
	// NamespaceName is the name of Namespace, which the coordinator sets
	// for the worker's sandboxes of the run.
	NamespaceName string `json:",omitempty"`
}

// NamespaceScope addresses the runs of one namespace: those of its own DAGs, or
// those of the library DAGs that run in it. The zero value addresses the
// runs of the default namespace's own DAGs.
type NamespaceScope struct {
	// ID is the namespace's ID. It is empty for the default namespace.
	ID string `json:"id,omitempty"`
	// Library addresses the runs of the library DAGs that run in the
	// namespace.
	Library bool `json:"library,omitempty"`
}

// DAGRunStatusResult is a distributed status lookup result.
type DAGRunStatusResult struct {
	Found  bool
	Status *ir.DAGRunStatus
}

// DispatchRequest describes a distributed dispatch call.
type DispatchRequest struct {
	Task                      *DispatchTask
	AdmissionReservationToken string
}

// ErrCoordinatorUnavailable reports a call that no coordinator can serve now:
// none answered, or the one that answered asked for a retry. The state the
// call asked about is unknown, not absent.
var ErrCoordinatorUnavailable = errors.New("coordinator unavailable")

// Dispatcher defines distributed DAG run operations.
type Dispatcher interface {
	Dispatch(ctx context.Context, req DispatchRequest) error
	Cleanup(ctx context.Context) error
	// GetDAGRunStatus returns an error wrapping ErrCoordinatorUnavailable
	// when no coordinator can serve the lookup now.
	GetDAGRunStatus(ctx context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) (*DAGRunStatusResult, error)
	RequestCancel(ctx context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) error
}

// DefinitionError reports a dispatch rejected because its DAG definition
// cannot be built. Dispatching the same definition again cannot succeed.
type DefinitionError struct {
	Err error
}

func (e *DefinitionError) Error() string {
	return "invalid DAG definition: " + e.Err.Error()
}

func (e *DefinitionError) Unwrap() error {
	return e.Err
}
