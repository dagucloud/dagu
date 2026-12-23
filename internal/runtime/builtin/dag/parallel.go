// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

var errParallelCancelled = errors.New("parallel execution cancelled")

var _ executor.ParallelExecutor = (*parallelExecutor)(nil)
var _ executor.NodeStatusDeterminer = (*parallelExecutor)(nil)
var _ executor.StatusDetailsProvider = (*parallelExecutor)(nil)
var _ executor.OutputsValueProvider = (*parallelExecutor)(nil)
var _ executor.ConnectionCauseProvider = (*parallelExecutor)(nil)

type parallelExecutor struct {
	step          ir.Step
	lock          sync.Mutex
	workDir       string
	stdout        io.Writer
	stderr        io.Writer
	runParamsList []executor.RunParams
	maxConcurrent int

	// Runtime state
	results  map[string]*ir.RunStatus            // Maps DAG run ID to result
	noResult map[string]struct{}                 // DAG run IDs whose latest attempt returned no result
	errors   map[string]error                    // Latest execution error by DAG run ID
	children map[string]*executor.SubDAGExecutor // Active child executors keyed by attempt

	childRetries chan childRetryRequest
	runDone      chan struct{}

	runCancel  context.CancelFunc
	isCanceled atomic.Bool
	cancel     chan struct{}
	cancelOnce sync.Once

	// nodes is set for a step with nodes, which runs one child per node.
	nodes *nodeDispatch

	// workspace decides which child run causes the step takes.
	workspace causeWorkspace
}

type scheduledAttempt struct {
	runParams  executor.RunParams
	stepName   string
	readyAt    time.Time
	reuse      bool
	retryPath  dagrun.RetryPath
	childRetry *runtime.ChildStepRetry
}

type attemptResult struct {
	attempt       scheduledAttempt
	result        *ir.RunStatus
	err           error
	notDispatched bool
}

func newParallelExecutor(
	ctx context.Context, step ir.Step,
) (executor.Executor, error) {
	// The parallel executor doesn't use the params from the step directly
	// as they are passed through SetParamsList

	if step.SubDAG == nil {
		return nil, fmt.Errorf("sub DAG configuration is missing")
	}

	dir := runtime.GetEnv(ctx).WorkingDir
	if dir != "" && !fileutil.FileExists(dir) {
		return nil, ErrWorkingDirNotExist
	}

	maxConcurrent := ir.DefaultMaxConcurrent
	if step.Parallel != nil && step.Parallel.MaxConcurrent > 0 {
		maxConcurrent = step.Parallel.MaxConcurrent
	}

	return &parallelExecutor{
		step:          step,
		workDir:       dir,
		maxConcurrent: maxConcurrent,
		results:       make(map[string]*ir.RunStatus),
		childRetries:  make(chan childRetryRequest),
		runDone:       make(chan struct{}),
		children:      make(map[string]*executor.SubDAGExecutor),
		cancel:        make(chan struct{}),
		workspace:     runCauseWorkspace(ctx),
	}, nil
}

func (e *parallelExecutor) Run(ctx context.Context) error {
	defer e.recordNodeRuns(ctx)()
	if e.runDone != nil {
		defer close(e.runDone)
	}
	e.errors = make(map[string]error)
	if len(e.runParamsList) == 0 {
		return fmt.Errorf("no sub DAG runs to execute")
	}
	if e.cancelled() {
		return errParallelCancelled
	}
	if err := e.checkNodeChild(ctx); err != nil {
		return err
	}

	runCtx, runCancel := context.WithCancel(ctx)
	e.lock.Lock()
	e.runCancel = runCancel
	alreadyCanceled := e.isCanceled.Load()
	e.lock.Unlock()
	if alreadyCanceled {
		runCancel()
		return errParallelCancelled
	}
	defer func() {
		runCancel()
		e.lock.Lock()
		if e.runCancel != nil {
			e.runCancel = nil
		}
		e.lock.Unlock()
	}()

	childTag := tag.Step(e.step.Name)
	if e.step.SubDAG != nil {
		childTag = tag.SubDAG(e.step.SubDAG.Name)
	}
	logger.Info(ctx, "Starting parallel execution",
		slog.Int("total", len(e.runParamsList)),
		slog.Int("max-concurrent", e.maxConcurrent),
		childTag,
	)

	pending := make([]scheduledAttempt, 0, len(e.runParamsList))
	pendingSet := make(map[string]struct{}, len(e.runParamsList))
	busyRuns := make(busyChildren, len(e.runParamsList))
	path := runctx.GetContext(ctx).RetryPath
	hop, targeted := path.Current()
	targeted = targeted && hop.Step == e.step.Name
	targetFound := false
	for _, params := range e.runParamsList {
		attempt := scheduledAttempt{runParams: params, reuse: !targeted && e.reusesNode(params.RunID)}
		if targeted {
			if params.RunID == hop.RunID {
				attempt.runParams.ContinuesRun = path.ContinuesRuns() && !params.Retried
				switch path.NextLeaf() {
				case dagrun.RetryLeafResume:
					// A plain attempt continues the existing child run from
					// its checkpoint.
				case dagrun.RetryLeafReuse:
					attempt.reuse = true
				default:
					attempt.stepName = path.NextStep()
					attempt.retryPath = path.Advance()
				}
				targetFound = true
			} else {
				attempt.reuse = true
			}
		}
		pending = append(pending, attempt)
		pendingSet[pendingAttemptKey(attempt)] = struct{}{}
	}
	if targeted && !targetFound {
		return errTargetRunMissing(hop.RunID, e.step.Name)
	}

	resultCh := make(chan attemptResult, len(e.runParamsList))
	inFlight := 0
	waitingChildRetries := make(map[string]childRetryRequest)
	// Reserve only this run while admission reads the store and Stop marker.
	// The loop still owns the pending queue and can reclaim other slots.
	var decisions chan childRetryDecision
	authorizing := make(map[string]bool)
	accept := func(call childRetryRequest) {
		attempt, err := e.scheduleChildRetry(runCtx, call, pending, busyRuns)
		if err != nil {
			call.reply <- err
			return
		}
		if decisions == nil {
			decisions = make(chan childRetryDecision)
		}
		authorizing[attempt.runParams.RunID] = true
		go func() {
			ctx, cancel := context.WithCancel(call.ctx)
			defer cancel()
			stop := context.AfterFunc(runCtx, cancel)
			defer stop()
			err := call.delivery.Guard(ctx, false)
			select {
			case decisions <- childRetryDecision{call, attempt, err}:
			case <-runCtx.Done():
			}
		}()
	}

	for len(pending) > 0 || inFlight > 0 || len(authorizing) > 0 {
		if e.cancelled() {
			return errParallelCancelled
		}
		// A targeted retry starts no new node: it reuses the other nodes'
		// results and reruns the one it names, whatever the reused ones were.
		if !targeted && e.startsNoMoreNodes() {
			pending = e.dropUnstartedNodes(pending)
		}

		now := time.Now()

		for e.maxConcurrent == 0 || inFlight < e.maxConcurrent {
			if e.cancelled() {
				break
			}

			idx := nextRunnableAttemptIndex(pending, now, busyRuns)
			if idx < 0 {
				break
			}

			attempt := pending[idx]
			pending = append(pending[:idx], pending[idx+1:]...)
			delete(pendingSet, pendingAttemptKey(attempt))
			busyRuns[attempt.runParams.RunID] = attempt.childRetry
			inFlight++
			e.noteNodeStart(attempt.runParams.RunID)

			go func(a scheduledAttempt) {
				res := attemptResult{attempt: a}
				// The slot is provisional until the root authorizes dispatch.
				// Automatic retries belong to the new child attempt.
				if a.childRetry != nil && a.readyAt.IsZero() {
					res.err = a.childRetry.Guard(runCtx, true)
					res.notDispatched = res.err != nil
				}
				if !res.notDispatched {
					res.result, res.err = e.runAttempt(runCtx, &res)
				}
				select {
				case resultCh <- res:
				case <-runCtx.Done():
				}
			}(attempt)
		}

		if len(pending) == 0 && inFlight == 0 && len(authorizing) == 0 {
			break
		}

		var timer *time.Timer
		if e.maxConcurrent == 0 || inFlight < e.maxConcurrent {
			if delay, ok := nextPendingDelay(pending, busyRuns, time.Now()); ok {
				if delay == 0 {
					// Backoff elapsed since the last runnable scan.
					continue
				}
				timer = time.NewTimer(delay)
			}
		}
		var timerCh <-chan time.Time
		if timer != nil {
			timerCh = timer.C
		}

		select {
		case res := <-resultCh:
			inFlight--
			delete(busyRuns, res.attempt.runParams.RunID)
			if res.notDispatched {
				// Release the reservation without replacing the previous failure.
				logger.Warn(ctx, "Child retry not dispatched", tag.SubRunID(res.attempt.runParams.RunID), tag.Error(res.err))
				if call, waiting := waitingChildRetries[res.attempt.runParams.RunID]; waiting {
					delete(waitingChildRetries, res.attempt.runParams.RunID)
					call.reply <- res.err
				}
				break
			}

			e.lock.Lock()
			delete(e.errors, res.attempt.runParams.RunID)
			if res.result != nil {
				e.results[res.attempt.runParams.RunID] = res.result
				delete(e.noResult, res.attempt.runParams.RunID)
			} else {
				if res.attempt.childRetry != nil {
					delete(e.results, res.attempt.runParams.RunID)
				}
				if e.noResult == nil {
					e.noResult = make(map[string]struct{})
				}
				e.noResult[res.attempt.runParams.RunID] = struct{}{}
			}
			e.lock.Unlock()
			if res.err != nil && !e.cancelled() {
				logger.Error(ctx, "Sub DAG execution failed",
					tag.SubRunID(res.attempt.runParams.RunID),
					tag.Error(res.err),
				)
			}

			if e.cancelled() {
				e.noteNodeFinish(res.attempt.runParams.RunID, res.result, 0)
				continue
			}
			e.noteNodeResult(res)

			retries := 0
			if res.result != nil && len(res.result.PendingStepRetries) > 0 {
				scheduledAt := time.Now()
				for _, retry := range res.result.PendingStepRetries {
					next := scheduledAttempt{
						runParams:  res.attempt.runParams,
						stepName:   retry.StepName,
						readyAt:    scheduledAt.Add(retry.Interval),
						retryPath:  res.attempt.retryPath,
						childRetry: res.attempt.childRetry,
					}
					key := pendingAttemptKey(next)
					if _, exists := pendingSet[key]; exists {
						continue
					}
					pending = append(pending, next)
					pendingSet[key] = struct{}{}
					retries++
				}
			} else if res.err != nil && !isIncomplete(res.result) && !errors.Is(res.err, errParallelCancelled) && !errors.Is(res.err, context.Canceled) {
				if e.nodes != nil {
					e.errors[res.attempt.runParams.RunID] = fmt.Errorf("node %s failed: %w", res.attempt.runParams.Node, res.err)
				} else {
					e.errors[res.attempt.runParams.RunID] = fmt.Errorf("sub DAG %s failed: %w", res.attempt.runParams.RunID, res.err)
				}
			}
			e.noteNodeFinish(res.attempt.runParams.RunID, res.result, retries)
			if call, waiting := waitingChildRetries[res.attempt.runParams.RunID]; waiting {
				delete(waitingChildRetries, res.attempt.runParams.RunID)
				accept(call)
			}

		case decision := <-decisions:
			attempt := decision.attempt
			delete(authorizing, attempt.runParams.RunID)
			if decision.err == nil {
				if e.cancelled() || runCtx.Err() != nil {
					decision.err = errParallelCancelled
				} else {
					pending = append(pending, attempt)
					pendingSet[pendingAttemptKey(attempt)] = struct{}{}
				}
			}
			decision.call.reply <- decision.err

		case call := <-e.childRetries:
			req := &call.delivery
			if authorizing[req.SubRunID] {
				call.reply <- fmt.Errorf("child DAG-run %s already has a retry pending", req.SubRunID)
				break
			}
			active, busy := busyRuns[req.SubRunID]
			// Admission saw a terminal child. If it saw the same attempt
			// that triggered the running retry, reject it as still busy.
			// Otherwise wait for the worker's result and any automatic retry.
			if busy && (active == nil || active.FailureID != req.FailureID) {
				if previous, waiting := waitingChildRetries[req.SubRunID]; waiting && previous.ctx.Err() == nil {
					call.reply <- fmt.Errorf("child DAG-run %s already has a retry pending", req.SubRunID)
				} else {
					waitingChildRetries[req.SubRunID] = call
				}
			} else {
				accept(call)
			}

		case <-e.cancel:
			if timer != nil {
				timer.Stop()
			}
			return errParallelCancelled

		case <-runCtx.Done():
			if timer != nil {
				timer.Stop()
			}
			if e.cancelled() {
				return errParallelCancelled
			}
			return runCtx.Err()

		case <-timerCh:
		}

		if timer != nil {
			timer.Stop()
		}
	}

	// Always output aggregated results, even if some executions failed
	if err := e.outputResults(); err != nil {
		// Log the output error but don't fail the entire execution because of it
		logger.Error(ctx, "Failed to output results", tag.Error(err))
	}

	// Check if any executions failed
	if len(e.errors) > 0 {
		// Check if any error is due to context cancellation
		for _, err := range e.errors {
			if errors.Is(err, context.Canceled) {
				return fmt.Errorf("parallel execution cancelled")
			}
		}
		if e.nodes != nil {
			return e.unsettledFailure(fmt.Errorf("%d of %d node(s) failed; first: %v", len(e.errors), len(e.runParamsList), e.firstError()))
		}
		return e.unsettledFailure(fmt.Errorf("parallel execution failed with %d errors: %v", len(e.errors), e.firstError()))
	}

	// Check if any sub DAGs failed (even if they completed without execution errors)
	// Wait and incomplete status are not treated as failure - DetermineNodeStatus handles them
	e.lock.Lock()
	failedCount := 0
	for _, result := range e.results {
		if !result.Status.IsSuccess() && result.Status != ir.Waiting && !isIncomplete(result) {
			failedCount++
		}
	}
	e.lock.Unlock()

	if failedCount > 0 {
		if e.nodes != nil {
			return e.unsettledFailure(fmt.Errorf("%d of %d node(s) failed", failedCount, len(e.runParamsList)))
		}
		return e.unsettledFailure(fmt.Errorf("parallel execution failed: %d sub dag(s) failed", failedCount))
	}

	return nil
}

// unsettledFailure marks err as unsettled when a child run of the step has
// an unsettled failure.
func (e *parallelExecutor) unsettledFailure(err error) error {
	e.lock.Lock()
	defer e.lock.Unlock()
	return unsettledFailure(err, slices.Collect(maps.Values(e.results))...)
}

func (e *parallelExecutor) firstError() error {
	for _, params := range e.runParamsList {
		if err := e.errors[params.RunID]; err != nil {
			return err
		}
	}
	return nil
}

func (e *parallelExecutor) SetParamsList(paramsList []executor.RunParams) {
	e.lock.Lock()
	defer e.lock.Unlock()
	e.runParamsList = paramsList
}

// GetOutputsValue returns each successful child run's outputs as a JSON array
// in parallel item order, powering ${step.outputs} references on the parallel
// step. Entries merge the child's flat output variables with its declared
// outputs, and a child that published nothing contributes an empty object.
func (e *parallelExecutor) GetOutputsValue() any {
	e.lock.Lock()
	defer e.lock.Unlock()

	outputs := make([]map[string]any, 0, len(e.results))
	for _, params := range e.runParamsList {
		result, ok := e.results[params.RunID]
		if !ok || !result.Status.IsSuccess() {
			continue
		}
		merged := make(map[string]any, len(result.Outputs)+len(result.OutputValues))
		for k, v := range result.Outputs {
			merged[k] = v
		}
		maps.Copy(merged, result.OutputValues)
		outputs = append(outputs, merged)
	}
	if len(outputs) == 0 {
		return nil
	}
	return outputs
}

func (e *parallelExecutor) GetStatusDetails() []ir.NodeStatusDetail {
	e.lock.Lock()
	defer e.lock.Unlock()
	if e.nodes != nil {
		return e.nodeStatusDetails()
	}

	nameCounts := make(map[string]int, len(e.runParamsList))
	for _, params := range e.runParamsList {
		name := parallelRunName(params, e.results[params.RunID])
		if name != "" {
			nameCounts[name]++
		}
	}

	details := make([]ir.NodeStatusDetail, 0, len(e.runParamsList))
	for _, params := range e.runParamsList {
		result := e.results[params.RunID]
		status := ir.NodeFailed
		if e.cancelled() {
			status = ir.NodeAborted
		} else if result != nil {
			status = parallelNodeStatus(result.Status)
		}
		details = append(details, ir.NodeStatusDetail{
			Label:  parallelRunLabel(params, result, nameCounts[parallelRunName(params, result)] > 1),
			Status: status,
		})
	}
	return details
}

func parallelNodeStatus(status ir.Status) ir.NodeStatus {
	switch status {
	case ir.Succeeded:
		return ir.NodeSucceeded
	case ir.PartiallySucceeded:
		return ir.NodePartiallySucceeded
	case ir.Aborted:
		return ir.NodeAborted
	case ir.Failed:
		return ir.NodeFailed
	case ir.Waiting:
		return ir.NodeWaiting
	case ir.Rejected:
		return ir.NodeRejected
	case ir.Running:
		return ir.NodeRunning
	case ir.Queued, ir.NotStarted:
		return ir.NodeNotStarted
	default:
		return ir.NodeNotStarted
	}
}

func parallelRunName(params executor.RunParams, result *ir.RunStatus) string {
	name := params.DAGName
	if result != nil && result.Name != "" {
		name = result.Name
	}
	return name
}

func parallelRunLabel(params executor.RunParams, result *ir.RunStatus, duplicateName bool) string {
	name := parallelRunName(params, result)
	values := params.Params
	if result != nil && result.Params != "" {
		values = result.Params
	}
	if duplicateName && values != "" {
		return fmt.Sprintf("%s (%s)", name, values)
	}
	if name != "" {
		return name
	}
	if values != "" {
		return values
	}
	return params.RunID
}

func (e *parallelExecutor) SetStdout(out io.Writer) {
	e.lock.Lock()
	defer e.lock.Unlock()
	e.stdout = out
}

func (e *parallelExecutor) SetStderr(out io.Writer) {
	e.lock.Lock()
	defer e.lock.Unlock()
	e.stderr = out
}

// ConnectionCause implements executor.ConnectionCauseProvider. A child run
// whose latest attempt returned no result failed for another reason, so it
// leaves no cause, even when an earlier attempt's result had one.
func (e *parallelExecutor) ConnectionCause() []string {
	e.lock.Lock()
	defer e.lock.Unlock()
	if len(e.noResult) > 0 {
		return nil
	}
	var names []string
	for _, params := range e.runParamsList {
		result, ok := e.results[params.RunID]
		if !ok {
			return nil
		}
		if result.Status.IsSuccess() || result.Status == ir.Waiting {
			continue
		}
		cause := e.workspace.of(result)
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

// DetermineNodeStatus implements NodeStatusDeterminer.
func (e *parallelExecutor) DetermineNodeStatus() (ir.NodeStatus, error) {
	if e.cancelled() {
		return ir.NodeAborted, nil
	}

	if len(e.results) == 0 {
		if len(e.errors) > 0 {
			return ir.NodeFailed, fmt.Errorf(
				"all %d sub DAG execution(s) failed; first error: %v",
				len(e.runParamsList), e.firstError(),
			)
		}
		return ir.NodeFailed, fmt.Errorf("no results available for node status determination")
	}

	// Check if all sub DAGs succeeded or if any had partial success or waiting
	// For error cases, we return an error status with error message
	var (
		partialSuccess bool
		hasWaiting     bool
		hasIncomplete  bool
	)
	for _, result := range e.results {
		if isIncomplete(result) && len(e.errors) == 0 {
			hasIncomplete = true
			continue
		}
		switch result.Status {
		case ir.Succeeded:
			// continue checking other results
		case ir.PartiallySucceeded:
			partialSuccess = true
		case ir.Waiting:
			// Sub-DAG is waiting for human approval
			hasWaiting = true
		case ir.NotStarted, ir.Running, ir.Failed, ir.Aborted, ir.Queued, ir.Rejected:
			fallthrough
		default:
			return ir.NodeFailed, e.unsettledFailure(fmt.Errorf("sub DAG run %s is still in progress with status: %s", result.DAGRunID, result.Status))
		}
	}

	// If any sub-DAG is waiting, propagate the waiting status to the parent
	// This takes priority over partial success since we need human action
	if hasWaiting {
		return ir.NodeWaiting, nil
	}
	if hasIncomplete {
		return ir.NodeAborted, nil
	}

	// Check count of items equal to count of succeeded items
	if len(e.results) != len(e.runParamsList) {
		partialSuccess = true
	}

	if partialSuccess {
		return ir.NodePartiallySucceeded, nil
	}

	return ir.NodeSucceeded, nil
}

func (e *parallelExecutor) runAttempt(ctx context.Context, res *attemptResult) (*ir.RunStatus, error) {
	attempt := &res.attempt
	if e.cancelled() {
		return nil, errParallelCancelled
	}

	child, runParams, err := e.newChildExecutor(ctx, attempt.runParams)
	if err != nil {
		// No child was started. A nil result after Retry, however, may be a lost reply.
		res.notDispatched = attempt.childRetry != nil && attempt.readyAt.IsZero()
		if e.cancelled() || errors.Is(ctx.Err(), context.Canceled) {
			return nil, errParallelCancelled
		}
		return nil, err
	}
	attempt.runParams = runParams

	key := pendingAttemptKey(*attempt)
	cleanupCtx := context.WithoutCancel(ctx)
	e.lock.Lock()
	if e.isCanceled.Load() {
		e.lock.Unlock()
		if cleanErr := child.Cleanup(cleanupCtx); cleanErr != nil {
			logger.Error(cleanupCtx, "Failed to cleanup sub DAG executor", tag.Error(cleanErr))
		}
		return nil, errParallelCancelled
	}
	e.children[key] = child
	e.lock.Unlock()

	defer func() {
		e.lock.Lock()
		delete(e.children, key)
		e.lock.Unlock()
		if cleanErr := child.Cleanup(cleanupCtx); cleanErr != nil {
			logger.Error(cleanupCtx, "Failed to cleanup sub DAG executor", tag.Error(cleanErr))
		}
	}()

	if e.cancelled() {
		return nil, errParallelCancelled
	}

	if attempt.reuse {
		return child.Reuse(ctx, attempt.runParams, e.workDir)
	}
	if attempt.childRetry != nil {
		run := runctx.GetContext(ctx)
		run.IncludeDownstream = attempt.childRetry.IncludeDownstream
		run.BypassPreconditions = attempt.childRetry.BypassPreconditions
		run.TriggerActor = attempt.childRetry.Actor
		ctx = runctx.WithContext(ctx, run)
	}
	if attempt.stepName != "" {
		return child.Retry(ctx, attempt.runParams, attempt.stepName, e.workDir, attempt.retryPath)
	}
	return child.Execute(ctx, attempt.runParams, e.workDir)
}

func pendingAttemptKey(attempt scheduledAttempt) string {
	return attempt.runParams.RunID + ":" + attempt.stepName
}

func nextRunnableAttemptIndex(
	pending []scheduledAttempt,
	now time.Time,
	busyRuns busyChildren,
) int {
	bestIdx := -1
	for i, attempt := range pending {
		if _, busy := busyRuns[attempt.runParams.RunID]; busy {
			continue
		}
		if !attempt.readyAt.IsZero() && attempt.readyAt.After(now) {
			continue
		}
		if bestIdx == -1 || pending[bestIdx].readyAt.After(attempt.readyAt) {
			bestIdx = i
		}
	}
	return bestIdx
}

func nextPendingDelay(
	pending []scheduledAttempt,
	busyRuns busyChildren,
	now time.Time,
) (time.Duration, bool) {
	var (
		found bool
		min   time.Duration
	)
	for _, attempt := range pending {
		if _, busy := busyRuns[attempt.runParams.RunID]; busy {
			continue
		}
		delay := attempt.readyAt.Sub(now)
		if attempt.readyAt.IsZero() || delay <= 0 {
			return 0, true
		}
		if !found || delay < min {
			min = delay
			found = true
		}
	}
	if !found {
		return 0, false
	}
	return min, true
}

// outputResults aggregates and outputs all sub DAG results
func (e *parallelExecutor) outputResults() error {
	if e.nodes != nil {
		return e.outputNodeResults()
	}
	e.lock.Lock()
	defer e.lock.Unlock()

	// Create aggregated output
	output := struct {
		Summary struct {
			Total     int `json:"total"`
			Succeeded int `json:"succeeded"`
			Failed    int `json:"failed"`
		} `json:"summary"`
		Results []ir.RunStatus      `json:"results"`
		Outputs []map[string]string `json:"outputs"`
	}{}

	output.Summary.Total = len(e.runParamsList)
	output.Results = make([]ir.RunStatus, 0, len(e.results))
	output.Outputs = make([]map[string]string, 0, len(e.results))

	// Collect results in order of runParamsList for consistency
	for _, params := range e.runParamsList {
		if result, ok := e.results[params.RunID]; ok {
			// Create a copy of the result to potentially modify it
			resultCopy := *result

			output.Results = append(output.Results, resultCopy)

			if result.Status.IsSuccess() {
				output.Summary.Succeeded++

				// Add output to the outputs array
				// Only include outputs from successful executions
				if result.Outputs != nil {
					output.Outputs = append(output.Outputs, result.Outputs)
				}
			} else {
				output.Summary.Failed++
			}
		}
	}

	// Marshal to JSON
	jsonData, err := marshalOutput(output)
	if err != nil {
		return fmt.Errorf("failed to marshal outputs: %w", err)
	}

	// Add a newline at the end of the JSON output
	jsonData = append(jsonData, '\n')

	// Write to stdout
	if e.stdout != nil {
		if _, err := e.stdout.Write(jsonData); err != nil {
			return fmt.Errorf("failed to write outputs: %w", err)
		}
	}

	return nil
}

func (e *parallelExecutor) Kill(sig os.Signal) error {
	children := e.cancelExecution()

	var killErr error
	for _, child := range children {
		killErr = errors.Join(killErr, child.Kill(sig))
	}
	return killErr
}

func (e *parallelExecutor) cancelled() bool {
	return e.isCanceled.Load()
}

func (e *parallelExecutor) cancelExecution() []*executor.SubDAGExecutor {
	e.cancelOnce.Do(func() {
		e.isCanceled.Store(true)

		e.lock.Lock()
		runCancel := e.runCancel
		close(e.cancel)
		e.lock.Unlock()

		if runCancel != nil {
			runCancel()
		}
	})

	e.lock.Lock()
	defer e.lock.Unlock()

	children := make([]*executor.SubDAGExecutor, 0, len(e.children))
	for _, child := range e.children {
		children = append(children, child)
	}
	return children
}

func (e *parallelExecutor) newChildExecutor(
	ctx context.Context, runParams executor.RunParams,
) (*executor.SubDAGExecutor, executor.RunParams, error) {
	target := runParams.DAGName
	if target == "" && e.step.SubDAG != nil {
		target = e.step.SubDAG.Name
	}

	var child *executor.SubDAGExecutor
	var err error
	if e.nodes != nil {
		child, err = e.newNodeChildExecutor(ctx)
	} else {
		child, err = executor.NewSubDAGExecutor(ctx, target)
	}
	if err != nil {
		return nil, runParams, err
	}

	runParams, err = resolveChildRunParams(ctx, child.DAG, runParams)
	if err != nil {
		_ = child.Cleanup(context.WithoutCancel(ctx))
		return nil, runParams, err
	}
	if err := validateSubDAG(child.DAG, target, runParams.WorkerSelector); err != nil {
		_ = child.Cleanup(context.WithoutCancel(ctx))
		return nil, runParams, err
	}

	child.SetWorkerSelector(runParams.WorkerSelector)
	child.SetExternalStepRetry(true)
	return child, runParams, nil
}

func init() {
	caps := registry.ExecutorCapabilities{
		SubDAG:         true,
		WorkerSelector: true,
	}
	executor.RegisterExecutor(ir.ExecutorTypeParallel, newParallelExecutor, nil, caps)
}
