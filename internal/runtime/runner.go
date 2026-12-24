// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v2/internal/build"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/samples"
	"github.com/dagucloud/dagu/v2/internal/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

var (
	ErrUpstreamFailed   = fmt.Errorf("upstream failed")
	ErrUpstreamAborted  = fmt.Errorf("upstream aborted")
	ErrUpstreamSkipped  = fmt.Errorf("upstream skipped")
	ErrUpstreamRejected = fmt.Errorf("upstream rejected")
	ErrDeadlockDetected = errors.New("deadlock detected: no runnable nodes but DAG not finished")
	// ErrNoListedNode fails a narrowed run whose node list left every step
	// with nodes that matched nodes without a node (RFC 013).
	ErrNoListedNode = errors.New("no listed node was selected")
	// errChatTurnMessages fails an attempt of a chat step's turn whose stored
	// messages could not be read or saved. continue_on.mark_success never
	// promotes it, since the turn's messages are not stored.
	errChatTurnMessages = errors.New("chat turn messages")
)

// ChatMessagesHandler handles chat session messages for persistence.
type ChatMessagesHandler interface {
	// WriteStepMessages writes messages for a single step.
	WriteStepMessages(ctx context.Context, stepName string, messages []ir.LLMMessage) error
	// ReadStepMessages reads messages for a single step.
	ReadStepMessages(ctx context.Context, stepName string) ([]ir.LLMMessage, error)
}

// Runner runs a plan of steps.
type Runner struct {
	logDir           string
	attemptDir       string
	maxActiveRuns    int
	timeout          time.Duration
	delay            time.Duration
	dry              bool
	dryChecks        []DryRunCheck
	onInit           *ir.Step
	onExit           *ir.Step
	onSuccess        *ir.Step
	onFailure        *ir.Step
	onAbort          *ir.Step
	dagRunID         string
	messagesHandler  ChatMessagesHandler
	stepExecutor     *StepExecutor
	onWait           *ir.Step
	forcedStatus     *ir.Status
	materializations build.MaterializationStore
	noReuse          bool
	skipHandlers     bool
	skipWaits        bool
	keepWaits        []string
	// conditions scripts the conditions that run a command and bounds the
	// continuous steps; nil does neither.
	conditions ConditionOverride

	// now and openRecorder are set by tests; nil uses the real ones.
	now          func() time.Time
	openRecorder sampleRecorderOpener

	dagRunAutoRetryCount int
	dagRunAutoRetryLimit int
	dagRunIsRoot         bool
	checkNodeList        bool

	canceled          int32
	failed            int32
	timedOut          bool // the DAG timeout cut off the steps
	mu                sync.RWMutex
	lastError         error
	nodeErrors        []nodeFailure
	retryableFailures map[string]string
	activeNodes       map[*Node]struct{}
	queuedRetries     map[*Node]*queuedStepRetry
	finishedInAttempt map[*Node]struct{}
	retryRequests     chan retryAdmission
	checkAttemptStop  func(context.Context) (bool, error)
	preconditions     []ir.ConditionResult
	// preconditionCancel interrupts the running DAG-level precondition check.
	preconditionCancel context.CancelFunc
	forceCancel        context.CancelFunc
	forcedStop         bool
	stepsDone          chan struct{}
	// runDeadline is the deadline of the context the run was given, zero
	// when it has none.
	runDeadline time.Time

	handlerMu sync.RWMutex
	handlers  map[ir.HandlerType]*Node

	metrics struct {
		startTime          time.Time
		totalNodes         int
		completedNodes     int
		failedNodes        int
		skippedNodes       int
		canceledNodes      int
		totalExecutionTime time.Duration
	}
}

// clock returns the current time.
func (r *Runner) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func New(cfg *Config) *Runner {
	return &Runner{
		logDir:               cfg.LogDir,
		attemptDir:           cfg.AttemptDir,
		maxActiveRuns:        cfg.MaxActiveSteps,
		timeout:              cfg.Timeout,
		delay:                cfg.Delay,
		dry:                  cfg.Dry,
		onInit:               cfg.OnInit,
		onExit:               cfg.OnExit,
		onSuccess:            cfg.OnSuccess,
		onFailure:            cfg.OnFailure,
		onAbort:              cfg.OnAbort,
		dagRunID:             cfg.DAGRunID,
		messagesHandler:      cfg.MessagesHandler,
		stepExecutor:         &StepExecutor{override: cfg.ExecutorOverride},
		conditions:           cfg.ConditionOverride,
		onWait:               cfg.OnWait,
		forcedStatus:         cfg.ForcedStatus,
		materializations:     cfg.MaterializationStore,
		noReuse:              cfg.NoReuse,
		skipHandlers:         cfg.SkipHandlers,
		skipWaits:            cfg.SkipWaits,
		keepWaits:            cfg.KeepWaits,
		openRecorder:         samples.OpenRecorder,
		dagRunAutoRetryCount: cfg.DAGRunAutoRetryCount,
		dagRunAutoRetryLimit: cfg.DAGRunAutoRetryLimit,
		dagRunIsRoot:         cfg.DAGRunIsRoot,
		checkNodeList:        cfg.CheckNodeList,
		checkAttemptStop:     cfg.CheckAttemptStop,
	}
}

type Config struct {
	LogDir string
	// AttemptDir is the directory of the attempt that the run writes to. A
	// continuous step stores its samples under it. Empty records no samples.
	AttemptDir           string
	MaxActiveSteps       int
	Timeout              time.Duration
	Delay                time.Duration
	Dry                  bool
	OnInit               *ir.Step
	OnExit               *ir.Step
	OnSuccess            *ir.Step
	OnFailure            *ir.Step
	OnAbort              *ir.Step
	DAGRunID             string
	MessagesHandler      ChatMessagesHandler
	OnWait               *ir.Step
	ForcedStatus         *ir.Status
	MaterializationStore build.MaterializationStore
	NoReuse              bool
	// SkipHandlers stops the runner from calling the handlers that run after
	// the steps: on wait, on success, on failure, on abort, and on exit. The
	// init handler runs before the steps and is not affected.
	SkipHandlers bool
	// CheckNodeList fails the run when its node list selected no node
	// (RFC 013 §Narrowing a run). Only the runner of a run's own steps sets
	// it, not the runner of a foreach body.
	CheckNodeList bool
	// ExecutorOverride supplies the executors of the steps and handlers it
	// covers in place of their actions. Nil runs every action.
	ExecutorOverride ExecutorOverride
	// SkipWaits runs retries, repeats, and steps without waiting for retry
	// and repeat intervals, their backoff, or the DAG start delay. The order
	// and number of executions are unchanged, and timeouts still apply. Runs
	// that a step starts in process, such as foreach bodies, skip them too.
	SkipWaits bool
	// KeepWaits names the steps that keep their retry and repeat intervals
	// when SkipWaits is set. Runs that such a step starts in process still
	// skip their waits.
	KeepWaits []string
	// ConditionOverride scripts the conditions that run a command and bounds
	// the steps that repeat without a limit. Nil runs every condition and
	// bounds no step.
	ConditionOverride ConditionOverride

	DAGRunAutoRetryCount int
	DAGRunAutoRetryLimit int
	DAGRunIsRoot         bool
	// CheckAttemptStop observes this attempt's durable stop and initiates cleanup.
	CheckAttemptStop func(context.Context) (bool, error)
}

// Run runs the plan of steps.
func (r *Runner) Run(ctx context.Context, plan *Plan, progressCh chan ProgressUpdate) error {
	// A run started by a step, such as a sub-DAG run in process, checks its
	// own reads instead of the step's.
	ctx = cmnvalue.UntrackMaskedReads(ctx)
	// The steps of a run that a handler starts in process are not handlers.
	ctx = context.WithValue(ctx, lifecycleHandlerKey{}, ir.HandlerType(""))
	if r.skipWaits {
		ctx = context.WithValue(ctx, skipWaitsKey{}, true)
	}
	if err := r.setup(ctx); err != nil {
		return err
	}
	if err := prepareBuildPlan(ctx, plan); err != nil {
		return err
	}
	plan.finalizeStepRetrySelection()
	r.resetRunState(plan)

	// Create a cancellable context for the entire execution
	parentCtx := ctx
	r.runDeadline, _ = parentCtx.Deadline()
	var cancel context.CancelFunc
	if r.timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, r.timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	defer plan.Finish()
	// Forced step cleanup must not cancel lifecycle handler execution.
	executionCtx, forceCancel := context.WithCancel(ctx)
	r.mu.Lock()
	r.forceCancel = forceCancel
	r.stepsDone = nil
	if r.forcedStop {
		forceCancel()
	}
	r.mu.Unlock()
	defer func() {
		forceCancel()
		r.mu.Lock()
		r.forceCancel = nil
		r.stepsDone = nil
		r.mu.Unlock()
	}()

	// Initialize node count metrics
	nodes := plan.Nodes()
	r.metrics.totalNodes = len(nodes)

	// If one of the conditions does not met, cancel the execution.
	rCtx := MustDAGContext(ctx)
	if len(rCtx.DAG.Preconditions) > 0 {
		r.setPreconditionResults(conditionResults(rCtx.DAG.Preconditions))
		shell, err := ResolveDAGShell(withSharedSecretContext(ctx))
		if err != nil {
			logger.Info(ctx, "Preconditions are not met", tag.Error(err))
			r.setLastError(err)
			r.setFailed()
			r.Cancel(plan)
		} else {
			checkCtx, stopCheck := r.watchPreconditionStop(withSharedSecretContext(executionCtx))
			results, conditionErr := evaluateConditions(checkCtx, shell, rCtx.DAG.Preconditions, r.scriptedDAGPrecondition())
			stopCheck()
			r.setPreconditionResults(results)
			if conditionErr != nil {
				logger.Info(ctx, "Preconditions are not met", tag.Error(conditionErr))
				// A check interrupted by abort or the run's deadline leaves
				// the run aborted, with the deadline as its error.
				deadlineCheck := !r.isCanceled() && r.runDeadlineEnded(ctx)
				abortedCheck := errors.Is(conditionErr, errConditionInterrupted) &&
					(r.isCanceled() || deadlineCheck)
				if !errors.Is(conditionErr, ErrConditionNotMet) && !abortedCheck {
					r.setLastError(conditionErr)
					r.setFailed()
				}
				if abortedCheck && deadlineCheck {
					r.recordDeadline(ctx)
				}
				r.Cancel(plan)
			}
		}
	}

	// Execute init handler after preconditions pass, before steps
	if !r.isCanceled() {
		if initNode := r.handlers[ir.HandlerOnInit]; initNode != nil {
			logger.Debug(ctx, "Init handler execution started",
				tag.Handler(initNode.Name()),
			)
			if err := r.runEventHandler(ctx, plan, initNode, nil, progressCh); err != nil {
				r.setLastError(err)
				r.setCanceled() // Fail the DAG if init fails
			}
			r.report(ctx, progressCh, initNode)
		}
	}

	stepsDone := make(chan struct{})
	r.mu.Lock()
	r.stepsDone = stepsDone
	r.mu.Unlock()
	func() {
		defer close(stepsDone)
		if rCtx.DAG.IsAgent() {
			r.runAgentLoop(executionCtx, plan, progressCh)
		} else {
			r.runGraphLoop(executionCtx, plan, nodes, progressCh)
		}
	}()

	// The run can end here, waiting, and a later attempt that keeps a failed step
	// can no longer decide whether its continue_on matched.
	for _, node := range plan.Nodes() {
		if node.State().Status == ir.NodeFailed {
			node.ShouldContinue(ctx)
		}
	}

	// A step retry can keep the failed or aborted upstream of a step it selected,
	// which then never runs and records no failure.
	if !r.isError() {
		if err := upstreamBlock(plan); err != nil {
			r.setLastError(err)
		} else if r.noListedNode(ctx) {
			r.setLastError(ErrNoListedNode)
		}
	}

	// The run's deadline ends the run as a stop does, whether it ends the
	// steps before or after a stop is requested, and however a step it ended
	// reports it. A run whose steps all succeeded, or that a stop ended
	// first, keeps its outcome.
	if !r.isCanceled() && r.runDeadlineEnded(ctx) && !r.isSucceed(plan) {
		r.setCanceled()
		r.recordDeadline(ctx)
	}

	// Collect final metrics
	r.metrics.totalExecutionTime = time.Since(r.metrics.startTime)

	handlerCtx := ctx
	if r.timeout > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) && parentCtx.Err() == nil {
		handlerCtx = parentCtx
		r.mu.Lock()
		// A timeout that passes once the steps have ended cut off none of them
		// and recorded no error.
		r.timedOut = r.lastError != nil
		r.mu.Unlock()
	}

	var eventHandlers []ir.HandlerType
	deferredFailureHandler := false
	finalStatus := r.Status(ctx, plan)
	if finalStatus == ir.Failed && !r.isError() {
		r.setLastError(failedStepError(ctx, plan))
	}
	switch finalStatus {
	case ir.Succeeded:
		eventHandlers = append(eventHandlers, ir.HandlerOnSuccess)

	case ir.PartiallySucceeded:
		// PartialSuccess is treated as success since primary work was completed
		// despite some non-critical failures that were allowed to continue
		eventHandlers = append(eventHandlers, ir.HandlerOnSuccess)

	case ir.Failed:
		if r.shouldRunFailureHandler(plan, finalStatus) {
			eventHandlers = append(eventHandlers, ir.HandlerOnFailure)
		} else {
			deferredFailureHandler = true
			logger.Info(ctx, "Skipping failure handler while effective DAG retry policy is pending",
				slog.Int("autoRetryCount", r.dagRunAutoRetryCount),
				slog.Int("autoRetryLimit", r.dagRunAutoRetryLimit),
			)
		}

	case ir.Aborted:
		eventHandlers = append(eventHandlers, ir.HandlerOnAbort)

	case ir.Rejected:
		eventHandlers = append(eventHandlers, ir.HandlerOnFailure)

	case ir.Waiting:
		// Execute onWait handler before terminating
		r.handlerMu.RLock()
		handlerNode := r.handlers[ir.HandlerOnWait]
		r.handlerMu.RUnlock()

		if handlerNode != nil {
			// Set DAG_WAITING_STEPS environment variable
			waitingSteps := strings.Join(plan.StepNames(ir.NodeWaiting), ",")

			logger.Info(handlerCtx, "Executing onWait handler",
				slog.String("waitingSteps", waitingSteps),
			)

			if err := r.runEventHandler(handlerCtx, plan, handlerNode, map[string]string{
				runenv.EnvKeyDAGWaitingSteps: waitingSteps,
			}, progressCh); err != nil {
				// Log error but don't fail - notification failure shouldn't block Wait status
				logger.Error(handlerCtx, "onWait handler failed", tag.Error(err))
			}

			r.report(handlerCtx, progressCh, handlerNode)
		}

		logger.Info(ctx, "DAG waiting for human input")
		return r.lastError

	case ir.Queued:
		logger.Info(ctx, "DAG queued for pending step retry")
		return r.lastError

	case ir.NotStarted, ir.Running:
		// These states should not occur at this point
		logger.Warn(ctx, "Unexpected final status",
			tag.Status(finalStatus.String()),
		)
	}

	eventHandlers = append(eventHandlers, ir.HandlerOnExit)

	// Resolve the handler nodes up front: running them reports progress, which
	// blocks until the receiver has read the status back through HandlerNode.
	// Holding the read lock across that wait would deadlock the moment any
	// writer contends for handlerMu.
	r.handlerMu.RLock()
	handlerNodes := make([]*Node, 0, len(eventHandlers))
	for _, handler := range eventHandlers {
		if handlerNode := r.handlers[handler]; handlerNode != nil {
			handlerNodes = append(handlerNodes, handlerNode)
		}
	}
	r.handlerMu.RUnlock()

	// The handlers that run after the steps learn which of them failed.
	failedSteps := map[string]string{
		runenv.EnvKeyDAGFailedSteps: strings.Join(plan.StepNames(ir.NodeFailed), ","),
	}
	for _, handlerNode := range handlerNodes {
		logger.Debug(handlerCtx, "Handler execution started",
			tag.Handler(handlerNode.Name()),
		)
		if err := r.runEventHandler(handlerCtx, plan, handlerNode, failedSteps, progressCh); err != nil {
			r.setLastError(err)
		}

		r.report(handlerCtx, progressCh, handlerNode)
	}
	// If onFailure was deferred pending an automatic DAG retry and onExit then
	// recorded an unsettled failure, automatic retries will now be skipped so
	// run the deferred failure handler before finishing.
	if deferredFailureHandler && r.shouldRunFailureHandler(plan, r.Status(handlerCtx, plan)) {
		r.handlerMu.RLock()
		failureHandler := r.handlers[ir.HandlerOnFailure]
		r.handlerMu.RUnlock()
		if failureHandler != nil {
			logger.Debug(handlerCtx, "Handler execution started",
				tag.Handler(failureHandler.Name()),
			)
			if err := r.runEventHandler(handlerCtx, plan, failureHandler, failedSteps, progressCh); err != nil {
				r.setLastError(err)
			}

			r.report(handlerCtx, progressCh, failureHandler)
		}
	}
	// A handler with nodes counts too, and runs after the check above.
	if !r.isError() && r.noListedNode(ctx) {
		r.setLastError(ErrNoListedNode)
	}

	logger.Debug(handlerCtx, "Runner execution complete",
		tag.Status(r.Status(handlerCtx, plan).String()),
		tag.Error(r.lastError),
	)

	if err := r.IncompleteError(ctx, plan); err != nil {
		return err
	}
	return r.lastError
}

// runGraphLoop runs dependency-ordered execution: every node whose dependencies
// are satisfied is dispatched, up to the active-run limit.
func (r *Runner) runGraphLoop(ctx context.Context, plan *Plan, nodes []*Node, progressCh chan ProgressUpdate) {
	// Channels for event loop
	// Buffer size = total nodes to avoid blocking
	readyCh := make(chan *Node, len(nodes))
	doneCh := make(chan *Node, len(nodes))
	// Two parents can finish before either completion is processed. Keep
	// one slot per node, including when a failed node re-enters the queue.
	// A step retry keeps its declared step for reset at dispatch.
	queued := make(map[*Node]*queuedStepRetry)
	active := make(map[*Node]struct{})
	finishedInAttempt := make(map[*Node]struct{})
	enqueue := func(node *Node) {
		r.mu.Lock()
		_, ok := queued[node]
		if !ok {
			queued[node] = nil
		}
		r.mu.Unlock()
		if !ok {
			readyCh <- node
		}
	}
	var requests chan retryAdmission
	if r.dagRunIsRoot && !r.dry {
		requests = make(chan retryAdmission)
		r.mu.Lock()
		r.retryRequests = requests
		r.queuedRetries = queued
		r.activeNodes = active
		r.finishedInAttempt = finishedInAttempt
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.retryRequests = nil
			r.retryableFailures = nil
			r.queuedRetries = nil
			r.activeNodes = nil
			r.finishedInAttempt = nil
			r.mu.Unlock()
		}()
	}

	settleBlockedNodes(ctx, plan, nodes)

	// Find initial ready nodes
	for _, node := range nodes {
		if node.State().Status == ir.NodeNotStarted && isReady(ctx, plan, node) {
			logger.Debug(ctx, "Initial node ready", tag.Step(node.Name()))
			enqueue(node)
		}
	}

	var wg sync.WaitGroup
	running := 0

	// Event loop
	ctxDoneCh := ctx.Done()
	for !plan.CheckFinished() {
		// If canceled and no running nodes, we are done
		if r.isCanceled() && running == 0 {
			break
		}

		var activeReadyCh chan *Node
		// Only accept new nodes if:
		// 1. Not canceled
		// 2. maxActiveRuns is non-positive (unlimited) OR running < maxActiveRuns
		if !r.isCanceled() && (r.maxActiveRuns <= 0 || running < r.maxActiveRuns) {
			activeReadyCh = readyCh
		}

		// Check for Wait condition: no running nodes, no ready nodes, and waiting for manual completion.
		nodeStates := plan.NodeStates()
		if running == 0 && len(readyCh) == 0 && nodeStates.HasWaiting {
			logger.Info(ctx, "DAG entering wait status - waiting for human input")
			break
		}
		if running == 0 && len(readyCh) == 0 && nodeStates.HasRetrying {
			logger.Info(ctx, "DAG pending step retry - returning control to parent scheduler")
			break
		}

		// Deadlock detection: if no nodes are running, no nodes are ready, and the graph is not finished,
		// then we are stuck (nodes are waiting for dependencies that will never be satisfied).
		if running == 0 && len(activeReadyCh) == 0 && !plan.CheckFinished() {
			r.setLastError(ErrDeadlockDetected)
			logger.Error(ctx, "Deadlock detected: no runnable nodes remaining")
			break
		}

		select {
		case node := <-activeReadyCh:
			r.mu.Lock()
			retry := queued[node]
			delete(queued, node)
			r.mu.Unlock()
			logger.Debug(ctx, "Processing ready node", tag.Step(node.Name()))
			// Double check status - must be NotStarted to proceed
			if node.State().Status != ir.NodeNotStarted {
				continue
			}

			if retry == nil {
				// Immediately mark as running to prevent duplicate execution
				// when multiple parents complete simultaneously
				node.SetStatus(ir.NodeRunning)
			} else if started, err := r.dispatchStepRetry(ctx, plan, node, retry); !started {
				if err != nil {
					logger.Warn(ctx, "Could not dispatch step retry", tag.Step(node.Name()), tag.Error(err))
					r.processCompletedNode(ctx, plan, node, enqueue)
					if running > 0 || len(queued) > 0 {
						r.offerStepRetry(ctx, plan, node, queued)
					}
				}
				reportProgress(ctx, progressCh, ProgressUpdate{Node: node, Restored: true})
				continue
			}

			running++
			r.mu.Lock()
			active[node] = struct{}{}
			r.mu.Unlock()
			wg.Add(1)

			logger.Info(ctx, "Step started", tag.Step(node.Name()))

			go func(n *Node) {
				// Set step context for all logs in this goroutine
				ctx := logger.WithValues(ctx, tag.Step(n.Name()))

				// Finish the node and clamp its dependents before the runner loop
				// queues them and before the wait group lets the run end, so that
				// a dependent starts after the finish and the final status holds
				// the clamped times.
				var (
					restored           bool
					restoredFinishedAt time.Time
				)
				defer func() {
					defer wg.Done()
					if !restored && n.hasLiveChildRetry() && n.Status() == ir.NodeAborted && n.Error() == nil && !r.isCanceled() {
						n.setReopenedIncomplete(true)
					}
					n.clearLiveChildRetry()
					r.finishNode(n, nil)
					if restored {
						n.SetFinishedAt(restoredFinishedAt)
					}
					r.clampDependentStarts(plan, n)
					doneCh <- n
				}()
				// Recover from panics and signal progress for status updates
				defer r.recoverNodePanic(ctx, n, progressCh)

				// Anything evaluated during Prepare must see the node's real pre-execution env.
				var err error
				ctx, err = r.setupVariables(ctx, plan, n)
				if err != nil {
					restored, restoredFinishedAt = r.failPreparedNode(ctx, n, err, progressCh)
					return
				}
				if n.Step().HumanTask != nil {
					r.runHumanTask(ctx, plan, n, progressCh)
					r.clampStartToDependencies(plan, n)
					return
				}
				if !r.dry {
					if err := validateBuildRuntimeRedirectAliases(ctx, plan, n); err != nil {
						restored, restoredFinishedAt = r.failPreparedNode(ctx, n, err, progressCh)
						return
					}
				}

				if err := r.prepareNode(ctx, n); err != nil {
					restored, restoredFinishedAt = r.failPreparedNode(ctx, n, err, progressCh)
					return
				}

				r.clampStartToDependencies(plan, n)

				// Status already set to Running before goroutine spawn
				// Send progress notification after successful preparation
				r.report(ctx, progressCh, n)

				restored, restoredFinishedAt = r.runNodeExecution(ctx, plan, n, progressCh)
			}(node)

			if r.delay > 0 {
				waitForExecution(ctx, r.delay)
			}

		case node := <-doneCh:
			logger.Debug(ctx, "Node execution finished", tag.Step(node.Name()))
			running--
			r.mu.Lock()
			delete(active, node)
			r.mu.Unlock()
			r.processCompletedNode(ctx, plan, node, enqueue)
			r.mu.Lock()
			finishedInAttempt[node] = struct{}{}
			r.mu.Unlock()
			if requests != nil && node.Status() == ir.NodeFailed && (running > 0 || len(queued) > 0) {
				r.offerStepRetry(ctx, plan, node, queued)
			}

		case req := <-requests:
			node, err := r.acceptStepRetry(ctx, plan, req, queued, active, finishedInAttempt)
			req.reply <- err
			if node != nil {
				readyCh <- node
			}

		case <-ctxDoneCh:
			r.recordDeadline(ctx)
			ctxDoneCh = nil
		}
	}

	wg.Wait()
	// A socket stop can close dispatch before an accepted retry gets a slot.
	for node, retry := range queued {
		if retry != nil {
			plan.restoreStepRetry(node)
			reportProgress(ctx, progressCh, ProgressUpdate{Node: node, Restored: true})
		}
	}
	r.settleNodeErrors()
	// When the deadline and the end of the last node are ready together, the
	// select above may take the node and end the loop without the deadline.
	// Only a run the deadline could have stopped records it: one that
	// succeeded, waits for a person, or waits for a step retry keeps its
	// outcome.
	if r.stoppedEarly(plan) {
		r.recordDeadline(ctx)
	}
}

// stoppedEarly reports whether the run was stopped before its end: it was
// canceled, or a node ended aborted or never started.
func (r *Runner) stoppedEarly(plan *Plan) bool {
	if r.isCanceled() {
		return true
	}
	for _, node := range plan.Nodes() {
		if status := node.State().Status; status == ir.NodeAborted || status == ir.NodeNotStarted {
			return true
		}
	}
	return false
}

// runDeadlineEnded reports whether the run's deadline ended ctx, a context
// of the run, rather than a DAG timeout that passed before it. A DAG
// timeout that passed first still fails the run.
func (r *Runner) runDeadlineEnded(ctx context.Context) bool {
	ownDeadline, _ := ctx.Deadline()
	return !r.runDeadline.IsZero() && errors.Is(ctx.Err(), context.DeadlineExceeded) &&
		!ownDeadline.Before(r.runDeadline)
}

// recordDeadline records the passed deadline of ctx as the run's error,
// unless another error is recorded.
func (r *Runner) recordDeadline(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastError == nil && len(r.nodeErrors) == 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		r.lastError = ctx.Err()
	}
}

func (r *Runner) shouldRunFailureHandler(plan *Plan, status ir.Status) bool {
	if status != ir.Failed {
		return true
	}
	if !r.dagRunIsRoot {
		return true
	}
	if r.dagRunAutoRetryLimit <= 0 {
		return true
	}
	if r.hasUnsettledFailure(plan) {
		return true
	}
	return r.dagRunAutoRetryCount >= r.dagRunAutoRetryLimit
}

func (r *Runner) hasUnsettledFailure(plan *Plan) bool {
	if plan != nil {
		for _, node := range plan.Nodes() {
			if isUnsettledFailureState(node.State()) {
				return true
			}
		}
	}
	r.handlerMu.RLock()
	defer r.handlerMu.RUnlock()
	for _, node := range r.handlers {
		if node == nil {
			continue
		}
		if isUnsettledFailureState(node.State()) {
			return true
		}
	}
	return false
}

func isUnsettledFailureState(state NodeState) bool {
	return (state.Status == ir.NodeFailed || state.Status == ir.NodeAborted) &&
		(state.Unsettled || executor.IsUnsettled(state.Error))
}

func (r *Runner) processCompletedNode(ctx context.Context, plan *Plan, node *Node, enqueue func(*Node)) {
	if r.isCanceled() {
		return
	}

	// Queue of nodes to process (nodes that just finished)
	queue := []*Node{node}

	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]

		for _, childID := range plan.Dependents(curr.id) {
			child := plan.GetNode(childID)
			if child.State().Status == ir.NodeNotStarted {
				if isReady(ctx, plan, child) {
					logger.Debug(ctx, "Dependency satisfied, node ready",
						tag.Step(child.Name()),
						tag.Parent(curr.Name()),
					)
					enqueue(child)
				} else if child.State().Status != ir.NodeNotStarted {
					if child.Status() == ir.NodeSkipped || child.Error() == ErrUpstreamRejected {
						r.withdrawStepRetries(plan, child)
					}
					// Child was marked as Aborted/Skipped/Failed by isReady
					// Add to queue to propagate to its children
					queue = append(queue, child)
				}
			}
		}
	}
}

func (r *Runner) runNodeExecution(ctx context.Context, plan *Plan, node *Node, progressCh chan ProgressUpdate) (bool, time.Time) {
	logger.Debug(ctx, "Starting node execution")
	nodeCtx, nodeCancel := context.WithCancel(ctx)
	defer nodeCancel()

	// Create span for step execution
	spanCtx := nodeCtx
	parentSpan := trace.SpanFromContext(nodeCtx)
	if parentSpan.SpanContext().IsValid() {
		spanAttrs := []attribute.KeyValue{
			attribute.String("step.name", node.Name()),
		}
		// Use the otel package to get the global tracer
		tracer := otel.Tracer("github.com/dagucloud/dagu/v2")
		var span trace.Span
		spanCtx, span = tracer.Start(
			nodeCtx,
			fmt.Sprintf("Step: %s", node.Name()),
			trace.WithAttributes(spanAttrs...),
		)
		defer func() {
			// Set final step attributes
			nodeData := node.NodeData()
			span.SetAttributes(
				attribute.String("step.status", nodeData.State.Status.String()),
			)
			if nodeData.State.ExitCode != 0 {
				span.SetAttributes(attribute.Int("step.exit_code", nodeData.State.ExitCode))
			}
			span.End()
		}()
	}

	ctx = spanCtx
	ctx = withStepTraceContext(ctx)
	ctx = r.setupNodeExecutionEnv(ctx, node)
	continuousLimit, err := r.continuousLimit(node)
	if err != nil {
		logger.Info(ctx, "Step repeats without a limit; stopping the run", tag.Error(err))
		r.setLastError(err)
		node.MarkError(err)
		r.Signal(ctx, plan, syscall.SIGTERM, nil, false)
		r.teardownPreparedNode(node)
		r.report(ctx, progressCh, node)
		return false, time.Time{}
	}
	cont := r.newContinuousStep(ctx, node, continuousLimit)
	defer cont.close(ctx)
	preparedNodeTornDown := false
	teardownPreparedNode := func() {
		if preparedNodeTornDown {
			return
		}
		preparedNodeTornDown = true
		r.teardownPreparedNode(node)
	}
	reportPreparedNode := func() {
		teardownPreparedNode()
		r.report(ctx, progressCh, node)
	}
	defer teardownPreparedNode()

	liveChildRetry := node.liveChildRetryState()
	// restorePreDispatch rolls back a reopened finished parallel step when
	// setup fails before actual dispatch, while never swallowing cancellation
	// or timeout. Close errors on this attempt's outputs are logged without
	// overwriting the restored state, error, or metrics counts.
	restorePreDispatch := func(setupErr error) (reopenRestoreOutcome, time.Time) {
		if liveChildRetry == nil ||
			errors.Is(setupErr, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return reopenRestoreNone, time.Time{}
		}
		preparedNodeTornDown = true
		if !r.dry {
			node.closePreparedOutputs(ctx)
		}
		return r.restoreReopenedParallelNode(ctx, node, liveChildRetry, setupErr, progressCh)
	}

	var stagingPath string
	ctx, buildSession, err := r.startBuildSession(ctx, plan, node)
	if buildSession != nil {
		defer func() {
			if closeErr := buildSession.Close(stagingPath); closeErr != nil {
				logger.Warn(ctx, "Failed to release build path locks", tag.Error(closeErr))
			}
		}()
	}
	if err != nil {
		switch outcome, ts := restorePreDispatch(err); outcome {
		case reopenRestoreRestored:
			return true, ts
		case reopenRestoreAborted:
			return false, time.Time{}
		case reopenRestoreNone:
		}
		r.setLastError(err)
		node.MarkError(err)
		node.SetStatus(ir.NodeFailed)
		reportPreparedNode()
		return false, time.Time{}
	}

	// A precondition can decide on a value resolved before it, such as the
	// step's env, working directory, or log paths, so a masked read there
	// fails the step whatever the preconditions decide.
	if err := maskedReadError(ctx, node); err != nil {
		switch outcome, ts := restorePreDispatch(err); outcome {
		case reopenRestoreRestored:
			return true, ts
		case reopenRestoreAborted:
			return false, time.Time{}
		case reopenRestoreNone:
		}
		r.setLastError(err)
		node.MarkError(err)
		node.SetStatus(ir.NodeFailed)
		reportPreparedNode()
		return false, time.Time{}
	}

	// Check preconditions
	logger.Debug(ctx, "Checking preconditions")
	preconditionProgress := progressCh
	if buildSession != nil {
		preconditionProgress = nil
	}
	met, err := r.meetsPreconditions(ctx, plan, node, preconditionProgress)
	if err != nil {
		r.markBuildPrecondition(ctx, buildSession, node, ir.BuildReasonPreconditionError, "", progressCh)
		r.handlePreconditionError(plan, err)
		return false, time.Time{}
	}
	if !met {
		reason, detail := ir.BuildReasonPreconditionNotMet, "step precondition was not met"
		switch state := node.State(); {
		case state.Status == ir.NodeFailed:
			// A precondition that read a masked output failed the step.
			reason, detail = ir.BuildReasonPreconditionError, ""
		case len(state.NotRoutedBy) > 0:
			detail = "step was not routed"
		}
		r.markBuildPrecondition(ctx, buildSession, node, reason, detail, progressCh)
		return false, time.Time{}
	}
	if r.evaluateBuildNode(ctx, node, buildSession, reportPreparedNode) {
		return false, time.Time{}
	}

	if err := r.setupChatContext(ctx, node); err != nil {
		switch outcome, ts := restorePreDispatch(err); outcome {
		case reopenRestoreRestored:
			return true, ts
		case reopenRestoreAborted:
			return false, time.Time{}
		case reopenRestoreNone:
		}
		r.setLastError(err)
		node.MarkError(err)
		node.SetStatus(ir.NodeFailed)
		reportPreparedNode()
		return false, time.Time{}
	}
	declaredStep := node.Step()
	// A graceful stop does not signal repeating steps, so an attempt that is
	// running when the stop arrives completes with its own outcome.
	stoppedDuringAttempt := false

ExecRepeat: // repeat execution
	for !r.isCanceled() {
		logger.Debug(ctx, "Executing node loop")
		attemptCtx, nextStagingPath, attemptErr := prepareBuildAttempt(ctx, node, buildSession, declaredStep)
		stagingPath = nextStagingPath
		if attemptErr != nil {
			switch outcome, ts := restorePreDispatch(attemptErr); outcome {
			case reopenRestoreRestored:
				return true, ts
			case reopenRestoreAborted:
				return false, time.Time{}
			case reopenRestoreNone:
			}
			r.setLastError(attemptErr)
			node.MarkError(attemptErr)
			node.SetStatus(ir.NodeFailed)
			return false, time.Time{}
		}
		cont.beforeExecution(node)
		execErr := r.loadChatTurn(ctx, node)
		if execErr == nil {
			execCtx := attemptCtx
			if liveChildRetry != nil {
				execCtx = withLiveChildRetryContext(attemptCtx, node.Name(), liveChildRetry.retry)
			}
			execErr = r.execNode(execCtx, node, progressCh)
		}
		if _, isSetupErr := errors.AsType[*stepSetupError](execErr); isSetupErr {
			switch outcome, ts := restorePreDispatch(execErr); outcome {
			case reopenRestoreRestored:
				return true, ts
			case reopenRestoreAborted:
				return false, time.Time{}
			case reopenRestoreNone:
			}
		}
		if liveChildRetry != nil {
			// Defer clearing the reopened parallel step's earlier error until
			// execution passes pre-dispatch setup so any pre-dispatch restore
			// preserves the original nodeErrors order.
			r.mu.Lock()
			r.forgetNodeError(node)
			r.mu.Unlock()
		}
		stoppedDuringAttempt = r.isCanceled()
		if execErr == nil {
			committed, commitErr := commitBuildAttempt(attemptCtx, node, buildSession, stagingPath)
			if committed {
				stagingPath = ""
			}
			execErr = commitErr
		}
		if execErr == nil {
			execErr = r.saveChatTurn(ctx, node)
		}
		isRetriable := r.handleNodeExecutionError(ctx, plan, node, execErr, !cont.spent() && liveChildRetry == nil)
		// The sample is of the execution alone, without the retry wait.
		cont.afterExecution(ctx, node, execErr)
		if isRetriable {
			isRetriable = r.waitForRetry(ctx, node, execErr)
		}
		if isRetriable {
			if stagingPath != "" {
				_ = os.Remove(stagingPath)
				stagingPath = ""
			}
			// An attempt has paths of its own, such as DAGU_OUTPUT_FILE, so the
			// fields of the step resolve again.
			node.resetForAttempt(declaredStep)
			// Persist the new retry count; both calls accept a nil cont.
			cont.retried()
			if cont.reportDue() {
				r.report(ctx, progressCh, node)
			}
			continue ExecRepeat
		}
		if node.State().Status == ir.NodeRetrying {
			reportPreparedNode()
			return false, time.Time{}
		}

		if node.State().Status != ir.NodeAborted {
			node.IncDoneCount()
		}

		shouldRepeat := r.shouldRepeatNode(ctx, node, execErr) && !cont.spent()
		if shouldRepeat && !r.isCanceled() {
			if stagingPath != "" {
				_ = os.Remove(stagingPath)
				stagingPath = ""
			}
			node.resetForAttempt(declaredStep)
			ctx, err = r.setupRepeatEnv(spanCtx, plan, node, buildSession)
			if err != nil {
				r.setLastError(err)
				node.MarkError(err)
				node.SetStatus(ir.NodeFailed)
				return false, time.Time{}
			}
			r.prepareNodeForRepeat(ctx, node, progressCh, cont)
			continue
		}

		if execErr != nil && progressCh != nil {
			reportPreparedNode()
			return false, time.Time{}
		}

		break ExecRepeat
	}

	// A stop after a repeating step's attempt finished aborts its pending
	// repetition, even when the executor already reported the attempt's
	// success. An attempt that was running when the stop arrived keeps its
	// outcome.
	isRepetitive := node.Step().RepeatPolicy.RepeatMode != ""
	if isRepetitive && r.isCanceled() && !stoppedDuringAttempt {
		status := node.State().Status
		if status == ir.NodeRunning || status == ir.NodeSucceeded || status == ir.NodePartiallySucceeded {
			node.SetStatus(ir.NodeAborted)
		}
	}

	// Determine final status for nodes still in running state.
	if node.State().Status == ir.NodeRunning {
		if !isRepetitive && r.isCanceled() {
			node.SetStatus(ir.NodeAborted)
		} else if node.Step().Approval != nil || node.Step().Chat || node.askedQuestion.Load() {
			// Step has approval config — enter waiting state for human review.
			// Push-back is human-controlled, no iteration limit. A chat step
			// waits for a person's message after each turn, and an ask_user
			// step after a turn that asked.
			node.SetStatus(ir.NodeWaiting)
		} else {
			node.SetStatus(ir.NodeSucceeded)
		}
	}

	// For executors that implement NodeStatusDeterminer (e.g. call/dag, parallel),
	// the status may have been set to NodeSucceeded by the executor.
	// If the step has an approval config, override to NodeWaiting.
	if node.State().Status == ir.NodeSucceeded && node.Step().Approval != nil {
		node.SetStatus(ir.NodeWaiting)
	}
	if node.State().Status == ir.NodeSucceeded && buildSession != nil {
		metadata := buildSession.Metadata()
		metadata.Phase = ir.BuildPhaseComplete
		node.setBuild(metadata)
	}

	// Save chat messages after execution (including waiting steps for push-back continuity).
	if node.State().Status == ir.NodeSucceeded || node.State().Status == ir.NodeWaiting {
		r.finishChatMessages(ctx, node)
	}

	reportPreparedNode()
	return false, time.Time{}
}

// setupNodeExecutionEnv prepares the runtime-managed step env before
// preconditions and command execution so both paths evaluate against the same
// context.
func (r *Runner) setupNodeExecutionEnv(ctx context.Context, node *Node) context.Context {
	ctx = node.SetupEnv(ctx)

	if node.State().ApprovalIteration == 0 {
		return ctx
	}

	state := node.State()
	env := GetEnv(ctx)
	approval := node.Step().Approval
	allowedInputs := pushBackAllowlist(node.Step())

	filteredInputs := visiblePushBackInputs(node.Step(), state)
	for k, v := range filteredInputs {
		env = env.WithEnvVars(k, v)
	}
	env = env.WithEnvVars(runenv.EnvKeyDAGPushBackIteration, strconv.Itoa(state.ApprovalIteration))
	if state.PushBackPreviousStdout != "" {
		env = env.WithEnvVars(runenv.EnvKeyDAGPushBackPreviousStdoutFile, state.PushBackPreviousStdout)
	}

	if approval != nil && len(filteredInputs) != len(state.PushBackInputs) {
		for k := range state.PushBackInputs {
			if _, ok := filteredInputs[k]; ok {
				continue
			}
			logger.Warn(ctx, "Ignoring unexpected push-back input", slog.String("input", k))
		}
	}

	payload, err := marshalPushBackPayload(allowedInputs, state)
	if err != nil {
		logger.Warn(ctx, "Failed to marshal push-back payload", tag.Error(err))
	} else if payload != "" {
		env = env.WithEnvVars(runenv.EnvKeyDAGPushBack, payload)
	}

	return WithEnv(ctx, env)
}

// withStepTraceContext gives the step process the W3C trace context of the
// step span as TRACEPARENT and TRACESTATE. It adds nothing when the context has
// no valid span, which is the case when tracing is off for the DAG.
//
// The names act like initial current-step values (spec 006): a step-local
// source that sets either name keeps its value, and Dagu adds neither name.
// The two names form one trace context, so a root-scope value of the other
// name is replaced with an empty value.
func withStepTraceContext(ctx context.Context) context.Context {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}
	env := GetEnv(ctx)
	parentLocal := hasStepLocalEntry(env.Scope, runenv.EnvKeyTraceParent)
	stateLocal := hasStepLocalEntry(env.Scope, runenv.EnvKeyTraceState)
	if parentLocal && stateLocal {
		return ctx
	}
	if parentLocal || stateLocal {
		other := runenv.EnvKeyTraceState
		if stateLocal {
			other = runenv.EnvKeyTraceParent
		}
		if _, inherited := env.Scope.Get(other); !inherited {
			return ctx
		}
		env.Scope = env.Scope.WithEntry(other, "", cmnvalue.EnvSourceStepEnv)
		return WithEnv(ctx, env)
	}
	values := make(map[string]string, 2)
	for _, entry := range telemetry.InjectTraceContext(ctx) {
		if key, value, ok := strings.Cut(entry, "="); ok {
			values[key] = value
		}
	}
	traceParent := values[runenv.EnvKeyTraceParent]
	if traceParent == "" {
		return ctx
	}
	scope := env.Scope.WithEntry(runenv.EnvKeyTraceParent, traceParent, cmnvalue.EnvSourceStepEnv)
	// A TRACESTATE from the run scope belongs to another span, so replace it
	// even when the step span has no trace state.
	traceState := values[runenv.EnvKeyTraceState]
	if _, inherited := scope.Get(runenv.EnvKeyTraceState); traceState != "" || inherited {
		scope = scope.WithEntry(runenv.EnvKeyTraceState, traceState, cmnvalue.EnvSourceStepEnv)
	}
	env.Scope = scope
	return WithEnv(ctx, env)
}

// hasStepLocalEntry reports whether key comes from the step's own env, its
// container env, or a predecessor output. Run-level sources never use these
// source kinds.
func hasStepLocalEntry(scope *cmnvalue.EnvScope, key string) bool {
	entry, ok := scope.GetEntry(key)
	return ok && (entry.Source == cmnvalue.EnvSourceStepEnv || entry.Source == cmnvalue.EnvSourceOutput)
}

func (r *Runner) setLastError(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	// A run-level result supersedes all earlier step failures. Later
	// failures can still be withdrawn without losing this result.
	r.lastError = err
	r.nodeErrors = nil
}

type nodeFailure struct {
	node *Node
	err  error
}

func (r *Runner) recordNodeError(node *Node, err error) {
	if err == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nodeErrors = append(r.nodeErrors, nodeFailure{node: node, err: err})
}

// Called with r.mu held when a repeat or a step retry actually starts.
func (r *Runner) forgetNodeError(node *Node) {
	r.nodeErrors = slices.DeleteFunc(r.nodeErrors, func(f nodeFailure) bool { return f.node == node })
}

type reopenRestoreOutcome uint8

const (
	reopenRestoreNone reopenRestoreOutcome = iota
	reopenRestoreRestored
	reopenRestoreAborted
)

// restoreReopenedParallelNode atomically checks runner cancellation and
// Node.Stop's NodeAborted status against restoring the pre-reopen state,
// following lock order r.mu -> n.mu -> Data.mu with no I/O or progress
// reporting under lock.
func (r *Runner) restoreReopenedParallelNode(
	ctx context.Context, n *Node, live *liveChildRetryExec, err error, progressCh chan ProgressUpdate,
) (reopenRestoreOutcome, time.Time) {
	if live == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return reopenRestoreNone, time.Time{}
	}
	r.mu.RLock()
	n.mu.Lock()
	canceled := r.canceled != 0 || errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled)
	aborted := n.Status() == ir.NodeAborted
	if canceled || aborted {
		if !aborted {
			n.SetStatus(ir.NodeAborted)
		}
		n.cmd = nil
		n.mu.Unlock()
		r.mu.RUnlock()
		r.report(ctx, progressCh, n)
		return reopenRestoreAborted, time.Time{}
	}
	n.cmd = nil
	n.restoreState(live.previousStep, live.previousState)
	n.mu.Unlock()
	r.mu.RUnlock()

	logger.Warn(ctx, "Reopened parallel step setup failed before dispatch; restoring previous state", tag.Error(err))
	reportProgress(ctx, progressCh, ProgressUpdate{Node: n, Restored: true})
	return reopenRestoreRestored, live.previousState.FinishedAt
}

// failPreparedNode handles a failure during step preparation before execution
// starts. For a reopened finished parallel step, no new child attempt has been
// created yet, so restoring the pre-reopen state preserves the original status,
// aggregated outputs, error, metrics counts, and retry eligibility without
// mutating nodeErrors.
func (r *Runner) failPreparedNode(
	ctx context.Context, n *Node, err error, progressCh chan ProgressUpdate,
) (bool, time.Time) {
	err = preferMaskedRead(ctx, n, err)
	if live := n.liveChildRetryState(); live != nil {
		switch outcome, ts := r.restoreReopenedParallelNode(ctx, n, live, err, progressCh); outcome {
		case reopenRestoreRestored:
			return true, ts
		case reopenRestoreAborted:
			return false, time.Time{}
		case reopenRestoreNone:
		}
	}
	r.recordNodeError(n, err)
	n.MarkError(err)
	n.SetStatus(ir.NodeFailed)
	return false, time.Time{}
}

// Preserve the last recorded failure, independent of plan order.
func (r *Runner) settleNodeErrors() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.nodeErrors); n > 0 {
		r.lastError = r.nodeErrors[n-1].err
		r.nodeErrors = nil
	}
}

func (r *Runner) setPreconditionResults(results []ir.ConditionResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.preconditions = slices.Clone(results)
}

// PreconditionResults returns the latest DAG-level precondition evaluation.
func (r *Runner) PreconditionResults() []ir.ConditionResult {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.preconditions)
}

func (r *Runner) prepareNode(ctx context.Context, node *Node) error {
	if r.dry {
		return nil
	}
	return node.Prepare(ctx, r.logDir, r.dagRunID)
}

func (r *Runner) runHumanTask(ctx context.Context, plan *Plan, node *Node, progressCh chan ProgressUpdate) {
	ctx = r.setupNodeExecutionEnv(ctx, node)
	// A precondition or route check can decide on the task's env, so a masked
	// read there fails a task that has either, whatever they decide.
	if len(node.Step().Preconditions) > 0 || len(plan.routes(node)) > 0 {
		if err := maskedReadError(ctx, node); err != nil {
			r.setLastError(err)
			node.MarkError(err)
			node.SetStatus(ir.NodeFailed)
			r.report(ctx, progressCh, node)
			return
		}
	}
	met, err := r.meetsPreconditions(ctx, plan, node, progressCh)
	if err != nil {
		r.handlePreconditionError(plan, err)
		return
	}
	if !met {
		return
	}

	task := node.Step().HumanTask
	prompt, err := resolveRuntimeString(ctx, task.Prompt, cmnvalue.WorkflowField("with.prompt"))
	if err != nil {
		err = fmt.Errorf("failed to evaluate human task prompt: %w", err)
		r.setLastError(err)
		node.MarkError(err)
		node.SetStatus(ir.NodeFailed)
		r.report(ctx, progressCh, node)
		return
	}

	artifacts, err := resolveHumanTaskArtifacts(ctx, task.Artifacts)
	if err != nil {
		err = fmt.Errorf("failed to evaluate human task artifacts: %w", err)
		r.setLastError(err)
		node.MarkError(err)
		node.SetStatus(ir.NodeFailed)
		r.report(ctx, progressCh, node)
		return
	}

	if r.dry {
		node.CompleteHumanTaskDryRun(prompt, artifacts)
	} else {
		node.OpenHumanTask(prompt, artifacts, time.Now())
	}
	r.report(ctx, progressCh, node)
}

// clampDependentStarts keeps the start of each dependent of a node that just
// finished from being earlier than the finish of that node. A dependent can
// start while the finish is being recorded, because its status is final before
// its finish time is set.
func (r *Runner) clampDependentStarts(plan *Plan, node *Node) {
	state := node.State()
	if state.FinishedAt.IsZero() {
		return
	}
	for _, depID := range plan.Dependents(node.id) {
		dep := plan.GetNode(depID)
		// A dependent that started before this node did keeps the times of an
		// earlier run, such as a step retry without its downstream steps.
		if dep.State().StartedAt.Before(state.StartedAt) {
			continue
		}
		dep.ClampStartedAt(state.FinishedAt)
	}
}

// clampStartToDependencies keeps the start of a node from being earlier than
// the finish of any dependency. The clock can give an earlier value because of
// its resolution or an adjustment. A real later start is kept as it is.
func (r *Runner) clampStartToDependencies(plan *Plan, node *Node) {
	var latest time.Time
	for _, depID := range plan.Dependencies(node.id) {
		if finished := plan.GetNode(depID).State().FinishedAt; finished.After(latest) {
			latest = finished
		}
	}
	node.ClampStartedAt(latest)
}

func (r *Runner) teardownNode(node *Node) error {
	if r.dry {
		return nil
	}
	return node.Teardown()
}

func (r *Runner) teardownPreparedNode(node *Node) {
	if err := r.teardownNode(node); err != nil {
		r.setLastError(err)
		node.SetStatus(ir.NodeFailed)
	}
}

// setupChatContext loads the messages that a step's execution continues. A
// step that talks with a person loads them on each attempt instead
// (loadChatTurn).
func (r *Runner) setupChatContext(ctx context.Context, node *Node) error {
	if node.Step().TalksWithPerson() {
		return nil
	}
	r.setupChatMessages(ctx, node)
	return r.setupPushBackConversation(ctx, node)
}

// loadChatTurn loads the messages that an attempt of a chat step's turn
// continues, so a retry never answers without them. An error fails the
// attempt, which the step's retry policy may retry.
func (r *Runner) loadChatTurn(ctx context.Context, node *Node) error {
	if !node.Step().TalksWithPerson() {
		return nil
	}
	// A failed attempt leaves the messages it had, which the next one
	// reads again from the store.
	node.SetChatMessages(nil)
	r.setupChatMessages(ctx, node)
	if err := r.setupPushBackConversation(ctx, node); err != nil {
		return fmt.Errorf("%w: %w", errChatTurnMessages, err)
	}
	return nil
}

// saveChatTurn saves the messages of a chat step's successful attempt. A turn
// ends only once they are saved: an error fails the attempt, and the step
// keeps the message that the turn answered.
func (r *Runner) saveChatTurn(ctx context.Context, node *Node) error {
	if !node.Step().TalksWithPerson() {
		return nil
	}
	if err := r.saveChatMessages(ctx, node); err != nil {
		return fmt.Errorf("%w: saving the messages of the turn: %w", errChatTurnMessages, err)
	}
	return nil
}

// finishChatMessages saves the messages of a step that ran. The attempt of
// a step that talks with a person saved them already, so its turn answered
// its message. An ask_user turn that asked nothing ends the conversation.
func (r *Runner) finishChatMessages(ctx context.Context, node *Node) {
	if step := node.Step(); step.TalksWithPerson() {
		switch {
		case step.AskUser && !node.askedQuestion.Load():
			node.endConversation(time.Now())
		case node.State().Status == ir.NodeWaiting:
			node.finishChatTurn()
		}
		return
	}
	if err := r.saveChatMessages(ctx, node); err != nil {
		logger.Warn(ctx, "Failed to write chat messages", tag.Error(err))
	}
}

// setupChatMessages loads and merges chat messages from dependent steps.
func (r *Runner) setupChatMessages(ctx context.Context, node *Node) {
	if r.messagesHandler == nil {
		return
	}

	step := node.Step()

	if !stepSupportsChatMessages(step) {
		return
	}

	if len(step.Depends) == 0 {
		return
	}

	// Read messages from each dependency step
	var inherited []ir.LLMMessage
	for _, dep := range step.Depends {
		msgs, err := r.messagesHandler.ReadStepMessages(ctx, dep)
		if err != nil {
			logger.Warn(ctx, "Failed to read chat messages for dependency",
				tag.Step(dep), tag.Error(err))
			continue
		}
		inherited = append(inherited, msgs...)
	}

	// Deduplicate system messages (keep only first)
	inherited = ir.DeduplicateSystemMessages(inherited)
	if len(inherited) > 0 {
		node.SetChatMessages(inherited)
	}
}

// saveChatMessages saves the node's chat messages to the handler.
func (r *Runner) saveChatMessages(ctx context.Context, node *Node) error {
	if r.messagesHandler == nil {
		return nil
	}

	savedMsgs := node.GetChatMessages()
	if len(savedMsgs) == 0 {
		return nil
	}

	// Direct write - no read-modify-write cycle
	return r.messagesHandler.WriteStepMessages(ctx, node.Step().Name, savedMsgs)
}

// setupPushBackConversation loads the step's own previous conversation for
// AI steps being re-executed after push-back, and for every turn of a step
// that talks with a person, so a retry continues its conversation too. The
// step's own messages REPLACE any dependency messages, which they already
// hold from the first execution. Non-AI steps are unaffected. An error
// means such a step's earlier messages could not be read; another step goes
// on without them.
func (r *Runner) setupPushBackConversation(ctx context.Context, node *Node) error {
	if r.messagesHandler == nil {
		return nil
	}
	step := node.Step()
	if !stepSupportsChatMessages(step) {
		return nil
	}
	if !step.TalksWithPerson() && node.State().ApprovalIteration == 0 {
		return nil
	}

	ownMessages, err := r.messagesHandler.ReadStepMessages(ctx, step.Name)
	if err != nil {
		if step.TalksWithPerson() {
			return fmt.Errorf("reading the step's earlier messages: %w", err)
		}
		logger.Warn(ctx, "Failed to read own messages for push-back",
			tag.Step(step.Name), tag.Error(err))
		return nil
	}
	if len(ownMessages) == 0 {
		return nil
	}

	if len(ownMessages) > 200 {
		logger.Warn(ctx, "Large conversation history after push-back iterations",
			tag.Step(step.Name), slog.Int("messageCount", len(ownMessages)),
			slog.Int("iteration", node.State().ApprovalIteration))
	}

	// REPLACE (not merge) — dependencies are already embedded in the
	// previous conversation from iteration 0.
	node.SetChatMessages(ownMessages)
	return nil
}

func stepSupportsChatMessages(step ir.Step) bool {
	return registry.ExecutorCapabilitiesFor(step.ExecutorConfig.Type).LLM
}

func (r *Runner) setupVariables(ctx context.Context, plan *Plan, node *Node) (context.Context, error) {
	// Each execution records the masked outputs its fields read.
	ctx = cmnvalue.TrackMaskedReads(ctx)
	ctx, err := withStepSecretContext(ctx, node.Step())
	if err != nil {
		return ctx, err
	}
	env, err := NewPlanEnvForNodeWithError(ctx, node, plan)
	if err != nil {
		return ctx, err
	}
	node.SetWorkingDir(env.WorkingDir)
	if node.Step().RepeatPolicy.RepeatMode != "" {
		env.Scope = env.Scope.WithEntry(
			runenv.EnvKeyDAGRunStepRepeatIndex, strconv.Itoa(node.State().DoneCount), cmnvalue.EnvSourceStepEnv,
		)
	}

	if err := addStepVariables(ctx, &env, planPredecessorNodes(plan, node)); err != nil {
		return ctx, err
	}
	if ct := env.stepContainer(); ct != nil {
		if err := addContainerEnvFileVars(ctx, &env, ct); err != nil {
			return ctx, err
		}
	}
	if _, err := env.ResolveShell(ctx); err != nil {
		return ctx, err
	}

	return WithEnv(ctx, env), nil
}

// addStepVariables layers saved predecessor outputs and declared step values
// without fetching secrets, reading environment files, or setting up a shell.
func addStepVariables(ctx context.Context, env *Env, predecessors []*Node) error {
	for _, predNode := range predecessors {
		// Add predecessor outputs to scope
		if outputs := predNode.OutputVariablesMap(); len(outputs) > 0 {
			stepID := predNode.Step().ID
			if stepID == "" {
				stepID = predNode.Step().Name
			}
			env.Scope = env.Scope.WithStepOutputs(outputs, stepID, predNode.maskedVariables()...)
		}
	}

	// Path-dependent environment values are resolved after build paths
	// enter scope. Output-dependent values are refreshed for every attempt.
	stepEnv := env.Step.Env
	if env.DAG != nil && env.DAG.Type == ir.TypeBuild {
		_, hasPathOutput := env.Step.PathOutput()
		if len(env.Step.Inputs) > 0 || hasPathOutput {
			stepEnv = environmentWithoutAttemptPaths(stepEnv)
		}
	}
	if err := addResolvedEnvVars(ctx, env, stepEnv, "env.", cmnvalue.StepEnvField); err != nil {
		return err
	}

	if ct := env.stepContainer(); ct != nil {
		return addResolvedEnvVars(ctx, env, ct.Env, "container.env.", cmnvalue.ContainerEnvField)
	}
	return nil
}

func (env *Env) stepContainer() *ir.Container {
	if env.Step.Container != nil || env.DAG == nil {
		return env.Step.Container
	}
	return env.DAG.Container
}

func environmentWithoutAttemptPaths(values []string) []string {
	filtered := make([]string, 0, len(values))
	for _, value := range values {
		if !cmnvalue.HasReferenceToNamespace(value, "inputs", "outputs") {
			filtered = append(filtered, value)
		}
	}
	return filtered
}

func environmentWithoutAttemptOutputs(values []string) []string {
	filtered := make([]string, 0, len(values))
	for _, value := range values {
		if !cmnvalue.HasReferenceToNamespace(value, "outputs") {
			filtered = append(filtered, value)
		}
	}
	return filtered
}

func addResolvedEnvVars(ctx context.Context, env *Env, envList []string, fieldPrefix string, fieldForKey func(string) cmnvalue.Field) error {
	for _, v := range envList {
		key, value, found := strings.Cut(v, "=")
		if !found {
			return fmt.Errorf("invalid environment variable format %q", v)
		}
		evaluatedValue, err := resolverFromEnv(ctx, *env).String(ctx, value, fieldForKey(fieldPrefix+key))
		if err != nil {
			return fmt.Errorf("failed to evaluate environment variable %q: %w", v, err)
		}
		env.Scope = env.Scope.WithEntry(key, evaluatedValue, cmnvalue.EnvSourceStepEnv)
	}
	return nil
}

// addContainerEnvFileVars adds the variables of the container's env_file
// entries to the scope without evaluating their values. Keys declared in the
// container's env keep their values, so env_file variables sit between step
// env and container env (spec 006).
func addContainerEnvFileVars(ctx context.Context, env *Env, ct *ir.Container) error {
	if len(ct.EnvFile) == 0 {
		return nil
	}

	paths := make([]string, len(ct.EnvFile))
	for i, path := range ct.EnvFile {
		field := cmnvalue.ContainerField(fmt.Sprintf("container.env_file[%d]", i))
		resolved, err := resolverFromEnv(ctx, *env).String(ctx, path, field)
		if err != nil {
			return fmt.Errorf("failed to evaluate container env_file %q: %w", path, err)
		}
		paths[i] = resolved
	}
	var dagLocation string
	if env.DAG != nil {
		dagLocation = env.DAG.Location
	}
	vars, err := runtimeenv.LoadEnvFiles(paths, env.WorkingDir, dagLocation)
	if err != nil {
		return fmt.Errorf("failed to load container env_file: %w", err)
	}

	declared := make(map[string]struct{}, len(ct.Env))
	for _, entry := range ct.Env {
		key, _, _ := strings.Cut(entry, "=")
		declared[key] = struct{}{}
	}
	for _, entry := range vars {
		key, value, _ := strings.Cut(entry, "=")
		if _, ok := declared[key]; !ok {
			env.Scope = env.Scope.WithEntry(key, value, cmnvalue.EnvSourceStepEnv)
		}
	}
	return nil
}

func (r *Runner) setupEnvironEventHandler(
	ctx context.Context,
	plan *Plan,
	node *Node,
	extraEnvs map[string]string,
) (context.Context, error) {
	// Preserve any extra env vars from the incoming context (e.g., DAG_WAITING_STEPS)
	existingEnv := GetEnv(ctx)

	ctx, err := withStepSecretContext(ctx, node.Step())
	if err != nil {
		return ctx, err
	}
	env, err := NewPlanEnvWithError(ctx, node.Step(), plan)
	if err != nil {
		return ctx, err
	}
	disableDeclaredStepOutputs(&env)
	node.SetWorkingDir(env.WorkingDir)

	// Add DAG_RUN_STATUS to scope
	env.Scope = env.Scope.WithEntry(
		runenv.EnvKeyDAGRunStatus,
		r.Status(ctx, plan).String(),
		cmnvalue.EnvSourceStepEnv,
	)

	// Copy extra env vars from existing scope that aren't already set
	if existingEnv.Scope != nil {
		for k, v := range existingEnv.Scope.AllBySource(cmnvalue.EnvSourceStepEnv) {
			if _, exists := env.Scope.Get(k); !exists {
				env.Scope = env.Scope.WithEntry(k, v, cmnvalue.EnvSourceStepEnv)
			}
		}
	}

	for k, v := range extraEnvs {
		env.Scope = env.Scope.WithEntry(k, v, cmnvalue.EnvSourceStepEnv)
	}

	if err := addResolvedEnvVars(ctx, &env, node.Step().Env, "env.", cmnvalue.StepEnvField); err != nil {
		return ctx, err
	}
	if _, err := env.ResolveShell(ctx); err != nil {
		return ctx, err
	}

	// Load all output variables from all nodes
	for _, n := range plan.Nodes() {
		if outputs := n.OutputVariablesMap(); len(outputs) > 0 {
			stepID := n.Step().ID
			if stepID == "" {
				stepID = n.Step().Name
			}
			env.Scope = env.Scope.WithStepOutputs(outputs, stepID, n.maskedVariables()...)
		}
	}

	return WithEnv(ctx, env), nil
}

func disableDeclaredStepOutputs(env *Env) {
	if env == nil {
		return
	}
	for id, info := range env.StepMap {
		info.DeclaredOutputs = nil
		env.StepMap[id] = info
	}
}

func (r *Runner) execNode(ctx context.Context, node *Node, progressCh chan ProgressUpdate) error {
	if r.dry {
		r.noteDryRunStep(ctx, node)
		return nil
	}
	report := func() {
		r.report(ctx, progressCh, node)
	}
	if progressCh != nil && node.Step().SubDAG != nil {
		// Send an additional progress notification after the executor is set up
		// so that SubRuns are persisted to storage before the subDAG starts running.
		return r.stepExecutor.ExecuteWithProgress(ctx, node, report, report)
	}
	return r.stepExecutor.ExecuteWithProgress(ctx, node, nil, report)
}

// Signal sends a signal to the runner.
// for a node with repeat policy, it does not stop the node and
// wait to finish current run.
func (r *Runner) Signal(
	ctx context.Context, plan *Plan, sig os.Signal, done chan bool, allowOverride bool,
) {
	r.Stop(ctx, plan, cmdutil.TerminationFromSignal(sig), done, allowOverride)
}

// RequestStop closes admission synchronously, before asynchronous cleanup
// signals running processes. It never waits for an executor.
func (r *Runner) RequestStop(plan *Plan) {
	r.mu.Lock()
	defer r.mu.Unlock()
	plan.requestCancel()
	r.canceled = 1
}

// Stop requests workflow steps to stop according to lifecycle intent.
// Completion excludes lifecycle handlers, which retain their own timeouts.
func (r *Runner) Stop(
	ctx context.Context, plan *Plan, intent cmdutil.TerminationIntent, done chan bool, allowOverride bool,
) {
	isTermination := intent.IsTermination()

	// Record termination before inspecting nodes so execution that has not
	// started yet observes the request.
	if isTermination {
		r.RequestStop(plan)
		r.mu.RLock()
		cancelCheck := r.preconditionCancel
		r.mu.RUnlock()
		if cancelCheck != nil {
			cancelCheck()
		}
	}

	nodes := plan.Nodes()
	if intent.IsForce() {
		r.mu.Lock()
		r.forcedStop = true
		cancel := r.forceCancel
		r.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
	for _, node := range nodes {
		// for a repetitive task, we'll wait for the job to finish
		// until time reaches max wait time
		if node.Step().RepeatPolicy.RepeatMode != "" && !intent.IsForce() {
			logger.Info(ctx, "Waiting for repeat node to finish",
				tag.Step(node.Step().Name),
			)
			continue
		}
		node.Stop(ctx, intent, allowOverride)
	}

	if done != nil && isTermination {
		r.mu.RLock()
		stepsDone := r.stepsDone
		r.mu.RUnlock()
		if stepsDone != nil {
			<-stepsDone
		}
		done <- true
	}
}

// Cancel sends -1 signal to all nodes.
func (r *Runner) Cancel(p *Plan) {
	r.RequestStop(p)
	for _, node := range p.Nodes() {
		node.Cancel()
	}
}

// Status returns the status of the runner.
func (r *Runner) Status(ctx context.Context, p *Plan) ir.Status {
	if r.isFailed() {
		return ir.Failed
	}
	if r.isCanceled() && !r.isSucceed(p) {
		return ir.Aborted
	}
	if !p.IsStarted() {
		return ir.NotStarted
	}

	// Get node states atomically, then check plan finished state.
	// Note: IsFinished() is called separately, so there's a small window where
	// the plan could be marked finished between these calls. This is acceptable
	// for status reporting as it self-corrects on the next Status() call.
	states := p.NodeStates()

	if states.HasRunning {
		return ir.Running
	}
	if states.HasRetrying {
		return ir.Queued
	}
	if states.HasRejected {
		return ir.Rejected
	}
	if states.HasWaiting {
		return ir.Waiting
	}
	if states.HasNotStarted && !p.IsFinished() {
		return ir.Running
	}
	if r.forcedStatus != nil {
		return *r.forcedStatus
	}

	partial := r.isPartialSuccess(ctx, p)
	// A step that an earlier attempt left failed set no error in this one.
	if !partial && (r.isError() || states.HasFailed) {
		return ir.Failed
	}
	// The work of an aborted step is not done, also when an earlier attempt left
	// it so. In an agent DAG the agent decides whether the work is done.
	if states.HasAborted && !p.IsAgent() {
		if r.isTimedOut() {
			return ir.Failed
		}
		return ir.Aborted
	}
	if partial {
		return ir.PartiallySucceeded
	}
	return ir.Succeeded
}

// IncompleteError returns the error of a run that ends aborted although neither
// a person nor a timeout stopped it, because a retry left aborted steps as they
// were. It returns nil for any other run.
func (r *Runner) IncompleteError(ctx context.Context, p *Plan) error {
	if r.isCanceled() || r.Status(ctx, p) != ir.Aborted {
		return nil
	}
	if text := ir.IncompleteRunError(p.StepNames(ir.NodeAborted)); text != "" {
		return errors.New(text)
	}
	return nil
}

// isTimedOut reports whether the DAG timeout cut off the steps.
func (r *Runner) isTimedOut() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.timedOut
}

func (r *Runner) isError() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lastError != nil || len(r.nodeErrors) != 0
}

// HandlerNode returns the handler node with the given name.
func (r *Runner) HandlerNode(name ir.HandlerType) *Node {
	r.handlerMu.RLock()
	defer r.handlerMu.RUnlock()
	if v, ok := r.handlers[name]; ok {
		return v
	}
	return nil
}

// handlersBeforeSteps and handlersAfterSteps list the lifecycle handlers by
// when they run relative to the DAG's steps.
var (
	handlersBeforeSteps = []ir.HandlerType{ir.HandlerOnInit}
	handlersAfterSteps  = []ir.HandlerType{
		ir.HandlerOnWait,
		ir.HandlerOnSuccess,
		ir.HandlerOnFailure,
		ir.HandlerOnAbort,
		ir.HandlerOnExit,
	}
)

// NodesInRunOrder returns the plan's step nodes together with the lifecycle
// handler nodes that were configured, ordered by when they run. Handlers that
// the DAG does not declare are omitted.
func (r *Runner) NodesInRunOrder(plan *Plan) []*Node {
	var steps []*Node
	if plan != nil {
		steps = plan.Nodes()
	}

	nodes := make([]*Node, 0, len(steps)+len(handlersBeforeSteps)+len(handlersAfterSteps))
	for _, handler := range handlersBeforeSteps {
		if node := r.HandlerNode(handler); node != nil {
			nodes = append(nodes, node)
		}
	}
	nodes = append(nodes, steps...)
	for _, handler := range handlersAfterSteps {
		if node := r.HandlerNode(handler); node != nil {
			nodes = append(nodes, node)
		}
	}
	return nodes
}

// isCanceled returns true if the runner is canceled.
func (r *Runner) isCanceled() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.canceled == 1
}

func (r *Runner) isFailed() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.failed == 1
}

// upstreamBlock returns the error of a step this attempt set out to run and
// aborted because a step it depends on failed or was aborted, or nil if there is
// none. A failed upstream is the root cause of a chain, so it wins wherever its
// step is listed. Errors restored from earlier attempts do not match these
// sentinels.
func upstreamBlock(plan *Plan) error {
	var block error
	var reopenedIncompleteMemo map[int]bool
	for _, node := range plan.Nodes() {
		if !blockedByUpstream(plan, node) {
			continue
		}
		err := node.State().Error
		if errors.Is(err, ErrUpstreamFailed) {
			return err
		}
		if errors.Is(err, ErrUpstreamAborted) {
			if reopenedIncompleteMemo == nil {
				reopenedIncompleteMemo = make(map[int]bool, len(plan.Nodes()))
			}
			if abortedOnlyByReopenedIncomplete(plan, node, reopenedIncompleteMemo) {
				continue
			}
		}
		block = err
	}
	return block
}

// abortedOnlyByReopenedIncomplete reports whether every aborted dependency of
// node traces exclusively to reopened finished parallel steps that ended
// incomplete. Ordinary runs and active-group retries never set
// reopenedIncomplete, so their ErrUpstreamAborted behavior is unchanged.
func abortedOnlyByReopenedIncomplete(plan *Plan, node *Node, memo map[int]bool) bool {
	if cached, ok := memo[node.id]; ok {
		return cached
	}
	hasAbortedDep := false
	for _, depID := range plan.Dependencies(node.id) {
		dep := plan.GetNode(depID)
		if dep == nil {
			continue
		}
		state := dep.State()
		if state.Status != ir.NodeAborted {
			continue
		}
		hasAbortedDep = true
		if dep.isReopenedIncomplete() {
			continue
		}
		if errors.Is(state.Error, ErrUpstreamAborted) && abortedOnlyByReopenedIncomplete(plan, dep, memo) {
			continue
		}
		memo[node.id] = false
		return false
	}
	memo[node.id] = hasAbortedDep
	return hasAbortedDep
}

// failedStepError returns the error of a failed step, preferring one that
// continue_on does not cover, or nil if no step failed.
func failedStepError(ctx context.Context, plan *Plan) error {
	var failure error
	for _, node := range plan.Nodes() {
		state := node.State()
		if state.Status != ir.NodeFailed {
			continue
		}
		covered := node.ShouldContinue(ctx)
		if failure != nil && covered {
			continue
		}
		failure = fmt.Errorf("step %q failed", node.Name())
		if state.Error != nil {
			failure = fmt.Errorf("%w: %w", failure, state.Error)
		}
		if !covered {
			return failure
		}
	}
	return failure
}

// noListedNode reports a narrowed run whose node list skipped a step with
// nodes and let no step with nodes run on a listed node. It reads the run's
// record, which holds its foreach bodies, handlers, and dag.run child runs,
// and the attempts a retry continues.
func (r *Runner) noListedNode(ctx context.Context) bool {
	if !r.checkNodeList {
		return false
	}
	outcome := GetDAGContext(ctx).NodeList
	return outcome.Skipped() && !outcome.Ran()
}

func blockedByUpstream(plan *Plan, node *Node) bool {
	err := node.State().Error
	return plan.IsRetrySelected(node) && (errors.Is(err, ErrUpstreamFailed) || errors.Is(err, ErrUpstreamAborted))
}

// settleBlockedNodes ends every node that the restored state of a retry blocks
// before anything runs. No completion reaches these nodes later, and a node can
// be listed before the upstream that blocks it, so the scan repeats until
// nothing changes.
func settleBlockedNodes(ctx context.Context, plan *Plan, nodes []*Node) {
	for changed := true; changed; {
		changed = false
		for _, node := range nodes {
			if node.State().Status != ir.NodeNotStarted {
				continue
			}
			isReady(ctx, plan, node)
			changed = changed || node.State().Status != ir.NodeNotStarted
		}
	}
}

// isReady reports whether every dependency of node lets it start. It ends a
// node that a dependency keeps from starting: aborted after a failure, or
// skipped after a skipped dependency. A dependency that is not routed leaves
// the decision to routing (Spec 040), which needs every dependency finished.
func isReady(ctx context.Context, plan *Plan, node *Node) bool {
	routing := false
	for _, depID := range plan.Dependencies(node.id) {
		dep := plan.GetNode(depID)
		state := dep.State()
		status := state.Status

		switch status {
		case ir.NodeSucceeded, ir.NodePartiallySucceeded:
			continue

		case ir.NodeFailed:
			if dep.ShouldContinue(ctx) {
				logger.Debug(ctx, "Dependency failed but allowed to continue",
					tag.Step(node.Name()), tag.Dependency(dep.Name()))
				continue
			}
			logger.Debug(ctx, "Dependency failed",
				tag.Step(node.Name()), tag.Dependency(dep.Name()))
			node.SetStatus(ir.NodeAborted)
			node.SetError(ErrUpstreamFailed)
			return false

		case ir.NodeSkipped:
			if dep.State().SkippedByRetry {
				logger.Debug(ctx, "Dependency skipped by retry",
					tag.Step(node.Name()), tag.Dependency(dep.Name()))
				continue
			}
			if dep.State().SkippedByNodeList {
				logger.Debug(ctx, "Dependency skipped by the node list",
					tag.Step(node.Name()), tag.Dependency(dep.Name()))
				continue
			}
			if dep.ShouldContinue(ctx) {
				logger.Debug(ctx, "Dependency skipped but allowed to continue",
					tag.Step(node.Name()), tag.Dependency(dep.Name()))
				continue
			}
			if len(state.NotRoutedBy) > 0 {
				logger.Debug(ctx, "Dependency not routed",
					tag.Step(node.Name()), tag.Dependency(dep.Name()))
				routing = true
				continue
			}
			logger.Debug(ctx, "Dependency skipped",
				tag.Step(node.Name()), tag.Dependency(dep.Name()))
			node.SetStatus(ir.NodeSkipped)
			node.SetError(ErrUpstreamSkipped)
			return false

		case ir.NodeAborted:
			logger.Debug(ctx, "Dependency aborted",
				tag.Step(node.Name()), tag.Dependency(dep.Name()))
			node.SetStatus(ir.NodeAborted)
			node.SetError(ErrUpstreamAborted)
			return false

		case ir.NodeRejected:
			logger.Debug(ctx, "Dependency rejected",
				tag.Step(node.Name()), tag.Dependency(dep.Name()))
			node.SetStatus(ir.NodeAborted)
			node.SetError(ErrUpstreamRejected)
			return false

		case ir.NodeNotStarted, ir.NodeRunning:
			logger.Debug(ctx, "Dependency not finished",
				tag.Step(node.Name()), tag.Dependency(dep.Name()),
				tag.Status(status.String()))
			return false

		case ir.NodeRetrying:
			logger.Debug(ctx, "Dependency waiting for retry",
				tag.Step(node.Name()), tag.Dependency(dep.Name()))
			return false

		case ir.NodeWaiting:
			logger.Debug(ctx, "Dependency waiting for manual completion",
				tag.Step(node.Name()), tag.Dependency(dep.Name()))
			return false

		default:
			return false
		}
	}
	if routing {
		if routers := ir.NotRoutedBy(routeDependencies(ctx, plan, node), plan.dependencyNames); len(routers) > 0 {
			logger.Debug(ctx, "Step not routed",
				tag.Step(node.Name()), slog.Any("routers", routers))
			node.markNotRouted(routers)
			return false
		}
	}
	return true
}

// routeDependencies returns the finished dependencies of node as routing
// reads them.
func routeDependencies(ctx context.Context, plan *Plan, node *Node) []ir.RouteDependency {
	ids := plan.Dependencies(node.id)
	deps := make([]ir.RouteDependency, 0, len(ids))
	for _, id := range ids {
		dep := plan.GetNode(id)
		state := dep.State()
		deps = append(deps, ir.RouteDependency{
			Step:        dep.Name(),
			NotRoutedBy: state.NotRoutedBy,
			Proceeds:    state.SkippedByRetry || state.SkippedByNodeList || dep.ShouldContinue(ctx),
			RoutesStep:  dep.Step().Router.HasTarget(node.Name()),
		})
	}
	return deps
}

func (r *Runner) runEventHandler(ctx context.Context, plan *Plan, node *Node, extraEnvs map[string]string, progressCh chan ProgressUpdate) error {
	defer node.Finish()

	// A handler reports on the run, so it reads outputs stored masked as they
	// are instead of failing on them.
	ctx = logger.WithValues(ctx, tag.Step(node.Name()))
	ctx = context.WithValue(ctx, lifecycleHandlerKey{}, node.handler)
	var err error
	ctx, err = r.setupEnvironEventHandler(ctx, plan, node, extraEnvs)
	if err != nil {
		node.SetStatus(ir.NodeFailed)
		return err
	}

	if r.dry {
		r.noteDryRunStep(ctx, node)
		node.SetStatus(ir.NodeSucceeded)
		return nil
	}

	if err := node.Prepare(ctx, r.logDir, r.dagRunID); err != nil {
		node.SetStatus(ir.NodeFailed)
		return err
	}
	defer func() { _ = node.Teardown() }()

	if err := node.evalPreconditions(ctx, r.scriptedPrecondition(ctx, node)); err != nil {
		if errors.Is(err, ErrConditionNotMet) {
			node.SetStatus(ir.NodeSkipped)
			return nil
		}
		node.SetStatus(ir.NodeFailed)
		return err
	}

	node.SetStatus(ir.NodeRunning)
	// The start is reported before the handler runs, as a step's is, so a
	// handler on a worker is known to run before it uses the coordinator.
	r.report(ctx, progressCh, node)

	if err := r.stepExecutor.Execute(ctx, node); err != nil {
		node.SetStatus(ir.NodeFailed)
		return err
	}

	// A handler the node list left with no node stays skipped.
	if !node.State().SkippedByNodeList {
		node.SetStatus(ir.NodeSucceeded)
	}
	return nil
}

func (r *Runner) setup(ctx context.Context) (err error) {
	if !r.dry {
		if err := os.MkdirAll(r.logDir, 0750); err != nil {
			return fmt.Errorf("failed to create log directory: %w", err)
		}
	}

	// Initialize handlers
	r.handlerMu.Lock()
	defer r.handlerMu.Unlock()

	r.handlers = make(map[ir.HandlerType]*Node)
	handlerSteps := map[ir.HandlerType]*ir.Step{
		ir.HandlerOnInit:    r.onInit,
		ir.HandlerOnExit:    r.onExit,
		ir.HandlerOnSuccess: r.onSuccess,
		ir.HandlerOnFailure: r.onFailure,
		ir.HandlerOnAbort:   r.onAbort,
		ir.HandlerOnWait:    r.onWait,
	}
	for handlerType, step := range handlerSteps {
		// A selected-steps run without a graph end step calls no handler that
		// runs after the steps, so these handlers get no node and no status.
		if r.skipHandlers && handlerType != ir.HandlerOnInit {
			continue
		}
		if step != nil {
			r.handlers[handlerType] = &Node{Data: newSafeData(NodeData{Step: *step}), handler: handlerType}
		}
	}

	r.metrics.startTime = time.Now()

	logger.Debug(ctx, "Runner setup complete",
		slog.Int("maxActiveRuns", r.maxActiveRuns),
		slog.Duration("timeout", r.timeout),
		slog.Bool("dry", r.dry),
	)

	return nil
}

func (r *Runner) setCanceled() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.canceled = 1
}

func (r *Runner) setFailed() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = 1
}

// watchPreconditionStop returns a context for the DAG-level precondition check
// that Stop cancels, including a stop that arrived before the check started.
// The returned func ends the watch and must be called once the check returns.
func (r *Runner) watchPreconditionStop(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	r.mu.Lock()
	r.preconditionCancel = cancel
	r.mu.Unlock()
	if r.isCanceled() {
		cancel()
	}
	return ctx, func() {
		r.mu.Lock()
		r.preconditionCancel = nil
		r.mu.Unlock()
		cancel()
	}
}

func (r *Runner) resetRunState(plan *Plan) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.canceled = 0
	if plan.isCancelRequested() {
		r.canceled = 1
	} else {
		r.forcedStop = false
	}
	r.failed = 0
	r.timedOut = false
	r.lastError = nil
	r.nodeErrors = nil
	r.preconditions = nil
}

func (r *Runner) isSucceed(p *Plan) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, node := range p.Nodes() {
		nodeStatus := node.State().Status
		if nodeStatus == ir.NodeSucceeded || nodeStatus == ir.NodeSkipped || nodeStatus == ir.NodePartiallySucceeded {
			continue
		}
		return false
	}
	return true
}

// isPartialSuccess checks if the DAG completed with some failures that were allowed to continue.
// This represents scenarios where execution continued despite failures due to continueOn conditions.
func (r *Runner) isPartialSuccess(ctx context.Context, p *Plan) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	hasFailuresWithContinueOn := false
	hasSuccessfulNodes := false

	// First pass: check if any failed node is NOT allowed to continue
	// If so, this is an error, not partial success
	for _, node := range p.Nodes() {
		if node.State().Status == ir.NodeFailed {
			if !node.ShouldContinue(ctx) {
				// Found a failed node that was NOT allowed to continue
				// This disqualifies the DAG from being partial success
				return false
			}
		}
		// A step the plan set out to run never ran, so its work is not done.
		if blockedByUpstream(p, node) {
			return false
		}
	}

	// Second pass: check for partial success conditions
	for _, node := range p.Nodes() {
		switch node.State().Status {
		case ir.NodeSucceeded:
			hasSuccessfulNodes = true
		case ir.NodeFailed:
			if node.ShouldContinue(ctx) && !node.ShouldMarkSuccess(ctx) {
				hasFailuresWithContinueOn = true
			}
		case ir.NodePartiallySucceeded:
			// Partial success at node level contributes to overall partial success
			hasFailuresWithContinueOn = true
			hasSuccessfulNodes = true
		case ir.NodeNotStarted, ir.NodeRunning, ir.NodeRetrying, ir.NodeAborted, ir.NodeSkipped, ir.NodeWaiting, ir.NodeRejected:
			// These statuses don't affect partial success determination, but are needed for linter
		}
	}

	// Partial success requires:
	// 1. At least one failed node with continueOn (some non-critical failures)
	// 2. No failed nodes without continueOn (checked in first pass)
	// Note: Skipped nodes alone do not count as successful completion
	return hasSuccessfulNodes && hasFailuresWithContinueOn
}

func (r *Runner) isTimeout(startedAt time.Time) bool {
	return r.timeout > 0 && time.Since(startedAt) > r.timeout
}

// GetMetrics returns the current metrics for the runner
func (r *Runner) GetMetrics() map[string]any {
	r.mu.RLock()
	defer r.mu.RUnlock()

	metrics := map[string]any{
		"totalNodes":         r.metrics.totalNodes,
		"completedNodes":     r.metrics.completedNodes,
		"failedNodes":        r.metrics.failedNodes,
		"skippedNodes":       r.metrics.skippedNodes,
		"canceledNodes":      r.metrics.canceledNodes,
		"totalExecutionTime": r.metrics.totalExecutionTime.String(),
	}

	return metrics
}

// shouldRetryNode handles the retry logic for a node based on exit codes and retry policy
func (r *Runner) shouldRetryNode(ctx context.Context, node *Node, execErr error) (shouldRetry bool) {
	exitCode := 1
	// The recorded exit code is the one continue_on.exit_code sees, so prefer
	// it over one parsed from the error text. A step failed by fail_on keeps
	// the exit code 0 of its command.
	if code := node.State().ExitCode; code != 0 || errors.Is(execErr, errFailOn) {
		exitCode = code
	} else if code, found := exitCodeFromError(execErr); found {
		exitCode = code
		logger.Debug(ctx, "Resolved exit code from error",
			tag.Error(execErr),
			tag.ExitCode(exitCode),
		)
	} else {
		logger.Debug(ctx, "Could not determine exit code",
			tag.Error(execErr),
			slog.String("error-type", fmt.Sprintf("%T", execErr)),
		)
	}

	shouldRetry = node.retryPolicy.ShouldRetry(exitCode)
	// An agent attempt that ended auth_required is never retried: a new
	// attempt with the same credential cannot succeed (Spec 091).
	if agentErr, ok := executor.AsAgentError(execErr); ok && agentErr.Kind == ir.AgentKindAuthRequired {
		shouldRetry = false
	}
	// An attempt that may have changed something it could not confirm is
	// never retried: a new attempt could make the change twice.
	if executor.IsUnsettled(execErr) || node.State().Unsettled {
		shouldRetry = false
	}
	logger.Debug(ctx, "Checking retry policy",
		tag.ExitCode(exitCode),
		slog.Any("allowed-codes", node.retryPolicy.ExitCodes),
		slog.Bool("should-retry", shouldRetry),
	)

	if !shouldRetry {
		// The exit code is not retryable; settle the failure now.
		r.finalizeFailedNode(ctx, node, execErr)
		return false
	}

	logger.Info(ctx, "Step execution failed; retrying",
		tag.Error(execErr),
		slog.Int("retry", node.GetRetryCount()),
		tag.ExitCode(exitCode),
	)

	if externalStepRetryEnabled(ctx) {
		node.IncRetryCount()
		node.SetStatus(ir.NodeRetrying)
		logger.Info(ctx, "Step retry will be scheduled by the parent executor",
			slog.Int("retry", node.GetRetryCount()),
			slog.Duration("interval", ir.CalculateBackoffInterval(
				node.Step().RetryPolicy.Interval,
				node.Step().RetryPolicy.Backoff,
				node.Step().RetryPolicy.MaxInterval,
				node.GetRetryCount()-1,
			)),
		)
		return false
	}

	node.IncRetryCount()
	return true
}

// waitForRetry waits for the backoff of an inline retry, then sets the node
// to running so that it is retried. It reports false, with the node aborted,
// when the run stops during the wait.
func (r *Runner) waitForRetry(ctx context.Context, node *Node, execErr error) bool {
	interval := ir.CalculateBackoffInterval(
		node.Step().RetryPolicy.Interval,
		node.Step().RetryPolicy.Backoff,
		node.Step().RetryPolicy.MaxInterval,
		node.GetRetryCount()-1, // -1 because the count includes this retry
	)
	if !r.waitForStep(ctx, node, interval) || r.isCanceled() {
		node.SetStatus(ir.NodeAborted)
		if !r.isCanceled() && r.runDeadlineEnded(ctx) {
			// The run's deadline, not a stop, a DAG timeout, or the failed
			// attempt, ended the step.
			execErr = errors.Join(execErr, ctx.Err())
		}
		r.setLastError(execErr)
		return false
	}
	node.SetRetriedAt(time.Now())
	node.SetStatus(ir.NodeRunning)
	return true
}

// recoverNodePanic handles panic recovery for a node goroutine.
// It signals progressCh so the agent can write the updated status to storage.
func (r *Runner) recoverNodePanic(ctx context.Context, node *Node, progressCh chan ProgressUpdate) {
	if panicObj := recover(); panicObj != nil {
		stack := string(debug.Stack())
		err := fmt.Errorf("panic recovered in node %s: %v\n%s", node.Name(), panicObj, stack)
		logger.Error(ctx, "Panic occurred",
			tag.Error(err),
			slog.String("stack", stack),
		)
		node.MarkError(err)
		r.setLastError(err)

		// Update metrics for failed node
		r.mu.Lock()
		r.metrics.failedNodes++
		r.mu.Unlock()

		// Signal progress so status is written to storage
		r.report(ctx, progressCh, node)
	}
}

// finishNode updates metrics and finalizes the node.
func (r *Runner) finishNode(node *Node, wg *sync.WaitGroup) {
	r.mu.Lock()
	defer r.mu.Unlock()

	switch node.State().Status {
	case ir.NodeSucceeded, ir.NodePartiallySucceeded:
		r.metrics.completedNodes++
	case ir.NodeFailed, ir.NodeRejected:
		r.metrics.failedNodes++
	case ir.NodeSkipped:
		r.metrics.skippedNodes++
	case ir.NodeAborted:
		r.metrics.canceledNodes++
	case ir.NodeWaiting, ir.NodeNotStarted, ir.NodeRunning, ir.NodeRetrying:
		// Waiting nodes are counted when they complete after manual input.
		// NotStarted/Running should not happen at this point.
	}

	if node.State().Status != ir.NodeWaiting || node.Step().HumanTask == nil {
		node.Finish()
	}
	if wg != nil {
		wg.Done()
	}
}

func externalStepRetryEnabled(ctx context.Context) bool {
	if os.Getenv(runenv.EnvKeyExternalStepRetry) != "" {
		return true
	}

	rCtx := runctx.GetContext(ctx)
	if value, ok := rCtx.UserEnvsMap()[runenv.EnvKeyExternalStepRetry]; ok {
		return value != ""
	}
	return false
}

// handlePreconditionError records a step precondition error and cancels the
// run. An interrupted check leaves the run to the abort or timeout that
// interrupted it, so the run ends as that event defines: an abort records no
// error, and a timeout records the interruption as the failure.
func (r *Runner) handlePreconditionError(plan *Plan, err error) {
	if !errors.Is(err, errConditionInterrupted) {
		r.setLastError(err)
		r.Cancel(plan)
		return
	}
	if !r.isCanceled() {
		r.setLastError(err)
	}
}

// evalPreconditions evaluates the routes of the routers that list the node,
// then its preconditions, with those that run a command taking the outcome
// scripted holds when it is not nil. A step that a router does not pick
// checks no precondition. A precondition decides on what it reads, so a
// masked read fails the step whatever the precondition decides; readErr
// reports it.
func evalPreconditions(ctx context.Context, node *Node, routes []stepRoute, scripted *bool) (err, readErr error) {
	ctx = cmnvalue.TrackMaskedReads(ctx)
	// A precondition command does not run on a masked value.
	cmnvalue.RejectMaskedReads(ctx)
	err = node.evalRoutes(ctx, routes)
	if err == nil {
		err = node.evalPreconditions(ctx, scripted)
	}
	return err, maskedReadError(ctx, node)
}

// scriptedDAGPrecondition returns the outcome the condition override scripts
// for the DAG-level preconditions that run a command, or nil.
func (r *Runner) scriptedDAGPrecondition() *bool {
	if r.conditions == nil {
		return nil
	}
	return r.conditions.DAGPrecondition()
}

// scriptedPrecondition returns the outcome the condition override scripts
// for the node's preconditions that run a command, or nil.
func (r *Runner) scriptedPrecondition(ctx context.Context, node *Node) *bool {
	if r.conditions == nil {
		return nil
	}
	return r.conditions.Precondition(ctx, node.Step())
}

// maskedReadError returns the error for an output restored masked that the
// node read through ctx, or nil. The original value is gone, so the step
// would run on starred text.
func maskedReadError(ctx context.Context, node *Node) error {
	return stepMaskedRead(ctx, node, cmnvalue.MaskedRead(ctx))
}

// preferMaskedRead returns the node's masked read in place of err, which the
// starred value can cause, such as by failing to parse; otherwise err.
func preferMaskedRead(ctx context.Context, node *Node, err error) error {
	if readErr := maskedReadError(ctx, node); readErr != nil {
		return readErr
	}
	return err
}

// stepMaskedRead returns the masked read err reports as the node's error, or
// nil when err reports none.
func stepMaskedRead(ctx context.Context, node *Node, err error) error {
	read, ok := errors.AsType[*cmnvalue.MaskedReadError](err)
	if !ok {
		return nil
	}
	// A reference names the producing step by id; retry selects it by name.
	named := *read
	if rCtx, ok := LookupDAGContext(ctx); ok && rCtx.DAG != nil {
		if i := slices.IndexFunc(rCtx.DAG.Steps, func(step ir.Step) bool { return step.ID == read.Step }); i >= 0 {
			named.Step = rCtx.DAG.Steps[i].Name
		}
	}
	return fmt.Errorf("step %q %w", node.Name(), &named)
}

func isMaskedRead(err error) bool {
	_, ok := errors.AsType[*cmnvalue.MaskedReadError](err)
	return ok
}

// meetsPreconditions evaluates the routes and preconditions of a node and
// updates its status accordingly.
func (r *Runner) meetsPreconditions(ctx context.Context, plan *Plan, node *Node, progressCh chan ProgressUpdate) (bool, error) {
	err, readErr := evalPreconditions(ctx, node, plan.routes(node), r.scriptedPrecondition(ctx, node))
	if readErr != nil && !errors.Is(err, errConditionInterrupted) {
		node.SetStatus(ir.NodeFailed)
		node.MarkError(readErr)
		r.setLastError(readErr)
		r.report(ctx, progressCh, node)
		return false, nil
	}
	if err != nil {
		if errors.Is(err, ErrConditionNotMet) {
			if notRouted, ok := errors.AsType[*notRoutedError](err); ok {
				node.markNotRouted(notRouted.routers)
			} else {
				node.SetStatus(ir.NodeSkipped)
			}
			r.report(ctx, progressCh, node)
			return false, nil
		}
		status := ir.NodeFailed
		if errors.Is(err, errConditionInterrupted) {
			status = ir.NodeAborted
		}
		node.SetStatus(status)
		node.SetError(err)
		r.report(ctx, progressCh, node)
		return false, err
	}
	return true, nil
}

// handleNodeExecutionError handles the error from node execution and determines if it should be retried.
// Without canRetry, a failed execution is final.
func (r *Runner) handleNodeExecutionError(ctx context.Context, plan *Plan, node *Node, execErr error, canRetry bool) bool {
	if execErr == nil {
		return false // no error, nothing to handle
	}

	s := node.State().Status
	switch {
	case s == ir.NodeSucceeded || s == ir.NodeAborted || s == ir.NodePartiallySucceeded:
		// do nothing

	// Check for timeout errors first (both step-level and DAG-level)
	case errors.Is(execErr, context.DeadlineExceeded):
		step := node.Step()
		if step.Timeout > 0 {
			// Step-level timeout: Node.Execute already set status to failed and exitCode=124.
			// Keep failed status and ensure we don't retry.
			logTimeout := logger.Info
			if isContinuousStep(step) {
				logTimeout = logger.Debug // the failed event gives the info line
			}
			logTimeout(ctx, "Step timed out (step-level timeout)",
				tag.Timeout(step.Timeout),
				tag.Error(execErr),
			)
			// Ensure status is failed (in case earlier logic differed)
			node.SetStatus(ir.NodeFailed)
		} else if r.isTimeout(plan.StartAt()) {
			// DAG-level timeout -> treat as aborted (global cancellation semantics)
			logger.Info(ctx, "Step deadline exceeded (DAG-level timeout)",
				tag.Timeout(r.timeout),
				tag.Error(execErr),
			)
			node.SetStatus(ir.NodeAborted)
		} else {
			// Parent context canceled or other deadline; mark aborted for safety
			logger.Info(ctx, "Step deadline exceeded", tag.Error(execErr))
			node.SetStatus(ir.NodeAborted)
		}
		r.setLastError(execErr)

	case r.runDeadlineEnded(ctx):
		// The run's deadline passed (non-context error case), so the step
		// is not retried and the deadline is the run's error.
		logger.Info(ctx, "Step deadline exceeded", tag.Error(execErr))
		node.SetStatus(ir.NodeAborted)
		r.recordDeadline(ctx)

	case r.isTimeout(plan.StartAt()):
		// DAG-level timeout (non-context error case)
		logger.Info(ctx, "Step deadline exceeded (DAG-level timeout)",
			tag.Timeout(r.timeout),
			tag.Error(execErr),
		)
		node.SetStatus(ir.NodeAborted)
		r.setLastError(execErr)

	case r.isCanceled():
		node.SetStatus(ir.NodeAborted)

	case isMaskedRead(execErr):
		// A masked read fails the same way on every attempt.
		r.finalizeFailedNode(ctx, node, execErr)

	case canRetry && node.retryPolicy.Limit > node.GetRetryCount():
		if r.shouldRetryNode(ctx, node, execErr) {
			return true
		}

	default:
		// node execution error is unexpected and unrecoverable
		r.finalizeFailedNode(ctx, node, execErr)
	}

	return false
}

// finalizeFailedNode records a failed execution, promoting the node to
// succeeded when continueOn.markSuccess applies.
func (r *Runner) finalizeFailedNode(ctx context.Context, node *Node, execErr error) {
	node.SetStatus(ir.NodeFailed)
	// A step failed by a masked read did not run on the value, so it is not
	// marked successful.
	if node.ShouldMarkSuccess(ctx) && !isMaskedRead(execErr) && !errors.Is(execErr, errChatTurnMessages) {
		node.SetError(execErr)
		node.SetStatus(ir.NodeSucceeded)
		return
	}
	node.MarkError(execErr)
	r.recordNodeError(node, execErr)
}

// shouldRepeatNode determines if a node should be repeated based on its repeat policy
func (r *Runner) shouldRepeatNode(ctx context.Context, node *Node, execErr error) bool {
	if r.isCanceled() || node.State().Status == ir.NodeAborted || errors.Is(execErr, context.DeadlineExceeded) || isMaskedRead(execErr) {
		return false
	}
	// A repeat is another attempt, which an unsettled failure never gets.
	if executor.IsUnsettled(execErr) || node.State().Unsettled {
		return false
	}

	rp := node.Step().RepeatPolicy

	// Check the hard limit first - this overrides everything
	if rp.Limit > 0 && node.State().DoneCount >= rp.Limit {
		if rp.OnLimit == ir.RepeatOnLimitFail {
			r.failRepeatLimit(ctx, node, rp, execErr)
		}
		return false
	}

	// Reload output variables into context before evaluating conditions
	ctx = r.reloadNodeOutputs(ctx, node)
	// The execution may have failed before it rejected masked reads.
	cmnvalue.RejectMaskedReads(ctx)
	shell := GetEnv(ctx).Shell(ctx)

	var repeat bool
	var err error
	switch rp.RepeatMode {
	case ir.RepeatModeWhile:
		repeat, err = r.evalWhileCondition(ctx, shell, node, rp, execErr)
	case ir.RepeatModeUntil:
		repeat, err = r.evalUntilCondition(ctx, shell, node, rp, execErr)
	default:
		return false
	}
	// Abort and timeout take precedence over a repeat condition result.
	if r.isCanceled() || node.State().Status == ir.NodeAborted {
		return false
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = fmt.Errorf("%w: %w", errConditionInterrupted, ctxErr)
	}
	if err == nil {
		return repeat
	}

	if errors.Is(err, errConditionInterrupted) {
		node.SetStatus(ir.NodeAborted)
		node.SetError(err)
		if !r.isCanceled() {
			r.setLastError(err)
		}
		return false
	}
	if readErr := stepMaskedRead(ctx, node, err); readErr != nil {
		err = readErr
	}
	node.MarkError(err)
	if node.ShouldMarkSuccess(ctx) && !isMaskedRead(err) {
		node.SetStatus(ir.NodeSucceeded)
		return false
	}
	r.setLastError(err)
	return false
}

// reloadNodeOutputs updates the context with the node's current output variables.
func (r *Runner) reloadNodeOutputs(ctx context.Context, node *Node) context.Context {
	outputs := node.OutputVariablesMap()
	if len(outputs) == 0 {
		return ctx
	}
	env := GetEnv(ctx)
	stepID := node.Step().ID
	if stepID == "" {
		stepID = node.Step().Name
	}
	env.Scope = env.Scope.WithStepOutputs(outputs, stepID, node.maskedVariables()...)
	return WithEnv(ctx, env)
}

// evalRepeatCondition evaluates the node's repeat condition. One that runs a
// command takes the outcome the condition override scripts for the node's
// latest execution, when it scripts one.
func (r *Runner) evalRepeatCondition(ctx context.Context, shell []string, node *Node, c *ir.Condition) error {
	var scripted *bool
	if r.conditions != nil {
		scripted = r.conditions.RepeatCondition(node.Step())
	}
	return evalScriptedCondition(ctx, shell, c, scripted)
}

// evalWhileCondition evaluates the repeat condition for a "while" loop.
// A not-met condition is a normal loop answer; any other error is an
// evaluation error for the caller to report.
func (r *Runner) evalWhileCondition(ctx context.Context, shell []string, node *Node, rp ir.RepeatPolicy, execErr error) (bool, error) {
	if rp.Condition != nil {
		err := r.evalRepeatCondition(ctx, shell, node, rp.Condition)
		if err != nil && !errors.Is(err, ErrConditionNotMet) {
			return false, err
		}
		return err == nil, nil // Repeat while condition is met
	}
	if len(rp.ExitCode) > 0 {
		return slices.Contains(rp.ExitCode, node.State().ExitCode), nil
	}
	// Unconditional while: repeat as long as the step succeeds
	return execErr == nil, nil
}

// evalUntilCondition evaluates the repeat condition for an "until" loop.
// A not-met condition is a normal loop answer; any other error is an
// evaluation error for the caller to report.
func (r *Runner) evalUntilCondition(ctx context.Context, shell []string, node *Node, rp ir.RepeatPolicy, execErr error) (bool, error) {
	if rp.Condition != nil {
		err := r.evalUntilCheck(ctx, shell, node, rp)
		if err != nil && !errors.Is(err, ErrConditionNotMet) {
			return false, err
		}
		return err != nil, nil // Repeat until condition is met
	}
	if len(rp.ExitCode) > 0 {
		return !slices.Contains(rp.ExitCode, node.State().ExitCode), nil
	}
	// Unconditional until: repeat until the step succeeds
	return execErr != nil, nil
}

// failRepeatLimit resolves the outcome of an "until" loop that reached its
// limit with on_limit: fail. A met condition leaves the step's last result
// untouched; a not-met condition, an evaluation error, or the attempt's own
// error all fail the step. An interrupted check is left to the abort or
// timeout that owns the outcome.
func (r *Runner) failRepeatLimit(ctx context.Context, node *Node, rp ir.RepeatPolicy, execErr error) {
	// An exhausted "while" condition is a normal stop, not a failure.
	if rp.RepeatMode != ir.RepeatModeUntil || rp.Condition == nil {
		return
	}
	ctx = r.reloadNodeOutputs(ctx, node)
	cmnvalue.RejectMaskedReads(ctx)
	shell := GetEnv(ctx).Shell(ctx)
	err := r.evalRepeatCondition(ctx, shell, node, rp.Condition)
	// Abort and timeout take precedence over the final condition result. A
	// graceful stop does not cancel ctx, so the runner flag is checked too.
	if r.isCanceled() || node.State().Status == ir.NodeAborted || ctx.Err() != nil {
		return
	}
	switch {
	case err == nil:
		return // condition met on the final attempt
	case errors.Is(err, ErrConditionNotMet):
		err = fmt.Errorf("repeat limit %d reached; condition not met", rp.Limit)
	}
	if readErr := stepMaskedRead(ctx, node, err); readErr != nil {
		err = readErr
	}
	if execErr != nil {
		err = fmt.Errorf("%w: %w", err, execErr)
	}
	// Use the same failure path as a regular step failure so that
	// continueOn.markSuccess still applies. An evaluation error is not a loop
	// answer and must be reported instead of being swallowed.
	r.finalizeFailedNode(ctx, node, err)
}

// setupRepeatEnv sets up the environment of the node's next repeat the same
// way as its first execution, so that every value derived from the repeat
// index follows it. ctx is the context the first execution started from.
func (r *Runner) setupRepeatEnv(ctx context.Context, plan *Plan, node *Node, session *build.Session) (context.Context, error) {
	ctx, err := r.setupVariables(ctx, plan, node)
	if err != nil {
		return ctx, err
	}
	ctx = withStepTraceContext(ctx)
	ctx = r.setupNodeExecutionEnv(ctx, node)
	if session == nil {
		return ctx, nil
	}
	return withBuildPaths(ctx, node, session.InputPaths(), nil, !session.HasPathOutput())
}

// prepareNodeForRepeat sets up a node for repetition
func (r *Runner) prepareNodeForRepeat(ctx context.Context, node *Node, progressCh chan ProgressUpdate, cont *continuousStep) {
	step := node.Step()
	// A continuous step repeats for years: each execution logs at debug level.
	logRepeat := logger.Info
	if cont != nil {
		logRepeat = logger.Debug
	}

	node.SetStatus(ir.NodeRunning) // reset status to running for the repeat
	r.mu.Lock()
	r.forgetNodeError(node)
	r.mu.Unlock()
	logRepeat(ctx, "Step will be repeated",
		slog.Duration("interval", step.RepeatPolicy.Interval),
	)
	interval := ir.CalculateBackoffInterval(
		step.RepeatPolicy.Interval,
		step.RepeatPolicy.Backoff,
		step.RepeatPolicy.MaxInterval,
		node.State().DoneCount,
	)
	// A failed or a recovered execution is written at once, not after the wait.
	if cont != nil && cont.writeDue && cont.reportDue() {
		r.report(ctx, progressCh, node)
	}
	if !r.waitForStep(ctx, node, interval) {
		node.SetStatus(ir.NodeAborted)
		return
	}
	node.SetRepeated(true) // mark as repeated
	logRepeat(ctx, "Repeating step")

	// A continuous step writes the status once a minute and at a change of
	// state, not after each execution.
	if cont.reportDue() {
		r.report(ctx, progressCh, node)
	}
}

// waitForStep waits before the next retry or repeat of node. A step named in
// KeepWaits waits even when the run skips waits.
func (r *Runner) waitForStep(ctx context.Context, node *Node, duration time.Duration) bool {
	if slices.Contains(r.keepWaits, node.Name()) {
		ctx = context.WithValue(ctx, skipWaitsKey{}, false)
	}
	return waitForExecution(ctx, duration)
}

// skipWaitsKey marks the context of a run that skips waits, so that a run a
// step starts in process, such as a foreach body, skips them too.
type skipWaitsKey struct{}

// lifecycleHandlerKey marks the context in which a lifecycle handler runs.
type lifecycleHandlerKey struct{}

// LifecycleHandler returns the type of the lifecycle handler that runs under
// ctx, or "" for a step. An override uses it to tell a handler apart from a
// step of the same name.
func LifecycleHandler(ctx context.Context) ir.HandlerType {
	kind, _ := ctx.Value(lifecycleHandlerKey{}).(ir.HandlerType)
	return kind
}

// waitForExecution waits for duration before the next execution, or not at
// all when the run skips waits. It reports false when ctx ends first.
func waitForExecution(ctx context.Context, duration time.Duration) bool {
	if skip, _ := ctx.Value(skipWaitsKey{}).(bool); skip {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

// NewPlanEnv returns an env whose step map holds every node of plan. Its
// working_dir does not resolve step references.
func NewPlanEnv(ctx context.Context, step ir.Step, plan *Plan) Env {
	env := NewEnv(ctx, step)
	nodes := plan.Nodes()
	maps.Copy(env.StepMap, planStepInfos(ctx, nodes))
	return withPromptProducerSteps(ctx, env, plan, nodes)
}

// NewPlanEnvWithError is NewPlanEnv with strict working_dir resolution. It
// backs lifecycle handlers, which have no step-output lookup scope (spec 009).
func NewPlanEnvWithError(ctx context.Context, step ir.Step, plan *Plan) (Env, error) {
	env, err := NewEnvWithError(ctx, step)
	if err != nil {
		return Env{}, err
	}
	nodes := plan.Nodes()
	maps.Copy(env.StepMap, planStepInfos(ctx, nodes))
	return withPromptProducerSteps(ctx, env, plan, nodes), nil
}

func NewPlanEnvForNode(ctx context.Context, node *Node, plan *Plan) Env {
	nodes := planPredecessorNodes(plan, node)
	env := newEnvWithSteps(ctx, node.Step(), planStepInfos(ctx, nodes))
	return withPromptProducerSteps(ctx, env, plan, nodes)
}

func NewPlanEnvForNodeWithError(ctx context.Context, node *Node, plan *Plan) (Env, error) {
	nodes := planPredecessorNodes(plan, node)
	env, err := newEnvWithStepsStrict(ctx, node.Step(), planStepInfos(ctx, nodes))
	if err != nil {
		return Env{}, err
	}
	return withPromptProducerSteps(ctx, env, plan, nodes), nil
}

// withPromptProducerSteps captures the declarations in the current execution
// plan, not nested bodies that belong to other foreach items. A foreach
// executor passes its enclosing scope into its item context.
func withPromptProducerSteps(ctx context.Context, env Env, plan *Plan, valueNodes []*Node) Env {
	if plan == nil || !usesHarnessPromptFiles(env.Step) {
		return env
	}
	producers := make(map[string]ir.Step)
	if env.ForeachItem != "" {
		if parent, ok := LookupEnv(ctx); ok {
			maps.Copy(producers, parent.promptProducerSteps)
		}
	}
	// Keep an inherited declaration whenever its value survives in StepMap.
	// An unrelated inner step can share an ID but cannot change the identity
	// of the enclosing producer that supplied the value.
	for _, node := range plan.Nodes() {
		step := node.Step()
		if step.ID == "" {
			continue
		}
		if _, inherited := producers[step.ID]; inherited {
			if _, available := env.StepMap[step.ID]; available {
				continue
			}
		}
		producers[step.ID] = step
	}
	// Overlay declarations in exactly the same order as planStepInfos:
	// only nodes that supplied actual values can replace inherited values.
	for _, node := range valueNodes {
		step := node.Step()
		if step.ID != "" {
			producers[step.ID] = step
		}
	}
	env.promptProducerSteps = producers
	return env
}

// usesHarnessPromptFiles reports whether step, or a foreach body at any depth
// below it, reads prompt files.
func usesHarnessPromptFiles(step ir.Step) bool {
	if len(step.HarnessPromptFiles) > 0 {
		return true
	}
	return step.Foreach != nil && slices.ContainsFunc(step.Foreach.Steps, usesHarnessPromptFiles)
}

// planStepInfos returns the inherited step references overlaid with the
// entries of nodes.
func planStepInfos(ctx context.Context, nodes []*Node) map[string]cmnvalue.StepInfo {
	steps := make(map[string]cmnvalue.StepInfo)
	if inherited, ok := LookupEnv(ctx); ok {
		maps.Copy(steps, inherited.StepMap)
	}
	for _, n := range nodes {
		if n.Step().ID != "" {
			steps[n.Step().ID] = n.StepInfo()
		}
	}
	return steps
}

func planPredecessorNodes(plan *Plan, node *Node) []*Node {
	if plan == nil || node == nil {
		return nil
	}

	// An agent plan has no edges: the agent picks the order, so every
	// action it has already run is upstream of the one starting now.
	if plan.IsAgent() {
		var nodes []*Node
		for _, candidate := range plan.Nodes() {
			if candidate.ID() == node.ID() || candidate.Name() == ir.AgentStepName {
				continue
			}
			if candidate.State().Status.IsDone() {
				nodes = append(nodes, candidate)
			}
		}
		return nodes
	}

	visited := make(map[int]struct{})
	queue := append([]int(nil), plan.Dependencies(node.ID())...)
	var nodes []*Node
	for len(queue) > 0 {
		predID := queue[0]
		queue = queue[1:]
		if _, ok := visited[predID]; ok {
			continue
		}
		visited[predID] = struct{}{}
		queue = append(queue, plan.Dependencies(predID)...)
		predNode := plan.GetNode(predID)
		if predNode != nil {
			nodes = append(nodes, predNode)
		}
	}
	return nodes
}
