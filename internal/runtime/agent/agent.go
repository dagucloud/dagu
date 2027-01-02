// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/term"

	"github.com/dagucloud/dagu/v3/internal/build"
	"github.com/dagucloud/dagu/v3/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/mailer"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"github.com/dagucloud/dagu/v3/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/cmn/sock"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/connection/mailauth"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/output"
	"github.com/dagucloud/dagu/v3/internal/persis"
	profilepkg "github.com/dagucloud/dagu/v3/internal/profile"
	"github.com/dagucloud/dagu/v3/internal/rerun"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/rundates"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/browser"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/docker"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/s3"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/ssh"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/resourcelimit"
	"github.com/dagucloud/dagu/v3/internal/runtime/runstate"
	"github.com/dagucloud/dagu/v3/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v3/internal/runtime/transform"
	"github.com/dagucloud/dagu/v3/internal/runtime/workspacebundle"
	secretpkg "github.com/dagucloud/dagu/v3/internal/secret"
	"github.com/dagucloud/dagu/v3/internal/secret/providers"
	secretref "github.com/dagucloud/dagu/v3/internal/secret/ref"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/sshconn"
	"github.com/dagucloud/dagu/v3/internal/telemetry"
	"github.com/dagucloud/dagu/v3/internal/workspace"

	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin"
)

var (
	currentPIDStartedAtOnce  sync.Once
	currentPIDStartedAtValue int64
)

// Agent is responsible for running the DAG and handling communication
// via the unix socket. The agent performs the following tasks:
// 1. Start the DAG.
// 2. Propagate a signal to the running processes.
// 3. Handle the HTTP request via the unix socket.
// 4. Write the log and status to the data store.
type Agent struct {
	lock          sync.RWMutex
	statusWriteMu sync.Mutex
	// commandMu keeps a command from being answered twice at the same time.
	commandMu sync.Mutex

	// dry indicates if the agent is running in dry-run mode.
	dry     bool
	noReuse bool
	// dryStartupChecks are the problems a dry run found while preparing the
	// run, before any step.
	dryStartupChecks []runtime.DryRunCheck

	// retryTarget is the target status to retry the DAG.
	// It is nil if it's not a retry execution.
	retryTarget *ir.DAGRunStatus

	// callerPersonRetries is Options.PersonRetries.
	callerPersonRetries bool

	// dagLoader resolves DAG definitions for runtime lookups.
	dagLoader dagDetailsLoader

	// runStateStore opens execution state for this run.
	runStateStore runstate.Store

	// stateStore is the persistent state store shared across DAG runs.
	stateStore dagrun.StateStore
	// recordingsDir is the directory of the recordings of the run's DAG.
	recordingsDir string
	// namespaceDataDir is the data directory of the run's namespace.
	namespaceDataDir string
	// conversations keeps the agent conversations of the chat steps.
	conversations dagrun.ConversationStore

	// materializationStore coordinates build file materializations.
	materializationStore build.MaterializationStore

	// secretStore holds the secrets of the run's namespace.
	secretStore secretpkg.Store

	// profileStore resolves runtime profiles selected for DAG execution.
	profileStore profilepkg.Store
	// profileResolver resolves runtime profiles through the active execution boundary.
	profileResolver profilepkg.RuntimeResolver

	// registry is the service registry to find the coordinator service.
	registry serviceregistry.ServiceRegistry

	// peerConfig is the configuration for the peer connections.
	peerConfig config.Peer

	// dagRunMgr manages persisted DAG-run history.
	dagRunMgr runtime.Manager

	// runner is the runner instance to run the DAG.
	runner *runtime.Runner

	// plan is the execution plan for the DAG.
	plan *runtime.Plan

	// attempt is where the run is recorded, and gets its commands from.
	attempt runstate.Attempt

	// runnerDone includes startup and lifecycle handlers, before final status persistence.
	runnerDone        chan struct{}
	cleanupOnce       sync.Once
	cleanupDone       chan struct{} // Set by cleanupOnce.
	startupCancel     context.CancelFunc
	startupFinishedAt time.Time
	stopRequest       *stopRequest

	// reporter is responsible for sending the report to the user.
	reporter *reporter

	// socketServer is the unix socket server to handle HTTP requests.
	// It listens to the requests from the local client (e.g., frontend server).
	socketServer SocketServer
	// socketServerFactory creates the local status/control transport.
	socketServerFactory SocketServerFactory

	// logDir is the directory to store the log files for each node in the DAG.
	logDir string

	// logFile is the file to write the runner log.
	logFile string

	// artifactDir is the per-run artifact directory when artifact storage is enabled.
	artifactDir string

	// skillsDir is the skills directory of the run's namespace.
	skillsDir string
	// skillFiles gives the files of the run's skills in place of skillsDir.
	skillFiles runtime.SkillFiles
	// agentRunOnWorker reports that the coordinator of a run on a worker
	// runs agent.run there.
	agentRunOnWorker bool

	// dagRunLogDir is the base log directory for newly persisted child DAG runs.
	dagRunLogDir string

	// dagRunArtifactDir is the base artifact directory for newly persisted child DAG runs.
	dagRunArtifactDir string

	// artifactFinalizer persists artifacts before the final terminal status is written.
	artifactFinalizer ArtifactFinalizer

	// dag is the DAG to run.
	dag *ir.DAG

	// rootDAGRun indicates the root dag-run of the current dag-run.
	// If the current dag-run is the root dag-run, it is the same as the current
	// DAG name and dag-run ID.
	rootDAGRun ir.DAGRunRef

	// parentDAGRun is the execution reference of the parent dag-run.
	parentDAGRun ir.DAGRunRef

	// dagRunID is the ID for the current dag-run.
	dagRunID string

	// dagRunAttemptID is the ID for the current dag-run attempt.
	dagRunAttemptID string

	// finished is true if the dag-run is finished.
	finished atomic.Bool
	// reportedStatus is the latest status of the run's attempt that the
	// coordinator accepted, or nil before the first.
	reportedStatus atomic.Pointer[ir.DAGRunStatus]
	// stoppedByDeadline reports that the run's deadline, before any other
	// stop, stopped the run.
	stoppedByDeadline atomic.Bool

	// initFailed is true if initialization failed before the runner could start.
	initFailed atomic.Bool

	// saveFailed is true if the steps succeeded but the artifacts or the work
	// directory of the run could not be saved, which fails the run.
	saveFailed atomic.Bool

	// lastErr is the last error occurred during the dag-run.
	lastErr error

	// isSubDAGRun is true if the current dag-run is not the root dag-run,
	// meaning that it is a sub dag-run of another dag-run.
	isSubDAGRun atomic.Bool

	// progressDisplay is the progress display for showing real-time execution progress.
	progressDisplay ProgressReporter

	// stepRetry is the name of the step to retry, if specified.
	stepRetry string
	// includeDownstream resets reachable descendants of stepRetry.
	includeDownstream bool
	// bypassPreconditions skips step precondition evaluation for retried steps.
	bypassPreconditions bool

	// callPath is how the run came about, for a child run.
	callPath ir.CallPath

	// retryPath identifies the persisted child invocation selected by a root retry.
	retryPath dagrun.RetryPath

	// workerID is the identifier of the worker executing this DAG run.
	workerID string

	// triggerType indicates how this DAG run was initiated.
	triggerType ir.TriggerType
	// triggerActor identifies the attributable actor that initiated the DAG run.
	triggerActor string
	// parallelItem is the value bound to ITEM for a parallel child run.
	parallelItem string

	// boundNode names the inventory node a bound child run runs on.
	boundNode string

	// targetNodes narrows the run's steps with nodes to the nodes it names.
	targetNodes []string

	// nodeList records what the steps with nodes of a narrowed run do with
	// its list. A dag.run child run shares its parent's.
	nodeList *runctx.NodeListOutcome

	// nodeSelector finds the inventory nodes of steps with nodes.
	nodeSelector runtime.NodeSelector

	// hostKeys finds the host keys trusted for nodes.
	hostKeys runtime.TrustedHostKeys

	// binding is the node a bound run runs on, read at startup.
	binding *nodeBinding
	// defaultExecMode is the server-level default execution mode.
	defaultExecMode config.ExecutionMode

	// tracer is the OpenTelemetry tracer for the agent.
	tracer *telemetry.Tracer

	// testSideEffects turns off run-level side effects for a workflow test.
	testSideEffects *TestSideEffects

	// executorOverride supplies the executors of mocked steps.
	executorOverride runtime.ExecutorOverride

	// conditionOverride scripts the conditions of mocked steps that would run
	// a command.
	conditionOverride runtime.ConditionOverride

	// skipWaits and keepWaits are passed to the runner as runtime.Config
	// SkipWaits and KeepWaits.
	skipWaits bool
	keepWaits []string

	// statusPusher is used to push status updates to a remote coordinator.
	// When nil, status is written to local filesystem via the run-state attempt.
	statusPusher StatusPusher

	// subWorkflowRunnerFactory creates a runner for child workflows.
	subWorkflowRunnerFactory SubWorkflowRunnerFactory
	// commands is Options.Commands.
	commands Commands

	// logWriterFactory is used to create log writers for step output.
	// When nil, logs are written to local filesystem.
	logWriterFactory runctx.LogWriterFactory

	// schedulerLogWriter is the caller's writer for a sub-DAG run's scheduler log.
	schedulerLogWriter io.Writer

	// scheduleTime is the RFC 3339 timestamp of when this run was scheduled.
	// Set by the scheduler for cron-triggered runs; empty for manual runs.
	scheduleTime string

	// scheduleWindow is the window the run's schedule slot owns.
	scheduleWindow ir.ScheduleWindow

	// dates are the run's dates. See resolveDates.
	dates []ir.DateValue

	// defaultSlot reports that scheduleTime is the default slot of a run
	// started without one.
	defaultSlot bool

	// queuedRun indicates this execution is from a queued item.
	// The dag-run was already created by the enqueue command.
	queuedRun bool

	// attemptID is the attempt ID from the coordinator, or the one that
	// chooseAttemptID gave the run.
	// When set, the agent creates an attempt with this ID instead of generating a new one.
	attemptID string
	// newAttemptID is Options.NewAttemptID.
	newAttemptID bool

	// workDir is the per-run work directory (for DAG_RUN_WORK_DIR).
	workDir string
	// dagDir is the folder of the files beside the DAG (for DAG_DIR), or
	// empty when the run has none.
	dagDir string
	// workspaceSeed carries the immutable workspace into inline child workflows.
	workspaceSeed *runtimeexec.WorkspaceSeed
	// extraEnvs are additional execution-scoped env vars injected into the DAG run context.
	extraEnvs []string
	// toolEnvs are the variables through which steps use the tools of the DAG.
	toolEnvs []string
	// inheritedEnvs are env entries inherited from the parent run scope.
	inheritedEnvs []cmnvalue.EnvEntry
	// expandSubRuns makes PrintSummary render sub-run step trees inline.
	expandSubRuns bool
	// profileName is the selected runtime profile name for this run.
	profileName string

	// definitionID identifies the persisted DAG definition that started this run.
	definitionID string
	// definitionDigest identifies the YAML the run runs.
	definitionDigest string
	// profileResolvedAt records when the selected runtime profile was resolved.
	profileResolvedAt string
	// profileEntries records non-secret injected key metadata for status/history.
	profileEntries []ir.RuntimeProfileEntry
	// secretReferenceResolver resolves registry refs without requiring local store access.
	secretReferenceResolver providers.ReferenceResolver
	connectionChecker       ConnectionChecker
	// runConns is where the run gets its connections, made on first use.
	runConnsOnce sync.Once
	runConns     runtime.Connections
	// identitySource mints the run's identity tokens, or is nil.
	identitySource identity.Source
	// secretMasker redacts resolved secret values from status/history snapshots.
	secretMasker *masking.Masker
	// secretValues, when non-nil, replaces the providers of DAG secrets.
	secretValues map[string]string
	// parentSecrets are the values of the secrets of the parent run.
	parentSecrets []string
	// redirectRoot is where the run writes step redirect files.
	redirectRoot runtime.RedirectRoot
	// runSecrets holds the registry secrets that a step fetches when it
	// starts (Spec 103). statusSecrets are the values that the run resolved
	// or inherited at its start. secretMasker covers them and the first
	// maskedFetched values of runSecrets.
	runSecrets     *runctx.RunSecrets
	statusSecrets  []string
	maskedFetched  int
	secretMaskerMu sync.Mutex

	// remoteDAGLoader loads a DAG from a remote source when local store misses.
	remoteDAGLoader RemoteDAGLoader

	// Evaluated configs - these are expanded at runtime and stored separately
	// to avoid mutating the original DAG struct.
	evaluatedSMTP          *ir.SMTPConfig
	evaluatedErrorMail     *ir.MailConfig
	evaluatedInfoMail      *ir.MailConfig
	evaluatedWaitMail      *ir.MailConfig
	evaluatedRegistryAuths map[string]*ir.AuthConfig
	evaluatedWorkingDir    string
	evaluatedS3            *ir.S3Config

	// runningStatusSnapshot, when set, triggers the delayed running-status
	// snapshot in place of its timer, so a test can order it after a step
	// starts.
	runningStatusSnapshot <-chan time.Time
	// cancelRequestPoll, when set, replaces cancelRequestPollInterval, so a
	// test does not wait out the default interval.
	cancelRequestPoll time.Duration
	// stopResend, when set, replaces stopResendInterval, so a test does not
	// wait out the default interval.
	stopResend time.Duration
}

type stopRequest struct {
	intent        cmdutil.TerminationIntent
	allowOverride bool
	deadline      time.Time
}

// StatusPusher reports DAG run status outside the current execution process.
type StatusPusher = runtime.StatusPusher

// SocketServer handles local status/control requests for a running DAG.
type SocketServer interface {
	Serve(ctx context.Context, listen chan error) error
	Shutdown(ctx context.Context) error
}

// SocketServerFactory creates a local status/control transport.
type SocketServerFactory func(addr string, handlerFunc sock.HTTPHandlerFunc) (SocketServer, error)

// defaultSocketServerFactory creates the production Unix socket server.
func defaultSocketServerFactory(addr string, handlerFunc sock.HTTPHandlerFunc) (SocketServer, error) {
	return sock.NewServer(addr, handlerFunc)
}

// ArtifactFinalizer uploads or persists artifacts before the final terminal status is written.
type ArtifactFinalizer = runtime.ArtifactFinalizer

// SubWorkflowRunnerFactory creates a runner for child workflows.
type SubWorkflowRunnerFactory func(ctx context.Context) (runtimeexec.SubWorkflowRunner, error)

// RemoteDAGLoader loads a DAG definition from a remote source.
// Returns nil, nil when the remote source does not have the DAG.
type RemoteDAGLoader func(ctx context.Context, name string) (*ir.DAG, error)

// Commands connects a run on a worker with its coordinator, which gets the commands
// for the run and stores its child runs.
type Commands interface {
	// Receive passes the commands for the attempt with attemptKey to take, which does
	// not block, until stop is called.
	Receive(ctx context.Context, attemptKey string, take func(context.Context, []dagrun.Command)) (stop func())
	// ChildRefusal is rerun.ChildRefusal for cmd, a command of the DAG-run dagRunID.
	ChildRefusal(ctx context.Context, dagRunID string, cmd dagrun.Command) (reason, blocker string, err error)
	// ChangeChild is rerun.ChangeChild for cmd.
	ChangeChild(ctx context.Context, dagRunID string, cmd dagrun.Command) (goesOn bool, reason string, err error)
}

// Options is the configuration for the Agent.
type Options struct {
	// Dry is a dry-run mode. It does not execute the actual command.
	// Dry runs do not create persisted history.
	Dry bool
	// NoReuse bypasses manifest hits while retaining staged commits.
	NoReuse bool
	// RetryTarget is the persisted status to retry.
	// If it's specified the agent will execute the DAG with the same
	// configuration as the specified history.
	RetryTarget *ir.DAGRunStatus
	// PersonRetries tells a sub dag-run that a person asked to run the failed
	// steps of its caller again. A root dag-run knows it from RetryTarget.
	PersonRetries bool
	// ParentDAGRun is the dag-run reference of the parent dag-run.
	// It is required for sub dag-runs to identify the parent dag-run.
	ParentDAGRun ir.DAGRunRef
	// ProgressDisplay indicates if the progress display should be shown.
	// This is typically enabled for CLI execution in a TTY environment.
	ProgressDisplay bool
	// ExpandSubRuns makes PrintSummary resolve each sub-DAG run and render its
	// step tree inline instead of a bare "subdag:" reference line.
	ExpandSubRuns bool
	// ExtraEnvs are additional execution-scoped env vars injected into the DAG run context.
	ExtraEnvs []string
	// ToolEnvs are the variables through which steps use the tools of the DAG
	// on this host.
	ToolEnvs []string
	// InheritedEnvs are env entries an in-process child run inherits from the
	// parent run scope. They enter the run's environment below its own
	// declared values, keeping each entry's source metadata.
	InheritedEnvs []cmnvalue.EnvEntry
	// WorkDir sets the existing per-run work directory.
	WorkDir string
	// WorkspaceSeed carries the workspace into inline child workflows.
	WorkspaceSeed *runtimeexec.WorkspaceSeed
	// StepRetry is the name of the step to retry, if specified.
	StepRetry string
	// IncludeDownstream resets the selected step and every reachable descendant.
	IncludeDownstream bool
	// BypassPreconditions skips step precondition evaluation for the steps
	// reset by a step retry.
	BypassPreconditions bool
	// CallPath is how the run came about, for a child run in the process of
	// its caller. The path of any other run starts at itself.
	CallPath ir.CallPath
	// RetryPath identifies a persisted child DAG step retry.
	RetryPath dagrun.RetryPath
	// WorkerID is the identifier of the worker executing this DAG run.
	// For distributed execution, this is set to the worker's ID.
	// For local execution, this defaults to "local".
	WorkerID string
	// StatusPusher is used to push status updates to a remote coordinator.
	// When nil, status is written to local filesystem via the run-state attempt.
	StatusPusher StatusPusher
	// SubWorkflowRunnerFactory creates a runner for child workflows.
	SubWorkflowRunnerFactory SubWorkflowRunnerFactory
	// Commands is set for a run on a worker. When nil, the run reads its control log
	// and changes its child runs itself.
	Commands Commands
	// LogWriterFactory is used to create log writers for step output.
	// When nil, logs are written to local filesystem.
	LogWriterFactory runctx.LogWriterFactory
	// SchedulerLogWriter receives a sub-DAG run's scheduler log when the
	// caller already writes and finalizes the run's log file. When nil, a
	// sub-DAG run opens its own writer through LogWriterFactory.
	SchedulerLogWriter io.Writer
	// QueuedRun indicates this execution is from a queued item.
	// When true, the agent will find the existing dag-run (created by enqueue)
	// instead of creating a new one. This is used for distributed execution
	// where the dag-run directory was already created by the scheduler.
	QueuedRun bool
	// AttemptID uses a caller-assigned attempt identifier when non-empty.
	AttemptID string
	// NewAttemptID gives the run a new attempt identifier. A sub DAG-run in the
	// process of its caller on a worker otherwise has its run ID as one, which
	// all its executions would share.
	NewAttemptID bool
	// RunStateStore records execution state for this DAG run.
	RunStateStore runstate.Store
	// StateStore is the persistent state store shared across DAG runs.
	StateStore dagrun.StateStore
	// RecordingsDir is the directory that holds what the steps of the run's
	// DAG record to replay on later runs (see config.Config.RecordingsDir).
	RecordingsDir string
	// NamespaceDataDir is the data directory of the run's namespace (see
	// runtime.Context.NamespaceDataDir).
	NamespaceDataDir string
	// Conversations keeps the agent conversations of the chat steps.
	Conversations dagrun.ConversationStore
	// MaterializationStore coordinates build file materializations.
	MaterializationStore build.MaterializationStore
	// SecretStore resolves local registry refs and runtime profile secrets.
	SecretStore secretpkg.Store
	// SecretReferenceResolver resolves DAG-level registry refs.
	// When nil, SecretStore supplies the local resolver.
	SecretReferenceResolver providers.ReferenceResolver
	// ConnectionChecker checks the connections the DAG declares before its
	// first step. When nil, the run does not check them.
	ConnectionChecker ConnectionChecker
	// IdentitySource mints the identity tokens of the run's steps and
	// secrets (Spec 116). An identity.Admission also checks the identities
	// that the DAG names before the run's first step. When nil, a step or a
	// secret that uses an identity fails.
	IdentitySource identity.Source
	// SecretValues, when non-nil, holds the value of each DAG secrets entry
	// by name and of each credential secret ref by ref, and no secret
	// provider, store, or resolver is called. A secret without a value fails
	// the run before any step starts. Values are masked as resolved secrets
	// are.
	SecretValues map[string]string
	// ParentSecrets holds the values of the secrets of the parent run that
	// reach a child run, such as in its params. The child masks each, and
	// its agent.run steps never get one (Spec 103).
	ParentSecrets []string
	// RedirectRoot moves step redirect files under a directory. The zero
	// value writes them at their configured paths.
	RedirectRoot runtime.RedirectRoot
	// ProfileStore resolves named runtime profiles.
	ProfileStore profilepkg.Store
	// ProfileResolver resolves inherited and selected runtime profile layers.
	ProfileResolver profilepkg.RuntimeResolver
	// ProfileName selects the runtime profile for this DAG run.
	ProfileName string
	// DAGDefinitionID identifies the persisted definition that started this run.
	DAGDefinitionID string
	// ServiceRegistry is the registry for service discovery.
	ServiceRegistry serviceregistry.ServiceRegistry
	// RootDAGRun is the root dag-run reference for sub-DAG runs.
	RootDAGRun ir.DAGRunRef
	// PeerConfig is the configuration for peer communication.
	PeerConfig config.Peer
	// TriggerType indicates how this DAG run was initiated.
	TriggerType ir.TriggerType
	// TriggerActor identifies the attributable actor that initiated the DAG run.
	TriggerActor string
	// ParallelItem is the value bound to ITEM for a parallel child run.
	ParallelItem string
	// BoundNode names the inventory node a bound child run runs on (RFC 013).
	BoundNode string
	// TargetNodes narrows the run's steps with nodes, and those of its child
	// runs, to the nodes it names (RFC 013 §Narrowing a run). A node: required
	// DAG started with one node is bound to it.
	TargetNodes []string
	// NodeList is the record of the narrowed run a dag.run child run runs
	// inside, which the child's steps with nodes add to. Nil for a run that
	// keeps its own.
	NodeList *runctx.NodeListOutcome
	// NodeSelector finds the inventory nodes of steps with nodes (RFC 012).
	NodeSelector runtime.NodeSelector
	// HostKeys finds the host keys trusted for nodes (RFC 012).
	HostKeys runtime.TrustedHostKeys
	// DefaultExecMode is the server-level default execution mode.
	DefaultExecMode config.ExecutionMode
	// ScheduleTime is the RFC 3339 timestamp of when this run was scheduled.
	// Set by the scheduler for cron-triggered runs; empty for manual runs.
	ScheduleTime string
	// ScheduleWindow is the window the slot at ScheduleTime owns. A retried
	// run keeps the window recorded on its status instead.
	ScheduleWindow ir.ScheduleWindow
	// Dates are the run's dates, resolved when it was created. When nil, a
	// run of a DAG with dates resolves them as it starts. A retried run keeps
	// the dates recorded on its status instead.
	Dates []ir.DateValue
	// DefaultSlot marks ScheduleTime as the default slot of a run that named
	// none.
	DefaultSlot bool
	// ArtifactDir is the per-run artifact directory when artifact storage is enabled.
	ArtifactDir string
	// SkillsDir is the skills directory of the run's namespace, from which a
	// step reads its skills. When empty, a step with skills fails.
	SkillsDir string
	// SkillFiles gives the files of the skills of a step in place of
	// SkillsDir, such as from the coordinator on a worker.
	SkillFiles runtime.SkillFiles
	// AgentRunOnWorker reports that the coordinator of a run on a worker runs
	// agent.run there (Spec 091).
	AgentRunOnWorker bool
	// DAGRunLogDir is the base log directory used for child DAG runs created by executors.
	DAGRunLogDir string
	// DAGRunArtifactDir is the base artifact directory used for child DAG runs created by executors.
	DAGRunArtifactDir string
	// ArtifactFinalizer persists artifacts before the final terminal status is written.
	ArtifactFinalizer ArtifactFinalizer
	// RemoteDAGLoader loads a DAG from a remote source when the local repository misses.
	// When nil, no remote fallback is attempted.
	RemoteDAGLoader RemoteDAGLoader
	// SocketServerFactory creates the local status/control transport.
	// When nil, the default Unix socket transport is used.
	SocketServerFactory SocketServerFactory
	// TestSideEffects turns off the run-level side effects of a real run for
	// a workflow test. When nil, the run has all of them.
	TestSideEffects *TestSideEffects
	// ExecutorOverride supplies the executors of the steps and handlers it
	// covers in place of their actions, for a workflow test. Nil runs every
	// action.
	ExecutorOverride runtime.ExecutorOverride
	// ConditionOverride scripts the conditions that would run a command and
	// bounds the steps that repeat without a limit, for a workflow test. Nil
	// runs every condition as written.
	ConditionOverride runtime.ConditionOverride
	// SkipWaits runs the steps without waiting for retry and repeat
	// intervals or the start delay, for a workflow test.
	SkipWaits bool
	// KeepWaits names the steps that still wait when SkipWaits is set.
	KeepWaits []string
}

// TestSideEffects configures a workflow test run. The run sends no mail
// notification and records each one instead (see Agent.Notifications), and
// it exports no OpenTelemetry trace.
type TestSideEffects struct {
	// HasRealSteps reports that the test runs a step for real. The run then
	// creates its working directory, DAG-level container, and DAG-level SSH
	// client, resolves credentials given as secret references, and
	// applies native resource limits, as a real run does. Without it, the
	// run does none of these.
	HasRealSteps bool
}

// New creates a new Agent.
func New(
	dagRunID string,
	dag *ir.DAG,
	logDir string,
	logFile string,
	drm runtime.Manager,
	dagRepository *persis.DAGRepository,
	opts Options,
) *Agent {
	var dagLoader dagDetailsLoader
	if dagRepository != nil {
		dagLoader = dagRepository
	}

	a := &Agent{
		rootDAGRun:               opts.RootDAGRun,
		parentDAGRun:             opts.ParentDAGRun,
		dagRunID:                 dagRunID,
		dag:                      dag,
		dry:                      opts.Dry,
		noReuse:                  opts.NoReuse,
		retryTarget:              opts.RetryTarget,
		callerPersonRetries:      opts.PersonRetries,
		logDir:                   logDir,
		logFile:                  logFile,
		artifactDir:              opts.ArtifactDir,
		skillsDir:                opts.SkillsDir,
		skillFiles:               opts.SkillFiles,
		agentRunOnWorker:         opts.AgentRunOnWorker,
		artifactFinalizer:        opts.ArtifactFinalizer,
		dagRunMgr:                drm,
		dagLoader:                dagLoader,
		runStateStore:            opts.RunStateStore,
		stateStore:               opts.StateStore,
		recordingsDir:            opts.RecordingsDir,
		namespaceDataDir:         opts.NamespaceDataDir,
		conversations:            opts.Conversations,
		materializationStore:     opts.MaterializationStore,
		secretStore:              opts.SecretStore,
		secretReferenceResolver:  secretReferenceResolverFor(opts),
		connectionChecker:        opts.ConnectionChecker,
		identitySource:           identitySourceOf(opts),
		secretValues:             opts.SecretValues,
		parentSecrets:            slices.Clone(opts.ParentSecrets),
		redirectRoot:             opts.RedirectRoot,
		profileStore:             opts.ProfileStore,
		profileResolver:          opts.ProfileResolver,
		registry:                 opts.ServiceRegistry,
		extraEnvs:                append([]string{}, opts.ExtraEnvs...),
		toolEnvs:                 append([]string{}, opts.ToolEnvs...),
		inheritedEnvs:            append([]cmnvalue.EnvEntry{}, opts.InheritedEnvs...),
		expandSubRuns:            opts.ExpandSubRuns,
		workDir:                  opts.WorkDir,
		workspaceSeed:            opts.WorkspaceSeed,
		profileName:              opts.ProfileName,
		definitionID:             opts.DAGDefinitionID,
		definitionDigest:         ir.DefinitionDigest(dag.YamlData),
		stepRetry:                opts.StepRetry,
		includeDownstream:        opts.IncludeDownstream,
		bypassPreconditions:      opts.BypassPreconditions,
		callPath:                 opts.CallPath,
		retryPath:                opts.RetryPath,
		peerConfig:               opts.PeerConfig,
		workerID:                 opts.WorkerID,
		statusPusher:             opts.StatusPusher,
		subWorkflowRunnerFactory: opts.SubWorkflowRunnerFactory,
		commands:                 opts.Commands,
		logWriterFactory:         opts.LogWriterFactory,
		schedulerLogWriter:       opts.SchedulerLogWriter,
		queuedRun:                opts.QueuedRun,
		attemptID:                opts.AttemptID,
		newAttemptID:             opts.NewAttemptID,
		triggerType:              opts.TriggerType,
		triggerActor:             opts.TriggerActor,
		parallelItem:             opts.ParallelItem,
		boundNode:                boundNodeOf(dag, opts),
		targetNodes:              targetNodesOf(opts),
		nodeList:                 nodeListOf(opts),
		nodeSelector:             opts.NodeSelector,
		hostKeys:                 opts.HostKeys,
		defaultExecMode:          opts.DefaultExecMode,
		scheduleTime:             opts.ScheduleTime,
		scheduleWindow:           opts.ScheduleWindow,
		dates:                    opts.Dates,
		defaultSlot:              opts.DefaultSlot,
		dagRunLogDir:             opts.DAGRunLogDir,
		dagRunArtifactDir:        opts.DAGRunArtifactDir,
		socketServerFactory:      opts.SocketServerFactory,
		remoteDAGLoader:          opts.RemoteDAGLoader,
		testSideEffects:          opts.TestSideEffects,
		executorOverride:         opts.ExecutorOverride,
		conditionOverride:        opts.ConditionOverride,
		skipWaits:                opts.SkipWaits,
		keepWaits:                opts.KeepWaits,
	}
	if a.socketServerFactory == nil {
		a.socketServerFactory = defaultSocketServerFactory
	}

	// Initialize progress display if enabled
	if opts.ProgressDisplay {
		a.progressDisplay = createProgressReporter(dag, dagRunID, dag.Params)
	}

	if opts.AttemptID != "" {
		a.dagRunAttemptID = opts.AttemptID
	}

	return a
}

func secretReferenceResolverFor(opts Options) providers.ReferenceResolver {
	if opts.SecretValues != nil {
		return secretValuesResolver(opts.SecretValues)
	}
	if opts.SecretReferenceResolver != nil {
		return opts.SecretReferenceResolver
	}
	if opts.SecretStore == nil {
		return nil
	}
	return secretpkg.NewNamespaceReferenceResolver(opts.SecretStore)
}

// secretValuesResolver resolves each secret ref to the value given for it.
type secretValuesResolver map[string]string

func (v secretValuesResolver) ResolveReference(_ context.Context, ref secretref.Ref) (string, error) {
	value, ok := v[ref.Ref]
	if !ok {
		return "", errors.New("no value given")
	}
	return value, nil
}

func (v secretValuesResolver) CheckReferenceAccessibility(ctx context.Context, ref secretref.Ref) error {
	_, err := v.ResolveReference(ctx, ref)
	return err
}

// Run setups the runner and runs the DAG.
func (a *Agent) Run(ctx context.Context) (runErr error) {
	// The caller logs the error or stores it as the error of a parent step,
	// so it is masked as the stored status is. Registered first, it runs last.
	defer func() { runErr = a.maskRunError(runErr) }()
	ctx, cancel := context.WithCancel(ctx)
	startupCtx, cancelStartup := context.WithCancel(ctx)
	defer cancelStartup()
	runnerDone := make(chan struct{})
	finishRunner := sync.OnceFunc(func() { close(runnerDone) })
	defer finishRunner()
	a.lock.Lock()
	a.runnerDone = runnerDone
	a.startupCancel = cancelStartup
	stopRequested := a.stopRequest != nil
	a.lock.Unlock()
	if stopRequested {
		cancelStartup()
	}
	runningStatusDone := make(chan struct{})
	close(runningStatusDone)
	stopRunningStatus := func() {}
	defer func() {
		cancel()
		stopRunningStatus()
		<-runningStatusDone
	}()
	var attempt runstate.Attempt
	var executionStarted bool
	defer func() {
		if startupCtx.Err() != nil && !executionStarted && !a.finished.Load() {
			runErr = a.abortStartup(ctx, attempt)
		}
	}()

	// Set DAG context for all logs in this function.
	centralLogFields := []slog.Attr{
		tag.DAG(a.dag.Name),
		tag.RunID(a.dagRunID),
	}
	if a.workerID != "" {
		centralLogFields = append(centralLogFields, tag.WorkerID(a.workerID))
	}
	ctx = logger.WithValues(ctx, centralLogFields...)
	if !a.parentDAGRun.Zero() && a.dag.HasHumanTaskSteps() {
		return fmt.Errorf("DAG %q contains human task steps and cannot run as a sub-DAG", a.dag.Name)
	}
	if a.rootDAGRun.ID != a.dagRunID {
		logger.Debug(ctx, "Initiating a sub dag-run",
			slog.String("root-run", a.rootDAGRun.String()),
			slog.String("parent-run", a.parentDAGRun.String()),
		)
		a.isSubDAGRun.Store(true)
		if a.parentDAGRun.Zero() {
			return fmt.Errorf("parent dag-run is not specified for the sub dag-run %s", a.dagRunID)
		}
	}

	// Initialize propagators for W3C trace context before anything else
	telemetry.InitializePropagators()

	if err := a.resolveDates(ctx); err != nil {
		return err
	}
	// The env resolved at startup may read the params that wait for the dates.
	// A failed eval fails the run once its attempt is open.
	paramsErr := a.evaluateDeferredParams(logger.WithValues(startupCtx, centralLogFields...))
	if paramsErr != nil && startupCtx.Err() != nil {
		return a.abortStartup(ctx, nil)
	}

	dispatched := a.attemptID != ""
	if err := a.chooseAttemptID(); err != nil {
		return err
	}
	if !dispatched {
		a.reportForSecrets(ctx)
	}
	startup, err := a.resolveStartup(logger.WithValues(startupCtx, centralLogFields...))
	if err != nil {
		return a.abortStartup(ctx, nil)
	}
	resolvedEnv, dotenvErr := startup.env, startup.envErr
	secretEnvs, secretErr := startup.secrets, startup.secretErr
	credentials := startup.credentials
	masks := credentialMasks(credentials)
	maps.Copy(masks, parentSecretMasks(a.parentSecrets))
	deferredSecrets := startup.deferredSecrets
	profileValues, profileErr := startup.profileValues, startup.profileErr
	statusSecrets := append(profileValues.allSecrets(), secretEnvs...)
	statusSecrets = append(statusSecrets, inheritedSecrets(a.inheritedEnvs)...)
	for label, value := range masks {
		statusSecrets = append(statusSecrets, label+"="+value)
	}
	// A variable that the caller of a child run set can hold a secret as well.
	dag, runEnv := a.dag, slices.Concat(resolvedEnv.Env, a.dag.Params, a.extraEnvs)
	for _, entry := range a.inheritedEnvs {
		runEnv = append(runEnv, entry.Key+"="+entry.Value)
	}
	for i, value := range selectedSecrets(startupCtx, dag, runEnv, statusSecrets) {
		label := selectedSecretPrefix + strconv.Itoa(i)
		masks[label] = value
		statusSecrets = append(statusSecrets, label+"="+value)
	}
	a.lock.Lock()
	if a.stopRequest != nil || startupCtx.Err() != nil {
		a.lock.Unlock()
		return a.abortStartup(ctx, nil)
	}
	a.dag.Env = resolvedEnv.Env
	a.dag.RuntimeResolved = true
	a.binding = startup.binding
	if a.binding != nil && a.binding.connects {
		a.dag = onNode(a.dag)
	}
	a.profileName = startup.profileName
	a.profileResolvedAt = startup.profileResolvedAt
	a.profileEntries = startup.profileEntries
	stepResolver, _ := a.secretReferenceResolver.(runctx.StepSecretResolver)
	a.secretMaskerMu.Lock()
	a.secretMasker = newStatusSecretMasker(statusSecrets)
	a.statusSecrets = statusSecrets
	a.runSecrets = runctx.NewRunSecrets(deferredSecrets, stepResolver, func(ctx context.Context, secret string) []string {
		return selectedSecrets(ctx, dag, runEnv, []string{secret})
	})
	a.secretMaskerMu.Unlock()
	a.lock.Unlock()
	// The run log is run output, so it holds each secret only masked.
	ctx = logger.WithMasking(ctx, a.maskSecrets)
	for _, warning := range resolvedEnv.Warnings {
		logger.Warn(ctx, warning)
	}

	configScope := runtimeConfigScope(cmnvalue.GetEnvScope(ctx), a.dag.Env, profileValues, secretEnvs)

	// Extract trace context from environment variables if present
	// This must be done BEFORE initializing the tracer so sub DAGs
	// can continue the parent's trace
	if a.dag.OTel != nil && a.dag.OTel.Enabled {
		ctx = telemetry.ExtractTraceContext(ctx)
	}

	// Initialize OpenTelemetry tracer. A test run exports no trace.
	if a.testSideEffects == nil {
		tracer, err := telemetry.NewTracer(ctx, a.dag, configScope)
		if err != nil {
			logger.Warn(ctx, "Failed to initialize OpenTelemetry tracer", tag.Error(err))
			// Continue without tracing
		} else {
			a.tracer = tracer
			defer func() {
				if err := tracer.Shutdown(ctx); err != nil {
					logger.Warn(ctx, "Failed to shutdown OpenTelemetry tracer", tag.Error(err))
				}
			}()
		}
	}

	// Start root span for DAG execution
	var span trace.Span
	if a.tracer != nil && a.tracer.IsEnabled() {
		spanAttrs := []attribute.KeyValue{
			attribute.String("dag.name", a.dag.Name),
			attribute.String("dag.run_id", a.dagRunID),
		}
		if a.workerID != "" {
			spanAttrs = append(spanAttrs, attribute.String("dag.worker_id", a.workerID))
		}
		if a.parentDAGRun.Name != "" {
			spanAttrs = append(spanAttrs, attribute.String("dag.parent_run_id", a.parentDAGRun.ID))
			spanAttrs = append(spanAttrs, attribute.String("dag.parent_name", a.parentDAGRun.Name))
		}

		// For sub DAGs, ensure we're creating the span as a child of the parent context
		spanName := fmt.Sprintf("DAG: %s", a.dag.Name)
		ctx, span = a.tracer.Start(ctx, spanName, trace.WithAttributes(spanAttrs...))
		defer func() {
			// Set final status
			status := a.Status(ctx)
			span.SetAttributes(attribute.String("dag.status", status.Status.String()))
			span.End()
		}()
	}
	if spanContext := trace.SpanContextFromContext(ctx); spanContext.IsValid() {
		traceLogFields := []slog.Attr{
			tag.TraceID(spanContext.TraceID().String()),
			tag.SpanID(spanContext.SpanID().String()),
			tag.TraceFlags(spanContext.TraceFlags().String()),
		}
		centralLogFields = append(centralLogFields, traceLogFields...)
		ctx = logger.WithValues(ctx, traceLogFields...)
	}

	if startupCtx.Err() != nil {
		return a.abortStartup(ctx, nil)
	}
	initializationCtx, finishInitialization := bindStartupContext(ctx, startupCtx)
	defer finishInitialization()

	// Check if the DAG is already running.
	if err := a.checkIsAlreadyRunning(initializationCtx); err != nil {
		return err
	}

	if !a.dry {
		// Setup the attempt for the dag-run.
		// It's not required for dry-run mode.
		att, err := a.setupAttempt(initializationCtx)
		if err != nil {
			return fmt.Errorf("failed to setup execution history: %w", err)
		}
		attempt = att
		a.dagRunAttemptID = attempt.ID()
		if span != nil {
			span.SetAttributes(attribute.String("dag.attempt_id", a.dagRunAttemptID))
		}

		// Set the attemptID on the log writer factory if it supports it
		if a.logWriterFactory != nil {
			if setter, ok := a.logWriterFactory.(interface{ SetAttemptID(string) }); ok {
				setter.SetAttemptID(a.dagRunAttemptID)
			}
		}
	}

	// Resolve per-run work directory
	cleanupWorkDir, err := a.prepareWorkDir(initializationCtx, attempt)
	if err != nil {
		if startupCtx.Err() != nil {
			return a.abortStartup(ctx, attempt)
		}
		return err
	}
	if cleanupWorkDir != nil {
		defer cleanupWorkDir()
	}
	a.dagDir = a.resolveDAGDir()
	if a.artifactDir != "" {
		if err := os.MkdirAll(a.artifactDir, 0o750); err != nil {
			return fmt.Errorf("failed to create artifact directory: %w", err)
		}
	}

	// Initialize the runner and execution plan for the DAG.
	runner := a.newRunner(attempt)
	plan, err := a.setupPlan(ctx)
	if err != nil {
		return fmt.Errorf("failed to setup execution plan: %w", err)
	}
	a.lock.Lock()
	a.runner = runner
	a.plan = plan
	a.attempt = attempt
	stopRequested = a.stopRequest != nil || startupCtx.Err() != nil
	a.lock.Unlock()
	if stopRequested {
		return a.abortStartup(ctx, attempt)
	}
	if a.commands != nil {
		defer a.commands.Receive(ctx, a.Status(ctx).AttemptKey, a.receiveCommands)()
	}

	// Create a new environment for the dag-run.
	dagLoader := newDAGLoader(a.dag, a.dagLoader, a.remoteDAGLoader)

	subWorkflowRunner, err := a.createSubWorkflowRunner(initializationCtx)
	if err != nil {
		return err
	}

	payload, err := webhookPayload(a.dag.Params, a.dag.ParamsJSON)
	if err != nil {
		return err
	}
	defer payload.cleanup()

	contextOpts := []runtime.ContextOption{
		runtime.WithDAGLoader(dagLoader),
		runtime.WithRunStateStore(a.runStateStore),
		runtime.WithRootDAGRun(a.rootDAGRun),
		runtime.WithCallPath(a.callPath),
		runtime.WithRetryPath(a.retryPath),
		runtime.WithIncludeDownstream(a.includeDownstream),
		runtime.WithBypassPreconditions(a.bypassPreconditions),
		runtime.WithPersonRetries(a.personRetries()),
		runtime.WithAttemptID(a.dagRunAttemptID),
		runtime.WithWorkerID(a.workerID),
		runtime.WithNamespace(a.dagRunMgr.Namespace()),
		runtime.WithNamespaceID(a.dagRunMgr.NamespaceID()),
		runtime.WithLibrary(a.dagRunMgr.Library()),
		runtime.WithRecordingsDir(a.recordingsDir),
		runtime.WithNamespaceDataDir(a.namespaceDataDir),
		runtime.WithWikiDir(a.dagRunMgr.WikiDir()),
		runtime.WithTriggerType(a.triggerType),
		runtime.WithTriggerActor(a.triggerActor),
		runtime.WithA2AContextID(a.a2aContextID()),
		runtime.WithA2AContextKey(a.a2aContextKey()),
		runtime.WithRunStartedAt(contextTimeString(a.plan.StartAt())),
		runtime.WithParams(payload.params),
		runtime.WithRuntimeProfileValues(
			profileValues.defaultEnvs,
			profileValues.defaultSecrets,
			profileValues.selectedEnvs,
			profileValues.selectedSecrets,
		),
		runtime.WithSecrets(secretEnvs),
		runtime.WithMaskedSecrets(masks),
		runtime.WithRunSecrets(a.runSecrets),
		runtime.WithDefaultExecMode(a.defaultExecMode),
		runtime.WithRuntimeProfile(a.profileName, a.profileResolvedAt, a.profileEntries),
	}
	if scheduleTime := a.contextScheduleTime(); scheduleTime != "" {
		contextOpts = append(contextOpts,
			runtime.WithScheduleTime(scheduleTime),
			runtime.WithScheduleWindow(a.contextScheduleWindow()),
		)
	}
	contextOpts = append(contextOpts, runtime.WithDates(a.dates))
	if len(a.toolEnvs) > 0 {
		contextOpts = append(contextOpts, runtime.WithToolEnvs(a.toolEnvs...))
	}
	if len(a.extraEnvs) > 0 {
		contextOpts = append(contextOpts, runtime.WithEnvVars(a.extraEnvs...))
	}
	if payload.file != "" {
		contextOpts = append(contextOpts, runtime.WithWebhookPayloadFile(payload.file))
	}
	if payload.paramsJSON != nil {
		contextOpts = append(contextOpts, runtime.WithParamsJSON(*payload.paramsJSON))
	}
	if len(a.inheritedEnvs) > 0 {
		contextOpts = append(contextOpts, runtime.WithInheritedEnvs(a.inheritedEnvs))
	}
	if a.identitySource != nil && a.statusPusher != nil {
		a.identitySource = reportedIdentities{Source: a.identitySource, report: func(ctx context.Context, step string, retry int) error {
			return a.reportStepOnce(ctx, attempt, step, retry)
		}}
	}
	if conns := a.runConnections(); conns != nil {
		contextOpts = append(contextOpts, runtime.WithConnections(conns))
		if gateway := a.newModelGateway(); gateway != nil {
			contextOpts = append(contextOpts, runtime.WithModelGateway(gateway))
		}
	}
	contextOpts = append(contextOpts, runtime.WithIdentitySource(a.identitySource))
	// A step with an empty mcp_servers needs the gateway too, in a run that
	// declares no connection.
	if gateway := a.newMCPGateway(); gateway != nil {
		contextOpts = append(contextOpts, runtime.WithMCPGateway(gateway))
	}

	if a.workDir != "" {
		contextOpts = append(contextOpts, runtime.WithWorkDir(a.workDir))
	}
	if a.dagDir != "" {
		contextOpts = append(contextOpts, runtime.WithDAGDir(a.dagDir))
	}
	if a.artifactDir != "" {
		contextOpts = append(contextOpts, runtime.WithArtifactDir(a.artifactDir))
	}
	if a.skillsDir != "" {
		contextOpts = append(contextOpts, runtime.WithSkillsDir(a.skillsDir))
	}
	if a.skillFiles != nil {
		contextOpts = append(contextOpts, runtime.WithSkillFiles(a.skillFiles))
	}
	if a.agentRunOnWorker {
		contextOpts = append(contextOpts, runtime.WithAgentRunOnWorker(true))
	}
	if a.stateStore != nil {
		contextOpts = append(contextOpts, runtime.WithStateStore(a.stateStore))
	}
	if a.conversations != nil {
		contextOpts = append(contextOpts, runtime.WithConversations(a.conversations, a.runConversations(ctx, attempt)))
		// A run whose status goes to the coordinator has no store of
		// statuses here: the coordinator judges its turns.
		if a.statusPusher == nil {
			contextOpts = append(contextOpts, runtime.WithAttemptLiveness(&a.dagRunMgr))
		}
	}
	if a.materializationStore != nil {
		contextOpts = append(contextOpts, runtime.WithMaterializationStore(a.materializationStore))
	}
	if a.nodeSelector != nil {
		contextOpts = append(contextOpts, runtime.WithNodeSelector(a.nodeSelector))
	}
	if a.hostKeys != nil {
		contextOpts = append(contextOpts, runtime.WithHostKeys(a.hostKeys))
	}
	if a.binding != nil {
		contextOpts = append(contextOpts, runtime.WithBoundNode(a.binding.valueNode()))
	}
	if len(a.targetNodes) > 0 {
		contextOpts = append(contextOpts, runtime.WithTargetNodes(a.targetNodes, a.nodeList))
	}
	if a.noReuse {
		contextOpts = append(contextOpts, runtime.WithNoReuse(true))
	}
	if a.redirectRoot.Dir != "" {
		contextOpts = append(contextOpts, runtime.WithRedirectRoot(a.redirectRoot))
	}
	if a.secretValues != nil {
		contextOpts = append(contextOpts, runtime.WithSecretValues(a.secretValues))
	}
	if a.dagRunLogDir != "" {
		contextOpts = append(contextOpts, runtime.WithDAGRunLogDir(a.dagRunLogDir))
	}
	if a.dagRunArtifactDir != "" {
		contextOpts = append(contextOpts, runtime.WithDAGRunArtifactDir(a.dagRunArtifactDir))
	}
	if a.logWriterFactory != nil {
		contextOpts = append(contextOpts, runtime.WithLogWriterFactory(a.logWriterFactory))
	}
	ctx = runtime.NewContext(ctx, a.dag, a.dagRunID, a.logFile, contextOpts...)
	ctx = withDeclaredValues(ctx, payload.params, slices.Concat(
		profileValues.defaultEnvs, profileValues.selectedEnvs, profileValues.allSecrets(), a.extraEnvs,
	), secretEnvs)
	// Set even when empty, so an in-process child never reads its parent's.
	ctx = sshconn.WithSecretValues(ctx, credentials)
	ctx = runtimeexec.WithSubWorkflowRunner(ctx, subWorkflowRunner)
	if a.workspaceSeed != nil {
		ctx = runtimeexec.WithWorkspaceSeed(ctx, *a.workspaceSeed)
	} else {
		// An external child may inherit its parent's context but not its
		// workspace. Inline children carry their seed explicitly.
		ctx = runtimeexec.WithoutWorkspaceSeed(ctx)
	}
	ctx, closeSubDAGRunSchedulerLog, replacedLogger := a.withSubDAGRunSchedulerLogWriter(ctx)
	defer closeSubDAGRunSchedulerLog()

	if replacedLogger {
		ctx = logger.WithMasking(ctx, a.maskSecrets)
		ctx = logger.WithValues(ctx, centralLogFields...)
	}
	if a.isSubDAGRun.Load() {
		ctx = logger.WithValues(ctx,
			slog.String("root", a.rootDAGRun.String()),
			slog.String("parent", a.parentDAGRun.String()),
		)
	}
	attemptBoundaryLogger := logger.FromContext(ctx)
	if a.dagRunAttemptID != "" {
		ctx = logger.WithValues(ctx, tag.AttemptID(a.dagRunAttemptID))
	}
	initializationCtx, finishRuntimeInitialization := bindStartupContext(ctx, startupCtx)
	defer finishRuntimeInitialization()

	if cleaner, ok := subWorkflowRunner.(interface{ Cleanup(context.Context) error }); ok {
		defer func() {
			if err := cleaner.Cleanup(context.WithoutCancel(ctx)); err != nil {
				logger.Warn(ctx, "Failed to cleanup sub-workflow runner", tag.Error(err))
			}
		}()
	}

	// Handle dry execution.
	if a.dry {
		a.noteDryRunStartup(ctx, "params", paramsErr)
		if dotenvErr != nil {
			a.noteDryRunStartup(ctx, "dotenv", fmt.Errorf("failed to load dotenv: %w", dotenvErr))
		}
		a.noteDryRunStartup(ctx, "profile", profileErr)
		a.noteDryRunStartup(ctx, "secrets", secretErr)
		a.noteDryRunStartup(ctx, "nodes", nodeTargetingError(a.dag, a.boundNode))
		a.noteDryRunStartup(ctx, "node", startup.nodeErr)
		a.noteDryRunStartup(ctx, "connections", startup.connectionErr)
		a.lock.Lock()
		a.startupCancel = nil
		stopRequested = a.stopRequest != nil || startupCtx.Err() != nil
		a.lock.Unlock()
		if stopRequested {
			return context.Canceled
		}
		executionStarted = true
		return a.dryRun(ctx)
	}

	// initErr is used to capture any initialization errors that occur
	// before the agent starts running the DAG.
	var initErr error

	// Open the run file to write the status.
	if err := attempt.Open(initializationCtx); err != nil {
		return fmt.Errorf("failed to open execution history: %w", err)
	}

	defer func() {
		if startupCtx.Err() != nil && !executionStarted {
			stopRunningStatus()
			<-runningStatusDone
			runErr = a.recordStartupAbort(ctx, attempt)
		} else if initErr != nil {
			a.initFailed.Store(true)
			logger.Error(ctx, "Failed to initialize DAG execution", tag.Error(initErr))
			st := a.Status(ctx)
			st.Status = ir.Failed
			// No step ran to hold the reason, so the run's error holds it.
			st.Error = appendDAGRunError(st.Error, initErr)
			if a.secretMasker != nil {
				st.Error = a.secretMasker.MaskString(st.Error)
			}
			if st.FinishedAt == "" {
				st.FinishedAt = stringutil.FormatTime(time.Now())
			}
			if a.workDir != "" {
				if err := attempt.SnapshotWorkDir(context.WithoutCancel(ctx), a.workDir); err != nil {
					snapshotErr := fmt.Errorf("snapshot DAG-run work directory: %w", err)
					st.Error = appendDAGRunError(st.Error, snapshotErr)
					runErr = errors.Join(runErr, snapshotErr)
				}
			}
			if err := a.writeStatus(ctx, attempt, st); err != nil {
				runErr = errors.Join(runErr, fmt.Errorf("persist failed DAG-run status: %w", err))
			}
		}
		if err := attempt.Close(ctx); err != nil {
			logger.Error(ctx, "Failed to close DAG-run attempt", tag.Error(err))
		}
	}()

	if paramsErr != nil {
		initErr = paramsErr
		return initErr
	}
	if dotenvErr != nil {
		initErr = fmt.Errorf("failed to load dotenv: %w", dotenvErr)
		return initErr
	}

	// Evaluate SMTP and mail configs with environment variables and secrets.
	// This must happen AFTER attempt.Open() to avoid persisting expanded secrets.
	if err := a.evaluateMailConfigs(initializationCtx); err != nil {
		initErr = err
		return initErr
	}

	// Evaluate registry auth credentials with environment variables and secrets.
	if err := a.evaluateRegistryAuths(initializationCtx, credentials); err != nil {
		initErr = err
		return initErr
	}

	// Evaluate working directory with environment variables.
	if err := a.evaluateWorkingDir(initializationCtx); err != nil {
		initErr = err
		return initErr
	}

	if err := a.checkDAGDir(initializationCtx); err != nil {
		initErr = err
		return initErr
	}

	// Evaluate S3 configuration with environment variables and secrets.
	if err := a.evaluateS3Config(initializationCtx); err != nil {
		initErr = err
		return initErr
	}

	// Setup the reporter to send notifications (must be after mail config evaluation)
	if err := a.setupReporter(); err != nil {
		initErr = err
		return initErr
	}

	// The control socket listens before the run reads as running, so a stop
	// sent from then on reaches the run at once.
	if err := a.setupSocketServer(ctx); err != nil {
		initErr = fmt.Errorf("failed to setup unix socket server: %w", err)
		return initErr
	}
	listenerErrCh := make(chan error, 1)
	defer func() {
		if err := a.socketServer.Shutdown(context.WithoutCancel(ctx)); err != nil {
			logger.Error(ctx, "Failed to shutdown socket frontend", tag.Error(err))
		}
	}()
	go execWithRecovery(initializationCtx, func() {
		err := a.socketServer.Serve(initializationCtx, listenerErrCh)
		if err != nil && !errors.Is(err, sock.ErrServerRequestedShutdown) {
			if errors.Is(err, sock.ErrUnsupported) {
				return
			}
			logger.Error(ctx, "Failed to start socket frontend", tag.Error(err))
		}
	})

	// It returns error if it failed to start the unix socket server.
	var listenerErr error
	select {
	case listenerErr = <-listenerErrCh:
	case <-startupCtx.Done():
		return startupCtx.Err()
	}
	if err := listenerErr; err != nil {
		if errors.Is(err, sock.ErrUnsupported) {
			logger.Warn(ctx,
				"Unix socket transport unavailable; continuing without live status/control socket",
				tag.Error(err),
			)
		} else {
			initErr = fmt.Errorf("failed to start the unix socket server: %w", err)
			return initErr
		}
	}

	// Update the initial persisted status. A failed write is logged, and
	// later status writes record the run again.
	st := a.Status(ctx)
	st.Status = ir.Running
	_ = a.writeStatus(ctx, attempt, st)

	// If there was an error resolving secrets, stop execution here
	if secretErr != nil {
		initErr = secretErr // Stop execution if secret resolution failed
		return initErr
	}
	if profileErr != nil {
		initErr = profileErr
		return initErr
	}
	if err := nodeTargetingError(a.dag, a.boundNode); err != nil {
		initErr = err
		return initErr
	}
	if startup.nodeErr != nil {
		initErr = startup.nodeErr
		return initErr
	}
	if startup.connectionErr != nil {
		initErr = startup.connectionErr
		return initErr
	}

	// The steps of a resumed run may read as waiting before any runs, which
	// would tell the coordinator that this process has ended.
	st = a.Status(ctx)
	st.Status = ir.Running
	_ = a.writeStatus(ctx, attempt, st)

	// Ensure working directory exists
	if a.preparesForRealSteps() {
		if err := os.MkdirAll(a.evaluatedWorkingDir, 0o755); err != nil { //nolint:gosec // a working directory for the user's steps keeps the usual mode
			initErr = fmt.Errorf("failed to create working directory: %w", err)
			return initErr
		}
	}

	// Do not change the process working directory here. Agent runs can execute
	// concurrently in the same process, so step executors receive WorkingDir
	// through the runtime context and set per-command working directories.

	// Create a new container if the DAG has a container configuration.
	if a.dag.Container != nil && a.preparesForRealSteps() {
		// Expand environment variables in container fields
		expandedContainer, err := a.evalDAGContainer(initializationCtx)
		if err != nil {
			initErr = fmt.Errorf("failed to evaluate container config: %w", err)
			return initErr
		}
		// Use pre-evaluated registry auth credentials
		ctCfg, err := docker.LoadConfig(a.evaluatedWorkingDir, expandedContainer, a.evaluatedRegistryAuths)
		if err != nil {
			initErr = fmt.Errorf("failed to load container config: %w", err)
			return initErr
		}
		if a.dag.Resources.HasLimits() && !docker.ApplyResourceLimitsToConfig(ctCfg, a.dag.Resources.Limits) {
			logger.Warn(ctx, "Resource limits requested but cannot be applied to an existing container")
		}
		// Select the daemon (docker or podman) for the DAG-level container from the
		// service-level DAGU_CONTAINER_RUNTIME setting, the same selector used by
		// step-level container jobs and harness.run container steps. Empty
		// (docker/unset) preserves upstream client.FromEnv behavior.
		host, err := docker.ResolveDaemonHost(docker.ServiceRuntimeEnv())
		if err != nil {
			initErr = err
			return initErr
		}
		ctCfg.DaemonHost = host
		ctCli, err := docker.InitializeClient(initializationCtx, ctCfg)
		if err != nil {
			initErr = fmt.Errorf("failed to initialize container client: %w", err)
			return initErr
		}
		// Exec mode uses an existing container and does not create a new one.
		isExecMode := expandedContainer.IsExecMode()
		// The files of the steps' identities are mounted when the container is
		// created, and removed after it stops.
		var identityDir *runtime.IdentityDir
		if !isExecMode && runtime.DAGContainerNeedsIdentity(a.dag) && ctCli.CanMountIdentity() {
			if identityDir, err = runtime.NewIdentityDir(); err != nil {
				ctCli.Close(ctx)
				initErr = err
				return initErr
			}
			defer func() {
				if err := identityDir.Remove(); err != nil {
					logger.Error(ctx, "Failed to remove the identity directory of the run", tag.Error(err))
				}
			}()
			ctCfg.Identity = &runtime.StepIdentity{Dir: identityDir}
		}
		ctx = runtime.WithIdentityDir(ctx, identityDir)
		defer func() {
			// Only stop containers created for this DAG run.
			if !isExecMode {
				ctCli.StopContainerKeepAlive(ctx)
			}
			ctCli.Close(ctx)
		}()

		if !isExecMode {
			if err := ctCli.CreateContainerKeepAlive(initializationCtx); err != nil {
				initErr = fmt.Errorf("failed to create keepalive container: %w", err)
				return initErr
			}
		}

		// Set the container client in the context for the execution.
		ctx = docker.WithContainerClient(ctx, ctCli)
	}

	// Create SSH Client if the DAG has SSH configuration.
	if a.dag.SSH != nil && a.preparesForRealSteps() {
		var sshTimeout time.Duration
		if a.dag.SSH.Timeout != "" {
			parsed, err := time.ParseDuration(a.dag.SSH.Timeout)
			if err != nil {
				initErr = fmt.Errorf("invalid ssh timeout duration %q: %w", a.dag.SSH.Timeout, err)
				return initErr
			}
			sshTimeout = parsed
		}

		// Build bastion config if present
		var bastionCfg *sshconn.BastionConfig
		if a.dag.SSH.Bastion != nil {
			bastionCfg = &sshconn.BastionConfig{
				Host:    a.dag.SSH.Bastion.Host,
				Port:    a.dag.SSH.Bastion.Port,
				User:    a.dag.SSH.Bastion.User,
				SSHAuth: a.dag.SSH.Bastion.SSHAuth,
			}
		}

		sshConfig, err := evalDAGSSHConfig(initializationCtx, sshconn.Config{
			User:          a.dag.SSH.User,
			Host:          a.dag.SSH.Host,
			Port:          a.dag.SSH.Port,
			SSHAuth:       a.dag.SSH.SSHAuth,
			StrictHostKey: a.dag.SSH.StrictHostKey,
			KnownHostFile: a.dag.SSH.KnownHostFile,
			Shell:         a.dag.SSH.Shell,
			ShellArgs:     a.dag.SSH.ShellArgs,
			Timeout:       sshTimeout,
			Bastion:       bastionCfg,
		})
		if err != nil {
			initErr = fmt.Errorf("failed to evaluate ssh config: %w", err)
			return initErr
		}
		cli, err := sshconn.NewClient(ctx, &sshConfig)
		if err != nil {
			initErr = fmt.Errorf("failed to create ssh client: %w", err)
			return initErr
		}
		ctx = ssh.WithSSHClient(ctx, cli)
	}

	// A run bound to an inventory node reaches it as DAG-level ssh does.
	if a.binding != nil && a.binding.connects {
		var err error
		ctx, err = ssh.WithNodeConnection(ctx, a.binding.sshConfig(a.hostKeys))
		if err != nil {
			initErr = fmt.Errorf("failed to set up the connection to node %q: %w", a.binding.node.Name, err)
			return initErr
		}
	}

	// Start progress display if enabled
	if a.progressDisplay != nil {
		a.progressDisplay.Start()
		// Don't defer Stop() here - we'll do it after all updates are processed
	}

	// Setup channels to receive status updates for each node in the DAG.
	// It should receive node instance when the node status changes, for
	// example, when started, stopped, or cancelled, etc.
	progressCh := make(chan runtime.ProgressUpdate)
	progressDone := make(chan struct{})
	var progressDrained bool
	defer func() {
		if !progressDrained {
			close(progressCh)
			<-progressDone
		}
		if a.progressDisplay != nil {
			// Give a small delay to ensure final render
			time.Sleep(100 * time.Millisecond)
			a.progressDisplay.Stop()
		}
	}()
	// Distributed runs push status over the network rather than to a local
	// durability boundary, so senders are released before the push instead of
	// after it; waiting would stall every node transition on a round-trip.
	ackBeforeWrite := a.statusPusher != nil
	go execWithRecovery(ctx, func() {
		defer close(progressDone)
		for update := range progressCh {
			node := update.Node
			// A step retry can reset the failed node as soon as we acknowledge
			// this snapshot. Keep the original failure for mail and display.
			if node.Status() == ir.NodeFailed {
				node = runtime.NodeWithData(node.NodeData())
			}
			if ackBeforeWrite {
				update.Ack(nil)
			}
			status, writeErr := a.recordCurrentStatus(ctx, attempt)
			if !ackBeforeWrite {
				update.Ack(writeErr)
			}
			if !update.Restored {
				if err := a.reporter.reportStep(ctx, a.dag, status, node); err != nil {
					logger.Error(ctx, "Failed to report step", tag.Error(err))
				}
			}
			// Update progress display if enabled
			if a.progressDisplay != nil {
				// Convert runner node to models node
				nodeData := node.NodeData()
				modelNode := a.nodeToModelNode(nodeData)
				a.progressDisplay.UpdateNode(modelNode)
				a.progressDisplay.UpdateStatus(&status)
			}
		}
	})

	// Write the first status just after the start to store the running status.
	// If the DAG is already finished, skip it.
	runningStatusCtx, stopRunningStatus := context.WithCancel(ctx)
	runningStatusDone = make(chan struct{})
	go execWithRecovery(runningStatusCtx, func() {
		defer close(runningStatusDone)

		timer := time.NewTimer(waitForRunning)
		defer timer.Stop()
		snapshot := timer.C
		if a.runningStatusSnapshot != nil {
			snapshot = a.runningStatusSnapshot
		}

		select {
		case <-runningStatusCtx.Done():
			return
		case <-snapshot:
		}

		_, _ = a.recordCurrentStatus(ctx, attempt)
	})

	// Start the dag-run.
	attemptBoundaryCtx := logger.WithLogger(ctx, attemptBoundaryLogger)
	if a.retryTarget != nil {
		logger.Info(attemptBoundaryCtx, "DAG run retry started",
			tag.AttemptID(a.dagRunAttemptID),
			slog.String("retry-target-attempt-id", a.retryTarget.AttemptID),
		)
		for _, condition := range a.retryTarget.Conditions {
			// The coordinator adds a Runnable condition that is true to warn of
			// something in the run's log.
			if condition.Type == ir.DAGRunConditionRunnable && condition.Status == ir.DAGRunConditionStatusTrue {
				logger.Warn(attemptBoundaryCtx, condition.Message)
			}
		}
	} else {
		logger.Info(attemptBoundaryCtx, "DAG run started",
			tag.AttemptID(a.dagRunAttemptID),
			slog.Any("params", a.dag.Params),
		)
	}

	go execWithRecovery(ctx, func() {
		a.watchCancelRequested(ctx, attempt)
	})

	// Goroutines started above read ctx, so what only the steps need goes in a
	// context of their own.
	stepsCtx := ctx
	// Add registry authentication to context for docker executors
	if len(a.evaluatedRegistryAuths) > 0 {
		stepsCtx = docker.WithRegistryAuth(stepsCtx, a.evaluatedRegistryAuths)
	}

	// Add S3 configuration to context for S3 executors
	if a.evaluatedS3 != nil {
		stepsCtx = s3.WithS3Config(stepsCtx, a.evaluatedS3)
	}

	if a.dag.Sandbox != nil {
		sb, err := sandboxstep.Resolve(sharedValueContext(ctx), *a.dag.Sandbox)
		stepsCtx = sandboxstep.WithDAG(stepsCtx, sb, err)
	}

	if a.dag.Container == nil && a.dag.Resources.HasLimits() && a.preparesForRealSteps() {
		guard := resourcelimit.Start(ctx, resourcelimit.Options{
			DAGName:  a.dag.Name,
			DAGRunID: a.dagRunID,
			Limits:   a.dag.Resources.Limits,
		})
		result := guard.Result()
		if result.Warning != "" {
			logger.Warn(ctx, result.Warning)
		}
		if result.Enforced {
			logger.Info(ctx, "DAG run resource limits enabled",
				slog.String("enforcer", result.Enforcer),
				slog.String("cpu", a.dag.Resources.Limits.CPU),
				slog.String("memory", a.dag.Resources.Limits.Memory),
			)
			stepsCtx = resourcelimit.WithGuard(stepsCtx, guard)
			defer func() {
				if err := guard.Close(ctx); err != nil {
					logger.Warn(ctx, "Failed to clean up resource limits", tag.Error(err))
				}
			}()
		}
	}

	a.lock.Lock()
	a.startupCancel = nil
	stopRequested = a.stopRequest != nil || startupCtx.Err() != nil
	a.lock.Unlock()
	if stopRequested {
		stopRunningStatus()
		return context.Canceled
	}
	executionStarted = true
	stepsCtx, releaseSteps := a.stepsContext(stepsCtx)
	defer releaseSteps()
	// Browser steps that give the same browser.share name use one browser,
	// which stays open until the run ends.
	stepsCtx, closeBrowsers := browser.WithSharedBrowsers(stepsCtx)
	defer func() {
		if err := closeBrowsers(); err != nil {
			logger.Warn(ctx, "Failed to close shared browsers", tag.Error(err))
		}
	}()
	if a.dag.HasSandboxedStep() {
		defer func() {
			if err := sandboxstep.EndRun(context.WithoutCancel(ctx)); err != nil {
				logger.Warn(ctx, "Failed to delete the sandboxes of the DAG run", tag.Error(err))
			}
		}()
	}
	lastErr := a.runner.Run(stepsCtx, a.plan, progressCh)
	finishRunner()

	// Drain the progress goroutine before computing the final status.
	// This prevents the progress goroutine from overwriting the final
	// status with a stale intermediate status (e.g., "Running" instead
	// of "Failed") after the final writeStatus call below.
	close(progressCh)
	<-progressDone
	progressDrained = true
	stopRunningStatus()
	<-runningStatusDone

	// Update the persisted terminal status.
	finishedStatus := a.Status(ctx)
	// The run's deadline stops the run, which can end before the steps'
	// context, with a timer of its own for that deadline, sees it pass.
	if lastErr == nil && finishedStatus.Status == ir.Aborted && a.stoppedByDeadline.Load() {
		lastErr = ctx.Err()
	}

	if a.artifactFinalizer != nil && a.artifactDir != "" {
		artifactFinalizeStartedAt := time.Now()
		logger.Info(ctx, "Finalizing DAG run artifacts before writing terminal status",
			slog.String("artifact-dir", a.artifactDir),
		)
		finalizeCtx, cancelFinalize := context.WithTimeout(context.WithoutCancel(ctx), artifactFinalizeTimeout)
		defer cancelFinalize()
		if err := a.artifactFinalizer.Finalize(finalizeCtx, finishedStatus.AttemptID, a.artifactDir); err != nil {
			logger.Error(ctx, "Failed to finalize DAG run artifacts before writing terminal status",
				tag.Error(err),
				slog.String("artifact-dir", a.artifactDir),
				slog.Duration("elapsed", time.Since(artifactFinalizeStartedAt)),
			)
			uploadErr := fmt.Errorf("upload artifacts: %w", err)
			if finishedStatus.Status.IsSuccess() {
				a.saveFailed.Store(true)
				finishedStatus.Status = ir.Failed
			}
			if finishedStatus.Error != "" {
				finishedStatus.Error = fmt.Sprintf("%s; failed to upload artifacts: %v", finishedStatus.Error, err)
			} else {
				finishedStatus.Error = fmt.Sprintf("failed to upload artifacts: %v", err)
			}
			if lastErr != nil {
				lastErr = errors.Join(lastErr, uploadErr)
			} else {
				lastErr = uploadErr
			}
		} else {
			logger.Info(ctx, "Finished DAG run artifact finalization; terminal status can be written",
				slog.String("artifact-dir", a.artifactDir),
				slog.Duration("elapsed", time.Since(artifactFinalizeStartedAt)),
			)
		}
	}

	// Send final progress update if enabled
	if a.progressDisplay != nil {
		// Update all nodes with their final status
		for _, node := range finishedStatus.Nodes {
			a.progressDisplay.UpdateNode(node)
		}
		a.progressDisplay.UpdateStatus(&finishedStatus)
	}

	// Log execution summary
	logger.Info(ctx, "DAG run finished",
		tag.Status(finishedStatus.Status.String()),
		slog.String("started-at", finishedStatus.StartedAt),
		slog.String("finished-at", finishedStatus.FinishedAt),
	)

	if err := attempt.SnapshotWorkDir(context.WithoutCancel(ctx), a.workDir); err != nil {
		snapshotErr := fmt.Errorf("snapshot DAG-run work directory: %w", err)
		if finishedStatus.Status.IsSuccess() {
			a.saveFailed.Store(true)
			finishedStatus.Status = ir.Failed
		}
		finishedStatus.Error = appendDAGRunError(finishedStatus.Error, snapshotErr)
		lastErr = errors.Join(lastErr, snapshotErr)
	}
	// Collect and write step outputs BEFORE finalizing status (per spec). The
	// outcome is settled here, and only a successful run has results.
	if dagOutputs := a.buildOutputs(ctx, &finishedStatus); dagOutputs != nil {
		if err := attempt.RecordOutputs(ctx, dagOutputs); err != nil {
			logger.Error(ctx, "Failed to write outputs", tag.Error(err))
		}
	}

	// The errors added since Status masked it are masked too.
	a.maskStatusSecrets(&finishedStatus)

	// Terminal status releases remote execution, so notification delivery must finish first.
	if err := a.reporter.send(ctx, a.dag, finishedStatus, lastErr); err != nil {
		logger.Error(ctx, "Mail notification failed", tag.Error(err))
	}

	a.statusWriteMu.Lock()
	err = a.writeStatus(ctx, attempt, finishedStatus)
	a.statusWriteMu.Unlock()
	if err != nil {
		logger.Error(ctx, "Failed to persist terminal DAG-run status", tag.Error(err))
		lastErr = errors.Join(lastErr, err)
	}

	// Stream scheduler log to coordinator if remote logging is configured.
	if a.logWriterFactory != nil {
		if streamer, ok := a.logWriterFactory.(runtime.SchedulerLogStreamer); ok {
			if err := streamer.StreamSchedulerLog(ctx, a.logFile); err != nil {
				logger.Warn(ctx, "Failed to stream scheduler log", tag.Error(err))
			}
		}
	}

	a.lastErr = lastErr

	// Mark the agent finished.
	a.finished.Store(true)

	// Return the last error on the dag-run.
	return lastErr
}

// shouldDelayTerminalStatus keeps local terminal snapshots behind Run's final
// write so outputs are ready when completion becomes visible. Remote pushes
// preserve their existing delays for pending finalizers.
func (a *Agent) shouldDelayTerminalStatus(status ir.Status) bool {
	switch status {
	case ir.Waiting:
		return true
	case ir.NotStarted, ir.Running, ir.Queued:
		return false
	case ir.Failed, ir.Aborted, ir.Succeeded, ir.PartiallySucceeded, ir.Rejected:
		if a.statusPusher == nil {
			return true
		}
		if a.reporter != nil {
			if mailConfig, _ := a.reporter.selectMailConfig(a.dag, ir.DAGRunStatus{Status: status}, nil); mailConfig != nil {
				return true
			}
		}
		if a.artifactFinalizer != nil && a.artifactDir != "" {
			return true
		}
		if a.handlerFetchesSecret() || a.handlerGetsIdentity() {
			return true
		}
		_, streamsSchedulerLog := a.logWriterFactory.(runtime.SchedulerLogStreamer)
		return streamsSchedulerLog
	default:
		return false
	}
}

// handlerFetchesSecret reports whether a handler that runs after the steps
// fetches a registry secret when it starts (Spec 103). The fetch needs the
// lease of the attempt, which a terminal status ends, so the terminal status
// waits for the handlers.
func (a *Agent) handlerFetchesSecret() bool {
	a.secretMaskerMu.Lock()
	deferring := a.runSecrets != nil
	a.secretMaskerMu.Unlock()
	if !deferring {
		return false
	}
	return a.anyFinalHandler(func(handler ir.Step) bool {
		return slices.ContainsFunc(a.dag.SecretScopeOf(handler).Names, a.dag.StepFetchesSecret)
	})
}

// handlerGetsIdentity reports whether a handler that runs after the steps gets
// identity tokens (Spec 116), which need the lease as well.
func (a *Agent) handlerGetsIdentity() bool {
	return a.anyFinalHandler(func(handler ir.Step) bool { return len(a.dag.IdentitiesOf(handler)) > 0 })
}

// anyFinalHandler reports whether match holds for a handler that runs after
// the steps.
func (a *Agent) anyFinalHandler(match func(ir.Step) bool) bool {
	handlers := a.dag.HandlerOn
	return slices.ContainsFunc([]*ir.Step{handlers.Success, handlers.Failure, handlers.Abort, handlers.Exit}, func(handler *ir.Step) bool {
		return handler != nil && match(*handler)
	})
}

// nodeToModelNode converts a runner NodeData to an ir.Node.
func (a *Agent) nodeToModelNode(nodeData runtime.NodeData) *ir.Node {
	subRuns := make([]ir.SubDAGRun, len(nodeData.State.SubRuns))
	for i, child := range nodeData.State.SubRuns {
		subRuns[i] = ir.SubDAGRun(child)
	}

	return &ir.Node{
		Step:             nodeData.Step,
		Stdout:           nodeData.State.Stdout,
		Stderr:           nodeData.State.Stderr,
		WorkingDir:       nodeData.State.WorkingDir,
		StartedAt:        stringutil.FormatTime(nodeData.State.StartedAt),
		FinishedAt:       stringutil.FormatTime(nodeData.State.FinishedAt),
		Status:           nodeData.State.Status,
		RetriedAt:        stringutil.FormatTime(nodeData.State.RetriedAt),
		RetryCount:       nodeData.State.RetryCount,
		DoneCount:        nodeData.State.DoneCount,
		Error:            errorString(nodeData.State.Error),
		Build:            nodeData.State.Build,
		SubRuns:          subRuns,
		OutputVariables:  nodeData.State.OutputVariables,
		OutputsValue:     nodeData.State.OutputsValue,
		StepOutputsValue: nodeData.State.StepOutputsValue,
		AgentState:       nodeData.State.AgentState,
		AgentSession:     ir.CloneAgentSession(nodeData.State.AgentSession),
	}
}

// envSliceToMap converts environment variable slices ("KEY=value") to a map.
func envSliceToMap(envSlices ...[]string) map[string]string {
	result := make(map[string]string)
	for _, envs := range envSlices {
		for _, env := range envs {
			if key, value, found := strings.Cut(env, "="); found {
				result[key] = value
			}
		}
	}
	return result
}

// runtimeConfigScope adds to base the values that a run has before its context,
// in run environment precedence. Each entry keeps whether it is a secret.
func runtimeConfigScope(base *cmnvalue.EnvScope, dagEnv []string, profileValues resolvedProfileValues, secretEnvs []string) *cmnvalue.EnvScope {
	return base.
		WithEntries(envSliceToMap(profileValues.defaultEnvs), cmnvalue.EnvSourceDAGEnv).
		WithEntries(envSliceToMap(profileValues.defaultSecrets), cmnvalue.EnvSourceSecret).
		WithEntries(envSliceToMap(dagEnv), cmnvalue.EnvSourceDAGEnv).
		WithEntries(envSliceToMap(profileValues.selectedEnvs), cmnvalue.EnvSourceDAGEnv).
		WithEntries(envSliceToMap(profileValues.selectedSecrets), cmnvalue.EnvSourceSecret).
		WithEntries(envSliceToMap(secretEnvs), cmnvalue.EnvSourceSecret)
}

// errorString returns the error message or empty string if err is nil.
func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// collectOutputs gathers the outputs of the run of status for outputs.json, as
// runtime.RunOutputs states.
func (a *Agent) collectOutputs(ctx context.Context, status *ir.DAGRunStatus) map[string]string {
	// Steps and lifecycle handlers both publish to the run's outputs.
	nodes := a.runner.NodesInRunOrder(a.plan)
	data := make([]runtime.NodeData, 0, len(nodes))
	for _, node := range nodes {
		data = append(data, node.NodeData())
	}
	outputs := runtime.RunOutputs(data, status)

	// Warn if total size exceeds 1MB
	if len(outputs) > 0 {
		totalSize := 0
		for k, v := range outputs {
			totalSize += len(k) + len(v)
		}
		if totalSize > 1024*1024 {
			logger.Warn(ctx, "Outputs size exceeds 1MB",
				slog.Int("size", totalSize),
				slog.Int("count", len(outputs)),
			)
		}
	}

	return outputs
}

// buildOutputs creates the full DAGRunOutputs structure with metadata.
// Returns nil if no outputs were collected.
func (a *Agent) buildOutputs(ctx context.Context, status *ir.DAGRunStatus) *ir.DAGRunOutputs {
	outputs := a.collectOutputs(ctx, status)

	if len(outputs) == 0 {
		return nil
	}

	// Mask any secrets in output values to prevent exposing sensitive data
	// Use EnvScope.AllSecrets() for unified source tracking
	rCtx := runtime.GetDAGContext(ctx)
	// Convert secret envs map to the format expected by masker
	var secretEnvs []string
	for k, v := range rCtx.EnvScope.AllSecrets() {
		secretEnvs = append(secretEnvs, k+"="+v)
	}
	// A value that a step fetched is not in the scope of the run.
	secretEnvs = append(secretEnvs, a.runSecrets.Pairs()...)
	if len(secretEnvs) > 0 {
		masker := masking.NewMasker(masking.SourcedEnvVars{
			Secrets: secretEnvs,
		})

		// Mask each output value
		for key, value := range outputs {
			outputs[key] = masker.MaskString(value)
		}
	}

	// Serialize params to JSON
	var paramsJSON string
	if len(a.dag.Params) > 0 {
		if data, err := json.Marshal(a.dag.Params); err == nil {
			paramsJSON = string(data)
		}
	}

	return &ir.DAGRunOutputs{
		Metadata: ir.OutputsMetadata{
			DAGName:     a.dag.Name,
			DAGRunID:    a.dagRunID,
			AttemptID:   a.dagRunAttemptID,
			Status:      status.Status.String(),
			CompletedAt: stringutil.FormatTime(time.Now()),
			Params:      paramsJSON,
		},
		Outputs: outputs,
	}
}

// DryRunChecks returns the problems a dry run recorded, in run order.
// It is empty when the run recorded none.
func (a *Agent) DryRunChecks() []runtime.DryRunCheck {
	a.lock.RLock()
	runner := a.runner
	plan := a.plan
	checks := slices.Clone(a.dryStartupChecks)
	a.lock.RUnlock()

	if runner != nil {
		checks = append(checks, runner.DryRunChecks(plan)...)
	}
	return checks
}

// noteDryRunStartup warns about a problem preparing the run, such as a secret
// that does not resolve, which the real run fails on before any step starts.
// Like a step check it never fails the dry run, since the real run may
// resolve it on the host where it runs.
func (a *Agent) noteDryRunStartup(ctx context.Context, field string, err error) {
	if err == nil {
		return
	}
	logger.Warn(ctx, "Dry run: run may fail on this host", tag.Error(err))
	a.lock.Lock()
	a.dryStartupChecks = append(a.dryStartupChecks, runtime.DryRunCheck{Field: field, Message: err.Error()})
	a.lock.Unlock()
}

func (a *Agent) PrintSummary(ctx context.Context) {
	// Always print tree-structured summary after execution
	status := a.Status(ctx)

	// Create a minimal DAG object for the tree renderer
	dag := &ir.DAG{Name: status.Name}

	// Enable colors if stdout is a terminal
	config := output.DefaultConfig()
	config.ColorEnabled = term.IsTerminal(int(os.Stdout.Fd()))
	if a.expandSubRuns {
		config.SubRunResolver = a.subRunResolver(ctx)
	}

	renderer := output.NewRenderer(config)
	summary := renderer.RenderDAGStatus(dag, &status)

	// Write to stdout and sync to ensure output is flushed before program exit
	_, _ = os.Stdout.WriteString(summary)
	_, _ = os.Stdout.WriteString("\n")
	_ = fileutil.Sync(os.Stdout)
}

// subRunResolver resolves sub-run status under this run's root so PrintSummary
// can render child step trees inline.
func (a *Agent) subRunResolver(ctx context.Context) output.SubRunResolver {
	root := a.rootDAGRun
	if root.ID == "" {
		root = ir.NewDAGRunRef(a.dag.Name, a.dagRunID)
	}
	return func(sub ir.SubDAGRun) (*ir.DAGRunStatus, error) {
		return a.dagRunMgr.FindSubDAGRunStatus(ctx, root, sub.DAGRunID)
	}
}

// Status collects the current running status of the DAG and returns it.
func (a *Agent) Status(ctx context.Context) ir.DAGRunStatus {
	// Lock to avoid race condition.
	a.lock.RLock()
	defer a.lock.RUnlock()

	source := a.statusSourceTarget()
	parallelItem := a.parallelItem
	if parallelItem == "" && source != nil {
		parallelItem = source.ParallelItem
	}

	// Handle case where runner wasn't initialized (early failure in Run())
	if a.runner == nil {
		var statusOpts []ir.StatusOption
		if source != nil {
			statusOpts = append(statusOpts, ir.WithRetriedRun(source), ir.WithRetriedSteps(source))
			if a.stepRetry != "" {
				// The run still owes the steps that the retry was to run again.
				// Without a plan, the retry fails for the reason of err.
				if plan, err := a.setupRetryPlan(ctx); err == nil {
					statusOpts = append(statusOpts, transform.WithNodes(plan.NodeData()))
				}
			}
		}
		if a.evaluatedWorkingDir != "" {
			statusOpts = append(statusOpts, ir.WithWorkingDir(a.evaluatedWorkingDir))
		}
		statusOpts = append(statusOpts,
			ir.WithAttemptID(a.dagRunAttemptID),
			ir.WithHierarchyRefs(a.rootDAGRun, a.parentDAGRun),
			ir.WithArchiveDir(a.artifactDir),
			ir.WithTriggerType(a.triggerType),
			ir.WithTriggerActor(a.triggerActor),
			ir.WithParallelItem(parallelItem),
			ir.WithBoundNode(a.boundNode),
			ir.WithBoundWorker(a.boundWorker()),
			ir.WithTargetNodes(a.targetNodes),
			ir.WithNodeListRecord(a.nodeListRecord()),
			ir.WithAutoRetryCount(a.currentAutoRetryCount()),
			ir.WithPIDStartedAt(currentPIDStartedAt()),
			ir.WithRuntimeProfile(a.profileName, a.profileResolvedAt, a.profileEntries),
			ir.WithDAGDefinitionID(a.definitionID),
			ir.WithDefinitionDigest(a.definitionDigest),
			ir.WithNoReuse(a.noReuse),
			ir.WithFinishedAt(a.startupFinishedAt),
		)
		statusOpts = append(statusOpts, a.slotStatusOptions(source)...)
		runStatus := ir.Failed
		if !a.startupFinishedAt.IsZero() {
			runStatus = ir.Aborted
		}
		status := ir.NewStatusBuilder(a.dag).
			Create(a.dagRunID, runStatus, os.Getpid(), time.Time{}, statusOpts...)
		a.maskStatusSecrets(&status)
		return status
	}

	runnerStatus := a.runner.Status(ctx, a.plan)
	finishedAt := a.plan.FinishAt()
	if !a.startupFinishedAt.IsZero() {
		runnerStatus = ir.Aborted
		finishedAt = a.startupFinishedAt
	} else if a.initFailed.Load() || a.saveFailed.Load() {
		runnerStatus = ir.Failed
	} else if runnerStatus == ir.NotStarted && a.plan.IsStarted() {
		// Match the status to the execution plan.
		runnerStatus = ir.Running
	}

	var opts []ir.StatusOption
	if source != nil {
		opts = append(opts, ir.WithRetriedRun(source))
	}
	opts = append(opts,
		ir.WithFinishedAt(finishedAt),
		transform.WithNodes(a.plan.NodeData()),
		ir.WithAnswers(a.runner.Answers()),
		ir.WithLogFilePath(a.logFile),
		ir.WithWorkingDir(a.evaluatedWorkingDir),
		ir.WithArchiveDir(a.artifactDir),
		transform.WithOnInitNode(a.runner.HandlerNode(ir.HandlerOnInit)),
		transform.WithOnExitNode(a.runner.HandlerNode(ir.HandlerOnExit)),
		transform.WithOnSuccessNode(a.runner.HandlerNode(ir.HandlerOnSuccess)),
		transform.WithOnFailureNode(a.runner.HandlerNode(ir.HandlerOnFailure)),
		transform.WithOnAbortNode(a.runner.HandlerNode(ir.HandlerOnAbort)),
		transform.WithOnWaitNode(a.runner.HandlerNode(ir.HandlerOnWait)),
		ir.WithAttemptID(a.dagRunAttemptID),
		ir.WithHierarchyRefs(a.rootDAGRun, a.parentDAGRun),
		ir.WithPreconditionResults(a.runner.PreconditionResults()),
		ir.WithWorkerID(a.workerID),
		ir.WithTriggerType(a.triggerType),
		ir.WithTriggerActor(a.triggerActor),
		ir.WithParallelItem(parallelItem),
		ir.WithBoundNode(a.boundNode),
		ir.WithBoundWorker(a.boundWorker()),
		ir.WithTargetNodes(a.targetNodes),
		ir.WithNodeListRecord(a.nodeListRecord()),
		ir.WithAutoRetryCount(a.currentAutoRetryCount()),
		ir.WithPIDStartedAt(currentPIDStartedAt()),
		ir.WithRuntimeProfile(a.profileName, a.profileResolvedAt, a.profileEntries),
		ir.WithDAGDefinitionID(a.definitionID),
		ir.WithDefinitionDigest(a.definitionDigest),
		ir.WithNoReuse(a.noReuse),
	)
	opts = append(opts, a.slotStatusOptions(source)...)
	if runnerStatus == ir.Aborted {
		// No step of the run holds this error.
		if err := a.runner.IncompleteError(ctx, a.plan); err != nil {
			opts = append(opts, ir.WithIncomplete(err.Error()))
		}
	}

	// Create the status object to record the current status.
	status := ir.NewStatusBuilder(a.dag).
		Create(
			a.dagRunID,
			runnerStatus,
			os.Getpid(),
			a.plan.StartAt(),
			opts...,
		)
	a.maskStatusSecrets(&status)
	return status
}

func currentPIDStartedAt() int64 {
	currentPIDStartedAtOnce.Do(func() {
		startedAt, ok := procutil.StartTime(os.Getpid())
		if ok {
			currentPIDStartedAtValue = startedAt
		}
	})
	return currentPIDStartedAtValue
}

func (a *Agent) currentAutoRetryCount() int {
	if a.retryTarget == nil {
		return 0
	}
	return a.retryTarget.AutoRetryCount
}

// resumes reports whether the run goes on from the checkpoint at which it waited.
func (a *Agent) resumes() bool {
	return a.retryTarget != nil && a.retryTarget.Status == ir.Queued && a.retryTarget.Resume
}

// personRetries reports whether a person asked to run the failed steps of the run
// again. A person who answers a step that waits decides nothing about the others,
// so a run that goes on after such an answer is no retry of a person.
func (a *Agent) personRetries() bool {
	if !a.parentDAGRun.Zero() {
		return a.callerPersonRetries
	}
	return a.retryTarget != nil && !a.retryTarget.QueuedForAutoRetry() && !a.resumes() && !a.retryPath.ContinuesRuns()
}

func (a *Agent) statusSourceTarget() *ir.DAGRunStatus {
	return a.retryTarget
}

// a2aContextID is the contextId stored with the run's A2A task, or empty.
func (a *Agent) a2aContextID() string {
	if source := a.statusSourceTarget(); source != nil {
		return source.A2AContextID
	}
	return ""
}

func (a *Agent) a2aContextKey() string {
	if source := a.statusSourceTarget(); source != nil {
		return source.A2AContextKey
	}
	return ""
}

func (a *Agent) contextScheduleTime() string {
	var raw string
	if source := a.statusSourceTarget(); source != nil && source.ScheduleTime != "" {
		raw = source.ScheduleTime
	} else {
		raw = a.scheduleTime
	}
	return contextTimeValue(raw)
}

// contextScheduleWindow returns the window of the slot contextScheduleTime
// names: the one recorded on the retried status, else the one this run was
// started with.
func (a *Agent) contextScheduleWindow() ir.ScheduleWindow {
	if source := a.statusSourceTarget(); source != nil && source.ScheduleTime != "" {
		return source.ScheduleWindow()
	}
	return a.scheduleWindow
}

// resolveDates sets the run's dates: those recorded on the run it
// continues, else those it was started with, else resolved now from its
// slot, once, so that every attempt reads the same values. A run of a DAG
// with dates that has no slot first takes the default slot of its creation.
func (a *Agent) resolveDates(ctx context.Context) error {
	source := a.statusSourceTarget()
	if source != nil && source.Dates != nil {
		a.setDates(source.Dates)
		return nil
	}
	if a.dates != nil || len(a.dag.Dates) == 0 {
		return nil
	}
	createdAt := time.Now()
	if source != nil && source.CreatedAt > 0 {
		createdAt = time.UnixMilli(source.CreatedAt)
	}
	cfg := config.GetConfig(ctx)
	calendars := spec.NewCalendarSource(cfg.Paths.CalendarsDir)
	if a.contextScheduleTime() == "" {
		if slot, ok := rundates.DefaultSlot(a.dag, a.profileName, cfg.Core.Location, calendars, createdAt); ok {
			a.lock.Lock()
			a.scheduleTime, a.scheduleWindow, a.defaultSlot = slot.ScheduleTime, slot.Window, true
			a.lock.Unlock()
		}
	}
	dates, err := rundates.Resolve(rundates.Request{
		DAG:          a.dag,
		Profile:      a.profileName,
		ScheduleTime: a.contextScheduleTime(),
		Window:       a.contextScheduleWindow(),
		Inherited:    a.slotInherited(source),
		CreatedAt:    createdAt,
		Location:     cfg.Core.Location,
		Calendars:    calendars,
	})
	if err != nil {
		return err
	}
	a.setDates(dates)
	return nil
}

// evaluateDeferredParams gives the params whose eval waits for the run their
// values, from the run's dates and the context it has at creation. The eval
// runs without the agent's lock, so a stop request can cancel ctx.
func (a *Agent) evaluateDeferredParams(ctx context.Context) error {
	a.lock.RLock()
	dag, dates := a.dag, a.dates
	a.lock.RUnlock()
	if len(dag.DeferredParams) == 0 {
		return nil
	}
	runContext := runctx.CreationContext(dag.Name, a.dagRunID, a.contextScheduleTime(), a.contextScheduleWindow())
	evaluated, err := spec.EvaluateDeferredParams(ctx, dag.Clone(), dates, runContext)
	if err != nil {
		return fmt.Errorf("failed to evaluate params: %w", err)
	}
	a.lock.Lock()
	a.dag = evaluated
	a.lock.Unlock()
	if a.progressDisplay != nil {
		a.progressDisplay.SetDAGRunInfo(a.dagRunID, strings.Join(evaluated.Params, " "))
	}
	return nil
}

// slotInherited reports whether the run's slot came from its parent run,
// rather than being the default slot of the run's own schedule.
func (a *Agent) slotInherited(source *ir.DAGRunStatus) bool {
	if a.parentDAGRun.Zero() || a.defaultSlot {
		return false
	}
	return source == nil || !source.DefaultSlot
}

func (a *Agent) setDates(dates []ir.DateValue) {
	a.lock.Lock()
	defer a.lock.Unlock()
	a.dates = dates
}

// slotStatusOptions records the slot and window that the run was started with,
// unless it continues a run that has its own, and the dates that were settled
// as it started. The caller holds the lock.
func (a *Agent) slotStatusOptions(source *ir.DAGRunStatus) []ir.StatusOption {
	var opts []ir.StatusOption
	if a.scheduleTime != "" && (source == nil || source.ScheduleTime == "") {
		opts = append(opts,
			ir.WithScheduleTime(a.scheduleTime),
			ir.WithScheduleWindow(a.scheduleWindow),
			ir.WithDefaultSlot(a.defaultSlot),
		)
	}
	if a.dates != nil {
		opts = append(opts, ir.WithDates(a.dates))
	}
	return opts
}

func contextTimeValue(raw string) string {
	if raw == "" {
		return ""
	}
	t, err := stringutil.ParseTime(raw)
	if err != nil {
		return raw
	}
	return contextTimeString(t)
}

func contextTimeString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (a *Agent) prepareWorkDir(ctx context.Context, attempt runstate.Attempt) (func(), error) {
	if a.workDir != "" {
		return nil, a.prepareWorkspace(ctx, a.workspaceSeed != nil)
	}
	if attempt == nil {
		return nil, nil
	}

	keep := a.keepsFiles()
	var waited os.FileInfo
	if keep {
		// The next call makes the directory again when it is gone.
		waited, _ = os.Stat(a.retryTarget.WorkingDir)
	}
	var err error
	a.workDir, err = attempt.MaterializeWorkDir(ctx)
	if err != nil {
		return nil, fmt.Errorf("materialize DAG-run work directory: %w", err)
	}
	if a.workDir != "" {
		if keep {
			if keep, err = a.checkKeptFiles(waited); err != nil {
				return nil, err
			}
		}
		return nil, a.prepareWorkspace(ctx, keep)
	}

	// The work directory gets a random name, so that no other user can make
	// it first in the shared temp folder.
	pattern := fmt.Sprintf("dagu_%s_%s-", fileutil.SafeKey(a.dag.Name), a.dagRunID)
	a.workDir, err = os.MkdirTemp("", pattern)
	if err != nil {
		return nil, fmt.Errorf("failed to create work directory: %w", err)
	}
	cleanup := func() {
		if err := fileutil.RemoveAll(a.workDir); err != nil {
			logger.Warn(ctx, "Failed to remove temp work dir", tag.Error(err))
		}
	}
	if err := a.prepareWorkspace(ctx, false); err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

// prepareWorkspace puts the file dependencies of the DAG into the run's work
// directory, and runs the DAG there. With keep, the directory has the files
// already, such as those that the run waited with, which a person may have
// reviewed, and they stay as they are.
func (a *Agent) prepareWorkspace(ctx context.Context, keep bool) error {
	if keep && a.workspaceSeed == nil && runtimeexec.HasDAGFileDependencies(a.dag) {
		// The inline child DAGs get the files from here too.
		a.runInWorkDir()
		if len(a.dag.LocalDAGs) == 0 {
			return nil
		}
	}
	if a.workspaceSeed == nil {
		prepare := runtimeexec.PrepareLocalDAGWorkspace
		if dispatch.IsRemoteWorkerID(a.workerID) {
			prepare = runtimeexec.PrepareDAGWorkspace
		}
		seed, err := prepare(ctx, a.dag)
		if err != nil {
			return err
		}
		a.workspaceSeed = seed
	}
	if a.workspaceSeed == nil {
		return nil
	}
	if a.workDir == "" {
		return fmt.Errorf("DAG file dependencies require a run working directory")
	}
	if !keep {
		var err error
		if a.retryTarget != nil {
			err = overlayWorkspace(a.workspaceSeed, a.workDir)
		} else {
			err = workspacebundle.Extract(
				a.workspaceSeed.Archive,
				a.workDir,
				a.workspaceSeed.Descriptor,
				workspacebundle.DefaultLimits(),
			)
		}
		if err != nil {
			return fmt.Errorf("materialize DAG file dependencies: %w", err)
		}
	}
	a.runInWorkDir()
	return nil
}

func (a *Agent) runInWorkDir() {
	a.dag = a.dag.Clone()
	a.dag.WorkingDir = a.workDir
	a.dag.WorkingDirExplicit = true
}

func appendDAGRunError(current string, err error) string {
	if current == "" {
		return err.Error()
	}
	return current + "; " + err.Error()
}

// writeStatus writes the current status to storage.
// When statusPusher is set, it pushes to the coordinator.
// Otherwise, it writes to local storage via the run-state attempt.
func (a *Agent) writeStatus(ctx context.Context, attempt runstate.Attempt, status ir.DAGRunStatus) error {
	if a.statusPusher != nil {
		pushed, _ := attempt.(*pushedAttempt)
		status, sent := pushed.withChatMessages(status)
		if err := a.pushStatus(ctx, status); err != nil {
			return err
		}
		pushed.markPushed(sent)
		a.reportedStatus.Store(&status)
		return nil
	}
	if err := a.writeStatusLocally(ctx, attempt, status); err != nil {
		return err
	}
	a.settleTurnReceipts(ctx, status)
	return nil
}

// settleTurnReceipts drops the receipts of the conversation turns whose step
// has ended in status, which the store now holds. The receipt of an aborted
// step stays, so that a retry of the run ends the step with the kept answer.
// One that could not be dropped is tried again after the next write, if any.
func (a *Agent) settleTurnReceipts(ctx context.Context, status ir.DAGRunStatus) {
	if a.plan == nil {
		return
	}
	for _, ended := range status.Nodes {
		if ended.Status == ir.NodeAborted || !ended.Status.IsDone() && !ended.Status.IsWaiting() {
			continue
		}
		// A step that runs again by now has a newer turn, whose end status does
		// not hold.
		node := a.plan.GetNodeByName(ended.Step.Name)
		if node == nil || node.Status() != ended.Status {
			continue
		}
		if err := node.SettleTurnReceipt(ctx); err != nil {
			logger.Warn(ctx, "Failed to settle the conversation turn of a step that ended", tag.Step(ended.Step.Name), tag.Error(err))
		}
	}
}

func (a *Agent) recordCurrentStatus(ctx context.Context, attempt runstate.Attempt) (ir.DAGRunStatus, error) {
	a.statusWriteMu.Lock()
	defer a.statusWriteMu.Unlock()

	status := a.Status(ctx)
	// A suppressed write reports success: the terminal status it withholds is
	// written, and synced, by the final writeStatus at the end of Run.
	if a.finished.Load() || a.shouldDelayTerminalStatus(status.Status) {
		return status, nil
	}
	return status, a.writeStatus(ctx, attempt, status)
}

// recordAnswer writes the current status for the answer to a command. The run is
// running until its plan finishes, also while no step of it runs. The write after
// that takes no more answers.
func (a *Agent) recordAnswer(ctx context.Context, attempt runstate.Attempt) error {
	a.statusWriteMu.Lock()
	defer a.statusWriteMu.Unlock()

	if a.plan.IsFinished() {
		return dagrun.ErrStepsEnded
	}
	status := a.Status(ctx)
	status.Status = ir.Running
	if a.statusPusher == nil {
		return a.writeStatus(ctx, attempt, status)
	}
	// A push that failed can still have reached the coordinator, and the sender then
	// reads the answer there. So the run acts on the answer, or drops it, only once it
	// knows. It is stopped when it does not reach its coordinator for as long.
	retryCtx, cancel := context.WithTimeout(ctx, dagrun.DefaultStaleLeaseThreshold)
	defer cancel()
	policy := backoff.NewExponentialBackoffPolicy(answerPushRetryInterval)
	policy.MaxInterval = answerPushRetryMaxInterval
	return backoff.Retry(retryCtx, func(context.Context) error {
		return a.writeStatus(ctx, attempt, status)
	}, policy, func(err error) bool {
		var rejected runtime.AttemptRejected
		return !errors.As(err, &rejected)
	})
}

// runConversations returns the conversations of the run of attempt, or nil
// when it keeps none. A run whose status goes to the coordinator starts a
// turn only once the coordinator holds a status of its attempt.
func (a *Agent) runConversations(ctx context.Context, attempt runstate.Attempt) dagrun.RunConversations {
	if attempt == nil {
		return nil
	}
	conversations, err := a.conversations.Of(dagrun.AttemptDir(attempt))
	if err != nil {
		// A chat step of an agent CLI then fails its turn.
		logger.Warn(ctx, "The run keeps no agent conversations", tag.Error(err))
		return nil
	}
	if conversations != nil && a.statusPusher != nil {
		conversations = reportedConversations{RunConversations: conversations, report: func(ctx context.Context) error {
			return a.reportStatusOnce(ctx, attempt)
		}}
	}
	return conversations
}

// reportStatusOnce pushes the current status of the run unless the
// coordinator already accepted a status of its attempt. The status pushes
// of a run go out after its steps move on, and a failed push leaves the
// run going, so a step that needs the coordinator to know the attempt
// calls it first.
func (a *Agent) reportStatusOnce(ctx context.Context, attempt runstate.Attempt) error {
	if a.reportedStatus.Load() != nil {
		return nil
	}
	_, err := a.recordCurrentStatus(ctx, attempt)
	return err
}

// reportStepOnce pushes the current status of the run unless the latest one
// that the coordinator accepted shows step at its retry count, not ended.
// A status withheld until the handlers end is pushed as running.
func (a *Agent) reportStepOnce(ctx context.Context, attempt runstate.Attempt, step string, retry int) error {
	if reported := a.reportedStatus.Load(); reported != nil {
		node, err := reported.NodeByName(step)
		if err != nil {
			node = &ir.Node{}
		}
		if node.RetryCount == retry && !node.Status.IsDone() {
			return nil
		}
	}
	a.statusWriteMu.Lock()
	defer a.statusWriteMu.Unlock()

	if a.finished.Load() {
		return nil
	}
	status := a.Status(ctx)
	// The run goes on until its handlers end.
	if a.shouldDelayTerminalStatus(status.Status) {
		status.Status = ir.Running
	}
	return a.writeStatus(ctx, attempt, status)
}

func (a *Agent) pushStatus(ctx context.Context, status ir.DAGRunStatus) error {
	pushCtx := context.WithoutCancel(ctx)
	timeout := remoteStatusPushTimeout
	if status.Status.IsTerminal() {
		timeout = remoteTerminalStatusPushTimeout
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		pushCtx, cancel = context.WithTimeout(pushCtx, timeout)
		defer cancel()
	}
	if err := a.statusPusher.Push(pushCtx, status); err != nil {
		logger.Error(ctx, "Failed to push status to coordinator", tag.Error(err))
		var rejectedErr runtime.AttemptRejected
		if errors.As(err, &rejectedErr) && !a.finished.Load() {
			logger.Warn(ctx, "Coordinator rejected the worker attempt; stopping execution",
				slog.String("reason", rejectedErr.AttemptRejectedReason()),
			)
			// The progress consumer must remain available while cleanup runs.
			a.requestStop(context.Background(), syscall.SIGTERM, true)
		}
		return err
	}
	return nil
}

func (a *Agent) writeStatusLocally(ctx context.Context, attempt runstate.Attempt, status ir.DAGRunStatus) error {
	if attempt == nil {
		return nil
	}
	if err := attempt.RecordStatus(ctx, status); err != nil {
		logger.Error(ctx, "Failed to write status to local storage", tag.Error(err))
		return err
	}
	return nil
}

// watchCancelRequested is a goroutine that watches for cancel requests
func (a *Agent) watchCancelRequested(ctx context.Context, attempt runstate.Attempt) {
	interval := cancelRequestPollInterval
	if a.cancelRequestPoll > 0 {
		interval = a.cancelRequestPoll
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			// Only signal if the agent hasn't finished yet.
			// This handles cancellation from the worker via heartbeat CancelledRuns.
			// If the agent already finished normally, sending an extra SIGTERM is unnecessary.
			if !a.finished.Load() {
				// The run's logger stays, so the stop is logged where the run logs.
				stopCtx := context.WithoutCancel(ctx)
				// A run the runner already ended aborted, as on an unmet
				// precondition, is not stopped by the deadline.
				if errors.Is(ctx.Err(), context.DeadlineExceeded) && !a.runnerAborted(ctx) {
					stopCtx = context.WithValue(stopCtx, deadlineStopKey{}, true)
				}
				a.stopChildren(stopCtx, syscall.SIGTERM, true)
			}
			return
		case <-ticker.C:
			stop, commands, _ := attempt.Commands(ctx)
			if stop {
				a.stopChildren(ctx, syscall.SIGTERM, true)
			}
			// An answer is saved with the status, and that write can stall. The
			// next check for a stop must not wait for it.
			if len(commands) > 0 && a.commandMu.TryLock() {
				go execWithRecovery(ctx, func() {
					defer a.commandMu.Unlock()
					_ = a.answerCommands(ctx, attempt, commands)
				})
			}
		}
	}
}

type endHandlersKey struct{}

// WithEndHandlers returns a copy of ctx for a run that has to end at once,
// its handlers and those of the runs it starts in process too, when end is
// done. Cancelling ctx itself is a stop, which lets the handlers go on.
func WithEndHandlers(ctx, end context.Context) context.Context {
	return context.WithValue(ctx, endHandlersKey{}, end)
}

// stepsContext returns the context the run's steps and handlers run on.
// Cancelling ctx stops the run, as a worker does: the runner records a forced
// stop and then ends the context of the steps, so a step that returns as soon
// as its context ends is aborted, not failed. The returned context itself goes
// on, because a stop does not end a handler, until the context given to
// [WithEndHandlers] ends. A deadline of ctx reaches it unchanged. The returned
// func releases the context.
func (a *Agent) stepsContext(ctx context.Context) (context.Context, func()) {
	parent, cancelDeadline := context.WithoutCancel(ctx), context.CancelFunc(func() {})
	if deadline, ok := ctx.Deadline(); ok {
		parent, cancelDeadline = context.WithDeadline(parent, deadline)
	}
	stepsCtx, cancel := context.WithCancel(parent)
	runner, plan := a.runner, a.plan
	forceStop := func() {
		runner.Stop(context.WithoutCancel(ctx), plan, cmdutil.ForceTermination(), nil, false)
	}
	stop := context.AfterFunc(ctx, func() {
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			forceStop()
		}
	})
	stopEnd := func() bool { return true }
	if end, ok := ctx.Value(endHandlersKey{}).(context.Context); ok {
		stopEnd = context.AfterFunc(end, func() {
			forceStop()
			cancel()
		})
	}
	return stepsCtx, func() {
		stop()
		stopEnd()
		cancel()
		cancelDeadline()
	}
}

// Signal requests that running child processes stop.
func (a *Agent) Signal(ctx context.Context, sig os.Signal) {
	a.stopChildren(ctx, sig, false)
}

// wait before read the running status
const waitForRunning = time.Millisecond * 100
const artifactFinalizeTimeout = 3 * time.Minute

// cancelRequestPollInterval is how often a run checks for a durable cancel
// request.
const cancelRequestPollInterval = 5 * time.Second

// stopResendInterval is how often a stop that is under way is sent again to
// the steps, until they stop or the cleanup time ends.
const stopResendInterval = 5 * time.Second

// answerPushRetryInterval and answerPushRetryMaxInterval pace the pushes of a status
// with a new answer.
const (
	answerPushRetryInterval    = 100 * time.Millisecond
	answerPushRetryMaxInterval = 2 * time.Second
)

var remoteStatusPushTimeout = 5 * time.Second
var remoteTerminalStatusPushTimeout = 3 * time.Minute

// Simple regular expressions for request routing
var (
	statusRe = regexp.MustCompile(`^/status[/]?$`)
	stopRe   = regexp.MustCompile(`^/stop[/]?$`)
)

// commandTimeout is how long the run waits for the decision on a command. A
// command without one stays in the control log for the next look.
const commandTimeout = 2 * time.Second

// takeCommands reads the control log now and does what it asks.
func (a *Agent) takeCommands(ctx context.Context) error {
	a.lock.RLock()
	attempt := a.attempt
	a.lock.RUnlock()
	stop, commands, err := attempt.Commands(ctx)
	if stop {
		a.requestStop(ctx, syscall.SIGTERM, true)
	}
	if len(commands) == 0 {
		return err
	}
	a.commandMu.Lock()
	defer a.commandMu.Unlock()
	return errors.Join(err, a.answerCommands(ctx, attempt, commands))
}

// receiveCommands answers commands that the coordinator of a run on a worker passes on.
// It does not wait for the answers. While it still answers others, it drops commands,
// since the coordinator sends them again.
func (a *Agent) receiveCommands(ctx context.Context, commands []dagrun.Command) {
	a.lock.RLock()
	attempt := a.attempt
	a.lock.RUnlock()
	if !a.commandMu.TryLock() {
		return
	}
	go execWithRecovery(ctx, func() {
		defer a.commandMu.Unlock()
		_ = a.answerCommands(ctx, attempt, commands)
	})
}

// answerCommands answers the commands of the control log, and removes those
// whose answer is saved. The caller holds a.commandMu.
func (a *Agent) answerCommands(ctx context.Context, attempt runstate.Attempt, commands []dagrun.Command) error {
	a.lock.RLock()
	runner, plan := a.runner, a.plan
	a.lock.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	var answered []dagrun.Command
	var errs []error
	for _, cmd := range commands {
		if err := runner.AnswerCommand(ctx, plan, cmd); err != nil {
			errs = append(errs, err)
			continue
		}
		answered = append(answered, cmd)
	}
	errs = append(errs, attempt.RemoveCommands(ctx, answered))
	return errors.Join(errs...)
}

// HandleHTTP handles HTTP requests via unix socket.
func (a *Agent) HandleHTTP(ctx context.Context) sock.HTTPHandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch {
		case r.Method == http.MethodGet && statusRe.MatchString(r.URL.Path):
			// Return the current status of the dag-run.
			dagStatus := a.Status(ctx)
			dagStatus.Status = ir.Running
			statusJSON, err := json.Marshal(dagStatus)
			if err != nil {
				encodeError(w, err)
				return
			}
			w.WriteHeader(http.StatusOK)
			// Another process of the Dagu user, such as an agent CLI, can
			// read the socket, so no field of the response holds a secret of
			// the run (Spec 103).
			_, _ = w.Write([]byte(a.maskSecrets(string(statusJSON))))
		case r.Method == http.MethodPost && r.URL.Path == runtime.CommandsPath:
			err := a.takeCommands(ctx)
			if errors.Is(err, dagrun.ErrStepsEnded) {
				_, _ = w.Write([]byte(runtime.StepsEndedReply))
				return
			}
			if err != nil {
				logger.Info(ctx, "Commands wait for the next look at the control log", tag.Error(err))
			}
			_, _ = w.Write([]byte("OK"))
		case r.Method == http.MethodPost && stopRe.MatchString(r.URL.Path):
			// Handle Stop request for the dag-run. The stop is recorded
			// before the reply, so a run still starting up when the caller
			// reads OK starts no step.
			logger.Info(ctx, "Stop request received")
			a.requestStop(ctx, syscall.SIGTERM, true)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("OK"))
		default:
			// Unknown request
			encodeError(
				w, &httpError{Code: http.StatusNotFound, Message: "Not found"},
			)
		}
	}
}

// setupReporter setups the reporter to send the report to the user.
func (a *Agent) setupReporter() error {
	// Lock to prevent race condition.
	a.lock.Lock()
	defer a.lock.Unlock()

	var senderFn SenderFn
	if a.evaluatedSMTP != nil {
		config, err := mailerConfigFromSMTP(a.evaluatedSMTP)
		if err != nil {
			return fmt.Errorf("invalid smtp config: %w", err)
		}
		senderFn = mailer.New(config).Send
		if name := a.evaluatedSMTP.Connection; name != "" {
			senderFn = a.connectionSender(name, config)
		}
	} else {
		senderFn = func(ctx context.Context, _ string, _ []string, subject, _ string, _ []string) error {
			logger.Debug(ctx, "Mail notification is disabled",
				slog.String("subject", subject),
			)
			return nil
		}
	}

	a.reporter = newReporter(senderFn, reporterConfig{
		ErrorMail:  a.evaluatedErrorMail,
		InfoMail:   a.evaluatedInfoMail,
		WaitMail:   a.evaluatedWaitMail,
		RecordOnly: a.testSideEffects != nil,
	})
	return nil
}

// connectionSender returns a sender that signs in to the SMTP server of cfg
// with the token of the connection named name. The connection is resolved
// when a notification is sent, so a run that sends none reads no record.
func (a *Agent) connectionSender(name string, cfg mailer.Config) SenderFn {
	return func(ctx context.Context, from string, to []string, subject, body string, attachments []string) error {
		auth, err := mailauth.Resolve(ctx, a.runConnections(), name)
		if err != nil {
			return fmt.Errorf("smtp: %w", err)
		}
		signed, err := auth.SignSMTP(cfg)
		if err != nil {
			return fmt.Errorf("smtp: %w", err)
		}
		client := mailer.New(signed)
		return auth.Do(ctx, func() error { return client.Send(ctx, from, to, subject, body, attachments) })
	}
}

// Notifications returns the mail notifications a run with TestSideEffects
// would have sent, in the order the run reached them. It returns nil for any
// other run.
func (a *Agent) Notifications() []Notification {
	a.lock.RLock()
	defer a.lock.RUnlock()
	return a.reporter.notifications()
}

// preparesForRealSteps reports whether the run sets up what real steps need:
// the working directory, the DAG-level container and SSH client, SSH
// credentials, and native resource limits. A workflow test run sets them up
// only when it has a real step.
func (a *Agent) preparesForRealSteps() bool {
	return a.testSideEffects == nil || a.testSideEffects.HasRealSteps
}

func mailerConfigFromSMTP(config *ir.SMTPConfig) (mailer.Config, error) {
	if config == nil {
		return mailer.Config{}, nil
	}
	return mailer.BuildConfig(config.Host, config.Port, config.Username, config.Password, config.OAuth)
}

// newRunner creates a runner instance for the dag-run.
func (a *Agent) newRunner(attempt runstate.Attempt) *runtime.Runner {
	// runnerLogDir is the directory to store the log files for each node in the dag-run.
	const dateTimeFormatUTC = "20060102_150405Z"
	ts := time.Now().UTC().Format(dateTimeFormatUTC)
	runnerLogDir := filepath.Join(a.logDir, "run_"+ts+"_"+a.dagRunAttemptID)

	autoRetryLimit := 0
	if a.dag.RetryPolicy != nil {
		autoRetryLimit = a.dag.RetryPolicy.Limit
	}

	attemptDir := ""
	if d, ok := attempt.(interface{ AttemptDir() string }); ok && !a.dry {
		attemptDir = d.AttemptDir()
	}

	cfg := &runtime.Config{
		LogDir:               runnerLogDir,
		AttemptDir:           attemptDir,
		MaxActiveSteps:       a.dag.MaxActiveSteps,
		Timeout:              a.dag.Timeout,
		Delay:                a.dag.Delay,
		Dry:                  a.dry,
		DAGRunID:             a.dagRunID,
		WorkerID:             a.workerID,
		MessagesHandler:      attempt, // Attempt implements ChatMessagesHandler
		OnInit:               a.dag.HandlerOn.Init,
		OnExit:               a.dag.HandlerOn.Exit,
		OnSuccess:            a.dag.HandlerOn.Success,
		OnFailure:            a.dag.HandlerOn.Failure,
		OnAbort:              a.dag.HandlerOn.Abort,
		OnWait:               a.dag.HandlerOn.Wait,
		MaterializationStore: a.materializationStore,
		NoReuse:              a.noReuse,
		DAGRunAutoRetryCount: a.currentAutoRetryCount(),
		DAGRunAutoRetryLimit: autoRetryLimit,
		DAGRunIsRoot:         a.parentDAGRun.Zero(),
		CheckNodeList:        a.checksNodeList(),
		SkipHandlers:         a.retryTarget != nil && a.retryTarget.SkipHandlers,
		ExecutorOverride:     a.executorOverride,
		ConditionOverride:    a.conditionOverride,
		SkipWaits:            a.skipWaits,
		KeepWaits:            a.keepWaits,
	}
	if attempt != nil {
		cfg.AttemptID = a.dagRunAttemptID
		cfg.SaveStatus = func(ctx context.Context) error { return a.recordAnswer(ctx, attempt) }
		readChild := func(ctx context.Context) func(runID string) (*ir.DAGRunStatus, error) {
			return func(runID string) (*ir.DAGRunStatus, error) {
				return a.dagRunMgr.FindSubDAGRunStatus(ctx, a.rootDAGRun, runID)
			}
		}
		cfg.ChildRefusal = func(ctx context.Context, cmd dagrun.Command) (reason, blocker string, err error) {
			return rerun.ChildRefusal(ctx, cmd, readChild(ctx))
		}
		cfg.ChangeChild = func(ctx context.Context, cmd dagrun.Command) (goesOn bool, reason string, err error) {
			return rerun.ChangeChild(ctx, cmd, readChild(ctx), func(status *ir.DAGRunStatus, mutate func(*ir.DAGRunStatus) error) (bool, error) {
				return a.dagRunMgr.ChangeSubDAGRun(ctx, a.rootDAGRun, status, mutate)
			})
		}
		if a.commands != nil {
			cfg.ChildRefusal = func(ctx context.Context, cmd dagrun.Command) (reason, blocker string, err error) {
				return a.commands.ChildRefusal(ctx, a.dagRunID, cmd)
			}
			cfg.ChangeChild = func(ctx context.Context, cmd dagrun.Command) (goesOn bool, reason string, err error) {
				return a.commands.ChangeChild(ctx, a.dagRunID, cmd)
			}
		}
		cfg.Decide = transform.Decide
		cfg.CheckAttemptStop = func(ctx context.Context) (bool, error) {
			stopped, _, err := attempt.Commands(ctx)
			if stopped {
				// Do not wait for cleanup: the graph loop has to finish first.
				a.requestStop(ctx, syscall.SIGTERM, true)
			}
			return stopped, err
		}
	}
	return runtime.New(cfg)
}

func (a *Agent) createSubWorkflowRunner(ctx context.Context) (runtimeexec.SubWorkflowRunner, error) {
	if a.subWorkflowRunnerFactory == nil {
		if a.registry != nil {
			logger.Debug(ctx, "Sub-workflow runner factory is not configured; running in local-only mode")
		}
		return nil, nil
	}

	return a.subWorkflowRunnerFactory(ctx)
}

func (a *Agent) withSubDAGRunSchedulerLogWriter(ctx context.Context) (context.Context, func(), bool) {
	if !a.isSubDAGRun.Load() || a.logFile == "" {
		return ctx, func() {}, false
	}
	if a.schedulerLogWriter != nil {
		ctx = logger.WithLogger(ctx, logger.NewLogger(logger.WithRunWriter(a.schedulerLogWriter), logger.WithConsoleFrom(ctx)))
		return ctx, func() {}, true
	}
	streamer, ok := a.logWriterFactory.(runtime.SchedulerLogStreamer)
	if !ok || streamer == nil {
		return ctx, func() {}, false
	}

	file, err := os.OpenFile(a.logFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		logger.Warn(ctx, "Failed to open sub DAG scheduler log file", tag.File(a.logFile), tag.Error(err))
		return ctx, func() {}, false
	}

	writer := streamer.NewSchedulerLogWriter(ctx, file)
	ctx = logger.WithLogger(ctx, logger.NewLogger(logger.WithRunWriter(writer), logger.WithConsoleFrom(ctx)))
	return ctx, func() {
		if err := writer.Close(); err != nil {
			logger.Warn(ctx, "Failed to close sub DAG scheduler log streamer", tag.Error(err))
		}
		if err := file.Close(); err != nil {
			logger.Warn(ctx, "Failed to close sub DAG scheduler log file", tag.File(a.logFile), tag.Error(err))
		}
	}, true
}

type resolvedProfileValues struct {
	defaultEnvs     []string
	defaultSecrets  []string
	selectedEnvs    []string
	selectedSecrets []string
}

func (v resolvedProfileValues) allSecrets() []string {
	out := make([]string, 0, len(v.defaultSecrets)+len(v.selectedSecrets))
	out = append(out, v.defaultSecrets...)
	out = append(out, v.selectedSecrets...)
	return out
}

// resolveProfile resolves inherited defaults and the selected runtime profile.
func (a *Agent) resolveProfile(ctx context.Context) (resolvedProfileValues, error) {
	var values resolvedProfileValues
	resolver := a.profileResolver
	if resolver == nil && a.profileStore == nil {
		if a.profileName == "" {
			return values, nil
		}
		return values, fmt.Errorf("profile store is not configured")
	}
	if resolver == nil {
		resolver = profilepkg.NewNamespaceResolver(a.profileStore, a.secretStore)
	}

	// A coordinator checks a worker's request against the DAG's workspace
	// label; a namespace resolver ignores the workspace.
	workspaceName, _ := workspace.WorkspaceNameFromLabels(a.dag.Labels)
	resolved, err := resolver.ResolveRuntime(ctx, profilepkg.RuntimeRequest{
		ProfileName: a.profileName,
		Workspace:   workspaceName,
	})
	if err != nil {
		return values, fmt.Errorf("failed to resolve runtime profile: %w", err)
	}
	if resolved == nil {
		return values, nil
	}

	values.defaultEnvs = resolved.Defaults.EnvVars(profilepkg.EntryKindVariable)
	values.defaultSecrets = resolved.Defaults.EnvVars(profilepkg.EntryKindSecret)
	values.selectedEnvs = resolved.Selected.EnvVars(profilepkg.EntryKindVariable)
	values.selectedSecrets = resolved.Selected.EnvVars(profilepkg.EntryKindSecret)
	if resolved.Selected != nil {
		a.profileName = resolved.Selected.Name
		logger.Info(ctx, "Resolved runtime profile",
			slog.String("profile", resolved.Selected.Name),
			tag.Count(len(resolved.Selected.Entries)),
		)
	}

	if resolved.Defaults != nil || resolved.Selected != nil {
		effective := profilepkg.MergeResolved("effective", resolved.Defaults, resolved.Selected)
		a.profileResolvedAt = contextTimeString(time.Now())
		a.profileEntries = profileEntries(effective)
	}

	return values, nil
}

func profileEntries(resolved *profilepkg.Resolved) []ir.RuntimeProfileEntry {
	if resolved == nil {
		return nil
	}
	entries := make([]ir.RuntimeProfileEntry, 0, len(resolved.Entries))
	for _, entry := range resolved.Entries {
		entries = append(entries, ir.RuntimeProfileEntry{
			Key:  entry.Key,
			Kind: string(entry.Kind),
		})
	}
	return entries
}

// resolveSecrets resolves all secrets defined in the DAG and returns them as
// environment variable strings in "NAME=value" format.
//
// In a DAG with step scope on a worker, a registry secret has two phases (Spec
// 103, "Resolution"): the run start checks it with no value, and a step that
// lists it fetches the value when it starts. resolveSecrets returns such a
// secret in deferred.
func (a *Agent) resolveSecrets(ctx context.Context, profileValues resolvedProfileValues) (resolved []string, deferred []secretref.Ref, err error) {
	if len(a.dag.Secrets) == 0 {
		return nil, nil, nil
	}
	if a.secretValues != nil {
		// The values are given: no secret waits for its step.
		values, err := secretsFromValues(a.dag.Secrets, a.secretValues)
		return values, nil, err
	}

	logger.Info(ctx, "Resolving secrets", tag.Count(len(a.dag.Secrets)))

	envScope := a.buildEnvScopeForSecrets(profileValues)
	secretCtx := cmnvalue.WithEnvScope(ctx, envScope)
	conns := a.runConnections()
	if conns != nil {
		secretCtx = providers.WithConnections(secretCtx, conns)
	}
	secretCtx = providers.WithIdentities(secretCtx, providers.Identities{
		DAG: a.dag.Identities, Connections: conns, Source: a.identitySource,
	})
	if a.dag.HasSandboxedStep() {
		secretCtx = providers.WithSandboxFolders(secretCtx, runtime.SandboxFolders(ctx))
	}

	baseDirs := a.buildSecretBaseDirs(ctx, envScope)
	secretRegistry := providers.NewRegistryWithReferenceResolver(a.secretReferenceResolver, baseDirs...)
	defer func() {
		if err := secretRegistry.Close(); err != nil {
			logger.Warn(ctx, "Failed to close secret providers", tag.Error(err))
		}
	}()

	refs := a.dag.Secrets
	if _, perStep := a.secretReferenceResolver.(runctx.StepSecretResolver); perStep {
		refs = nil
		for _, ref := range a.dag.Secrets {
			if !a.dag.StepFetchesSecret(ref.Name) {
				refs = append(refs, ref)
				continue
			}
			deferred = append(deferred, ref)
		}
		if err := secretRegistry.CheckAccessibility(secretCtx, deferred); err != nil {
			return nil, nil, fmt.Errorf("failed to check secrets: %w", err)
		}
	}

	resolvedSecrets, err := secretRegistry.ResolveAll(secretCtx, refs)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to resolve secrets: %w", err)
	}

	logger.Debug(ctx, "Secrets resolved successfully", tag.Count(len(resolvedSecrets)), slog.Int("deferred", len(deferred)))
	return resolvedSecrets, deferred, nil
}

// secretsFromValues returns each secret as NAME=value from values, by name.
func secretsFromValues(refs []secretref.Ref, values map[string]string) ([]string, error) {
	envs := make([]string, 0, len(refs))
	for _, ref := range refs {
		value, ok := values[ref.Name]
		if !ok {
			return nil, fmt.Errorf("failed to resolve secrets: no value for secret %q", ref.Name)
		}
		envs = append(envs, ref.Name+"="+value)
	}
	return envs, nil
}

// nodeReferenceResolver resolves a credential ref by the inventory node whose
// connection uses it, as a run on a worker reads node credentials (RFC 012
// §Reading the inventory from a run).
type nodeReferenceResolver interface {
	ResolveNodeReference(ctx context.Context, node string, ref secretref.Ref) (string, error)
}

// resolveCredentialRefs resolves the secret refs that SSH connections and
// registry logins read credentials from, the DAG's and those of the node a
// bound run reaches, once each, and returns the values keyed by ref.
func (a *Agent) resolveCredentialRefs(ctx context.Context, binding *nodeBinding) (map[string]string, error) {
	refs := append(slices.Clone(a.dag.CredentialRefs), binding.credentialRefs()...)
	if len(refs) == 0 || !a.preparesForRealSteps() {
		return nil, nil
	}
	if a.secretReferenceResolver == nil {
		ref := refs[0]
		return nil, fmt.Errorf("failed to resolve %s from secret ref %q: secret store is not configured", ref.Name, ref.Ref)
	}

	logger.Info(ctx, "Resolving credential secrets", tag.Count(len(refs)))
	nodeResolver, byNode := a.secretReferenceResolver.(nodeReferenceResolver)
	values := make(map[string]string, len(refs))
	for i, ref := range refs {
		if _, ok := values[ref.Ref]; ok {
			continue
		}
		var value string
		var err error
		// The refs after the DAG's are the bound node's.
		if byNode && i >= len(a.dag.CredentialRefs) {
			value, err = nodeResolver.ResolveNodeReference(ctx, binding.node.Name, ref)
		} else {
			value, err = a.secretReferenceResolver.ResolveReference(ctx, ref)
		}
		if err != nil {
			return nil, fmt.Errorf("failed to resolve %s from secret ref %q: %w", ref.Name, ref.Ref, err)
		}
		values[ref.Ref] = value
	}
	return values, nil
}

// credentialMaskPrefix starts the label of each credential value in the
// masked set. Maskers parse NAME=value pairs, and a ref holds neither "=" nor
// ":", so a label never splits a value and never collides with a variable.
const credentialMaskPrefix = "credential:" //nolint:gosec // A mask label prefix, not a credential.

// parentSecretMaskPrefix starts the label of each value of a secret of the
// parent run in the masked set.
const parentSecretMaskPrefix = "parent-secret:" //nolint:gosec // A mask label prefix, not a credential.

// parentSecretMasks labels each value of a secret of the parent run, for
// masking.
func parentSecretMasks(values []string) map[string]string {
	masks := make(map[string]string, len(values))
	for i, value := range values {
		if value != "" {
			masks[parentSecretMaskPrefix+strconv.Itoa(i)] = value
		}
	}
	return masks
}

// credentialMasks labels each resolved credential value by its ref, for
// masking.
func credentialMasks(values map[string]string) map[string]string {
	masks := make(map[string]string, len(values))
	for ref, value := range values {
		masks[credentialMaskPrefix+ref] = value
	}
	return masks
}

// buildEnvScopeForSecrets creates the EnvScope secrets resolve against: DAG
// env vars and runtime profile entries, in run environment precedence.
func (a *Agent) buildEnvScopeForSecrets(profileValues resolvedProfileValues) *cmnvalue.EnvScope {
	return runtimeConfigScope(cmnvalue.NewEnvScope(nil, true), a.dag.Env, profileValues, nil)
}

// buildSecretBaseDirs returns base directories for file-based secret resolution.
func (a *Agent) buildSecretBaseDirs(ctx context.Context, envScope *cmnvalue.EnvScope) []string {
	workingDir := envScope.ExpandPath(a.dag.WorkingDir)
	// Secrets resolve before the run context exists, so resolve value
	// references such as ${params.*} the same way steps do.
	if resolved, err := runtime.ResolveDAGWorkingDir(
		runtime.WithDAGContext(ctx, runtime.Context{DAG: a.dag, EnvScope: envScope}), a.dag,
	); err == nil && resolved != "" {
		workingDir = resolved
	}
	baseDirs := []string{workingDir}
	if a.dag.Location != "" {
		baseDirs = append(baseDirs, filepath.Dir(a.dag.Location))
	}
	return baseDirs
}

// withDeclaredValues returns ctx with the environment in which the DAG's own
// fields resolve. A child run in this process starts with the environment of
// the step that calls it. Here a name that the child or its run declares gets
// the value that the child's steps read, so only the other names come from the
// caller. A value such as https://${HOST} may still refer to one of those, and
// the field that reads the value resolves it.
//
// Besides the env of the DAG, the run declares its params, the values given by
// its profile and caller, and the secrets that have a value.
func withDeclaredValues(ctx context.Context, params, given, secrets []string) context.Context {
	rCtx := runtime.GetDAGContext(ctx)
	env, ok := runtime.LookupEnv(ctx)
	if !ok || env.DAGRunID == rCtx.DAGRunID {
		return ctx
	}
	child, dag := rCtx.DAG, *env.DAG
	// declared holds the names, each with whether it has a value.
	declared := make(map[string]bool)
	for name := range stringutil.KeyValuesToMap(slices.Concat(params, child.Env, given)) {
		declared[name] = true
	}
	if len(child.Params) > 0 {
		dag.ParamsJSON = child.ParamsJSON
		declared[runenv.EnvKeyDAGParamsJSON], declared[runenv.EnvKeyDAGParamsJSONCompat] = true, true
	}
	resolved := stringutil.KeyValuesToMap(secrets)
	for _, secret := range child.Secrets {
		_, declared[secret.Name] = resolved[secret.Name]
	}

	caller := settledValues(env.Scope, slices.Collect(maps.Keys(declared)))
	var entries []cmnvalue.EnvEntry
	for name, hasValue := range declared {
		entry, ok := rCtx.EnvScope.GetEntry(name)
		if !ok || !hasValue {
			continue
		}
		// REGION: ${REGION} without a value on the host asks for the caller's.
		if own, ok := caller.GetEntry(name); ok && refersTo(entry, name) {
			entry = resolvedEntry(entry, cmnvalue.NewEnvScope(nil, false).WithEnvEntries([]cmnvalue.EnvEntry{own}))
		}
		entries = append(entries, entry)
	}
	env.Scope = caller.Without(func(entry cmnvalue.EnvEntry) bool {
		_, ok := declared[entry.Key]
		return ok
	}).WithEnvEntries(entries)
	env.Dates = overlaid(env.Dates, rCtx.Dates)
	dag.Consts = overlaid(dag.Consts, child.Consts)
	dag.Params = slices.Concat(dag.Params, child.Params, params)
	env.DAG = &dag
	return runtime.WithEnv(ctx, env)
}

// settledValues returns the scope of the caller with each value that refers to
// one of names resolved, so that it doesn't take the child's value.
func settledValues(caller *cmnvalue.EnvScope, names []string) *cmnvalue.EnvScope {
	var settled []cmnvalue.EnvEntry
	for name := range caller.ToMap() {
		if entry, ok := caller.GetEntry(name); ok && refersTo(entry, names...) {
			settled = append(settled, resolvedEntry(entry, caller))
		}
	}
	return caller.WithEnvEntries(settled)
}

// refersTo reports whether the value of entry refers to one of names. The value
// of a secret is data.
func refersTo(entry cmnvalue.EnvEntry, names ...string) bool {
	return entry.Source != cmnvalue.EnvSourceSecret && cmnvalue.HasReferenceToName(entry.Value, names...)
}

// resolvedEntry returns entry with its value resolved on scope, or as it is if
// that fails.
func resolvedEntry(entry cmnvalue.EnvEntry, scope *cmnvalue.EnvScope) cmnvalue.EnvEntry {
	ctx := cmnvalue.TrackMaskedReads(context.Background())
	value, err := cmnvalue.NewResolver(cmnvalue.StaticScope{}, cmnvalue.RuntimeScope{Env: scope}).
		String(ctx, entry.Value, cmnvalue.DAGEnvCompletionField(entry.Key))
	if err == nil {
		entry.Value, entry.Masked = value, entry.Masked || cmnvalue.MaskedRead(ctx) != nil
	}
	return entry
}

// overlaid returns the values of base with those of top over them.
func overlaid[M ~map[string]any](base, top M) M {
	merged := make(M, len(base)+len(top))
	maps.Copy(merged, base)
	maps.Copy(merged, top)
	return merged
}

// evaluateMailConfigs evaluates SMTP and mail notification configs with
// environment variables and secrets. Results are stored in agent fields to
// avoid mutating the original DAG struct.
func (a *Agent) evaluateMailConfigs(ctx context.Context) error {
	vars := runtime.GetEnv(ctx).UserEnvsMap()

	// Evaluate SMTP config if defined
	if a.dag.SMTP != nil {
		evaluated, err := evalHostConfigObject(ctx, *a.dag.SMTP, vars, "smtp")
		if err != nil {
			return fmt.Errorf("failed to evaluate smtp config: %w", err)
		}
		a.evaluatedSMTP = &evaluated
	}

	// Evaluate error mail config if defined
	if a.dag.ErrorMail != nil {
		evaluated, err := evalHostConfigObject(ctx, *a.dag.ErrorMail, vars, "error_mail")
		if err != nil {
			return fmt.Errorf("failed to evaluate error mail config: %w", err)
		}
		a.evaluatedErrorMail = &evaluated
	}

	// Evaluate info mail config if defined
	if a.dag.InfoMail != nil {
		evaluated, err := evalHostConfigObject(ctx, *a.dag.InfoMail, vars, "info_mail")
		if err != nil {
			return fmt.Errorf("failed to evaluate info mail config: %w", err)
		}
		a.evaluatedInfoMail = &evaluated
	}

	// Evaluate wait mail config if defined
	if a.dag.WaitMail != nil {
		evaluated, err := evalHostConfigObject(ctx, *a.dag.WaitMail, vars, "wait_mail")
		if err != nil {
			return fmt.Errorf("failed to evaluate wait mail config: %w", err)
		}
		a.evaluatedWaitMail = &evaluated
	}

	return nil
}

func evalHostConfigObject[T any](ctx context.Context, obj T, vars map[string]string, path string) (T, error) {
	resolver := cmnvalue.NewResolver(cmnvalue.StaticScope{}, cmnvalue.RuntimeScope{Env: hostConfigScope(ctx, vars)})
	return resolveConfigObject(ctx, resolver, obj, cmnvalue.HostConfigObjectField(path))
}

// evalSSHConfig resolves the DAG-level SSH config with the steps[].with rules,
// because it supplies the connection defaults for SSH steps.
func evalSSHConfig(ctx context.Context, cfg sshconn.Config, vars map[string]string) (sshconn.Config, error) {
	resolver := runtime.ValueResolverWithScope(ctx, hostConfigScope(ctx, vars))
	return resolveConfigObject(ctx, resolver, cfg, cmnvalue.ExecutorConfigField("ssh"))
}

// evalDAGSSHConfig resolves the DAG-level SSH config. The login is for Dagu
// alone and resolves with every secret of the run. The remote shell reaches
// the command line of every step, so it resolves as a shared value.
func evalDAGSSHConfig(ctx context.Context, cfg sshconn.Config) (sshconn.Config, error) {
	resolved, err := evalSSHConfig(ctx, cfg, runtime.GetEnv(ctx).UserEnvsMap())
	if err != nil || !runtime.GetDAGContext(ctx).DAG.HasSecretStepScope() {
		return resolved, err
	}
	shared := sharedValueContext(ctx)
	shell, err := evalSSHConfig(shared, sshconn.Config{Shell: cfg.Shell, ShellArgs: cfg.ShellArgs}, runtime.GetEnv(shared).UserEnvsMap())
	if err != nil {
		return resolved, err
	}
	resolved.Shell, resolved.ShellArgs = shell.Shell, shell.ShellArgs
	return resolved, nil
}

// sharedValueContext returns ctx for a DAG-level value that reaches every
// step, such as the DAG container or working_dir: in a DAG with step scope or
// with an agent.run step the value resolves with no secret (Spec 103, "Step
// scope").
func sharedValueContext(ctx context.Context) context.Context {
	rCtx := runtime.GetDAGContext(ctx)
	if !rCtx.DAG.SharedValuesReadNoSecret() {
		return ctx
	}
	ctx = runtime.WithDAGContext(ctx, rCtx.SharedContext())
	return runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{}))
}

// evalDAGContainer resolves the DAG container, in which steps run, as a
// shared value.
func (a *Agent) evalDAGContainer(ctx context.Context) (ir.Container, error) {
	return docker.EvalContainerFields(sharedValueContext(ctx), *a.dag.Container)
}

func hostConfigScope(ctx context.Context, vars map[string]string) *cmnvalue.EnvScope {
	scope := cmnvalue.GetEnvScope(ctx)
	if scope == nil {
		env := runtime.GetEnv(ctx)
		scope = env.Scope
	}
	if len(vars) > 0 {
		if scope == nil {
			scope = cmnvalue.NewEnvScope(nil, false)
		}
		scope = scope.WithEntries(vars, cmnvalue.EnvSourceStepEnv)
	}
	return scope
}

func resolveConfigObject[T any](ctx context.Context, resolver cmnvalue.Resolver, obj T, field cmnvalue.Field) (T, error) {
	got, err := resolver.Object(ctx, obj, field)
	if err != nil {
		return obj, err
	}
	value, ok := got.(T)
	if !ok {
		return obj, fmt.Errorf("type assertion failed: expected %T, got %T", obj, got)
	}
	return value, nil
}

// evaluateRegistryAuths evaluates registry authentication credentials with
// environment variables and secrets, and with credentials, the values of the
// DAG's credential refs. Results are stored in agent fields to avoid mutating
// the original DAG struct.
func (a *Agent) evaluateRegistryAuths(ctx context.Context, credentials map[string]string) error {
	if len(a.dag.RegistryAuths) == 0 {
		return nil
	}

	vars := runtime.GetEnv(ctx).UserEnvsMap()
	a.evaluatedRegistryAuths = make(map[string]*ir.AuthConfig)

	for registry, auth := range a.dag.RegistryAuths {
		evaluatedAuth, err := evalHostConfigObject(ctx, *auth, vars, "registry_auth."+registry)
		if err != nil {
			return fmt.Errorf("failed to evaluate registry auth for %s: %w", registry, err)
		}
		login := evaluatedAuth.WithSecrets(credentials)
		a.evaluatedRegistryAuths[registry] = &login
	}

	return nil
}

// evaluateWorkingDir evaluates the working directory with environment variables.
// The result is stored in evaluatedWorkingDir to avoid mutating the original DAG.
func (a *Agent) evaluateWorkingDir(ctx context.Context) error {
	// If working_dir was not explicitly set and we have a per-run work dir,
	// use the work dir as the process working directory.
	if !a.dag.WorkingDirExplicit && a.workDir != "" {
		a.evaluatedWorkingDir = a.workDir
		return nil
	}

	// The working directory is that of every step.
	wd, err := runtime.ResolveDAGWorkingDir(sharedValueContext(ctx), a.dag)
	if err != nil {
		return fmt.Errorf("failed to evaluate working directory: %w", err)
	}
	a.evaluatedWorkingDir = wd

	return nil
}

// evaluateS3Config evaluates S3 configuration with environment variables and secrets.
// Results are stored in agent fields to avoid mutating the original DAG struct.
func (a *Agent) evaluateS3Config(ctx context.Context) error {
	if a.dag.S3 == nil {
		return nil
	}

	vars := runtime.GetEnv(ctx).UserEnvsMap()
	evaluated, err := evalHostConfigObject(ctx, *a.dag.S3, vars, "s3")
	if err != nil {
		return fmt.Errorf("failed to evaluate s3 config: %w", err)
	}
	a.evaluatedS3 = &evaluated
	return nil
}

// dryRun performs a dry-run of the DAG. It only simulates the execution of
// the DAG without running the actual command.
func (a *Agent) dryRun(ctx context.Context) error {
	// progressCh channel receives the node when the node status changes.
	// It provides a way to update the status in real-time efficiently.
	progressCh := make(chan runtime.ProgressUpdate)
	defer close(progressCh)

	go func() {
		for update := range progressCh {
			// A dry-run persists nothing, so the sender is released at once.
			update.Ack(nil)
			status := a.Status(ctx)
			_ = a.reporter.reportStep(ctx, a.dag, status, update.Node)
		}
	}()

	dagLoader := newDAGLoader(a.dag, a.dagLoader, a.remoteDAGLoader)
	contextOpts := []runtime.ContextOption{
		runtime.WithDAGLoader(dagLoader),
		runtime.WithRunStateStore(a.runStateStore),
		runtime.WithRootDAGRun(a.rootDAGRun),
		runtime.WithCallPath(a.callPath),
		runtime.WithRetryPath(a.retryPath),
		runtime.WithIncludeDownstream(a.includeDownstream),
		runtime.WithBypassPreconditions(a.bypassPreconditions),
		runtime.WithPersonRetries(a.personRetries()),
		runtime.WithAttemptID(a.dagRunAttemptID),
		runtime.WithWorkerID(a.workerID),
		runtime.WithNamespace(a.dagRunMgr.Namespace()),
		runtime.WithNamespaceID(a.dagRunMgr.NamespaceID()),
		runtime.WithLibrary(a.dagRunMgr.Library()),
		runtime.WithRecordingsDir(a.recordingsDir),
		runtime.WithNamespaceDataDir(a.namespaceDataDir),
		runtime.WithWikiDir(a.dagRunMgr.WikiDir()),
		runtime.WithTriggerType(a.triggerType),
		runtime.WithTriggerActor(a.triggerActor),
		runtime.WithA2AContextID(a.a2aContextID()),
		runtime.WithA2AContextKey(a.a2aContextKey()),
		runtime.WithRunStartedAt(contextTimeString(a.plan.StartAt())),
		runtime.WithParams(a.dag.Params),
	}
	if scheduleTime := a.contextScheduleTime(); scheduleTime != "" {
		contextOpts = append(contextOpts,
			runtime.WithScheduleTime(scheduleTime),
			runtime.WithScheduleWindow(a.contextScheduleWindow()),
		)
	}
	contextOpts = append(contextOpts, runtime.WithDates(a.dates))
	if a.dagDir != "" {
		contextOpts = append(contextOpts, runtime.WithDAGDir(a.dagDir))
	}
	if a.artifactDir != "" {
		contextOpts = append(contextOpts, runtime.WithArtifactDir(a.artifactDir))
	}
	if a.stateStore != nil {
		contextOpts = append(contextOpts, runtime.WithStateStore(a.stateStore))
	}
	if a.materializationStore != nil {
		contextOpts = append(contextOpts, runtime.WithMaterializationStore(a.materializationStore))
	}
	if a.nodeSelector != nil {
		contextOpts = append(contextOpts, runtime.WithNodeSelector(a.nodeSelector))
	}
	if a.hostKeys != nil {
		contextOpts = append(contextOpts, runtime.WithHostKeys(a.hostKeys))
	}
	if a.binding != nil {
		contextOpts = append(contextOpts, runtime.WithBoundNode(a.binding.valueNode()))
	}
	if len(a.targetNodes) > 0 {
		contextOpts = append(contextOpts, runtime.WithTargetNodes(a.targetNodes, a.nodeList))
	}
	if a.noReuse {
		contextOpts = append(contextOpts, runtime.WithNoReuse(true))
	}
	if a.dagRunLogDir != "" {
		contextOpts = append(contextOpts, runtime.WithDAGRunLogDir(a.dagRunLogDir))
	}
	if a.dagRunArtifactDir != "" {
		contextOpts = append(contextOpts, runtime.WithDAGRunArtifactDir(a.dagRunArtifactDir))
	}
	dagCtx := runtime.NewContext(ctx, a.dag, a.dagRunID, a.logFile, contextOpts...)
	lastErr := a.runner.Run(dagCtx, a.plan, progressCh)
	a.lastErr = lastErr

	logger.Info(ctx, "Dry-run completed",
		slog.Any("params", a.dag.Params),
	)

	return lastErr
}

// stopChildren requests that all running child processes stop.
// allowOverride specifies whether a node can override the stop request with
// its configured signal on platforms that support signal delivery. If processes
// do not terminate after MaxCleanUp time, it requests forceful termination.
// deadlineStopKey marks the context of a stop that the run's deadline
// requested.
type deadlineStopKey struct{}

// runnerAborted reports whether the runner already ended the run aborted.
func (a *Agent) runnerAborted(ctx context.Context) bool {
	a.lock.Lock()
	runner, plan := a.runner, a.plan
	a.lock.Unlock()
	return runner != nil && runner.Status(ctx, plan) == ir.Aborted
}

func (a *Agent) stopChildren(ctx context.Context, sig os.Signal, allowOverride bool) {
	if done := a.requestStop(ctx, sig, allowOverride); done != nil {
		<-done
	}
}

func (a *Agent) requestStop(ctx context.Context, sig os.Signal, allowOverride bool) <-chan struct{} {
	intent := cmdutil.TerminationFromSignal(sig)
	logger.Info(ctx, "Stopping running child processes",
		slog.String("stop-mode", string(intent.Mode)),
		tag.Signal(intent.SignalName()),
		slog.Bool("allow-override", allowOverride),
		slog.Duration("max-cleanup-time", a.dag.MaxCleanUpTime),
	)

	a.lock.Lock()
	if intent.IsTermination() {
		if a.stopRequest == nil {
			if a.runner != nil && a.plan != nil {
				a.runner.RequestStop(a.plan)
			}
			a.stopRequest = &stopRequest{intent: intent, allowOverride: allowOverride, deadline: time.Now().Add(a.dag.MaxCleanUpTime)}
			// The first stop decides whether the run's deadline stopped it.
			a.stoppedByDeadline.Store(ctx.Value(deadlineStopKey{}) != nil)
		} else if intent.IsForce() {
			a.stopRequest.intent = intent
			a.stopRequest.allowOverride = false
		}
	}
	var request stopRequest
	if a.stopRequest != nil {
		request = *a.stopRequest
	}
	runner := a.runner
	plan := a.plan
	runnerDone := a.runnerDone
	cancelStartup := a.startupCancel
	a.lock.Unlock()
	if intent.IsTermination() && cancelStartup != nil {
		cancelStartup()
		if !intent.IsForce() {
			return runnerDone
		}
		return nil
	}
	if runner == nil || plan == nil {
		return nil
	}

	if !intent.IsTermination() || intent.IsForce() {
		// Force and non-termination requests do not start another cleanup period.
		runner.Stop(ctx, plan, intent, nil, allowOverride)
		return nil
	}

	a.cleanupOnce.Do(func() {
		ctx := context.WithoutCancel(ctx)
		signalCtx, cancel := context.WithDeadline(ctx, request.deadline)
		intent, allowOverride := request.intent, request.allowOverride
		done := make(chan struct{})
		a.cleanupDone = done
		go func() {
			defer close(done)
			defer cancel()
			resendTicker := time.NewTicker(cmp.Or(a.stopResend, stopResendInterval))
			defer resendTicker.Stop()
			stepsDone := make(chan bool, 1)
			go runner.Stop(ctx, plan, intent, stepsDone, allowOverride)
			for {
				select {
				case <-stepsDone:
					logger.Info(ctx, "Workflow steps have stopped")
					return
				case <-signalCtx.Done():
					forceIntent := cmdutil.ForceTermination()
					logger.Info(ctx, "Max cleanup time reached, forcing child process termination",
						slog.String("stop-mode", string(forceIntent.Mode)),
						tag.Signal(forceIntent.SignalName()),
					)
					runner.Stop(ctx, plan, forceIntent, nil, false)
					return
				case <-resendTicker.C:
					logger.Debug(ctx, "Sending the stop to the steps again")
					runner.Stop(ctx, plan, intent, nil, false)
				}
			}
		}()
	})
	return a.cleanupDone
}

// setupPlan setups the DAG plan. If is retry execution, it loads nodes
// from the retry node so that it runs the same DAG as the previous run.
func (a *Agent) setupPlan(ctx context.Context) (*runtime.Plan, error) {
	if a.retryTarget != nil {
		return a.setupRetryPlan(ctx)
	}
	return a.setupFreshPlan()
}

// setupRetryPlan sets up the plan for retry.
func (a *Agent) setupRetryPlan(ctx context.Context) (*runtime.Plan, error) {
	nodes, err := a.retryNodes()
	if err != nil {
		return nil, err
	}
	// If the previous run was killed before writing node data to the status
	// (e.g., SIGKILL before the initial 100ms status write), retryTarget.Nodes
	// will be empty. Fall back to a fresh plan from the DAG definition so that
	// the retry actually runs all steps instead of producing a 0-node run.
	if len(nodes) == 0 {
		logger.Warn(ctx, "Retry target has no nodes; falling back to fresh plan from DAG definition")
		if a.stepRetry != "" {
			return nil, fmt.Errorf("cannot retry step %q: previous attempt has no node state", a.stepRetry)
		}
		return a.setupFreshPlan()
	}
	if a.stepRetry != "" {
		return a.setupStepRetryPlan(nodes)
	}
	return a.setupDefaultRetryPlan(ctx, nodes)
}

func (a *Agent) setupFreshPlan() (*runtime.Plan, error) {
	plan, err := runtime.NewPlan(a.dag.Steps...)
	if err != nil {
		return nil, err
	}
	return plan, nil
}

func (a *Agent) retryNodes() ([]*runtime.Node, error) {
	return transform.RetryNodes(a.dag, a.retryTarget.Nodes)
}

// setupStepRetryPlan sets up the plan for retrying a specific step.
func (a *Agent) setupStepRetryPlan(nodes []*runtime.Node) (*runtime.Plan, error) {
	// Nested child retries remapped to a parent container step should not
	// expand that container's siblings. Downstream expansion applies in the
	// DAG that contains the selected step (empty remaining retry hops).
	// In a running root run, the steps after it follow in every DAG on the path:
	// those that the failure blocked, and with includeDownstream also those that
	// used the result.
	includeDownstream := a.includeDownstream && len(a.retryPath.Hops) == 0
	plan, err := runtime.CreateStepRetryPlanWithOptions(a.dag, nodes, a.stepRetry, runtime.StepRetryPlanOptions{
		IncludeDownstream:   includeDownstream,
		IncludeBlocked:      a.retryPath.Live,
		BypassPreconditions: a.bypassPreconditions,
		ContinuesCall:       a.retryPath.ContinuesRuns(),
	})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// setupDefaultRetryPlan sets up the plan for the default retry behavior (all failed/canceled nodes and downstreams).
func (a *Agent) setupDefaultRetryPlan(ctx context.Context, nodes []*runtime.Node) (*runtime.Plan, error) {
	plan, err := runtime.CreateRetryPlanWithOptions(ctx, a.dag, runtime.RetryPlanOptions{
		Resume: a.resumes(),
	}, nodes...)
	if err != nil {
		return nil, err
	}
	return plan, nil
}

func (a *Agent) setupAttempt(ctx context.Context) (runstate.Attempt, error) {
	req := runstate.BeginAttemptRequest{
		DAG:        a.dag,
		RunID:      a.dagRunID,
		AttemptID:  a.attemptID,
		Retry:      a.retryTarget != nil || a.queuedRun,
		RootDAGRun: a.rootDAGRun,
	}
	if a.runStateStore == nil {
		return newPushedAttempt(runstate.NewNoopAttempt(req), a.retryTarget), nil
	}
	attempt, err := a.runStateStore.BeginAttempt(ctx, req)
	if err != nil {
		return nil, err
	}
	// Pre-execution markers may be claimed; completed attempts may not run again.
	if prev, err := attempt.ReadStatus(ctx); err == nil && prev != nil &&
		prev.Status != ir.Queued && prev.Status != ir.NotStarted {
		return nil, fmt.Errorf("%w: dag-run %s attempt %s already recorded status %s",
			dagrun.ErrDAGRunAlreadyExists, a.dagRunID, attempt.ID(), prev.Status)
	}
	return attempt, nil
}

// setupSocketServer creates a socket server instance.
func (a *Agent) setupSocketServer(ctx context.Context) error {
	socketServer, err := a.socketServerFactory(a.socketAddr(), a.HandleHTTP(ctx))
	if err != nil {
		return err
	}
	a.socketServer = socketServer
	return nil
}

func (a *Agent) socketAddr() string {
	return a.dagRunMgr.SocketAddr(ir.NewDAGRunRef(a.dag.Name, a.dagRunID))
}

// checkIsAlreadyRunning returns error if the DAG is already running.
func (a *Agent) checkIsAlreadyRunning(ctx context.Context) error {
	if a.isSubDAGRun.Load() {
		return nil
	}
	if !a.dagRunMgr.IsRunning(ctx, a.dag, a.dagRunID) {
		return nil
	}
	return fmt.Errorf("already running. dag-run ID=%s, socket=%s", a.dagRunID, a.socketAddr())
}

// execWithRecovery executes a function with panic recovery and logs any panics.
func execWithRecovery(ctx context.Context, fn func()) {
	defer func() {
		if panicObj := recover(); panicObj != nil {
			logRecoveredPanic(ctx, panicObj, debug.Stack())
		}
	}()
	fn()
}

func logRecoveredPanic(ctx context.Context, panicObj any, stack []byte) {
	logger.Error(ctx, "Recovered from panic",
		slog.String("err", panicToError(panicObj).Error()),
		slog.String("errType", fmt.Sprintf("%T", panicObj)),
		slog.String("stackTrace", string(stack)),
	)
}

// panicToError converts a panic value to an error.
func panicToError(panicObj any) error {
	if err, ok := panicObj.(error); ok {
		return err
	}
	return fmt.Errorf("panic: %v", panicObj)
}

type httpError struct {
	Code    int
	Message string
}

// Error implements error interface.
func (e *httpError) Error() string { return e.Message }

// encodeError returns error to the HTTP client.
func encodeError(w http.ResponseWriter, err error) {
	var httpErr *httpError
	if !errors.As(err, &httpErr) {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Error(w, httpErr.Error(), httpErr.Code)
}
