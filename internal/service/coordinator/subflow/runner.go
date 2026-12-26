// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package subflow adapts Dagu child workflow execution to the runtime executor's
// child workflow interface.
package subflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/modelusage"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

var (
	errRunIDNotSet     = errors.New("DAG run ID is not set")
	errRootRunNotSet   = errors.New("root DAG run ID is not set")
	errNoDispatcher    = errors.New("no dispatcher configured for child workflow execution")
	errMissingChildDAG = errors.New("child workflow DAG is required")
	errMissingDAGPath  = errors.New("child workflow DAG location is required")
	errNoRunStateStore = errors.New("child workflow run-state store is not configured")
	errStepNameNotSet  = errors.New("retry step name is not set")
	errChildCancelled  = errors.New("sub DAG execution cancelled")
)

const (
	defaultPollInterval         = time.Second
	defaultLogInterval          = 15 * time.Second
	defaultCancellationTimeout  = 30 * time.Second
	defaultCancellationLogDelay = 5 * time.Second
	defaultMaxConsecutiveErrors = 10
	// unreachablePollLimit is how many poll intervals apart a child's
	// status polls grow while no coordinator answers.
	unreachablePollLimit = 16
	// defaultUnavailableLimit is how long a wait for a child goes on while
	// no coordinator can serve it. A worker cancels a run whose coordinator
	// it has not reached for as long, so a longer coordinator outage loses
	// the child anyway.
	defaultUnavailableLimit = dagrun.DefaultStaleLeaseThreshold
)

var _ executor.SubWorkflowRunner = (*Runner)(nil)

// Runner executes child workflows through Dagu's distributed coordinator.
type Runner struct {
	dispatcher           dispatch.Dispatcher
	cleanupDispatcher    bool
	defaultMode          config.ExecutionMode
	pollInterval         time.Duration
	logInterval          time.Duration
	cancellationTimeout  time.Duration
	maxConsecutiveErrors int
	unavailableLimit     time.Duration
}

// Option configures Runner.
type Option func(*Runner)

// WithPollInterval sets the status polling interval.
func WithPollInterval(interval time.Duration) Option {
	return func(r *Runner) {
		r.pollInterval = interval
	}
}

// WithLogInterval sets the waiting progress log interval.
func WithLogInterval(interval time.Duration) Option {
	return func(r *Runner) {
		r.logInterval = interval
	}
}

// WithCancellationTimeout sets how long cancellation waits for a terminal status.
func WithCancellationTimeout(timeout time.Duration) Option {
	return func(r *Runner) {
		r.cancellationTimeout = timeout
	}
}

// WithoutDispatcherCleanup marks the dispatcher as caller-owned.
func WithoutDispatcherCleanup() Option {
	return func(r *Runner) {
		r.cleanupDispatcher = false
	}
}

// New creates a coordinator-backed child workflow runner.
func New(dispatcher dispatch.Dispatcher, defaultMode config.ExecutionMode, opts ...Option) *Runner {
	r := &Runner{
		dispatcher:           dispatcher,
		cleanupDispatcher:    true,
		defaultMode:          defaultMode,
		pollInterval:         defaultPollInterval,
		logInterval:          defaultLogInterval,
		cancellationTimeout:  defaultCancellationTimeout,
		maxConsecutiveErrors: defaultMaxConsecutiveErrors,
		unavailableLimit:     defaultUnavailableLimit,
	}
	for _, opt := range opts {
		opt(r)
	}
	if r.pollInterval <= 0 {
		r.pollInterval = defaultPollInterval
	}
	if r.logInterval <= 0 {
		r.logInterval = defaultLogInterval
	}
	if r.cancellationTimeout <= 0 {
		r.cancellationTimeout = defaultCancellationTimeout
	}
	if r.maxConsecutiveErrors <= 0 {
		r.maxConsecutiveErrors = defaultMaxConsecutiveErrors
	}
	if r.unavailableLimit <= 0 {
		r.unavailableLimit = defaultUnavailableLimit
	}
	return r
}

// ShouldRun reports whether req should use the distributed child workflow path.
func (r *Runner) ShouldRun(_ context.Context, req executor.SubWorkflowRequest) bool {
	if r == nil || r.dispatcher == nil || req.DAG == nil {
		return false
	}
	if req.RunID == "" || req.RootDAGRun.Zero() {
		return false
	}
	// A run bound to a worker node runs on that worker (RFC 013 §Bound runs).
	if req.TargetWorkerID != "" {
		return true
	}
	if req.DAG.ForceLocal {
		return false
	}
	// A run bound to an SSH node runs on the host that runs its parent.
	if req.Node != "" {
		return false
	}
	// So does a child of a narrowed run, which adds to its parent's record of
	// the list.
	if len(req.TargetNodes) > 0 {
		return false
	}
	if len(req.WorkerSelector) > 0 {
		return true
	}
	// A source-less child with dependencies must be packaged by the coordinator.
	if req.Workspace == nil && strings.TrimSpace(req.DAG.SourceFile) == "" && executor.HasDAGFileDependencies(req.DAG) {
		return true
	}
	return r.defaultMode == config.ExecutionModeDistributed
}

// Run starts a child workflow and waits for its result.
func (r *Runner) Run(ctx context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	if err := r.validate(req); err != nil {
		return nil, err
	}

	dispatchCtx := logger.WithValues(ctx,
		tag.RunID(req.RunID),
		tag.DAG(req.DAG.Name),
	)

	if previousStatus, found, err := r.existingStatus(ctx, req); err != nil {
		return nil, fmt.Errorf("failed to load child workflow status before start: %w", err)
	} else if found {
		if req.Reuse {
			result := statusToRunStatus(previousStatus, req.RunID)
			result.PendingStepRetries = nil
			return result, nil
		}
		if req.ExternalStepRetry && previousStatus.Status == ir.Succeeded {
			return statusToRunStatus(previousStatus, req.RunID), nil
		}
		if err := r.dispatchRetryWithStatus(ctx, req, "", previousStatus, false, false); err != nil {
			logger.Error(dispatchCtx, "Distributed child workflow retry dispatch failed", tag.Error(err))
			return nil, fmt.Errorf("distributed retry failed: %w", err)
		}

		logger.Info(dispatchCtx, "Distributed child workflow retry dispatched; awaiting completion")
		return r.waitCompletion(ctx, req)
	}

	if req.Reuse {
		return nil, fmt.Errorf("persisted child workflow status not found for DAG run %s", req.RunID)
	}

	if err := r.dispatchStart(ctx, req); err != nil {
		logger.Error(dispatchCtx, "Distributed child workflow dispatch failed", tag.Error(err))
		return nil, fmt.Errorf("distributed execution failed: %w", err)
	}

	logger.Info(dispatchCtx, "Distributed child workflow dispatched; awaiting completion")
	return r.waitCompletion(ctx, req)
}

// Retry schedules a parent-managed retry for a child workflow step.
func (r *Runner) Retry(ctx context.Context, req executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	if err := r.validate(req.SubWorkflowRequest); err != nil {
		return nil, err
	}
	if req.StepName == "" {
		return nil, errStepNameNotSet
	}

	logger.Info(ctx, "Retrying child workflow via distributed execution", tag.Step(req.StepName))
	if err := r.dispatchRetry(ctx, req); err != nil {
		return nil, fmt.Errorf("distributed step retry failed: %w", err)
	}
	return r.waitCompletion(ctx, req.SubWorkflowRequest)
}

// Cancel requests cancellation for a child workflow run.
func (r *Runner) Cancel(ctx context.Context, req executor.SubWorkflowCancelRequest) error {
	if r == nil || r.dispatcher == nil {
		return errNoDispatcher
	}
	if req.DAG == nil {
		return errMissingChildDAG
	}
	if req.RunID == "" {
		return errRunIDNotSet
	}
	if req.RootDAGRun.Zero() {
		return errRootRunNotSet
	}
	return r.dispatcher.RequestCancel(ctx, req.DAG.Name, req.RunID, &req.RootDAGRun)
}

// Cleanup releases resources held by the underlying dispatcher.
func (r *Runner) Cleanup(ctx context.Context) error {
	if r == nil || r.dispatcher == nil || !r.cleanupDispatcher {
		return nil
	}
	return r.dispatcher.Cleanup(ctx)
}

func (r *Runner) validate(req executor.SubWorkflowRequest) error {
	if r == nil || r.dispatcher == nil {
		return errNoDispatcher
	}
	if req.DAG == nil {
		return errMissingChildDAG
	}
	if req.DAG.Type == ir.TypeBuild {
		return dispatch.ErrBuildRequiresLocal
	}
	if req.RunID == "" {
		return errRunIDNotSet
	}
	if req.RootDAGRun.Zero() {
		return errRootRunNotSet
	}
	return nil
}

// uploadWorkspace gives the coordinator the workspace that a task of the child
// refers to. A nil workspace has nothing to upload.
func (r *Runner) uploadWorkspace(ctx context.Context, workspace *executor.SubWorkflowWorkspace) error {
	if workspace == nil {
		return nil
	}
	client, ok := r.dispatcher.(workspacebundle.Client)
	if !ok {
		return fmt.Errorf("dispatcher does not support workspace bundles")
	}
	if err := client.PutWorkspaceBundle(ctx, workspace.Descriptor, workspace.Archive); err != nil {
		return fmt.Errorf("upload workspace bundle: %w", err)
	}
	return nil
}

func (r *Runner) dispatchStart(ctx context.Context, req executor.SubWorkflowRequest) error {
	if err := r.uploadWorkspace(ctx, req.Workspace); err != nil {
		return err
	}

	task, err := r.buildStartTask(req)
	if err != nil {
		return fmt.Errorf("failed to build coordinator task: %w", err)
	}

	taskCtx := logger.WithValues(ctx,
		tag.RunID(task.DAGRunID),
		tag.Target(task.Target),
	)
	logger.Info(taskCtx, "Dispatching child workflow task",
		slog.Any("worker-selector", task.WorkerSelector),
	)

	if err := r.dispatcher.Dispatch(ctx, dispatch.DispatchRequest{Task: task}); err != nil {
		return fmt.Errorf("failed to dispatch task: %w", err)
	}
	return nil
}

func (r *Runner) dispatchRetry(ctx context.Context, req executor.SubWorkflowRetryRequest) error {
	previousStatus, err := r.getFullStatus(ctx, req.SubWorkflowRequest)
	if err != nil {
		return fmt.Errorf("failed to load child workflow status for retry: %w", err)
	}
	return r.dispatchRetryWithStatus(ctx, req.SubWorkflowRequest, req.StepName, previousStatus, req.IncludeDownstream, req.BypassPreconditions)
}

func (r *Runner) dispatchRetryWithStatus(
	ctx context.Context,
	req executor.SubWorkflowRequest,
	stepName string,
	previousStatus *ir.DAGRunStatus,
	includeDownstream bool,
	bypassPreconditions bool,
) error {
	if err := r.uploadWorkspace(ctx, req.Workspace); err != nil {
		return err
	}

	task, err := r.buildRetryTask(req, stepName, previousStatus, includeDownstream, bypassPreconditions)
	if err != nil {
		return fmt.Errorf("failed to build retry coordinator task: %w", err)
	}

	taskCtx := logger.WithValues(ctx,
		tag.RunID(task.DAGRunID),
		tag.Target(task.Target),
		tag.Step(stepName),
	)
	logger.Info(taskCtx, "Dispatching child workflow retry task",
		slog.Any("worker-selector", task.WorkerSelector),
	)

	if err := r.dispatcher.Dispatch(ctx, dispatch.DispatchRequest{Task: task}); err != nil {
		return fmt.Errorf("failed to dispatch retry task: %w", err)
	}
	return nil
}

func (r *Runner) buildStartTask(req executor.SubWorkflowRequest) (*dispatch.DispatchTask, error) {
	params := req.Params
	// A command step's child loads the parent's definition, so it takes the
	// parent run's param values.
	if req.NodeStep != "" && req.ParentDAG != nil {
		params = strings.Join(spec.QuoteRuntimeParams(req.ParentDAG.Params, req.ParentDAG.ParamDefs), " ")
	}
	opts, err := r.taskOptions(req, executor.WithTaskParams(params), executor.WithTriggerType(ir.TriggerTypeSubDAG))
	if err != nil {
		return nil, err
	}
	return withCarriedSecrets(executor.CreateTask(
		req.DAG.Name,
		string(req.DAG.YamlData),
		dispatch.DispatchOperationStart,
		req.RunID,
		opts...,
	), req), nil
}

func (r *Runner) buildRetryTask(
	req executor.SubWorkflowRequest,
	stepName string,
	previousStatus *ir.DAGRunStatus,
	includeDownstream bool,
	bypassPreconditions bool,
) (*dispatch.DispatchTask, error) {
	extra := []executor.TaskOption{executor.WithPreviousStatus(previousStatus)}
	// The agent sessions that the retry resumes live on the worker that
	// started them.
	if owner := ir.RetryAgentOwnerWorkerID(previousStatus, stepName, includeDownstream); owner != "" && req.TargetWorkerID == "" {
		extra = append(extra, executor.WithTargetWorkerID(owner))
	}
	if stepName != "" {
		extra = append(extra, executor.WithStep(stepName))
	}
	if includeDownstream {
		extra = append(extra, executor.WithIncludeDownstream(true))
	}
	if bypassPreconditions {
		extra = append(extra, executor.WithBypassPreconditions(true))
	}
	opts, err := r.taskOptions(req, extra...)
	if err != nil {
		return nil, err
	}
	return withCarriedSecrets(executor.CreateTask(
		req.DAG.Name,
		string(req.DAG.YamlData),
		dispatch.DispatchOperationRetry,
		req.RunID,
		opts...,
	), req), nil
}

// withCarriedSecrets sets ParentSecrets of task to each value of a secret of
// the parent run that the task carries: in its params, passed env, parallel
// item or previous status, in any spelling that masking knows, or in the
// param values of req before the task quoted them. The worker gets these
// values with the task anyway, and no other secret of the parent run
// (Spec 103).
func withCarriedSecrets(task *dispatch.DispatchTask, req executor.SubWorkflowRequest) *dispatch.DispatchTask {
	texts := append([]string{task.Params, task.ParallelItem, req.Params}, task.PassedEnv...)
	if req.NodeStep != "" && req.ParentDAG != nil {
		texts = append(texts, req.ParentDAG.Params...)
	}
	if task.PreviousStatus != nil {
		texts = append(texts, task.PreviousStatus.Params)
	}
	for _, secret := range req.ParentSecrets {
		masker := masking.NewValueMasker([]string{secret})
		if slices.ContainsFunc(texts, masker.Matches) {
			task.ParentSecrets = append(task.ParentSecrets, secret)
		}
	}
	return task
}

func (r *Runner) existingStatus(
	ctx context.Context,
	req executor.SubWorkflowRequest,
) (*ir.DAGRunStatus, bool, error) {
	result, err := r.dispatcher.GetDAGRunStatus(ctx, req.DAG.Name, req.RunID, &req.RootDAGRun)
	if err != nil {
		return nil, false, fmt.Errorf("failed to get DAG run status from coordinator: %w", err)
	}
	if result == nil {
		return nil, false, fmt.Errorf("no response from coordinator")
	}
	if !result.Found {
		return nil, false, nil
	}
	if result.Status == nil {
		return nil, false, fmt.Errorf("coordinator returned empty DAG run status")
	}
	return result.Status, true, nil
}

func (r *Runner) taskOptions(
	req executor.SubWorkflowRequest,
	extra ...executor.TaskOption,
) ([]executor.TaskOption, error) {
	options := []executor.TaskOption{
		executor.WithRootDagRun(req.RootDAGRun),
		executor.WithParentDagRun(req.ParentDAGRun),
		executor.WithCallPath(req.CallPath),
		executor.WithWorkerSelector(cloneMap(req.WorkerSelector)),
		executor.WithSkills(childSkills(req)),
	}
	if req.TargetWorkerID != "" {
		options = append(options,
			executor.WithTargetWorkerID(req.TargetWorkerID),
			executor.WithBoundNode(req.Node, req.NodeStep),
		)
	}
	// A child of a narrowed run keeps the list, which narrows the steps
	// with nodes of its own child runs.
	if len(req.TargetNodes) > 0 {
		options = append(options, executor.WithTargetNodes(req.TargetNodes))
	}
	if req.ParallelItem != "" {
		options = append(options, executor.WithParallelItem(req.ParallelItem))
	}
	if len(req.PassedEnv) > 0 {
		options = append(options, executor.WithPassedEnv(req.PassedEnv))
	}
	if baseConfig := subWorkflowBaseConfig(req); len(baseConfig) > 0 {
		options = append(options, executor.WithBaseConfig(string(baseConfig), subWorkflowBaseWorkspace(req)))
	}
	if req.DAG.SourceFile != "" {
		options = append(options, executor.WithSourceFile(req.DAG.SourceFile, req.DAG.IdentityFile))
	}
	if req.ExternalStepRetry {
		options = append(options, executor.WithExternalStepRetry(true))
	}
	if len(req.RetryPath.Hops) > 0 || req.RetryPath.Live {
		options = append(options, executor.WithRetryPath(req.RetryPath))
	}
	if req.ProfileName != "" {
		options = append(options, executor.WithProfileName(req.ProfileName))
	}
	if req.TriggerActor != "" {
		options = append(options, executor.WithTriggerActor(req.TriggerActor))
	}
	if req.ScheduleTime != "" {
		options = append(options,
			executor.WithScheduleTime(req.ScheduleTime),
			executor.WithScheduleWindow(req.ScheduleWindow),
		)
	}

	if req.Workspace != nil {
		options = append(options, executor.WithWorkspaceBundle(req.Workspace.Descriptor))
	}

	options = append(options, extra...)
	return options, nil
}

func subWorkflowBaseWorkspace(req executor.SubWorkflowRequest) *string {
	// Provenance follows inherited base content; legacy children may have content without provenance.
	if req.ParentDAG != nil && (req.DAG.BaseConfigWorkspace == nil ||
		(len(req.DAG.BaseConfigData) == 0 && req.Workspace == nil)) {
		return req.ParentDAG.BaseConfigWorkspace
	}
	return req.DAG.BaseConfigWorkspace
}

// childSkills returns the skills that a load of the child's definition takes.
// The definition of a local DAG or of a command step with nodes holds
// documents of the parent's file, so the parent's skills join the child's.
func childSkills(req executor.SubWorkflowRequest) []ir.SkillEntry {
	if req.ParentDAG != nil && (req.NodeStep != "" || req.ParentDAG.LocalDAGs[req.DAG.Name] != nil) {
		return ir.SkillEntries(req.DAG, req.ParentDAG)
	}
	return ir.SkillEntries(req.DAG)
}

func subWorkflowBaseConfig(req executor.SubWorkflowRequest) []byte {
	if len(req.DAG.BaseConfigData) > 0 {
		return req.DAG.BaseConfigData
	}
	if req.Workspace == nil && req.ParentDAG != nil {
		return req.ParentDAG.BaseConfigData
	}
	return nil
}

func (r *Runner) waitCompletion(ctx context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	waitCtx := logger.WithValues(ctx,
		tag.RunID(req.RunID),
		tag.DAG(req.DAG.Name),
	)

	pollDelay := r.pollInterval
	poll := time.NewTimer(pollDelay)
	defer poll.Stop()

	logTicker := time.NewTicker(r.logInterval)
	defer logTicker.Stop()

	start := time.Now()
	var consecutiveErrors int
	// unavailableSince is when the first of the current run of polls that
	// no coordinator could serve started; zero while a coordinator answers.
	var unavailableSince time.Time

	for {
		select {
		case <-ctx.Done():
			cancelCtx := context.WithoutCancel(ctx)
			if err := r.Cancel(cancelCtx, cancelRequest(req)); err != nil {
				logger.Warn(waitCtx, "Failed to request child workflow cancellation",
					tag.Error(err),
				)
			}
			return r.waitForCancellation(cancelCtx, req, start)

		case <-poll.C:
			// A lookup no coordinator answers within the limit reports the
			// coordinator unavailable, so one that accepts the call but
			// never answers cannot hold the wait.
			polledAt := time.Now()
			lookupCtx, cancelLookup := context.WithTimeout(ctx, r.unavailableLimit)
			status, err := r.getFullStatus(lookupCtx, req)
			cancelLookup()
			if errors.Is(err, dispatch.ErrCoordinatorUnavailable) {
				// The child's outcome is unknown, not failed, so the wait
				// outlasts a coordinator restart. An outage past the limit
				// has made the child's worker cancel it, or has a lasting
				// cause, such as a namespace the coordinator never opens, so
				// it ends the wait. A child whose worker still reaches a
				// coordinator may run on, which the error reports. Each
				// poll that reaches no coordinator logs in the client, so
				// the polls back off.
				if unavailableSince.IsZero() {
					logger.Warn(waitCtx, "Coordinator unreachable; waiting for it to report the child workflow run",
						tag.Error(err),
					)
					unavailableSince = polledAt
				}
				if time.Since(unavailableSince) >= r.unavailableLimit {
					return nil, fmt.Errorf("no coordinator reported the status of child workflow run %s for %s, so it may still be running: %w", req.RunID, r.unavailableLimit, err)
				}
				pollDelay = min(2*pollDelay, unreachablePollLimit*r.pollInterval)
				poll.Reset(pollDelay)
				continue
			}
			unavailableSince = time.Time{}
			pollDelay = r.pollInterval
			poll.Reset(pollDelay)
			if err != nil {
				consecutiveErrors++
				logger.Warn(waitCtx, "Failed to get child workflow status",
					tag.Error(err),
					slog.Int("consecutive_errors", consecutiveErrors),
				)
				if consecutiveErrors >= r.maxConsecutiveErrors {
					return nil, fmt.Errorf("failed to get child workflow status %d times in a row: %w", consecutiveErrors, err)
				}
				continue
			}
			consecutiveErrors = 0
			result := statusToRunStatus(status, req.RunID)
			// The parent step shows what the child has used so far.
			modelusage.FromContext(ctx).SetReported(modelusage.SubRunSource(req.RunID), result.ModelUsage)

			if len(result.PendingStepRetries) > 0 {
				logger.Info(waitCtx, "Distributed child workflow returned pending step retry")
				return result, nil
			}

			// A child that waits for a person may wait for days, so the
			// parent waits as well, with no process to follow it. The action
			// that ends the wait resumes the parent, which continues the child.
			if result.Status == ir.Waiting {
				logger.Info(waitCtx, "Distributed child workflow waits for a person", tag.SubDAG(result.Name))
				return result, nil
			}

			if result.Status.IsActive() || result.Status == ir.NotStarted {
				logger.Debug(waitCtx, "Child workflow run not completed yet")
				continue
			}

			logger.Info(waitCtx, "Distributed child workflow completed", tag.SubDAG(result.Name))
			return result, childFailure(status, req.RunID)

		case <-logTicker.C:
			logger.Info(waitCtx, "Waiting for distributed child workflow run to complete",
				tag.Duration(time.Since(start).Round(time.Second)),
			)
		}
	}
}

func (r *Runner) waitForCancellation(
	ctx context.Context,
	req executor.SubWorkflowRequest,
	startTime time.Time,
) (*ir.RunStatus, error) {
	waitCtx := logger.WithValues(ctx,
		tag.RunID(req.RunID),
		tag.DAG(req.DAG.Name),
	)

	logger.Info(waitCtx, "Cancellation requested for distributed child workflow run; waiting for termination")

	timeout := time.After(r.cancellationTimeout)
	pollTicker := time.NewTicker(r.pollInterval)
	defer pollTicker.Stop()

	logTicker := time.NewTicker(defaultCancellationLogDelay)
	defer logTicker.Stop()

	var lastStatus *ir.RunStatus

	for {
		status, err := r.getStatus(ctx, req)
		if err != nil {
			logger.Warn(waitCtx, "Failed to get child workflow status during cancellation wait",
				tag.Error(err),
			)
			if shouldAbortCancellationWait(err) {
				return nil, errors.Join(errChildCancelled, err)
			}
		}
		lastStatus = status

		if status != nil && status.Status.IsTerminal() {
			return status, nil
		}

		select {
		case <-timeout:
			return nil, fmt.Errorf("distributed execution cancellation timed out for dag-run ID %s", req.RunID)

		case <-pollTicker.C:

		case <-logTicker.C:
			statusStr := "unknown"
			if lastStatus != nil {
				statusStr = lastStatus.Status.String()
			}
			logger.Info(waitCtx, "Still waiting for distributed child workflow run to terminate",
				tag.Duration(time.Since(startTime).Round(time.Second)),
				tag.Status(statusStr),
			)
		}
	}
}

func (r *Runner) getStatus(ctx context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	status, err := r.getFullStatus(ctx, req)
	if err != nil {
		return nil, err
	}
	return statusToRunStatus(status, req.RunID), nil
}

func (r *Runner) getFullStatus(
	ctx context.Context,
	req executor.SubWorkflowRequest,
) (*ir.DAGRunStatus, error) {
	result, err := r.dispatcher.GetDAGRunStatus(ctx, req.DAG.Name, req.RunID, &req.RootDAGRun)
	if err != nil {
		return nil, fmt.Errorf("failed to get DAG run status from coordinator: %w", err)
	}
	if result == nil {
		return nil, fmt.Errorf("no response from coordinator")
	}
	if !result.Found {
		return nil, fmt.Errorf("DAG run not found in coordinator")
	}
	if result.Status == nil {
		return nil, fmt.Errorf("coordinator returned empty DAG run status")
	}
	return result.Status, nil
}

func statusToRunStatus(status *ir.DAGRunStatus, runID string) *ir.RunStatus {
	nodes := status.NodesInRunOrder()
	result := &ir.RunStatus{
		Name:               status.Name,
		DAGRunID:           runID,
		Params:             status.Params,
		Outputs:            outputVariables(status, nodes),
		OutputValues:       outputValues(status, nodes),
		Status:             status.Status,
		PreconditionNotMet: preconditionNotMet(status),
		Incomplete:         status.Status == ir.Aborted && status.Incomplete,
		PendingStepRetries: ir.PendingStepRetriesFromStatus(status),
		ModelUsage:         status.ModelUsageTotal(),
		ConnectionCause:    status.ConnectionCause(),
		Steps:              stepProgress(status),
		StartedAt:          status.StartedAt,
		FinishedAt:         status.FinishedAt,
		Unsettled:          status.HasUnsettledFailure(),
	}
	if failed := lastFailedNode(status); failed != nil {
		result.FailedStep = failed.Step.Name
	}
	if ws, state := workspace.WorkspaceLabelFromLabels(ir.NewLabels(status.Labels)); state == workspace.WorkspaceLabelInvalid {
		result.ConnectionCause = nil
	} else {
		result.CauseWorkspace = ws
	}
	return result
}

// stepProgress counts the steps of a run that succeeded, as the run view
// does. Handlers are not counted.
func stepProgress(status *ir.DAGRunStatus) *ir.StepProgress {
	progress := &ir.StepProgress{Total: len(status.Nodes)}
	for _, node := range status.Nodes {
		if node != nil && node.Status == ir.NodeSucceeded {
			progress.Done++
		}
	}
	return progress
}

// childFailure returns the error of a failed child run: the error of the step
// that failed last, which is what a child run in the parent's process returns,
// so the parent step gets the same exit code either way. An incomplete child run
// returns its own error for the same reason.
func childFailure(status *ir.DAGRunStatus, runID string) error {
	if status.Status == ir.Aborted && status.Incomplete {
		return errors.New(status.Error)
	}
	if status.Status != ir.Failed {
		return nil
	}
	lastFailed := lastFailedNode(status)
	if lastFailed == nil {
		return fmt.Errorf("sub DAG run %s failed with status: %s", runID, status.Status)
	}
	return errors.New(lastFailed.Error)
}

// lastFailedNode returns the step or handler that failed last with an error.
func lastFailedNode(status *ir.DAGRunStatus) *ir.Node {
	var lastFailed *ir.Node
	var lastFinishedAt time.Time
	for _, node := range status.NodesInRunOrder() {
		if node == nil || node.Status != ir.NodeFailed || node.Error == "" {
			continue
		}
		// An unreadable time is zero, so that node only wins a tie.
		finishedAt, _ := stringutil.ParseTime(node.FinishedAt)
		if lastFailed == nil || !finishedAt.Before(lastFinishedAt) {
			lastFailed, lastFinishedAt = node, finishedAt
		}
	}
	return lastFailed
}

func preconditionNotMet(status *ir.DAGRunStatus) bool {
	if status.Status != ir.Aborted {
		return false
	}
	for _, result := range status.Preconditions {
		if result.Error != "" {
			return true
		}
	}
	return false
}

// outputVariables merges the output variables of nodes, those of the run of status
// in run order. It leaves out a name that the DAG declares when the run has no
// result for it, so that no reader takes the variable for the result.
func outputVariables(status *ir.DAGRunStatus, nodes []*ir.Node) map[string]string {
	outputs := make(map[string]string)
	for _, node := range nodes {
		if node == nil || node.OutputVariables == nil {
			continue
		}
		node.OutputVariables.Range(func(key, value any) bool {
			k, ok := key.(string)
			if !ok {
				return true
			}
			v, ok := value.(string)
			if !ok {
				return true
			}
			if after, ok := strings.CutPrefix(v, k+"="); ok {
				outputs[k] = after
			} else {
				outputs[k] = v
			}
			return true
		})
	}
	if status.Status.IsSuccess() {
		results := status.Results()
		for name := range status.DAGOutputs {
			if _, ok := results[name]; !ok {
				delete(outputs, name)
			}
		}
	}
	return outputs
}

// outputValues merges the published outputs of nodes, those of the run of status
// in run order, and the results that its DAG declares into the run's outputs. A
// payload that is not an object, such as the array a parallel step publishes,
// has no names to merge under and does not reach the parent run.
func outputValues(status *ir.DAGRunStatus, nodes []*ir.Node) map[string]any {
	outputs := make(map[string]any)
	for _, node := range nodes {
		if node == nil || node.OutputsValue == nil {
			continue
		}
		var values map[string]any
		if err := json.Unmarshal([]byte(*node.OutputsValue), &values); err != nil {
			continue
		}
		maps.Copy(outputs, values)
	}
	runtime.SetResults(outputs, status)
	if len(outputs) == 0 {
		return nil
	}
	return outputs
}

func cancelRequest(req executor.SubWorkflowRequest) executor.SubWorkflowCancelRequest {
	return executor.SubWorkflowCancelRequest{
		DAG:        req.DAG,
		RootDAGRun: req.RootDAGRun,
		RunID:      req.RunID,
	}
}

func cloneMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	maps.Copy(dst, src)
	return dst
}

func shouldAbortCancellationWait(err error) bool {
	if err == nil {
		return false
	}

	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no coordinators available") ||
		strings.Contains(msg, "no coordinator client configured") ||
		strings.Contains(msg, "no available workers")
}
