// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runctx

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v3/internal/build"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/connection/broker"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/inventory"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/runstate"
	"github.com/dagucloud/dagu/v3/internal/tools"
)

const runtimeProfileOrigin = "runtime_profile"

// Context contains the execution metadata for a dag-run.
type Context struct {
	DAGRunID            string
	RootDAGRun          ir.DAGRunRef
	CallPath            ir.CallPath
	RetryPath           dagrun.RetryPath
	IncludeDownstream   bool
	BypassPreconditions bool
	// PersonRetries tells that a person asked to run failed steps again. It is
	// false in a first run, in a retry by a retry policy, in a run that goes on
	// after it waited, and in a child run that a worker took as a task of its own,
	// which does not learn what started its caller.
	PersonRetries bool
	AttemptID     string
	WorkerID      string
	// Namespace names the run's namespace. It is empty for a run on a worker or
	// in the embedded engine.
	Namespace string
	// NamespaceID is the ID of the run's namespace, or empty for the default
	// namespace. A namespace created again under the name of a deleted one
	// has another ID.
	NamespaceID string
	// RecordingsDir is the directory that holds, in a directory for each
	// step type, what the steps of the run's DAG record to replay on later
	// runs.
	RecordingsDir string
	// NamespaceDataDir is the data directory of the run's namespace. It
	// holds, in a directory for each step type, what steps keep for the
	// namespace rather than for one DAG, such as browser profiles. The runs
	// of the namespace's library DAGs share it.
	NamespaceDataDir string
	// Library reports that the run is a run of a library DAG of Namespace.
	Library      bool
	TriggerType  ir.TriggerType
	TriggerActor string
	// A2AContextID is the contextId of an A2A run's task, empty for other
	// runs.
	A2AContextID string
	// A2AContextKey is the stored authenticated context key, empty when unavailable.
	A2AContextKey string

	RunStartedAt string
	ScheduleTime string
	// IntervalStart, NextScheduledAt, and ScheduleTimezone describe the
	// window the run's schedule slot owns, as resolved by context.run.*.
	IntervalStart    string
	NextScheduledAt  string
	ScheduleTimezone string
	// ScheduleWindow is the same window, as child runs inherit it.
	ScheduleWindow ir.ScheduleWindow
	// Dates are the run's dates, as ${dates.NAME} inserts them.
	Dates     cmnvalue.Values
	DAG       *ir.DAG
	DAGLoader DAGLoader
	BaseEnv   *config.BaseEnv
	EnvScope  *cmnvalue.EnvScope // Unified environment scope for runtime variables
	// HarnessSkillToolEnvs is worker-local tooling, intentionally excluded
	// from the shared DAG scope and inherited/remote run environments.
	HarnessSkillToolEnvs map[string]string
	CoordinatorCli       dispatch.Dispatcher
	RunStateStore        runstate.Store
	StateStore           dagrun.StateStore
	// Conversations keeps the agent conversations of chat steps (RFC 040),
	// and RunConversations are those of the root DAG-run of the run. Both
	// are nil where no chat step runs, such as on a worker. Attempts tells
	// whether an attempt of a DAG-run of the root DAG-run still runs.
	Conversations        dagrun.ConversationStore
	RunConversations     dagrun.RunConversations
	Attempts             dagrun.AttemptLiveness
	MaterializationStore build.MaterializationStore
	DAGRunLogDir         string
	DAGRunArtifactDir    string
	ProfileName          string
	ProfileResolvedAt    string
	ProfileEntries       []ir.RuntimeProfileEntry
	Shell                string               // Default shell for this DAG (from DAG.Shell)
	LogEncodingCharset   string               // Character encoding for log files (e.g., "utf-8", "shift_jis", "euc-jp")
	LogWriterFactory     LogWriterFactory     // For remote log streaming (nil = use local files)
	DefaultExecMode      config.ExecutionMode // Server-level default execution mode (local or distributed)
	NoReuse              bool
	Nodes                NodeSelector        // Inventory nodes for steps with nodes (RFC 012)
	HostKeys             TrustedHostKeys     // Host keys trusted for nodes (RFC 012)
	Connections          Connections         // Connections the DAG declares (Spec 107)
	IdentitySource       identity.Source     // Mints the identity tokens of the run's steps (Spec 116), or nil
	ModelGateway         ModelGateway        // Gateway of the model connections, in a local run (Spec 094)
	MCPGateway           MCPGateway          // Gateway of the MCP servers of mcp_servers, in a local run (Spec 095)
	Node                 *cmnvalue.BoundNode // The node a bound run reads as ${node.*} (RFC 013)
	RedirectRoot         RedirectRoot
	// SecretValues, when non-nil, holds the secret values the run resolved
	// its secrets from in place of their providers.
	SecretValues map[string]string
	// RunSecrets holds the registry secrets that a step fetches when it starts
	// (Spec 103). It is nil when no secret waits for its step.
	RunSecrets *RunSecrets
	// fetchedStep names the step whose fetched secrets the scope holds.
	fetchedStep string
	// SkillsDir is the skills directory of the run's namespace (Spec 096),
	// from which a step reads its skills. It is empty when the run has none.
	SkillsDir string
	// SkillFiles gives the skills of a step in place of SkillsDir. A run on
	// a worker gets them from the coordinator. It is nil when the run reads
	// SkillsDir.
	SkillFiles SkillFiles
	// AgentRunOnWorker reports that the coordinator of a run on a worker
	// runs agent.run there (Spec 091). Without it, an agent.run step of a
	// run whose logs go to a coordinator fails before its CLI starts.
	AgentRunOnWorker bool
	// RunWorkDir is the work directory of the run (DAG_RUN_WORK_DIR). Unlike
	// the variable, a step cannot change it.
	RunWorkDir string
	// DAGDir is the folder of the files beside the DAG (DAG_DIR), or empty
	// when the run has none. Unlike the variable, the DAG cannot change it.
	DAGDir string
	// RunArtifactDir is the artifact directory of the run
	// (DAG_RUN_ARTIFACTS_DIR), if it has one. Unlike the variable, a step
	// cannot change it.
	RunArtifactDir string
	// TargetNodes narrows the steps with nodes of the run and of its child
	// runs to the nodes it names (RFC 013 §Narrowing a run).
	TargetNodes []string
	// NodeList records what the steps with nodes of a narrowed run did with
	// its list, foreach bodies, handlers, and dag.run child runs included.
	// Nil without a list.
	NodeList *NodeListOutcome
}

// NodeListOutcome records whether a step with nodes of a narrowed run was
// skipped because the list named none of its nodes, and whether one ran on a
// listed node. It is safe for concurrent use.
type NodeListOutcome struct {
	skipped atomic.Bool
	ran     atomic.Bool
}

// NewNodeListOutcome starts the record of a narrowed run from what the
// attempt it retries recorded, or empty when from is nil.
func NewNodeListOutcome(from *ir.NodeListRecord) *NodeListOutcome {
	o := &NodeListOutcome{}
	if from != nil {
		o.skipped.Store(from.Skipped)
		o.ran.Store(from.Ran)
	}
	return o
}

// Record returns what o holds, for the run's status, or nil for a nil o.
func (o *NodeListOutcome) Record() *ir.NodeListRecord {
	if o == nil {
		return nil
	}
	return &ir.NodeListRecord{Skipped: o.Skipped(), Ran: o.Ran()}
}

// MarkSkipped records a step skipped because the list named none of its
// nodes.
func (o *NodeListOutcome) MarkSkipped() {
	if o != nil {
		o.skipped.Store(true)
	}
}

// MarkRan records a step that runs on listed nodes.
func (o *NodeListOutcome) MarkRan() {
	if o != nil {
		o.ran.Store(true)
	}
}

// Skipped reports whether a step was skipped because of the list.
func (o *NodeListOutcome) Skipped() bool {
	return o != nil && o.skipped.Load()
}

// Ran reports whether a step ran on listed nodes.
func (o *NodeListOutcome) Ran() bool {
	return o != nil && o.ran.Load()
}

// RedirectRoot moves the stdout and stderr redirect files of steps under Dir,
// keeping each file's absolute path below it. The steps named in Keep, and
// redirects to artifacts, write at their configured paths. The zero value
// moves nothing.
type RedirectRoot struct {
	Dir  string
	Keep []string
}

// LogWriterFactory creates log writers for step stdout/stderr.
// It abstracts where logs are written, allowing for:
// - Local file-based storage (default)
// - Remote streaming to coordinator
type LogWriterFactory interface {
	// NewStepWriter creates a writer for a step's log output.
	// stepName identifies the step, streamType should be StreamTypeStdout or StreamTypeStderr.
	NewStepWriter(ctx context.Context, stepName string, streamType int) io.WriteCloser
}

// Stream type constants for LogWriterFactory.NewStepWriter
const (
	// StreamTypeStdout indicates stdout stream
	StreamTypeStdout = 1
	// StreamTypeStderr indicates stderr stream
	StreamTypeStderr = 2
	// StreamTypeAgentStream indicates the stream file of an agent.run step,
	// which only an AgentStreamSaver writes.
	StreamTypeAgentStream = 3
)

// AgentStreamSaver keeps the stream file of an agent.run step on the host
// that keeps the logs of the run. A LogWriterFactory whose logs go to
// another host implements it, or the step keeps no stream file there.
type AgentStreamSaver interface {
	// SaveAgentStream appends record, the masked stream of one execution of
	// the step stepName, to the stream file of the step, after the records of
	// its earlier executions, and returns once the host acknowledged it. The
	// file is delivered and closed as the log streams of the step are: an
	// error can come after the data reached the host, so the record can be in
	// the file while the attempt fails with the reason stdout, and the file
	// ends at its last record only once the step's logs close, so until then
	// a record whose acknowledgment was lost can leave bytes after it.
	SaveAgentStream(ctx context.Context, stepName string, record io.Reader) error
}

// UserEnvsMap returns only user-defined environment variables as a map,
// excluding OS environment (BaseEnv). Use this for isolated execution environments.
func (e Context) UserEnvsMap() map[string]string {
	if e.EnvScope == nil {
		return make(map[string]string)
	}
	return e.EnvScope.AllUserEnvs()
}

// DAGRunRef returns the DAG-run reference for the current DAG context.
func (e Context) DAGRunRef() ir.DAGRunRef {
	return ir.NewDAGRunRef(e.DAG.Name, e.DAGRunID)
}

// AllEnvs returns every environment variable as "key=value" strings.
// Uses EnvScope as the single source of truth for all env vars.
func (e Context) AllEnvs() []string {
	if e.EnvScope == nil {
		return nil
	}
	return e.EnvScope.ToSlice()
}

// InheritedEnvs returns values passed to a child before its profile is
// resolved. Each entry keeps the source and origin it holds in this run's
// scope so the child can still recognise secrets, params, and host values.
func (e Context) InheritedEnvs() []cmnvalue.EnvEntry {
	if e.EnvScope == nil {
		return nil
	}
	return e.EnvScope.EntriesWithoutOrigin(runtimeProfileOrigin)
}

// PassableEnvs returns the run's own environment values, excluding secrets,
// host process values, params, and runtime-profile values. These are the values
// a parent run may forward to a child run that executes on another host.
//
// Params are excluded because a child run owns its own: forwarding the parent's
// would override the arguments the step passed to the child, and positional
// params carry numeric names that are not valid environment variable names.
func (e Context) PassableEnvs() []string {
	if e.EnvScope == nil {
		return nil
	}
	return e.EnvScope.ToSliceWithoutOriginOrSources(
		runtimeProfileOrigin,
		cmnvalue.EnvSourceOS,
		cmnvalue.EnvSourceSecret,
		cmnvalue.EnvSourceParam,
	)
}

// DAGLoader loads DAG definitions needed during execution.
type DAGLoader interface {
	GetDAG(ctx context.Context, name string) (*ir.DAG, error)
}

// contextOptions holds optional configuration for NewContext.
//
// The embedded Context carries every option that reaches the final dag-run
// context unchanged. The remaining fields are construction inputs: environment
// layers that NewContext folds into EnvScope, and per-run paths that reach the
// context as managed environment variables.
type contextOptions struct {
	Context

	params             []string
	paramsJSON         *string
	defaultEnvs        []string
	envs               []string
	toolEnvs           []string
	inheritedEnvs      []cmnvalue.EnvEntry
	defaultSecretEnvs  []string
	secretEnvs         []string
	maskedSecrets      map[string]string
	profileDefaults    []string
	profileDefaultSec  []string
	profileSelected    []string
	profileSelectedSec []string
	workDir            string
	webhookPayloadFile string
	artifactDir        string
	// wikiDir is the wiki directory of the run's namespace, or empty for the
	// configured one.
	wikiDir string
}

// ContextOption configures optional parameters for NewContext.
type ContextOption func(*contextOptions)

// WithDAGLoader sets the DAG loader.
func WithDAGLoader(loader DAGLoader) ContextOption {
	return func(o *contextOptions) {
		o.DAGLoader = loader
	}
}

// WithRootDAGRun sets the root DAG run reference for sub-DAG execution.
func WithRootDAGRun(ref ir.DAGRunRef) ContextOption {
	return func(o *contextOptions) {
		o.RootDAGRun = ref
	}
}

// WithCallPath sets how the run came about, for a child run.
func WithCallPath(path ir.CallPath) ContextOption {
	return func(o *contextOptions) {
		o.CallPath = path
	}
}

// WithRetryPath sets the persisted child DAG path for a targeted retry.
func WithRetryPath(path dagrun.RetryPath) ContextOption {
	return func(o *contextOptions) {
		o.RetryPath = path
	}
}

// WithIncludeDownstream records that a targeted step retry should also reset
// reachable descendants in the DAG that contains the selected step.
func WithIncludeDownstream(enabled bool) ContextOption {
	return func(o *contextOptions) {
		o.IncludeDownstream = enabled
	}
}

// WithBypassPreconditions records that steps reset by a targeted step retry
// skip step precondition evaluation.
func WithBypassPreconditions(enabled bool) ContextOption {
	return func(o *contextOptions) {
		o.BypassPreconditions = enabled
	}
}

// WithPersonRetries records whether a person asked to run failed steps again.
func WithPersonRetries(enabled bool) ContextOption {
	return func(o *contextOptions) {
		o.PersonRetries = enabled
	}
}

// WithAttemptID sets the DAG-run attempt identifier for value resolution.
func WithAttemptID(attemptID string) ContextOption {
	return func(o *contextOptions) {
		o.AttemptID = attemptID
	}
}

// WithWorkerID records the execution host that owns the run.
func WithWorkerID(workerID string) ContextOption {
	return func(o *contextOptions) {
		o.WorkerID = workerID
	}
}

// WithNamespace sets the name of the run's namespace, which every step gets as
// DAGU_NAMESPACE.
func WithNamespace(name string) ContextOption {
	return func(o *contextOptions) {
		o.Namespace = name
	}
}

// WithNamespaceID sets the ID of the run's namespace.
func WithNamespaceID(id string) ContextOption {
	return func(o *contextOptions) {
		o.NamespaceID = id
	}
}

// WithLibrary records that the run is a run of a library DAG of its namespace.
func WithLibrary(library bool) ContextOption {
	return func(o *contextOptions) {
		o.Library = library
	}
}

// WithRecordingsDir sets the directory of the recordings of the run's DAG.
func WithRecordingsDir(dir string) ContextOption {
	return func(o *contextOptions) {
		o.RecordingsDir = dir
	}
}

// WithNamespaceDataDir sets the data directory of the run's namespace.
func WithNamespaceDataDir(dir string) ContextOption {
	return func(o *contextOptions) {
		o.NamespaceDataDir = dir
	}
}

// WithWikiDir sets the wiki directory of the run's namespace. Each step gets
// its DAG's directory there as DAG_WIKI_DIR, in place of the one under the
// configured wiki directory. An empty dir keeps the configured one.
func WithWikiDir(dir string) ContextOption {
	return func(o *contextOptions) {
		o.wikiDir = dir
	}
}

// WithTriggerType sets the DAG-run trigger type for value resolution.
func WithTriggerType(triggerType ir.TriggerType) ContextOption {
	return func(o *contextOptions) {
		o.TriggerType = triggerType
	}
}

// WithTriggerActor sets the attributable trigger actor for value resolution.
func WithTriggerActor(actor string) ContextOption {
	return func(o *contextOptions) {
		o.TriggerActor = actor
	}
}

// WithA2AContextID sets the contextId of the run's A2A task. An A2A run
// given none uses its run ID.
func WithA2AContextID(contextID string) ContextOption {
	return func(o *contextOptions) {
		o.A2AContextID = contextID
	}
}

// WithA2AContextKey sets the stored authenticated context key.
func WithA2AContextKey(key string) ContextOption {
	return func(o *contextOptions) {
		o.A2AContextKey = key
	}
}

// WithRunStartedAt sets the recorded DAG-run start timestamp for value resolution.
func WithRunStartedAt(startedAt string) ContextOption {
	return func(o *contextOptions) {
		o.RunStartedAt = startedAt
	}
}

// WithScheduleTime sets the logical schedule time for value resolution.
func WithScheduleTime(scheduleTime string) ContextOption {
	return func(o *contextOptions) {
		o.ScheduleTime = scheduleTime
	}
}

// WithScheduleWindow sets the window the run's schedule slot owns for value
// resolution.
func WithScheduleWindow(window ir.ScheduleWindow) ContextOption {
	return func(o *contextOptions) {
		o.IntervalStart = contextInstant(window.Start)
		o.NextScheduledAt = contextInstant(window.Next)
		o.ScheduleTimezone = window.Timezone
		o.ScheduleWindow = window
	}
}

// WithBoundNode sets the node a bound run reads as ${node.*}.
func WithBoundNode(node *cmnvalue.BoundNode) ContextOption {
	return func(o *contextOptions) {
		o.Node = node
	}
}

// WithDates sets the run's dates for value resolution.
func WithDates(dates []ir.DateValue) ContextOption {
	return func(o *contextOptions) {
		o.Dates = ir.DateTexts(dates)
	}
}

// contextInstant formats an instant as context values carry it: UTC
// RFC 3339, or empty when unknown.
func contextInstant(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// WithParams sets runtime parameters.
func WithParams(params []string) ContextOption {
	return func(o *contextOptions) {
		o.params = params
	}
}

// WithParamsJSON replaces the DAG's params JSON in the environment steps
// see.
func WithParamsJSON(paramsJSON string) ContextOption {
	return func(o *contextOptions) {
		o.paramsJSON = &paramsJSON
	}
}

// WithDefaultEnvVars sets low-precedence inherited environment variables.
func WithDefaultEnvVars(envs ...string) ContextOption {
	return func(o *contextOptions) {
		o.defaultEnvs = append(o.defaultEnvs, envs...)
	}
}

// WithEnvVars sets additional execution-scoped environment variables.
func WithEnvVars(envs ...string) ContextOption {
	return func(o *contextOptions) {
		o.envs = append(o.envs, envs...)
	}
}

// WithToolEnvs sets the variables through which steps use the tools of the
// DAG on this host.
func WithToolEnvs(envs ...string) ContextOption {
	return func(o *contextOptions) {
		o.toolEnvs = append(o.toolEnvs, envs...)
	}
}

// WithInheritedEnvs sets environment entries a child run inherits from the
// parent run scope. They enter at ambient precedence, just above the process
// environment, so every value the run declares or resolves for itself wins on
// conflict. Each entry keeps the source it held in the parent scope.
func WithInheritedEnvs(entries []cmnvalue.EnvEntry) ContextOption {
	return func(o *contextOptions) {
		o.inheritedEnvs = append(o.inheritedEnvs, entries...)
	}
}

// WithCoordinator sets the coordinator dispatcher for distributed execution.
func WithCoordinator(cli dispatch.Dispatcher) ContextOption {
	return func(o *contextOptions) {
		o.CoordinatorCli = cli
	}
}

// WithDefaultSecrets sets low-precedence inherited secret environment variables.
func WithDefaultSecrets(secrets []string) ContextOption {
	return func(o *contextOptions) {
		o.defaultSecretEnvs = append([]string(nil), secrets...)
	}
}

// WithSecrets sets secret environment variables.
func WithSecrets(secrets []string) ContextOption {
	return func(o *contextOptions) {
		o.secretEnvs = secrets
	}
}

// WithMaskedSecrets sets secret values that are masked in output but are not
// environment variables, keyed by a label that is not a variable name.
func WithMaskedSecrets(values map[string]string) ContextOption {
	return func(o *contextOptions) {
		o.maskedSecrets = values
	}
}

// WithRuntimeProfileValues sets profile layers independently from inherited env.
func WithRuntimeProfileValues(defaultEnvs, defaultSecrets, selectedEnvs, selectedSecrets []string) ContextOption {
	return func(o *contextOptions) {
		o.profileDefaults = append([]string(nil), defaultEnvs...)
		o.profileDefaultSec = append([]string(nil), defaultSecrets...)
		o.profileSelected = append([]string(nil), selectedEnvs...)
		o.profileSelectedSec = append([]string(nil), selectedSecrets...)
	}
}

// WithRunSecrets sets the holder of the registry secrets that a step fetches
// when it starts.
func WithRunSecrets(secrets *RunSecrets) ContextOption {
	return func(o *contextOptions) {
		o.RunSecrets = secrets
	}
}

// WithLogEncoding sets the log file character encoding.
func WithLogEncoding(charset string) ContextOption {
	return func(o *contextOptions) {
		o.LogEncodingCharset = charset
	}
}

// WithLogWriterFactory sets the log writer factory for remote log streaming.
// When set, logs are streamed to the coordinator instead of written to local files.
func WithLogWriterFactory(factory LogWriterFactory) ContextOption {
	return func(o *contextOptions) {
		o.LogWriterFactory = factory
	}
}

// WithDefaultExecMode sets the server-level default execution mode.
func WithDefaultExecMode(mode config.ExecutionMode) ContextOption {
	return func(o *contextOptions) {
		o.DefaultExecMode = mode
	}
}

// WithRunStateStore sets the execution-state store.
func WithRunStateStore(store runstate.Store) ContextOption {
	return func(o *contextOptions) {
		o.RunStateStore = store
	}
}

// WithStateStore sets the persistent DAG state store for state actions.
func WithStateStore(store dagrun.StateStore) ContextOption {
	return func(o *contextOptions) {
		o.StateStore = store
	}
}

// WithConversations sets the store of the agent conversations, and run,
// the conversations of the root DAG-run of the run.
func WithConversations(store dagrun.ConversationStore, run dagrun.RunConversations) ContextOption {
	return func(o *contextOptions) {
		o.Conversations, o.RunConversations = store, run
	}
}

// WithAttemptLiveness sets what tells whether an attempt of a DAG-run of
// the root DAG-run still runs.
func WithAttemptLiveness(attempts dagrun.AttemptLiveness) ContextOption {
	return func(o *contextOptions) {
		o.Attempts = attempts
	}
}

// WithMaterializationStore sets the build materialization store.
func WithMaterializationStore(store build.MaterializationStore) ContextOption {
	return func(o *contextOptions) {
		o.MaterializationStore = store
	}
}

// NodeSelector finds the namespace's inventory nodes.
type NodeSelector interface {
	// Select returns the nodes a selector matches, in name order.
	Select(ctx context.Context, selector string) ([]inventory.ResolvedNode, error)
	// Named returns the nodes names names, compared without case, and each
	// node they connect through, in name order. A name of no node is left
	// out.
	Named(ctx context.Context, names []string) ([]inventory.ResolvedNode, error)
}

// WithNodeSelector sets where steps with nodes find their nodes.
func WithNodeSelector(nodes NodeSelector) ContextOption {
	return func(o *contextOptions) {
		o.Nodes = nodes
	}
}

// WithTargetNodes sets the nodes the run is narrowed to, and the record of
// what its steps with nodes do with them, which a dag.run child run shares
// with its parent.
func WithTargetNodes(names []string, record *NodeListOutcome) ContextOption {
	return func(o *contextOptions) {
		o.TargetNodes = names
		o.NodeList = record
	}
}

// TrustedHostKeys finds the host key a user trusted for a node. Runs only
// read trusted keys and never trust one.
type TrustedHostKeys interface {
	// Get returns the key trusted for node, or inventory.ErrNoTrustedHostKey.
	Get(ctx context.Context, node string) (inventory.TrustedHostKey, error)
}

// WithHostKeys sets where connections to nodes find trusted host keys.
func WithHostKeys(keys TrustedHostKeys) ContextOption {
	return func(o *contextOptions) {
		o.HostKeys = keys
	}
}

// Connections hands out the connections that a run's DAG declares, their
// tokens, and the accounts they act as.
type Connections interface {
	broker.Connections
	// Account returns the account that conn acts as, such as an email
	// address, or "" before the connection's first connect.
	Account(ctx context.Context, conn *connection.Connection) (string, error)
}

// WithConnections sets where the run's steps get their connections.
func WithConnections(conns Connections) ContextOption {
	return func(o *contextOptions) {
		o.Connections = conns
	}
}

// WithIdentitySource sets what mints the identity tokens of the run's steps.
// Without one, a step with an identity fails.
func WithIdentitySource(source identity.Source) ContextOption {
	return func(o *contextOptions) {
		o.IdentitySource = source
	}
}

// ModelGateway sends the model requests of a run's steps to their model
// connections and adds each connection's key, so no step holds a key (Spec
// 094).
type ModelGateway interface {
	// Transport returns the transport of the requests that step sends to
	// conn in protocol. A line for each refused request goes to stepLog.
	Transport(step string, conn *connection.Connection, protocol connection.Protocol, stepLog io.Writer) ModelTransport
}

// ModelTransport carries a step's model requests to the gateway.
type ModelTransport interface {
	http.RoundTripper
	// Failure returns the reason that the gateway gave the latest request,
	// or nil when it gave none.
	Failure() error
}

// WithModelGateway sets the gateway of the run's model requests.
func WithModelGateway(gateway ModelGateway) ContextOption {
	return func(o *contextOptions) {
		o.ModelGateway = gateway
	}
}

// MCPGateway reaches the MCP servers that a run's steps name in
// mcp_servers and holds their credentials, so no step holds one (Spec 095
// "MCP Gateway").
type MCPGateway interface {
	// Admit reports whether a step of the run may use the gateway, before
	// the step reads any catalog: it fails with an outcome of Spec 095
	// Errors when the run cannot, such as connection_forbidden.
	Admit(ctx context.Context) error
	// Attempt starts the gateway's part of one attempt of the step named
	// step. Each token that its listings and calls send stays removed from
	// their answers until the attempt ends.
	Attempt(step string) MCPAttempt
}

// MCPAttempt is the MCP gateway of one attempt of a step.
type MCPAttempt interface {
	// Tools returns the tool catalog of conn's MCP server that the attempt
	// starts with. It fails with reconnect_required while conn is not
	// connected or its app is invalid, and with an outcome of Spec 095
	// Errors when a listing fails.
	Tools(ctx context.Context, conn *connection.Connection) (*connection.Catalog, error)
	// Account returns the account that conn acts as under the credential
	// of generation, for the step's record, with every stored value of
	// conn removed. It fails once conn or generation is no longer stored.
	Account(ctx context.Context, conn *connection.Connection, generation int64) (string, error)
	// Check reports whether conn can take a call with the credential of
	// generation, the generation of the catalog the attempt starts with,
	// without sending a request. It fails with an *MCPCallError of
	// connection_changed once conn was rotated, reconnected, removed, or
	// replaced since, and of reconnect_required while conn is not
	// connected or its app is invalid.
	Check(ctx context.Context, conn *connection.Connection, generation int64) error
	// Call sends one tools/call of tool, with the JSON object args, to
	// conn's server with the credential of generation, and returns the
	// server's answer with every stored value removed. A call that gets no
	// answer to hand to the agent fails with an *MCPCallError, whose
	// Dispatched reports whether the server may have received the
	// tools/call; any other error means that it was not sent.
	Call(ctx context.Context, conn *connection.Connection, generation int64, tool string, args json.RawMessage) (*MCPResult, error)
	// End ends the attempt, after its last call.
	End()
}

// MCPAttendedTools is an MCPAttempt whose gateway lets fewer tools run
// unattended than the step's unattended names, as on a worker, where the
// steps of one name share the tools that each of them lets run unattended.
type MCPAttendedTools interface {
	// Attended reports whether the last catalog of conn that Tools
	// returned needs an approval for tool.
	Attended(conn *connection.Connection, tool string) bool
}

// MCPResult is an MCP server's answer to a tool call, with every stored
// value of its connection removed (Spec 095 "Calls").
type MCPResult struct {
	// Text holds the text content, and a line that names the type of each
	// other content item.
	Text string
	// Structured is the structuredContent of the answer, or nil.
	Structured json.RawMessage
	// IsError is set for a tool error: a result with isError, or an MCP
	// error answer.
	IsError bool
}

// MCPOutcome is an outcome of a call of the MCP gateway (Spec 095
// "Errors").
type MCPOutcome string

// The outcomes of a call that the server side of the MCP gateway gives.
const (
	MCPConnectionChanged    MCPOutcome = "connection_changed"
	MCPReconnectRequired    MCPOutcome = "reconnect_required"
	MCPAuthRejected         MCPOutcome = "auth_rejected"
	MCPInsufficientScope    MCPOutcome = "insufficient_scope"
	MCPRateLimited          MCPOutcome = "rate_limited"
	MCPUpstreamUnavailable  MCPOutcome = "upstream_unavailable"
	MCPUpstreamError        MCPOutcome = "upstream_error"
	MCPResultTooLarge       MCPOutcome = "result_too_large"
	MCPConfirmationRequired MCPOutcome = "confirmation_required"
	MCPConnectionForbidden  MCPOutcome = "connection_forbidden"
	MCPGatewayUnavailable   MCPOutcome = "gateway_unavailable"
	MCPToolNotOffered       MCPOutcome = "tool_not_offered"
	MCPApprovalRequired     MCPOutcome = "approval_required"
	MCPRequestTooLarge      MCPOutcome = "request_too_large"
)

// MCPCallError is a call of the MCP gateway that was refused or got no
// answer to hand to the agent. Its text names no endpoint and holds no
// stored value.
type MCPCallError struct {
	Outcome MCPOutcome
	Text    string
	// RetryAfter is the valid Retry-After of a rate_limited answer, with the
	// stored values masked, as the agent may see it; empty otherwise.
	RetryAfter string
	// RetryAt is the time that the valid Retry-After names, which holds the
	// server; zero otherwise. It reaches no agent.
	RetryAt time.Time
	// Dispatched reports that the gateway handed a tools/call request of
	// the call to the server's transport, in any try, so the server may
	// have received it. A call that stopped before, such as on a failed
	// session open or a credential rotated after the policy's checks, has
	// it unset.
	Dispatched bool
}

func (e *MCPCallError) Error() string { return string(e.Outcome) + ": " + e.Text }

// WithMCPGateway sets the gateway of the MCP servers of the run's steps.
func WithMCPGateway(gateway MCPGateway) ContextOption {
	return func(o *contextOptions) {
		o.MCPGateway = gateway
	}
}

// WithSkillsDir sets the skills directory of the run's namespace.
func WithSkillsDir(dir string) ContextOption {
	return func(o *contextOptions) {
		o.SkillsDir = dir
	}
}

// SkillFiles gives a step the files of a skill (Spec 091).
type SkillFiles interface {
	// SkillsDir returns a skills directory that holds the current version of
	// the skill name, for the step stepName of the DAG dagName. The caller
	// reads it as the skills directory of a local run.
	SkillsDir(ctx context.Context, dagName, stepName, name string) (string, error)
}

// WithSkillFiles sets the source of the files of the run's skills.
func WithSkillFiles(files SkillFiles) ContextOption {
	return func(o *contextOptions) {
		o.SkillFiles = files
	}
}

// WithAgentRunOnWorker records whether the coordinator of a run on a worker
// runs agent.run there.
func WithAgentRunOnWorker(supported bool) ContextOption {
	return func(o *contextOptions) {
		o.AgentRunOnWorker = supported
	}
}

// WithNoReuse records that manifest hits are disabled for the run.
func WithNoReuse(disabled bool) ContextOption {
	return func(o *contextOptions) {
		o.NoReuse = disabled
	}
}

// WithRedirectRoot sets where the run writes step redirect files.
func WithRedirectRoot(root RedirectRoot) ContextOption {
	return func(o *contextOptions) {
		o.RedirectRoot = root
	}
}

// WithSecretValues records the secret values the run resolved its secrets
// from in place of their providers.
func WithSecretValues(values map[string]string) ContextOption {
	return func(o *contextOptions) {
		o.SecretValues = values
	}
}

// WithDAGRunLogDir sets the base log directory for newly persisted DAG runs.
func WithDAGRunLogDir(dir string) ContextOption {
	return func(o *contextOptions) {
		o.DAGRunLogDir = dir
	}
}

// WithDAGRunArtifactDir sets the base artifact directory for newly persisted DAG runs.
func WithDAGRunArtifactDir(dir string) ContextOption {
	return func(o *contextOptions) {
		o.DAGRunArtifactDir = dir
	}
}

// WithWorkDir sets the per-DAG-run working directory path.
func WithWorkDir(dir string) ContextOption {
	return func(o *contextOptions) {
		o.workDir = dir
	}
}

// WithDAGDir sets the folder of the files beside the DAG.
func WithDAGDir(dir string) ContextOption {
	return func(o *contextOptions) {
		o.DAGDir = dir
	}
}

// WithWebhookPayloadFile sets the file with the request body of a webhook
// run, which the steps read through WEBHOOK_PAYLOAD_FILE.
func WithWebhookPayloadFile(path string) ContextOption {
	return func(o *contextOptions) {
		o.webhookPayloadFile = path
	}
}

// WithArtifactDir sets the per-DAG-run artifacts directory path.
func WithArtifactDir(dir string) ContextOption {
	return func(o *contextOptions) {
		o.artifactDir = dir
	}
}

// WithRuntimeProfile sets the selected profile metadata for this run context.
func WithRuntimeProfile(name, resolvedAt string, entries []ir.RuntimeProfileEntry) ContextOption {
	return func(o *contextOptions) {
		o.ProfileName = name
		o.ProfileResolvedAt = resolvedAt
		o.ProfileEntries = append([]ir.RuntimeProfileEntry(nil), entries...)
	}
}

// NewContext creates a new context with DAG execution metadata.
// Required: ctx, dag, dagRunID, logFile
// Optional: use ContextOption functions (WithDAGLoader, WithParams, etc.)
func NewContext(
	ctx context.Context,
	dag *ir.DAG,
	dagRunID string,
	logFile string,
	opts ...ContextOption,
) context.Context {
	// Apply options
	options := &contextOptions{}
	for _, opt := range opts {
		opt(options)
	}
	options.A2AContextID = effectiveA2AContextID(dagRunID, options)

	defaultEnvs := stringutil.KeyValuesToMap(options.defaultEnvs)
	defaultSecretEnvs := stringutil.KeyValuesToMap(options.defaultSecretEnvs)
	params := stringutil.KeyValuesToMap(options.params)
	managedEnvs := buildManagedDAGRunEnvs(ctx, dag, dagRunID, logFile, options)
	selectedEnvs := stringutil.KeyValuesToMap(options.envs)
	if options.webhookPayloadFile != "" {
		selectedEnvs[runenv.EnvKeyWebhookPayloadFile] = options.webhookPayloadFile
	}
	toolEnvs := stringutil.KeyValuesToMap(options.toolEnvs)
	// Mixed toolsets carry a separate complete environment for skill steps.
	// Consume its transport keys here; they must never reach subprocesses.
	for key, value := range toolEnvs {
		if name, ok := strings.CutPrefix(key, tools.HarnessSkillEnvPrefix); ok && tools.IsManagedEnvKey(name) {
			if options.HarnessSkillToolEnvs == nil {
				options.HarnessSkillToolEnvs = make(map[string]string)
			}
			options.HarnessSkillToolEnvs[name] = value
			delete(toolEnvs, key)
		}
	}
	if dag.Tools.HasOnlyInferredHarnessSkills() && toolEnvs[tools.EnvManifest] != "" {
		options.HarnessSkillToolEnvs = toolEnvs
		toolEnvs = nil
	}
	profileDefaults := stringutil.KeyValuesToMap(options.profileDefaults)
	profileDefaultSecrets := stringutil.KeyValuesToMap(options.profileDefaultSec)
	profileSelected := stringutil.KeyValuesToMap(options.profileSelected)
	profileSelectedSecrets := stringutil.KeyValuesToMap(options.profileSelectedSec)

	// Run-scoped values exist only once the run is set up, so loading never saw them.
	// The DAG env reaches every step, so in a DAG with step scope or with an
	// agent.run step it reads no secret (Spec 103).
	dagEnvReadsSecrets := !dag.SharedValuesReadNoSecret()
	// DAG_DIR is the weakest value of the run, so that a DAG keeps its own.
	dagDirEnvs := make(map[string]string)
	if options.DAGDir != "" {
		dagDirEnvs[runenv.EnvKeyDAGDir] = options.DAGDir
	}
	runScoped := maps.Clone(dagDirEnvs)
	maps.Copy(runScoped, profileDefaults)
	if dagEnvReadsSecrets {
		maps.Copy(runScoped, profileDefaultSecrets)
	}
	maps.Copy(runScoped, defaultEnvs)
	if dagEnvReadsSecrets {
		maps.Copy(runScoped, defaultSecretEnvs)
	}
	maps.Copy(runScoped, managedEnvs)

	baseForDAGEnv := maps.Clone(runScoped)
	maps.Copy(baseForDAGEnv, params)
	maps.Copy(baseForDAGEnv, managedEnvs)

	runBuiltinContext := buildDAGRunBuiltinContext(dag, dagRunID, managedEnvs, options)
	defaultSecrets := slices.Concat(options.profileDefaultSec, options.defaultSecretEnvs)
	secretMasks := runSecretMasks(slices.Concat(defaultSecrets, options.profileSelectedSec, options.secretEnvs))
	evaluatedDAGEnvs := evaluateDAGEnvRuntime(ctx, dag, params, baseForDAGEnv, runScoped, secretMasks, managedEnvs, runBuiltinContext, options.Dates, options.Node)

	secretEnvs := stringutil.KeyValuesToMap(options.secretEnvs)

	// Build EnvScope with proper source tracking and layering.
	// Seed the lowest-precedence layer from filtered BaseEnv so workflow step
	// subprocesses stay isolated from arbitrary host env inherited by parent-
	// spawned dagu start/retry/restart commands, and from Dagu's own
	// credentials, which those commands need and steps do not.
	// Precedence (highest to lowest): secrets > managed run env >
	// execution env > DAG env > params > defaults > inherited parent env >
	// BaseEnv.
	scope := cmnvalue.NewEnvScope(nil, false)
	if host := hostEnv(ctx); host != nil {
		scope = scope.WithEntries(host, cmnvalue.EnvSourceOS)
	}
	// An in-process child run observes the parent run scope as its ambient
	// environment. The layer sits just above the process environment so the
	// values the step passed as the child's own params, and everything else
	// the child declares or resolves, win on conflict. The parent's run
	// values describe the parent run, so the child keeps none of them.
	inheritedEnvs := slices.DeleteFunc(options.inheritedEnvs, func(entry cmnvalue.EnvEntry) bool {
		return runenv.IsNonTransferableRunEnvKey(entry.Key)
	})
	scope = scope.WithEnvEntries(inheritedEnvs)
	scope = scope.WithEntries(dagDirEnvs, cmnvalue.EnvSourceDAGEnv)
	scope = scope.WithEntriesOrigin(profileDefaults, cmnvalue.EnvSourceDAGEnv, runtimeProfileOrigin)
	scope = scope.WithEntriesOrigin(profileDefaultSecrets, cmnvalue.EnvSourceSecret, runtimeProfileOrigin)
	scope = scope.WithEntries(defaultEnvs, cmnvalue.EnvSourceDAGEnv)
	scope = scope.WithEntries(defaultSecretEnvs, cmnvalue.EnvSourceSecret)
	// The DAG env may hold a default secret that another of its name hides.
	scope = scope.WithMaskedSecrets(runSecretMasks(defaultSecrets))
	scope = scope.WithEntries(params, cmnvalue.EnvSourceParam)
	scope = scope.WithEntries(managedEnvs, cmnvalue.EnvSourceDAGEnv)
	scope = scope.WithEntries(evaluatedDAGEnvs, cmnvalue.EnvSourceDAGEnv)
	scope = scope.WithEntriesOrigin(profileSelected, cmnvalue.EnvSourceDAGEnv, runtimeProfileOrigin)
	scope = scope.WithEntries(selectedEnvs, cmnvalue.EnvSourceDAGEnv)
	scope = scope.WithEntries(toolEnvs, cmnvalue.EnvSourceTools)
	// Managed DAG-run envs are generated by Dagu and must remain stable even
	// when params, DAG env, or execution-scoped env vars reuse those names.
	scope = scope.WithEntries(managedEnvs, cmnvalue.EnvSourceDAGEnv)
	scope = scope.WithEntriesOrigin(profileSelectedSecrets, cmnvalue.EnvSourceSecret, runtimeProfileOrigin)
	if len(secretEnvs) > 0 {
		scope = scope.WithEntries(secretEnvs, cmnvalue.EnvSourceSecret)
	}
	scope = scope.WithMaskedSecrets(options.maskedSecrets)

	// Fields the caller cannot set through an option, because they are derived
	// from the required arguments or from the environment layering above.
	options.DAG = dag
	options.DAGRunID = dagRunID
	options.Shell = dag.Shell
	options.BaseEnv = config.GetBaseEnv(ctx)
	options.EnvScope = scope
	options.RunWorkDir = options.workDir
	options.RunArtifactDir = options.artifactDir

	return context.WithValue(ctx, dagCtxKey{}, options.Context)
}

// effectiveA2AContextID returns the contextId of the run's A2A task, as
// GetTask reports it: the one the client sent, else the run ID of an A2A run.
// Other runs have none.
func effectiveA2AContextID(dagRunID string, options *contextOptions) string {
	if options.A2AContextID != "" {
		return options.A2AContextID
	}
	if options.TriggerType == ir.TriggerTypeA2A {
		return dagRunID
	}
	return ""
}

// hostEnv returns the process environment a run admits: BaseEnv without
// Dagu's credentials and without the values Dagu manages for a run. A step
// that starts dagu passes the values of its own run on, which describe that
// run and not the one being set up.
func hostEnv(ctx context.Context) map[string]string {
	baseEnv := config.GetBaseEnv(ctx)
	if baseEnv == nil {
		return nil
	}
	env := stringutil.KeyValuesToMap(baseEnv.WithoutCredentials())
	maps.DeleteFunc(env, func(key, _ string) bool {
		return runenv.IsNonTransferableRunEnvKey(key)
	})
	return env
}

func evaluateDAGEnvRuntime(
	ctx context.Context,
	dag *ir.DAG,
	runtimeParams map[string]string,
	base map[string]string,
	runScoped map[string]string,
	secretMasks map[string]string,
	protected map[string]string,
	runBuiltinContext cmnvalue.BuiltinContext,
	dates cmnvalue.Values,
	node *cmnvalue.BoundNode,
) map[string]string {
	var envList []string
	var params cmnvalue.Values
	var paramsJSON string
	var paramDeclarations cmnvalue.Values
	if dag != nil {
		envList = dag.Env
		params = dag.ParamValues()
		paramsJSON = dag.ParamsJSON
		paramDeclarations = dag.ParamDeclarations()
	}
	if len(runtimeParams) > 0 {
		params = cmnvalue.Values{}
		for key, value := range runtimeParams {
			params[key] = value
		}
	}
	if len(envList) == 0 {
		return nil
	}

	// Loading already resolved the DAG's own root env entries, so they only
	// complete references to run-scoped values; their inserted text stays literal.
	// Base-config entries before them and entries added for the run after them
	// get the full runtime pass.
	span := dag.RootEnvSpan
	if span.Start < 0 || span.End > len(envList) || span.Start > span.End {
		span = ir.EnvSpan{}
	}
	result := make(map[string]string, len(envList))
	scope := cmnvalue.NewEnvScope(nil, false)
	if host := hostEnv(ctx); host != nil {
		scope = scope.WithEntries(host, cmnvalue.EnvSourceOS)
	}
	// The entries to evaluate, base and runScoped do not tell which of their
	// values are secrets.
	scope = scope.WithEntries(base, cmnvalue.EnvSourceDAGEnv).WithMaskedSecrets(secretMasks)
	completionScope := cmnvalue.NewEnvScope(nil, false).WithEntries(runScoped, cmnvalue.EnvSourceDAGEnv).WithMaskedSecrets(secretMasks)

	for i, entry := range envList {
		key, value, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		if _, ok := protected[key]; ok {
			continue
		}

		var resolver cmnvalue.Resolver
		var field cmnvalue.Field
		if i >= span.Start && i < span.End {
			resolver = cmnvalue.NewResolver(
				cmnvalue.StaticScope{Dates: dag.DateNames()},
				cmnvalue.RuntimeScope{Env: completionScope, BuiltinContext: runBuiltinContext, Dates: dates, Node: node},
			)
			field = cmnvalue.DAGEnvCompletionField("env." + key)
		} else {
			resolver = cmnvalue.NewResolver(
				cmnvalue.StaticScope{Params: paramDeclarations, Dates: dag.DateNames()},
				cmnvalue.RuntimeScope{Params: params, ParamsJSON: paramsJSON, Env: scope, BuiltinContext: runBuiltinContext, Dates: dates, Node: node},
			)
			field = cmnvalue.RuntimeDAGEnvField("env." + key)
		}
		evaluated, err := resolver.String(ctx, value, field)
		if err != nil {
			evaluated = value
		}
		// Loading did not see base-config entries, so the DAG's own entries may still refer to them.
		if i < span.Start {
			completionScope = completionScope.WithEntry(key, evaluated, cmnvalue.EnvSourceDAGEnv)
		}
		result[key] = evaluated
		scope = scope.WithEntry(key, evaluated, cmnvalue.EnvSourceDAGEnv)
	}

	return result
}

// CreationContext returns the context values a run has when it is created,
// which a param's eval may read: the DAG name, the run ID, and the slot and
// its window.
func CreationContext(dagName, dagRunID, scheduleTime string, window ir.ScheduleWindow) cmnvalue.BuiltinContext {
	options := &contextOptions{}
	WithScheduleTime(scheduleTime)(options)
	WithScheduleWindow(window)(options)
	return buildDAGRunBuiltinContext(&ir.DAG{Name: dagName}, dagRunID, nil, options)
}

func buildDAGRunBuiltinContext(
	dag *ir.DAG,
	dagRunID string,
	managedEnvs map[string]string,
	options *contextOptions,
) cmnvalue.BuiltinContext {
	values := make(map[string]string)
	if dag != nil && dag.Name != "" {
		values["context.dag.name"] = dag.Name
	}
	addDAGRunBuiltinValue(values, "context.run.id", dagRunID)
	addDAGRunBuiltinValue(values, "context.attempt.started_at", options.RunStartedAt)
	addDAGRunBuiltinValue(values, "context.run.scheduled_at", options.ScheduleTime)
	addDAGRunBuiltinValue(values, "context.run.interval_start", options.IntervalStart)
	addDAGRunBuiltinValue(values, "context.run.interval_end", options.ScheduleTime)
	addDAGRunBuiltinValue(values, "context.run.next_scheduled_at", options.NextScheduledAt)
	addDAGRunBuiltinValue(values, "context.run.timezone", options.ScheduleTimezone)
	if rootDAGRunContextAvailable(options.RootDAGRun, dag, dagRunID) {
		addDAGRunBuiltinValue(values, "context.run.root_name", options.RootDAGRun.Name)
		addDAGRunBuiltinValue(values, "context.run.root_id", options.RootDAGRun.ID)
	}
	addDAGRunBuiltinValue(values, "context.attempt.id", options.AttemptID)
	addDAGRunBuiltinValue(values, "context.trigger.type", options.TriggerType.String())
	addDAGRunBuiltinValue(values, "context.trigger.actor", options.TriggerActor)
	addDAGRunBuiltinValue(values, "context.a2a.context_id", options.A2AContextID)
	addDAGRunBuiltinValue(values, "context.a2a.context_key", options.A2AContextKey)
	addDAGRunBuiltinValue(values, "context.paths.log_file", managedEnvs[runenv.EnvKeyDAGRunLogFile])
	addDAGRunBuiltinValue(values, "context.paths.work_dir", managedEnvs[runenv.EnvKeyDAGRunWorkDir])
	addDAGRunBuiltinValue(values, "context.paths.dag_dir", options.DAGDir)
	addDAGRunBuiltinValue(values, "context.paths.artifacts_dir", managedEnvs[runenv.EnvKeyDAGRunArtifactsDir])
	addDAGRunBuiltinValue(values, "context.paths.wiki_dir", managedEnvs[runenv.EnvKeyDAGWikiDir])
	addDAGRunBuiltinValue(values, "context.paths.docs_dir", managedEnvs[runenv.EnvKeyDAGDocsDir])
	addDAGRunBuiltinValue(values, "context.profile.name", options.ProfileName)
	addDAGRunBuiltinValue(values, "context.profile.resolved_at", options.ProfileResolvedAt)
	return cmnvalue.NewBuiltinContext(values)
}

func rootDAGRunContextAvailable(root ir.DAGRunRef, dag *ir.DAG, dagRunID string) bool {
	if root.Zero() {
		return false
	}
	if dag != nil && root.Name == dag.Name && root.ID == dagRunID {
		return false
	}
	return true
}

func addDAGRunBuiltinValue(values map[string]string, path, value string) {
	if value == "" {
		return
	}
	values[path] = value
}

// WithContext returns a new context with the given DAGContext.
// This is useful for tests that need to set up a DAGContext directly.
func WithContext(ctx context.Context, rCtx Context) context.Context {
	return context.WithValue(ctx, dagCtxKey{}, rCtx)
}

// GetContext retrieves the DAGContext from the context.
func GetContext(ctx context.Context) Context {
	value := ctx.Value(dagCtxKey{})
	if value == nil {
		logger.Error(ctx, "DAGContext not found in context")
		return Context{}
	}
	execEnv, ok := value.(Context)
	if !ok {
		logger.Error(ctx, "Invalid DAGContext type in context")
		return Context{}
	}
	return execEnv
}

// MustContext returns the DAGContext from the context and panics when one is
// not present. Use it where a fully initialized dag-run context is a caller
// invariant; use LookupContext where absence is valid.
func MustContext(ctx context.Context) Context {
	rCtx, ok := LookupContext(ctx)
	if !ok {
		panic("exec: no dag-run Context is installed in the context")
	}
	return rCtx
}

// LookupContext returns the DAGContext when one is present in ctx.
func LookupContext(ctx context.Context) (Context, bool) {
	value := ctx.Value(dagCtxKey{})
	if value == nil {
		return Context{}, false
	}
	execEnv, ok := value.(Context)
	if !ok {
		return Context{}, false
	}
	return execEnv, true
}

type dagCtxKey struct{}
