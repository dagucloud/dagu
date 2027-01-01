// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"

	"syscall"

	"github.com/dagucloud/dagu/v3/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/datapath"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/signal"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	dagutools "github.com/dagucloud/dagu/v3/internal/tools"
	"github.com/goccy/go-yaml"
	"github.com/google/jsonschema-go/jsonschema"
)

// Node is a node in a DAG. It executes a command.
type Node struct {
	Data
	outputs OutputCoordinator

	id           int
	mu           sync.RWMutex
	cmd          executor.Executor
	execCancel   context.CancelFunc
	done         atomic.Bool
	retryPolicy  RetryPolicy
	cmdEvaluated atomic.Bool
	// continueOnStart excludes diagnostic history kept across step retries.
	continueOnStart int64
	// retryOf is the earlier end of a node that waits to run again, which stays
	// visible until dispatch, or NodeNotStarted. Guarded by the plan lock.
	retryOf ir.NodeStatus
	// inBackoff reports that the node waits for its retry_policy to run it again.
	inBackoff atomic.Bool
	// timedOut reports that the step's own timeout ended its latest attempt.
	timedOut atomic.Bool
	// retryLog keeps the original log files for a step retry.
	retryLog string
	// bypassPreconditions skips step precondition evaluation for this node.
	// Step-retry plans set it when the retry asks to bypass preconditions.
	bypassPreconditions bool
	// resumesRetry reports that the node runs a retry its policy scheduled in an
	// earlier attempt of this run. Step-retry plans set it.
	resumesRetry bool
	// preconditionCancel interrupts the running precondition check.
	preconditionCancel context.CancelFunc
	// cmdReturned reports that the command of the latest attempt returned.
	// Guarded by mu.
	cmdReturned bool

	outputSchemaOnce sync.Once
	outputSchema     *jsonschema.Resolved
	outputSchemaErr  error

	// handler is the lifecycle handler the node runs, or empty for a step.
	handler ir.HandlerType

	// repeatCheck is the failed check the next execution follows, set by an
	// until repeat policy. Guarded by mu.
	repeatCheck *executor.RepeatCheck
	// readsRepeatCheck reports whether the executor of the latest execution
	// reads a failed check, so that only such a step keeps the check's output.
	readsRepeatCheck atomic.Bool
	// askedQuestion reports whether the latest turn of an ask_user step put
	// a question to the person.
	askedQuestion atomic.Bool
}

func NewNode(step ir.Step, state NodeState) *Node {
	return &Node{Data: newSafeData(NodeData{Step: step, State: state})}
}

func NodeWithData(data NodeData) *Node { return &Node{Data: newSafeData(data)} }

// NodeData returns a snapshot of the node for the run's records. A resolved
// field of its step can hold a token of the step's identities, which is masked.
func (n *Node) NodeData() NodeData {
	data := n.Data.Data()
	if len(data.State.Identities) > 0 {
		data.Step = ir.MaskStep(data.Step, n.outputs.maskCaptured)
	}
	return data
}

// recordChatMessages stores the step's transcript, which the run persists and
// shows, masked as any output of the step is.
func (n *Node) recordChatMessages(msgs []ir.LLMMessage) {
	n.SetChatMessages(n.outputs.maskChatMessages(msgs))
}

// OutputVariablesMap returns output variables as key->value map.
// This is used to build the EnvScope chain with predecessor outputs.
func (n *Node) OutputVariablesMap() map[string]string {
	result := make(map[string]string)
	state := n.State()
	if state.OutputVariables == nil {
		return result
	}
	state.OutputVariables.Range(func(key, value any) bool {
		// Values are stored as "key=value" format
		if strVal, ok := value.(string); ok {
			if _, v, found := strings.Cut(strVal, "="); found {
				result[key.(string)] = v
			}
		}
		return true
	})
	return result
}

func (n *Node) ID() int {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.id
}

func (n *Node) StdoutFile() string {
	n.mu.RLock()
	defer n.mu.RUnlock()

	return n.outputs.StdoutFile()
}

func (n *Node) ShouldMarkSuccess(ctx context.Context) bool {
	if !n.ShouldContinue(ctx) {
		return false
	}
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.ContinueOn().MarkSuccess
}

func (n *Node) ShouldContinue(ctx context.Context) bool {
	n.mu.Lock()
	defer n.mu.Unlock()

	continueOn := n.ContinueOn()

	s := n.Status()
	switch s {
	case ir.NodeSucceeded:
		return true

	case ir.NodeFailed:
		if continueOn.Failure {
			return true
		}

	case ir.NodeAborted:
		return false

	case ir.NodeSkipped:
		if continueOn.Skipped {
			return true
		}
		return false

	case ir.NodePartiallySucceeded:
		// Partial success is treated like success for continue on
		return true

	case ir.NodeRejected:
		// Rejected nodes should not allow dependents to continue
		return false

	case ir.NodeNotStarted, ir.NodeRunning, ir.NodeRetrying, ir.NodeWaiting, ir.NodeOnHold:
		// Unexpected state
		logger.Error(ctx, "Unexpected node status",
			tag.Status(s.String()),
		)
		return false

	}

	if len(continueOn.ExitCode) == 0 && len(continueOn.Output) == 0 {
		return false
	}

	if matched := n.State().ContinueOnMatched; matched != nil {
		return *matched
	}

	if n.MatchExitCode(continueOn.ExitCode) {
		return n.cacheContinueOnDecision(true)
	}

	if len(continueOn.Output) > 0 && n.continueOnStart >= 0 {
		ok, err := n.logContainsPattern(ctx, continueOn.Output, n.continueOnStart)
		if err != nil {
			logger.Error(ctx, "Failed to check log for pattern", tag.Error(err))
			// Not cached: a failed read says nothing about the log, and the next
			// check can still read it.
			return false
		}
		if ok {
			return n.cacheContinueOnDecision(true)
		}
	}

	return n.cacheContinueOnDecision(false)
}

// errFailOn marks the error of an attempt whose command succeeded but matched
// fail_on.
var errFailOn = errors.New("step failed")

// failOnError returns the error that fails an attempt whose command cmd
// succeeded with exitCode but matched the step's fail_on, or nil.
func (n *Node) failOnError(cmd executor.Executor, exitCode int) error {
	step := n.Step()
	failOn := step.FailOn
	if len(failOn.ExitCode) == 0 && len(failOn.Output) == 0 {
		return nil
	}
	// A step with nodes leaves fail_on to the child run of each node, which
	// runs its command.
	if runsOnEachNode(step) {
		return nil
	}
	// fail_on judges only a result that its executor reports as a success,
	// or leaves to the runner by reporting the step still running, as
	// agent.run does. A step that it reports waiting, skipped, or failed, as
	// dag.run does for its child run, keeps that status and error.
	if determiner, ok := cmd.(executor.NodeStatusDeterminer); ok {
		status, err := determiner.DetermineNodeStatus()
		if err != nil || (status != ir.NodeRunning && !status.IsSuccess()) {
			return nil
		}
	}
	if slices.Contains(failOn.ExitCode, exitCode) {
		return fmt.Errorf("%w: exit code %d matched fail_on.exit_code", errFailOn, exitCode)
	}
	matched, err := n.outputs.failOnOutputMatched()
	if err != nil {
		return fmt.Errorf("failed to check fail_on.output: %w", err)
	}
	if matched {
		return fmt.Errorf("%w: output matched fail_on.output", errFailOn)
	}
	return nil
}

func (n *Node) Execute(ctx context.Context, onSetup ...func()) error {
	return NewStepExecutor().Execute(ctx, n, onSetup...)
}

// errStepTimeout is the cause of a step's context that the step's own timeout
// ended. A DAG timeout or a run deadline gives the context another cause.
var errStepTimeout = errors.New("step timeout")

// setupContextWithTimeout configures the execution context with step-level timeout if specified.
func (n *Node) setupContextWithTimeout(ctx context.Context) (context.Context, context.CancelFunc, time.Duration) {
	step := n.Step()
	var stepTimeout time.Duration

	if step.Timeout > 0 && !runsOnEachNode(step) {
		stepTimeout = step.Timeout
		ctx, cancel := context.WithTimeoutCause(ctx, stepTimeout, errStepTimeout)
		n.setExecCancel(cancel)
		logExec := logger.Info
		if isContinuousStep(step) {
			logExec = logger.Debug // once for each execution, for years
		}
		logExec(ctx, "Step execution started with timeout",
			tag.Timeout(stepTimeout),
		)
		return ctx, func() {
			cancel()
			n.clearExecCancel()
		}, stepTimeout
	}

	ctx, cancel := context.WithCancel(ctx)
	n.setExecCancel(cancel)
	return ctx, func() {
		cancel()
		n.clearExecCancel()
	}, 0
}

// watchPreconditionStop returns a context for the precondition check that Stop
// cancels, including a stop that aborted the node before the check started.
// The returned func ends the watch and must be called once the check returns.
func (n *Node) watchPreconditionStop(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	n.mu.Lock()
	n.preconditionCancel = cancel
	aborted := n.Status() == ir.NodeAborted
	n.mu.Unlock()
	if aborted {
		cancel()
	}
	return ctx, func() {
		n.mu.Lock()
		n.preconditionCancel = nil
		n.mu.Unlock()
		cancel()
	}
}

func (n *Node) setExecCancel(cancel context.CancelFunc) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.execCancel = cancel
}

func (n *Node) clearExecCancel() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.execCancel = nil
}

func (n *Node) markCmdReturned() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cmdReturned = true
}

func (n *Node) isExecuting() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.execCancel != nil
}

// flusherControl coordinates shutdown of the output flusher goroutine.
type flusherControl struct {
	done     chan struct{} // Signals the flusher to stop
	finished chan struct{} // Closed when the flusher exits
}

// startOutputFlusher starts a goroutine that periodically flushes output buffers.
// It returns a flusherControl that must be passed to stopOutputFlusher to ensure
// proper synchronization when stopping.
func (n *Node) startOutputFlusher() *flusherControl {
	ctrl := &flusherControl{
		done:     make(chan struct{}),
		finished: make(chan struct{}),
	}
	go func() {
		defer close(ctrl.finished) // Signal when goroutine exits
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctrl.done:
				return
			case <-ticker.C:
				_ = n.outputs.flushWritersIfDue()
			}
		}
	}()
	return ctrl
}

// stopOutputFlusher stops the flusher goroutine, waits for it to exit,
// then performs a final flush.
func (n *Node) stopOutputFlusher(ctrl *flusherControl) {
	close(ctrl.done)
	<-ctrl.finished
	_ = n.outputs.flushWriters()
}

// runCommand executes the command and handles errors, timeouts, and exit codes.
func (n *Node) runCommand(ctx context.Context, cmd executor.Executor, stepTimeout time.Duration) (int, error) {
	startTime := time.Now()
	err := cmd.Run(ctx)
	n.markCmdReturned()

	if err != nil {
		elapsed := time.Since(startTime)
		step := n.Step()

		// Check if this is a timeout error
		if stepTimeout > 0 && (errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded || elapsed >= stepTimeout) {
			exitCode, timeoutErr := n.handleTimeout(ctx, step, stepTimeout, elapsed)
			if executor.IsUnsettled(err) || errors.Is(err, dagrun.ErrConversationBusy) || errors.Is(err, ErrSandboxSetup) {
				// Keep the unsettled marker when the step also timed out, the
				// name of the conversation that the step waited for, and the
				// setup of the sandbox that it ran or waited for.
				timeoutErr = errors.Join(timeoutErr, err)
				n.SetError(timeoutErr)
			}
			return exitCode, timeoutErr
		}

		return n.handleCommandError(cmd, err)
	}

	return 0, nil
}

// handleTimeout handles step-level timeout errors. The runner decides the
// step's status.
func (n *Node) handleTimeout(ctx context.Context, _ ir.Step, stepTimeout, elapsed time.Duration) (int, error) {
	timeoutErr := fmt.Errorf("step timed out after %v (timeout: %v): %w",
		elapsed.Truncate(time.Millisecond), stepTimeout, context.DeadlineExceeded)
	// Decided as the attempt ends, so that a timeout that passes later, as
	// the executor closes, does not change how it ended.
	n.timedOut.Store(errors.Is(context.Cause(ctx), errStepTimeout))
	logger.Error(ctx, "Step execution timed out",
		tag.Timeout(stepTimeout),
		tag.Duration(elapsed),
	)
	n.SetError(timeoutErr)
	return 124, timeoutErr // Standard timeout exit code
}

// handleCommandError determines the exit code from a command execution error.
func (n *Node) handleCommandError(cmd executor.Executor, err error) (int, error) {
	n.SetError(err)

	// Try to get exit code from ExitCoder interface
	if exitCoder, ok := cmd.(executor.ExitCoder); ok {
		return exitCoder.ExitCode(), err
	}

	if code, found := exitCodeFromError(err); found {
		return code, err
	}

	// Default error exit code
	return 1, err
}

// SetError records err as the step's error, with the step's connection
// tokens masked in its text.
func (n *Node) SetError(err error) {
	n.Data.SetError(n.outputs.maskError(err))
}

// MarkError records err as the step's error and marks the step failed, with
// the step's connection tokens masked in the error's text.
func (n *Node) MarkError(err error) {
	n.Data.MarkError(n.outputs.maskError(err))
}

// waitAfterFailedTurn records that a turn of a chat step failed with err and the
// chat waits for the person, with the step's connection tokens masked in the
// error's text.
func (n *Node) waitAfterFailedTurn(err error) {
	n.Data.waitAfterFailedTurn(n.outputs.maskError(err))
}

// setVariable records an output of the step. Like the three setters below, it
// masks the step's connection and identity tokens, whatever the source of the
// output is.
func (n *Node) setVariable(key, value string) {
	n.Data.setVariable(key, n.outputs.maskCaptured(value))
}

func (n *Node) setOutputValue(value string) {
	n.Data.setOutputValue(n.outputs.maskCaptured(value))
}

func (n *Node) setOutputsValue(document string) {
	n.Data.setOutputsValue(n.outputs.maskCapturedJSON(document))
}

func (n *Node) setStepOutputsValue(document string) {
	n.Data.setStepOutputsValue(n.outputs.maskCapturedJSON(document))
}

// captureOutput captures and stores the command output to a variable if configured.
func (n *Node) captureOutput(ctx context.Context) error {
	step := n.Step()

	var stdout string
	var stdoutCaptured bool
	captureStdout := func() (string, error) {
		if stdoutCaptured {
			return stdout, nil
		}
		value, err := n.outputs.capturedOutput(ctx)
		if err != nil {
			return "", err
		}
		stdout = value
		stdoutCaptured = true
		return stdout, nil
	}

	var schemaOutput string
	var schemaErr error
	if step.HasOutputSchema() && n.Error() == nil {
		raw, err := captureStdout()
		if err != nil {
			schemaErr = fmt.Errorf("failed to capture stdout for output_schema: %w", err)
		} else {
			value, err := n.evaluateOutputSchema(ctx, raw)
			if err != nil {
				schemaErr = fmt.Errorf("failed to validate output_schema: %w", err)
			} else {
				schemaOutput = value
			}
		}
		if schemaErr != nil {
			return schemaErr
		}
	}

	if step.Output != "" {
		value, err := captureStdout()
		if err != nil {
			return fmt.Errorf("failed to capture output: %w", err)
		}
		n.setVariable(step.Output, value)
		if !step.HasStructuredOutput() && !step.HasOutputSchema() && !step.HasStdoutOutputs() {
			n.setOutputValue(value)
			return nil
		}
	}

	// Failed attempts retain legacy variables but do not decode or publish named outputs.
	if n.Error() != nil {
		return nil
	}

	// The last mechanism to publish wins, matching the order the legacy outputs
	// object is built below.
	var capturedOutputs string

	if step.HasStructuredOutput() {
		value, err := n.evaluateStructuredOutput(ctx, stdout, stdoutCaptured)
		if err != nil {
			return fmt.Errorf("failed to evaluate structured output: %w", err)
		}
		n.setOutputValue(value)
		n.setOutputsValue(value)
		capturedOutputs = value
	}

	if step.HasOutputSchema() && !step.HasStructuredOutput() && schemaOutput != "" {
		n.setOutputValue(schemaOutput)
		capturedOutputs = schemaOutput
	}
	if step.HasStdoutOutputs() {
		value, err := n.evaluateStdoutOutputs(ctx, stdout, stdoutCaptured)
		if err != nil {
			return fmt.Errorf("failed to evaluate stdout outputs: %w", err)
		}
		n.setOutputsValue(value)
		capturedOutputs = value
	}
	return n.publishCapturedStepOutputs(ctx, capturedOutputs)
}

// publishCapturedStepOutputs adds the names of an object payload to the
// strict step-output channel behind ${steps.<id>.outputs.<name>}. A failed
// attempt publishes nothing.
//
// A name already published keeps its value: the executor's outputs win over
// the output file, and both win over captured stdout, so the contract the
// build derived and the values a run publishes agree.
func (n *Node) publishCapturedStepOutputs(ctx context.Context, payload string) error {
	if payload == "" || n.Error() != nil {
		return nil
	}

	var decoded any
	if err := decodeOutputJSON(payload, &decoded); err != nil {
		return fmt.Errorf("failed to decode captured step outputs: %w", err)
	}
	// A payload that is not an object carries no addressable names, so an
	// unconstrained schema keeps validating whatever a step prints.
	merged, ok := decoded.(map[string]any)
	if !ok || len(merged) == 0 {
		return nil
	}

	if raw := n.State().StepOutputsValue; raw != nil && *raw != "" {
		published := make(map[string]any)
		if err := decodeOutputJSON(*raw, &published); err != nil {
			return fmt.Errorf("failed to decode step outputs before publishing captured outputs: %w", err)
		}
		maps.Copy(merged, published)
	}

	serialized, err := serializeOutputsValue(ctx, merged)
	if err != nil {
		return err
	}
	n.setStepOutputsValue(serialized)
	return nil
}

func (n *Node) evaluateOutputSchema(ctx context.Context, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("output_schema requires stdout to contain a JSON value matching the schema")
	}

	var decoded any
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
		return "", fmt.Errorf("failed to decode stdout JSON for output_schema: %w", err)
	}
	if err := n.validateOutputSchema(decoded); err != nil {
		return "", err
	}

	// The validator reports a json.Number as a string, so validation must run on
	// the plain decode above and the precision-preserving decode must follow it.
	// Collapsing the two would fail any schema typing an integer past float64.
	if err := decodeOutputJSON(trimmed, &decoded); err != nil {
		return "", fmt.Errorf("failed to decode stdout JSON for output_schema: %w", err)
	}
	data, err := jsonutil.MarshalUnescaped(decoded)
	if err != nil {
		return "", fmt.Errorf("failed to serialize validated output_schema value: %w", err)
	}
	if int64(len(data)) > maxOutputSize(ctx) {
		return "", fmt.Errorf("output exceeded maximum size limit of %d bytes", maxOutputSize(ctx))
	}
	return string(data), nil
}

func (n *Node) validateOutputSchema(value any) error {
	resolved, err := n.resolvedOutputSchema()
	if err != nil {
		return err
	}
	if err := resolved.Validate(value); err != nil {
		// Avoid wrapping the validation error because it may contain parts of stdout.
		return fmt.Errorf("stdout JSON does not match output_schema")
	}
	return nil
}

func (n *Node) resolvedOutputSchema() (*jsonschema.Resolved, error) {
	n.outputSchemaOnce.Do(func() {
		data, err := json.Marshal(n.Step().OutputSchema)
		if err != nil {
			n.outputSchemaErr = fmt.Errorf("failed to marshal output_schema: %w", err)
			return
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(data, &schema); err != nil {
			n.outputSchemaErr = fmt.Errorf("failed to parse output_schema: %w", err)
			return
		}
		resolved, err := schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
		if err != nil {
			n.outputSchemaErr = fmt.Errorf("failed to resolve output_schema: %w", err)
			return
		}
		n.outputSchema = resolved
	})
	if n.outputSchemaErr != nil {
		return nil, n.outputSchemaErr
	}
	return n.outputSchema, nil
}

func (n *Node) evaluateStructuredOutput(ctx context.Context, stdout string, stdoutCaptured bool) (string, error) {
	step := n.Step()
	result := make(map[string]any, len(step.StructuredOutput))

	for key, entry := range step.StructuredOutput {
		value, err := n.resolveStructuredOutputEntry(ctx, key, entry, stdout, stdoutCaptured)
		if err != nil {
			return "", err
		}
		result[key] = value
	}

	data, err := jsonutil.MarshalUnescaped(result)
	if err != nil {
		return "", fmt.Errorf("failed to serialize structured output: %w", err)
	}
	if int64(len(data)) > maxOutputSize(ctx) {
		return "", fmt.Errorf("output exceeded maximum size limit of %d bytes", maxOutputSize(ctx))
	}
	return string(data), nil
}

func (n *Node) evaluateStdoutOutputs(ctx context.Context, stdout string, stdoutCaptured bool) (string, error) {
	cfg := n.Step().StdoutOutputs
	if cfg == nil {
		return "", nil
	}
	raw := stdout
	if !stdoutCaptured {
		value, err := n.outputs.capturedOutput(ctx)
		if err != nil {
			return "", err
		}
		raw = value
	}

	values := make(map[string]any)
	if len(cfg.Fields) > 0 {
		for key, entry := range cfg.Fields {
			value, err := n.resolveStructuredOutputEntry(ctx, key, entry, raw, true)
			if err != nil {
				return "", err
			}
			values[key] = value
		}
		return serializeOutputsValue(ctx, values)
	}

	decode := cfg.Decode
	if decode == "" && cfg.Field == "" {
		decode = ir.StepOutputDecodeJSON
	}
	if decode == "" || decode == ir.StepOutputDecodeText {
		if cfg.Select != "" {
			return "", fmt.Errorf("select requires decode to be %q or %q",
				ir.StepOutputDecodeJSON, ir.StepOutputDecodeYAML)
		}
		if cfg.Field == "" {
			return "", fmt.Errorf("field is required when stdout outputs use text")
		}
		values[cfg.Field] = strings.TrimSpace(raw)
		return serializeOutputsValue(ctx, values)
	}

	decoded, err := decodeStructuredOutputValue(ctx, "stdout.outputs", raw, cfg.Select, decode)
	if err != nil {
		return "", err
	}
	if cfg.Field != "" {
		values[cfg.Field] = decoded
		return serializeOutputsValue(ctx, values)
	}
	object, ok := normalizedOutputObject(decoded)
	if !ok {
		return "", fmt.Errorf("decoded stdout outputs must be an object when field is omitted")
	}
	return serializeOutputsValue(ctx, object)
}

func (n *Node) resolveStructuredOutputEntry(ctx context.Context, key string, entry ir.StepOutputEntry, stdout string, stdoutCaptured bool) (any, error) {
	if entry.HasValue {
		value, err := n.evaluateStructuredLiteral(ctx, entry.Value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		return value, nil
	}

	raw, err := n.readStructuredOutputSource(ctx, key, entry, stdout, stdoutCaptured)
	if err != nil {
		return nil, err
	}

	switch entry.Decode {
	case "", ir.StepOutputDecodeText:
		return strings.TrimSpace(raw), nil
	case ir.StepOutputDecodeJSON:
		return decodeStructuredOutputValue(ctx, key, raw, entry.Select, ir.StepOutputDecodeJSON)
	case ir.StepOutputDecodeYAML:
		return decodeStructuredOutputValue(ctx, key, raw, entry.Select, ir.StepOutputDecodeYAML)
	default:
		return nil, fmt.Errorf("%s: unsupported decode %q", key, entry.Decode)
	}
}

func serializeOutputsValue(ctx context.Context, values any) (string, error) {
	data, err := jsonutil.MarshalUnescaped(values)
	if err != nil {
		return "", fmt.Errorf("failed to serialize outputs: %w", err)
	}
	if int64(len(data)) > maxOutputSize(ctx) {
		return "", fmt.Errorf("outputs exceeded maximum size limit of %d bytes", maxOutputSize(ctx))
	}
	return string(data), nil
}

func normalizedOutputObject(value any) (map[string]any, bool) {
	switch v := value.(type) {
	case map[string]any:
		return v, true
	case map[any]any:
		result := make(map[string]any, len(v))
		for key, item := range v {
			keyString, ok := key.(string)
			if !ok {
				return nil, false
			}
			result[keyString] = item
		}
		return result, true
	default:
		return nil, false
	}
}

func (n *Node) readStructuredOutputSource(ctx context.Context, key string, entry ir.StepOutputEntry, stdout string, stdoutCaptured bool) (string, error) {
	switch entry.From {
	case ir.StepOutputSourceStdout:
		if stdoutCaptured {
			return stdout, nil
		}
		value, err := n.outputs.capturedOutput(ctx)
		if err != nil {
			return "", fmt.Errorf("%s: failed to capture stdout: %w", key, err)
		}
		return value, nil
	case ir.StepOutputSourceStderr:
		value, err := n.outputs.capturedStderr(ctx)
		if err != nil {
			return "", fmt.Errorf("%s: failed to capture stderr: %w", key, err)
		}
		return value, nil
	case ir.StepOutputSourceFile:
		path, err := resolveRuntimeString(ctx, entry.Path, cmnvalue.StructuredOutputPathField("output."+key+".path"))
		if err != nil {
			return "", fmt.Errorf("%s: failed to evaluate file path: %w", key, err)
		}
		env := GetEnv(ctx)
		if !filepath.IsAbs(path) {
			path = filepath.Join(env.WorkingDir, path)
		}
		path = filepath.Clean(path)

		data, err := readStructuredOutputFile(ctx, path, n.Step().Sandboxed(), maxOutputSize(ctx))
		if err != nil {
			return "", fmt.Errorf("%s: failed to read file %q: %w", key, path, err)
		}
		return n.outputs.maskCaptured(data), nil
	default:
		return "", fmt.Errorf("%s: unsupported output source %q", key, entry.From)
	}
}

func decodeOutputJSON(raw string, target any) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("expected one JSON value")
	}
	// Numbers keep their literal only where a float64 would round them.
	switch t := target.(type) {
	case *any:
		*t = cmnvalue.NormalizeJSONNumbers(*t)
	case *map[string]any:
		cmnvalue.NormalizeJSONNumbers(*t)
	}
	return nil
}

func decodeStructuredOutputValue(ctx context.Context, key, raw, selectPath, decode string) (any, error) {
	var decoded any

	switch decode {
	case ir.StepOutputDecodeJSON:
		if err := decodeOutputJSON(raw, &decoded); err != nil {
			return nil, fmt.Errorf("%s: failed to decode JSON: %w", key, err)
		}
	case ir.StepOutputDecodeYAML:
		if err := yaml.Unmarshal([]byte(raw), &decoded); err != nil {
			return nil, fmt.Errorf("%s: failed to decode YAML: %w", key, err)
		}
	default:
		return nil, fmt.Errorf("%s: unsupported decode %q", key, decode)
	}

	if selectPath == "" {
		return decoded, nil
	}

	selected, ok := datapath.Select(ctx, key, decoded, selectPath)
	if !ok {
		return nil, fmt.Errorf("%s: failed to resolve select path %q", key, selectPath)
	}
	return selected, nil
}

func readStructuredOutputFile(ctx context.Context, path string, sandboxed bool, limit int64) (string, error) {
	file, err := openStepFile(ctx, path, sandboxed)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > limit {
		return "", fmt.Errorf("output exceeded maximum size limit of %d bytes", limit)
	}
	return string(data), nil
}

func (n *Node) evaluateStructuredLiteral(ctx context.Context, value any) (any, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case string:
		return resolveRuntimeString(ctx, v, cmnvalue.StructuredOutputLiteralField("output.value"))
	case []any:
		result := make([]any, len(v))
		for i, item := range v {
			evaluated, err := n.evaluateStructuredLiteral(ctx, item)
			if err != nil {
				return nil, err
			}
			result[i] = evaluated
		}
		return result, nil
	case map[string]any:
		result := make(map[string]any, len(v))
		for key, item := range v {
			evaluated, err := n.evaluateStructuredLiteral(ctx, item)
			if err != nil {
				return nil, err
			}
			result[key] = evaluated
		}
		return result, nil
	}

	rv := reflect.ValueOf(value)
	//nolint:exhaustive // Only composite kinds require recursive evaluation; primitive kinds return as-is.
	switch rv.Kind() {
	case reflect.Interface, reflect.Pointer:
		if rv.IsNil() {
			return nil, nil
		}
		return n.evaluateStructuredLiteral(ctx, rv.Elem().Interface())
	case reflect.Slice, reflect.Array:
		result := make([]any, rv.Len())
		for i := range rv.Len() {
			evaluated, err := n.evaluateStructuredLiteral(ctx, rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			result[i] = evaluated
		}
		return result, nil
	case reflect.Map:
		result := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			evaluated, err := n.evaluateStructuredLiteral(ctx, iter.Value().Interface())
			if err != nil {
				return nil, err
			}
			result[fmt.Sprint(iter.Key().Interface())] = evaluated
		}
		return result, nil
	default:
		return value, nil
	}
}

func maxOutputSize(ctx context.Context) int64 {
	maxSize := int64(defaultMaxOutputSizeBytes)
	if rCtx, ok := LookupDAGContext(ctx); ok && rCtx.DAG != nil && rCtx.DAG.MaxOutputSize > 0 {
		maxSize = int64(rCtx.DAG.MaxOutputSize)
	}
	return maxSize
}

// determineNodeStatus uses the executor to determine the final node status if supported.
func (n *Node) determineNodeStatus(cmd executor.Executor) error {
	statusDeterminer, ok := cmd.(executor.NodeStatusDeterminer)
	if !ok {
		return nil
	}

	nodeStatus, err := statusDeterminer.DetermineNodeStatus()
	if err != nil {
		return err
	}
	n.SetStatus(nodeStatus)
	return nil
}

// beginExecution clears what an earlier execution of the node left.
func (n *Node) beginExecution() {
	n.mu.Lock()
	defer n.mu.Unlock()

	// Its command has not run yet, so a forced stop stops it. Until it has
	// one, a stop ends its context, not the command of the last attempt.
	n.cmdReturned = false
	n.cmd = nil

	// Reset the state. A new attempt also decides again on continue_on.
	n.ResetError()
	if !n.restoreChatOutputs() {
		n.clearOutputValue()
		n.clearOutputsValue()
		n.clearStepOutputsValue()
	}

	// Reset the done flag
	n.done.Store(false)

	// The execution's output starts where the step's logs end now.
	n.setExecutionStart(n.outputs.logSizes())
}

func (n *Node) setupExecutor(ctx context.Context, override ExecutorOverride) (context.Context, executor.Executor, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	var err error
	ctx, err = n.setupStepOutputFile(ctx)
	if err != nil {
		return ctx, nil, err
	}
	if n.Step().Nodes != nil {
		return n.setupNodesExecutor(ctx, override)
	}

	// Evaluate the command and args if not already evaluated
	if err := n.evaluateCommandArgs(ctx); err != nil {
		return ctx, nil, err
	}

	// Evaluate the step configuration if set
	execConfig := n.Step().ExecutorConfig
	cfg, err := evalExecutorConfig(ctx, n.Step())
	if err != nil {
		return ctx, nil, fmt.Errorf("failed to evaluate step configuration: %w", err)
	}
	if execConfig.Type == "template" && n.Step().Script == "" {
		if templateText, ok := cfg["template_ref"]; ok {
			resolvedTemplate, ok := templateText.(string)
			if !ok {
				return ctx, nil, fmt.Errorf("failed to evaluate step configuration: with.template_ref must resolve to a string")
			}
			n.SetScript(resolvedTemplate)
			delete(cfg, "template_ref")
		}
	}
	execConfig.Config = cfg
	n.SetExecutorConfig(execConfig)

	// Evaluate the sub DAG if set
	if child := n.Step().SubDAG; child != nil {
		copy := *child
		if n.Step().Parallel == nil {
			dagName, err := resolveRuntimeString(ctx, child.Name, cmnvalue.SubDAGNameField("sub_dag.name"))
			if err != nil {
				return ctx, nil, fmt.Errorf("failed to eval sub DAG name: %w", err)
			}
			copy.Name = dagName
		}
		n.SetSubDAG(copy)
	}

	// Evaluate script if set
	if script := n.Step().Script; script != "" {
		script, err := resolveRuntimeString(ctx, script, scriptField(ctx, n.Step()))
		if err != nil {
			return ctx, nil, fmt.Errorf("failed to eval script: %w", err)
		}
		n.SetScript(script)
	}

	// Evaluate stdin if set. A path that resolves to nothing, or that still
	// carries a reference, would otherwise be indistinguishable from an unset
	// field and leave the step reading empty standard input.
	if raw := n.Step().Stdin; raw != "" {
		field := cmnvalue.StepArtifactOutputField("stdin")
		resolved, err := resolveRuntimeString(ctx, raw, field)
		if err != nil {
			return ctx, nil, fmt.Errorf("failed to eval stdin: %w", err)
		}
		resolved = strings.TrimSpace(resolved)
		if resolved == "" {
			return ctx, nil, fmt.Errorf("stdin %q resolved to an empty path", raw)
		}
		if field.HasValueReference(resolved) {
			return ctx, nil, fmt.Errorf("stdin %q must resolve before execution", raw)
		}
		n.SetStdin(resolved)
	}

	// Building an executor can already use the values, such as to connect,
	// so a masked read fails the step before.
	if err := maskedReadError(ctx, n); err != nil {
		return ctx, nil, err
	}

	// Create the executor
	cmd, replaced, err := newExecutor(ctx, override, n.Step())
	if err != nil {
		return ctx, nil, err
	}
	n.cmd = cmd

	if err := n.outputs.setupExecutorIO(ctx, cmd, n.NodeData()); err != nil {
		return ctx, nil, fmt.Errorf("failed to set up step output: %w", err)
	}

	// Handle sub DAG execution. A replaced action runs no child, so the
	// step builds and records none.
	if subDAG := n.Step().SubDAG; subDAG != nil && !replaced {
		runParams, err := n.buildChildRunParams(ctx, subDAG)
		if err != nil {
			return ctx, nil, err
		}
		// A child run whose params read a masked output never starts, so it
		// is not recorded.
		if err := maskedReadError(ctx, n); err != nil {
			_ = executor.CloseExecutor(cmd)
			return ctx, nil, err
		}
		// The child runs of a repeat have random IDs. An execution that goes on
		// after its child run waited keeps them, by position.
		if n.IsRepeated() && inChildRerun(ctx, n) {
			runs := n.State().SubRuns
			if len(runs) != len(runParams) {
				return ctx, nil, fmt.Errorf("the step waits on %d child DAG runs, but its items now make %d", len(runs), len(runParams))
			}
			for i, run := range runs {
				runParams[i].RunID = run.DAGRunID
			}
		}
		n.SetSubRuns(subRunsFromParams(runParams))

		if err := n.configureSubDAGExecutor(cmd, runParams); err != nil {
			return ctx, nil, err
		}
	}

	return ctx, cmd, nil
}

// errAgentRunReplaced refuses an executor that override supplies in place of
// an agent.run step: the replacement would not start the agent's CLI through
// the rules of the agent step (Spec 103). The step fails as its action would,
// with exit code 1.
var errAgentRunReplaced = errors.New("a mock cannot run in place of an agent.run step")

// newExecutor builds the step's executor, unless override supplies one in
// place of the step's action. It reports whether override supplied it.
func newExecutor(ctx context.Context, override ExecutorOverride, step ir.Step) (executor.Executor, bool, error) {
	if cmd, ok := replacementExecutor(ctx, override, step); ok {
		if step.AgentRun != nil {
			return nil, true, fmt.Errorf("agent.run step %q: %w", step.Name, errAgentRunReplaced)
		}
		return cmd, true, nil
	}
	cmd, err := executor.NewExecutor(ctx, step)
	return cmd, false, err
}

// replacementExecutor returns the executor override supplies in place of the
// step's action, or false when the step runs its own action.
func replacementExecutor(ctx context.Context, override ExecutorOverride, step ir.Step) (executor.Executor, bool) {
	if override == nil {
		return nil, false
	}
	return override.Executor(ctx, step)
}

func (n *Node) setupStepOutputFile(ctx context.Context) (context.Context, error) {
	n.setStepOutputFile("")

	logDir := filepath.Dir(n.GetStdout())
	if logDir == "" || logDir == "." {
		logDir = os.TempDir()
	}
	if err := os.MkdirAll(logDir, 0o750); err != nil {
		return ctx, fmt.Errorf("failed to create step output directory: %w", err)
	}

	pattern := fmt.Sprintf("%s.%d.*.output",
		fileutil.SafeName(n.Name()),
		n.GetRetryCount(),
	)
	file, err := createStepOutputFile(logDir, pattern, n.Step().Sandboxed())
	if err != nil {
		return ctx, fmt.Errorf("failed to create step output file: %w", err)
	}
	path := file.Name()
	n.setStepOutputFile(path)
	if err := file.Close(); err != nil {
		return ctx, fmt.Errorf("failed to close step output file: %w", err)
	}

	env := GetEnv(ctx)
	env.OutputFile = path
	env.ProgramOutputFile = registry.OutputFilePath(ctx, n.Step())
	return withOutputFileVariable(ctx, env, cmp.Or(env.ProgramOutputFile, path)), nil
}

// withOutputFileVariable returns ctx with env, in which DAGU_OUTPUT_FILE is path.
func withOutputFileVariable(ctx context.Context, env Env, path string) context.Context {
	env.Scope = env.Scope.WithEntry(runenv.EnvKeyDAGUOutputFile, path, cmnvalue.EnvSourceStepEnv)
	return WithEnv(ctx, env)
}

// sandboxOutputFile is the name of the output file of a sandboxed step in
// its folder.
const sandboxOutputFile = "output"

// createStepOutputFile creates the output file of a step in dir, with a name
// of pattern. A sandbox shares folders rather than files, so the file of a
// sandboxed step is alone in a folder of that name.
func createStepOutputFile(dir, pattern string, sandboxed bool) (*os.File, error) {
	if !sandboxed {
		return os.CreateTemp(dir, pattern)
	}
	folder, err := os.MkdirTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(folder, sandboxOutputFile), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // in a folder that MkdirTemp made
	if err != nil {
		return nil, errors.Join(err, fileutil.RemoveAll(folder))
	}
	return file, nil
}

func (n *Node) cleanupStepOutputFile() error {
	path := n.stepOutputFile()
	if path == "" {
		return nil
	}
	n.setStepOutputFile("")
	if n.Step().Sandboxed() {
		// A program of the sandbox can have added files and symbolic links
		// to the folder.
		return sandbox.RemoveAll(filepath.Dir(path))
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func evalExecutorConfig(ctx context.Context, step ir.Step) (map[string]any, error) {
	if step.ExecutorConfig.Type == "template" {
		return evalTemplateConfig(ctx, step.ExecutorConfig.Config, registry.PathInputs(step))
	}
	got, err := resolveRuntimeObject(ctx, step.ExecutorConfig.Config, registry.ConfigField(step, "with"))
	if err != nil {
		return nil, err
	}
	return objectAsConfig(got)
}

func evalTemplateConfig(ctx context.Context, config map[string]any, pathKeys []string) (map[string]any, error) {
	env := GetEnv(ctx)
	scope := env.Scope
	if scope == nil {
		scope = cmnvalue.NewEnvScope(nil, false)
	}
	scope = scope.WithEnvEntries(templateConfigEvalEntries(scope, templateConfigEvalVariables(env)))

	config = maps.Clone(config)
	rawRef, hasRef := config["template_ref"]
	delete(config, "template_ref")

	got, err := resolveRuntimeObjectWithScope(ctx, env, scope, config, cmnvalue.TemplateConfigField("with").WithPathKeys(pathKeys...))
	if err != nil {
		return nil, err
	}
	resolved, err := objectAsConfig(got)
	if err != nil {
		return nil, err
	}
	if !hasRef {
		return resolved, nil
	}

	ref, ok := rawRef.(string)
	if !ok {
		return nil, fmt.Errorf("with.template_ref must be a string")
	}
	env.Scope = scope
	templateText, err := resolverFromEnv(ctx, env).ResolveRef(
		ctx,
		ref,
		cmnvalue.TemplateConfigField("with.template_ref"),
	)
	if err != nil {
		return nil, err
	}
	resolved["template_ref"] = templateText
	return resolved, nil
}

func scriptField(ctx context.Context, step ir.Step) cmnvalue.Field {
	if step.ExecutorConfig.IsVerbatimScript() {
		return cmnvalue.TemplateScriptField("run")
	}
	command := registry.ScriptResolution(ctx, step)
	if step.ExecutorConfig.IsCommand() {
		return cmnvalue.CommandScriptField("run", command)
	}
	return cmnvalue.ShellCommandField("run", command)
}

func resolveRuntimeObjectWithScope(ctx context.Context, env Env, scope *cmnvalue.EnvScope, obj any, field cmnvalue.Field) (any, error) {
	copy := env
	copy.Scope = scope
	return resolverFromEnv(ctx, copy).Object(ctx, obj, field)
}

func objectAsConfig(obj any) (map[string]any, error) {
	config, ok := obj.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("type assertion failed: expected map[string]any, got %T", obj)
	}
	return config, nil
}

// retriedByPolicy reports whether the step's retry policy runs the step again
// after an attempt of the step failed, in this process or, for a retry that the
// parent of the run schedules, in an earlier one.
func (n *Node) retriedByPolicy() bool {
	return n.resumesRetry || !n.State().RetriedAt.IsZero()
}

func (n *Node) configureSubDAGExecutor(cmd executor.Executor, runParams []executor.RunParams) error {
	for i := range runParams {
		runParams[i].Retried = n.retriedByPolicy()
	}
	if n.Step().Parallel == nil {
		dagExecutor, ok := cmd.(executor.DAGExecutor)
		if !ok {
			return fmt.Errorf("action %q does not support sub DAG execution", n.Step().ExecutorConfig.Type)
		}
		dagExecutor.SetParams(runParams[0])
		return nil
	}

	parallelExecutor, ok := cmd.(executor.ParallelExecutor)
	if !ok {
		return fmt.Errorf("action %q does not support parallel execution", n.Step().ExecutorConfig.Type)
	}
	parallelExecutor.SetParamsList(runParams)
	return nil
}

func subRunsFromParams(params []executor.RunParams) []SubDAGRun {
	subRuns := make([]SubDAGRun, len(params))
	for i, run := range params {
		subRuns[i] = SubDAGRun{
			DAGRunID:     run.RunID,
			Params:       run.Params,
			ParallelItem: run.ParallelItem,
			Node:         run.Node,
			DAGName:      run.DAGName,
		}
	}
	return subRuns
}

// evaluateCommandArgs evaluates the command and arguments of the node.
func (n *Node) evaluateCommandArgs(ctx context.Context) error {
	if n.cmdEvaluated.Load() {
		return nil
	}

	step, err := resolveStepCommandArgs(ctx, n.Step())
	if err != nil {
		return err
	}
	n.SetStep(step)
	n.cmdEvaluated.Store(true)
	return nil
}

func resolveStepCommandArgs(ctx context.Context, step ir.Step) (ir.Step, error) {
	if len(step.HarnessPromptFiles) > 0 {
		if step.ExecutorConfig.Type != "harness" || len(step.Commands) > 0 {
			return ir.Step{}, fmt.Errorf("with.prompt_files requires a harness step without an inline prompt")
		}
		var folders *sandbox.Folders
		if step.Sandboxed() {
			shared := SandboxFolders(ctx)
			folders = &shared
		}
		prompt, err := loadHarnessPromptFiles(ctx, step.HarnessPromptFiles, folders)
		if err != nil {
			return ir.Step{}, err
		}
		field := cmnvalue.ShellCommandField("with.prompt_files", registry.CommandResolution(ctx, step))
		if step.AgentRun != nil {
			field = cmnvalue.WorkflowField("with.prompt_files")
		}
		if err := validateHarnessPromptDependencies(ctx, GetEnv(ctx), field, prompt); err != nil {
			return ir.Step{}, err
		}
		if step.AgentRun != nil {
			// The prompt of an agent.run step is a template that its
			// executor resolves, with no command substitution.
			run := *step.AgentRun
			run.Prompt = prompt
			step.AgentRun = &run
		} else {
			step.Commands = []ir.CommandEntry{{CmdWithArgs: prompt}}
		}
		step.HarnessPromptFiles = nil
	}
	// Explicit jq arguments keep filter source literal; config values resolve separately.
	if _, hasArgs := step.ExecutorConfig.Config["args"]; step.ExecutorConfig.Type == "jq" && hasArgs {
		return step, nil
	}
	command := registry.CommandResolution(ctx, step)

	if len(step.Commands) > 0 {
		commands := make([]ir.CommandEntry, len(step.Commands))
		for i, cmdEntry := range step.Commands {
			fieldPath := commandEntryFieldPath(len(step.Commands), i)
			// Each form records its masked reads apart, since only the form
			// the executor runs reads anything.
			directCtx := cmnvalue.TrackMaskedReads(ctx)
			shellCtx := cmnvalue.TrackMaskedReads(ctx)
			commandName := cmdEntry.Command
			if commandName != "" {
				evaluated, err := resolveRuntimeString(directCtx, commandName, cmnvalue.DirectCommandField(fieldPath, command))
				if err != nil {
					return ir.Step{}, fmt.Errorf("failed to eval command: %w", err)
				}
				commandName = evaluated
			}

			args := make([]string, len(cmdEntry.Args))
			for j, arg := range cmdEntry.Args {
				value, err := resolveRuntimeString(directCtx, arg, cmnvalue.DirectCommandField(fieldPath, command))
				if err != nil {
					return ir.Step{}, fmt.Errorf("failed to eval command args: %w", err)
				}
				args[j] = value
			}

			// Evaluate CmdWithArgs if present
			cmdWithArgs := cmdEntry.CmdWithArgs
			if cmdWithArgs != "" {
				evaluated, err := resolveRuntimeString(shellCtx, cmdWithArgs, cmnvalue.ShellCommandField(fieldPath, command))
				if err != nil {
					return ir.Step{}, fmt.Errorf("failed to eval command with args: %w", err)
				}
				if commandFormRunRejectsLineBreak(step) && commandTextHasLineBreak(evaluated) {
					return ir.Step{}, fmt.Errorf("resolved command text for %s contains a line break", fieldPath)
				}
				cmdWithArgs = evaluated
			}
			// A shell runs the command text when one is configured and the
			// step has no script; otherwise the direct form may run.
			if !command.ShellConfigured || cmdWithArgs == "" || step.Script != "" {
				cmnvalue.AddMaskedRead(ctx, cmnvalue.MaskedRead(directCtx))
			}
			cmnvalue.AddMaskedRead(ctx, cmnvalue.MaskedRead(shellCtx))

			commands[i] = ir.CommandEntry{
				Command:     commandName,
				Args:        args,
				CmdWithArgs: cmdWithArgs,
			}
		}
		step.Commands = commands
	}
	return step, nil
}

func commandEntryFieldPath(count, index int) string {
	if count <= 1 {
		return "run"
	}
	return fmt.Sprintf("run[%d]", index)
}

func commandTextHasLineBreak(text string) bool {
	return strings.ContainsAny(text, "\r\n")
}

func commandFormRunRejectsLineBreak(step ir.Step) bool {
	if step.Script != "" {
		return false
	}
	switch step.ExecutorConfig.Type {
	case "", "command", "shell":
		return true
	default:
		return false
	}
}

func (n *Node) Signal(ctx context.Context, sig os.Signal, allowOverride bool) {
	n.Stop(ctx, cmdutil.TerminationFromSignal(sig), allowOverride)
}

// Stop requests that the node's executor stop according to lifecycle intent.
func (n *Node) Stop(ctx context.Context, intent cmdutil.TerminationIntent, allowOverride bool) {
	n.mu.Lock()
	status := n.Status()
	// Cleanup receives forced termination only after its graceful stop.
	if status != ir.NodeRunning && (status != ir.NodeAborted || n.execCancel == nil || !intent.IsForce()) {
		n.mu.Unlock()
		return
	}
	// A forced stop after the command returned has nothing left to stop, so
	// the runner gives the node the outcome of the attempt. The forced stop
	// also ends the context that a next attempt would start under.
	if intent.IsForce() && n.cmd != nil && n.cmdReturned {
		n.mu.Unlock()
		return
	}

	stopIntent := n.stopIntentToSend(intent, allowOverride)
	isTermination := stopIntent.IsTermination()
	if isTermination {
		n.SetStatus(ir.NodeAborted)
	}
	cancel := n.execCancel
	cancelCheck := n.preconditionCancel
	cmd := n.cmd
	n.mu.Unlock()

	if isTermination && cancelCheck != nil {
		cancelCheck()
	}
	if isTermination && cancel != nil && cmd == nil {
		cancel()
	}
	if cmd == nil {
		return
	}

	logger.Info(ctx, "Requesting step stop",
		slog.String("stop-mode", string(stopIntent.Mode)),
		tag.Signal(stopIntent.SignalName()),
		tag.Step(n.Name()),
	)
	if err := stopExecutor(cmd, stopIntent); err != nil {
		logger.Error(ctx, "Failed to stop step",
			tag.Error(err),
			tag.Step(n.Name()),
		)
	}
}

func (n *Node) stopIntentToSend(intent cmdutil.TerminationIntent, allowOverride bool) cmdutil.TerminationIntent {
	if allowOverride && n.SignalOnStop() != "" {
		return intent.WithSignal(syscall.Signal(signal.GetSignalNum(n.SignalOnStop())))
	}
	return intent
}

func stopExecutor(cmd executor.Executor, intent cmdutil.TerminationIntent) error {
	if stopper, ok := cmd.(executor.Stopper); ok {
		return stopper.Stop(intent)
	}
	return cmd.Kill(intent.Signal)
}

func (n *Node) Cancel() {
	n.mu.Lock()
	defer n.mu.Unlock()
	status := n.Status()
	if status == ir.NodeRunning || status.IsWaiting() {
		n.SetStatus(ir.NodeAborted)
	}
}

func (n *Node) SetupEnv(ctx context.Context) context.Context {
	n.mu.RLock()
	defer n.mu.RUnlock()
	env := GetEnv(ctx)
	env.Scope = env.Scope.WithEntry(
		runenv.EnvKeyDAGRunStepStdoutFile, n.GetStdout(), cmnvalue.EnvSourceStepEnv,
	).WithEntry(
		runenv.EnvKeyDAGRunStepStderrFile, n.GetStderr(), cmnvalue.EnvSourceStepEnv,
	)
	return WithEnv(ctx, env)
}

func (n *Node) Prepare(ctx context.Context, logDir string, dagRunID string) error {
	// The token can take a refresh or a coordinator request, which a stop
	// must not wait for, so it is taken before the node's lock.
	outputCtx := withConnectionToken(ctx, n.Step())
	n.mu.Lock()
	defer n.mu.Unlock()

	// Set the log file path
	startedAt := time.Now()
	safeName := fileutil.SafeKey(n.Name())
	timestamp := startedAt.Format("20060102.150405.000")
	postfix := stringutil.TruncString(dagRunID, 8)
	logFilename := fmt.Sprintf("%s.%s.%s", safeName, timestamp, postfix)
	if !fileutil.FileExists(logDir) {
		if err := os.MkdirAll(logDir, 0750); err != nil {
			return fmt.Errorf("failed to create log directory %q: %w", logDir, err)
		}
	}

	logFile := filepath.Join(logDir, logFilename)
	retrying := n.retryLog != ""
	if retrying {
		logFile = n.retryLog
		n.retryLog = ""
	}
	if err := n.Setup(ctx, logFile, startedAt); err != nil {
		return fmt.Errorf("failed to setup node data: %w", err)
	}
	if err := n.outputs.setup(outputCtx, n.NodeData()); err != nil {
		return fmt.Errorf("failed to setup outputs: %w", err)
	}
	n.continueOnStart = 0
	if retrying {
		n.continueOnStart, _ = n.outputs.logSizes()
	}
	if err := n.setupRetryPolicy(ctx); err != nil {
		return fmt.Errorf("failed to setup retry policy: %w", err)
	}
	if err := n.setupRepeatPolicy(ctx); err != nil {
		return fmt.Errorf("failed to setup repeat policy: %w", err)
	}
	return nil
}

// keepChildRuns records the child runs of previous, the state of the node in an
// earlier attempt, until the node starts or ends without starting. Repeated ones
// alone are not kept, since dropEarlierChildRuns could not tell them from those
// of an agent action that runs again.
func (n *Node) keepChildRuns(previous NodeState) {
	if len(previous.SubRuns) == 0 {
		return
	}
	n.SetSubRuns(previous.SubRuns)
	n.AddSubRunsRepeated(previous.SubRunsRepeated...)
}

// showBlocked shows in the status of the node why the run graph keeps it from
// starting. The graph does not read it back.
func (n *Node) showBlocked(state stepState) {
	switch state.blockedBy {
	case outcomeNone, outcomeWaiting, outcomePassed:
		if state.held {
			n.SetStatus(ir.NodeOnHold)
		} else if n.Status() == ir.NodeOnHold {
			n.SetStatus(ir.NodeNotStarted)
		}
		return
	case outcomeFailed:
		n.SetStatus(ir.NodeAborted)
		n.SetError(ErrUpstreamFailed)
	case outcomeAborted:
		n.SetStatus(ir.NodeAborted)
		n.SetError(ErrUpstreamAborted)
	case outcomeRejected:
		n.SetStatus(ir.NodeAborted)
		n.SetError(ErrUpstreamRejected)
	case outcomeSkipped:
		n.SetStatus(ir.NodeSkipped)
		n.SetError(ErrUpstreamSkipped)
	case outcomeNotRouted:
		n.markNotRouted(state.notRoutedBy)
	}
	n.dropEarlierChildRuns()
}

// start marks the node as running, without the child runs of an earlier attempt
// unless it only runs one of them again.
func (n *Node) start(keepChildRuns bool) {
	if !keepChildRuns {
		n.dropEarlierChildRuns()
	}
	n.SetStatus(ir.NodeRunning)
}

// dropEarlierChildRuns drops the child runs of an earlier attempt. A node
// records child runs only after it gets a start time, so child runs on a node
// without one are from an earlier attempt, also after a reload from the store.
func (n *Node) dropEarlierChildRuns() {
	if state := n.State(); state.StartedAt.IsZero() && len(state.SubRuns) > 0 {
		n.clearSubRuns()
	}
}

// ResetForRerun returns the node to its declared definition so it can execute
// again. It clears the command-evaluation cache along with the run state, since
// arguments holding runtime references must be resolved against current values
// rather than those captured on the first attempt. A failed repeat check of the
// previous run is dropped too.
func (n *Node) ResetForRerun(step ir.Step) {
	n.ClearState(step)
	n.cmdEvaluated.Store(false)
	n.setRepeatCheck(nil)
}

// forgetExecution drops what the latest execution left on the node besides its
// state, so that the next one evaluates and runs the step anew.
func (n *Node) forgetExecution() {
	n.cmdEvaluated.Store(false)
	n.setRepeatCheck(nil)
	n.done.Store(false)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.continueOnStart = -1
	n.cmd = nil
	n.cmdReturned = false
}

// resetForAttempt restores the declared step so that the next execution
// resolves its fields against the current context.
func (n *Node) resetForAttempt(step ir.Step) {
	n.SetStep(step)
	n.cmdEvaluated.Store(false)
}

const (
	// settleTurnReceiptTimeout bounds the wait for the lock of a conversation,
	// which a stop of the run does not end.
	settleTurnReceiptTimeout = 5 * time.Second
	// settleTurnReceiptRetries and settleTurnReceiptInterval bound the retries of
	// a receipt that could not be dropped.
	settleTurnReceiptRetries  = 3
	settleTurnReceiptInterval = 100 * time.Millisecond
)

// SettleTurnReceipt drops the receipt of the turn that the latest execution of
// the node ended with, if any, as executor.TurnReceiptSettler tells. It retries a
// failure for a moment, since no later write of the run may do so.
func (n *Node) SettleTurnReceipt(ctx context.Context) error {
	n.mu.RLock()
	settler, ok := n.cmd.(executor.TurnReceiptSettler)
	n.mu.RUnlock()
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTurnReceiptTimeout)
	defer cancel()
	policy := backoff.NewConstantBackoffPolicy(settleTurnReceiptInterval)
	policy.MaxRetries = settleTurnReceiptRetries
	return backoff.Retry(ctx, settler.SettleTurnReceipt, policy, nil)
}

func (n *Node) Teardown() error {
	// Atomically mark as done to prevent concurrent teardown
	if !n.done.CompareAndSwap(false, true) {
		return nil
	}

	err := n.outputs.closeResources()
	if err != nil {
		n.mu.RLock()
		err = markUnsettled(n.cmd, err)
		n.mu.RUnlock()
		n.SetError(err)
	}

	return err
}

// LogContainsPattern checks if any of the given patterns exist in the node's log file.
// If a pattern starts with "regexp:", it will be treated as a regular expression.
// Returns false if no log file exists or no pattern is found.
// Returns error if there are issues reading the file or invalid regex pattern.
func (n *Node) LogContainsPattern(ctx context.Context, patterns []string) (bool, error) {
	return n.logContainsPattern(ctx, patterns, 0)
}

func (n *Node) logContainsPattern(ctx context.Context, patterns []string, start int64) (bool, error) {
	if len(patterns) == 0 {
		return false, nil
	}

	// Get the log filename and check if it exists
	logFilename := n.outputs.StdoutFile()
	if logFilename == "" {
		return false, nil
	}

	// Open the log file
	file, err := os.Open(logFilename) //nolint:gosec
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to open log file: %w", err)
	}
	defer func() {
		_ = file.Close()
	}()

	if start > 0 {
		if _, err := file.Seek(start, io.SeekStart); err != nil {
			return false, fmt.Errorf("seek to step retry output: %w", err)
		}
	}

	// Get maxOutputSize from DAG configuration
	var maxOutputSize = defaultMaxOutputSizeBytes
	if rCtx, ok := LookupDAGContext(ctx); ok && rCtx.DAG != nil && rCtx.DAG.MaxOutputSize > 0 {
		maxOutputSize = rCtx.DAG.MaxOutputSize
	}

	// Create scanner with default buffer, but configure max size based on DAG config
	scanner := bufio.NewScanner(file)
	// Set scanner buffer to handle lines up to maxOutputSize
	// Start with default 64KB initial buffer, but allow growth up to maxOutputSize
	scanner.Buffer(make([]byte, 0, 64*1024), maxOutputSize)

	// Use the logLock to prevent concurrent file operations
	n.outputs.lock()
	defer n.outputs.unlock()

	if stringutil.MatchPatternScanner(ctx, scanner, patterns) {
		return true, nil
	}

	if err := scanner.Err(); err != nil {
		return false, fmt.Errorf("failed to read log file: %w", err)
	}

	return false, nil
}

var (
	nextNodeID = 1
	nextNodeMu sync.Mutex
)

func getNextNodeID() int {
	nextNodeMu.Lock()
	defer nextNodeMu.Unlock()
	v := nextNodeID
	nextNodeID++
	return v
}

func (n *Node) Init() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.id == 0 {
		n.id = getNextNodeID()
	}
}

// BuildSubDAGRuns constructs the sub DAG runs based on parallel configuration.
func (n *Node) BuildSubDAGRuns(ctx context.Context, subDAG *ir.SubDAG) ([]SubDAGRun, error) {
	runParams, err := n.buildChildRunParams(ctx, subDAG)
	if err != nil {
		return nil, err
	}
	return subRunsFromParams(runParams), nil
}

func (n *Node) buildChildRunParams(ctx context.Context, subDAG *ir.SubDAG) ([]executor.RunParams, error) {
	passedEnv, err := resolveSubDAGPassEnv(ctx, subDAG.PassEnv)
	if err != nil {
		return nil, err
	}
	parallel := n.Step().Parallel

	// Single sub DAG execution (non-parallel)
	if parallel == nil {
		params, identity, err := resolveSubDAGParams(ctx, GetEnv(ctx).Scope, subDAG.Params, cmnvalue.SubDAGParamsField("sub_dag.params"))
		if err != nil {
			return nil, fmt.Errorf("failed to eval sub dag params: %w", err)
		}
		dagName := subDAG.Name
		repeated := n.IsRepeated()
		if repeated && !inChildRerun(ctx, n) && len(n.State().SubRuns) > 0 {
			n.AddSubRunsRepeated(n.State().SubRuns[0])
		}
		workerSelector, err := resolveWorkerSelector(
			ctx,
			GetEnv(ctx).Scope,
			n.Step().WorkerSelector,
		)
		if err != nil {
			return nil, err
		}
		dagRunID := GenerateSubDAGRunIDForTarget(ctx, dagName, identity, repeated)
		return []executor.RunParams{{
			RunID:          dagRunID,
			Params:         params,
			DAGName:        dagName,
			WorkerSelector: workerSelector,
			PassedEnv:      passedEnv,
		}}, nil
	}

	// Parallel execution
	var items []any

	// Handle variable reference
	if parallel.Variable != "" {
		value, err := resolveRuntimeString(ctx, parallel.Variable, cmnvalue.ParallelItemField("parallel.variable"))
		if err != nil {
			return nil, fmt.Errorf("failed to eval parallel variable %q: %w", parallel.Variable, err)
		}

		var parsedItems []string
		if parallel.Separator != "" {
			// An explicit separator splits on that separator alone, so an item
			// may contain other delimiter characters without being split.
			separator, ok := stringutil.ParseSeparatorName(parallel.Separator)
			if !ok {
				return nil, fmt.Errorf("unknown parallel separator %q", parallel.Separator)
			}
			parsedItems = stringutil.SplitBySeparator(value, separator)
		} else {
			// Parse the value using smart separator detection
			parsedItems, err = stringutil.ParseSeparatedValues(value)
			if err != nil {
				return nil, fmt.Errorf("failed to parse parallel variable %q: %w", parallel.Variable, err)
			}
		}
		for _, item := range parsedItems {
			items = append(items, item)
		}
	} else if len(parallel.Items) > 0 {
		// Handle static items
		for _, item := range parallel.Items {
			if item.Value != "" {
				value, err := resolveRuntimeString(ctx, item.Value, cmnvalue.ParallelItemField("parallel.items.value"))
				if err != nil {
					return nil, fmt.Errorf("failed to eval parallel item value %q: %w", item.Value, err)
				}
				items = append(items, value)
			} else if len(item.Params) > 0 {
				// evaluate each value in Params
				m := make(map[string]string)
				for key, value := range item.Params {
					evaluatedValue, err := resolveRuntimeString(ctx, value, cmnvalue.ParallelItemParamField("parallel.items.params."+key))
					if err != nil {
						return nil, fmt.Errorf("failed to eval parallel item param %q: %w", key, err)
					}
					m[key] = evaluatedValue
				}
				// Convert to JSON string
				paramData, err := json.Marshal(m)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal params: %w", err)
				}
				items = append(items, json.RawMessage(paramData))
			}
		}
	}

	// Validate we have items
	if len(items) == 0 {
		return nil, fmt.Errorf("parallel execution requires at least one item")
	}

	// Validate maximum number of items
	const maxParallelItems = 1000
	if len(items) > maxParallelItems {
		return nil, fmt.Errorf("parallel execution exceeds maximum limit: %d items (max: %d)", len(items), maxParallelItems)
	}

	// Child runs keep the order of the item that first produced them, so the
	// aggregate output arrays and the persisted sub-run list address items the
	// same way on every run. The index map only coalesces duplicate items.
	var runParams []executor.RunParams
	indexByID := make(map[string]int)
	repeated := n.IsRepeated()

	if repeated && !inChildRerun(ctx, n) {
		n.AddSubRunsRepeated(n.State().SubRuns...)
	}

	for i, item := range items {
		param, err := n.ItemToParam(item)
		if err != nil {
			return nil, fmt.Errorf("failed to process item %d: %w", i, err)
		}

		variables := map[string]string{
			"ITEM": param,
		}

		env := GetEnv(ctx)
		scope := env.Scope
		if scope == nil {
			scope = cmnvalue.NewEnvScope(nil, false)
		}
		scope = scope.WithEntries(variables, cmnvalue.EnvSourceStepEnv)

		dagName, err := resolveWithEnvScope(ctx, env, scope, subDAG.Name, cmnvalue.ParallelSubDAGField("parallel.sub_dag.name"))
		if err != nil {
			return nil, fmt.Errorf("failed to eval sub dag name: %w", err)
		}

		// Merge the item param with the step's params if they exist
		finalParams, identity := param, param
		parallelItem := ""
		if subDAG.Params != "" {
			finalParams, identity, err = resolveSubDAGParams(ctx, scope, subDAG.Params, cmnvalue.ParallelSubDAGField("parallel.sub_dag.params"))
			if err != nil {
				return nil, fmt.Errorf("failed to eval step params: %w", err)
			}
			parallelItem = param
		}

		workerSelector, err := resolveWorkerSelector(ctx, scope, n.Step().WorkerSelector)
		if err != nil {
			return nil, err
		}

		// Items that resolve to the same child run but carry different item
		// values are separate runs, so give them separate ids before asking
		// whether anything actually coalesces.
		dagRunID := GenerateSubDAGRunIDForTarget(ctx, dagName, identity, repeated)
		if idx, ok := indexByID[dagRunID]; ok && runParams[idx].ParallelItem != parallelItem {
			dagRunID = GenerateSubDAGRunIDForTarget(ctx, dagName, identity+"\x00"+parallelItem, repeated)
		}
		if idx, ok := indexByID[dagRunID]; ok &&
			!maps.Equal(runParams[idx].WorkerSelector, workerSelector) {
			return nil, fmt.Errorf(
				"parallel items resolve to the same sub-DAG run %q with different worker selectors",
				dagRunID,
			)
		}
		runParam := executor.RunParams{
			RunID:          dagRunID,
			Params:         finalParams,
			ParallelItem:   parallelItem,
			DAGName:        dagName,
			WorkerSelector: workerSelector,
			PassedEnv:      passedEnv,
		}
		if idx, ok := indexByID[dagRunID]; ok {
			runParams[idx] = runParam
			continue
		}
		indexByID[dagRunID] = len(runParams)
		runParams = append(runParams, runParam)
	}

	return runParams, nil
}

// isNonPassableEnvKey reports whether a name is never carried to a child run.
// Reserved internal transport names would collide with the child's own
// transport values, run-managed names describe the parent run and the host it
// executes on, and tool-managed names point at the parent host's resolved
// toolset.
func isNonPassableEnvKey(key string) bool {
	// Whatever crosses must be a name a child could declare itself, which is
	// also what the name-list form accepts. Scope entries are not limited to
	// that shape: positional params are held under "1", "2", and so on.
	return !cmnvalue.ValidEnvName(key) ||
		strings.HasPrefix(strings.ToUpper(key), ir.ReservedEnvPrefix) ||
		runenv.IsNonTransferableRunEnvKey(key) ||
		dagutools.IsManagedEnvKey(key)
}

// resolveSubDAGPassEnv resolves the "KEY=value" pairs a child run receives
// through the step's opt-in pass_env field.
//
// The whole-environment form carries values the workflow itself declared.
// Secrets, host process values, Dagu-managed run values, and runtime-profile
// values are excluded because they are either sensitive or describe the parent
// run and the host executing it rather than the child.
//
// The name-list form resolves each entry against the environment scope visible
// to the calling step. It never reads the Dagu process environment directly,
// because that would bypass the operator-controlled base environment allowlist.
//
// Resolving a name to a secret fails the step. Passing one would write the
// value to the coordinator dispatch record and hand the child a value it cannot
// know to mask, so the child must declare the secret itself instead.
func resolveSubDAGPassEnv(ctx context.Context, passEnv *ir.SubDAGPassEnv) ([]string, error) {
	if passEnv == nil {
		return nil, nil
	}
	if passEnv.All {
		all := GetDAGContext(ctx).PassableEnvs()
		envs := make([]string, 0, len(all))
		for _, env := range all {
			key, _, _ := strings.Cut(env, "=")
			if isNonPassableEnvKey(key) {
				continue
			}
			envs = append(envs, env)
		}
		return envs, nil
	}
	// Read the step scope only when one exists. Asking for it unconditionally
	// would build a fallback scope backed by the raw process environment, which
	// is the boundary this field must not cross.
	scope := GetDAGContext(ctx).EnvScope
	if stepEnv, ok := LookupEnv(ctx); ok {
		scope = stepEnv.Scope
	}
	var envs []string
	for _, name := range passEnv.Names {
		if isNonPassableEnvKey(name) {
			logger.Warn(ctx, "pass_env variable is reserved or host-local and was not passed",
				tag.String("env", name))
			continue
		}
		entry, ok := scope.GetEntry(name)
		if !ok {
			logger.Warn(ctx, "pass_env variable not found in the parent environment",
				tag.String("env", name))
			continue
		}
		if entry.Source == cmnvalue.EnvSourceSecret {
			return nil, fmt.Errorf(
				"pass_env cannot pass %q because it is a secret in this run; declare it in the child DAG's secrets instead",
				name)
		}
		envs = append(envs, name+"="+entry.Value)
	}
	return envs, nil
}

func resolveWorkerSelector(
	ctx context.Context,
	scope *cmnvalue.EnvScope,
	selector map[string]string,
) (map[string]string, error) {
	if len(selector) == 0 {
		return nil, nil
	}
	if scope == nil {
		scope = cmnvalue.NewEnvScope(nil, false)
	}

	resolver := ValueResolverWithScope(ctx, scope)
	field := cmnvalue.WorkflowField("worker_selector")
	resolved := make(map[string]string, len(selector))
	for rawKey, rawValue := range selector {
		key, err := resolver.String(ctx, rawKey, field)
		if err != nil {
			return nil, fmt.Errorf("failed to eval worker selector key %q: %w", rawKey, err)
		}
		value, err := resolver.String(ctx, rawValue, field)
		if err != nil {
			return nil, fmt.Errorf("failed to eval worker selector value %q: %w", rawValue, err)
		}

		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("worker selector key %q resolved to an empty key", rawKey)
		}
		if _, ok := resolved[key]; ok {
			return nil, fmt.Errorf("worker selector keys resolve to duplicate key %q", key)
		}
		resolved[key] = strings.TrimSpace(value)
	}
	return resolved, nil
}

// ItemToParam converts a parallel item to a parameter string
func (n *Node) ItemToParam(item any) (string, error) {
	switch v := item.(type) {
	case string:
		return v, nil
	case int, int8, int16, int32, int64:
		return fmt.Sprintf("%d", v), nil
	case uint, uint8, uint16, uint32, uint64:
		return fmt.Sprintf("%d", v), nil
	case float32, float64:
		return fmt.Sprintf("%g", v), nil
	case bool:
		return fmt.Sprintf("%t", v), nil
	case nil:
		return "null", nil
	case json.RawMessage:
		// Already JSON, return as string
		return string(v), nil
	default:
		// For complex types, marshal to JSON
		data, err := json.Marshal(v)
		if err != nil {
			return "", fmt.Errorf("failed to marshal item to JSON: %w", err)
		}
		return string(data), nil
	}
}

type RetryPolicy struct {
	Limit     int
	Interval  time.Duration
	ExitCodes []int
	OnTimeout bool
}

// ShouldRetry reports whether a failed attempt whose command exited with
// exitCode is retried: any failed attempt when the policy lists no exit codes,
// and otherwise one whose exit code it lists.
func (r *RetryPolicy) ShouldRetry(exitCode int) bool {
	return len(r.ExitCodes) == 0 || slices.Contains(r.ExitCodes, exitCode)
}

func (n *Node) setupRetryPolicy(ctx context.Context) error {
	var limit int
	var interval time.Duration
	var exitCodes []int

	step := n.Step()
	if runsOnEachNode(step) {
		return nil
	}
	if step.RetryPolicy.Limit > 0 {
		limit = step.RetryPolicy.Limit
	}

	if step.RetryPolicy.Interval > 0 {
		interval = step.RetryPolicy.Interval
	}

	if len(step.RetryPolicy.ExitCodes) > 0 {
		exitCodes = step.RetryPolicy.ExitCodes
	}

	// Evaluate the configuration if it's configured as a string
	// e.g. environment variable or command substitution
	if step.RetryPolicy.LimitStr != "" {
		v, err := resolveRuntimeInt(ctx, step.RetryPolicy.LimitStr, cmnvalue.RetryIntegerField("retryPolicy.limit"))
		if err != nil {
			return fmt.Errorf("failed to substitute retry limit %q: %w", step.RetryPolicy.LimitStr, err)
		}

		limit = v
	}

	if step.RetryPolicy.IntervalSecStr != "" {
		v, err := resolveRuntimeInt(ctx, step.RetryPolicy.IntervalSecStr, cmnvalue.RetryIntegerField("retryPolicy.intervalSec"))
		if err != nil {
			return fmt.Errorf("failed to substitute retry interval %q: %w", step.RetryPolicy.IntervalSecStr, err)
		}

		interval, err = ir.DurationFromSeconds(int64(v))
		if err != nil {
			return fmt.Errorf("invalid retry interval %q (%d): %w", step.RetryPolicy.IntervalSecStr, v, err)
		}
	}

	n.retryPolicy = RetryPolicy{
		Limit:     limit,
		Interval:  interval,
		ExitCodes: exitCodes,
		OnTimeout: step.RetryPolicy.OnTimeout,
	}

	// Persist the evaluated retry policy so status snapshots carry the concrete
	// values even when the DAG used string-based retry settings.
	step.RetryPolicy.Limit = limit
	step.RetryPolicy.Interval = interval
	step.RetryPolicy.ExitCodes = exitCodes
	n.SetStep(step)

	return nil
}

func (n *Node) setupRepeatPolicy(ctx context.Context) error {
	step := n.Step()
	rp := step.RepeatPolicy

	if rp.LimitStr != "" {
		v, err := resolveRuntimeInt(ctx, rp.LimitStr, cmnvalue.RepeatIntegerField("repeatPolicy.limit"))
		if err != nil {
			return fmt.Errorf("failed to substitute repeat limit %q: %w", rp.LimitStr, err)
		}
		rp.Limit = v
	}

	if rp.IntervalStr != "" {
		v, err := resolveRuntimeInt(ctx, rp.IntervalStr, cmnvalue.RepeatIntegerField("repeatPolicy.interval"))
		if err != nil {
			return fmt.Errorf("failed to substitute repeat interval %q: %w", rp.IntervalStr, err)
		}
		rp.Interval = time.Duration(v) * time.Second
	}

	if rp.MaxIntervalStr != "" {
		v, err := resolveRuntimeInt(ctx, rp.MaxIntervalStr, cmnvalue.RepeatIntegerField("repeatPolicy.maxInterval"))
		if err != nil {
			return fmt.Errorf("failed to substitute repeat max_interval %q: %w", rp.MaxIntervalStr, err)
		}
		rp.MaxInterval = time.Duration(v) * time.Second
	}

	step.RepeatPolicy = rp
	n.SetStep(step)

	return nil
}

// SetBypassPreconditions marks the node to skip step precondition evaluation
// when it executes. It is in-memory only and does not persist into node state.
func (n *Node) SetBypassPreconditions(bypass bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.bypassPreconditions = bypass
}

// BypassPreconditions reports whether the node skips step precondition
// evaluation.
func (n *Node) BypassPreconditions() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.bypassPreconditions
}

// notRoutedError reports the routers that did not route a step (Spec 040).
type notRoutedError struct {
	routers []string
}

func (e *notRoutedError) Error() string {
	return "not routed by " + strings.Join(e.routers, ", ")
}

func (e *notRoutedError) Unwrap() error { return ErrConditionNotMet }

// evalRoutes checks that each router in routes picks the node. When one does
// not, it returns a *notRoutedError naming every router that does not.
func (n *Node) evalRoutes(ctx context.Context, routes []stepRoute) error {
	if len(routes) == 0 || n.BypassPreconditions() {
		return nil
	}
	shell := GetEnv(ctx).Shell(ctx)
	checkCtx, stopCheck := n.watchPreconditionStop(ctx)
	defer stopCheck()
	var routers []string
	for _, route := range routes {
		err := EvalCondition(checkCtx, shell, route.condition)
		switch {
		case err == nil:
		case checkCtx.Err() != nil:
			return fmt.Errorf("%w: %w", errConditionInterrupted, checkCtx.Err())
		case errors.Is(err, ErrConditionNotMet):
			routers = append(routers, route.router)
		default:
			return fmt.Errorf("failed to evaluate the route of router %q: %w", route.router, err)
		}
	}
	if len(routers) > 0 {
		err := &notRoutedError{routers: routers}
		logger.Infof(ctx, "Skipping \"%s\": %v", n.Name(), err)
		return err
	}
	return nil
}

// evalPreconditions checks the node's preconditions. A non-nil scripted is
// the outcome of each one that runs a command, which then does not run.
func (node *Node) evalPreconditions(ctx context.Context, scripted *bool) error {
	conditions := node.Step().Preconditions
	if len(conditions) == 0 {
		return nil
	}
	if node.BypassPreconditions() {
		logger.Infof(ctx, "Bypassing preconditions for \"%s\"", node.Name())
		return nil
	}
	logger.Infof(ctx, "Checking preconditions for \"%s\"", node.Name())
	env := GetEnv(ctx)
	shell := env.Shell(ctx)
	checkCtx, stopCheck := node.watchPreconditionStop(ctx)
	results, err := evaluateConditions(checkCtx, shell, conditions, scripted)
	stopCheck()
	node.SetPreconditionResults(results)
	if err != nil {
		logger.Infof(ctx, "Preconditions failed for \"%s\"", node.Name())
		return err
	}
	return nil
}
