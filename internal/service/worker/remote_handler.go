// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/profile"
	"github.com/dagucloud/dagu/v3/internal/proto/convert"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	rtagent "github.com/dagucloud/dagu/v3/internal/runtime/agent"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v3/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v3/internal/secret"
	"github.com/dagucloud/dagu/v3/internal/secret/providers"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/service/worker/coordreport"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	"github.com/dagucloud/dagu/v3/internal/spec"
	dagutools "github.com/dagucloud/dagu/v3/internal/tools"
	daguaqua "github.com/dagucloud/dagu/v3/internal/tools/aqua"
	"github.com/dagucloud/dagu/v3/internal/workspace"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

var _ TaskHandler = (*remoteTaskHandler)(nil)

// errWorkerEnqueue fails a dag.enqueue step on a worker, which has no
// control-plane queue to admit the child run into.
var errWorkerEnqueue = errors.New("dag.enqueue is not supported on distributed workers")

func refuseWorkerEnqueue(context.Context, string) (coordinator.EnqueueStores, error) {
	return coordinator.EnqueueStores{}, errWorkerEnqueue
}

// RemoteTaskHandlerConfig contains configuration for the remote task handler
type RemoteTaskHandlerConfig struct {
	// WorkerID is the identifier of this worker
	WorkerID string
	// CoordinatorClient is the coordinator client with load balancing support
	CoordinatorClient coordinator.Client
	// DAGRepository provides access to DAG definitions.
	DAGRepository *persis.DAGRepository
	// DAGRunMgr is the manager for DAG runs
	DAGRunMgr runtime.Manager
	// StateStore is the persistent state store shared across DAG runs.
	StateStore dagrun.StateStore
	// ServiceRegistry is the service registry
	ServiceRegistry serviceregistry.ServiceRegistry
	// PeerConfig is the peer configuration
	PeerConfig config.Peer
	// Config is the main application configuration
	Config *config.Config
	// SecretStore resolves Dagu-managed secrets during execution.
	SecretStore secret.Store
	// ProfileStore resolves profile values during execution.
	ProfileStore profile.Store
	// NamespaceRegistry is the namespace registry of this host, which holds
	// the namespaces of the server when the worker shares its data
	// directory.
	NamespaceRegistry namespace.Registry
}

type runtimeStores struct {
	SecretStore  secret.Store
	ProfileStore profile.Store
}

// NewRemoteTaskHandler creates a new TaskHandler that runs tasks in-process
// with status pushing and log streaming to the coordinator.
func NewRemoteTaskHandler(cfg RemoteTaskHandlerConfig) TaskHandler {
	if cfg.Config == nil {
		cfg.Config = &config.Config{}
	}
	stateClient, _ := cfg.CoordinatorClient.(coordinator.StateClient)
	stateStore := cfg.StateStore
	if stateStore == nil {
		stateStore = coordinator.NewStateStoreClient(stateClient, coordinator.WorkerAttempt{})
	}
	return &remoteTaskHandler{
		workerID:          cfg.WorkerID,
		coordinatorClient: cfg.CoordinatorClient,
		stateClient:       stateClient,
		dagRepository:     cfg.DAGRepository,
		dagRunMgr:         cfg.DAGRunMgr,
		stateStore:        stateStore,
		serviceRegistry:   cfg.ServiceRegistry,
		peerConfig:        cfg.PeerConfig,
		config:            cfg.Config,
		runtimeStores: runtimeStores{
			SecretStore:  cfg.SecretStore,
			ProfileStore: cfg.ProfileStore,
		},
		namespaceRegistry: cfg.NamespaceRegistry,
	}
}

type remoteTaskHandler struct {
	workerID          string
	coordinatorClient coordinator.Client
	stateClient       coordinator.StateClient
	// namespace is the namespace whose task the handler runs, and attempt the
	// task's attempt while that is another than the default namespace's own
	// DAGs.
	namespace       dispatch.NamespaceScope
	attempt         coordinator.WorkerAttempt
	dagRepository   *persis.DAGRepository
	dagRunMgr       runtime.Manager
	stateStore      dagrun.StateStore
	serviceRegistry serviceregistry.ServiceRegistry
	peerConfig      config.Peer
	config          *config.Config
	runtimeStores   runtimeStores
	// namespaceRegistry is the namespace registry of this host.
	namespaceRegistry namespace.Registry
}

// Handle executes a task in-process with remote status/log streaming
func (h *remoteTaskHandler) Handle(ctx context.Context, task *coordinatorv1.Task) error {
	h = h.inNamespace(task)
	name, alias := task.NamespaceName, ""
	if h.namespace.ID != "" {
		// Older coordinators sent only the ID. No namespace name contains @.
		alias = namespaceDirPrefix + h.namespace.ID
		if name == "" {
			name, alias = alias, ""
		}
	}
	ctx = runtime.WithWorkerSessionScope(ctx, name, alias, h.namespace.Library)
	// The sandboxes of the run are those of its namespace on the server,
	// which the coordinator names, not those of the worker's own runs.
	ctx = sandboxstep.WithNamespace(ctx, h.namespace.ID, task.NamespaceName, h.namespaceRegistry)
	logger.Info(ctx, "Executing remote task",
		slog.String("operation", task.Operation.String()),
		tag.Target(task.Target),
		tag.RunID(task.DagRunId),
		slog.String("root-dag-run-id", task.RootDagRunId),
		slog.String("parent-dag-run-id", task.ParentDagRunId))

	switch task.Operation {
	case coordinatorv1.Operation_OPERATION_START:
		return h.handleStart(ctx, task, false)

	case coordinatorv1.Operation_OPERATION_RETRY:
		return h.handleRetry(ctx, task)

	case coordinatorv1.Operation_OPERATION_UNSPECIFIED:
		return fmt.Errorf("unsupported operation: unspecified")

	default:
		return fmt.Errorf("unsupported operation: %v", task.Operation)
	}
}

// inNamespace returns h, or a copy of h for task when it is a task of another
// namespace than the default namespace's own DAGs. Each call of the copy's runs
// addresses that namespace and names the task's attempt. The worker's own DAG
// directories, base config, secrets, and profiles serve the default
// namespace's tasks alone.
func (h *remoteTaskHandler) inNamespace(task *coordinatorv1.Task) *remoteTaskHandler {
	scope := convert.ProtoToNamespaceScope(task.GetNamespace())
	if scope == (dispatch.NamespaceScope{}) {
		return h
	}
	scoped := *h
	scoped.namespace = scope
	scoped.attempt = coordinator.WorkerAttempt{
		WorkerID: h.workerID, AttemptKey: task.AttemptKey, AttemptID: task.AttemptId, Namespace: scope,
	}
	scoped.stateStore = coordinator.NewStateStoreClient(h.stateClient, scoped.attempt)
	if !scoped.ownsLocalFiles() {
		scoped.dagRepository = nil
		scoped.runtimeStores = runtimeStores{}
	}
	return &scoped
}

// runClient returns the client for the calls of the task's run that address
// its namespace: it dispatches, reports, and reads runs and DAGs there.
func (h *remoteTaskHandler) runClient() coordinator.Client {
	return coordinator.InAttempt(h.coordinatorClient, h.attempt)
}

// Prefixes of the directory of another namespace's runs, before its ID.
const (
	namespaceDirPrefix = "@namespace-"
	// legacyNamespaceDirPrefix is the prefix a release with projects used.
	legacyNamespaceDirPrefix = "@project-"
)

// libraryDirName is the directory, in that of a namespace, of the runs of
// its library DAGs.
const libraryDirName = "@library"

// namespaceDir returns the directory below root that keeps the files of the
// task's runs. A migrated namespace shares the default namespace's run IDs, so
// another namespace's runs get a directory of their own, whose name holds an
// @, which no run ID or DAG name does. A directory that a release with
// projects made stays in use until it is renamed.
func (h *remoteTaskHandler) namespaceDir(root string) string {
	if root == "" {
		return root
	}
	if h.namespace.ID != "" {
		dir := filepath.Join(root, namespaceDirPrefix+h.namespace.ID)
		legacy := filepath.Join(root, legacyNamespaceDirPrefix+h.namespace.ID)
		if !fileutil.FileExists(dir) && fileutil.IsDir(legacy) {
			dir = legacy
		}
		root = dir
	}
	if h.namespace.Library {
		root = filepath.Join(root, libraryDirName)
	}
	return root
}

// ownsLocalFiles reports whether the worker's own DAG directories, base
// config, secrets, and profiles serve the task: they serve the default
// namespace's tasks alone.
func (h *remoteTaskHandler) ownsLocalFiles() bool {
	return h.namespace.ID == ""
}

func (h *remoteTaskHandler) handleStart(ctx context.Context, task *coordinatorv1.Task, queuedRun bool) error {
	root := ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
	parent := ir.DAGRunRef{Name: task.ParentDagRunName, ID: task.ParentDagRunId}
	owner, err := taskOwner(task)
	if err != nil {
		return fmt.Errorf("invalid task owner coordinator metadata: %w", err)
	}
	run := remoteRun{
		task:        task,
		root:        root,
		parent:      parent,
		owner:       owner,
		queued:      queuedRun,
		profileName: task.ProfileName,
	}

	loaded, err := h.loadDAG(ctx, task)
	if err != nil {
		h.reportTaskLoadFailure(ctx, run, err)
		return fmt.Errorf("failed to load DAG: %w", err)
	}
	if loaded.cleanup != nil {
		defer loaded.cleanup()
	}
	dag := loaded.dag
	run.workspaceSeed = loaded.workspaceSeed
	run.workspaceRunDir = loaded.runDir

	run.handlers = h.createRemoteHandlers(run, dag.Name)
	err = h.executeDAGRun(ctx, dag, run)
	var initErr *taskInitError
	if errors.As(err, &initErr) && !initErr.reported {
		h.reportFailedStart(ctx, dag, run, initErr.err)
	}
	return err
}

func (h *remoteTaskHandler) handleRetry(ctx context.Context, task *coordinatorv1.Task) error {
	root := ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
	parent := ir.DAGRunRef{Name: task.ParentDagRunName, ID: task.ParentDagRunId}
	owner, err := taskOwner(task)
	if err != nil {
		return fmt.Errorf("invalid task owner coordinator metadata: %w", err)
	}

	if task.PreviousStatus == nil {
		return fmt.Errorf("retry requires previous_status in task")
	}

	status, convErr := convert.ProtoToDAGRunStatus(task.PreviousStatus)
	if convErr != nil {
		return fmt.Errorf("failed to convert previous status: %w", convErr)
	}
	retryPath, err := dagrun.ParseRetryPath(task.RetryPath)
	if err != nil {
		return fmt.Errorf("invalid retry path: %w", err)
	}
	retryPath.Live, retryPath.Actor = task.LiveRetry, task.LiveRetryActor
	profileName := retryTaskProfileName(status)
	run := remoteRun{
		task:        task,
		root:        root,
		parent:      parent,
		owner:       owner,
		profileName: profileName,
		retry: &retryConfig{
			target:              status,
			stepName:            task.Step,
			includeDownstream:   task.IncludeDownstream,
			bypassPreconditions: task.BypassPreconditions,
			triggerType:         queue.ExecutionTriggerType(status),
			retryPath:           retryPath,
		},
	}
	logger.Info(ctx, "Using previous status from task for retry",
		tag.RunID(task.DagRunId),
		slog.Int("nodes", len(status.Nodes)))

	loaded, err := h.loadDAG(ctx, task)
	if err != nil {
		h.reportTaskLoadFailure(ctx, run, err)
		return fmt.Errorf("failed to load DAG: %w", err)
	}
	if loaded.cleanup != nil {
		defer loaded.cleanup()
	}
	dag := loaded.dag
	run.workspaceSeed = loaded.workspaceSeed
	run.workspaceRunDir = loaded.runDir

	run.handlers = h.createRemoteHandlers(run, dag.Name)
	err = h.executeDAGRun(ctx, dag, run)
	var initErr *taskInitError
	if errors.As(err, &initErr) && !initErr.reported {
		h.reportFailedStart(ctx, dag, run, initErr.err)
	}
	return err
}

func retryTaskProfileName(status *ir.DAGRunStatus) string {
	if status == nil {
		return ""
	}
	return status.ProfileName
}

func (h *remoteTaskHandler) reportTaskLoadFailure(ctx context.Context, run remoteRun, loadErr error) {
	run.handlers.status = coordreport.NewTaskStatusPusher(h.runClient(), h.workerID, run.task, run.owner)
	h.reportFailedStart(ctx, nil, run, loadErr)
}

// reportFailedStart reports that the run of dag failed with err before its
// first step. dag is nil when the worker could not load it, and the
// coordinator then records the params it started the run with.
func (h *remoteTaskHandler) reportFailedStart(ctx context.Context, dag *ir.DAG, run remoteRun, err error) {
	task := run.task
	logger.Warn(ctx, "Failed to start DAG run on worker",
		tag.Target(task.Target),
		tag.RunID(task.DagRunId),
		tag.Error(err),
	)
	status := ir.DAGRunStatus{
		Root:         run.root,
		Parent:       run.parent,
		Name:         task.Target,
		DAGRunID:     task.DagRunId,
		AttemptID:    task.AttemptId,
		Status:       ir.Failed,
		FinishedAt:   stringutil.FormatTime(time.Now()),
		Error:        failedStartMessage(task.Target, err),
		Params:       task.Params,
		ParallelItem: task.ParallelItem,
		ProfileName:  run.profileName,
		DefinitionID: task.DefinitionId,
		TriggerActor: task.TriggerActor,
		TriggerType:  run.triggerType(),
		TargetNodes:  run.targetNodes(),
		NodeList:     run.nodeList(),
		// The run ended before any step could use a model.
		ModelUsageRecorded: true,
	}
	if dag != nil {
		initial := ir.InitialStatus(dag)
		status.Params, status.ParamsList = initial.Params, initial.ParamsList
	}
	if err := run.handlers.status.Push(ctx, status); err != nil {
		logger.Warn(ctx, "Failed to report the failed DAG run",
			tag.Target(task.Target),
			tag.RunID(task.DagRunId),
			tag.Error(err),
		)
	}
}

// failedStartMessage returns the message of err, which kept the run of target
// from starting, without the path of the file that the worker loaded it from.
func failedStartMessage(target string, err error) string {
	message := err.Error()
	rest, ok := strings.CutPrefix(message, "failed to load DAG from ")
	if !ok {
		return message
	}

	if _, reason, ok := strings.Cut(rest, ": "); ok {
		return fmt.Sprintf("failed to load DAG %q: %s", target, reason)
	}

	return fmt.Sprintf("failed to load DAG %q", target)
}

// retryConfig holds retry-specific configuration
type retryConfig struct {
	target              *ir.DAGRunStatus
	stepName            string
	includeDownstream   bool
	bypassPreconditions bool
	triggerType         ir.TriggerType
	retryPath           dagrun.RetryPath
}

type runHandlers struct {
	status    runtime.StatusPusher
	logs      runtime.SchedulerLogStreamer
	artifacts runtime.ArtifactFinalizer
}

type remoteRun struct {
	task          *coordinatorv1.Task
	root          ir.DAGRunRef
	parent        ir.DAGRunRef
	owner         serviceregistry.HostInfo
	handlers      runHandlers
	queued        bool
	retry         *retryConfig
	profileName   string
	workspaceSeed *runtimeexec.WorkspaceSeed
	// workspaceRunDir is the folder that holds the workspace of
	// workspaceSeed.
	workspaceRunDir string
}

// triggerType is how the run was started: a retry carries the queued run's type.
func (r remoteRun) triggerType() ir.TriggerType {
	if r.retry != nil {
		return r.retry.triggerType
	}
	return ir.ParseTriggerType(r.task.TriggerType)
}

// targetNodes is the run's node list: the task's, or for a retry from a
// dispatcher that sent none, the list of the run it retries.
func (r remoteRun) targetNodes() []string {
	if len(r.task.TargetNodes) == 0 && r.retry != nil && r.retry.target != nil {
		return r.retry.target.TargetNodes
	}
	return r.task.TargetNodes
}

// nodeList is the record of the node list a retry continues, so a failure
// before the run starts keeps it.
func (r remoteRun) nodeList() *ir.NodeListRecord {
	if r.retry == nil || r.retry.target == nil {
		return nil
	}
	return r.retry.target.NodeList
}

type taskInitError struct {
	err      error
	reported bool
}

func (e *taskInitError) Error() string {
	return e.err.Error()
}

func (e *taskInitError) Unwrap() error {
	return e.err
}

func newTaskInitError(err error) error {
	if err == nil {
		return nil
	}
	return &taskInitError{err: err}
}

func newReportedTaskInitError(err error) error {
	if err == nil {
		return nil
	}
	return &taskInitError{err: err, reported: true}
}

func taskExtraEnvs(task *coordinatorv1.Task) []string {
	if task == nil {
		return nil
	}
	// Values passed by the parent step are applied first so run-managed
	// transport values keep precedence.
	envs := append([]string(nil), task.PassedEnvs...)
	if task.ExternalStepRetry {
		envs = append(envs, runenv.EnvKeyExternalStepRetry+"=1")
	}
	if task.ParallelItem != "" {
		envs = append(envs, ir.ParallelItemVariable+"="+task.ParallelItem)
	}
	return envs
}

// createRemoteHandlers creates the remote status, log, and artifact transport handlers.
func (h *remoteTaskHandler) createRemoteHandlers(run remoteRun, dagName string) runHandlers {
	task := run.task
	statusPusher := coordreport.NewTaskStatusPusher(h.runClient(), h.workerID, task, run.owner)
	reporter := newRemoteRunReporter(
		h.runClient(),
		h.workerID,
		remoteRunMetadata{
			dagRunID:  task.DagRunId,
			dagName:   dagName,
			attemptID: task.AttemptId,
			claimKey:  task.AttemptKey,
			root:      run.root,
		},
		run.owner,
	)
	return runHandlers{
		status:    statusPusher,
		logs:      reporter,
		artifacts: reporter,
	}
}

type loadedTaskDAG struct {
	dag           *ir.DAG
	workspaceSeed *runtimeexec.WorkspaceSeed
	// runDir is the folder that holds the workspace of workspaceSeed.
	runDir  string
	cleanup func()
}

// loadDAG loads the DAG a task runs. The child of a command step with nodes
// runs that step alone.
func (h *remoteTaskHandler) loadDAG(ctx context.Context, task *coordinatorv1.Task) (*loadedTaskDAG, error) {
	loaded, err := h.loadTaskDAG(ctx, task)
	if err != nil {
		return nil, err
	}
	if err := lostNodeStepError(task, loaded.dag); err != nil {
		loaded.cleanup()
		return nil, err
	}
	if task.NodeStep == "" {
		return loaded, nil
	}
	child, err := loaded.dag.NodeStepChild(task.NodeStep)
	if err != nil {
		loaded.cleanup()
		return nil, fmt.Errorf("failed to load DAG: %w", err)
	}
	loaded.dag = child
	return loaded, nil
}

// lostNodeStepError refuses the child of a command step with nodes whose
// task lost its node step, as a coordinator without the field drops it, so
// the parent's whole definition never runs unbound on a worker. Such a task
// names its parent's DAG as its target and a worker to run on.
func lostNodeStepError(task *coordinatorv1.Task, dag *ir.DAG) error {
	if task.NodeStep != "" || task.TargetWorkerId == "" || task.ParentDagRunName == "" || task.Target != task.ParentDagRunName {
		return nil
	}
	runsOnNodes := func(step *ir.Step) bool { return step != nil && step.Nodes != nil && step.SubDAG == nil }
	handlers := []*ir.Step{dag.HandlerOn.Init, dag.HandlerOn.Failure, dag.HandlerOn.Success, dag.HandlerOn.Abort, dag.HandlerOn.Exit, dag.HandlerOn.Wait}
	if slices.ContainsFunc(dag.Steps, func(step ir.Step) bool { return runsOnNodes(&step) }) || slices.ContainsFunc(handlers, runsOnNodes) {
		return fmt.Errorf("the task runs DAG %q, its parent's, on worker %q without the step it runs on a node; the coordinator may predate worker nodes, so upgrade it", task.Target, task.TargetWorkerId)
	}
	return nil
}

func (h *remoteTaskHandler) loadTaskDAG(ctx context.Context, task *coordinatorv1.Task) (*loadedTaskDAG, error) {
	if _, ok, err := taskWorkspaceDescriptor(task); err != nil {
		return nil, err
	} else if ok {
		return h.loadWorkspaceDAG(ctx, task)
	}

	logger.Info(ctx, "Creating temporary DAG file from definition",
		tag.DAG(task.Target),
		tag.Size(len(task.Definition)))

	tempFile, err := fileutil.CreateTempDAGFile("worker-dags", task.Target, []byte(task.Definition))
	if err != nil {
		return nil, fmt.Errorf("failed to create temp DAG file: %w", err)
	}
	cleanupFunc := func() {
		if err := os.Remove(tempFile); err != nil && !os.IsNotExist(err) {
			logger.Errorf(ctx, "Failed to remove temp DAG file: %v", err)
		}
	}

	// Remote tasks load the DAG definition received from the coordinator.
	// Local DAG directories are outside the task payload boundary, so the
	// steps take the skills that the task carries.
	loadOpts := []spec.LoadOption{
		spec.WithName(task.Target), // Use original DAG name, not temp file path
		spec.WithSkills(convert.SkillsFromTask(task)),
	}
	if task.SourceFile != "" {
		loadOpts = append(loadOpts, spec.WithSourceFile(task.SourceFile))
	}

	// Use embedded base config from the task if available (distributed mode).
	// Fall back to local base config path if the task doesn't include one.
	if task.BaseConfig != "" {
		loadOpts = append(loadOpts, spec.WithBaseConfigContent([]byte(task.BaseConfig)))
	} else if h.ownsLocalFiles() {
		loadOpts = append(loadOpts, spec.WithBaseConfig(h.config.Paths.BaseConfig))
	}

	params, err := taskLoadParams(task)
	if err != nil {
		cleanupFunc()
		return nil, err
	}
	loadOpts = append(loadOpts, spec.WithParams(params), spec.WithQueue(task.QueueName))

	dag, err := spec.Load(ctx, tempFile, loadOpts...)
	if err != nil {
		cleanupFunc()
		return nil, fmt.Errorf("failed to load DAG from %s: %w", tempFile, err)
	}
	dag.SourceFile = task.SourceFile

	return &loadedTaskDAG{dag: dag, cleanup: cleanupFunc}, nil
}

func (h *remoteTaskHandler) loadWorkspaceDAG(ctx context.Context, task *coordinatorv1.Task) (*loadedTaskDAG, error) {
	client, ok := h.coordinatorClient.(workspacebundle.Client)
	if !ok {
		return nil, fmt.Errorf("coordinator client does not support workspace bundles")
	}

	runDir, err := remoteWorkspaceRunDir(task)
	if err != nil {
		return nil, fmt.Errorf("create task workspace: %w", err)
	}
	cleanupFunc := func() {
		if err := os.RemoveAll(runDir); err != nil {
			logger.Warn(ctx, "Failed to remove task workspace",
				slog.String("path", runDir),
				tag.Error(err))
		}
	}
	workspace, err := materializeTaskWorkspace(ctx, task, client, taskWorkspaceDir(runDir))
	if err != nil {
		cleanupFunc()
		return nil, err
	}

	loadOpts := []spec.LoadOption{
		spec.WithName(task.Target),
		spec.WithDefaultWorkingDir(workspace.dir),
		spec.WithSkills(convert.SkillsFromTask(task)),
	}
	if task.BaseConfig != "" {
		loadOpts = append(loadOpts, spec.WithBaseConfigContent([]byte(task.BaseConfig)))
	}
	params, err := taskLoadParams(task)
	if err != nil {
		cleanupFunc()
		return nil, err
	}
	loadOpts = append(loadOpts, spec.WithParams(params), spec.WithQueue(task.QueueName))

	// The DAG file of the workspace is that of the run whose files it holds,
	// which for an inline child DAG is its parent, so the task's own definition
	// takes the params.
	dag, err := spec.LoadYAMLAt(ctx, []byte(task.Definition), workspace.dagFile, loadOpts...)
	if err != nil {
		cleanupFunc()
		return nil, fmt.Errorf("failed to load DAG from workspace: %w", explainMissingSchema(err, workspace.desc))
	}
	dag.SourceFile = task.SourceFile

	logger.Info(ctx, "Materialized task workspace",
		tag.Target(task.Target),
		tag.File(workspace.dagFile),
		slog.String("workspace", workspace.dir),
		slog.String("digest", workspace.desc.Digest))

	return &loadedTaskDAG{
		dag: dag,
		workspaceSeed: &runtimeexec.WorkspaceSeed{
			Descriptor: workspace.desc,
			Archive:    workspace.archive,
		},
		runDir:  runDir,
		cleanup: cleanupFunc,
	}, nil
}

// agentEnv holds temporary directories and cleanup function for agent execution.
type agentEnv struct {
	logDir      string
	logFile     string
	artifactDir string
	cleanup     func()
}

// stagingPrefix names a staging directory after the run it serves, trimmed so
// the random suffix MkdirTemp appends stays within a path segment.
func stagingPrefix(dagRunID string) string {
	const maxPrefixLen = 29
	if len(dagRunID) > maxPrefixLen {
		dagRunID = dagRunID[:maxPrefixLen]
	}
	return dagRunID + "-"
}

// createAgentEnv creates temporary directories for agent execution.
// The cleanup function must be called after execution completes.
//
// The directories are unique, since cleanup removes them. Their paths include the
// worker, as workers can share a host. The run ID is not enough: two DAGs can have
// runs with the same ID, and the worker tracks tasks by attempt, so two attempts of
// one run can execute here at once.
func (h *remoteTaskHandler) createAgentEnv(ctx context.Context, dag *ir.DAG, dagRunID string) (*agentEnv, error) {
	logRoot := h.namespaceDir(filepath.Join(os.TempDir(), "dagu", "worker-logs", h.workerID))
	if err := os.MkdirAll(logRoot, 0o750); err != nil {
		return nil, fmt.Errorf("failed to create log directory: %w", err)
	}
	logDir, err := os.MkdirTemp(logRoot, stagingPrefix(dagRunID))
	if err != nil {
		return nil, fmt.Errorf("failed to create log directory: %w", err)
	}

	// Staging only. The coordinator assigns the durable path when it persists
	// the reported status, so this name never needs to match the server tree.
	artifactDir := ""
	if dag != nil && dag.ArtifactsEnabled() {
		stagingRoot := filepath.Join(os.TempDir(), "dagu", "worker-artifacts", h.workerID)
		if err := os.MkdirAll(stagingRoot, 0o750); err != nil {
			return nil, fmt.Errorf("failed to create artifact directory: %w", err)
		}
		dir, err := os.MkdirTemp(stagingRoot, stagingPrefix(dagRunID))
		if err != nil {
			return nil, fmt.Errorf("failed to create artifact directory: %w", err)
		}
		artifactDir = dir
	}

	return &agentEnv{
		logDir:      logDir,
		logFile:     filepath.Join(logDir, "scheduler.log"),
		artifactDir: artifactDir,
		cleanup: func() {
			if err := os.RemoveAll(logDir); err != nil {
				logger.Warn(ctx, "Failed to cleanup temp log directory",
					slog.String("path", logDir),
					tag.Error(err))
			}
			if artifactDir != "" {
				if err := os.RemoveAll(artifactDir); err != nil {
					logger.Warn(ctx, "Failed to cleanup temp artifact directory",
						slog.String("path", artifactDir),
						tag.Error(err))
				}
			}
		},
	}, nil
}

func (h *remoteTaskHandler) executeDAGRun(
	ctx context.Context,
	dag *ir.DAG,
	run remoteRun,
) error {
	if dag != nil && dag.Type == ir.TypeBuild {
		return newTaskInitError(dispatch.ErrBuildRequiresLocal)
	}
	task := run.task
	dagRunID := task.DagRunId
	attemptID := task.AttemptId
	statusPusher := run.handlers.status
	logStreamer := run.handlers.logs
	artifactUploader := run.handlers.artifacts

	// Create temporary directory for local operations
	env, err := h.createAgentEnv(ctx, dag, dagRunID)
	if err != nil {
		return newTaskInitError(err)
	}
	defer env.cleanup()
	recordings, namespaceData, err := h.runDirs(ctx, task.NamespaceName)
	if err != nil {
		return newTaskInitError(err)
	}

	// Open scheduler log file for writing
	logFile, err := os.OpenFile(env.logFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return newTaskInitError(fmt.Errorf("failed to create scheduler log file: %w", err))
	}
	defer func() {
		if closeErr := logFile.Close(); closeErr != nil {
			logger.Warn(ctx, "Failed to close scheduler log file", tag.Error(closeErr))
		}
	}()

	var schedulerFinalizer schedulerLogStatusFinalizer
	if reporter, ok := logStreamer.(*remoteRunReporter); ok {
		if reporter.EnableSchedulerFinalizer(env.logFile) != nil {
			schedulerFinalizer = reporter
			if statusPusher != nil {
				statusPusher = &finalSchedulerLogStatusPusher{
					pusher:    statusPusher,
					finalizer: reporter,
				}
			}
		}
	}

	// Create a scheduler log writer. Remote reporters close it before terminal
	// status so buffered scheduler chunks and the final marker reach coordinator.
	var logWriter io.Writer = logFile
	var streamingWriter io.WriteCloser
	if logStreamer != nil {
		streamingWriter = logStreamer.NewSchedulerLogWriter(ctx, logFile)
		defer func() {
			closeCtx, cancel := schedulerLogCloseContext(ctx, remoteSchedulerLogFinalizeTimeout)
			defer cancel()
			if closeErr := closeSchedulerLogWriter(closeCtx, streamingWriter); closeErr != nil {
				logger.Warn(ctx, "Failed to close scheduler log streamer", tag.Error(closeErr))
			}
		}()
		logWriter = streamingWriter
	}

	// Configure logger to use the streaming writer
	ctx = logger.WithLogger(ctx, logger.NewLogger(logger.WithWriter(logWriter), logger.WithConsoleFrom(ctx)))

	runtimeStores := h.runtimeStores
	profileResolver := func(current *ir.DAG) profile.RuntimeResolver {
		return h.profileResolver(current, run.owner, coordinator.RuntimeProfileRun{
			WorkerID: h.workerID, AttemptKey: task.AttemptKey, AttemptID: attemptID, Namespace: h.namespace,
		})
	}
	secretResolver := func(current *ir.DAG) providers.ReferenceResolver {
		return h.secretReferenceResolver(current, run.owner, coordinator.WorkerAttempt{
			WorkerID: h.workerID, AttemptKey: task.AttemptKey, AttemptID: attemptID, Namespace: h.namespace,
		})
	}
	// child marks a child DAG that runs in this process, not dispatched on
	// its own.
	connections := func(current *ir.DAG, child bool) rtagent.ConnectionChecker {
		return h.connectionChecker(current, run.owner, coordinator.WorkerAttempt{
			WorkerID: h.workerID, AttemptKey: task.AttemptKey, AttemptID: attemptID,
		}, task.ClaimToken, child, task.McpGateway)
	}
	childConnections := func(current *ir.DAG) rtagent.ConnectionChecker { return connections(current, true) }
	identities := func(current identity.Run) identity.Source {
		return h.identitySource(current, run.owner, coordinator.WorkerAttempt{
			WorkerID: h.workerID, AttemptKey: task.AttemptKey, AttemptID: attemptID,
		}, task.ClaimToken)
	}
	// Each run reads the nodes of its own DAG, so a child run gets its own.
	nodes := func(current *ir.DAG) (runtime.NodeSelector, runtime.TrustedHostKeys) {
		nodeRun := coordinator.WorkerAttempt{WorkerID: h.workerID, AttemptKey: task.AttemptKey, AttemptID: attemptID, Namespace: h.namespace}
		if current != nil {
			nodeRun.DAGName = current.Name
		}
		return newRemoteNodes(h.coordinatorClient, run.owner, nodeRun)
	}
	nodeSelector, hostKeys := nodes(dag)

	var toolEnvs []string
	err = checkAgentRunCoordinator(dag, task)
	if err == nil {
		toolEnvs, err = h.prepareDAGTools(ctx, dag)
	}
	if err != nil {
		if schedulerFinalizer != nil && statusPusher != nil {
			failedRun := run
			failedRun.handlers.status = statusPusher
			h.reportFailedStart(ctx, dag, failedRun, err)
			return newReportedTaskInitError(err)
		}
		return newTaskInitError(err)
	}

	// Create a remote DAG loader that fetches DAG definitions from the coordinator
	// as a fallback when the local DAG repository misses.
	remoteDAGLoader := rtagent.RemoteDAGLoader(func(ctx context.Context, name string) (*ir.DAG, error) {
		dagYAML, err := h.runClient().GetDAG(ctx, name)
		if err != nil {
			return nil, err
		}
		if dagYAML == "" {
			return nil, nil
		}
		// The run goes by the text of the call. A path is no DAG name, so the
		// file then names the run, as on the server's host.
		naming := spec.WithName(name)
		if ir.ValidateDAGName(name) != nil {
			naming = spec.WithDefaultName(fileutil.TrimYAMLFileExtension(filepath.Base(name)))
		}
		loadOpts := []spec.LoadOption{naming, spec.DeferAllParamEvals()}
		// The child runs with the base config of its caller, without its
		// handlers, which can give it the model connection of its agent.run
		// steps.
		if dag != nil && len(dag.BaseConfigData) > 0 {
			loadOpts = append(loadOpts, spec.WithBaseConfigContent(dag.BaseConfigData), spec.WithSkipBaseHandlers())
		}
		child, loadErr := spec.LoadYAML(ctx, []byte(dagYAML), loadOpts...)
		if loadErr != nil {
			return nil, fmt.Errorf("failed to parse DAG from remote: %w", loadErr)
		}
		return child, nil
	})

	commands := remoteCommands{client: h.coordinatorClient, owner: run.owner, caller: &coordinatorv1.CallerAttempt{
		WorkerId: h.workerID, AttemptKey: task.AttemptKey, AttemptId: attemptID, ClaimToken: task.ClaimToken,
	}}
	subWorkflowRunnerFactory := coordinator.NewSubWorkflowRunnerFactory(coordinator.SubWorkflowRunnerConfig{
		Dispatcher:         h.runClient(),
		DAGRunMgr:          h.dagRunMgr,
		DAGRepository:      h.dagRepository,
		StateStore:         h.stateStore,
		SecretStore:        runtimeStores.SecretStore,
		SecretResolver:     secretResolver,
		ConnectionChecker:  childConnections,
		NewIdentitySource:  identities,
		Nodes:              nodes,
		ProfileStore:       runtimeStores.ProfileStore,
		ProfileResolver:    profileResolver,
		ServiceRegistry:    h.serviceRegistry,
		PeerConfig:         h.peerConfig,
		WorkspaceBundleDir: workspacebundle.StoreDir(h.config.Paths.DataDir),
		DefaultExecMode:    h.config.DefaultExecMode,
		StatusPusher:       statusPusher,
		LogWriterFactory:   logStreamer,
		ArtifactFinalizer:  artifactUploader,
		RemoteDAGLoader:    remoteDAGLoader,
		WorkerID:           h.workerID,
		DAGRunLogDir:       h.namespaceDir(h.config.Paths.LogDir),
		DAGRunArtifactDir:  h.namespaceDir(h.config.Paths.ArtifactDir),
		EnqueueStoresFor:   refuseWorkerEnqueue,
		ChildStatus:        h.childStatus(run, attemptID),
		Commands:           commands,
	})

	skillFiles, removeSkillFiles := h.skillFiles(run.owner, coordinator.WorkerAttempt{
		WorkerID: h.workerID, AttemptKey: task.AttemptKey, AttemptID: attemptID,
	}, task.ClaimToken)
	defer func() {
		if err := removeSkillFiles(); err != nil {
			logger.Warn(ctx, "Failed to remove the skill files of the attempt", tag.Error(err))
		}
	}()

	root := run.root
	if root.Zero() {
		root = ir.NewDAGRunRef(dag.Name, dagRunID)
	}
	conversations := newRemoteConversations(h.coordinatorClient, run.owner, coordinator.WorkerAttempt{
		WorkerID: h.workerID, AttemptKey: task.AttemptKey, AttemptID: attemptID,
	}, task.ClaimToken, root)

	// Build agent options
	opts := rtagent.Options{
		ParentDAGRun:             run.parent,
		WorkerID:                 h.workerID,
		StatusPusher:             statusPusher,
		LogWriterFactory:         logStreamer,
		SchedulerLogWriter:       streamingWriter,
		ExtraEnvs:                taskExtraEnvs(task),
		ToolEnvs:                 toolEnvs,
		QueuedRun:                run.queued,
		AttemptID:                attemptID,
		StateStore:               h.stateStore,
		RecordingsDir:            recordings,
		NamespaceDataDir:         namespaceData,
		SecretStore:              runtimeStores.SecretStore,
		SecretReferenceResolver:  secretResolver(dag),
		ConnectionChecker:        connections(dag, false),
		IdentitySource:           identities(identity.Run{DAG: dag, ID: dagRunID}),
		SkillFiles:               skillFiles,
		Conversations:            conversations,
		AgentRunOnWorker:         task.AgentRun,
		NodeSelector:             nodeSelector,
		HostKeys:                 hostKeys,
		TargetNodes:              run.targetNodes(),
		ProfileStore:             runtimeStores.ProfileStore,
		ProfileResolver:          profileResolver(dag),
		ProfileName:              run.profileName,
		DAGDefinitionID:          task.DefinitionId,
		TriggerActor:             task.TriggerActor,
		TriggerType:              run.triggerType(),
		ParallelItem:             task.ParallelItem,
		ParentSecrets:            task.ParentSecrets,
		BoundNode:                task.BoundNode,
		ServiceRegistry:          h.serviceRegistry,
		SubWorkflowRunnerFactory: subWorkflowRunnerFactory,
		Commands:                 commands,
		RemoteDAGLoader:          remoteDAGLoader,
		RootDAGRun:               run.root,
		PeerConfig:               h.peerConfig,
		DefaultExecMode:          h.config.DefaultExecMode,
		ScheduleTime:             task.ScheduleTime,
		ScheduleWindow:           convert.ScheduleWindowFromTask(task),
		Dates:                    convert.DatesFromTask(task),
		ArtifactDir:              env.artifactDir,
		ArtifactFinalizer:        artifactUploader,
		WorkspaceSeed:            run.workspaceSeed,
	}
	if run.workspaceSeed != nil {
		opts.WorkDir = taskWorkspaceDir(run.workspaceRunDir)
	}

	if run.retry != nil {
		opts.RetryTarget = run.retry.target
		opts.StepRetry = run.retry.stepName
		opts.IncludeDownstream = run.retry.includeDownstream
		opts.BypassPreconditions = run.retry.bypassPreconditions
		opts.RetryPath = run.retry.retryPath
	}

	// Create the agent
	agentInstance := rtagent.New(
		dagRunID,
		dag,
		env.logDir,
		env.logFile,
		h.dagRunMgr,
		h.dagRepository,
		opts,
	)

	onShutdownSignal(ctx, agentInstance.Signal)

	// Run the agent
	if err := agentInstance.Run(ctx); err != nil {
		logger.Error(ctx, "DAG execution failed",
			tag.RunID(dagRunID),
			tag.Error(err))
		return err
	}

	logger.Info(ctx, "DAG execution completed",
		tag.RunID(dagRunID))

	return nil
}

// childStatus returns how the child DAG-runs of run in this process read the
// status that they continue from, which the coordinator records. A run that
// is no retry has no child DAG-run yet, so it reads none for the first
// execution of each.
func (h *remoteTaskHandler) childStatus(run remoteRun, attemptID string) func(ctx context.Context, root ir.DAGRunRef, name, runID string) (*ir.DAGRunStatus, error) {
	client, ok := h.coordinatorClient.(coordinator.RetryStatusClient)
	if !ok {
		return nil
	}
	var started sync.Map
	attempt := coordinator.WorkerAttempt{WorkerID: h.workerID, AttemptKey: run.task.AttemptKey, AttemptID: attemptID, Namespace: h.namespace}
	return func(ctx context.Context, root ir.DAGRunRef, name, runID string) (*ir.DAGRunStatus, error) {
		if _, again := started.LoadOrStore(runID, struct{}{}); !again && run.retry == nil {
			return nil, dagrun.ErrDAGRunIDNotFound
		}
		result, err := client.GetRetryStatus(ctx, attempt, run.task.ClaimToken, name, runID, root)
		if err != nil {
			return nil, err
		}
		if !result.Found || result.Status == nil {
			return nil, dagrun.ErrDAGRunIDNotFound
		}
		return result.Status, nil
	}
}

func (h *remoteTaskHandler) secretReferenceResolver(dag *ir.DAG, owner serviceregistry.HostInfo, run coordinator.WorkerAttempt) providers.ReferenceResolver {
	client, ok := h.coordinatorClient.(coordinator.SecretReferenceClient)
	if !ok {
		return nil
	}
	workspaceName := ""
	if dag != nil {
		run.DAGName = dag.Name
		if name, found := workspace.WorkspaceNameFromLabels(dag.Labels); found {
			workspaceName = name
		}
	}
	return coordinator.NewSecretReferenceResolver(client, workspaceName, owner, run)
}

// connectionChecker returns the checker of the connections that dag
// declares, or nil when the coordinator client cannot ask for them.
// claimToken is the claim token of the run's task, child marks a child DAG
// that runs in the process of its parent, and servesMCP that the coordinator
// serves the MCP gateway.
func (h *remoteTaskHandler) connectionChecker(dag *ir.DAG, owner serviceregistry.HostInfo, run coordinator.WorkerAttempt, claimToken string, child, servesMCP bool) rtagent.ConnectionChecker {
	client, ok := h.coordinatorClient.(coordinator.ConnectionTokenClient)
	if !ok {
		return nil
	}
	if dag != nil {
		run.DAGName = dag.Name
	}
	c := newRemoteConnections(client, owner, run, claimToken)
	c.inParentProcess, c.servesMCP = child, servesMCP
	c.connectionsOff = h.config != nil && !h.config.ConnectionsEnabled
	return c
}

// identitySource returns the source of the identity tokens of current, a run in
// the process of the attempt run, or nil when the coordinator client cannot ask
// for them. claimToken is the claim token of the attempt's task.
func (h *remoteTaskHandler) identitySource(current identity.Run, owner serviceregistry.HostInfo, run coordinator.WorkerAttempt, claimToken string) identity.Source {
	client, ok := h.coordinatorClient.(coordinator.IdentityTokenClient)
	if !ok {
		return nil
	}
	return &remoteIdentities{
		client: client, owner: owner, run: run, claimToken: claimToken, dag: current.DAG, dagRunID: current.ID, calls: current.Calls, now: time.Now,
	}
}

// skillFiles returns the source of the files of the attempt's skills, or
// nil when the coordinator client cannot fetch them, and the func that
// removes the files it keeps. claimToken is the claim token of the run's
// task.
func (h *remoteTaskHandler) skillFiles(owner serviceregistry.HostInfo, run coordinator.WorkerAttempt, claimToken string) (runtime.SkillFiles, func() error) {
	client, ok := h.coordinatorClient.(coordinator.SkillFilesClient)
	if !ok {
		return nil, func() error { return nil }
	}
	return coordinator.NewSkillFiles(client, owner, run, claimToken)
}

func (h *remoteTaskHandler) profileResolver(
	dag *ir.DAG,
	owner serviceregistry.HostInfo,
	run coordinator.RuntimeProfileRun,
) profile.RuntimeResolver {
	if dag != nil {
		run.DAGName = dag.Name
	}
	var fallback profile.RuntimeResolver
	if h.runtimeStores.ProfileStore != nil {
		fallback = profile.NewResolver(h.runtimeStores.ProfileStore, h.runtimeStores.SecretStore)
	}
	client, ok := h.coordinatorClient.(coordinator.RuntimeProfileClient)
	if !ok {
		return fallback
	}
	return coordinator.NewRuntimeProfileResolver(client, owner, run, fallback)
}

// checkAgentRunCoordinator fails a run whose DAG or a local DAG of it has an
// agent.run step before any step runs, when the coordinator that sent task
// does not state that it runs agent.run on a worker (Spec 091).
func checkAgentRunCoordinator(dag *ir.DAG, task *coordinatorv1.Task) error {
	if dag == nil || task.AgentRun {
		return nil
	}
	if dag.HasAgentRunStep() || slices.ContainsFunc(slices.Collect(maps.Values(dag.LocalDAGs)), (*ir.DAG).HasAgentRunStep) {
		return runtime.ErrAgentRunWithoutCoordinator
	}
	return nil
}

func (h *remoteTaskHandler) prepareDAGTools(ctx context.Context, dag *ir.DAG) ([]string, error) {
	workDir := ""
	if dag != nil {
		workDir = dag.WorkingDir
	}
	dataDir := ""
	toolsDir := ""
	if h.config != nil {
		dataDir = h.config.Paths.DataDir
		toolsDir = h.config.Paths.ToolsDir
	}
	return dagutools.PrepareDAG(ctx, dag, daguaqua.New(), dagutools.InstallOptions{
		ToolsDir: toolsDir,
		DataDir:  dataDir,
		WorkDir:  workDir,
	}, h.dagToolsBasePath())
}

func (h *remoteTaskHandler) dagToolsBasePath() string {
	if h.config != nil {
		for _, env := range h.config.Core.BaseEnv.AsSlice() {
			key, value, ok := strings.Cut(env, "=")
			if ok && strings.EqualFold(key, "PATH") {
				return value
			}
		}
	}
	return os.Getenv("PATH")
}

// taskLoadParams returns the runtime params a task's DAG is loaded with.
// Params are always applied so that a task without params still enforces the
// DAG's required params. A retry without params reuses the previous attempt's.
func taskLoadParams(task *coordinatorv1.Task) (any, error) {
	if task.Params != "" {
		return task.Params, nil
	}
	params, err := previousStatusParams(task)
	if err != nil {
		return nil, err
	}
	return spec.QuoteRuntimeParams(params, nil), nil
}

func previousStatusParams(task *coordinatorv1.Task) ([]string, error) {
	if task.Operation != coordinatorv1.Operation_OPERATION_RETRY || task.PreviousStatus == nil {
		return nil, nil
	}

	status, err := convert.ProtoToDAGRunStatus(task.PreviousStatus)
	if err != nil {
		return nil, fmt.Errorf("failed to decode previous task status: %w", err)
	}

	return append([]string(nil), status.ParamsList...), nil
}
