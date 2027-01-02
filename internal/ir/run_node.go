// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"github.com/dagucloud/dagu/v3/internal/cmn/collections"
)

// PushBackEntry records one push-back event for a step approval cycle.
type PushBackEntry struct {
	Iteration int               `json:"iteration"`
	By        string            `json:"by,omitempty"`
	ByID      string            `json:"byId,omitempty"`
	At        string            `json:"at,omitempty"`
	Inputs    map[string]string `json:"inputs,omitempty"`
	// Step names the step that requested the push-back.
	Step string `json:"step,omitempty"`
	// HumanTask reports that a human task requested the push-back. Its inputs
	// hold only declared feedback properties and reach every rewound step.
	HumanTask bool `json:"humanTask,omitempty"`
}

// NodeStatusDetail identifies an independently tracked execution within a node.
type NodeStatusDetail struct {
	Label  string     `json:"label"`
	Status NodeStatus `json:"status"`
}

// BuildDecision records how an build node was satisfied.
type BuildDecision string

const (
	BuildDecisionNone     BuildDecision = "none"
	BuildDecisionAlways   BuildDecision = "always"
	BuildDecisionExecute  BuildDecision = "execute"
	BuildDecisionReuse    BuildDecision = "reuse"
	BuildDecisionDeferred BuildDecision = "deferred"
)

// BuildPhase records the latest build lifecycle phase.
type BuildPhase string

const (
	BuildPhasePrecondition BuildPhase = "precondition"
	BuildPhaseEvaluate     BuildPhase = "evaluate"
	BuildPhaseExecute      BuildPhase = "execute"
	BuildPhaseVerify       BuildPhase = "verify"
	BuildPhaseCommit       BuildPhase = "commit"
	BuildPhaseComplete     BuildPhase = "complete"
)

// BuildReason is a stable machine-readable explanation of a decision.
type BuildReason string

const (
	BuildReasonIneligible                  BuildReason = "ineligible"
	BuildReasonStoreUnavailable            BuildReason = "store_unavailable"
	BuildReasonEvaluationFailed            BuildReason = "evaluation_failed"
	BuildReasonCancelledBeforeDecision     BuildReason = "cancelled_before_decision"
	BuildReasonRecoveryFailed              BuildReason = "recovery_failed"
	BuildReasonUpstreamWouldExecute        BuildReason = "upstream_would_execute"
	BuildReasonInputMissing                BuildReason = "input_missing"
	BuildReasonControlDependencyRan        BuildReason = "control_dependency_ran"
	BuildReasonReuseDisabled               BuildReason = "reuse_disabled"
	BuildReasonManifestMissing             BuildReason = "manifest_missing"
	BuildReasonRecipeChanged               BuildReason = "recipe_changed"
	BuildReasonInputChanged                BuildReason = "input_changed"
	BuildReasonOutputMissing               BuildReason = "output_missing"
	BuildReasonOutputChanged               BuildReason = "output_changed"
	BuildReasonMatched                     BuildReason = "matched"
	BuildReasonInputChangedDuringExecution BuildReason = "input_changed_during_execution"
	BuildReasonPreconditionError           BuildReason = "precondition_error"
	BuildReasonPreconditionNotMet          BuildReason = "precondition_not_met"
)

// BuildExecution explains how an build node was satisfied.
type BuildExecution struct {
	Decision           BuildDecision `json:"decision"`
	Phase              BuildPhase    `json:"phase"`
	Reason             BuildReason   `json:"reason"`
	Detail             string        `json:"detail,omitempty"`
	Fingerprint        string        `json:"fingerprint,omitempty"`
	MaterializationKey string        `json:"materializationKey,omitempty"`
	ProducerRun        DAGRunRef     `json:"producerRun,omitzero"`
	ProducerAttemptID  string        `json:"producerAttemptId,omitempty"`
}

// Node represents a DAG step with its execution state for persistence
type Node struct {
	Step                Step              `json:"step,omitzero"`
	PreconditionResults []ConditionResult `json:"-"`
	Stdout              string            `json:"stdout"` // standard output log file path
	Stderr              string            `json:"stderr"` // standard error log file path
	WorkingDir          string            `json:"workingDir,omitempty"`
	StartedAt           string            `json:"startedAt"`
	FinishedAt          string            `json:"finishedAt"`
	Status              NodeStatus        `json:"status"`
	RetriedAt           string            `json:"retriedAt,omitempty"`
	RetryCount          int               `json:"retryCount,omitempty"`
	// Epoch is the number of the step's current execution in its attempt, when a
	// person ran the step again while the run was running, and 0 otherwise.
	Epoch int `json:"epoch,omitempty"`
	// RetryQueued reports that the step has ended and waits for a slot to run
	// again.
	RetryQueued bool `json:"retryQueued,omitempty"`
	// Hold keeps the step from starting until a person releases or retries it.
	// The step waits once the run reaches it. Every other retry keeps the hold.
	Hold           *StepHold `json:"hold,omitempty"`
	DoneCount      int       `json:"doneCount,omitempty"`
	Repeated       bool      `json:"repeated,omitempty"`   // indicates if the node has been repeated
	Continuous     bool      `json:"continuous,omitempty"` // the step repeats without a limit (spec 083)
	SkippedByRetry bool      `json:"skippedByRetry,omitempty"`
	Error          string    `json:"error,omitempty"`
	// Unsettled records that the node failed after an attempt that may have
	// changed something outside Dagu without confirming it, or because a person
	// rejected its child run, so automatic retries skip the run while manual
	// retries remain available.
	Unsettled        bool                 `json:"unsettled,omitempty"`
	StatusDetails    []NodeStatusDetail   `json:"statusDetails,omitempty"`
	Build            *BuildExecution      `json:"build,omitempty"`
	SubRuns          []SubDAGRun          `json:"children,omitempty"`
	SubRunsRepeated  []SubDAGRun          `json:"childrenRepeated,omitempty"` // repeated sub DAG runs
	OutputVariables  *collections.SyncMap `json:"outputVariables,omitempty"`
	OutputValue      *string              `json:"outputValue,omitempty"`
	OutputsValue     *string              `json:"outputsValue,omitempty"`
	StepOutputsValue *string              `json:"stepOutputsValue,omitempty"`
	// MaskedOutputs records which of the outputs above secret masking changed,
	// so a retry does not feed the masked text to a step as if it were the value.
	MaskedOutputs  *MaskedOutputs  `json:"maskedOutputs,omitempty"`
	HumanTaskInput json.RawMessage `json:"humanTaskInput,omitempty"`
	// AgentState stores the goal progress of an agent DAG's agent
	// step, so a suspended run resumes with its task list intact.
	AgentState json.RawMessage `json:"agentState,omitempty"`
	// SkippedByNodeList marks a step with nodes that the run's node list left
	// with no node. Like SkippedByRetry, it does not block later steps.
	SkippedByNodeList bool `json:"skippedByNodeList,omitempty"`
	// NotRoutedBy names the routers that did not route the skipped step
	// (Spec 040).
	NotRoutedBy []string `json:"notRoutedBy,omitempty"`
	// RetryNodeRunsDir is the directory of the node run records whose nodes
	// a retry of this step with nodes keeps: those of the step's latest
	// attempt that recorded its nodes (RFC 013 §Retry).
	RetryNodeRunsDir string `json:"retryNodeRunsDir,omitempty"`
	// RetryNodeNamesOnly marks records of RetryNodeRunsDir whose child runs a
	// retry of an earlier step replaced. A retry of this step takes only the
	// names of their nodes.
	RetryNodeNamesOnly bool `json:"retryNodeNamesOnly,omitempty"`
	// ContinueOnMatched records whether the failed node matched the exit_code
	// or output conditions of its step's continue_on. A later attempt that keeps
	// the node has neither its exit code nor, on another host, its log.
	ContinueOnMatched *bool `json:"continueOnMatched,omitempty"`
	// ToolProgress is the live state of the latest tool calls of an
	// A2A-triggered ACP step. It is cleared when the step ends and is never
	// restored into a new attempt, whose process holds none of those calls.
	ToolProgress []ToolProgress `json:"toolProgress,omitempty"`
	// WaitingFor is set while the step waits for a condition of its wait_for
	// before an attempt, and never restored into a new attempt.
	WaitingFor *StepWait `json:"waitingFor,omitempty"`
	// HumanTaskCompletedBy records who completed this human task.
	HumanTaskCompletedBy string `json:"humanTaskCompletedBy,omitempty"`
	// HumanTaskCompletedByID records the subject ID that completed this human task.
	HumanTaskCompletedByID string `json:"humanTaskCompletedById,omitempty"`
	// ApprovedAt records when this wait step was approved
	ApprovedAt string `json:"approvedAt,omitempty"`
	// ApprovalInputs stores key-value parameters provided during approval
	ApprovalInputs map[string]string `json:"approvalInputs,omitempty"`
	// ApprovedBy records who approved this wait step (username)
	ApprovedBy string `json:"approvedBy,omitempty"`
	// ApprovedByID records the subject ID that approved this wait step.
	ApprovedByID string `json:"approvedById,omitempty"`
	// RejectedAt records when this wait step was rejected
	RejectedAt string `json:"rejectedAt,omitempty"`
	// RejectedBy records who rejected this wait step (username)
	RejectedBy string `json:"rejectedBy,omitempty"`
	// RejectedByID records the subject ID that rejected this wait step.
	RejectedByID string `json:"rejectedById,omitempty"`
	// RejectionReason stores the optional reason for rejection
	RejectionReason string `json:"rejectionReason,omitempty"`
	// ApprovalIteration tracks how many times this step has been pushed back.
	ApprovalIteration int `json:"approvalIteration,omitempty"`
	// PushBackInputs stores the declared inputs of the last push-back.
	// These are injected as environment variables when the step re-executes.
	// PushBackHistory has all its inputs.
	PushBackInputs map[string]string `json:"pushBackInputs,omitempty"`
	// PushBackHistory stores the chronological push-back inputs for this step.
	PushBackHistory []PushBackEntry `json:"pushBackHistory,omitempty"`
	// PushBackPreviousStdout stores the stdout log path from the execution that
	// was reset by the latest push-back.
	PushBackPreviousStdout string `json:"pushBackPreviousStdout,omitempty"`
	// ReplacedSubRuns is set by each push-back that resets the step, and by each
	// retry of an earlier step that runs it again. Nil means that the step goes
	// on with the child runs that it has.
	ReplacedSubRuns *ReplacedSubRuns `json:"replacedChildren,omitempty"`
	// Chat is the state of a chat step between its turns.
	Chat *NodeChat `json:"chat,omitempty"`
	// ChatMessages stores the session messages for chat/LLM steps.
	// This field is populated during execution and synced via status updates
	// from workers.
	ChatMessages []LLMMessage `json:"chatMessages,omitempty"`
	// ToolDefinitions stores the tool definitions that were available to the LLM.
	// This enables debugging visibility into what tools and schemas were sent.
	ToolDefinitions []ToolDefinition `json:"toolDefinitions,omitempty"`
	// SkillDefinitions stores the skills that the effective catalog offered to
	// the LLM.
	SkillDefinitions []SkillDefinition `json:"skillDefinitions,omitempty"`
	// AgentSession stores managed coding-agent state for display and durable resume.
	AgentSession *AgentSession `json:"agentSession,omitempty"`
	// ModelUsage is what the step's calls to models used, over every attempt
	// of the step in this run.
	ModelUsage *StepModelUsage `json:"modelUsage,omitempty"`
	// Connection is the connection the step's latest attempt used.
	Connection *NodeConnection `json:"connection,omitempty"`
	// Identities are the workload identities of the step's latest attempt
	// that got a token.
	Identities []NodeIdentity `json:"identities,omitempty"`
	// ConnectionCause names the connections that caused the failure of the
	// sub-DAG runs of the step's latest attempt, when each failed run had
	// one, as DAGRunStatus.ConnectionCause gives it.
	ConnectionCause []string `json:"connectionCause,omitempty"`
	// MCPConnections are the connections of the step's mcp_servers in its
	// latest attempt, in the order of mcp_servers.
	MCPConnections []NodeMCPConnection `json:"mcpConnections,omitempty"`
	// MCPCalls counts the calls of the MCP gateway in the step's latest
	// attempt, refused calls included.
	MCPCalls int `json:"mcpCalls,omitempty"`
	// MCPRefused counts the calls of the latest attempt that the MCP
	// gateway did not send to a server.
	MCPRefused int `json:"mcpRefused,omitempty"`
	// Sandbox is the sandbox of the step's latest attempt (Spec 117).
	Sandbox *NodeSandbox `json:"sandbox,omitempty"`
	// StdoutStart and StderrStart are the sizes of Stdout and Stderr when the
	// latest execution started, in the status of the process that ran it. A
	// stored status does not hold them.
	StdoutStart int64 `json:"-"`
	StderrStart int64 `json:"-"`

	// outputsValueFrom and stepOutputsValueFrom name the output field whose
	// value a stored node repeats, so a status file holds that value once.
	// Only StoredStatus sets them; reading a node restores the value.
	outputsValueFrom     string
	stepOutputsValueFrom string
}

// ReplacedSubRuns tells that a push-back, or a retry of an earlier step, made a
// step start its child runs over.
type ReplacedSubRuns struct {
	// Iteration is the push-back iteration that the current child runs of the
	// step belong to. It is part of their IDs, with Restarts, so they are new
	// runs, which a retry within the iteration finds again.
	Iteration int `json:"iteration"`
	// Restarts counts the retries of earlier steps since that push-back that
	// started the child runs over. They are not push-backs, so Iteration does not
	// count them.
	Restarts int `json:"restarts,omitempty"`
	// SubRuns are the child runs that were replaced, oldest first.
	SubRuns []SubDAGRun `json:"children,omitempty"`
}

// EarlierSubRuns returns the child runs of the earlier executions of the step:
// those that push-backs and retries of earlier steps replaced, then those of its
// repeats.
func (n *Node) EarlierSubRuns() []SubDAGRun {
	if n.ReplacedSubRuns == nil {
		return n.SubRunsRepeated
	}
	return slices.Concat(n.ReplacedSubRuns.SubRuns, n.SubRunsRepeated)
}

// StepHold tells who put a step on hold, and when.
type StepHold struct {
	By string `json:"by,omitempty"`
	At string `json:"at"`
}

// NodeConnection is the connection a step used (Spec 107 §Run Records).
type NodeConnection struct {
	Name string `json:"name"`
	// Account is the account the connection acts as, such as an email
	// address. It is empty before the connection's first connect.
	Account string `json:"account,omitempty"`
	// Failure is set when the latest token request of the step's attempt
	// failed because the connection could hand out no token.
	Failure ConnectionFailure `json:"failure,omitempty"`
}

// Clone returns a copy of c.
func (c *NodeConnection) Clone() *NodeConnection {
	if c == nil {
		return nil
	}
	clone := *c
	return &clone
}

// NodeSandbox is what the details of a step show of the sandbox of its
// attempt (Spec 117, "UI and REST API").
type NodeSandbox struct {
	// Name is the name of the sandbox, or empty for a sandbox of the run.
	Name string `json:"name,omitempty"`
	// Image is the image that the sandbox was made from, or, before the
	// sandbox opened, the image that the step asked for.
	Image string `json:"image,omitempty"`
	// Digest is the digest of the image, once the sandbox opened.
	Digest string `json:"digest,omitempty"`
	// Refused holds the destinations that the sandbox refused, as host:port,
	// as many as the step's log names.
	Refused []string `json:"refused,omitempty"`
	// AllowedBy maps a refused destination to the entry of the key network
	// that allows it. A destination that no entry allows has none.
	AllowedBy map[string]string `json:"allowedBy,omitempty"`
	// Limits names each limit that the sandbox reached: memory or disk.
	Limits []string `json:"limits,omitempty"`
	// NotSignedIn names each agent CLI that said that it has no sign-in and
	// no key, which a person signs in for the namespace on the host of the
	// sandbox.
	NotSignedIn []string `json:"notSignedIn,omitempty"`
}

// Clone returns a copy of s.
func (s *NodeSandbox) Clone() *NodeSandbox {
	if s == nil {
		return nil
	}
	clone := *s
	clone.Refused = slices.Clone(s.Refused)
	clone.AllowedBy = maps.Clone(s.AllowedBy)
	clone.Limits = slices.Clone(s.Limits)
	clone.NotSignedIn = slices.Clone(s.NotSignedIn)
	return &clone
}

// MaskNodeSandbox returns a copy of s with mask applied to the text that
// the step evaluated, which can hold a secret: the name, the image, and the
// refused destinations. A destination keeps its entry only where mask
// changes neither: the entry goes into the YAML as it is, and one taken from
// a destination that holds a secret can hold a part of it.
func MaskNodeSandbox(s *NodeSandbox, mask func(string) string) *NodeSandbox {
	if s == nil {
		return nil
	}
	masked := s.Clone()
	masked.Name = mask(masked.Name)
	masked.Image = mask(masked.Image)
	for i := range masked.Refused {
		masked.Refused[i] = mask(masked.Refused[i])
	}
	clear(masked.AllowedBy)
	for destination, entry := range s.AllowedBy {
		if mask(destination) == destination && mask(entry) == entry {
			masked.AllowedBy[destination] = entry
		}
	}
	return masked
}

// NodeIdentity is a workload identity that a step used (Spec 116 §Run
// Records). It holds no token.
type NodeIdentity struct {
	Provider IdentityProvider `json:"provider"`
	// Target is what accepts the tokens, as IdentityTarget.Name gives it.
	Target string `json:"target"`
	// Subject is the sub of the tokens.
	Subject string `json:"sub"`
	// TokenID is the jti of the first token.
	TokenID string `json:"jti"`
	// Tokens counts the tokens minted for the attempt.
	Tokens int `json:"tokens"`
}

// NodeMCPConnection is a connection of a step's mcp_servers (Spec 107
// §Run Records).
type NodeMCPConnection struct {
	Name string `json:"name"`
	// Account is the account the connection acts as, such as an email
	// address. It is empty when unknown.
	Account string `json:"account,omitempty"`
	// LastOutcome is the outcome of the latest call to the connection in
	// the attempt, ok or an error of Spec 095, and empty before a call.
	LastOutcome string `json:"lastOutcome,omitempty"`
	// Failure is set when the attempt failed at its start because the
	// connection could hand out no credential.
	Failure ConnectionFailure `json:"failure,omitempty"`
}

// ConnectionFailure is why a connection handed a step no token. Either
// value needs the connection connected again.
type ConnectionFailure string

const (
	// ConnectionReconnectRequired is a connection that was never connected,
	// or that has no refresh token.
	ConnectionReconnectRequired ConnectionFailure = "reconnect_required"
	// ConnectionNeedsAttention is a connection that needs reconnecting or
	// whose app is invalid: the states that send connection.needs_attention.
	ConnectionNeedsAttention ConnectionFailure = "needs_attention"
)

// MaskedOutputs names the outputs of a node whose stored text secret masking
// changed, by how a step reads them. The original text is not stored, so a run
// that restores the node cannot use these outputs.
type MaskedOutputs struct {
	// Variables are the output variables changed, read as ${NAME}.
	Variables []string `json:"variables,omitempty"`
	// Published are the published outputs changed, read as
	// ${steps.<id>.outputs.<name>}.
	Published []string `json:"published,omitempty"`
	// AllPublished is set when the published names cannot be trusted, because
	// masking changed an output name or masked the outputs as text.
	AllPublished bool `json:"allPublished,omitempty"`
	// Captured is set when the captured output changed, read as ${<id>.output}
	// or ${<id>.outputs...}.
	Captured bool `json:"captured,omitempty"`
}

// HasVariable reports whether the output variable is masked.
func (m *MaskedOutputs) HasVariable(name string) bool {
	return m != nil && slices.Contains(m.Variables, name)
}

// HasCaptured reports whether the captured output is masked.
func (m *MaskedOutputs) HasCaptured() bool {
	return m != nil && m.Captured
}

// HasPublished reports whether the published output is masked. Every name is
// masked when the published names cannot be trusted.
func (m *MaskedOutputs) HasPublished(name string) bool {
	return m != nil && (m.AllPublished || slices.Contains(m.Published, name))
}

// Clone returns a copy of m.
func (m *MaskedOutputs) Clone() *MaskedOutputs {
	if m == nil {
		return nil
	}
	clone := *m
	clone.Variables = slices.Clone(m.Variables)
	clone.Published = slices.Clone(m.Published)
	return &clone
}

// The output fields a stored node's other output fields may repeat.
const (
	outputValueField  = "outputValue"
	outputsValueField = "outputsValue"
)

type nodeJSON Node

// presentRawJSON returns the first candidate that carries a value, or nil when
// none does. A literal JSON null counts as absent, so a field written as null
// neither masks a later candidate nor reaches callers that test for emptiness.
func presentRawJSON(candidates ...json.RawMessage) json.RawMessage {
	for _, raw := range candidates {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			return raw
		}
	}
	return nil
}

// MarshalJSON keeps runtime condition results inside the persisted step object.
func (n Node) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Step stepSnapshot `json:"step,omitzero"`
		nodeJSON
		OutputsValueFrom     string `json:"outputsValueFrom,omitempty"`
		StepOutputsValueFrom string `json:"stepOutputsValueFrom,omitempty"`
	}{
		Step:                 newStepSnapshot(n.Step, n.PreconditionResults),
		nodeJSON:             nodeJSON(n),
		OutputsValueFrom:     n.outputsValueFrom,
		StepOutputsValueFrom: n.stepOutputsValueFrom,
	})
}

// UnmarshalJSON restores the step definition and its runtime condition results,
// and keeps agent state written under its legacy name readable.
func (n *Node) UnmarshalJSON(data []byte) error {
	var decoded nodeJSON
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var runtimeState struct {
		Step struct {
			Preconditions []ConditionResult `json:"preconditions"`
		} `json:"step"`
		LegacyAgentState     json.RawMessage `json:"controllerState"`
		OutputsValueFrom     string          `json:"outputsValueFrom"`
		StepOutputsValueFrom string          `json:"stepOutputsValueFrom"`
	}
	if err := json.Unmarshal(data, &runtimeState); err != nil {
		return err
	}
	*n = Node(decoded)
	n.AgentState = presentRawJSON(n.AgentState, runtimeState.LegacyAgentState)
	// A stored node keeps a repeated output once; the fields that repeat it
	// get it back. OutputsValue is restored first, as StepOutputsValue may
	// repeat it.
	if n.OutputsValue == nil {
		n.OutputsValue = n.storedOutput(runtimeState.OutputsValueFrom)
	}
	if n.StepOutputsValue == nil {
		n.StepOutputsValue = n.storedOutput(runtimeState.StepOutputsValueFrom)
	}
	n.PreconditionResults = slices.Clone(runtimeState.Step.Preconditions)
	if n.PreconditionResults != nil {
		n.Step = newStepSnapshot(n.Step, n.PreconditionResults).definition()
	}
	return nil
}

// storedOutput returns a copy of the output field a stored node names, or nil
// when it names none.
func (n *Node) storedOutput(field string) *string {
	var value *string
	switch field {
	case outputValueField:
		value = n.OutputValue
	case outputsValueField:
		value = n.OutputsValue
	}
	if value == nil {
		return nil
	}
	stored := *value
	return &stored
}

// storedNode returns the node as a status file stores it: an output field
// that repeats another one's value names that field instead of holding the
// value again. A step's outputs usually fill all three fields with the same
// text, so a large output would otherwise be written three times per line.
func storedNode(n *Node) *Node {
	if n == nil {
		return nil
	}
	stored := *n
	if sameOutput(n.OutputsValue, n.OutputValue) {
		stored.OutputsValue, stored.outputsValueFrom = nil, outputValueField
	}
	switch {
	case sameOutput(n.StepOutputsValue, n.OutputValue):
		stored.StepOutputsValue, stored.stepOutputsValueFrom = nil, outputValueField
	case sameOutput(n.StepOutputsValue, n.OutputsValue):
		stored.StepOutputsValue, stored.stepOutputsValueFrom = nil, outputsValueField
	}
	return &stored
}

// sameOutput reports whether two set output fields hold the same text.
func sameOutput(value, other *string) bool {
	return value != nil && other != nil && *value == *other
}

// SubDAGRun represents a sub DAG run associated with a node
type SubDAGRun struct {
	DAGRunID     string `json:"dagRunId,omitempty"`
	Params       string `json:"params,omitempty"`
	ParallelItem string `json:"parallelItem,omitempty"`
	// Node names the inventory node the child run is bound to (RFC 013).
	Node string `json:"node,omitempty"`
	// DAGName is the name of the executed sub-DAG.
	// For chat tool calls, this is the tool DAG name.
	// This field enables UI drill-down when step.call is not set.
	DAGName string `json:"dagName,omitempty"`
}

// NewNodesFromSteps converts a list of DAG steps to persistence Node objects.
func NewNodesFromSteps(steps []Step) []*Node {
	var ret []*Node
	for _, s := range steps {
		ret = append(ret, NewNodeFromStep(s))
	}
	return ret
}

// NewNodeFromStep creates a new Node with default status values for the given step.
func NewNodeFromStep(step Step) *Node {
	return &Node{
		Step:                step,
		PreconditionResults: conditionResults(step.Preconditions),
		StartedAt:           "-",
		FinishedAt:          "-",
		Status:              NodeNotStarted,
	}
}

// newNodeOrNil creates a Node from a Step or returns nil if the step is nil.
func newNodeOrNil(s *Step) *Node {
	if s == nil {
		return nil
	}
	return NewNodeFromStep(*s)
}
