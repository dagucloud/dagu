// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
)

const (
	canonicalAbortHandlerName = "onAbort"
	legacyAbortHandlerName    = "onCancel"
)

// InitialStatus creates an initial Status object for the given DAG
func InitialStatus(dag *DAG) DAGRunStatus {
	var (
		autoRetryLimit       int
		autoRetryInterval    time.Duration
		autoRetryBackoff     float64
		autoRetryMaxInterval time.Duration
		procGroup            string
		definitionID         string
	)
	if dag != nil {
		procGroup = dag.ProcGroup()
		definitionID = dag.SuspendFlagName()
		if dag.RetryPolicy != nil {
			autoRetryLimit = dag.RetryPolicy.Limit
			autoRetryInterval = dag.RetryPolicy.Interval
			autoRetryBackoff = dag.RetryPolicy.Backoff
			autoRetryMaxInterval = dag.RetryPolicy.MaxInterval
		}
	}

	return DAGRunStatus{
		Name:                 dag.Name,
		Status:               NotStarted,
		ModelUsageRecorded:   true,
		PID:                  PID(0),
		Nodes:                NewNodesFromSteps(dag.Steps),
		OnInit:               newNodeOrNil(dag.HandlerOn.Init),
		OnExit:               newNodeOrNil(dag.HandlerOn.Exit),
		OnSuccess:            newNodeOrNil(dag.HandlerOn.Success),
		OnFailure:            newNodeOrNil(dag.HandlerOn.Failure),
		OnAbort:              newNodeOrNil(dag.HandlerOn.Abort),
		OnWait:               newNodeOrNil(dag.HandlerOn.Wait),
		Params:               strings.Join(dag.Params, " "),
		ParamsList:           dag.Params,
		AutoRetryCount:       0,
		AutoRetryLimit:       autoRetryLimit,
		AutoRetryInterval:    autoRetryInterval,
		AutoRetryBackoff:     autoRetryBackoff,
		AutoRetryMaxInterval: autoRetryMaxInterval,
		ProcGroup:            procGroup,
		DefinitionID:         definitionID,
		CreatedAt:            time.Now().UnixMilli(),
		StartedAt:            stringutil.FormatTime(time.Time{}),
		FinishedAt:           stringutil.FormatTime(time.Time{}),
		Preconditions:        conditionResults(dag.Preconditions),
		Labels:               dag.Labels.Strings(),
		DAGOutputs:           dag.Outputs,
	}
}

// The condition types that tell whether a queued DAG-run can start, their
// statuses, and the reasons recorded when no worker can take the run.
const (
	DAGRunConditionRunnable    = "Runnable"
	DAGRunConditionWorkerReady = "WorkerReady"

	DAGRunConditionStatusTrue    = "True"
	DAGRunConditionStatusFalse   = "False"
	DAGRunConditionStatusUnknown = "Unknown"

	DAGRunReasonNoMatchingWorker          = "NoMatchingWorker"
	DAGRunReasonNoAvailableWorker         = "NoAvailableWorker"
	DAGRunReasonWorkerDispatchUnavailable = "WorkerDispatchUnavailable"
)

// NoMatchingWorkerConditions are the conditions a run waits under when no
// healthy worker carries the labels its selector requires. The scheduler's
// queue and the coordinator write the same pair, so a waiting run reads the
// same however it was dispatched.
func NoMatchingWorkerConditions(checkedAt time.Time) []DAGRunCondition {
	return []DAGRunCondition{
		NewDAGRunCondition(DAGRunConditionRunnable, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			"The DAG-run cannot start because no healthy worker matches the required selector.", checkedAt),
		NewDAGRunCondition(DAGRunConditionWorkerReady, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			"No healthy worker matches the required worker selector.", checkedAt),
	}
}

// NoConnectionWorkerConditions are the conditions a run of a DAG that
// declares connections waits under when its matching workers are too old to
// hand out connection tokens. The scheduler's queue and the coordinator
// write the same pair.
func NoConnectionWorkerConditions(checkedAt time.Time) []DAGRunCondition {
	return []DAGRunCondition{
		NewDAGRunCondition(DAGRunConditionRunnable, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			NoConnectionWorkerRunnableMessage, checkedAt),
		NewDAGRunCondition(DAGRunConditionWorkerReady, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			NoConnectionWorkerReadyMessage, checkedAt),
	}
}

// NoNamespaceWorkerConditions are the conditions a run of a namespace other
// than the default one waits under when every matching worker runs a Dagu
// version without namespaces. The scheduler's queue and
// the coordinator write the same pair.
func NoNamespaceWorkerConditions(checkedAt time.Time) []DAGRunCondition {
	return []DAGRunCondition{
		NewDAGRunCondition(DAGRunConditionRunnable, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			NoNamespaceWorkerRunnableMessage, checkedAt),
		NewDAGRunCondition(DAGRunConditionWorkerReady, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			NoNamespaceWorkerReadyMessage, checkedAt),
	}
}

// NoAgentRunWorkerConditions are the conditions a run of a DAG with an
// agent.run step on a model connection waits under when its matching workers
// run every other consumer of its connections but not agent.run, as a worker
// of an older release does. The scheduler's queue and the coordinator write
// the same pair.
func NoAgentRunWorkerConditions(checkedAt time.Time) []DAGRunCondition {
	return []DAGRunCondition{
		NewDAGRunCondition(DAGRunConditionRunnable, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			NoAgentRunWorkerRunnableMessage, checkedAt),
		NewDAGRunCondition(DAGRunConditionWorkerReady, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			NoAgentRunWorkerReadyMessage, checkedAt),
	}
}

// NoChatWorkerConditions are the conditions a run of a DAG with a chat step
// waits under when its matching workers run every other consumer of the DAG
// but not chat steps, as a worker of an older release does. The scheduler's
// queue and the coordinator write the same pair.
func NoChatWorkerConditions(checkedAt time.Time) []DAGRunCondition {
	return []DAGRunCondition{
		NewDAGRunCondition(DAGRunConditionRunnable, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			NoChatWorkerRunnableMessage, checkedAt),
		NewDAGRunCondition(DAGRunConditionWorkerReady, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			NoChatWorkerReadyMessage, checkedAt),
	}
}

// NoSandboxWorkerConditions are the conditions a run of a DAG with a
// sandboxed step waits under when its matching workers run every other
// consumer of the DAG but cannot run a sandbox, as a worker on a host that
// lacks what a sandbox needs, or of an older release. The scheduler's queue
// and the coordinator write the same pair.
func NoSandboxWorkerConditions(checkedAt time.Time) []DAGRunCondition {
	return []DAGRunCondition{
		NewDAGRunCondition(DAGRunConditionRunnable, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			NoSandboxWorkerRunnableMessage, checkedAt),
		NewDAGRunCondition(DAGRunConditionWorkerReady, DAGRunConditionStatusFalse, DAGRunReasonNoMatchingWorker,
			NoSandboxWorkerReadyMessage, checkedAt),
	}
}

// Messages of NoSandboxWorkerConditions.
const (
	NoSandboxWorkerRunnableMessage = `The DAG-run cannot start because it has a sandboxed step, and no healthy matching worker can run a sandbox. "dagu sandbox check" on the host of a worker tells what it lacks.`
	NoSandboxWorkerReadyMessage    = `No healthy matching worker can run a sandbox. "dagu sandbox check" on the host of a worker tells what it lacks.`
)

// Messages of NoChatWorkerConditions.
const (
	NoChatWorkerRunnableMessage = "The DAG-run cannot start because it has a chat step, and no healthy matching worker runs chat steps. Upgrade the matching workers."
	NoChatWorkerReadyMessage    = "No healthy matching worker runs chat steps. Upgrade the matching workers."
)

// Messages of NoAgentRunWorkerConditions.
const (
	NoAgentRunWorkerRunnableMessage = "The DAG-run cannot start because it has an agent.run step, and no healthy matching worker runs agent.run. Upgrade the matching workers."
	NoAgentRunWorkerReadyMessage    = "No healthy matching worker runs agent.run. Upgrade the matching workers."
)

// Messages of NoNamespaceWorkerConditions.
const (
	NoNamespaceWorkerRunnableMessage = "The DAG-run cannot start because it belongs to another namespace than the default one, and every healthy matching worker runs a Dagu version without namespaces. Upgrade the matching workers."
	NoNamespaceWorkerReadyMessage    = "No healthy matching worker runs other namespaces' runs. Upgrade the matching workers."
)

// Messages of NoConnectionWorkerConditions.
const (
	NoConnectionWorkerRunnableMessage = "The DAG-run cannot start because it declares connections, which no healthy matching worker supports. Upgrade the matching workers."
	NoConnectionWorkerReadyMessage    = "No healthy matching worker supports connections. Upgrade the matching workers."
)

// NoAvailableWorkerConditions are the conditions a run waits under when no
// healthy distributed worker exists at all.
func NoAvailableWorkerConditions(checkedAt time.Time) []DAGRunCondition {
	return []DAGRunCondition{
		NewDAGRunCondition(DAGRunConditionRunnable, DAGRunConditionStatusFalse, DAGRunReasonNoAvailableWorker,
			"The DAG-run cannot start because no healthy distributed worker is available.", checkedAt),
		NewDAGRunCondition(DAGRunConditionWorkerReady, DAGRunConditionStatusFalse, DAGRunReasonNoAvailableWorker,
			"No healthy distributed worker is available.", checkedAt),
	}
}

// DAGRunCondition describes an observed runtime condition for a DAG-run.
type DAGRunCondition struct {
	Type      string `json:"type"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
	CheckedAt string `json:"checkedAt"`
	// WorkerSelector is set on a WorkerReady condition: the labels of the
	// worker that the DAG-run waits for.
	WorkerSelector map[string]string `json:"workerSelector,omitempty"`
}

// WithWorkerSelector returns conditions with selector set on the WorkerReady
// one.
func WithWorkerSelector(conditions []DAGRunCondition, selector map[string]string) []DAGRunCondition {
	conditions = slices.Clone(conditions)
	for i := range conditions {
		if conditions[i].Type == DAGRunConditionWorkerReady {
			conditions[i].WorkerSelector = selector
		}
	}
	return conditions
}

// SameDAGRunConditions reports whether a and b tell the same, whenever each
// was checked.
func SameDAGRunConditions(a, b []DAGRunCondition) bool {
	return slices.EqualFunc(a, b, func(x, y DAGRunCondition) bool {
		return x.Type == y.Type && x.Status == y.Status && x.Reason == y.Reason && x.Message == y.Message &&
			maps.Equal(x.WorkerSelector, y.WorkerSelector)
	})
}

// WorkerWait returns the condition that tells why no worker can take the
// DAG-run of st, or nil when the DAG-run does not wait for a worker.
func (st *DAGRunStatus) WorkerWait() *DAGRunCondition {
	if !holdsConditions(st.Status) {
		return nil
	}
	for i := range st.Conditions {
		if st.Conditions[i].Type == DAGRunConditionWorkerReady && st.Conditions[i].Status == DAGRunConditionStatusFalse {
			return &st.Conditions[i]
		}
	}
	return nil
}

// NewDAGRunCondition creates a runtime condition for a DAG-run.
func NewDAGRunCondition(conditionType, status, reason, message string, checkedAt time.Time) DAGRunCondition {
	return DAGRunCondition{
		Type:      conditionType,
		Status:    status,
		Reason:    reason,
		Message:   message,
		CheckedAt: stringutil.FormatTime(checkedAt),
	}
}

// MergeDAGRunConditions merges observations into a type-keyed current-state list.
func MergeDAGRunConditions(conditions []DAGRunCondition, observations ...DAGRunCondition) []DAGRunCondition {
	merged := make([]DAGRunCondition, 0, len(conditions)+len(observations))
	for _, condition := range conditions {
		merged = upsertDAGRunCondition(merged, condition)
	}
	for _, observation := range observations {
		merged = upsertDAGRunCondition(merged, observation)
	}
	sortDAGRunConditions(merged)
	return merged
}

func upsertDAGRunCondition(conditions []DAGRunCondition, incoming DAGRunCondition) []DAGRunCondition {
	for i := range conditions {
		if conditions[i].Type != incoming.Type {
			continue
		}
		if existingDAGRunConditionIsNewer(conditions[i], incoming) {
			return conditions
		}
		conditions[i] = incoming
		return conditions
	}
	return append(conditions, incoming)
}

func existingDAGRunConditionIsNewer(existing, incoming DAGRunCondition) bool {
	existingCheckedAt, existingOK := parseDAGRunConditionCheckedAt(existing)
	incomingCheckedAt, incomingOK := parseDAGRunConditionCheckedAt(incoming)
	if existingOK && !incomingOK {
		return true
	}
	if !existingOK || !incomingOK {
		return false
	}
	return existingCheckedAt.After(incomingCheckedAt)
}

func parseDAGRunConditionCheckedAt(condition DAGRunCondition) (time.Time, bool) {
	checkedAt, err := stringutil.ParseTime(condition.CheckedAt)
	return checkedAt, err == nil && !checkedAt.IsZero()
}

func sortDAGRunConditions(conditions []DAGRunCondition) {
	sort.SliceStable(conditions, func(i, j int) bool {
		leftType := conditions[i].Type
		rightType := conditions[j].Type
		switch {
		case leftType == rightType:
			return false
		case leftType == "Runnable":
			return true
		case rightType == "Runnable":
			return false
		default:
			return leftType < rightType
		}
	})
}

// DAGRunStatus represents the complete execution state of a dag-run.
type DAGRunStatus struct {
	Root         DAGRunRef         `json:"root,omitzero"`
	Parent       DAGRunRef         `json:"parent,omitzero"`
	Name         string            `json:"name"`
	DAGRunID     string            `json:"dagRunId"`
	AttemptID    string            `json:"attemptId"`
	AttemptKey   string            `json:"attemptKey,omitempty"` // Globally unique attempt identifier
	ClaimKey     string            `json:"claimKey,omitempty"`   // Worker claim that executes this attempt
	Status       Status            `json:"status"`
	Conditions   []DAGRunCondition `json:"conditions,omitempty"`
	TriggerType  TriggerType       `json:"triggerType,omitempty"`
	TriggerActor string            `json:"triggerActor,omitempty"`
	// Resume marks a queued checkpoint resume. Retry planning honors it only
	// while the attempt is queued, so retries of finished runs reset as usual.
	Resume          bool             `json:"resume,omitempty"`
	ResumeAdmission *ResumeAdmission `json:"resumeAdmission,omitempty"`
	// Retried is the outcome that queuing a retry on this attempt replaced, so
	// a dequeue can put it back. It means nothing once the attempt has left the
	// queue.
	Retried       *RetriedOutcome        `json:"retried,omitempty"`
	WorkerID      string                 `json:"workerId,omitempty"`
	PID           PID                    `json:"pid,omitempty"`
	PIDStartedAt  int64                  `json:"pidStartedAt,omitempty"`
	Nodes         []*Node                `json:"nodes,omitempty"`
	AgentSessions []AgentSessionResource `json:"agentSessions,omitempty"`
	// ModelUsageRecorded marks a status written by an engine that records
	// each step's model usage, so a run that shows none used no model
	// rather than ran before the engine recorded it.
	ModelUsageRecorded bool   `json:"modelUsageRecorded,omitempty"`
	OnInit             *Node  `json:"onInit,omitempty"`
	OnExit             *Node  `json:"onExit,omitempty"`
	OnSuccess          *Node  `json:"onSuccess,omitempty"`
	OnFailure          *Node  `json:"onFailure,omitempty"`
	OnAbort            *Node  `json:"onAbort,omitempty"`
	OnWait             *Node  `json:"onWait,omitempty"`
	CreatedAt          int64  `json:"createdAt,omitempty"`
	QueuedAt           string `json:"queuedAt,omitempty"`
	ScheduleTime       string `json:"scheduleTime,omitempty"`
	// IntervalStart, NextScheduledAt, and ScheduleTimezone describe the
	// window the run's schedule slot owns. See ScheduleWindow.
	IntervalStart    string `json:"intervalStart,omitempty"`
	NextScheduledAt  string `json:"nextScheduledAt,omitempty"`
	ScheduleTimezone string `json:"scheduleTimezone,omitempty"`
	// Dates are the run's dates, resolved from its DAG's dates block when
	// the run was created.
	Dates []DateValue `json:"dates,omitempty"`
	// DefaultSlot reports that ScheduleTime is the default slot of a run
	// started without one, rather than a slot it named or was fired for.
	DefaultSlot bool `json:"defaultSlot,omitempty"`
	// BackfillID names the backfill that started the run. Retries keep it.
	BackfillID string `json:"backfillId,omitempty"`
	// TriggerSubject names the external subject that owns the run, such as an
	// A2A task. Later attempts keep it.
	TriggerSubject *TriggerSubject `json:"triggerSubject,omitempty"`
	// A2AContextID is the contextId of the run's A2A task: the one the client
	// sent, else the run ID. Later attempts keep it.
	A2AContextID string `json:"a2aContextId,omitempty"`
	// A2AContextKey identifies the authenticated A2A context. Later attempts keep it.
	A2AContextKey string `json:"a2aContextKey,omitempty"`
	// Incomplete marks an aborted run that nothing stopped: a retry left steps
	// aborted. Error then starts with IncompleteRunError of those steps.
	Incomplete bool `json:"incomplete,omitempty"`
	// RetryDisabled refuses any retry of the run once it is terminal.
	// Later attempts keep it.
	RetryDisabled  bool   `json:"retryDisabled,omitempty"`
	StartedAt      string `json:"startedAt,omitempty"`
	FinishedAt     string `json:"finishedAt,omitempty"`
	AutoRetryCount int    `json:"autoRetryCount,omitempty"`
	AutoRetryLimit int    `json:"autoRetryLimit,omitempty"`
	// AutoRetryInterval is stored as a duration snapshot for retry scanner decisions.
	AutoRetryInterval time.Duration `json:"autoRetryInterval,omitempty"`
	AutoRetryBackoff  float64       `json:"autoRetryBackoff,omitempty"`
	// AutoRetryMaxInterval is stored as a duration snapshot for retry scanner decisions.
	AutoRetryMaxInterval time.Duration `json:"autoRetryMaxInterval,omitempty"`
	ProcGroup            string        `json:"procGroup,omitempty"`
	DefinitionID         string        `json:"definitionId,omitempty"`
	// DefinitionDigest identifies the YAML the run ran, as DefinitionDigest
	// computes it.
	DefinitionDigest string `json:"definitionDigest,omitempty"`
	// SuspendFlagName is retained for histories written before DefinitionID was introduced.
	SuspendFlagName string   `json:"suspendFlagName,omitempty"`
	Log             string   `json:"log,omitempty"`
	WorkingDir      string   `json:"workingDir,omitempty"`
	ArchiveDir      string   `json:"archiveDir,omitempty"`
	Error           string   `json:"error,omitempty"`
	Params          string   `json:"params,omitempty"`
	ParamsList      []string `json:"paramsList,omitempty"`
	ParallelItem    string   `json:"parallelItem,omitempty"`
	BoundNode       string   `json:"boundNode,omitempty"`
	// BoundWorker names the worker node a run was started bound to, so a
	// later dispatch of the run goes to that worker or is refused, never
	// to a node that has taken the name since.
	BoundWorker string `json:"boundWorker,omitempty"`
	// CertificateID is the worker certificate that accepted the run on a
	// worker, or empty. It outlives the run's lease, so a report after the
	// run ended is checked against it.
	CertificateID      string                `json:"certificateId,omitempty"`
	ProfileName        string                `json:"profileName,omitempty"`
	ProfileResolvedAt  string                `json:"profileResolvedAt,omitempty"`
	ProfileEntries     []RuntimeProfileEntry `json:"profileEntries,omitempty"`
	NoReuse            bool                  `json:"noReuse,omitempty"`
	PendingStepRetries []PendingStepRetry    `json:"pendingStepRetries"`
	Preconditions      []ConditionResult     `json:"preconditions,omitempty"`
	Labels             []string              `json:"labels,omitempty"`
	LeaseAt            int64                 `json:"leaseAt,omitempty"` // Unix millis; stamped by coordinator on observed run liveness

	// TargetNodes narrows the run's steps with nodes to the nodes it names
	// (RFC 013 §Narrowing a run). Empty for a run that is not narrowed.
	TargetNodes []string `json:"targetNodes,omitempty"`
	// NodeList records what the steps with nodes of a narrowed run, and of
	// its dag.run child runs, did with the list, so a retry continues it. Nil
	// for a run that is not narrowed, and for a child run.
	NodeList *NodeListRecord `json:"nodeList,omitempty"`

	// Answers holds the answers to the commands sent to the run.
	Answers []CommandAnswer `json:"answers,omitempty"`

	// Ephemeral marks a run that leaves no trace: it is stored apart from the
	// history, is not listed, emits no events, and is removed after it ends.
	Ephemeral bool `json:"ephemeral,omitempty"`

	// SkipHandlers marks a selected-steps run whose selection has no graph end
	// step. The run, and every retry of it, does not call the end-of-run
	// handlers of the DAG.
	SkipHandlers bool `json:"skipHandlers,omitempty"`

	// ReusedInputs records, for each skipped step of a selected-steps run,
	// where its carried outputs come from. The order is the DAG step order.
	ReusedInputs []ReusedInput `json:"reusedInputs,omitempty"`

	// DAGOutputs is the root outputs declaration of the DAG that the run ran
	// (Spec 106), from which Results builds the results of the run.
	DAGOutputs map[string]DAGOutput `json:"dagOutputs,omitempty"`

	// SummaryWait is what the run waits for, in a status that a list builds
	// from a summary of the run without its nodes. WaitingFor returns it.
	SummaryWait *StepWait `json:"-"`
}

// CommandVerdict is what became of a command sent to a DAG-run.
type CommandVerdict string

const (
	// CommandApplied marks a command whose effect the same status holds.
	CommandApplied CommandVerdict = "applied"
	// CommandRefused marks a command that changed nothing.
	CommandRefused CommandVerdict = "refused"
)

// CommandAnswer is the answer to one command sent to a DAG-run.
type CommandAnswer struct {
	ID      string         `json:"id"`
	Verdict CommandVerdict `json:"verdict"`
	// Reason tells why the command was refused.
	Reason string `json:"reason,omitempty"`
	// Blocker names the step in the way: the later step that used the result which
	// the command would replace, or the call that cannot run again now.
	Blocker string `json:"blocker,omitempty"`
}

// FailureID names the failure of a step: its execution epoch in the attempt
// attemptID. A step that runs again gets another one.
func FailureID(attemptID string, epoch int) string {
	return fmt.Sprintf("%s.%d", attemptID, max(epoch, 1))
}

// FailureID returns the name of the failure of node, a step of the run, or ""
// when the step has not failed.
func (st *DAGRunStatus) FailureID(node *Node) string {
	if node.Status != NodeFailed {
		return ""
	}
	return FailureID(st.AttemptID, node.Epoch)
}

// NodeListRecord is what the steps with nodes of a narrowed run did with its
// node list (RFC 013 §Narrowing a run).
type NodeListRecord struct {
	// Skipped is set once the list named none of a step's matched nodes.
	Skipped bool `json:"skipped,omitempty"`
	// Ran is set once a step ran on a listed node.
	Ran bool `json:"ran,omitempty"`
}

// ReusedInputVia tells how the outputs of a skipped step reached a run.
type ReusedInputVia string

const (
	// ReusedInputViaRun marks outputs carried from a finished run named by the
	// request (outputsFromRunId, or outputsFromRuns for one step).
	ReusedInputViaRun ReusedInputVia = "run"
	// ReusedInputViaCache marks outputs that the request supplied, with the run they were captured from.
	ReusedInputViaCache ReusedInputVia = "cache"
)

// ReusedInput is the provenance of the outputs of one skipped step.
type ReusedInput struct {
	// Step is the name of the skipped step.
	Step string `json:"step"`
	// RunID is the run the outputs come from. That run may no longer exist.
	RunID string `json:"runId"`
	// CapturedAt is when the outputs were captured, in the format of the run
	// timestamps. It is empty when unknown.
	CapturedAt string `json:"capturedAt,omitempty"`
	// StartedAt and FinishedAt are the times that the step had in the run the
	// outputs come from, in the format of the run timestamps. They are empty
	// when unknown, and for outputs that a request supplied.
	StartedAt  string         `json:"startedAt,omitempty"`
	FinishedAt string         `json:"finishedAt,omitempty"`
	Via        ReusedInputVia `json:"via"`
	// Changes lists what had changed for the step since the run the outputs
	// come from, when the request consented to reuse them anyway. It is empty
	// when nothing changed.
	Changes []StepChange `json:"changes,omitempty"`
}

// ResumeAdmission identifies one checkpoint's queue publication. The publisher
// records ID when marking the run Queued, before the queue item becomes
// visible, and writes nothing further to the run's status after hand-off.
// Admitted is set by the dispatcher before dispatching or removing the item
// (or by older publishers before this change); it records acknowledgement, not
// that execution has started or succeeded, and is retained after dequeue so a
// repeated completion cannot recreate an item already accepted by a dispatcher.
type ResumeAdmission struct {
	ID       string `json:"id"`
	Admitted bool   `json:"admitted,omitempty"`
}

// RetriedOutcome is the outcome of an attempt that queuing a retry on it
// replaced. It leaves out the process that ran the attempt, which has ended,
// and the steps, which the queuing leaves as they are.
type RetriedOutcome struct {
	Status         Status            `json:"status"`
	Conditions     []DAGRunCondition `json:"conditions,omitempty"`
	TriggerType    TriggerType       `json:"triggerType,omitempty"`
	TriggerActor   string            `json:"triggerActor,omitempty"`
	WorkerID       string            `json:"workerId,omitempty"`
	QueuedAt       string            `json:"queuedAt,omitempty"`
	Incomplete     bool              `json:"incomplete,omitempty"`
	AutoRetryCount int               `json:"autoRetryCount,omitempty"`
	Error          string            `json:"error,omitempty"`
}

// KeepRetriedOutcome records in Retried what queuing a retry on st is about to
// replace.
func (st *DAGRunStatus) KeepRetriedOutcome() {
	st.Retried = &RetriedOutcome{
		Status:         st.Status,
		Conditions:     st.Conditions,
		TriggerType:    st.TriggerType,
		TriggerActor:   st.TriggerActor,
		WorkerID:       st.WorkerID,
		QueuedAt:       st.QueuedAt,
		Incomplete:     st.Incomplete,
		AutoRetryCount: st.AutoRetryCount,
		Error:          st.Error,
	}
}

// RestoreRetriedOutcome undoes the queuing of a retry on st. It changes
// nothing when Retried is not set.
func (st *DAGRunStatus) RestoreRetriedOutcome() {
	outcome := st.Retried
	if outcome == nil {
		return
	}
	st.Retried = nil
	st.Status = outcome.Status
	st.Conditions = outcome.Conditions
	st.TriggerType = outcome.TriggerType
	st.TriggerActor = outcome.TriggerActor
	st.WorkerID = outcome.WorkerID
	st.QueuedAt = outcome.QueuedAt
	st.Incomplete = outcome.Incomplete
	st.AutoRetryCount = outcome.AutoRetryCount
	st.Error = outcome.Error
	st.Resume = false
	st.ResumeAdmission = nil
}

// QueuedForAutoRetry reports whether the retry policy of the DAG, and no person,
// queued the retry on st.
func (st *DAGRunStatus) QueuedForAutoRetry() bool {
	return st.Status == Queued && st.Retried != nil && st.AutoRetryCount > st.Retried.AutoRetryCount
}

// StepChange names what changed for a step since a run that it carries
// outputs from.
type StepChange string

const (
	// StepChangeStep marks a change of the step's own definition.
	StepChangeStep StepChange = "step"
	// StepChangeDependency marks a change of a step it depends on.
	StepChangeDependency StepChange = "dependency"
	// StepChangeParams marks other resolved parameters.
	StepChangeParams StepChange = "params"
	// StepChangeProfile marks another runtime profile.
	StepChangeProfile StepChange = "profile"
	// StepChangeBaseConfig marks other values of the base config.
	StepChangeBaseConfig StepChange = "baseConfig"
	// StepChangeSettings marks a change of the DAG's definition other than its
	// steps.
	StepChangeSettings StepChange = "settings"
	// StepChangeCarried marks a step that, in the run, took outputs from a
	// changed step, or depends on a step that did.
	StepChangeCarried StepChange = "carried"
	// StepChangeUnknown marks a run whose definition cannot be compared, such
	// as one that keeps no definition.
	StepChangeUnknown StepChange = "unknown"
)

// EffectiveClaimKey returns ClaimKey, falling back to AttemptKey when no claim
// is recorded.
func (s DAGRunStatus) EffectiveClaimKey() string {
	if s.ClaimKey != "" {
		return s.ClaimKey
	}
	// TODO: Remove the AttemptKey fallback in the next major version.
	return s.AttemptKey
}

// holdsConditions reports whether a DAG-run of status can wait for something
// that its conditions tell: a queued one, and a waiting one whose resume
// finds no worker.
func holdsConditions(status Status) bool {
	return status == Queued || status == Waiting
}

// NormalizeDAGRunConditions clears the runtime conditions of a DAG-run that
// neither is queued nor waits.
func NormalizeDAGRunConditions(status *DAGRunStatus) {
	if status == nil {
		return
	}
	if holdsConditions(status.Status) {
		if len(status.Conditions) > 0 {
			status.Conditions = MergeDAGRunConditions(nil, status.Conditions...)
		}
		return
	}
	status.Conditions = nil
}

// AbortHeld shows the steps that a DAG-run left on hold as aborted once the run
// is over. They keep their hold for a retry of the run.
func AbortHeld(status *DAGRunStatus) {
	if !status.Status.IsTerminal() {
		return
	}
	for _, node := range status.Nodes {
		if node != nil && node.Status == NodeOnHold {
			node.Status = NodeAborted
		}
	}
}

// ScheduleWindow returns the window the run's schedule slot owns.
func (st *DAGRunStatus) ScheduleWindow() ScheduleWindow {
	return ScheduleWindow{
		Start:    parseWindowInstant(st.IntervalStart),
		Next:     parseWindowInstant(st.NextScheduledAt),
		Timezone: st.ScheduleTimezone,
	}
}

// NeverStarted reports whether the run ended or stopped before it started,
// as one cancelled while queued. A retry follows an attempt that ran, so a
// run whose retry was cancelled before it started did start.
func (st *DAGRunStatus) NeverStarted() bool {
	if st.TriggerType == TriggerTypeRetry {
		return false
	}
	return st.Status == NotStarted || (st.Status == Aborted && st.StartedAt == "")
}

// DAGRun returns a reference to the dag-run associated with this status
func (st *DAGRunStatus) DAGRun() DAGRunRef {
	return NewDAGRunRef(st.Name, st.DAGRunID)
}

// DAGDefinitionID returns the persisted definition identity for this run.
func (st *DAGRunStatus) DAGDefinitionID() string {
	if st == nil {
		return ""
	}
	if st.DefinitionID != "" {
		return st.DefinitionID
	}
	return st.SuspendFlagName
}

// NodesInRunOrder returns the run's step nodes together with the lifecycle
// handler nodes that were configured, ordered by when they run. Handlers that
// the DAG does not declare are omitted.
func (st *DAGRunStatus) NodesInRunOrder() []*Node {
	afterSteps := []*Node{st.OnWait, st.OnSuccess, st.OnFailure, st.OnAbort, st.OnExit}

	nodes := make([]*Node, 0, len(st.Nodes)+1+len(afterSteps))
	if st.OnInit != nil {
		nodes = append(nodes, st.OnInit)
	}
	nodes = append(nodes, st.Nodes...)
	for _, node := range afterSteps {
		if node != nil {
			nodes = append(nodes, node)
		}
	}
	return nodes
}

// WaitingFor returns the condition that a running run waits for: that of the
// step that has waited longest, once every step that works now waits for one.
// It returns nil for any other run.
func (st *DAGRunStatus) WaitingFor() *StepWait {
	// A run that ended, or whose process died, can keep a step that is
	// recorded as running.
	if st.Status != Running || st.FinishedAt != "" {
		return nil
	}
	if st.SummaryWait != nil {
		return st.SummaryWait
	}
	var longest *StepWait
	var began time.Time
	for _, node := range st.NodesInRunOrder() {
		if node.Status != NodeRunning && node.Status != NodeRetrying {
			continue
		}
		if node.WaitingFor == nil {
			return nil
		}
		since, _ := stringutil.ParseTime(node.WaitingFor.Since)
		if longest == nil || since.Before(began) {
			longest, began = node.WaitingFor, since
		}
	}
	return longest
}

// Errors returns a slice of errors for the current status
func (st *DAGRunStatus) Errors() []error {
	var errs []error
	if st.Error != "" {
		errs = append(errs, errors.New(st.Error))
	}
	for _, node := range st.Nodes {
		if node.Error != "" {
			errs = append(errs, fmt.Errorf("node %s: %s", node.Step.Name, node.Error))
		}
	}
	for _, handler := range st.handlerNodes() {
		if handler.node != nil && handler.node.Error != "" {
			errs = append(errs, fmt.Errorf("%s: %s", handler.name, handler.node.Error))
		}
	}
	return errs
}

// ErrorText returns the error message for the run: the run-level error when
// present, otherwise the errors of failed steps and lifecycle handlers as
// "step: message" lines in run order. ANSI escape sequences are removed.
func (st *DAGRunStatus) ErrorText() string {
	if st == nil {
		return ""
	}
	text := st.Error
	if strings.TrimSpace(text) == "" {
		var stepErrors []string
		for _, node := range st.NodesInRunOrder() {
			if node == nil || node.Status != NodeFailed {
				continue
			}
			if message := strings.TrimSpace(node.Error); message != "" {
				stepErrors = append(stepErrors, node.Step.Name+": "+message)
			}
		}
		text = strings.Join(stepErrors, "\n")
	}
	return stringutil.StripANSI(text)
}

// IncompleteRunError returns the error of an incomplete run, given the names of
// its aborted steps. It is empty when there are none.
func IncompleteRunError(steps []string) string {
	if len(steps) == 0 {
		return ""
	}
	return "the run is incomplete, steps not completed: " + strings.Join(steps, ", ") +
		"; to run them, retry the run, or retry a step together with its downstream steps (--downstream)"
}

// ConnectionCause returns the connections that caused a failed run: the
// connections of its failed steps, when each of them failed on a connection
// that needs attention or ran sub-DAG runs that such connections failed
// (Spec 107 §Run Records). It returns nil for any other run, including one
// that failed before its first step.
func (st *DAGRunStatus) ConnectionCause() []string {
	if st == nil || st.Status != Failed {
		return nil
	}
	var names []string
	for _, node := range st.NodesInRunOrder() {
		if node == nil || node.Status != NodeFailed {
			continue
		}
		cause := slices.Clone(node.ConnectionCause)
		if node.Connection != nil && node.Connection.Failure == ConnectionNeedsAttention {
			cause = append(cause, node.Connection.Name)
		}
		for _, conn := range node.MCPConnections {
			if conn.Failure == ConnectionNeedsAttention {
				cause = append(cause, conn.Name)
			}
		}
		if len(cause) == 0 {
			return nil
		}
		for _, name := range cause {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// pendingStepRetriesFromNodes extracts pending parent-managed step retries from
// a DAG status snapshot.
func pendingStepRetriesFromNodes(nodes []*Node) []PendingStepRetry {
	var retries []PendingStepRetry
	for _, node := range nodes {
		if retry, ok := pendingStepRetryForNode(node.Step.Name, node); ok {
			retries = append(retries, retry)
		}
	}
	return retries
}

// PendingStepRetriesFromStatus returns the persisted pending step retries when
// present and falls back to deriving them from node state for older statuses
// that predate the field.
func PendingStepRetriesFromStatus(status *DAGRunStatus) []PendingStepRetry {
	if status == nil {
		return nil
	}
	if status.PendingStepRetries != nil {
		return status.PendingStepRetries
	}

	retries := pendingStepRetriesFromNodes(status.Nodes)
	for _, handler := range status.handlerNodes() {
		stepName := handler.name
		if handler.node != nil && handler.node.Step.Name != "" {
			stepName = handler.node.Step.Name
		}
		if retry, ok := pendingStepRetryForNode(stepName, handler.node); ok {
			retries = append(retries, retry)
		}
	}
	return retries
}

// NodeByName returns the node with the specified name.
// For handlers, it matches on both the handler label (e.g., "onSuccess")
// and the step name within the handler.
func (st *DAGRunStatus) NodeByName(name string) (*Node, error) {
	name = normalizeAbortHandlerLookup(name)
	for _, node := range st.Nodes {
		if node.Step.Name == name {
			return node, nil
		}
	}
	for _, handler := range st.handlerNodes() {
		if handler.node != nil {
			// Match on handler label (e.g., "onSuccess") or step name
			if handler.name == name || handler.node.Step.Name == name {
				return handler.node, nil
			}
		}
	}
	return nil, fmt.Errorf("node %s not found", name)
}

// StoredStatus returns the status as a status file stores it: each node keeps
// an output repeated under its other output fields once. Reading it back with
// StatusFromJSON restores every field. The status passed in is not changed.
func StoredStatus(st DAGRunStatus) DAGRunStatus {
	stored := st
	if st.Nodes != nil {
		stored.Nodes = make([]*Node, len(st.Nodes))
		for i, node := range st.Nodes {
			stored.Nodes[i] = storedNode(node)
		}
	}
	stored.OnInit = storedNode(st.OnInit)
	stored.OnExit = storedNode(st.OnExit)
	stored.OnSuccess = storedNode(st.OnSuccess)
	stored.OnFailure = storedNode(st.OnFailure)
	stored.OnAbort = storedNode(st.OnAbort)
	stored.OnWait = storedNode(st.OnWait)
	return stored
}

// StatusFromJSON deserializes a JSON string into a Status object
func StatusFromJSON(s string) (*DAGRunStatus, error) {
	var status DAGRunStatus
	if err := json.Unmarshal([]byte(s), &status); err != nil {
		return nil, err
	}
	return &status, nil
}

// UnmarshalJSON keeps legacy onCancel and tags status files readable while
// normalizing canonical handler/metadata names in memory.
func (st *DAGRunStatus) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	_, hasLabels := raw["labels"]

	type alias DAGRunStatus
	aux := struct {
		alias
		OnCancel       *Node    `json:"onCancel,omitempty"`
		DeprecatedTags []string `json:"tags,omitempty"`
	}{}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	*st = DAGRunStatus(aux.alias)
	if !hasLabels && len(aux.DeprecatedTags) > 0 {
		st.Labels = aux.DeprecatedTags
	}
	if st.OnAbort == nil {
		st.OnAbort = aux.OnCancel
	}
	normalizeAbortHandlerNode(st.OnAbort)
	return nil
}

// PID represents a process ID for a running dag-run
type PID int

// String returns the string representation of the PID, or an empty string if 0
func (p PID) String() string {
	if p <= 0 {
		return ""
	}
	return fmt.Sprintf("%d", p)
}

// handlerNode pairs a handler node with its name for iteration
type handlerNode struct {
	name string
	node *Node
}

// handlerNodes returns all handler nodes for iteration
func (st *DAGRunStatus) handlerNodes() []handlerNode {
	return []handlerNode{
		{"onInit", st.OnInit},
		{"onExit", st.OnExit},
		{"onSuccess", st.OnSuccess},
		{"onFailure", st.OnFailure},
		{canonicalAbortHandlerName, st.OnAbort},
		{"onWait", st.OnWait},
	}
}

// HasUnsettledFailure reports whether any failed or aborted node in the run
// recorded an unsettled failure. Automatic DAG-level retries skip such runs so
// an unconfirmed action or a rejected child run is not repeated unless a person
// asks for it.
func (st *DAGRunStatus) HasUnsettledFailure() bool {
	if st == nil {
		return false
	}
	if slices.ContainsFunc(st.Nodes, isUnsettledFailureNode) {
		return true
	}
	for _, h := range st.handlerNodes() {
		if isUnsettledFailureNode(h.node) {
			return true
		}
	}
	return false
}

// AwaitsAutoRetry reports whether the failed run has DAG-level automatic
// retries left that will still run: a run with an unsettled failure has
// none, whatever its retry count.
func (st *DAGRunStatus) AwaitsAutoRetry() bool {
	return st != nil && st.Status == Failed &&
		st.AutoRetryCount < st.AutoRetryLimit && !st.HasUnsettledFailure()
}

func isUnsettledFailureNode(node *Node) bool {
	return node != nil && node.Unsettled && (node.Status == NodeFailed || node.Status == NodeAborted)
}

func normalizeAbortHandlerLookup(name string) string {
	if name == legacyAbortHandlerName {
		return canonicalAbortHandlerName
	}
	return name
}

func normalizeAbortHandlerNode(node *Node) {
	if node == nil {
		return
	}
	if node.Step.Name == "" || node.Step.Name == legacyAbortHandlerName {
		node.Step.Name = canonicalAbortHandlerName
	}
}

func pendingStepRetryForNode(stepName string, node *Node) (PendingStepRetry, bool) {
	if node == nil || node.Status != NodeRetrying || stepName == "" {
		return PendingStepRetry{}, false
	}

	interval := CalculateBackoffInterval(
		node.Step.RetryPolicy.Interval,
		node.Step.RetryPolicy.Backoff,
		node.Step.RetryPolicy.MaxInterval,
		node.RetryCount-1,
	)
	return PendingStepRetry{
		StepName: stepName,
		Interval: interval,
	}, true
}

// DefinitionDigest identifies a DAG's YAML: two runs of the same YAML have
// the same digest. It is empty for no YAML.
func DefinitionDigest(yaml []byte) string {
	if len(yaml) == 0 {
		return ""
	}
	sum := sha256.Sum256(yaml)
	return hex.EncodeToString(sum[:8])
}

// TriggerSubject identifies the external subject a run was started for.
type TriggerSubject struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}
