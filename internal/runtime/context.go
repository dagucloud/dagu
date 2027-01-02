// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"

	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runctx"
)

type workerSessionScopeKey struct{}

// WithWorkerSessionScope gives host sessions the task's namespace without
// setting DAGU_NAMESPACE for commands on the worker.
func WithWorkerSessionScope(ctx context.Context, name, alias string, library bool) context.Context {
	return context.WithValue(ctx, workerSessionScopeKey{}, host.Run{Namespace: name, NamespaceAlias: alias, Library: library})
}

// SessionRun identifies the run whose steps use sessions on this host.
func SessionRun(ctx context.Context, run Context) host.Run {
	owner, ok := ctx.Value(workerSessionScopeKey{}).(host.Run)
	if !ok {
		owner.Namespace, owner.Library = run.Namespace, run.Library
	}
	if run.DAG != nil {
		owner.DAGName = run.DAG.Name
	}
	owner.DAGRunID = run.DAGRunID
	return owner
}

// ErrAgentRunWithoutCoordinator refuses agent.run on a worker whose
// coordinator does not state that it runs agent.run there, as one of an
// older release (Spec 091).
var ErrAgentRunWithoutCoordinator = errors.New("the coordinator that sent this run does not run agent.run on a worker; upgrade the coordinator")

// Type aliases for execution package types.
// These allow runtime package users to access execution types without importing execution directly.
type (
	// Context is an alias for execution.Context
	Context = runctx.Context
	// DAGLoader is an alias for runctx.DAGLoader.
	DAGLoader = runctx.DAGLoader
	// NodeSelector finds the inventory nodes of steps with nodes.
	NodeSelector = runctx.NodeSelector
	// TrustedHostKeys finds the host keys trusted for nodes.
	TrustedHostKeys = runctx.TrustedHostKeys
	// Connections hands out the connections that a run's DAG declares.
	Connections = runctx.Connections
	// ModelGateway sends the model requests of a run's steps.
	ModelGateway = runctx.ModelGateway
	// MCPGateway reaches the MCP servers of a run's steps.
	MCPGateway = runctx.MCPGateway
	// MCPAttempt is the MCP gateway of one attempt of a step.
	MCPAttempt = runctx.MCPAttempt
	// MCPResult is an MCP server's answer to a tool call of the gateway.
	MCPResult = runctx.MCPResult
	// ModelTransport carries a step's model requests to the gateway.
	ModelTransport = runctx.ModelTransport
	// SkillFiles gives the files of a version of a skill.
	SkillFiles = runctx.SkillFiles
	// RedirectRoot is an alias for runctx.RedirectRoot.
	RedirectRoot = runctx.RedirectRoot
	// Dispatcher is an alias for execution.Dispatcher
	Dispatcher = dispatch.Dispatcher
	// RunStatus is an alias for execution.RunStatus
	RunStatus = ir.RunStatus
	// ContextOption is an alias for execution.ContextOption
	ContextOption = runctx.ContextOption
)

// Re-export execution package functions for convenience.
var (
	// NewContext creates a new context with DAG execution metadata.
	NewContext = runctx.NewContext
	// LookupDAGContext returns the DAG execution metadata when it is present.
	LookupDAGContext = runctx.LookupContext
	// WithDAGLoader sets the DAG loader.
	WithDAGLoader = runctx.WithDAGLoader
	// WithRootDAGRun sets the root DAG run reference for sub-DAG execution.
	WithRootDAGRun = runctx.WithRootDAGRun
	// WithCallPath sets how a child run came about.
	WithCallPath = runctx.WithCallPath
	// WithRetryPath sets a targeted child DAG retry path.
	WithRetryPath = runctx.WithRetryPath
	// WithIncludeDownstream records that a targeted step retry should also
	// reset reachable descendants.
	WithIncludeDownstream = runctx.WithIncludeDownstream
	// WithBypassPreconditions records that steps reset by a targeted step
	// retry skip step precondition evaluation.
	WithBypassPreconditions = runctx.WithBypassPreconditions
	// WithPersonRetries records whether a person asked to run failed steps
	// again.
	WithPersonRetries = runctx.WithPersonRetries
	// WithAttemptID sets the DAG-run attempt identifier.
	WithAttemptID = runctx.WithAttemptID
	// WithWorkerID sets the execution host identifier.
	WithWorkerID = runctx.WithWorkerID
	// WithNamespace sets the name of the run's namespace.
	WithNamespace = runctx.WithNamespace
	// WithNamespaceID sets the ID of the run's namespace.
	WithNamespaceID = runctx.WithNamespaceID
	// WithLibrary records that the run is a run of a library DAG.
	WithLibrary = runctx.WithLibrary
	// WithRecordingsDir sets the directory of the recordings of the run's DAG.
	WithRecordingsDir = runctx.WithRecordingsDir
	// WithNamespaceDataDir sets the data directory of the run's namespace.
	WithNamespaceDataDir = runctx.WithNamespaceDataDir
	// WithWikiDir sets the wiki directory of the run's namespace.
	WithWikiDir = runctx.WithWikiDir
	// WithTriggerType sets the DAG-run trigger type.
	WithTriggerType = runctx.WithTriggerType
	// WithTriggerActor sets the attributable trigger actor.
	WithTriggerActor = runctx.WithTriggerActor
	// WithA2AContextID sets the contextId of the run's A2A task.
	WithA2AContextID = runctx.WithA2AContextID
	// WithA2AContextKey sets the stored authenticated context key.
	WithA2AContextKey = runctx.WithA2AContextKey
	// WithRunStartedAt sets the recorded DAG-run start timestamp.
	WithRunStartedAt = runctx.WithRunStartedAt
	// WithScheduleTime sets the logical schedule time.
	WithScheduleTime = runctx.WithScheduleTime
	// WithScheduleWindow sets the window the schedule slot owns.
	WithScheduleWindow = runctx.WithScheduleWindow
	// WithDates sets the run's dates.
	WithDates = runctx.WithDates
	// WithBoundNode sets the node a bound run reads as ${node.*}.
	WithBoundNode = runctx.WithBoundNode
	// WithParams sets runtime parameters.
	WithParams = runctx.WithParams
	// WithParamsJSON replaces the DAG's params JSON in the environment steps
	// see.
	WithParamsJSON = runctx.WithParamsJSON
	// WithDefaultEnvVars sets low-precedence inherited environment variables.
	WithDefaultEnvVars = runctx.WithDefaultEnvVars
	// WithEnvVars sets additional execution-scoped environment variables.
	WithEnvVars = runctx.WithEnvVars
	// WithToolEnvs sets the variables through which steps use the tools of
	// the DAG on this host.
	WithToolEnvs = runctx.WithToolEnvs
	// WithWebhookPayloadFile sets the file with the request body of a webhook run.
	WithWebhookPayloadFile = runctx.WithWebhookPayloadFile
	// WithInheritedEnvs sets environment entries a child run inherits from the
	// parent run scope.
	WithInheritedEnvs = runctx.WithInheritedEnvs
	// WithCoordinator sets the coordinator dispatcher for distributed execution.
	WithCoordinator = runctx.WithCoordinator
	// WithDefaultSecrets sets low-precedence inherited secret environment variables.
	WithDefaultSecrets = runctx.WithDefaultSecrets
	// WithSecrets sets secret environment variables.
	WithSecrets = runctx.WithSecrets
	// WithMaskedSecrets sets secret values that are masked but not exported.
	WithMaskedSecrets = runctx.WithMaskedSecrets
	// WithLogEncoding sets the log file character encoding.
	WithLogEncoding = runctx.WithLogEncoding
	// WithLogWriterFactory sets the log writer factory for remote log streaming.
	WithLogWriterFactory = runctx.WithLogWriterFactory
	// WithDefaultExecMode sets the server-level default execution mode.
	WithDefaultExecMode = runctx.WithDefaultExecMode
	// WithRunStateStore sets the execution-state store.
	WithRunStateStore = runctx.WithRunStateStore
	// WithStateStore sets the persistent DAG state store.
	WithStateStore = runctx.WithStateStore
	// WithConversations sets the store of the agent conversations.
	WithConversations = runctx.WithConversations
	// WithAttemptLiveness sets what tells whether an attempt still runs.
	WithAttemptLiveness = runctx.WithAttemptLiveness
	// WithMaterializationStore sets the build materialization store.
	WithMaterializationStore = runctx.WithMaterializationStore
	// WithNodeSelector sets where steps with nodes find their nodes.
	WithNodeSelector = runctx.WithNodeSelector
	// WithTargetNodes sets the nodes the run is narrowed to.
	WithTargetNodes = runctx.WithTargetNodes
	// WithHostKeys sets where connections to nodes find trusted host keys.
	WithHostKeys = runctx.WithHostKeys
	// WithConnections sets where the run's steps get their connections.
	WithConnections = runctx.WithConnections
	// WithIdentitySource sets what mints the identity tokens of the run's
	// steps.
	WithIdentitySource = runctx.WithIdentitySource
	// WithModelGateway sets the gateway of the run's model requests.
	WithModelGateway = runctx.WithModelGateway
	// WithMCPGateway sets the gateway of the MCP servers of the run's steps.
	WithMCPGateway = runctx.WithMCPGateway
	// WithSkillsDir sets the skills directory of the run's namespace.
	WithSkillsDir = runctx.WithSkillsDir
	// WithSkillFiles sets the source of the files of the run's skills.
	WithSkillFiles = runctx.WithSkillFiles
	// WithAgentRunOnWorker records whether the coordinator of a run on a
	// worker runs agent.run there.
	WithAgentRunOnWorker = runctx.WithAgentRunOnWorker
	// WithNoReuse records that manifest hits are disabled for the run.
	WithNoReuse = runctx.WithNoReuse
	// WithRedirectRoot sets where the run writes step redirect files.
	WithRedirectRoot = runctx.WithRedirectRoot
	// WithSecretValues records the secret values that replace the run's
	// secret providers.
	WithSecretValues = runctx.WithSecretValues
	// WithDAGRunLogDir sets the base log directory for newly persisted DAG runs.
	WithDAGRunLogDir = runctx.WithDAGRunLogDir
	// WithDAGRunArtifactDir sets the base artifact directory for newly persisted DAG runs.
	WithDAGRunArtifactDir = runctx.WithDAGRunArtifactDir
	// WithWorkDir sets the per-DAG-run working directory path.
	WithWorkDir = runctx.WithWorkDir
	// WithDAGDir sets the folder of the files beside the DAG.
	WithDAGDir = runctx.WithDAGDir
	// WithArtifactDir sets the per-DAG-run artifact directory path.
	WithArtifactDir = runctx.WithArtifactDir
	// WithRuntimeProfile sets selected runtime profile metadata.
	WithRuntimeProfile = runctx.WithRuntimeProfile
	// WithRuntimeProfileValues sets the resolved runtime profile environment.
	WithRuntimeProfileValues = runctx.WithRuntimeProfileValues
	// WithRunSecrets sets the holder of the registry secrets that a step
	// fetches when it starts.
	WithRunSecrets = runctx.WithRunSecrets
)

// LogWriterFactory is re-exported from execution package
type LogWriterFactory = runctx.LogWriterFactory

// AgentStreamSaver is re-exported from the runctx package.
type AgentStreamSaver = runctx.AgentStreamSaver

// GetDAGContext retrieves the DAGContext from the context.
// This is a convenience wrapper for execution.GetContext.
func GetDAGContext(ctx context.Context) Context {
	return runctx.GetContext(ctx)
}

// MustDAGContext retrieves the DAGContext from the context and panics when one
// is not present.
// This is a convenience wrapper for execution.MustContext.
func MustDAGContext(ctx context.Context) Context {
	return runctx.MustContext(ctx)
}

// WithDAGContext returns a new context with the given DAGContext.
// This is a convenience wrapper for execution.WithContext.
func WithDAGContext(ctx context.Context, rCtx Context) context.Context {
	return runctx.WithContext(ctx, rCtx)
}

// NewDAGRunRef is a convenience wrapper for execution.NewDAGRunRef.
func NewDAGRunRef(name, runID string) ir.DAGRunRef {
	return ir.NewDAGRunRef(name, runID)
}

// NewContextForTest creates a minimal context for testing purposes.
// This is useful when you need a context with just basic DAG metadata.
func NewContextForTest(ctx context.Context, dag *ir.DAG, dagRunID, logFile string) context.Context {
	return runctx.NewContext(ctx, dag, dagRunID, logFile)
}
