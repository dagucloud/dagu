// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/collections"
	"github.com/dagucloud/dagu/v3/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

// Data is a thread-safe wrapper around NodeData.
type Data struct {
	mu    sync.RWMutex
	inner NodeData
	// chatOutputs holds the outputs of the last reply of a chat step while a
	// new turn runs: a failed turn after which the chat goes on restores
	// them, and a turn that succeeds replaces them whole.
	chatOutputs *nodeOutputs
	// unsettledRetry tells that the step runs again after an unsettled failure,
	// which no automatic retry follows.
	unsettledRetry bool
}

// nodeOutputs are the output fields of the state of a node.
type nodeOutputs struct {
	variables                   *collections.SyncMap
	value, outputs, stepOutputs *string
	masked                      *ir.MaskedOutputs
}

func (s *NodeState) outputs() nodeOutputs {
	return nodeOutputs{s.OutputVariables, s.OutputValue, s.OutputsValue, s.StepOutputsValue, s.MaskedOutputs}
}

func (s *NodeState) setOutputs(o nodeOutputs) {
	s.OutputVariables, s.OutputValue, s.OutputsValue, s.StepOutputsValue, s.MaskedOutputs = o.variables, o.value, o.outputs, o.stepOutputs, o.masked
}

// NodeData represents the data of a node.
type NodeData struct {
	Step  ir.Step
	State NodeState
}

type NodeState struct {
	// Status represents the state of the node.
	Status ir.NodeStatus
	// Stdout is the log file path from the node.
	Stdout string
	// Stderr is the log file path for the error log (stderr).
	Stderr string
	// StdoutStart and StderrStart are the sizes of the Stdout and Stderr logs
	// when the latest execution started, where its output begins. They are
	// kept in memory only.
	StdoutStart int64
	StderrStart int64
	// WorkingDir is the effective working directory used for this node execution.
	WorkingDir string
	// StepOutputFile is the DAGU_OUTPUT_FILE path for the current step attempt.
	StepOutputFile string
	// StartedAt is the time when the node started.
	StartedAt time.Time
	// FinishedAt is the time when the node finished.
	FinishedAt time.Time
	// RetryCount is the number of retries happened based on the retry policy.
	RetryCount int
	// Epoch is the number of the node's execution in the attempt once the node
	// ran again on request, and 0 before.
	Epoch int
	// RetryQueued reports that the node has ended and waits to run again.
	RetryQueued bool
	// Hold keeps the node from starting until a person releases or retries it.
	Hold *ir.StepHold
	// RetriedAt is the time when the node was retried last time.
	RetriedAt time.Time
	// DoneCount is the number of times the node was executed.
	DoneCount int
	// Repeated is true if the node is a repeated step.
	// This is used to generate unique run IDs for repeated steps in case the node
	// runs nested DAGs.
	Repeated bool
	// Continuous is true for a step that repeats without a limit.
	Continuous bool
	// SkippedByRetry marks a skipped node that should not block downstream
	// execution during a retry. Edit-and-retry uses this to preserve outputs;
	// include-downstream step retry uses it for preserved skipped join prerequisites.
	SkippedByRetry bool
	// SkippedByNodeList marks a step with nodes that the run's node list
	// left with no node. It does not block downstream steps either.
	SkippedByNodeList bool
	// NotRoutedBy names the routers that did not route the skipped step
	// (Spec 040).
	NotRoutedBy []string
	// RetryNodeRunsDir is the directory of the node run records whose nodes
	// a retry of a step with nodes keeps.
	RetryNodeRunsDir string
	// RetryNodeNamesOnly marks records of RetryNodeRunsDir whose child runs a
	// retry of an earlier step replaced, so that a retry keeps only their nodes.
	RetryNodeNamesOnly bool
	// Error is the error that the executor encountered.
	Error error
	// Unsettled records that Error came from an attempt that may have changed
	// something outside Dagu without confirming it, or whose child run a person
	// rejected.
	Unsettled bool
	// PreconditionResults records the latest precondition evaluation.
	PreconditionResults []ir.ConditionResult
	// StatusDetails tracks independently executed items within the node.
	StatusDetails []ir.NodeStatusDetail
	// ToolProgress is the live tool state of an A2A-triggered ACP step.
	ToolProgress []ir.ToolProgress
	// Build explains the materialization decision for this node.
	Build *ir.BuildExecution
	// ExitCode is the exit code that the command exited with.
	// It only makes sense when the node is a command executor.
	ExitCode int
	// ContinueOnMatched records whether the failed step matched the exit_code
	// or output conditions of its continue_on. It is nil until that is decided.
	ContinueOnMatched *bool
	// Parallel contains the evaluated parallel execution state for the node.
	// This is populated when a step has parallel configuration and tracks
	// all the items that need to be executed in parallel.
	*Parallel
	// SubRuns stores the sub dag-runs.
	SubRuns []SubDAGRun
	// SubRunsRepeated stores the repeated sub dag-runs.
	SubRunsRepeated []SubDAGRun
	// OutputVariables stores the output variables for the following steps.
	// It only contains the local output variables.
	OutputVariables *collections.SyncMap
	// OutputValue stores the step-scoped output payload for ${step.output} references.
	// String-form output stores captured stdout; object-form output stores compact JSON.
	OutputValue *string
	// OutputsValue stores the legacy DAG/action outputs payload.
	OutputsValue *string
	// StepOutputsValue stores declared file-based outputs for ${steps.<id>.outputs.<name>} references.
	StepOutputsValue *string
	// MaskedOutputs names the outputs above that were stored masked.
	MaskedOutputs *ir.MaskedOutputs
	// HumanTaskInput stores the validated input submitted to complete a human task.
	HumanTaskInput json.RawMessage
	// AgentState stores the goal progress of an agent DAG. It is carried
	// across attempts so a suspended agent resumes where it left off.
	AgentState json.RawMessage
	// HumanTaskCompletedBy is the name of the subject that completed the human task.
	HumanTaskCompletedBy string
	// HumanTaskCompletedByID is the ID of the subject that completed the human task.
	HumanTaskCompletedByID string
	// ChatMessages stores the chat session messages for message passing between steps.
	ChatMessages []ir.LLMMessage
	// ToolDefinitions stores the tool definitions that were available to the LLM during execution.
	// This provides visibility into what tools/functions the LLM could call.
	ToolDefinitions []ir.ToolDefinition
	// SkillDefinitions stores the skills that the effective catalog offered to
	// the LLM.
	SkillDefinitions []ir.SkillDefinition
	// AgentSession stores managed coding-agent state across suspended attempts.
	AgentSession *ir.AgentSession
	// ModelUsage is what the step's calls to models used, over every attempt
	// of the step in this run.
	ModelUsage *ir.StepModelUsage
	// Connection is the connection the step's latest attempt used.
	Connection *ir.NodeConnection
	// Identities are the workload identities of the step's latest attempt
	// that got a token.
	Identities []ir.NodeIdentity
	// ConnectionCause names the connections that caused the failure of the
	// sub-DAG runs of the step's latest attempt.
	ConnectionCause []string
	// MCPConnections are the connections of the step's mcp_servers in its
	// latest attempt.
	MCPConnections []ir.NodeMCPConnection
	// MCPCalls counts the calls of the MCP gateway in the latest attempt.
	MCPCalls int
	// MCPRefused counts the calls of the latest attempt that the MCP gateway
	// did not send to a server.
	MCPRefused int
	// Sandbox is the sandbox of the step's latest attempt.
	Sandbox *ir.NodeSandbox
	// ApprovalInputs stores key-value parameters provided during approval.
	// These are available as environment variables in subsequent steps.
	ApprovalInputs map[string]string
	// ApprovedAt is the time when the step was approved.
	ApprovedAt string
	// ApprovedBy is the username of the user who approved the step.
	ApprovedBy string
	// ApprovedByID is the ID of the subject that approved the step.
	ApprovedByID string
	// RejectedAt is the time when the step was rejected.
	RejectedAt string
	// RejectedBy is the username of the user who rejected the step.
	RejectedBy string
	// RejectedByID is the ID of the subject that rejected the step.
	RejectedByID string
	// RejectionReason stores the optional reason for rejection.
	RejectionReason string
	// ApprovalIteration tracks how many times this step has been pushed back.
	ApprovalIteration int
	// PushBackInputs stores inputs from the last push-back for env var injection.
	PushBackInputs map[string]string
	// PushBackHistory stores the chronological push-back feedback for this step.
	PushBackHistory []ir.PushBackEntry
	// PushBackPreviousStdout stores the stdout log path from the execution that
	// was reset by the latest push-back.
	PushBackPreviousStdout string
	// ReplacedSubRuns tells that a push-back or a retry of an earlier step made
	// the step start its child runs over, and which ones it had before.
	ReplacedSubRuns *ir.ReplacedSubRuns
	// Chat is the state of a chat step between its turns.
	Chat *ir.NodeChat
}

// Parallel represents the evaluated parallel execution configuration for a node.
// It contains the expanded list of items to be processed in parallel.
type Parallel struct {
	// Items contains all the parallel items to be executed.
	// Each item will result in a separate sub DAG run.
	Items []ParallelItem
}

// ParallelItem represents a single item in a parallel execution.
// It combines the item data with a unique identifier for tracking.
type ParallelItem struct {
	// Item contains the actual data for this parallel execution.
	// It can be either a simple value or a map of parameters from ir.ParallelItem.
	Item ir.ParallelItem
}

// SubDAGRun represents a sub DAG execution within a parent DAG.
// Each sub DAG run has a deterministic ID based on its parameters to ensure idempotency.
type SubDAGRun struct {
	// DAGRunID is the unique identifier for the sub dag-run.
	// It is generated as a base58-encoded SHA-256 hash of the string:
	// "<parent-dag-run-id>:<step-name>:<deterministic-json-params>"
	//
	// This deterministic ID generation ensures:
	// - Same parameters always produce the same sub DAG run ID
	// - Retries reuse existing sub DAG runs instead of creating duplicates
	// - Each step's children are namespaced by step name to prevent collisions
	//
	// The params are encoded as deterministic JSON (sorted keys) before hashing.
	// Example input: "abc123:process-regions:{"REGION":"us-east-1","VERSION":"1.0.0"}"
	// Example output: "5Kd3NBUAdUnhyzenEwVLy9pBKxSwXvE9FMPyR4UKZvpe"
	DAGRunID string
	// Params contains the raw parameters passed to the sub DAG run.
	// This can be:
	// - A simple string: "param1 param2"
	// - Key-value pairs: "KEY1=value1 KEY2=value2"
	// - Raw JSON: '{"region": "us-east-1", "config": {"timeout": 30}}'
	// The exact format depends on how the DAG expects to receive parameters.
	Params string
	// ParallelItem contains the value bound to ITEM for this child run.
	ParallelItem string
	// Node names the inventory node the child run is bound to.
	Node string
	// DAGName is the name of the executed sub-DAG.
	// For chat tool calls, this is the tool DAG name.
	// This field enables UI drill-down when step.call is not set.
	DAGName string
}

func newSafeData(data NodeData) Data {
	return Data{inner: data}
}

func (d *Data) ResetError() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.Error = nil
	d.inner.State.Unsettled = false
	d.inner.State.ExitCode = 0
	d.inner.State.ContinueOnMatched = nil
}

func (d *Data) SetExecutorConfig(cfg ir.ExecutorConfig) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.Step.ExecutorConfig = cfg
}

func (d *Data) SetSubDAG(subDAG ir.SubDAG) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.Step.SubDAG = &subDAG
}

func (d *Data) Args() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if len(d.inner.Step.Commands) == 0 {
		return nil
	}
	args := make([]string, len(d.inner.Step.Commands[0].Args))
	copy(args, d.inner.Step.Commands[0].Args)
	return args
}

func (d *Data) SetArgs(args []string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if len(d.inner.Step.Commands) == 0 {
		d.inner.Step.Commands = []ir.CommandEntry{{}}
	}
	d.inner.Step.Commands[0].Args = args
}

func (d *Data) Step() ir.Step {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.Step
}

func (d *Data) SetScript(script string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.Step.Script = script
}

func (d *Data) SetStdin(stdin string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.Step.Stdin = stdin
}

func (s *Data) SetStep(step ir.Step) {
	// TODO: refactor to avoid modifying the step
	s.mu.Lock()
	defer s.mu.Unlock()

	s.inner.Step = step
}

func (s *Data) Data() NodeData {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inner
}

// SetSubRuns replaces the sub DAG runs associated with the node.
func (d *Data) SetSubRuns(subRuns []SubDAGRun) {
	d.mu.Lock()
	defer d.mu.Unlock()

	// Clear the existing sub runs and set the new ones.
	d.inner.State.SubRuns = make([]SubDAGRun, len(subRuns))
	copy(d.inner.State.SubRuns, subRuns)
}

// SetStatusDetails replaces the independently tracked execution statuses.
func (d *Data) SetStatusDetails(details []ir.NodeStatusDetail) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.StatusDetails = append([]ir.NodeStatusDetail(nil), details...)
}

// SetToolProgress replaces the live tool snapshots of the step.
func (d *Data) SetToolProgress(tools []ir.ToolProgress) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.ToolProgress = slices.Clone(tools)
}

// setExecutionStart records where the latest execution's output begins in
// the step's logs.
func (d *Data) setExecutionStart(stdout, stderr int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.StdoutStart, d.inner.State.StderrStart = stdout, stderr
}

// SetPreconditionResults replaces the latest precondition evaluation results.
func (d *Data) SetPreconditionResults(results []ir.ConditionResult) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.PreconditionResults = slices.Clone(results)
}

// AddSubRunsRepeated appends repeated sub DAG runs to the node.
func (d *Data) AddSubRunsRepeated(subRun ...SubDAGRun) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.SubRunsRepeated = append(d.inner.State.SubRunsRepeated, subRun...)
}

// clearSubRuns drops the sub DAG runs of the node, the repeated ones included.
func (d *Data) clearSubRuns() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.SubRuns = nil
	d.inner.State.SubRunsRepeated = nil
}

// restartSubRuns makes the step, which a retry reset from previous, start its
// child runs over: those of previous become replaced ones, and a step with nodes
// runs on the nodes it recorded, each with a new child run. A step that lists no
// child runs counts the restart too, since it can have lost them, such as when a
// retry blocked it.
func (d *Data) restartSubRuns(previous NodeState) {
	d.mu.Lock()
	defer d.mu.Unlock()

	// The earlier record can be shared with the status that the plan came from.
	var restarted ir.ReplacedSubRuns
	if previous.ReplacedSubRuns != nil {
		restarted = *previous.ReplacedSubRuns
	}
	restarted.Restarts++
	restarted.SubRuns = slices.Clone(restarted.SubRuns)
	for _, run := range slices.Concat(previous.SubRunsRepeated, previous.SubRuns) {
		restarted.SubRuns = append(restarted.SubRuns, ir.SubDAGRun(run))
	}
	state := &d.inner.State
	state.ReplacedSubRuns = &restarted
	state.SubRuns, state.SubRunsRepeated = nil, nil
	state.RetryNodeNamesOnly = state.RetryNodeRunsDir != ""
}

func (d *Data) Setup(ctx context.Context, logFile string, startedAt time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	// Determine effective log output mode using the DAG and step settings
	rCtx := GetDAGContext(ctx)
	logOutputMode := ir.EffectiveLogOutput(rCtx.DAG, &d.inner.Step)

	// Set log file paths based on the log output mode
	if logOutputMode == ir.LogOutputMerged {
		// Merged mode: both stdout and stderr go to the same .log file
		d.inner.State.Stdout = logFile + ".log"
		d.inner.State.Stderr = logFile + ".log"
	} else {
		// Separate mode (default): stdout and stderr go to separate files
		d.inner.State.Stdout = logFile + ".out"
		d.inner.State.Stderr = logFile + ".err"
	}
	d.inner.State.StartedAt = startedAt

	if d.inner.Step.StdoutArtifact != "" {
		stdout, err := resolveRuntimeString(ctx, d.inner.Step.StdoutArtifact, cmnvalue.StepArtifactOutputField("stdout.artifact"))
		if err != nil {
			return fmt.Errorf("failed to evaluate stdout artifact field: %w", err)
		}
		stdout, err = artifactOutputFilePath(ctx, stdout)
		if err != nil {
			return fmt.Errorf("failed to resolve stdout artifact field: %w", err)
		}
		d.inner.Step.Stdout = stdout
	} else {
		stdout, err := resolveRuntimeString(ctx, d.inner.Step.Stdout, cmnvalue.StepArtifactOutputField("stdout"))
		if err != nil {
			return fmt.Errorf("failed to evaluate stdout field: %w", err)
		}
		d.inner.Step.Stdout = stdout
	}

	if d.inner.Step.StderrArtifact != "" {
		stderr, err := resolveRuntimeString(ctx, d.inner.Step.StderrArtifact, cmnvalue.StepArtifactOutputField("stderr.artifact"))
		if err != nil {
			return fmt.Errorf("failed to evaluate stderr artifact field: %w", err)
		}
		stderr, err = artifactOutputFilePath(ctx, stderr)
		if err != nil {
			return fmt.Errorf("failed to resolve stderr artifact field: %w", err)
		}
		d.inner.Step.Stderr = stderr
	} else {
		stderr, err := resolveRuntimeString(ctx, d.inner.Step.Stderr, cmnvalue.StepArtifactOutputField("stderr"))
		if err != nil {
			return fmt.Errorf("failed to evaluate stderr field: %w", err)
		}
		d.inner.Step.Stderr = stderr
	}

	return nil
}

func (d *Data) State() NodeState {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.State
}

func (d *Data) setState(state NodeState) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State = state
}

func (d *Data) Status() ir.NodeStatus {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.State.Status
}

func (d *Data) SetStatus(s ir.NodeStatus) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.Status = s
}

func (d *Data) setBuild(value ir.BuildExecution) {
	d.mu.Lock()
	defer d.mu.Unlock()
	copy := value
	d.inner.State.Build = &copy
}

// OpenHumanTask records the resolved prompt and artifact paths and transitions
// the node to waiting.
func (d *Data) OpenHumanTask(prompt string, artifacts []string, startedAt time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.setHumanTask(prompt, artifacts)
	d.inner.State.StartedAt = startedAt
	d.inner.State.DoneCount++
	d.inner.State.Status = ir.NodeWaiting
}

// CompleteHumanTaskDryRun records the resolved prompt and artifact paths and
// completes a dry-run task.
func (d *Data) CompleteHumanTaskDryRun(prompt string, artifacts []string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.setHumanTask(prompt, artifacts)
	d.inner.State.DoneCount++
	d.inner.State.Status = ir.NodeSucceeded
}

func (d *Data) setHumanTask(prompt string, artifacts []string) {
	task := *d.inner.Step.HumanTask
	task.Prompt = prompt
	task.Artifacts = artifacts
	d.inner.Step.HumanTask = &task
}

// maskedVariables names the output variables a restore brought back masked.
func (d *Data) maskedVariables() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if masked := d.inner.State.MaskedOutputs; masked != nil {
		return masked.Variables
	}
	return nil
}

func (d *Data) StepInfo() cmnvalue.StepInfo {
	d.mu.RLock()
	defer d.mu.RUnlock()

	info := cmnvalue.StepInfo{
		Stdout:   d.inner.State.Stdout,
		Stderr:   d.inner.State.Stderr,
		ExitCode: strconv.Itoa(d.inner.State.ExitCode),
		// A step that continue_on marks successful keeps the error of the
		// attempt that failed, which published nothing.
		Published: d.inner.State.Status.IsSuccess() && d.inner.State.Error == nil,
	}

	masked := d.inner.State.MaskedOutputs

	// Step-scoped references use OutputValue for both string-form and object-form output.
	if d.inner.State.OutputValue != nil {
		value := *d.inner.State.OutputValue
		info.Output = &value
		info.Masked.Output = masked.HasCaptured()
	}

	// Backward-compatible fallback for previously persisted string-form outputs.
	if info.Output == nil {
		if value, ok := d.inner.StringFormOutputValue(); ok {
			info.Output = &value
			info.Masked.Output = masked.HasVariable(d.inner.Step.Output)
		}
	}
	if d.inner.State.StepOutputsValue != nil {
		value := *d.inner.State.StepOutputsValue
		info.Outputs = &value
		info.DeclaredOutputs = &value
		if masked != nil {
			info.Masked.Outputs = masked.AllPublished || len(masked.Published) > 0
			info.Masked.Declared, info.Masked.AllDeclared = masked.Published, masked.AllPublished
		}
	}
	if info.Outputs == nil && d.inner.State.OutputsValue != nil {
		value := *d.inner.State.OutputsValue
		info.Outputs = &value
		info.Masked.Outputs = masked.HasCaptured()
	}

	return info
}

// OutputsValueMap returns the step's published outputs as name and value
// pairs. A step that publishes a payload which is not an object, such as the
// array of per-child outputs a parallel step publishes, contributes nothing:
// such a payload has no names to merge under.
func (d NodeData) OutputsValueMap() map[string]any {
	if d.State.OutputsValue == nil {
		return nil
	}
	var values map[string]any
	if err := decodeOutputJSON(*d.State.OutputsValue, &values); err != nil {
		return nil
	}
	return values
}

func (d NodeData) OutputsValueStringMap() map[string]string {
	values := d.OutputsValueMap()
	if len(values) == 0 {
		return nil
	}
	result := make(map[string]string, len(values))
	for key, value := range values {
		result[key] = outputValueToString(value)
	}
	return result
}

// StepOutputsValueMap returns the step's published outputs as text. A published
// value may be a number, a boolean, or a nested object, so each is rendered the
// same way a strict step-output reference renders it.
func (d NodeData) StepOutputsValueMap() map[string]string {
	if d.State.StepOutputsValue == nil {
		return nil
	}
	var values map[string]any
	if err := decodeOutputJSON(*d.State.StepOutputsValue, &values); err != nil {
		return nil
	}
	if len(values) == 0 {
		return nil
	}
	result := make(map[string]string, len(values))
	for key, value := range values {
		result[key] = outputValueToString(value)
	}
	return result
}

func outputValueToString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		data, err := jsonutil.MarshalUnescaped(v)
		if err != nil {
			return fmt.Sprint(v)
		}
		return string(data)
	}
}

// StringFormOutputValue returns the canonical captured output for string-form output: NAME steps.
// OutputValue is the source of truth for newly executed steps; OutputVariables remains as a
// backward-compatible fallback for previously persisted state.
func (d NodeData) StringFormOutputValue() (string, bool) {
	if d.Step.Output == "" {
		return "", false
	}
	if d.State.OutputValue != nil {
		return *d.State.OutputValue, true
	}
	return legacyOutputVariableValue(d.Step.Output, d.State.OutputVariables)
}

func legacyOutputVariableValue(outputKey string, vars *collections.SyncMap) (string, bool) {
	if outputKey == "" || vars == nil {
		return "", false
	}

	raw, ok := vars.Load(outputKey)
	if !ok {
		return "", false
	}

	strVal, ok := raw.(string)
	if !ok {
		return "", false
	}

	if _, value, found := strings.Cut(strVal, "="); found {
		return value, true
	}

	return "", false
}

func (d *Data) ContinueOn() ir.ContinueOn {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.Step.ContinueOn
}

func (d *Data) GetStdout() string {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.State.Stdout
}

func (d *Data) GetStderr() string {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.State.Stderr
}

func (d *Data) SignalOnStop() string {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.Step.SignalOnStop
}

func (d *Data) Name() string {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.Step.Name
}

func (d *Data) Error() error {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.State.Error
}

func (d *Data) SetError(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.Error = err
	if err == nil {
		d.inner.State.Unsettled = false
	} else if executor.IsUnsettled(err) {
		d.inner.State.Unsettled = true
	}
}

// MatchExitCode reports whether the last attempt exited with one of exitCodes.
// An attempt that failed during setup or on a masked read has no exit code
// and never matches.
func (d *Data) MatchExitCode(exitCodes []int) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if _, ok := errors.AsType[*stepSetupError](d.inner.State.Error); ok {
		return false
	}
	if _, ok := errors.AsType[*cmnvalue.MaskedReadError](d.inner.State.Error); ok {
		return false
	}
	return slices.Contains(exitCodes, d.inner.State.ExitCode)
}

func (d *Data) setVariable(key, value string) {
	if d.inner.State.OutputVariables == nil {
		d.mu.Lock()
		d.inner.State.OutputVariables = &collections.SyncMap{}
		d.mu.Unlock()
	}
	d.inner.State.OutputVariables.Store(key, stringutil.NewKeyValue(key, value).String())
}

func (d *Data) setOutputValue(value string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	v := value
	d.inner.State.OutputValue = &v
}

func (d *Data) clearOutputValue() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.OutputValue = nil
}

func (d *Data) setOutputsValue(value string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	v := value
	d.inner.State.OutputsValue = &v
}

func (d *Data) clearOutputsValue() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.OutputsValue = nil
}

func (d *Data) setStepOutputsValue(value string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	v := value
	d.inner.State.StepOutputsValue = &v
}

func (d *Data) clearStepOutputsValue() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.StepOutputsValue = nil
}

func (d *Data) setStepOutputFile(path string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.StepOutputFile = path
}

// ClampStartedAt moves the start of the node to notBefore when the recorded
// start is earlier, and the finish with it when the finish would come before
// the new start. A zero notBefore, or a node without a start, stays as it is.
func (d *Data) ClampStartedAt(notBefore time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()

	started := d.inner.State.StartedAt
	if !notBefore.IsZero() && !started.IsZero() && started.Before(notBefore) {
		d.inner.State.StartedAt = notBefore
		if finished := d.inner.State.FinishedAt; !finished.IsZero() && finished.Before(notBefore) {
			d.inner.State.FinishedAt = notBefore
		}
	}
}

func (d *Data) stepOutputFile() string {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.State.StepOutputFile
}

func (d *Data) Finish() {
	d.mu.Lock()
	defer d.mu.Unlock()

	// A clamped start can be later than the clock, so the finish never goes
	// before the start.
	finished := time.Now()
	if started := d.inner.State.StartedAt; finished.Before(started) {
		finished = started
	}
	d.inner.State.FinishedAt = finished
}

func (d *Data) IncRetryCount() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.RetryCount++
}

func (d *Data) GetRetryCount() int {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.State.RetryCount
}

func (d *Data) SetRetryCount(retryCount int) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.RetryCount = retryCount
}

func (d *Data) SetRetriedAt(retriedAt time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.RetriedAt = retriedAt
}

func (d *Data) IncDoneCount() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.DoneCount++
}

func (d *Data) setDoneCount(count int) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.DoneCount = count
}

func (d *Data) SetRepeated(repeated bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.Repeated = repeated
}

// SetContinuous marks the node as a step that repeats without a limit.
func (d *Data) SetContinuous(continuous bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.Continuous = continuous
}

func (d *Data) SetSkippedByRetry(skipped bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.SkippedByRetry = skipped
}

// SetSkippedByNodeList marks a step with nodes that the run's node list
// left with no node.
func (d *Data) SetSkippedByNodeList(skipped bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.SkippedByNodeList = skipped
}

// markNotRouted skips the step as one that routers did not route. It sets
// the status, the routers, and the error together, so a reader that sees the
// step skipped also sees why.
func (d *Data) markNotRouted(routers []string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.Status = ir.NodeSkipped
	d.inner.State.NotRoutedBy = slices.Clone(routers)
	d.inner.State.Error = &notRoutedError{routers: slices.Clone(routers)}
}

func (d *Data) IsRepeated() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.State.Repeated
}

func (d *Data) GetDoneCount() int {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.State.DoneCount
}

func (d *Data) GetExitCode() int {
	d.mu.RLock()
	defer d.mu.RUnlock()

	return d.inner.State.ExitCode
}

// cacheContinueOnDecision records decision for the current attempt and returns
// it.
func (d *Data) cacheContinueOnDecision(decision bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.ContinueOnMatched = &decision
	return decision
}

func (d *Data) SetExitCode(exitCode int) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.ExitCode = exitCode
}

// SetWorkingDir records the effective working directory for the node execution.
func (d *Data) SetWorkingDir(workingDir string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.WorkingDir = workingDir
}

// ClearState resets the step for another execution. It keeps what the
// step's earlier attempts spent on models, which the run still spent, and
// the child runs that push-backs and retries of earlier steps replaced.
func (d *Data) ClearState(s ir.Step) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State = NodeState{ModelUsage: d.inner.State.ModelUsage, ReplacedSubRuns: d.inner.State.ReplacedSubRuns}
	d.unsettledRetry = false

	// Reset the state of the step
	d.inner.Step = s
}

// clearStateForRetry resets the step for another execution but keeps its
// push-back context and its hold. A retry re-runs the step within the same
// push-back cycle, so the reviewer feedback still applies. What the earlier
// attempts spent on models stays, as the run still spent it, and a step with
// nodes keeps the records of the nodes it ran on.
func (d *Data) clearStateForRetry(s ir.Step) {
	d.mu.Lock()
	defer d.mu.Unlock()

	previous := d.inner.State
	nodeRunsDir, nodeNamesOnly := nodeRunsToRetry(d.inner.Step, previous)
	d.unsettledRetry = isUnsettledFailureState(previous)
	d.inner.State = NodeState{
		Hold:                   previous.Hold,
		ApprovalIteration:      previous.ApprovalIteration,
		PushBackInputs:         previous.PushBackInputs,
		PushBackHistory:        previous.PushBackHistory,
		PushBackPreviousStdout: previous.PushBackPreviousStdout,
		ReplacedSubRuns:        previous.ReplacedSubRuns,
		ModelUsage:             previous.ModelUsage,
		RetryNodeRunsDir:       nodeRunsDir,
		RetryNodeNamesOnly:     nodeNamesOnly,
		Chat:                   chatToRetry(previous.Chat),
	}
	if chat := d.inner.State.Chat; chat != nil && chat.Reply != nil {
		d.inner.State.setOutputs(previous.outputs())
	}
	d.inner.Step = s
}

// chatToRetry returns the chat state that a retry of a chat step keeps: the
// message that the turn answers again, with the last reply. A chat without a
// message starts over.
func chatToRetry(chat *ir.NodeChat) *ir.NodeChat {
	if chat.PendingMessage() == nil {
		return nil
	}
	return chat
}

// reopenChat makes a chat that waited for a message when its run was stopped
// wait for it again, as its last turn left it, and reports whether it did.
func (d *Data) reopenChat() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.inner.State.Status != ir.NodeAborted || !d.inner.State.Chat.AwaitsMessage() {
		return false
	}
	d.inner.State.Status = ir.NodeWaiting
	return true
}

// retriesUnsettled reports whether a person runs the step again after it
// failed unsettled.
func (d *Data) retriesUnsettled() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.unsettledRetry
}

// clearOutputs drops every output that the node holds.
func (d *Data) clearOutputs() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.setOutputs(nodeOutputs{})
}

// finishChatTurn records that a turn of a chat step answered its message. With
// keepReply, the step records the reply too, so that a retry of a stopped run
// can tell the chat, which waits again, from one whose first turn never ended.
func (d *Data) finishChatTurn(keepReply bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.chatOutputs = nil
	d.inner.State.Chat = nil
	if keepReply {
		d.inner.State.Chat = &ir.NodeChat{Reply: &ir.ChatReply{Stdout: d.inner.State.Stdout, Stderr: d.inner.State.Stderr}}
	}
}

// stashChatOutputs copies the outputs that the node holds when a turn starts,
// before any attempt of it. The node keeps them while the turn runs, so a
// snapshot or a crash then still has the last successful ones.
func (d *Data) stashChatOutputs() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.chatOutputs = new(d.inner.State.outputs())
}

// holdsStashedChatOutputs tells that a turn of a chat step stashed the
// outputs that the node still holds, which the turn drops once it returned.
func (d *Data) holdsStashedChatOutputs() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.chatOutputs != nil
}

// dropStashedChatOutputs clears the outputs of the node once the executor of
// a turn returned, so that the turn captures its own and none of an earlier
// turn stays. The stash is left for a failed turn after which the chat goes on.
func (d *Data) dropStashedChatOutputs() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.chatOutputs == nil {
		return
	}
	d.inner.State.setOutputs(nodeOutputs{})
}

// restoreChatOutputs gives the node back the outputs that its last turn
// stashed.
func (d *Data) restoreChatOutputs() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.chatOutputs == nil {
		return
	}
	d.inner.State.setOutputs(*d.chatOutputs)
	d.chatOutputs = nil
}

// waitAfterFailedTurn records that a turn of a chat step failed with err and
// the chat waits for the person, who can still end it with its last reply.
func (d *Data) waitAfterFailedTurn(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	next := &ir.NodeChat{}
	if chat := d.inner.State.Chat; chat != nil {
		next.Reply = chat.Reply
	}
	d.inner.State.Chat = next
	d.inner.State.Error = err
	d.inner.State.Status = ir.NodeWaiting
}

// endConversation records that the agent of an ask_user step ended its
// conversation at at, with a turn that asked nothing.
func (d *Data) endConversation(at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.Chat = &ir.NodeChat{EndedAt: stringutil.FormatTime(at)}
}

func (d *Data) setHold(hold *ir.StepHold) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.Hold = hold
}

func (d *Data) setEpoch(epoch int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.Epoch = epoch
}

func (d *Data) MarkError(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inner.State.Error = err
	if err == nil {
		d.inner.State.Unsettled = false
	} else if executor.IsUnsettled(err) {
		d.inner.State.Unsettled = true
	}
	d.inner.State.Status = ir.NodeFailed
}

// SetAgentState stores the agent's goal progress on the node.
func (d *Data) SetAgentState(raw json.RawMessage) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.AgentState = raw
}

// SetChatMessages sets the chat session messages for the node.
func (d *Data) SetChatMessages(messages []ir.LLMMessage) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.ChatMessages = messages
}

// GetChatMessages returns the chat session messages for the node.
func (d *Data) GetChatMessages() []ir.LLMMessage {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.inner.State.ChatMessages
}

// SetToolDefinitions sets the tool definitions that were available to the LLM.
func (d *Data) SetToolDefinitions(tools []ir.ToolDefinition) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.ToolDefinitions = tools
}

// GetToolDefinitions returns the tool definitions that were available to the LLM.
func (d *Data) GetToolDefinitions() []ir.ToolDefinition {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.inner.State.ToolDefinitions
}

// SetSkillDefinitions sets the skills that the effective catalog offered.
func (d *Data) SetSkillDefinitions(skills []ir.SkillDefinition) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.SkillDefinitions = skills
}

// GetSkillDefinitions returns the skills that the effective catalog offered.
func (d *Data) GetSkillDefinitions() []ir.SkillDefinition {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.inner.State.SkillDefinitions
}

// SetAgentSession stores managed coding-agent state on the node.
func (d *Data) SetAgentSession(session *ir.AgentSession) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.AgentSession = ir.CloneAgentSession(session)
}

// GetAgentSession returns a detached managed coding-agent state snapshot.
func (d *Data) GetAgentSession() *ir.AgentSession {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return ir.CloneAgentSession(d.inner.State.AgentSession)
}

// SetModelUsage records what the step's calls to models used.
func (d *Data) SetModelUsage(usage *ir.StepModelUsage) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.ModelUsage = ir.CloneStepModelUsage(usage)
}

// SetConnection records the connection the step's attempt used.
func (d *Data) SetConnection(conn *ir.NodeConnection) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.Connection = conn.Clone()
}

// setIdentities records the workload identities that the step's attempt uses.
func (d *Data) setIdentities(identities []ir.NodeIdentity) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.Identities = slices.Clone(identities)
}

// SetConnectionCause records the connections that caused the failure of
// the sub-DAG runs of the step's attempt.
func (d *Data) SetConnectionCause(names []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.ConnectionCause = slices.Clone(names)
}

// SetSandbox records the sandbox of the step's attempt.
func (d *Data) SetSandbox(sb *ir.NodeSandbox) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.Sandbox = sb.Clone()
}

// SetMCPUse records how the step's attempt used the MCP gateway.
func (d *Data) SetMCPUse(use mcpUse) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inner.State.MCPConnections = slices.Clone(use.connections)
	d.inner.State.MCPCalls = use.calls
	d.inner.State.MCPRefused = use.refused
}

// ModelUsage returns a detached copy of what the step's calls to models
// used.
func (d *Data) ModelUsage() *ir.StepModelUsage {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return ir.CloneStepModelUsage(d.inner.State.ModelUsage)
}

// GetApprovalInputs returns a copy of the approval inputs map.
func (d *Data) GetApprovalInputs() map[string]string {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.inner.State.ApprovalInputs == nil {
		return nil
	}

	result := make(map[string]string, len(d.inner.State.ApprovalInputs))
	maps.Copy(result, d.inner.State.ApprovalInputs)
	return result
}

// SetApprovalInputs sets the approval inputs map.
func (d *Data) SetApprovalInputs(inputs map[string]string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if inputs == nil {
		d.inner.State.ApprovalInputs = nil
		return
	}

	d.inner.State.ApprovalInputs = make(map[string]string, len(inputs))
	maps.Copy(d.inner.State.ApprovalInputs, inputs)
}
