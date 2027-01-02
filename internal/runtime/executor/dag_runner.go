// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime/modelusage"
	"github.com/dagucloud/dagu/v3/internal/runtime/workspacebundle"
)

var (
	errSubDAGCancelled     = errors.New("sub DAG execution cancelled")
	errDAGRunIDNotSet      = errors.New("DAG run ID is not set")
	errRootDAGRunNotSet    = errors.New("root DAG run ID is not set")
	errNoSubWorkflowRunner = errors.New("no sub-workflow runner accepted request")
)

// SubDAGExecutor is a helper for executing sub DAGs.
// It handles both regular DAGs and local DAGs (defined in the same file).
type SubDAGExecutor struct {
	// DAG is the sub DAG to execute.
	// For local DAGs, this DAG's Location will be set to a temporary file.
	DAG *ir.DAG

	// tempFile holds the temporary file path for local DAGs.
	// This will be cleaned up after execution.
	tempFile string

	// subWorkflowRunner runs child workflows through an injected adapter.
	subWorkflowRunner SubWorkflowRunner

	// workerSelector overrides the child DAG's selector for this invocation.
	workerSelector map[string]string

	// workspaceSeed carries immutable files for child DAG execution.
	workspaceSeed *WorkspaceSeed

	mu         sync.Mutex
	activeRuns map[string]context.CancelFunc // runID -> cancel active runner wait
	dagCtx     runctx.Context

	// killed should be closed when Kill is called
	killed     chan struct{}
	cancelOnce sync.Once

	// externalStepRetry shifts step retry waiting out of the child process and
	// back to the parent executor.
	externalStepRetry bool

	// nodeStep names the parent's command step the child runs alone.
	nodeStep string

	// callName is the name that the DAG was looked up by, or empty.
	callName string
}

// WorkspaceSeed contains workspace contents shared across a DAG-run hierarchy.
// The seed and its archive must not be mutated after being passed to an executor.
type WorkspaceSeed struct {
	Descriptor workspacebundle.Descriptor
	Archive    []byte
}

// NewSubDAGExecutor creates a SubDAGExecutor for childName.
func NewSubDAGExecutor(ctx context.Context, childName string) (*SubDAGExecutor, error) {
	rCtx := runctx.GetContext(ctx)

	// First, check if it's a local DAG in the parent
	if dag, ok := rCtx.DAG.LocalDAG(childName); ok {
		// Collect extra docs from other local DAGs
		var extraDocs [][]byte
		for _, otherDAG := range rCtx.DAG.LocalDAGs {
			if otherDAG.Name != childName {
				extraDocs = append(extraDocs, otherDAG.YamlData)
			}
		}

		// Create a temporary file for the local DAG
		tempFile, err := fileutil.CreateTempDAGFile("local-dags", childName, dag.YamlData, extraDocs...)
		if err != nil {
			return nil, fmt.Errorf("failed to create temp file for local DAG: %w", err)
		}
		dag.Location = tempFile

		executor := newSubDAGExecutor(ctx, rCtx, dag, tempFile)
		executor.callName = childName
		if seed, ok := workspaceSeedFromContext(ctx); ok {
			executor.SetWorkspaceSeed(seed)
		}
		return executor, nil
	}

	// Load the named DAG when no inline definition matched.
	if rCtx.DAGLoader == nil {
		return nil, fmt.Errorf("cannot resolve sub-DAG %q: no local DAG store available (hint: parent DAG was dispatched to a worker without local DAG cache — consider setting worker_selector: local on the parent DAG): %w", childName, persis.ErrDAGNotFound)
	}
	dag, err := rCtx.DAGLoader.GetDAG(ctx, childName)
	if err != nil {
		return nil, fmt.Errorf("failed to find DAG %q: %w", childName, err)
	}
	if dag == nil {
		return nil, fmt.Errorf("sub-DAG %q resolved to nil (hint: parent DAG may have been dispatched to a worker without local DAG cache — consider setting worker_selector: local on the parent DAG): %w", childName, persis.ErrDAGNotFound)
	}

	executor := newSubDAGExecutor(ctx, rCtx, dag, "")
	executor.callName = childName
	return executor, nil
}

// NewSubDAGExecutorForDAG creates a SubDAGExecutor for an already-loaded DAG.
func NewSubDAGExecutorForDAG(ctx context.Context, dag *ir.DAG) (*SubDAGExecutor, error) {
	if dag == nil {
		return nil, fmt.Errorf("sub DAG is required")
	}
	rCtx := runctx.GetContext(ctx)
	return newSubDAGExecutor(ctx, rCtx, dag, ""), nil
}

// NewNodeStepExecutor creates a SubDAGExecutor whose child runs the current
// DAG's command step stepName alone, bound to one node (RFC 013).
func NewNodeStepExecutor(ctx context.Context, stepName string) (*SubDAGExecutor, error) {
	rCtx := runctx.GetContext(ctx)
	if rCtx.DAG == nil {
		return nil, fmt.Errorf("step %q runs on nodes, but its DAG is not set", stepName)
	}
	dag, err := rCtx.DAG.NodeStepChild(stepName)
	if err != nil {
		return nil, err
	}
	executor := newSubDAGExecutor(ctx, rCtx, dag, "")
	executor.nodeStep = stepName
	return executor, nil
}

func newSubDAGExecutor(ctx context.Context, rCtx runctx.Context, dag *ir.DAG, tempFile string) *SubDAGExecutor {
	subWorkflowRunner, _ := SubWorkflowRunnerFromContext(ctx)
	return &SubDAGExecutor{
		DAG:               dag,
		tempFile:          tempFile,
		subWorkflowRunner: subWorkflowRunner,
		activeRuns:        make(map[string]context.CancelFunc),
		dagCtx:            rCtx,
		killed:            make(chan struct{}),
	}
}

func (e *SubDAGExecutor) call() ir.DAGCall {
	if e.nodeStep != "" {
		return ir.DAGCall{NodeStep: e.nodeStep}
	}
	return ir.NewDAGCall(e.callName, e.DAG)
}

func (e *SubDAGExecutor) SetExternalStepRetry(enabled bool) {
	e.externalStepRetry = enabled
}

// checkNewRun returns an error wrapping ir.ErrDAGDisabled when runParams
// starts a new child run of a disabled sub DAG.
func (e *SubDAGExecutor) checkNewRun(runParams RunParams) error {
	if runParams.ContinuesRun {
		return nil
	}
	return e.DAG.DisabledError()
}

// SetWorkerSelector sets a per-invocation worker selector for the sub DAG.
func (e *SubDAGExecutor) SetWorkerSelector(selector map[string]string) {
	e.workerSelector = cloneWorkerSelector(selector)
}

func (e *SubDAGExecutor) SetWorkspaceSeed(seed WorkspaceSeed) {
	e.workspaceSeed = &seed
}

func (e *SubDAGExecutor) effectiveWorkerSelector() map[string]string {
	if len(e.workerSelector) > 0 {
		return e.workerSelector
	}
	return e.DAG.WorkerSelector
}

func (e *SubDAGExecutor) shouldRunWithSubWorkflowRunner(ctx context.Context, req SubWorkflowRequest) bool {
	if e.subWorkflowRunner == nil {
		return false
	}
	return e.subWorkflowRunner.ShouldRun(ctx, req)
}

func cloneWorkerSelector(selector map[string]string) map[string]string {
	if len(selector) == 0 {
		return nil
	}
	clone := make(map[string]string, len(selector))
	maps.Copy(clone, selector)
	return clone
}

// Cleanup removes any temporary files created for local DAGs.
// This should be called after the sub DAG execution is complete.
func (e *SubDAGExecutor) Cleanup(ctx context.Context) error {
	if e.tempFile == "" {
		return nil
	}

	ctx = logger.WithValues(ctx, tag.File(e.tempFile))
	logger.Info(ctx, "Cleaning up temporary DAG file")

	if err := fileutil.Remove(e.tempFile); err != nil && !os.IsNotExist(err) {
		logger.Error(ctx, "Failed to remove temporary DAG file", tag.File(e.tempFile), tag.Error(err))
		return fmt.Errorf("failed to remove temp file: %w", err)
	}

	return nil
}

// Execute executes the sub DAG and returns the result.
// This is useful for parallel execution where results need to be collected.
// A sub DAG that sets disabled: true is refused, so the step that calls it
// fails, unless runParams.ContinuesRun says that the child run is in progress.
func (e *SubDAGExecutor) Execute(ctx context.Context, runParams RunParams, workDir string) (*ir.RunStatus, error) {
	if err := e.checkNewRun(runParams); err != nil {
		return nil, err
	}
	ctx = logger.WithValues(ctx, tag.SubDAG(e.DAG.Name), tag.SubRunID(runParams.RunID))

	req := e.subWorkflowRequest(ctx, runParams, workDir)
	if err := validateSubWorkflowRequest(req); err != nil {
		return nil, err
	}
	if !e.shouldRunWithSubWorkflowRunner(ctx, req) {
		return nil, errNoSubWorkflowRunner
	}

	logger.Info(ctx, "Executing sub DAG via injected sub-workflow runner")

	runCtx, cancel := context.WithCancel(ctx)
	e.trackRun(runParams.RunID, cancel)
	defer e.clearRun(runParams.RunID)

	if err := e.cancellationErr(ctx); err != nil {
		return nil, err
	}
	return reportSubRunUsage(ctx)(unsettledWithoutResult(runCtx)(e.subWorkflowRunner.Run(runCtx, req)))
}

// Reuse returns the persisted result of a child run without executing it.
func (e *SubDAGExecutor) Reuse(ctx context.Context, runParams RunParams, workDir string) (*ir.RunStatus, error) {
	ctx = logger.WithValues(ctx, tag.SubDAG(e.DAG.Name), tag.SubRunID(runParams.RunID))

	req := e.subWorkflowRequest(ctx, runParams, workDir)
	req.Reuse = true
	if err := validateSubWorkflowRequest(req); err != nil {
		return nil, err
	}
	if !e.shouldRunWithSubWorkflowRunner(ctx, req) {
		return nil, errNoSubWorkflowRunner
	}

	runCtx, cancel := context.WithCancel(ctx)
	e.trackRun(runParams.RunID, cancel)
	defer e.clearRun(runParams.RunID)

	if err := e.cancellationErr(ctx); err != nil {
		return nil, err
	}
	return reportSubRunUsage(ctx)(unsettledWithoutResult(runCtx)(e.subWorkflowRunner.Run(runCtx, req)))
}

// Retry executes a parent-managed step retry for a previously started sub DAG.
// A sub DAG that sets disabled: true is refused, as Execute refuses it.
func (e *SubDAGExecutor) Retry(ctx context.Context, runParams RunParams, stepName, workDir string, path dagrun.RetryPath) (*ir.RunStatus, error) {
	if err := e.checkNewRun(runParams); err != nil {
		return nil, err
	}
	ctx = logger.WithValues(ctx, tag.SubDAG(e.DAG.Name), tag.SubRunID(runParams.RunID))

	req := e.subWorkflowRequest(ctx, runParams, workDir)
	req.RetryPath = path
	if path.Live && len(path.Hops) == 0 {
		req.TriggerActor = path.Actor
	}
	if err := validateSubWorkflowRequest(req); err != nil {
		return nil, err
	}
	if !e.shouldRunWithSubWorkflowRunner(ctx, req) {
		return nil, errNoSubWorkflowRunner
	}

	logger.Info(ctx, "Retrying sub DAG via injected sub-workflow runner", tag.Step(stepName))

	runCtx, cancel := context.WithCancel(ctx)
	e.trackRun(runParams.RunID, cancel)
	defer e.clearRun(runParams.RunID)

	if err := e.cancellationErr(ctx); err != nil {
		return nil, err
	}
	// Only an explicit child retry path carries the parent's bypass scope.
	// Automatic retries of a newly started child have no retry path. On the way to a
	// child run that goes on, only the first attempt of a call carries it.
	bypassPreconditions := runctx.GetContext(ctx).BypassPreconditions &&
		(path.Step != "" || path.ContinuesRuns() && !runParams.Retried)
	return reportSubRunUsage(ctx)(unsettledWithoutResult(runCtx)(e.subWorkflowRunner.Retry(runCtx, SubWorkflowRetryRequest{
		SubWorkflowRequest:  req,
		StepName:            stepName,
		IncludeDownstream:   runctx.GetContext(ctx).IncludeDownstream,
		BypassPreconditions: bypassPreconditions,
	})))
}

// reportSubRunUsage passes a child run's result through, after keeping what
// the child used on models as the step's. The child's entry replaces the one
// before, since a retried or reused child's total already covers its earlier
// attempts.
func reportSubRunUsage(ctx context.Context) func(*ir.RunStatus, error) (*ir.RunStatus, error) {
	return func(result *ir.RunStatus, err error) (*ir.RunStatus, error) {
		if result != nil {
			meter := modelusage.FromContext(ctx)
			meter.SetReported(modelusage.SubRunSource(result.DAGRunID), result.ModelUsage)
			meter.MarkNotReported(result.UsageNotReported)
		}
		return result, err
	}
}

// unsettledWithoutResult marks a child run's failure as unsettled when the
// runner gave no result once ctx, the context of the run, ended: the child may
// still run, so another attempt could run it twice.
func unsettledWithoutResult(ctx context.Context) func(*ir.RunStatus, error) (*ir.RunStatus, error) {
	return func(result *ir.RunStatus, err error) (*ir.RunStatus, error) {
		if err != nil && result == nil && ctx.Err() != nil {
			err = Unsettled(err)
		}
		return result, err
	}
}

func validateSubWorkflowRequest(req SubWorkflowRequest) error {
	if req.RunID == "" {
		return errDAGRunIDNotSet
	}
	if req.RootDAGRun.Zero() {
		return errRootDAGRunNotSet
	}
	if len(req.TargetNodes) > 0 && len(req.WorkerSelector) > 0 {
		return fmt.Errorf("DAG %q: %w", req.DAG.Name, ir.ErrNodeListOnWorkers)
	}
	return nil
}

func (e *SubDAGExecutor) subWorkflowRequest(ctx context.Context, runParams RunParams, workDir string) SubWorkflowRequest {
	rCtx := runctx.GetContext(ctx)
	var parent ir.DAGRunRef
	if rCtx.DAG != nil {
		parent = rCtx.DAGRunRef()
	}
	req := SubWorkflowRequest{
		DAG:               e.DAG,
		ParentDAG:         rCtx.DAG,
		RootDAGRun:        rCtx.RootDAGRun,
		ParentDAGRun:      parent,
		RunID:             runParams.RunID,
		Params:            runParams.Params,
		ParallelItem:      runParams.ParallelItem,
		ProfileName:       rCtx.ProfileName,
		TriggerActor:      rCtx.TriggerActor,
		WorkDir:           workDir,
		WorkerSelector:    cloneWorkerSelector(e.effectiveWorkerSelector()),
		ExternalStepRetry: e.externalStepRetry,
		PassedEnv:         runParams.PassedEnv,
		ParentSecrets:     runSecretValues(rCtx),
		ScheduleTime:      rCtx.ScheduleTime,
		ScheduleWindow:    rCtx.ScheduleWindow,
		Node:              runParams.Node,
		TargetWorkerID:    runParams.TargetWorkerID,
		NodeStep:          e.nodeStep,
		CallPath:          rCtx.CallPath.Extend(parent.ID, e.call()),
		TargetNodes:       rCtx.TargetNodes,
		ConfirmRecord:     runParams.ConfirmRecord,
	}
	if e.workspaceSeed != nil {
		req.Workspace = &SubWorkflowWorkspace{
			Descriptor: e.workspaceSeed.Descriptor,
			Archive:    e.workspaceSeed.Archive,
		}
	}
	return req
}

// runSecretValues returns the value of each secret of the run of rCtx, the
// values that it only masks included, sorted and once each.
func runSecretValues(rCtx runctx.Context) []string {
	if rCtx.EnvScope == nil {
		return nil
	}
	var values []string
	for _, value := range rCtx.EnvScope.AllSecrets() {
		if value != "" {
			values = append(values, value)
		}
	}
	slices.Sort(values)
	return slices.Compact(values)
}

func (e *SubDAGExecutor) trackRun(runID string, cancel context.CancelFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.activeRuns == nil {
		e.activeRuns = make(map[string]context.CancelFunc)
	}
	e.activeRuns[runID] = cancel
}

func (e *SubDAGExecutor) clearRun(runID string) {
	e.mu.Lock()
	cancel := e.activeRuns[runID]
	delete(e.activeRuns, runID)
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
}

func (e *SubDAGExecutor) cancellationErr(ctx context.Context) error {
	select {
	case <-e.killed:
		return errSubDAGCancelled
	default:
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(errSubDAGCancelled, err)
	}
	return nil
}

// Kill cancels all running sub DAG executions.
func (e *SubDAGExecutor) Kill(sig os.Signal) error {
	return e.Stop(cmdutil.TerminationFromSignal(sig))
}

// Stop cancels all running sub DAG executions according to the requested lifecycle intent.
func (e *SubDAGExecutor) Stop(intent cmdutil.TerminationIntent) error {
	e.cancelOnce.Do(func() {
		close(e.killed)
	})

	type activeRun struct {
		runID  string
		cancel context.CancelFunc
	}

	e.mu.Lock()
	activeRuns := make([]activeRun, 0, len(e.activeRuns))
	for runID, cancel := range e.activeRuns {
		activeRuns = append(activeRuns, activeRun{
			runID:  runID,
			cancel: cancel,
		})
	}
	e.mu.Unlock()

	var errs []error
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	for _, run := range activeRuns {
		if e.subWorkflowRunner != nil {
			if err := e.subWorkflowRunner.Cancel(ctx, SubWorkflowCancelRequest{
				DAG:        e.DAG,
				RootDAGRun: e.dagCtx.RootDAGRun,
				RunID:      run.runID,
				Intent:     subWorkflowCancelIntent(intent),
			}); err != nil {
				errs = append(errs, err)
				logger.Warn(ctx, "Failed to request sub DAG cancellation",
					tag.SubRunID(run.runID),
					tag.SubDAG(e.DAG.Name),
					tag.Error(err),
				)
			} else {
				logger.Info(ctx, "Requested sub DAG cancellation",
					tag.SubRunID(run.runID),
					tag.SubDAG(e.DAG.Name),
				)
			}
		} else if e.dagCtx.RunStateStore != nil {
			attempt, err := e.dagCtx.RunStateStore.OpenChildAttempt(ctx, e.dagCtx.RootDAGRun, run.runID)
			if err == nil {
				err = attempt.RequestCancel(ctx)
			}
			if err != nil {
				if !errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
					errs = append(errs, err)
					logger.Warn(ctx, "Failed to request child DAG cancellation",
						tag.SubRunID(run.runID),
						tag.SubDAG(e.DAG.Name),
						tag.Error(err),
					)
				}
			} else {
				logger.Info(ctx, "Requested sub DAG cancellation",
					tag.SubRunID(run.runID),
					tag.SubDAG(e.DAG.Name),
				)
			}
		}
		if run.cancel != nil {
			run.cancel()
		}
	}

	return errors.Join(errs...)
}

func subWorkflowCancelIntent(intent cmdutil.TerminationIntent) SubWorkflowCancelIntent {
	if intent.Mode == "" {
		intent = cmdutil.TerminationFromSignal(intent.Signal)
	}
	mode := SubWorkflowCancelModeGraceful
	if intent.IsForce() {
		mode = SubWorkflowCancelModeForce
	}
	return SubWorkflowCancelIntent{
		Mode:   mode,
		Signal: intent.Signal,
	}
}
