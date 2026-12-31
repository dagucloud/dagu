// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"sync"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

var _ executor.DAGExecutor = (*dagExecutor)(nil)
var _ executor.NodeStatusDeterminer = (*dagExecutor)(nil)
var _ executor.DeclaredOutputsProvider = (*dagExecutor)(nil)
var _ executor.ConnectionCauseProvider = (*dagExecutor)(nil)

type dagExecutor struct {
	child     *executor.SubDAGExecutor
	lock      sync.Mutex
	workDir   string
	stdout    io.Writer
	stderr    io.Writer
	runParams executor.RunParams
	step      ir.Step
	result    *ir.RunStatus
	outputs   map[string]any
	cancel    context.CancelFunc
}

// declaredChildOutputs returns the outputs a child run published explicitly,
// through `outputs.write`, `stdout.outputs`, or the root `outputs` of its DAG. It
// returns nil when the child published nothing that way, so a step whose child
// only sets flat `output:` variables keeps reporting through the child run itself.
func declaredChildOutputs(result *ir.RunStatus) map[string]any {
	if result == nil || len(result.OutputValues) == 0 {
		return nil
	}
	outputs := make(map[string]any, len(result.OutputValues))
	maps.Copy(outputs, result.OutputValues)
	return outputs
}

func (e *dagExecutor) setOutputs(outputs map[string]any) {
	e.lock.Lock()
	defer e.lock.Unlock()
	e.outputs = outputs
}

// PublishesDeclaredOutputs exposes the child run's published outputs to strict
// step output references. The names come from the child DAG, so they are known
// only after the run.
func (e *dagExecutor) PublishesDeclaredOutputs() bool {
	return true
}

// GetOutputs implements executor.OutputsProvider.
func (e *dagExecutor) GetOutputs() map[string]any {
	e.lock.Lock()
	defer e.lock.Unlock()
	if len(e.outputs) == 0 {
		return nil
	}
	outputs := make(map[string]any, len(e.outputs))
	maps.Copy(outputs, e.outputs)
	return outputs
}

// Errors for DAG executor
var (
	ErrWorkingDirNotExist      = fmt.Errorf("working directory does not exist")
	ErrApprovalStepsWithWorker = fmt.Errorf("sub-DAG with approval steps cannot be dispatched to workers")
	ErrHumanTaskStepsInSubDAG  = fmt.Errorf("human task steps are not allowed in sub-DAGs")
)

// errTargetRunMissing reports that a retry targets a child DAG run the step
// does not produce.
func errTargetRunMissing(runID, stepName string) error {
	return fmt.Errorf("target child DAG run %s is not present in step %s", runID, stepName)
}

// retriedChild returns the call on path that an attempt of the step stepName makes
// again, if any. When a person retried a step of its child run while the root run
// was running, only the first attempt is about that. One that a retry_policy
// starts runs every failed child run again, like any other.
func retriedChild(path dagrun.RetryPath, stepName string, params executor.RunParams) (dagrun.RetryHop, bool) {
	hop, ok := path.Current()
	return hop, ok && hop.Step == stepName && (!path.Live || !params.Retried)
}

func validateSubDAG(childDAG *ir.DAG, name string, workerSelector map[string]string) error {
	if len(workerSelector) > 0 && childDAG.HasApprovalSteps() {
		return fmt.Errorf("%w: %s", ErrApprovalStepsWithWorker, name)
	}
	if childDAG.HasHumanTaskSteps() {
		return fmt.Errorf("%w: %s", ErrHumanTaskStepsInSubDAG, name)
	}
	return nil
}

func newDAGExecutor(ctx context.Context, step ir.Step) (executor.Executor, error) {
	if step.SubDAG == nil {
		return nil, fmt.Errorf("sub DAG configuration is missing")
	}

	child, err := executor.NewSubDAGExecutor(ctx, step.SubDAG.Name)
	if err != nil {
		return nil, err
	}

	if err := validateSubDAG(child.DAG, step.SubDAG.Name, nil); err != nil {
		_ = child.Cleanup(context.WithoutCancel(ctx))
		return nil, err
	}

	dir := runtime.GetEnv(ctx).WorkingDir
	if dir != "" && !fileutil.FileExists(dir) {
		_ = child.Cleanup(context.WithoutCancel(ctx))
		return nil, ErrWorkingDirNotExist
	}

	return &dagExecutor{
		child:   child,
		workDir: dir,
		step:    step,
	}, nil
}

func (e *dagExecutor) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	e.cancel = cancel
	defer cancel()

	// Ensure cleanup happens even if there's an error
	defer func() {
		if err := e.child.Cleanup(ctx); err != nil {
			logger.Error(ctx, "Failed to cleanup sub DAG executor", tag.Error(err))
		}
	}()

	runParams, err := e.child.ResolvePlacement(ctx, e.runParams)
	if err != nil {
		return err
	}
	if err := validateSubDAG(e.child.DAG, e.child.DAG.Name, runParams.WorkerSelector); err != nil {
		return err
	}
	e.runParams = runParams
	e.child.SetWorkerSelector(runParams.WorkerSelector)

	var result *ir.RunStatus
	var execErr error
	path := runctx.GetContext(ctx).RetryPath
	if hop, ok := retriedChild(path, e.step.Name, e.runParams); ok {
		if hop.RunID != e.runParams.RunID {
			return errTargetRunMissing(hop.RunID, e.step.Name)
		}
		e.runParams.ContinuesRun = path.ContinuesRuns() && !e.runParams.Retried
		switch path.NextLeaf() {
		case dagrun.RetryLeafResume:
			// Executing an existing child run continues it from its checkpoint.
			result, execErr = e.child.Execute(ctx, e.runParams, e.workDir)
		case dagrun.RetryLeafReuse:
			result, execErr = e.child.Reuse(ctx, e.runParams, e.workDir)
		default:
			result, execErr = e.child.Retry(ctx, e.runParams, path.NextStep(), e.workDir, path.Advance())
		}
	} else {
		result, execErr = e.child.Execute(ctx, e.runParams, e.workDir)
	}
	if result != nil {
		e.lock.Lock()
		e.result = result
		e.lock.Unlock()
	}

	e.setOutputs(declaredChildOutputs(result))

	jsonData, err := marshalOutput(result)
	if err != nil {
		return fmt.Errorf("failed to marshal outputs: %w", execErr)
	}

	// Add a newline at the end of the JSON output
	jsonData = append(jsonData, '\n')

	if e.stdout != nil {
		if _, err := e.stdout.Write(jsonData); err != nil {
			return fmt.Errorf("failed to write outputs: %w", err)
		}
	}

	// A child run that returned no result once the step's context ended may
	// still run, so another attempt could run it twice.
	if execErr != nil && result == nil && ctx.Err() != nil {
		return executor.Unsettled(execErr)
	}
	return unsettledFailure(execErr, result)
}

// unsettledFailure marks err as unsettled when one of the child runs has an
// unsettled failure, or was rejected by a person: running the step again would run
// that child again.
func unsettledFailure(err error, results ...*ir.RunStatus) error {
	if err == nil || executor.IsUnsettled(err) {
		return err
	}
	for _, result := range results {
		if result != nil && (result.Unsettled || result.Status == ir.Rejected) {
			return executor.Unsettled(err)
		}
	}
	return err
}

// isIncomplete reports whether a retry left steps of the child run aborted,
// although nothing failed or stopped it. The step is then aborted too: as a
// failure, it would start an automatic retry of the step or of the root.
func isIncomplete(result *ir.RunStatus) bool {
	return result != nil && result.Incomplete
}

// ConnectionCause implements executor.ConnectionCauseProvider.
func (e *dagExecutor) ConnectionCause() []string {
	e.lock.Lock()
	defer e.lock.Unlock()
	if e.result == nil {
		return nil
	}
	return e.result.ConnectionCause
}

// DetermineNodeStatus implements NodeStatusDeterminer.
func (e *dagExecutor) DetermineNodeStatus() (ir.NodeStatus, error) {
	if e.result == nil {
		return ir.NodeFailed, fmt.Errorf("sub DAG %q execution produced no result", e.child.DAG.Name)
	}

	// Check if the status is partial success or success
	// For error cases, we return an error with the status
	if isIncomplete(e.result) {
		return ir.NodeAborted, nil
	}
	switch e.result.Status {
	case ir.Succeeded:
		return ir.NodeSucceeded, nil
	case ir.PartiallySucceeded:
		return ir.NodePartiallySucceeded, nil
	case ir.Waiting:
		// Sub-DAG is waiting for human approval
		// Propagate the waiting status to the parent
		return ir.NodeWaiting, nil
	case ir.Aborted:
		if e.result.PreconditionNotMet {
			return ir.NodeSkipped, nil
		}
		return ir.NodeFailed, unsettledFailure(fmt.Errorf("sub DAG run %s failed with status: %s", e.result.DAGRunID, e.result.Status), e.result)
	case ir.NotStarted, ir.Running, ir.Failed, ir.Queued, ir.Rejected:
		return ir.NodeFailed, unsettledFailure(fmt.Errorf("sub DAG run %s failed with status: %s", e.result.DAGRunID, e.result.Status), e.result)
	default:
		// This should never happen, but satisfies the exhaustive check
		return ir.NodeFailed, unsettledFailure(fmt.Errorf("sub DAG run %s failed with unknown status: %s", e.result.DAGRunID, e.result.Status), e.result)
	}
}

func (e *dagExecutor) SetParams(params executor.RunParams) {
	e.lock.Lock()
	defer e.lock.Unlock()
	e.runParams = params
}

func (e *dagExecutor) SetStdout(out io.Writer) {
	e.lock.Lock()
	defer e.lock.Unlock()
	e.stdout = out
}

func (e *dagExecutor) SetStderr(out io.Writer) {
	e.lock.Lock()
	defer e.lock.Unlock()
	e.stderr = out
}

func (e *dagExecutor) Kill(sig os.Signal) error {
	// Kill all child processes (both local and distributed)
	var err error
	if e.child != nil {
		err = e.child.Kill(sig)
	}
	if e.cancel != nil {
		e.cancel()
	}
	return err
}

func init() {
	caps := registry.ExecutorCapabilities{
		SubDAG:                 true,
		WorkerSelector:         true,
		ActionPublishesOutputs: func(ir.Step) bool { return true },
	}
	executor.RegisterExecutor(ir.ExecutorTypeSubworkflow, newDAGExecutor, nil, caps)
	executor.RegisterExecutor(ir.ExecutorTypeDAG, newDAGExecutor, nil, caps)
}
