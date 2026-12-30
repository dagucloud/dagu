// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package subflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v3/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/intake"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	profilepkg "github.com/dagucloud/dagu/v3/internal/profile"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	rtagent "github.com/dagucloud/dagu/v3/internal/runtime/agent"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/modelusage"
	"github.com/dagucloud/dagu/v3/internal/runtime/runstate"
	"github.com/dagucloud/dagu/v3/internal/runtime/stepmock"
	secretpkg "github.com/dagucloud/dagu/v3/internal/secret"
	"github.com/dagucloud/dagu/v3/internal/secret/providers"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	"github.com/dagucloud/dagu/v3/internal/spec"
	dagutools "github.com/dagucloud/dagu/v3/internal/tools"
	daguaqua "github.com/dagucloud/dagu/v3/internal/tools/aqua"
)

// Local runs child workflows in the current process through the runtime agent.
type Local struct {
	dagRunMgr                runtime.Manager
	dagRepository            *persis.DAGRepository
	dagRunRepository         *persis.DAGRunRepository
	runStateStore            runstate.Store
	queueStore               queue.QueueStore
	stateStore               dagrun.StateStore
	dagScope                 func(ctx context.Context, path string) (DAGScope, error)
	enqueueStoresFor         func(ctx context.Context, path string) (EnqueueStores, error)
	secretStore              secretpkg.Store
	secretResolver           func(*ir.DAG) providers.ReferenceResolver
	connectionChecker        func(*ir.DAG) rtagent.ConnectionChecker
	newIdentitySource        func(identity.Run) identity.Source
	nodes                    func(*ir.DAG) (runtime.NodeSelector, runtime.TrustedHostKeys)
	profileStore             profilepkg.Store
	profileResolver          func(*ir.DAG) profilepkg.RuntimeResolver
	serviceRegistry          serviceregistry.ServiceRegistry
	statusPusher             runtime.StatusPusher
	logWriterFactory         runctx.LogWriterFactory
	artifactFinalizer        runtime.ArtifactFinalizer
	childStatus              func(ctx context.Context, root ir.DAGRunRef, name, runID string) (*ir.DAGRunStatus, error)
	commands                 rtagent.Commands
	subWorkflowRunnerFactory rtagent.SubWorkflowRunnerFactory
	remoteDAGLoader          rtagent.RemoteDAGLoader
	workerID                 string
	dagRunLogDir             string
	dagRunArtifactDir        string
	installer                dagutools.Installer
	// all makes the runner take children that select workers.
	all bool

	mu     sync.Mutex
	active map[string]*rtagent.Agent
}

var _ executor.SubWorkflowRunner = (*Local)(nil)
var _ executor.Enqueuer = (*Local)(nil)

// LocalOption configures Local.
type LocalOption func(*Local)

// WithLocalToolInstaller sets the installer used to make child DAG tools available.
func WithLocalToolInstaller(installer dagutools.Installer) LocalOption {
	return func(r *Local) {
		r.installer = installer
	}
}

// WithLocalDAGRunRepository sets the DAG-run repository used by child workflow agents.
func WithLocalDAGRunRepository(repository *persis.DAGRunRepository) LocalOption {
	return func(r *Local) {
		r.dagRunRepository = repository
	}
}

// WithLocalRunStateStore sets the run-state store used by child workflow agents.
func WithLocalRunStateStore(store runstate.Store) LocalOption {
	return func(r *Local) {
		r.runStateStore = store
	}
}

// WithLocalQueueStore sets the queue store used by child workflow agents.
func WithLocalQueueStore(store queue.QueueStore) LocalOption {
	return func(r *Local) {
		r.queueStore = store
	}
}

// WithLocalStateStore sets the state store used by child workflow agents.
func WithLocalStateStore(store dagrun.StateStore) LocalOption {
	return func(r *Local) {
		r.stateStore = store
	}
}

// DAGScope is where the steps of a child workflow's DAG keep what they keep
// for their DAG.
type DAGScope struct {
	// StateStore is the store of the DAG state of the steps.
	StateStore dagrun.StateStore
	// RecordingsDir is the directory of what the steps record to replay on
	// later runs.
	RecordingsDir string
}

// WithLocalDAGScope sets how each child workflow agent finds its scope from
// the file of its DAG. It takes the place of WithLocalStateStore and of the
// recordings directory of the parent run.
func WithLocalDAGScope(find func(ctx context.Context, path string) (DAGScope, error)) LocalOption {
	return func(r *Local) {
		r.dagScope = find
	}
}

// WithLocalChildStatus sets how the runner reads the status that a child
// workflow continues from, for a process whose stores do not record it. read
// returns dagrun.ErrDAGRunIDNotFound for a child that has not run.
func WithLocalChildStatus(read func(ctx context.Context, root ir.DAGRunRef, name, runID string) (*ir.DAGRunStatus, error)) LocalOption {
	return func(r *Local) {
		r.childStatus = read
	}
}

// WithLocalCommands connects child workflow agents on a worker with the coordinator.
func WithLocalCommands(commands rtagent.Commands) LocalOption {
	return func(r *Local) {
		r.commands = commands
	}
}

// EnqueueStores are the stores and directories that record a run that
// Enqueue admits.
type EnqueueStores struct {
	DAGRunRepository *persis.DAGRunRepository
	QueueStore       queue.QueueStore
	LogDir           string
	ArtifactDir      string
}

// WithLocalEnqueueStoresFor sets how Enqueue finds, from the file of a DAG,
// the stores and directories that record the run it admits. Without it,
// Enqueue uses the DAG-run repository, the queue store, and the DAG-run
// directories.
func WithLocalEnqueueStoresFor(pick func(ctx context.Context, path string) (EnqueueStores, error)) LocalOption {
	return func(r *Local) {
		r.enqueueStoresFor = pick
	}
}

// WithLocalSecretStore sets the secret store used by child workflow agents.
func WithLocalSecretStore(store secretpkg.Store) LocalOption {
	return func(r *Local) {
		r.secretStore = store
	}
}

// WithLocalSecretResolver sets the registry resolver used by child agents.
func WithLocalSecretResolver(factory func(*ir.DAG) providers.ReferenceResolver) LocalOption {
	return func(r *Local) {
		r.secretResolver = factory
	}
}

// WithLocalConnectionChecker sets what checks the connections that each
// child DAG declares. Without it, a child's connections are not checked
// before it starts.
func WithLocalConnectionChecker(factory func(*ir.DAG) rtagent.ConnectionChecker) LocalOption {
	return func(r *Local) {
		r.connectionChecker = factory
	}
}

// WithLocalNewIdentitySource sets what makes the source of each child run's
// identity tokens. Without it, a child step that uses an identity fails.
func WithLocalNewIdentitySource(factory func(identity.Run) identity.Source) LocalOption {
	return func(r *Local) {
		r.newIdentitySource = factory
	}
}

// WithLocalNodes sets where each child agent finds the nodes of its DAG and
// their trusted host keys. Without it, a child uses its parent's.
func WithLocalNodes(factory func(*ir.DAG) (runtime.NodeSelector, runtime.TrustedHostKeys)) LocalOption {
	return func(r *Local) {
		r.nodes = factory
	}
}

// WithLocalProfileStore sets the runtime profile store used by child workflow agents.
func WithLocalProfileStore(store profilepkg.Store) LocalOption {
	return func(r *Local) {
		r.profileStore = store
	}
}

// WithLocalProfileResolver sets the runtime profile resolver used by child agents.
func WithLocalProfileResolver(resolver func(*ir.DAG) profilepkg.RuntimeResolver) LocalOption {
	return func(r *Local) {
		r.profileResolver = resolver
	}
}

// WithLocalServiceRegistry sets the service registry used by child workflow agents.
func WithLocalServiceRegistry(registry serviceregistry.ServiceRegistry) LocalOption {
	return func(r *Local) {
		r.serviceRegistry = registry
	}
}

// WithLocalStatusPusher sets the status pusher used by child workflow agents.
func WithLocalStatusPusher(pusher runtime.StatusPusher) LocalOption {
	return func(r *Local) {
		r.statusPusher = pusher
	}
}

// WithLocalLogWriterFactory sets the log writer factory used by child workflow agents.
func WithLocalLogWriterFactory(factory runctx.LogWriterFactory) LocalOption {
	return func(r *Local) {
		r.logWriterFactory = factory
	}
}

// WithLocalArtifactFinalizer sets the artifact finalizer used by child workflow agents.
func WithLocalArtifactFinalizer(finalizer runtime.ArtifactFinalizer) LocalOption {
	return func(r *Local) {
		r.artifactFinalizer = finalizer
	}
}

// WithLocalSubWorkflowRunnerFactory sets the nested child workflow runner factory.
func WithLocalSubWorkflowRunnerFactory(factory rtagent.SubWorkflowRunnerFactory) LocalOption {
	return func(r *Local) {
		r.subWorkflowRunnerFactory = factory
	}
}

// WithLocalRemoteDAGLoader sets the remote fallback used by nested child workflows.
func WithLocalRemoteDAGLoader(loader rtagent.RemoteDAGLoader) LocalOption {
	return func(r *Local) {
		r.remoteDAGLoader = loader
	}
}

// WithLocalWorkerID sets the worker ID reported by child workflow agents.
func WithLocalWorkerID(workerID string) LocalOption {
	return func(r *Local) {
		r.workerID = workerID
	}
}

// WithLocalDAGRunDirs sets the log and artifact directories used by child workflow agents.
func WithLocalDAGRunDirs(logDir, artifactDir string) LocalOption {
	return func(r *Local) {
		r.dagRunLogDir = logDir
		r.dagRunArtifactDir = artifactDir
	}
}

// WithLocalAll makes the runner take every child workflow, also one that
// selects workers, for a run whose children never leave this process.
func WithLocalAll(all bool) LocalOption {
	return func(r *Local) {
		r.all = all
	}
}

// NewLocal creates an in-process child workflow runner.
func NewLocal(dagRunMgr runtime.Manager, dagRepository *persis.DAGRepository, opts ...LocalOption) *Local {
	r := &Local{
		dagRunMgr:     dagRunMgr,
		dagRepository: dagRepository,
		installer:     daguaqua.New(),
		active:        make(map[string]*rtagent.Agent),
	}
	for _, opt := range opts {
		opt(r)
	}
	if r.runStateStore == nil && r.dagRunRepository != nil {
		r.runStateStore = persis.NewRunStateStore(r.dagRunRepository, nil)
	}
	return r
}

// ShouldRun reports whether req can use the in-process local path.
func (r *Local) ShouldRun(_ context.Context, req executor.SubWorkflowRequest) bool {
	if r == nil || req.DAG == nil {
		return false
	}
	if req.RunID == "" || req.RootDAGRun.Zero() || req.TargetWorkerID != "" {
		return false
	}
	if r.all || req.DAG.ForceLocal {
		return true
	}
	return len(req.WorkerSelector) == 0
}

// Run executes a child workflow in the current process.
func (r *Local) Run(ctx context.Context, req executor.SubWorkflowRequest) (*ir.RunStatus, error) {
	if err := validateInProcessRequest(req); err != nil {
		return nil, err
	}
	if err := r.validateBuildDAG(req.DAG); err != nil {
		return nil, err
	}

	retryTarget, err := r.existingChildRetryTarget(ctx, req)
	if err != nil {
		return nil, err
	}
	if req.Reuse {
		if retryTarget == nil {
			return nil, fmt.Errorf("persisted child workflow status not found for DAG run %s", req.RunID)
		}
		result := statusToRunStatus(retryTarget, req.RunID)
		result.PendingStepRetries = nil
		return result, nil
	}
	if req.ExternalStepRetry && retryTarget != nil && retryTarget.Status == ir.Succeeded {
		return statusToRunStatus(retryTarget, req.RunID), nil
	}

	dag, workspace, err := loadInProcessDAG(ctx, req)
	if err != nil {
		return nil, err
	}
	defer workspace.cleanup()

	opts := rtagent.Options{
		TriggerType: ir.TriggerTypeSubDAG,
		WorkDir:     r.givenWorkDir(req, workspace),
	}
	if req.Workspace != nil {
		opts.WorkspaceSeed = &executor.WorkspaceSeed{
			Descriptor: req.Workspace.Descriptor,
			Archive:    req.Workspace.Archive,
		}
	}
	if retryTarget != nil {
		opts.RetryTarget = retryTarget
		opts.TriggerType = queue.ExecutionTriggerType(retryTarget)
	}

	opts.StatusPusher, opts.NewAttemptID = r.pusherAfter(retryTarget)
	var pushed *savedStatusPusher
	if req.ConfirmRecord && opts.StatusPusher != nil {
		pushed = &savedStatusPusher{pusher: opts.StatusPusher}
		opts.StatusPusher = pushed
	}
	child, err := r.newAgent(ctx, req, dag, opts)
	if err != nil {
		return nil, err
	}
	result, err := r.runAgent(ctx, req.RunID, child)
	if result != nil && req.ConfirmRecord {
		// A cancel of the parent can end the child after it wrote its
		// status, so the read does not take that cancel.
		result.AttemptID = r.recordedAttempt(context.WithoutCancel(ctx), req, pushed)
	}
	return result, err
}

// pusherAfter returns the status pusher of the execution of a child run that
// follows the one of retryTarget, or the first one when retryTarget is nil. It
// reports whether the receiver stores that execution as an attempt of its own.
func (r *Local) pusherAfter(retryTarget *ir.DAGRunStatus) (runtime.StatusPusher, bool) {
	if pusher, ok := r.statusPusher.(runtime.RetryStatusPusher); ok && retryTarget != nil {
		if retry, ok := pusher.ForRetry(retryTarget.AttemptID); ok {
			return retry, true
		}
	}
	return r.statusPusher, false
}

// recordedAttempt returns the attempt of the child run of req whose status
// the run lookup of the API reads back, or "" when it reads none, such as
// for a child that failed before it wrote a status. The lookup finds the
// attempt of the child below the attempt of its root run. A child that
// pushes its status keeps no local record: the receiver of its last push,
// a final status, names the attempt it saved.
func (r *Local) recordedAttempt(ctx context.Context, req executor.SubWorkflowRequest, pushed *savedStatusPusher) string {
	if pushed != nil {
		return pushed.savedAttempt()
	}
	status, err := r.dagRunMgr.FindSubDAGRunStatus(ctx, req.RootDAGRun, req.RunID)
	if err != nil || status == nil {
		return ""
	}
	return status.AttemptID
}

// savedStatusPusher is the status pusher of one child run. It keeps the
// attempt of the child that the receiver named as saved in its answer to
// the last push, when that push carried a final status. It keeps none when
// the last push carried a status that is not final, such as Queued for a
// child that waits for a retry, when the answer named another attempt or
// no attempt, or when the push failed.
type savedStatusPusher struct {
	pusher runtime.StatusPusher

	mu    sync.Mutex
	saved string
}

func (p *savedStatusPusher) Push(ctx context.Context, status ir.DAGRunStatus) error {
	saved, err := runtime.PushAcknowledged(ctx, p.pusher, status)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.saved = ""
	if err == nil && status.Status.IsTerminal() && saved != "" && saved == status.AttemptID {
		p.saved = saved
	}
	return err
}

func (p *savedStatusPusher) savedAttempt() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.saved
}

// Enqueue admits a child workflow to the local control-plane queue.
func (r *Local) Enqueue(ctx context.Context, req executor.EnqueueRequest) (executor.EnqueueResult, error) {
	stores, err := r.enqueueStores(ctx, req.Location)
	if err != nil {
		return executor.EnqueueResult{}, err
	}
	dagRunRepository, queueStore := stores.DAGRunRepository, stores.QueueStore
	if dagRunRepository == nil {
		return executor.EnqueueResult{}, fmt.Errorf("dag.enqueue requires a DAG-run repository")
	}
	if queueStore == nil {
		return executor.EnqueueResult{}, fmt.Errorf("dag.enqueue requires a queue store")
	}

	ref := ir.NewDAGRunRef(req.DAG.Name, req.RunID)
	attempt, err := dagRunRepository.FindAttempt(ctx, ref)
	switch {
	case errors.Is(err, dagrun.ErrNoStatusData):
		return executor.EnqueueResult{Status: ir.Queued, AlreadyExists: true}, nil
	case err == nil:
		status := ir.Queued
		if existing, readErr := attempt.ReadStatus(ctx); readErr == nil && existing != nil {
			status = existing.Status
		}
		return executor.EnqueueResult{Status: status, AlreadyExists: true}, nil
	case !errors.Is(err, dagrun.ErrDAGRunIDNotFound):
		return executor.EnqueueResult{}, fmt.Errorf("failed to check existing DAG run: %w", err)
	}

	_, err = intake.EnqueueRun(ctx, intake.QueueRequest{
		DAGRunRepository: dagRunRepository,
		QueueStore:       queueStore,
		DAG:              req.DAG,
		DAGRunID:         req.RunID,
		QueueName:        req.QueueName,
		LogBaseDir:       stores.LogDir,
		ArtifactBaseDir:  stores.ArtifactDir,
		TriggerType:      ir.TriggerTypeSubDAG,
		TriggerActor:     req.TriggerActor,
		ParallelItem:     req.ParallelItem,
		ProfileName:      req.ProfileName,
		ScheduleTime:     req.ScheduleTime,
		ScheduleWindow:   req.ScheduleWindow,
		TargetNodes:      req.TargetNodes,
	})
	if err != nil {
		return executor.EnqueueResult{}, fmt.Errorf("failed to enqueue DAG run: %w", err)
	}
	return executor.EnqueueResult{Status: ir.Queued}, nil
}

// enqueueStores returns the stores and directories that record a run of
// the DAG file at path that Enqueue admits.
func (r *Local) enqueueStores(ctx context.Context, path string) (EnqueueStores, error) {
	if r.enqueueStoresFor != nil {
		return r.enqueueStoresFor(ctx, path)
	}
	rCtx := runctx.GetContext(ctx)
	stores := EnqueueStores{
		DAGRunRepository: r.dagRunRepository,
		QueueStore:       r.queueStore,
		LogDir:           r.dagRunLogDir,
		ArtifactDir:      r.dagRunArtifactDir,
	}
	if stores.LogDir == "" {
		stores.LogDir = rCtx.DAGRunLogDir
	}
	if stores.ArtifactDir == "" {
		stores.ArtifactDir = rCtx.DAGRunArtifactDir
	}
	return stores, nil
}

// Retry retries a child workflow step in the current process.
func (r *Local) Retry(ctx context.Context, req executor.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	if err := validateInProcessRequest(req.SubWorkflowRequest); err != nil {
		return nil, err
	}
	if err := r.validateBuildDAG(req.DAG); err != nil {
		return nil, err
	}
	if req.StepName == "" {
		return nil, errStepNameNotSet
	}

	retryTarget, err := r.existingChildStatus(ctx, req.SubWorkflowRequest)
	if err != nil {
		return nil, err
	}

	dag, workspace, err := loadInProcessDAG(ctx, req.SubWorkflowRequest)
	if err != nil {
		return nil, err
	}
	defer workspace.cleanup()

	opts := rtagent.Options{
		RetryTarget:         retryTarget,
		StepRetry:           req.StepName,
		IncludeDownstream:   req.IncludeDownstream,
		BypassPreconditions: req.BypassPreconditions,
		TriggerType:         queue.ExecutionTriggerType(retryTarget),
		WorkDir:             r.givenWorkDir(req.SubWorkflowRequest, workspace),
	}
	if req.Workspace != nil {
		opts.WorkspaceSeed = &executor.WorkspaceSeed{
			Descriptor: req.Workspace.Descriptor,
			Archive:    req.Workspace.Archive,
		}
	}
	opts.StatusPusher, opts.NewAttemptID = r.pusherAfter(retryTarget)
	child, err := r.newAgent(ctx, req.SubWorkflowRequest, dag, opts)
	if err != nil {
		return nil, err
	}
	return r.runAgent(ctx, req.RunID, child)
}

func (r *Local) validateBuildDAG(dag *ir.DAG) error {
	if dag.Type == ir.TypeBuild && dispatch.IsRemoteWorkerID(r.workerID) {
		return dispatch.ErrBuildRequiresLocal
	}
	return nil
}

func (r *Local) existingChildRetryTarget(
	ctx context.Context,
	req executor.SubWorkflowRequest,
) (*ir.DAGRunStatus, error) {
	retryTarget, err := r.existingChildStatus(ctx, req)
	if err != nil {
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, errNoRunStateStore) {
			return nil, nil
		}
		return nil, err
	}
	return retryTarget, nil
}

func (r *Local) existingChildStatus(
	ctx context.Context,
	req executor.SubWorkflowRequest,
) (*ir.DAGRunStatus, error) {
	if r.childStatus != nil {
		status, err := r.childStatus(ctx, req.RootDAGRun, req.DAG.Name, req.RunID)
		if err != nil {
			return nil, fmt.Errorf("failed to read child workflow status: %w", err)
		}
		// The recorded directory is on the host that keeps the artifacts.
		status.ArchiveDir = ""
		return status, nil
	}
	if req.RootDAGRun.ID != "" && req.RunID != "" {
		status, err := r.dagRunMgr.FindSubDAGRunStatus(ctx, req.RootDAGRun, req.RunID)
		if err == nil {
			if status == nil {
				return nil, fmt.Errorf("failed to read child workflow status: status data is nil")
			}
			return status, nil
		}
		if !errors.Is(err, dagrun.ErrNoStatusData) && !errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
			return nil, fmt.Errorf("failed to find child workflow attempt: %w", err)
		}
	}

	runStateStore := r.runStateStoreFromContext(ctx)
	if runStateStore == nil {
		return nil, errNoRunStateStore
	}
	attempt, err := runStateStore.OpenChildAttempt(ctx, req.RootDAGRun, req.RunID)
	if err != nil {
		return nil, fmt.Errorf("failed to find child workflow attempt: %w", err)
	}
	retryTarget, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read child workflow status: %w", err)
	}
	if retryTarget == nil {
		return nil, fmt.Errorf("failed to read child workflow status: status data is nil")
	}
	return retryTarget, nil
}

// Cancel requests cancellation for a running in-process child workflow.
func (r *Local) Cancel(ctx context.Context, req executor.SubWorkflowCancelRequest) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	child := r.active[req.RunID]
	r.mu.Unlock()
	if child != nil {
		child.Signal(ctx, localCancelSignal(req.Intent))
		return nil
	}

	runStateStore := r.runStateStoreFromContext(ctx)
	if runStateStore == nil || req.RunID == "" || req.RootDAGRun.Zero() {
		return nil
	}
	attempt, err := runStateStore.OpenChildAttempt(ctx, req.RootDAGRun, req.RunID)
	if err != nil {
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
			return nil
		}
		return fmt.Errorf("failed to find child workflow attempt: %w", err)
	}
	return attempt.RequestCancel(ctx)
}

func (r *Local) newAgent(
	ctx context.Context,
	req executor.SubWorkflowRequest,
	dag *ir.DAG,
	opts rtagent.Options,
) (*rtagent.Agent, error) {
	rCtx := runctx.GetContext(ctx)
	logDir := r.dagRunLogDir
	if logDir == "" {
		logDir = rCtx.DAGRunLogDir
	}
	if logDir == "" {
		logDir = config.GetConfig(ctx).Paths.LogDir
	}
	artifactBaseDir := r.dagRunArtifactDir
	if artifactBaseDir == "" {
		artifactBaseDir = rCtx.DAGRunArtifactDir
	}
	if artifactBaseDir == "" {
		artifactBaseDir = config.GetConfig(ctx).Paths.ArtifactDir
	}
	// A run of a workflow test case moves its redirects into the case. Only
	// a real step starts a child there, so the child runs with the side
	// effects of a case with a real step, and keeps its artifacts in the
	// case's artifact directory.
	if rCtx.RedirectRoot.Dir != "" {
		opts.TestSideEffects = &rtagent.TestSideEffects{HasRealSteps: true}
		if child, ok := stepmock.ChildFor(ctx, runtime.GetEnv(ctx).Step.Name); ok && runtime.LifecycleHandler(ctx) == "" {
			opts.ExecutorOverride = child.Set
			opts.ConditionOverride = child.Set
			opts.SkipWaits = true
			opts.KeepWaits = child.KeepWaits
			opts.TestSideEffects.HasRealSteps = child.HasRealSteps
		}
		if dag.Artifacts != nil {
			dag.Artifacts.Dir = ""
		}
	}

	artifactDir, err := inProcessArtifactDir(ctx, dag, artifactBaseDir, req.RunID, opts.RetryTarget)
	if err != nil {
		return nil, err
	}
	toolEnvs, err := r.prepareDAGTools(ctx, rCtx, dag)
	if err != nil {
		return nil, err
	}

	opts.ParentDAGRun = req.ParentDAGRun
	opts.RootDAGRun = req.RootDAGRun
	opts.TriggerActor = req.TriggerActor
	opts.ParallelItem = req.ParallelItem
	opts.BoundNode = req.Node
	opts.TargetNodes = req.TargetNodes
	opts.NodeList = rCtx.NodeList
	opts.NodeSelector = rCtx.Nodes
	opts.HostKeys = rCtx.HostKeys
	if r.nodes != nil {
		opts.NodeSelector, opts.HostKeys = r.nodes(dag)
	}
	opts.ScheduleTime = req.ScheduleTime
	opts.ScheduleWindow = req.ScheduleWindow
	opts.CallPath = req.CallPath
	opts.RetryPath = req.RetryPath
	opts.ExtraEnvs = inProcessExtraEnvs(req)
	opts.ToolEnvs = toolEnvs
	opts.InheritedEnvs = inheritedEnvForLocalRunner(rCtx.InheritedEnvs())
	opts.WorkerID = r.workerID
	opts.SubWorkflowRunnerFactory = r.subWorkflowRunnerFactory
	opts.Commands = r.commands
	opts.RemoteDAGLoader = r.remoteDAGLoader
	opts.LogWriterFactory = r.logWriterFactory
	opts.RunStateStore = r.runStateStoreFromContext(ctx)
	opts.StateStore = r.stateStoreFromContext(ctx)
	opts.RecordingsDir = rCtx.RecordingsDir
	if r.dagScope != nil {
		scope, err := r.dagScope(ctx, req.ParentDAG.ChildFile(calledName(req), req.DAG))
		if err != nil {
			return nil, err
		}
		opts.StateStore, opts.RecordingsDir = scope.StateStore, scope.RecordingsDir
	}
	opts.MaterializationStore = rCtx.MaterializationStore
	// A child run keeps its chat steps' conversations in the root's run.
	opts.Conversations = rCtx.Conversations
	opts.NoReuse = rCtx.NoReuse
	opts.SecretStore = r.secretStore
	if r.secretResolver != nil {
		opts.SecretReferenceResolver = r.secretResolver(dag)
	}
	if r.connectionChecker != nil {
		opts.ConnectionChecker = r.connectionChecker(dag)
	}
	if r.newIdentitySource != nil {
		opts.IdentitySource = r.newIdentitySource(identity.Run{
			DAG: dag, ID: req.RunID, Root: req.RootDAGRun, Calls: req.CallPath.Calls,
		})
	}
	// A child of a test case run stays in the case. Only the parent's steps
	// can be real, so the child keeps no redirect at its configured path.
	opts.SecretValues = rCtx.SecretValues
	opts.ParentSecrets = req.ParentSecrets
	opts.RedirectRoot = runtime.RedirectRoot{Dir: rCtx.RedirectRoot.Dir}
	opts.ProfileStore = r.profileStore
	if r.profileResolver != nil {
		opts.ProfileResolver = r.profileResolver(dag)
	}
	opts.ProfileName = req.ProfileName
	opts.ServiceRegistry = r.serviceRegistry
	opts.DefaultExecMode = rCtx.DefaultExecMode
	opts.ArtifactDir = artifactDir
	opts.SkillsDir = rCtx.SkillsDir
	opts.SkillFiles = rCtx.SkillFiles
	opts.AgentRunOnWorker = rCtx.AgentRunOnWorker
	opts.DAGRunLogDir = logDir
	opts.DAGRunArtifactDir = artifactBaseDir
	opts.ArtifactFinalizer = r.artifactFinalizer

	logFile := ""
	if logDir != "" {
		logFile = filepath.Join(logDir, req.RunID+".log")
	}

	return rtagent.New(
		req.RunID,
		dag,
		logDir,
		logFile,
		r.dagRunMgr,
		r.dagRepository,
		opts,
	), nil
}

func (r *Local) prepareDAGTools(ctx context.Context, rCtx runctx.Context, dag *ir.DAG) ([]string, error) {
	cfg := config.GetConfig(ctx)
	workDir := ""
	if dag != nil {
		workDir = dag.WorkingDir
	}
	return dagutools.PrepareDAG(ctx, dag, r.installer, dagutools.InstallOptions{
		ToolsDir: cfg.Paths.ToolsDir,
		DataDir:  cfg.Paths.DataDir,
		WorkDir:  workDir,
	}, toolsBasePath(rCtx))
}

func (r *Local) runAgent(ctx context.Context, runID string, child *rtagent.Agent) (*ir.RunStatus, error) {
	r.mu.Lock()
	r.active[runID] = child
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.active, runID)
		r.mu.Unlock()
	}()

	// The child's steps count toward their own nodes; the parent step reads
	// the child's total from its status, so the parent's meter is hidden.
	runErr := child.Run(modelusage.WithMeter(ctx, nil))
	status := child.Status(ctx)
	result := statusToRunStatus(&status, runID)
	if runErr != nil {
		return result, runErr
	}
	return result, nil
}

func (r *Local) runStateStoreFromContext(ctx context.Context) runstate.Store {
	if r.runStateStore != nil {
		return r.runStateStore
	}
	return runctx.GetContext(ctx).RunStateStore
}

func (r *Local) stateStoreFromContext(ctx context.Context) dagrun.StateStore {
	if r.stateStore != nil {
		return r.stateStore
	}
	return runctx.GetContext(ctx).StateStore
}

func validateInProcessRequest(req executor.SubWorkflowRequest) error {
	if req.DAG == nil {
		return errMissingChildDAG
	}
	if req.RunID == "" {
		return errRunIDNotSet
	}
	if req.RootDAGRun.Zero() {
		return errRootRunNotSet
	}
	return nil
}

// loadInProcessDAG loads the child DAG and, when req carries a workspace, the
// workspace it was extracted to. The caller cleans up the workspace.
func loadInProcessDAG(
	ctx context.Context,
	req executor.SubWorkflowRequest,
) (*ir.DAG, localWorkspace, error) {
	var workspace localWorkspace
	workDir := req.WorkDir
	target := req.DAG.Location
	if req.Workspace != nil {
		var err error
		workspace, err = materializeLocalWorkspace(req)
		if err != nil {
			return nil, localWorkspace{}, err
		}
		workDir = workspace.dir
		// The DAG file of the workspace is that of the parent of an inline
		// child, whose location is a copy of its own definition.
		if !isInlineChild(req) {
			target = workspace.dagPath
		}
	}

	loadOpts := inProcessLoadOptions(ctx, req, workDir)
	var (
		dag *ir.DAG
		err error
	)
	switch {
	case target != "" && req.NodeStep != "" && len(req.DAG.YamlData) > 0:
		// The child of a step with nodes runs its parent's definition. On a
		// worker, the file at the parent's location may be that of another
		// DAG, the one whose files the workspace holds.
		dag, err = spec.LoadYAMLAt(ctx, req.DAG.YamlData, target, loadOpts...)
	case target != "":
		dag, err = spec.Load(ctx, target, loadOpts...)
	case len(req.DAG.YamlData) > 0 && req.DAG.SourceFile != "":
		// An in-memory definition, such as the pinned tool of an agent.run
		// step, keeps the file-relative defaults of the file it was written
		// at, without a read of that file.
		dag, err = spec.LoadYAMLAt(ctx, req.DAG.YamlData, req.DAG.SourceFile, loadOpts...)
	case len(req.DAG.YamlData) > 0:
		dag, err = spec.LoadYAML(ctx, req.DAG.YamlData, loadOpts...)
	default:
		err = errMissingDAGPath
	}
	if err == nil && req.NodeStep != "" {
		// The step may be a handler of the base config, which the load above
		// skips, so the child takes the handlers its parent runs.
		if req.ParentDAG != nil {
			dag.HandlerOn = req.ParentDAG.HandlerOn
		}
		dag, err = dag.NodeStepChild(req.NodeStep)
	}
	if err != nil {
		workspace.cleanup()
		return nil, localWorkspace{}, fmt.Errorf("failed to load child workflow DAG: %w", err)
	}
	// Build paths remain anchored to the authored definition when a local
	// child is reloaded from a temporary copy.
	if req.DAG.Type == ir.TypeBuild &&
		!req.DAG.WorkingDirExplicit &&
		!dag.WorkingDirExplicit &&
		req.DAG.WorkingDir != "" {
		dag.WorkingDir = req.DAG.WorkingDir
	}
	dag.SourceFile = req.DAG.SourceFile
	spec.KeepIdentityFile(dag, req.DAG)
	// A DAG of the parent's file runs from a copy that writes the other DAGs
	// anew, and the coordinator knows them by the text of the file.
	if isInlineChild(req) {
		for name, local := range dag.LocalDAGs {
			if original := req.ParentDAG.LocalDAGs[name]; original != nil {
				local.YamlData = original.YamlData
			}
		}
	}
	return dag, workspace, nil
}

// givenWorkDir returns the directory that the child run must use, or "" for
// the run's own. An inline child that this process records uses its own, which
// keeps what its steps wrote for the next attempt. Its workspace then has only
// what is read before the run has a directory, such as env and secret files.
//
// An action ships its whole folder, which its inline children only borrow.
func (r *Local) givenWorkDir(req executor.SubWorkflowRequest, workspace localWorkspace) string {
	isAction := req.Workspace != nil && req.Workspace.Descriptor.OriginalRef != ""
	if r.dagRunRepository != nil && isInlineChild(req) && !isAction {
		return ""
	}
	return workspace.dir
}

// isInlineChild reports whether the child is a DAG of its parent's file.
func isInlineChild(req executor.SubWorkflowRequest) bool {
	return req.ParentDAG != nil && req.ParentDAG.LocalDAGs[calledName(req)] != nil
}

// calledName returns the name by which the parent called the child, or ""
// when no name found it.
func calledName(req executor.SubWorkflowRequest) string {
	calls := req.CallPath.Calls
	if len(calls) == 0 {
		return ""
	}
	return calls[len(calls)-1].Name
}

func inProcessLoadOptions(
	ctx context.Context,
	req executor.SubWorkflowRequest,
	workDir string,
) []spec.LoadOption {
	cfg := config.GetConfig(ctx)
	// The child keeps the skills of the DAG it was resolved to, so the load
	// reads no skills directory.
	loadOpts := []spec.LoadOption{
		spec.WithName(req.DAG.Name),
		spec.WithSkipBaseHandlers(),
		spec.WithSkills(childSkills(req)),
	}
	if req.DAG.SourceFile != "" {
		loadOpts = append(loadOpts, spec.WithSourceFile(req.DAG.SourceFile))
	}
	// Params are always applied so that a child started without params still
	// enforces its required params. A command step's child is the parent's
	// definition, so it takes the parent run's param values.
	params := req.Params
	if req.NodeStep != "" && req.ParentDAG != nil {
		params = strings.Join(spec.QuoteRuntimeParams(req.ParentDAG.Params, req.ParentDAG.ParamDefs), " ")
	}
	loadOpts = append(loadOpts, spec.WithParams(params))
	if req.Workspace != nil && workDir != "" {
		loadOpts = append(loadOpts, spec.WithDefaultWorkingDir(workDir))
	}

	if baseConfig := subWorkflowBaseConfig(req); len(baseConfig) > 0 {
		loadOpts = append(loadOpts, spec.WithBaseConfigContent(baseConfig))
	} else if req.Workspace == nil && cfg != nil {
		if baseConfig := runBaseConfig(ctx, cfg); baseConfig != "" {
			loadOpts = append(loadOpts, spec.WithBaseConfig(baseConfig))
		}
	}
	return loadOpts
}

// runBaseConfig returns the base config file of the namespace of the run that
// ctx carries, so a child gets its caller's namespace's base config, or "" when
// none applies.
func runBaseConfig(ctx context.Context, cfg *config.Config) string {
	// The name of a running namespace always places a DAG directory.
	baseConfig, _ := cfg.NamespaceBaseConfig(runNamespace(ctx))
	return baseConfig
}

// inProcessExtraEnvs returns the execution-scoped values a local child run
// receives on top of its own declarations: the pass_env values the step opted
// to share plus run-control markers. The parent run scope reaches the child
// separately through Options.InheritedEnvs, where it sits below the child's
// own params and declarations.
func inProcessExtraEnvs(req executor.SubWorkflowRequest) []string {
	var envs []string
	envs = append(envs, req.PassedEnv...)
	if req.ParallelItem != "" {
		envs = append(envs, ir.ParallelItemVariable+"="+req.ParallelItem)
	}
	if req.ExternalStepRetry {
		envs = append(envs, runenv.EnvKeyExternalStepRetry+"=1")
	}
	return envs
}

func inProcessArtifactDir(ctx context.Context, dag *ir.DAG, baseDir, runID string, retryTarget *ir.DAGRunStatus) (string, error) {
	if retryTarget != nil && retryTarget.ArchiveDir != "" {
		return retryTarget.ArchiveDir, nil
	}
	if dag == nil || !dag.ArtifactsEnabled() {
		return "", nil
	}

	dagArtifactDir := ""
	if dag.Artifacts != nil {
		dagArtifactDir = dag.Artifacts.Dir
	}

	dir, err := artifactpath.NewRunDir(ctx, baseDir, dagArtifactDir, dag.Name, runID, time.Now())
	if err != nil {
		return "", fmt.Errorf("failed to generate child workflow artifact directory: %w", err)
	}
	return dir, nil
}
