// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/opencodehost"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	runtimeenvtransport "github.com/dagucloud/dagu/v2/internal/runtimeenv/transport"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// DAGExecutor handles both local and distributed DAG execution.
// It encapsulates the logic for deciding between local and distributed execution
// and dispatching DAGs accordingly.
//
// Architecture Overview:
//
// The DAGExecutor implements a persistence-first approach for distributed execution to ensure
// reliability and eventual execution even when the coordinator or workers are temporarily unavailable.
//
// Execution Flow:
//
// 1. Scheduled Jobs (from TickPlanner.DispatchRun):
//   - Operation: OPERATION_START
//   - Flow: TickPlanner.DispatchRun() → HandleJob() → EnqueueDAGRun() (for distributed)
//   - This creates a persisted record with status=QUEUED before any dispatch attempt
//   - Ensures the job is tracked and can be retried if coordinator/workers are down
//
// 2. Queue Processing (from Scheduler queue handler):
//   - Operation: OPERATION_RETRY (meaning "retry the dispatch", not "retry failed execution")
//   - Flow: Queue Handler → ExecuteDAG() → Dispatch to Coordinator
//   - The item has already been persisted (was enqueued in step 1)
//   - Directly dispatches to coordinator without enqueueing again
//
// This two-phase approach guarantees:
// - No lost jobs: All scheduled runs are persisted before dispatch
// - Automatic retry: If dispatch fails, the queue handler will retry
// - Idempotency: Queue items are never enqueued twice
// - Resilience: System continues to work even if coordinator is temporarily down
//
// Method Responsibilities:
// - HandleJob(): Entry point for new scheduled jobs (handles persistence)
// - ExecuteDAG(): Executes/dispatches already-persisted jobs (no persistence)
type DAGExecutor struct {
	coordinatorCli         dispatch.Dispatcher
	subCmdBuilder          *launcher.SubCmdBuilder
	defaultExecMode        config.ExecutionMode
	baseConfigPath         string
	baseConfigFallback     []string // The base config while baseConfigPath does not exist
	workspaceBaseConfigDir string
	profileResolver        DAGProfileResolver
	openCodeHost           *opencodehost.Host
	// nodes reads the node a queued run is bound to, so a run bound to a
	// worker node goes to that worker. Nil binds no run to a worker.
	nodes runtime.NodeSelector
}

type DAGProfileResolver interface {
	ResolveProfile(ctx context.Context, dagName string, workspaceName string) (string, error)
}

type DAGExecutorOption func(*DAGExecutor)

func WithDAGExecutorProfileResolver(resolver DAGProfileResolver) DAGExecutorOption {
	return func(e *DAGExecutor) {
		e.profileResolver = resolver
	}
}

// WithDAGExecutorWorkspaceBaseConfigDir sets the directory used to resolve workspace base configs.
func WithDAGExecutorWorkspaceBaseConfigDir(dir string) DAGExecutorOption {
	return func(e *DAGExecutor) {
		e.workspaceBaseConfigDir = dir
	}
}

// withDAGExecutorBaseConfigFallback sets the base config files that apply
// while the base config file does not exist.
func withDAGExecutorBaseConfigFallback(files []string) DAGExecutorOption {
	return func(e *DAGExecutor) {
		e.baseConfigFallback = files
	}
}

// NewDAGExecutor creates a new DAGExecutor instance.
func NewDAGExecutor(
	coordinatorCli dispatch.Dispatcher,
	subCmdBuilder *launcher.SubCmdBuilder,
	defaultExecMode config.ExecutionMode,
	baseConfigPath string,
	opts ...DAGExecutorOption,
) *DAGExecutor {
	executor := &DAGExecutor{
		coordinatorCli:  coordinatorCli,
		subCmdBuilder:   subCmdBuilder,
		defaultExecMode: defaultExecMode,
		baseConfigPath:  baseConfigPath,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(executor)
		}
	}
	return executor
}

// HandleJob is the entry point for new scheduled jobs (from DAGRunJob.Start).
// For distributed execution, it enqueues the DAG run to ensure persistence before dispatch.
// For local execution, it delegates to ExecuteDAG.
//
// This method implements the persistence-first approach:
// 1. Distributed: Enqueue → Queue Handler picks up → ExecuteDAG dispatches
// 2. Local: Direct execution via ExecuteDAG
//
// The enqueueing step ensures that:
// - The job is persisted with status=QUEUED before any execution attempt
// - The job can be retried if the coordinator or workers are unavailable
// - No jobs are lost due to temporary system failures
func (e *DAGExecutor) HandleJob(
	ctx context.Context,
	entry DAGEntry,
	operation dispatch.DispatchOperation,
	runID string,
	triggerType ir.TriggerType,
	scheduleTime time.Time,
	params string,
) error {
	dag := entry.DAG
	profileName := ""
	if operation == dispatch.DispatchOperationStart {
		var err error
		profileName, err = e.defaultProfileName(ctx, entry.DefinitionID, dag)
		if err != nil {
			return fmt.Errorf("failed to resolve DAG profile: %w", err)
		}
	}

	// For distributed execution with START operation, enqueue for persistence
	if e.shouldUseDistributedExecution(dag) && operation == dispatch.DispatchOperationStart {
		if dag.Type == ir.TypeBuild {
			return dispatch.ErrBuildRequiresLocal
		}
		ctx = logger.WithValues(ctx,
			tag.DAG(dag.Name),
			tag.RunID(runID),
		)
		dag, err := e.prepareDAGForSubprocess(ctx, dag, params)
		if err != nil {
			return fmt.Errorf("failed to prepare DAG env for enqueue: %w", err)
		}

		logger.Info(ctx, "Enqueueing DAG for distributed execution",
			slog.Any("worker-selector", dag.WorkerSelector),
		)

		spec := e.subCmdBuilder.Enqueue(dag, launcher.EnqueueOptions{
			Params:       params,
			DAGRunID:     runID,
			TriggerType:  triggerType.String(),
			ScheduleTime: stringutil.FormatTime(scheduleTime),
			ProfileName:  profileName,
			DefinitionID: entry.DefinitionID,
		})
		if err := launcher.Run(ctx, spec); err != nil {
			return fmt.Errorf("failed to enqueue DAG run: %w", err)
		}
		return nil
	}

	// For all other cases (local execution or non-START operations), use ExecuteDAG
	return e.executeDAG(ctx, dag, operation, runID, nil, triggerType, stringutil.FormatTime(scheduleTime), profileName, entry.DefinitionID, "", params, manualResume{})
}

// ExecuteDAG executes or dispatches an already-persisted DAG.
// This method is used by the queue handler for processing queued items.
// It NEVER enqueues - that's the responsibility of HandleJob.
//
// For distributed execution: Creates a task and dispatches to coordinator
// For local execution: Runs the DAG using the appropriate manager method
//
// Note: When called from the queue handler, operation is always OPERATION_RETRY,
// which means "retry the dispatch", not "retry a failed execution".
func (e *DAGExecutor) ExecuteDAG(
	ctx context.Context,
	dag *ir.DAG,
	operation dispatch.DispatchOperation,
	runID string,
	previousStatus *ir.DAGRunStatus,
	triggerType ir.TriggerType,
	scheduleTime string,
) error {
	return e.executeDAG(ctx, dag, operation, runID, previousStatus, triggerType, scheduleTime, "", previousStatus.DAGDefinitionID(), "", "", manualResume{})
}

// manualResume is what the resume of a person's action on a run carries
// besides the run's status.
type manualResume struct {
	// root is the run whose storage holds the run, set for a sub-run only.
	root ir.DAGRunRef
	// path, when it has hops, continues the root run through the call steps
	// that wait on a sub-run.
	path dagrun.RetryPath
	// owner is the worker that holds the agent sessions that path resumes,
	// or "".
	owner string
}

// executeResume continues the run of status, a sub-run too, as resume says.
// On this host it returns once the retry exits, and otherwise once the
// coordinator took the run.
func (e *DAGExecutor) executeResume(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus, resume manualResume) error {
	return e.executeDAG(ctx, dag, dispatch.DispatchOperationRetry, status.DAGRunID, status, status.TriggerType, status.ScheduleTime,
		"", status.DAGDefinitionID(), "", "", resume)
}

func (e *DAGExecutor) ExecuteDAGWithAdmission(
	ctx context.Context,
	dag *ir.DAG,
	operation dispatch.DispatchOperation,
	runID string,
	previousStatus *ir.DAGRunStatus,
	triggerType ir.TriggerType,
	scheduleTime string,
	admissionReservationToken string,
) error {
	return e.executeDAG(ctx, dag, operation, runID, previousStatus, triggerType, scheduleTime, "", previousStatus.DAGDefinitionID(), admissionReservationToken, "", manualResume{})
}

func (e *DAGExecutor) executeDAG(
	ctx context.Context,
	dag *ir.DAG,
	operation dispatch.DispatchOperation,
	runID string,
	previousStatus *ir.DAGRunStatus,
	triggerType ir.TriggerType,
	scheduleTime string,
	defaultProfileName string,
	definitionID string,
	admissionReservationToken string,
	startParams string,
	resume manualResume,
) error {
	if err := validateDispatchOperation(operation); err != nil {
		return err
	}

	triggerActor := ""
	if previousStatus != nil {
		triggerActor = previousStatus.TriggerActor
	}
	worker, err := e.boundWorker(ctx, dag, previousStatus)
	if err != nil {
		return err
	}

	if worker != "" || e.shouldUseDistributedExecution(dag) {
		if dag.Type == ir.TypeBuild {
			return dispatch.ErrBuildRequiresLocal
		}
		dag, err = spec.RefreshBaseSMTP(dag,
			spec.WithBaseConfig(e.baseConfigPath),
			spec.WithBaseConfigFallback(e.baseConfigFallback...),
			spec.WithWorkspaceBaseConfigDir(e.workspaceBaseConfigDir),
		)
		if err != nil {
			return err
		}
		// Distributed execution: dispatch to coordinator
		taskOpts := []executor.TaskOption{
			executor.WithWorkerSelector(dag.WorkerSelector),
			executor.WithPreviousStatus(previousStatus),
			executor.WithBaseConfig(executor.ResolveBaseConfig(dag.BaseConfigData, e.baseConfigPath), dag.BaseConfigWorkspace),
			executor.WithSkills(ir.SkillEntries(dag)),
		}
		if definitionID != "" {
			taskOpts = append(taskOpts, executor.WithDefinitionID(definitionID))
		}
		profileName := profileNameFromStatus(previousStatus)
		if profileName == "" {
			profileName = defaultProfileName
		}
		if profileName != "" {
			taskOpts = append(taskOpts, executor.WithProfileName(profileName))
		}
		if triggerActor != "" {
			taskOpts = append(taskOpts, executor.WithTriggerActor(triggerActor))
		}
		if previousStatus != nil && previousStatus.ParallelItem != "" {
			taskOpts = append(taskOpts, executor.WithParallelItem(previousStatus.ParallelItem))
		}
		if previousStatus != nil && len(previousStatus.ParamsList) == 0 && previousStatus.Params != "" {
			taskOpts = append(taskOpts, executor.WithTaskParams(previousStatus.Params))
		}
		owner := resume.owner
		if len(resume.path.Hops) == 0 {
			owner = ir.RetryAgentOwnerWorkerID(previousStatus, "", false)
		} else {
			taskOpts = append(taskOpts, executor.WithStep(resume.path.RootStep()), executor.WithRetryPath(resume.path))
		}
		if worker != "" {
			taskOpts = append(taskOpts, executor.WithTargetWorkerID(worker), executor.WithBoundNode(worker, ""))
		} else if owner != "" {
			taskOpts = append(taskOpts, executor.WithTargetWorkerID(owner))
		}
		if !resume.root.Zero() {
			taskOpts = append(taskOpts, executor.WithRootDagRun(resume.root), executor.WithParentDagRun(previousStatus.Parent))
		}
		if dag.SourceFile != "" {
			taskOpts = append(taskOpts, executor.WithSourceFile(dag.SourceFile, dag.IdentityFile))
		}
		if scheduleTime != "" {
			taskOpts = append(taskOpts, executor.WithScheduleTime(scheduleTime))
		}
		task := executor.CreateTask(
			dag.Name,
			string(dag.YamlData),
			operation,
			runID,
			taskOpts...,
		)
		return e.dispatchToCoordinator(ctx, dispatch.DispatchRequest{
			Task:                      task,
			AdmissionReservationToken: admissionReservationToken,
		})
	}

	// Local execution
	var params any = startParams
	if previousStatus != nil {
		params = previousStatus.ParamsList
	}
	dag, err = e.prepareDAGForSubprocess(ctx, dag, params)
	if err != nil {
		return fmt.Errorf("failed to prepare DAG env for subprocess: %w", err)
	}
	if previousStatus != nil && previousStatus.ParallelItem != "" {
		dag.Env = append(dag.Env,
			ir.ParallelItemVariable+"="+previousStatus.ParallelItem,
			runenv.EnvKeyParallelItem+"="+previousStatus.ParallelItem,
		)
	}

	switch operation {
	case dispatch.DispatchOperationUnspecified:
		return fmt.Errorf("operation not specified")

	case dispatch.DispatchOperationStart:
		spec := e.subCmdBuilder.Start(dag, launcher.StartOptions{
			Params:       startParams,
			DAGRunID:     runID,
			Quiet:        true,
			TriggerType:  triggerType.String(),
			TriggerActor: triggerActor,
			ScheduleTime: scheduleTime,
			ProfileName:  fallbackProfileName(profileNameFromStatus(previousStatus), defaultProfileName),
			DefinitionID: definitionID,
			NoReuse:      previousStatus != nil && previousStatus.NoReuse,
		})
		spec.Env = append(spec.Env, e.managedOpenCodeEnv(ctx, dag)...)
		return launcher.Start(ctx, spec)

	case dispatch.DispatchOperationRetry:
		spec := e.subCmdBuilder.Retry(dag, launcher.RetryOptions{
			DAGRunID:      runID,
			Step:          resume.path.RootStep(),
			Root:          resume.root,
			RetryPath:     resume.path,
			TriggerActor:  triggerActor,
			QueueDispatch: true,
		})
		spec.Env = append(spec.Env, e.managedOpenCodeEnv(ctx, dag)...)
		// A queued run outlives the scheduler that started it, as a run started
		// directly does.
		return launcher.Run(context.WithoutCancel(ctx), spec)

	default:
		return fmt.Errorf("unknown operation: %s", operation)
	}
}

func fallbackProfileName(profileName, fallback string) string {
	if profileName != "" {
		return profileName
	}
	return fallback
}

func (e *DAGExecutor) defaultProfileName(ctx context.Context, definitionID string, dag *ir.DAG) (string, error) {
	if e.profileResolver == nil || dag == nil {
		return "", nil
	}
	if definitionID == "" {
		return "", fmt.Errorf("DAG definition ID is required to resolve default profile")
	}
	workspaceName, err := dagWorkspaceName(dag)
	if err != nil {
		return "", err
	}
	return e.profileResolver.ResolveProfile(ctx, definitionID, workspaceName)
}

func profileNameFromStatus(status *ir.DAGRunStatus) string {
	if status == nil {
		return ""
	}
	return status.ProfileName
}

func validateDispatchOperation(operation dispatch.DispatchOperation) error {
	switch operation {
	case dispatch.DispatchOperationStart, dispatch.DispatchOperationRetry:
		return nil
	case dispatch.DispatchOperationUnspecified:
		return fmt.Errorf("operation not specified")
	default:
		return fmt.Errorf("unknown operation: %s", operation)
	}
}

// shouldUseDistributedExecution checks if distributed execution should be used.
// Delegates to dispatch.ShouldDispatchToCoordinator for consistent dispatch logic
// across all execution paths (API, CLI, scheduler, sub-DAG).
func (e *DAGExecutor) shouldUseDistributedExecution(dag *ir.DAG) bool {
	return dispatch.ShouldDispatchToCoordinator(dag, e.coordinatorCli != nil, e.defaultExecMode)
}

// executableMissing reports whether the Dagu executable that launches local
// runs does not exist. An executor without a command builder launches no
// local runs, so nothing is missing.
func (e *DAGExecutor) executableMissing() bool {
	return e != nil && e.subCmdBuilder != nil && e.subCmdBuilder.ExecutableMissing()
}

// IsDistributed returns whether the given DAG would use distributed execution.
func (e *DAGExecutor) IsDistributed(dag *ir.DAG) bool {
	return e.shouldUseDistributedExecution(dag)
}

// boundWorker returns the worker that runs a queued or retried run whose
// status is status, or "" for a run not bound to a worker node
// (intake.BoundWorker).
func (e *DAGExecutor) boundWorker(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) (string, error) {
	if status == nil || !status.Parent.Zero() {
		return "", nil
	}
	return intake.BoundWorker(ctx, dag, status.TargetNodes, e.nodes, e.coordinatorCli != nil, status.BoundWorker)
}

// distributedRun reports whether a queued run goes to the coordinator: a run
// of a DAG that uses distributed execution, or a run bound to a worker node.
// A run whose node cannot be read goes there too, and its dispatch reads the
// node again.
func (e *DAGExecutor) distributedRun(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) bool {
	if e.shouldUseDistributedExecution(dag) {
		return true
	}
	worker, err := e.boundWorker(ctx, dag, status)
	return worker != "" || err != nil
}

// goesToAnyWorker reports whether a retried run goes to whichever worker dag
// selects, and so neither runs on this host nor is bound to a worker node.
func (e *DAGExecutor) goesToAnyWorker(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) (bool, error) {
	if !e.shouldUseDistributedExecution(dag) {
		return false, nil
	}
	worker, err := e.boundWorker(ctx, dag, status)
	return worker == "", err
}

// dispatchToCoordinator dispatches a task to the coordinator for distributed execution.
// This is called after the job has been persisted (for START operations via HandleJob)
// or when retrying dispatch (for RETRY operations from queue handler).
//
// The coordinator will:
// 1. Select an appropriate worker based on the task's workerSelector
// 2. Forward the task to the selected worker
// 3. Track the execution status
func (e *DAGExecutor) dispatchToCoordinator(ctx context.Context, req dispatch.DispatchRequest) error {
	task := req.Task
	ctx = logger.WithValues(ctx,
		tag.Target(task.Target),
		tag.RunID(task.DAGRunID),
	)

	if err := e.coordinatorCli.Dispatch(ctx, req); err != nil {
		logger.Error(ctx, "Failed to dispatch task to coordinator",
			tag.Error(err),
			slog.String("operation", task.Operation.String()),
		)
		return fmt.Errorf("failed to dispatch task: %w", err)
	}

	logger.Info(ctx, "Task dispatched to coordinator",
		slog.String("operation", task.Operation.String()),
	)

	return nil
}

// Restart restarts a DAG unconditionally.
func (e *DAGExecutor) Restart(ctx context.Context, entry DAGEntry, scheduleTime time.Time) error {
	dag := entry.DAG
	prepared, err := e.prepareDAGForSubprocess(ctx, dag, "")
	if err != nil {
		return fmt.Errorf("failed to prepare DAG env for restart: %w", err)
	}
	spec := e.subCmdBuilder.Restart(prepared, launcher.RestartOptions{
		Quiet:        true,
		ScheduleTime: stringutil.FormatTime(scheduleTime),
		DefinitionID: entry.DefinitionID,
	})
	spec.Env = append(spec.Env, e.managedOpenCodeEnv(ctx, prepared)...)
	return launcher.Start(ctx, spec)
}

func (e *DAGExecutor) managedOpenCodeEnv(ctx context.Context, dag *ir.DAG) []string {
	if !usesManagedOpenCode(dag) {
		return nil
	}
	if e.openCodeHost == nil {
		return opencodehost.UnavailableEnv(errors.New("managed OpenCode is not available in a standalone scheduler process"))
	}
	config, err := e.openCodeHost.Ensure()
	if err != nil {
		logger.Warn(ctx, "Managed OpenCode host is unavailable; the harness will apply its configured compatibility policy", tag.Error(err))
		return opencodehost.UnavailableEnv(err)
	}
	return config.Env()
}

func usesManagedOpenCode(dag *ir.DAG) bool {
	return opencodehost.DAGUsesManaged(dag)
}

func (e *DAGExecutor) prepareDAGForSubprocess(ctx context.Context, dag *ir.DAG, params any) (*ir.DAG, error) {
	if dag == nil {
		return nil, nil
	}

	result, err := runtimeenvtransport.Resolve(ctx, dag, params, runtimeenvtransport.Options{
		BaseConfig:             e.baseConfigPath,
		WorkspaceBaseConfigDir: e.workspaceBaseConfigDir,
	})
	if err != nil {
		return nil, err
	}
	for _, warning := range result.Warnings {
		logger.Warn(ctx, warning)
	}

	prepared := dag.Clone()
	prepared.Env = result.Env
	// Planner entries are metadata-only and carry no dotenv list, so no dotenv
	// was loaded here; the subprocess loads it from the full definition.
	prepared.RuntimeResolved = dag.RuntimeResolved || len(dag.Dotenv) > 0 && result.Complete
	return prepared, nil
}

// Close closes any resources held by the DAGExecutor, including the coordinator client.
// Note: we intentionally do NOT nil out coordinatorCli here because Close is called
// from a goroutine in Stop while concurrent dispatchRun goroutines may still read
// coordinatorCli via shouldUseDistributedExecution.
func (e *DAGExecutor) Close(ctx context.Context) {
	if e.coordinatorCli != nil {
		if err := e.coordinatorCli.Cleanup(ctx); err != nil {
			logger.Error(ctx, "Failed to cleanup coordinator client", tag.Error(err))
		}
	}
}
