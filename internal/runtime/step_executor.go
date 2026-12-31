// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/modelusage"
)

var errNodeExecutionAborted = errors.New("node execution aborted before start")

// liveModelUsageInterval is how often, at most, a step that reports no
// progress of its own has its model usage written while it runs. Tests
// shorten it.
var liveModelUsageInterval = 5 * time.Second

// ExecutorOverride supplies executors that run in place of step actions.
type ExecutorOverride interface {
	// Executor returns the executor that runs in place of the step's action
	// for one execution, or false when the step runs its own action. It
	// answers the same way for every execution of a step, since a step's
	// state, such as its child runs, assumes one kind of action. The
	// step's fields are resolved as they are for its own action. On a step
	// that starts child runs, such as dag.run, parallel, or a step with
	// nodes, the executor replaces every child run, so none starts or is
	// recorded.
	Executor(ctx context.Context, step ir.Step) (executor.Executor, bool)
}

// StepExecutor owns a single step execution attempt.
//
// The scheduler-facing Runner decides when a node should run. StepExecutor owns
// the executor-specific protocol for setting up one run, passing executor
// context, collecting executor side channels, and capturing outputs.
type StepExecutor struct {
	// override supplies executors in place of step actions. Nil builds each
	// step's own.
	override ExecutorOverride
}

// NewStepExecutor creates a StepExecutor.
func NewStepExecutor() *StepExecutor {
	return &StepExecutor{}
}

// Execute runs one node execution attempt and stores executor side effects on
// the node. Runner owns scheduling, retries, repeats, and final DAG-state
// decisions; StepExecutor only preserves executor-provided status overrides.
func (e *StepExecutor) Execute(ctx context.Context, node *Node, onSetup ...func()) error {
	return e.execute(ctx, node, onSetup, nil)
}

// ExecuteWithProgress runs a step and reports live executor side-channel updates.
func (e *StepExecutor) ExecuteWithProgress(ctx context.Context, node *Node, onSetup, onProgress func()) error {
	var setup []func()
	if onSetup != nil {
		setup = append(setup, onSetup)
	}
	return e.execute(ctx, node, setup, onProgress)
}

func (e *StepExecutor) execute(ctx context.Context, node *Node, onSetup []func(), onProgress func()) (retErr error) {
	// Every return hands the runner, its logs, and the CLI the error with
	// the step's connection tokens masked, as the step records it.
	defer func() { retErr = node.outputs.maskError(retErr) }()
	attemptStarted := time.Now()
	node.SetStatusDetails(nil)
	node.SetConnectionCause(nil)
	ctx, cancel, stepTimeout := node.setupContextWithTimeout(ctx)
	defer cancel()
	defer func(stepCtx context.Context) { retErr = markStepTimeout(stepCtx, retErr) }(ctx)

	// Every model call the step makes adds to its meter, which goes on from
	// what the step's earlier attempts used. The executor is created with
	// this context, since some keep the context they are made with.
	meter := modelusage.NewMeter(node.ModelUsage())
	ctx = modelusage.WithMeter(ctx, meter)
	defer func() { node.SetModelUsage(meter.Snapshot()) }()
	ctx, connectionRecord := watchConnection(ctx, node.Step())
	defer func() { node.SetConnection(connectionRecord()) }()
	ctx, mcpRecord := watchMCP(ctx, node.Step())
	defer func() { node.SetMCPUse(mcpRecord()) }()
	ctx, sandboxRecord := watchSandbox(ctx, node.Step())
	defer func() { node.SetSandbox(sandboxRecord()) }()

	if err := preRunAbortErr(ctx, node); err != nil {
		return recordPreRunAbort(ctx, node, err, stepTimeout, attemptStarted)
	}

	node.beginExecution()
	stepEnv := GetEnv(ctx)
	stepEnv.logMasker = node.outputs.logMasker()
	ctx = WithEnv(ctx, stepEnv)

	// The step's fields and its executor use the credentials, so the step gets
	// them first. The close runs last, once the process has ended.
	node.setIdentities(nil)
	ctx, identities, err := startIdentities(ctx, node, e.override)
	defer func() { identities.close(ctx, retErr) }()
	if err != nil {
		if abortErr := preRunAbortErr(ctx, node); abortErr != nil {
			return recordPreRunAbort(ctx, node, abortErr, stepTimeout, attemptStarted)
		}
		err = wrapStepSetupError(err)
		node.SetError(err)
		return err
	}

	// Registered before setupExecutor, which creates the output file, so
	// that a panic while it builds the executor still removes the file.
	defer func() {
		if cleanupErr := node.cleanupStepOutputFile(); cleanupErr != nil {
			logger.Warn(ctx, "Failed to remove step output file",
				tag.Step(node.Name()),
				tag.Error(cleanupErr))
		}
	}()
	// The step as written, before setupExecutor resolves its references.
	declared := node.Step()
	ctx, cmd, err := node.setupExecutor(ctx, e.override)
	if errors.Is(err, errStepNotListed) {
		node.SetStatus(ir.NodeSkipped)
		node.SetSkippedByNodeList(true)
		GetDAGContext(ctx).NodeList.MarkSkipped()
		logger.Info(ctx, "Step skipped: the run's node list names none of its nodes", tag.Step(node.Name()))
		return nil
	}
	if errors.Is(err, errAgentRunReplaced) {
		node.SetError(err)
		node.SetExitCode(1)
		return err
	}
	if err != nil {
		// Setup can fail on starred text, which the masked read explains.
		err = preferMaskedRead(ctx, node, wrapStepSetupError(err))
		node.SetError(err)
		return err
	}

	defer func() {
		if closeErr := executor.CloseExecutor(cmd); closeErr != nil {
			logger.Warn(ctx, "Failed to close executor",
				tag.Step(node.Name()),
				tag.Error(closeErr))
		}
	}()
	if err := maskedReadError(ctx, node); err != nil {
		node.SetError(err)
		return err
	}
	cmnvalue.RejectMaskedReads(ctx)

	// Notify after executor setup so SubRuns (set for subDAG steps) are
	// persisted to storage before the executor starts running.
	for _, fn := range onSetup {
		if fn != nil {
			fn()
		}
	}

	if err := preRunAbortErr(ctx, node); err != nil {
		return recordPreRunAbort(ctx, node, err, stepTimeout, attemptStarted)
	}

	e.setupExecutorSideChannels(cmd, node)
	if progressAware, ok := cmd.(executor.ProgressCallbackAware); ok {
		progressAware.SetProgressCallback(func() {
			e.captureLiveExecutorSideChannels(cmd, node)
			node.SetModelUsage(meter.Snapshot())
			if onProgress != nil {
				onProgress()
			}
		})
	} else if onProgress != nil {
		// An executor that reports no progress of its own, such as a chat
		// step, has its model usage reported while it runs.
		flusher := meter.StartFlusher(liveModelUsageInterval, func(usage *ir.StepModelUsage) {
			node.SetModelUsage(usage)
			onProgress()
		})
		defer flusher.Stop()
	}

	flusher := node.startOutputFlusher()
	defer func() {
		node.stopOutputFlusher(flusher)
	}()

	exitCode, err := node.runCommand(ctx, cmd, stepTimeout)
	err = markUnsettled(cmd, err)
	node.dropStashedChatOutputs()
	var failOnErr error
	if err == nil {
		failOnErr = markUnsettled(cmd, node.failOnError(cmd, exitCode))
		err = failOnErr
	} else if ctx.Err() == nil {
		err = withDAGDirHints(ctx, declared, err)
	}
	node.SetError(err)
	node.SetExitCode(exitCode)

	e.captureExecutorSideChannels(cmd, node)
	if outputErr := captureStepOutputs(ctx, cmd, node, err == nil); outputErr != nil {
		if outputErr = markUnsettled(cmd, outputErr); err == nil {
			node.SetError(outputErr)
		}
		// The attempt fails, so it publishes nothing, including the outputs
		// its action published before it failed.
		node.clearOutputsValue()
		node.clearStepOutputsValue()
		if executor.IsUnsettled(err) {
			// An unsettled step is not retried.
			return errors.Join(err, outputErr)
		}
		if failOnErr != nil {
			// The retry decision still sees the fail_on failure.
			return errors.Join(err, outputErr)
		}
		return outputErr
	}

	// A step failed by fail_on stays failed, though its executor reports
	// success.
	var statusErr error
	if failOnErr == nil {
		statusErr = node.determineNodeStatus(cmd)
	}
	if execErr := node.Error(); execErr != nil {
		return execErr
	}
	return statusErr
}

// markUnsettled returns err, a failure of the step after cmd ran, as
// unsettled when cmd tells that another attempt could do its work twice.
func markUnsettled(cmd executor.Executor, err error) error {
	if u, ok := cmd.(executor.Unsettler); ok && err != nil && u.Unsettled() {
		return executor.Unsettled(err)
	}
	return err
}

// captureStepOutputs publishes the step's named outputs once its executor has
// returned, and returns the error that fails the attempt while doing so.
// executorSucceeded reports that the executor returned no error.
func captureStepOutputs(ctx context.Context, cmd executor.Executor, node *Node, executorSucceeded bool) error {
	// Dagu resolves the output fields on the host, after the program has ended.
	if env := GetEnv(ctx); env.ProgramOutputFile != "" {
		ctx = withOutputFileVariable(ctx, env, env.OutputFile)
	}

	declaredOutputsValue, hasDeclaredOutputs, err := captureExecutorOutputs(ctx, cmd, node)
	if err != nil {
		if executorSucceeded {
			node.SetError(err)
		}
		return err
	}

	// An executor that publishes every named output of its step replaces the
	// output file and the step's output fields as their source.
	publisher, publishesOutputs := cmd.(executor.NamedOutputsPublisher)
	if executorSucceeded && !publishesOutputs {
		// The executor's outputs come first and keep a name that the output
		// file also writes, so an agent cannot rewrite the tool_calls that
		// agent.run records.
		if hasDeclaredOutputs {
			node.setStepOutputsValue(declaredOutputsValue)
		}
		if err := node.captureDeclaredStepOutputs(ctx); err != nil {
			node.SetError(err)
			return err
		}
	}

	// An output field is resolved after the run and can read a masked value.
	if publishesOutputs {
		err = node.capturePublishedOutputs(ctx, publisher.NamedOutputs())
	} else {
		err = node.captureOutput(ctx)
	}
	if err != nil {
		return preferMaskedRead(ctx, node, err)
	}
	// An executor can resolve a field while it runs.
	if err := maskedReadError(ctx, node); err != nil {
		node.SetError(err)
		return err
	}
	return nil
}

func preRunAbortErr(ctx context.Context, node *Node) error {
	if node.Status() == ir.NodeAborted {
		return errNodeExecutionAborted
	}
	return ctx.Err()
}

func recordPreRunAbort(ctx context.Context, node *Node, err error, stepTimeout time.Duration, attemptStarted time.Time) error {
	if stepTimeout > 0 && errors.Is(err, context.DeadlineExceeded) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		exitCode, timeoutErr := node.handleTimeout(ctx, node.Step(), stepTimeout, time.Since(attemptStarted))
		node.SetExitCode(exitCode)
		return timeoutErr
	}

	node.SetError(err)
	return err
}

// stepTimeoutError is the error of an attempt that the step's own timeout
// ended, rather than a DAG timeout, a run deadline, or a deadline of the
// executor's own. Its text is that of the attempt's error.
type stepTimeoutError struct {
	err error
}

func (e *stepTimeoutError) Error() string { return e.err.Error() }

func (e *stepTimeoutError) Unwrap() error { return e.err }

// markStepTimeout returns err, the error of an attempt run with stepCtx, as a
// stepTimeoutError when it is a timeout that the step's own timeout caused.
func markStepTimeout(stepCtx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(context.Cause(stepCtx), errStepTimeout) {
		return &stepTimeoutError{err: err}
	}
	return err
}

// isStepTimeout reports whether err is the error of an attempt that the
// step's own timeout ended.
func isStepTimeout(err error) bool {
	_, ok := errors.AsType[*stepTimeoutError](err)
	return ok
}

func wrapStepSetupError(err error) error {
	return &stepSetupError{err: err}
}

type stepSetupError struct {
	err error
}

func (e *stepSetupError) Error() string {
	return "failed to set up step: " + e.err.Error()
}

func (e *stepSetupError) Unwrap() error {
	return e.err
}

func (e *StepExecutor) setupExecutorSideChannels(cmd executor.Executor, node *Node) {
	if chatHandler, ok := cmd.(executor.ChatMessageHandler); ok {
		if messages := node.GetChatMessages(); len(messages) > 0 {
			chatHandler.SetContext(messages)
		}
	}
	if agentHandler, ok := cmd.(executor.AgentSessionHandler); ok {
		agentHandler.SetAgentSession(node.GetAgentSession())
	}
	if aware, ok := cmd.(executor.SecretMaskerAware); ok {
		aware.SetSecretMasker(node.outputs.addSecrets)
	}
	if aware, ok := cmd.(executor.StdoutLogAware); ok {
		aware.SetStdoutLog(node.GetStdout())
	}

	aware, readsCheck := cmd.(executor.RepeatCheckAware)
	node.readsRepeatCheck.Store(readsCheck)
	if readsCheck {
		if check, ok := node.repeatCheckResult(); ok {
			aware.SetRepeatCheck(check)
		}
	}

	state := node.State()
	if aware, ok := cmd.(executor.ChatTurnAware); ok {
		if message := state.Chat.PendingMessage(); message != nil {
			aware.SetChatMessage(*message)
		}
	}

	// Executors turn feedback into the request they send, in place of or on top
	// of the step's own prompt. Only a step that ran has work for it to revise; a
	// step first running after a push-back keeps its prompt, and can still read
	// the feedback from its environment.
	if state.ApprovalIteration <= 0 || state.PushBackPreviousStdout == "" {
		return
	}

	if pbHandler, ok := cmd.(executor.PushBackAware); ok {
		pbHandler.SetPushBackContext(visiblePushBackInputs(node.Step(), state), state.ApprovalIteration)
	}
	if pbHandler, ok := cmd.(executor.PushBackPreviousStdoutAware); ok {
		pbHandler.SetPushBackPreviousStdout(state.PushBackPreviousStdout)
	}
}

func (e *StepExecutor) captureLiveExecutorSideChannels(cmd executor.Executor, node *Node) {
	if toolHandler, ok := cmd.(executor.ToolProgressHandler); ok {
		node.SetToolProgress(toolHandler.GetToolProgress())
	}
	if chatHandler, ok := cmd.(executor.ChatMessageHandler); ok {
		node.recordChatMessages(chatHandler.GetMessages())
	}
	if agentHandler, ok := cmd.(executor.AgentSessionHandler); ok {
		node.SetAgentSession(agentHandler.GetAgentSession())
	}
}

func (e *StepExecutor) captureExecutorSideChannels(cmd executor.Executor, node *Node) {
	if toolHandler, ok := cmd.(executor.ToolProgressHandler); ok {
		node.SetToolProgress(toolHandler.GetToolProgress())
	}
	if statusDetailsProvider, ok := cmd.(executor.StatusDetailsProvider); ok {
		node.SetStatusDetails(statusDetailsProvider.GetStatusDetails())
	}

	if chatHandler, ok := cmd.(executor.ChatMessageHandler); ok {
		node.recordChatMessages(chatHandler.GetMessages())
	}

	if agentHandler, ok := cmd.(executor.AgentSessionHandler); ok {
		node.SetAgentSession(agentHandler.GetAgentSession())
	}

	if subRunProvider, ok := cmd.(executor.SubRunProvider); ok {
		if node.IsRepeated() && len(node.State().SubRuns) > 0 {
			node.AddSubRunsRepeated(node.State().SubRuns...)
		}

		subRuns := subRunProvider.GetSubRuns()
		runtimeSubRuns := make([]SubDAGRun, len(subRuns))
		for i, sr := range subRuns {
			runtimeSubRuns[i] = SubDAGRun(sr)
		}
		node.SetSubRuns(runtimeSubRuns)
	}

	if causeProvider, ok := cmd.(executor.ConnectionCauseProvider); ok {
		node.SetConnectionCause(causeProvider.ConnectionCause())
	}

	if toolDefProvider, ok := cmd.(executor.ToolDefinitionProvider); ok {
		toolDefs := toolDefProvider.GetToolDefinitions()
		node.SetToolDefinitions(toolDefs)
	}
	if skillProvider, ok := cmd.(executor.SkillDefinitionProvider); ok {
		node.SetSkillDefinitions(skillProvider.GetSkillDefinitions())
	}
	asker, ok := cmd.(executor.QuestionAsker)
	node.askedQuestion.Store(ok && asker.AskedQuestion())
}

// captureExecutorOutputs publishes the outputs the executor reports. It
// returns their payload and whether the executor declares them as the step's
// named outputs, which replace those of the output file.
func captureExecutorOutputs(ctx context.Context, cmd executor.Executor, node *Node) (string, bool, error) {
	// An executor publishes through either channel, never both: this branch
	// returns before the OutputsProvider branch below can run.
	if valueProvider, ok := cmd.(executor.OutputsValueProvider); ok {
		payload := valueProvider.GetOutputsValue()
		if payload == nil {
			node.clearOutputsValue()
			return "", false, nil
		}
		serialized, err := serializeOutputsValue(ctx, payload)
		if err != nil {
			// The step itself did its work, so an unpublishable payload
			// leaves the channel empty rather than failing the step.
			logger.Warn(ctx, "Dropped step outputs payload",
				tag.Step(node.Name()),
				tag.Error(err))
			node.clearOutputsValue()
			return "", false, nil
		}
		node.setOutputsValue(serialized)
		return "", false, nil
	}

	if outputsProvider, ok := cmd.(executor.OutputsProvider); ok {
		outputs := outputsProvider.GetOutputs()
		hasDeclaredOutputs := false
		if declared, ok := cmd.(executor.DeclaredOutputsProvider); ok {
			hasDeclaredOutputs = declared.PublishesDeclaredOutputs()
		}
		// An executor that published nothing declares nothing, so the step
		// output channels stay empty rather than holding a null payload. A
		// failed attempt publishes nothing, even outputs a failed executor
		// reports, such as those of a failed child run.
		if len(outputs) == 0 || node.Error() != nil {
			node.clearOutputsValue()
			return "", false, nil
		}

		declaredOutputsValue, err := serializeOutputsValue(ctx, outputs)
		if err != nil {
			return "", false, err
		}
		node.setOutputsValue(declaredOutputsValue)
		return declaredOutputsValue, hasDeclaredOutputs, nil
	}

	return "", false, nil
}
