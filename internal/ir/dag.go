// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/mailer/oauthconfig"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/robfig/cron/v3"
)

// Supported DAG execution types.
const (
	// TypeGraph runs dependency-aware steps in parallel where possible.
	TypeGraph = "graph"
	// TypeChain runs steps strictly in declaration order.
	TypeChain = "chain"
	// TypeAgent lets an LLM choose which step runs next until every task is complete.
	TypeAgent = "agent"
	// TypeBuild runs a graph while reusing verified file materializations.
	TypeBuild = "build"
)

// DefaultMaxOutputSize is the default maximum captured step output size in bytes.
const DefaultMaxOutputSize = 1024 * 1024

// LogOutputMode represents the mode for log output handling.
// It determines how stdout and stderr are written to log files.
type LogOutputMode string

const (
	// LogOutputSeparate keeps stdout and stderr in separate files (.out and .err).
	// This is the default behavior for backward compatibility.
	LogOutputSeparate LogOutputMode = "separate"

	// LogOutputMerged combines stdout and stderr into a single log file (.log).
	// Both streams are interleaved in the order they are written.
	LogOutputMerged LogOutputMode = "merged"
)

// EffectiveLogOutput returns the effective log output mode for a step.
// Priority: step-level > DAG-level > default (LogOutputSeparate).
func EffectiveLogOutput(dag *DAG, step *Step) LogOutputMode {
	if step != nil && step.LogOutput != "" {
		return step.LogOutput
	}
	if dag != nil && dag.LogOutput != "" {
		return dag.LogOutput
	}
	return LogOutputSeparate
}

// DAG contains all information about a DAG.
type DAG struct {
	// WorkingDir is the working directory to run the DAG.
	// Default value is the directory of DAG file.
	// Relative paths are resolved at build time; variables are expanded at runtime.
	// Supports environment variable templates (e.g., ${MY_DIR}).
	WorkingDir string `json:"workingDir,omitempty"`
	// WorkingDirExplicit is true when WorkingDir was explicitly set in YAML,
	// base config, or via DefaultWorkingDir option. When false, WorkingDir
	// was auto-defaulted by the loader to the DAG file's parent directory.
	// Not serialized — runtime-only flag.
	WorkingDirExplicit bool `json:"-"`
	// Location is the absolute path to the DAG file and can be blank.
	Location string `json:"location,omitempty"`
	// SourceFile is the original DAG file path this run was loaded from.
	// Unlike Location, it is provenance-only and is preserved even when queued
	// execution clears or rewrites runtime locations.
	SourceFile string `json:"sourceFile,omitempty"`
	// Group is the group name of the DAG. This is optional.
	Group string `json:"group,omitempty"`
	// Name is the name of the DAG. The default is the filename without the extension.
	Name string `json:"name,omitempty"`
	// Type is the execution type. Default is graph.
	Type string `json:"type,omitempty"`
	// Tasks are the goals an agent DAG must satisfy before it concludes.
	// Only meaningful when Type is TypeAgent.
	Tasks []AgentTask `json:"tasks,omitempty"`
	// Shell is the default shell to use for all steps in this DAG.
	// If not specified, the system default shell is used.
	// Can be overridden at the step level.
	// Supports environment variable templates (e.g., ${MY_SHELL}).
	Shell string `json:"shell,omitempty"`
	// ShellArgs contains additional arguments to pass to the shell.
	// These are populated when Shell is specified as a string with arguments
	// (e.g., "bash -e") or as an array (e.g., ["bash", "-e"]).
	// Supports environment variable templates.
	ShellArgs []string `json:"shellArgs,omitempty"`
	// Dotenv is the path to the dotenv file. This is optional.
	Dotenv []string `json:"dotenv,omitempty"`
	// Labels contains the list of labels for the DAG. This is optional.
	Labels Labels `json:"labels,omitempty"`
	// Description is the description of the DAG. This is optional.
	Description string `json:"description,omitempty"`
	// Schedule configuration for starting, stopping, and restarting the DAG.
	Schedule []Schedule `json:"schedule,omitempty"`
	// Calendar is the calendar of start schedules that name none.
	Calendar string `json:"calendar,omitempty"`
	// Dates derives dates from the run's schedule slot, in declaration
	// order.
	Dates []DateSpec `json:"dates,omitempty"`
	// StopSchedule contains the cron expressions for stopping the DAG.
	StopSchedule []Schedule `json:"stopSchedule,omitempty"`
	// RestartSchedule contains the cron expressions for restarting the DAG.
	RestartSchedule []Schedule `json:"restartSchedule,omitempty"`
	// SkipIfSuccessful indicates whether to skip the DAG if it was successful previously.
	// E.g., when the DAG has already been executed manually before the scheduled time.
	SkipIfSuccessful bool `json:"skipIfSuccessful,omitempty"`
	// Disabled is true when the DAG sets disabled: true. It then gets no new
	// run, not even as a sub-DAG.
	Disabled bool `json:"disabled,omitempty"`
	// CatchupWindow is the lookback horizon for missed cron intervals.
	// If set, enables catch-up on scheduler restart. If omitted, no catch-up.
	CatchupWindow time.Duration `json:"catchupWindow,omitempty"`
	// OverlapPolicy controls behavior when a new run is triggered while one is active.
	// Defaults to "skip". See OverlapPolicy constants for options.
	OverlapPolicy OverlapPolicy `json:"overlapPolicy,omitempty"`
	// Env contains a list of environment variables to be set before running the DAG.
	// Note: This field is evaluated at build time and may contain secrets.
	// It is excluded from JSON serialization to prevent secret leakage.
	Env []string `json:"-"`
	// Consts contains immutable values resolved while loading the DAG.
	Consts map[string]any `json:"consts,omitempty"`
	// EnvEvaluated reports whether Env is safe to reuse as resolved build env.
	EnvEvaluated bool `json:"-"`
	// RootEnvSpan locates the DAG's own root env entries in Env when loading
	// resolved them. Base-config entries come before it, and entries added for
	// a run, such as dotenv values, come after it.
	RootEnvSpan EnvSpan `json:"-"`
	// RootEnvText holds the entries that RootEnvSpan locates as the DAG writes
	// them, before loading resolved them.
	RootEnvText []string `json:"-"`
	// Unplaced reports whether the load left the queue or worker selector as
	// written. A DAG loaded so shows what the file says; a run needs the DAG
	// loaded with its params.
	Unplaced bool `json:"-"`
	// RuntimeResolved reports whether dotenv resolution is complete for Env.
	RuntimeResolved bool `json:"-"`
	// PresolvedBuildEnv stores resolved DAG/base-config env entries needed to
	// rebuild the DAG from persisted YAML during retry/restart paths.
	// It is serialized with dag.json because direct retry/restart cannot rely on
	// parent-process transport once the original process has exited.
	PresolvedBuildEnv map[string]string `json:"presolvedBuildEnv,omitempty"`
	// LogDir is the directory where the logs are stored.
	LogDir string `json:"logDir,omitempty"`
	// Artifacts config controls optional DAG run artifact storage.
	Artifacts *ArtifactsConfig `json:"artifacts,omitempty"`
	// LogOutput specifies how stdout and stderr are handled in log files.
	// Can be "separate" (default) for separate .out and .err files,
	// or "merged" for a single combined .log file.
	LogOutput LogOutputMode `json:"logOutput,omitempty"`
	// DefaultParams contains the default parameters to be passed to the DAG.
	DefaultParams string `json:"defaultParams,omitempty"`
	// ParamDefs contains ordered parameter metadata derived from DAG params.
	// It is exposed to the API for typed UI rendering and validation hints.
	ParamDefs []ParamDef `json:"paramDefs,omitempty"`
	// ParamSchema contains the resolved JSON Schema for schema-backed DAG params
	// when that schema is safe for direct UI form rendering.
	ParamSchema json.RawMessage `json:"paramSchema,omitempty"`
	// Params contains the list of parameters to be passed to the DAG.
	// Note: This field is evaluated at build time and may contain secrets.
	// It is excluded from JSON serialization to prevent secret leakage.
	Params []string `json:"-"`
	// ParamsJSON contains the JSON representation of the resolved parameters.
	// When params were supplied as JSON, the original payload is preserved.
	// Steps can consume this via the DAG_PARAMS_JSON environment variable.
	// Note: This field is evaluated at build time and may contain secrets.
	// It is excluded from JSON serialization to prevent secret leakage.
	ParamsJSON string `json:"-"`
	// DeferredParams names the params whose eval waits for the run, which
	// evaluates them as it starts. They have no value until then, and so the
	// env built with the DAG may lack them.
	DeferredParams []string `json:"deferredParams,omitempty"`
	// GivenParams holds the params that the DAG was loaded with, as the caller
	// wrote them: without defaults, evals, or the names of positional values.
	GivenParams []string `json:"-"`
	// EvaluatedParams names the params whose eval the load ran. A load runs
	// one before the run only for a queue or worker selector that reads params.
	EvaluatedParams []string `json:"-"`
	// AcceptedParams lists the named params that the DAG and its base config
	// declare, sorted, when a run can pass no other name but those Dagu passes
	// itself. It is nil when the DAG declares no named param or leaves the set
	// of names open.
	AcceptedParams []string `json:"-"`
	// Steps contains the list of steps in the DAG.
	Steps []Step `json:"steps,omitempty"`
	// HandlerOn contains the steps to be executed on different events.
	HandlerOn HandlerOn `json:"handlerOn,omitzero"`
	// Preconditions contains the conditions to be met before running the DAG.
	Preconditions []*Condition `json:"preconditions,omitempty"`
	// SMTP contains the SMTP configuration.
	// Excluded from JSON: may contain password.
	SMTP *SMTPConfig `json:"-"`
	// MailAccounts contains the mail accounts used by mail actions.
	// Excluded from JSON: may contain passwords and tokens.
	MailAccounts MailAccounts `json:"-"`
	// ErrorMail contains the mail configuration for errors.
	ErrorMail *MailConfig `json:"errorMail,omitempty"`
	// InfoMail contains the mail configuration for informational messages.
	InfoMail *MailConfig `json:"infoMail,omitempty"`
	// WaitMail contains the mail configuration for wait status.
	WaitMail *MailConfig `json:"waitMail,omitempty"`
	// MailOn contains the conditions to send mail.
	MailOn *MailOn `json:"mailOn,omitempty"`
	// Timeout specifies the maximum execution time of the DAG task.
	Timeout time.Duration `json:"timeout,omitempty"`
	// Delay is the delay before starting the DAG.
	Delay time.Duration `json:"delay,omitempty"`
	// RestartWait is the time to wait before restarting the DAG.
	RestartWait time.Duration `json:"restartWait,omitempty"`
	// RestartPolicy makes the scheduler keep a run of the DAG alive: a new run is
	// started RestartWait after the previous one ends. See specs/080-restart-policy.md.
	RestartPolicy RestartPolicy `json:"restartPolicy,omitempty"`
	// MaxActiveSteps specifies the maximum concurrent steps to run in an execution.
	MaxActiveSteps int `json:"maxActiveSteps,omitempty"`
	// MaxActiveRuns specifies the maximum number of concurrent dag-runs.
	// DEPRECATED: This field is ignored for local (DAG-based) queues.
	// For concurrency control, define a global queue in config and use the 'queue' field.
	MaxActiveRuns int `json:"maxActiveRuns,omitempty"`
	// MaxCleanUpTime is the maximum time to wait for cleanup when the DAG is stopped.
	MaxCleanUpTime time.Duration `json:"maxCleanUpTime,omitempty"`
	// HistRetentionDays is the number of days to keep the history of dag-runs.
	HistRetentionDays int `json:"histRetentionDays,omitempty"`
	// HistRetentionRuns is the number of dag-runs to keep in history.
	HistRetentionRuns int `json:"histRetentionRuns,omitempty"`
	// SlotRetentionDays is the number of days to keep the record of each
	// schedule slot. It outlasts the run history it records.
	SlotRetentionDays int `json:"slotRetentionDays,omitempty"`
	// Queue is the name of the queue to assign this DAG to.
	Queue string `json:"queue,omitempty"`
	// RetryPolicy controls automatic DAG-level retry behavior for failed runs.
	RetryPolicy *DAGRetryPolicy `json:"retryPolicy,omitempty"`
	// NodeRequired makes the DAG run only bound to one inventory node, as a
	// child of a node step or started with exactly one node (RFC 013).
	NodeRequired bool `json:"nodeRequired,omitempty"`
	// WorkerSelector defines labels required for worker selection in distributed execution.
	// If specified, the DAG will only run on workers with matching labels.
	WorkerSelector map[string]string `json:"workerSelector,omitempty"`
	// ForceLocal forces the DAG to run locally even when the server default is distributed.
	// Set by worker_selector: local in the DAG spec.
	ForceLocal bool `json:"forceLocal,omitempty"`
	// MaxOutputSize is the maximum size of step output to capture in bytes.
	// Default is 1MB. Output exceeding this will return an error.
	MaxOutputSize int `json:"maxOutputSize,omitempty"`
	// Outputs maps result names to the step outputs they publish (Spec 106).
	Outputs map[string]DAGOutput `json:"outputs,omitempty"`
	// OTel contains the OpenTelemetry configuration for the DAG.
	OTel *OTelConfig `json:"otel,omitempty"`
	// BuildErrors contains any errors encountered while building the DAG.
	BuildErrors []error `json:"-"`
	// BuildWarnings contains non-fatal warnings detected while building the DAG.
	BuildWarnings []string `json:"-"`
	// LocalDAGs contains DAGs defined in the same file, keyed by DAG name
	LocalDAGs map[string]*DAG `json:"localDAGs,omitempty"`
	// YamlData contains the raw YAML data of the DAG.
	YamlData []byte `json:"yamlData,omitempty"`
	// BaseConfigData contains the raw base config YAML content.
	// This is used to propagate base config through distributed execution
	// and sub-DAG chains, so workers don't need local base config files.
	BaseConfigData []byte `json:"baseConfigData,omitempty"`
	// BaseConfigWorkspace identifies the workspace supplying base configuration.
	// An empty name selects global configuration; nil denotes unknown provenance.
	BaseConfigWorkspace *string `json:"baseConfigWorkspace,omitempty"`
	// IdentityWorkspace is the workspace of the DAG's workload identities
	// while namespaces are off, or empty for a DAG without a workspace. It is
	// that of the first document of the DAG's file, or, for an action, that of
	// the DAG that runs it. Nil is unknown, and a run then gets no identity
	// token. It is set only while workload identity is on.
	IdentityWorkspace *string `json:"identityWorkspace,omitempty"`
	// IdentityFile is the file that names the DAG in the subject of its
	// workload identities when SourceFile does not hold it: the path in the
	// DAG directory of a file that was loaded from where its links lead, or
	// the file of the text that a backfill pinned. It changes nothing else of
	// a run, and is set only while workload identity is on.
	IdentityFile string `json:"identityFile,omitempty"`
	// Container contains the container definition for the DAG.
	Container *Container `json:"container,omitempty"`
	// RunConfig contains configuration for controlling user interactions during DAG runs.
	RunConfig *RunConfig `json:"runConfig,omitempty"`
	// Resources contains CPU and memory limits requested for this DAG run.
	Resources *Resources `json:"resources,omitempty"`
	// Webhook contains DAG-level webhook trigger behavior configuration.
	Webhook *WebhookConfig `json:"webhook,omitempty"`
	// Watch names the folder whose arriving files each start a run.
	Watch *WatchConfig `json:"watch,omitempty"`
	// RegistryAuths maps registry hostnames to authentication configs.
	// Optional: If not specified, falls back to DOCKER_AUTH_CONFIG or docker config.
	// Credentials are evaluated at runtime. Excluded from JSON: may contain passwords.
	RegistryAuths map[string]*AuthConfig `json:"-"`
	// SSH contains the default SSH configuration for the DAG.
	// Excluded from JSON: may contain password.
	SSH *SSHConfig `json:"-"`
	// S3 contains the default S3 configuration for the DAG.
	// Excluded from JSON: may contain credentials.
	S3 *S3Config `json:"-"`
	// LLM contains the default LLM configuration for the DAG.
	// Steps with type: chat inherit this configuration if they don't specify their own llm field.
	LLM *LLMConfig `json:"llm,omitempty"`
	// Redis contains the default Redis configuration for the DAG.
	// Steps with type: redis inherit this configuration.
	// Excluded from JSON: may contain password.
	Redis *RedisConfig `json:"-"`
	// Harness contains the default harness executor configuration for the DAG.
	// Steps with type: harness inherit this configuration.
	// Excluded from JSON: may contain API key references or provider-specific secrets.
	Harness *HarnessConfig `json:"-"`
	// Harnesses contains reusable custom harness definitions available to harness steps.
	// Excluded from JSON: derived from DAG/base config and rebuilt from YAML when needed.
	Harnesses HarnessDefinitions `json:"-"`
	// Kubernetes contains the default Kubernetes executor configuration for the DAG.
	// Steps with type: k8s or type: kubernetes inherit this configuration.
	// Excluded from JSON: may contain secret references.
	Kubernetes KubernetesConfig `json:"-"`
	// Secrets contains references to external secrets to be resolved at runtime.
	Secrets []secretref.Ref `json:"secrets,omitempty"`
	// CredentialRefs lists the registry refs that SSH connections read their
	// credentials from, each named by field path. They resolve at run start
	// and never become environment variables.
	CredentialRefs []secretref.Ref `json:"credentialRefs,omitempty"`
	// SecretStepScope is true when a step has the key secrets.
	// A step then gets only the secrets that its list names (Spec 103).
	SecretStepScope bool `json:"secretStepScope,omitempty"`
	// RunStartSecrets names the secrets that a DAG-level field that only Dagu
	// reads refers to, such as the SSH login or smtp, and the model key of an
	// agent DAG. In a DAG with step scope they resolve when the run starts,
	// also on a worker (Spec 103).
	RunStartSecrets []string `json:"runStartSecrets,omitempty"`
	// Connections lists the connections that the DAG, its steps, and its mail
	// accounts name, each once. A run checks each before its first step,
	// except those marked CheckAtUse.
	Connections []ConnectionRef `json:"connections,omitempty"`
	// MCPConnections lists the connections that steps name in mcp_servers
	// and that Connections does not check before the first step, each once
	// with the consumer mcp_servers. A run checks each before its first
	// step. One that Connections lacks serves the MCP gateway alone, so no
	// token request answers it (Spec 107 "Workers").
	MCPConnections []ConnectionRef `json:"mcpConnections,omitempty"`
	// InheritedConnections lists llm.connection, each with the CLIs of the
	// harness.run attempts that name no connection and so can take it,
	// which they do only under ai.require_connections (Spec 093 "Keys").
	// Admission and the model relay accept it; no token request does.
	InheritedConnections []ConnectionRef `json:"inheritedConnections,omitempty"`
	// Identities are the workload identities of the DAG (Spec 116), which
	// every step with InheritsIdentity gets. See IdentitiesOf.
	Identities []Identity `json:"identities,omitempty"`
	// Sandbox is the sandbox of the DAG (Spec 117), which every step with
	// InheritsSandbox runs in.
	Sandbox *Sandbox `json:"sandbox,omitempty"`
	// Tools declares external CLI tools that must be installed before the DAG runs.
	Tools *ToolConfig `json:"tools,omitempty"`
}

// DeclaresConnections reports whether d or one of its local DAGs declares
// a connection.
func (d *DAG) DeclaresConnections() bool {
	if len(d.Connections) > 0 || len(d.MCPConnections) > 0 {
		return true
	}
	for _, child := range d.LocalDAGs {
		if child != nil && child.DeclaresConnections() {
			return true
		}
	}
	return false
}

// ConnectionRef is a connection that a DAG names.
type ConnectionRef struct {
	Name string `json:"name"`
	// Consumers are the consumers that name the connection, each once,
	// such as http.request or a model step.
	Consumers []string `json:"consumers,omitempty"`
	// Servers are the services that steps call through the connection as
	// MCP servers, each once.
	Servers []string `json:"servers,omitempty"`
	// Origins are the scheme and host of each literal URL that
	// http.request steps send the connection's token to, each once.
	Origins []string `json:"origins,omitempty"`
	// CheckAtUse reports that only mail accounts name the connection, so a
	// run checks it when a step uses an account, not before its first step.
	CheckAtUse bool `json:"checkAtUse,omitempty"`
}

// EnvSpan is the half-open range [Start, End) of DAG.Env indexes.
type EnvSpan struct {
	Start int
	End   int
}

const (
	ParamDefTypeString  = "string"
	ParamDefTypeInteger = "integer"
	ParamDefTypeNumber  = "number"
	ParamDefTypeBoolean = "boolean"
)

// ParamDef describes a single DAG parameter for API/UI consumers.
// Name is empty for positional parameters. Title is an optional
// human-readable label for forms; Name remains the parameter identifier.
type ParamDef struct {
	Name        string   `json:"name,omitempty"`
	Title       string   `json:"title,omitempty"`
	Type        string   `json:"type,omitempty"`
	Default     any      `json:"default,omitempty"`
	Description string   `json:"description,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Enum        []any    `json:"enum,omitempty"`
	Minimum     *float64 `json:"minimum,omitempty"`
	Maximum     *float64 `json:"maximum,omitempty"`
	MinLength   *int     `json:"minLength,omitempty"`
	MaxLength   *int     `json:"maxLength,omitempty"`
	Pattern     *string  `json:"pattern,omitempty"`
	// Eval computes the param when the caller gives no value. A fresh build
	// sets it; it is not serialized.
	Eval string `json:"-"`
}

// paramDateRef matches an eval that is one ${dates.NAME} reference.
var paramDateRef = regexp.MustCompile(`^\$\{dates\.([A-Za-z][A-Za-z0-9_]*)\}$`)

// DateName returns the date a param takes as its value: NAME when its eval
// is one ${dates.NAME} reference.
func (p ParamDef) DateName() (string, bool) {
	match := paramDateRef.FindStringSubmatch(p.Eval)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// WebhookConfig contains DAG-level webhook trigger behavior.
type WebhookConfig struct {
	// ForwardHeaders is the allowlist of request headers to expose to
	// webhook-triggered DAG runs via the WEBHOOK_HEADERS runtime variable.
	ForwardHeaders []string `json:"forwardHeaders,omitempty"`
}

// WatchConfig names a folder whose arriving files each start a run.
type WatchConfig struct {
	// Path is the folder watched; a leading ~ is the home directory.
	Path string `json:"path"`
	// Pattern is the glob a file's name must match; empty matches every file.
	Pattern string `json:"pattern,omitempty"`
	// Interval is how often the folder is read.
	Interval time.Duration `json:"interval"`
}

// ArtifactsConfig controls DAG run artifact storage.
type ArtifactsConfig struct {
	Enabled bool   `json:"enabled"`
	Dir     string `json:"dir,omitempty"`
}

// DAGRetryPolicy contains the retry policy for a DAG run.
type DAGRetryPolicy struct {
	// Limit is the maximum number of retry attempts allowed.
	Limit int `json:"limit,omitempty"`
	// Interval is the base delay before retrying.
	Interval time.Duration `json:"interval,omitempty"`
	// IntervalSecStr preserves the original interval string representation.
	IntervalSecStr string `json:"intervalSecStr,omitempty"`
	// Backoff is the retry delay multiplier. Zero keeps a fixed interval.
	Backoff float64 `json:"backoff,omitempty"`
	// MaxInterval caps the computed retry delay.
	MaxInterval time.Duration `json:"maxInterval,omitempty"`
}

// UnmarshalJSON deserializes DAGs written by both the canonical labels field
// and the deprecated tags field used by older persisted dag.json files.
func (d *DAG) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	type alias DAG
	aux := struct {
		*alias
		DeprecatedTags Labels `json:"tags,omitempty"`
	}{
		alias: (*alias)(d),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if _, hasLabels := raw["labels"]; !hasLabels && len(aux.DeprecatedTags) > 0 {
		d.Labels = aux.DeprecatedTags
	}
	return nil
}

// LocalDAG returns a copy of the DAG named name that is defined in d's file. Its
// SourceFile is d's when d has one: d may run from a copy of its file, and its
// local DAGs were then loaded from that copy. Its IdentityWorkspace and
// IdentityFile are d's.
func (d *DAG) LocalDAG(name string) (*DAG, bool) {
	if d == nil {
		return nil, false
	}
	local, ok := d.LocalDAGs[name]
	if !ok {
		return nil, false
	}
	local = local.Clone()
	local.SourceFile = cmp.Or(d.SourceFile, local.SourceFile)
	local.IdentityWorkspace = d.IdentityWorkspace
	local.IdentityFile = d.IdentityFile
	return local, true
}

// SubjectFile returns the file that names the DAG in the subject of its
// workload identities, or "" for a DAG of no file.
func (d *DAG) SubjectFile() string {
	return cmp.Or(d.IdentityFile, d.SourceFile)
}

// ChildFile returns the file that child, a DAG that d calls, was written in.
// A DAG defined in d's file runs from a temporary copy, so its file is d's.
// A nil d calls only DAGs of other files.
func (d *DAG) ChildFile(child *DAG) string {
	if d != nil {
		if _, local := d.LocalDAGs[child.Name]; local {
			return cmp.Or(d.SourceFile, d.Location)
		}
	}
	return cmp.Or(child.SourceFile, child.Location)
}

// ChildDirs returns the directories, besides the DAG directory, where the DAGs
// that d calls are looked up: that of d's own file. A DAG of no file has none.
func (d *DAG) ChildDirs() []string {
	file := cmp.Or(d.SourceFile, d.Location)
	if file == "" {
		return nil
	}
	return []string{filepath.Dir(file)}
}

// HasLabel checks if the DAG has a label matching the given filter.
// Supports both simple labels ("production") and key-value filters ("env=prod").
func (d *DAG) HasLabel(label string) bool {
	filter, err := ParseLabelFilter(label)
	return err == nil && filter.MatchesLabels(d.Labels)
}

// HasTag checks if the DAG has a tag matching the given filter.
// Deprecated: use HasLabel.
func (d *DAG) HasTag(tag string) bool {
	return d.HasLabel(tag)
}

// Clone returns a DAG copy suitable for modifying top-level runtime state.
func (d *DAG) Clone() *DAG {
	clone := *d
	if d.PresolvedBuildEnv != nil {
		clone.PresolvedBuildEnv = maps.Clone(d.PresolvedBuildEnv)
	}
	if d.Consts != nil {
		clone.Consts = maps.Clone(d.Consts)
	}
	clone.Outputs = maps.Clone(d.Outputs)
	if d.Artifacts != nil {
		artifactsCopy := *d.Artifacts
		clone.Artifacts = &artifactsCopy
	}
	if d.SMTP != nil {
		smtpCopy := *d.SMTP
		if d.SMTP.OAuth != nil {
			oauthCopy := *d.SMTP.OAuth
			smtpCopy.OAuth = &oauthCopy
		}
		clone.SMTP = &smtpCopy
	}
	if d.MailAccounts != nil {
		clone.MailAccounts = d.MailAccounts.Clone()
	}
	if d.Resources != nil {
		clone.Resources = d.Resources.Clone()
	}
	if d.Webhook != nil {
		webhookCopy := *d.Webhook
		webhookCopy.ForwardHeaders = append([]string(nil), d.Webhook.ForwardHeaders...)
		clone.Webhook = &webhookCopy
	}
	if d.Watch != nil {
		watchCopy := *d.Watch
		clone.Watch = &watchCopy
	}
	if d.Harness != nil {
		clone.Harness = cloneHarnessConfig(d.Harness)
	}
	if d.Harnesses != nil {
		clone.Harnesses = cloneHarnessDefinitions(d.Harnesses)
	}
	if d.Kubernetes != nil {
		clone.Kubernetes = cloneKubernetesConfig(d.Kubernetes)
	}
	if d.SSH != nil {
		clone.SSH = d.SSH.clone()
	}
	return &clone
}

// HasApprovalSteps returns true if the DAG contains any steps that require
// human approval. DAGs with approval steps cannot be dispatched to workers
// because approval steps require local storage access.
func (d *DAG) HasApprovalSteps() bool {
	for _, step := range d.Steps {
		if step.Approval != nil {
			return true
		}
	}
	return false
}

// HasChatSteps reports whether Dagu keeps the conversation of any step of
// the DAG.
func (d *DAG) HasChatSteps() bool {
	return slices.ContainsFunc(d.Steps, Step.HoldsConversation)
}

// ErrWorkerSelectorApproval is returned when a worker selector is set on a DAG
// with approval steps, which must run locally.
var ErrWorkerSelectorApproval = errors.New("DAG with approval steps cannot be dispatched to workers")

// errWorkerSelectorNodeRequired is returned when a worker selector is set on
// a node: required DAG, whose bound node decides where it runs.
var errWorkerSelectorNodeRequired = errors.New("a node: required DAG runs on its bound node and cannot be dispatched to workers")

// ValidateWorkerSelector checks a selector given for one run: every key must
// be a valid label key and every value a non-empty valid label value.
func ValidateWorkerSelector(selector map[string]string) error {
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(selector)) {
		value := selector[key]
		if strings.TrimSpace(value) == "" {
			errs = append(errs, fmt.Errorf("worker selector %q: value cannot be empty", key))
			continue
		}
		if err := ValidateLabel(Label{Key: key, Value: value}); err != nil {
			errs = append(errs, fmt.Errorf("worker selector %q: %w", key, err))
		}
	}
	return errors.Join(errs...)
}

// ApplyWorkerSelector replaces the DAG's worker selector for one run, also
// clearing worker_selector: local, under the same rule as the YAML key: a DAG
// with approval steps keeps running locally.
func (d *DAG) ApplyWorkerSelector(selector map[string]string) error {
	if len(selector) == 0 {
		return nil
	}
	if err := ValidateWorkerSelector(selector); err != nil {
		return err
	}
	if d.HasApprovalSteps() {
		return NewValidationError("worker_selector", selector, ErrWorkerSelectorApproval)
	}
	if d.NodeRequired {
		return NewValidationError("worker_selector", selector, errWorkerSelectorNodeRequired)
	}
	d.WorkerSelector = maps.Clone(selector)
	d.ForceLocal = false
	return nil
}

// FormatWorkerSelector renders a selector as {key: value, ...} with sorted
// keys, for messages that name the workers a run is waiting for.
func FormatWorkerSelector(selector map[string]string) string {
	parts := make([]string, 0, len(selector))
	for _, key := range slices.Sorted(maps.Keys(selector)) {
		parts = append(parts, key+": "+selector[key])
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// MatchWorkerSelector reports whether a worker's labels satisfy every entry
// of a worker selector. Keys and values match without case, as label filters
// do. An entry with an empty value also matches a worker without that key.
func MatchWorkerSelector(labels, selector map[string]string) bool {
	for key, value := range selector {
		if !strings.EqualFold(workerLabelValue(labels, key), value) {
			return false
		}
	}
	return true
}

// workerLabelValue returns the value of the label whose key equals key
// without case, or "" when there is none. Labels reported by workers from
// before labels were lowercased may hold upper case, and may hold one key in
// two cases; then the key that sorts first wins, so every check agrees.
func workerLabelValue(labels map[string]string, key string) string {
	if value, ok := labels[key]; ok {
		return value
	}
	var match, value string
	found := false
	for k, v := range labels {
		if strings.EqualFold(k, key) && (!found || k < match) {
			match, value, found = k, v, true
		}
	}
	return value
}

// HasHumanTaskSteps reports whether the DAG declares a human task. An agent
// DAG's synthesized ask_user task does not count: it is scaffolding every
// agent carries, and the agent declines to use it outside a root run,
// so counting it here would bar agents from being composed as child DAGs.
func (d *DAG) HasHumanTaskSteps() bool {
	if d == nil {
		return false
	}
	for _, step := range d.Steps {
		if step.HumanTask != nil && (!d.IsAgent() || !IsSynthesizedAgentStep(step.Name)) {
			return true
		}
	}
	return false
}

// GetName returns the name of the DAG.
// If the name is not set, it returns the default name (filename without extension).
func (d *DAG) GetName() string {
	if d.Name != "" {
		return d.Name
	}
	filename := filepath.Base(d.Location)
	return strings.TrimSuffix(filename, filepath.Ext(filename))
}

// String returns a formatted string representation of the DAG.
func (d *DAG) String() string {
	var sb strings.Builder

	sb.WriteString("{\n")
	fmt.Fprintf(&sb, "\tName: %s\n", d.Name)
	fmt.Fprintf(&sb, "\tDescription: %s\n", strings.TrimSpace(d.Description))
	fmt.Fprintf(&sb, "\tParams: %v\n", strings.Join(d.Params, ", "))
	fmt.Fprintf(&sb, "\tLogDir: %v\n", d.LogDir)

	for i, step := range d.Steps {
		fmt.Fprintf(&sb, "\tStep%d: %s\n", i, step.String())
	}

	sb.WriteString("}\n")
	return sb.String()
}

// Validate performs basic validation of the DAG structure.
// It collects all validation errors instead of returning on first error.
func (d *DAG) Validate() error {
	var errs ErrorList

	if d.Name == "" {
		errs = append(errs, fmt.Errorf("DAG name is required"))
	}

	stepExists := make(map[string]bool, len(d.Steps))
	for _, step := range d.Steps {
		stepExists[step.Name] = true
	}

	for _, step := range d.Steps {
		for _, dep := range step.AllDepends() {
			if !stepExists[dep] {
				errs = append(errs, NewValidationError("depends", dep,
					fmt.Errorf("step %s depends on non-existent step", step.Name)))
			}
		}
	}

	if len(errs) == 0 {
		return nil
	}
	return errs
}

// NextRun returns the next scheduled run time based on the DAG's schedules.
func (d *DAG) NextRun(now time.Time) time.Time {
	var next time.Time
	for _, sched := range d.Schedule {
		t := sched.Next(now)
		if t.IsZero() {
			continue
		}
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	return next
}

// ScheduleFire is a time at which a start schedule fires.
type ScheduleFire struct {
	// Time is the fire time in the schedule's time zone, or in the zone of
	// the evaluation time when the schedule names none.
	Time time.Time
	// ScheduleIndex is the position of the firing schedule in DAG.Schedule.
	ScheduleIndex int
	// SkippedHolidays lists the holidays, since the previous fire, on which
	// the schedule's cron expression fired but its calendar did not.
	SkippedHolidays []Holiday
	// BusinessDay is the listed business-day position the fire matched, or
	// 0 when the schedule lists none.
	BusinessDay int
	// ExtraBusinessDay reports whether the fire falls on a business day only
	// because its calendar lists it as one.
	ExtraBusinessDay bool
	// Coinciding lists the schedules active under the runtime profile in
	// effect that are due at the same instant and start no run then.
	Coinciding []Coincidence
}

// Coincidence is a start schedule that starts no run at an instant because an
// active schedule preferred to it is due then too.
type Coincidence struct {
	// Index is the position in DAG.Schedule of the schedule that starts no run.
	Index int
	// PrecedingIndex is the position of the schedule that starts the run of
	// the instant.
	PrecedingIndex int
}

// UpcomingFires returns up to limit start-schedule fire times after from,
// earliest first. Schedules that fire at the same instant yield one fire,
// attributed to a one-off if present, then to the first entry of that kind.
// Coinciding lists the schedules the scheduler would not start then while
// profile is the runtime profile in effect. The result ignores scheduler
// state such as suspension, pauses, and consumed one-off schedules.
func (d *DAG) UpcomingFires(from time.Time, limit int, profile string) []ScheduleFire {
	if limit <= 0 || len(d.Schedule) == 0 {
		return nil
	}
	cursors := make([]fireCursor, len(d.Schedule))
	for i, sched := range d.Schedule {
		cursors[i] = nextFireCursor(sched, from)
	}

	var fires []ScheduleFire
	for len(fires) < limit {
		earliest := -1
		for i, cursor := range cursors {
			if cursor.at.IsZero() {
				continue
			}
			if earliest < 0 || cursor.at.Before(cursors[earliest].at) ||
				(cursor.at.Equal(cursors[earliest].at) && d.Schedule[i].IsOneOff() && !d.Schedule[earliest].IsOneOff()) {
				earliest = i
			}
		}
		if earliest < 0 {
			break
		}
		at := cursors[earliest].at
		sched := d.Schedule[earliest]
		loc := sched.Location()
		if loc == nil {
			loc = from.Location()
		}
		fire := ScheduleFire{Time: at.In(loc), ScheduleIndex: earliest}
		if bound, ok := sched.Parsed.(calendarSchedule); ok {
			day := bound.dateOf(at)
			fire.BusinessDay = bound.businessDay(day)
			fire.ExtraBusinessDay = bound.calendar.IsExtraBusinessDay(day)
		}
		// A one-off's time carries its own offset, in which an unzoned cron
		// would be evaluated; advance from the evaluation zone instead.
		after := at.In(from.Location())
		var due []int
		for i, cursor := range cursors {
			if cursor.at.IsZero() || cursor.at.After(at) {
				continue
			}
			fire.SkippedHolidays = appendHolidays(fire.SkippedHolidays, cursor.skipped)
			due = append(due, i)
			cursors[i] = nextFireCursor(d.Schedule[i], after)
		}
		fire.Coinciding = d.coincidences(due, profile)
		fires = append(fires, fire)
	}
	return fires
}

// coincidences returns the schedules of due, all due at one instant, that are
// active under profile and start no run, because an active schedule preferred
// to them starts it. A schedule without a profile is active under every one.
func (d *DAG) coincidences(due []int, profile string) []Coincidence {
	active := func(i int) bool {
		return d.Schedule[i].Profile == "" || d.Schedule[i].Profile == profile
	}
	starting := -1
	for _, i := range due {
		if active(i) && (starting < 0 || d.takesInstantBefore(i, starting)) {
			starting = i
		}
	}
	var result []Coincidence
	for _, j := range due {
		if j != starting && active(j) {
			result = append(result, Coincidence{Index: j, PrecedingIndex: starting})
		}
	}
	return result
}

// takesInstantBefore reports whether schedule a starts the run of an instant
// that schedule b is due at too: a one-off before a recurring schedule, then
// the earlier entry.
func (d *DAG) takesInstantBefore(a, b int) bool {
	if oneOff := d.Schedule[a].IsOneOff(); oneOff != d.Schedule[b].IsOneOff() {
		return oneOff
	}
	return a < b
}

// fireCursor is a schedule's next fire and the holidays skipped to reach it.
type fireCursor struct {
	at      time.Time
	skipped []Holiday
}

func nextFireCursor(sched Schedule, after time.Time) fireCursor {
	if bound, ok := sched.Parsed.(calendarSchedule); ok {
		at, skipped := bound.next(after)
		return fireCursor{at: at, skipped: skipped}
	}
	return fireCursor{at: sched.Next(after)}
}

// appendHolidays appends the holidays not yet listed, keeping one entry per
// date when several schedules or candidates skip the same day.
func appendHolidays(dst, holidays []Holiday) []Holiday {
	for _, holiday := range holidays {
		if !slices.ContainsFunc(dst, func(listed Holiday) bool { return listed.Date == holiday.Date }) {
			dst = append(dst, holiday)
		}
	}
	return dst
}

// HistRetention returns the retention of a DAG that declares days and runs.
// A DAG that declares neither keeps the default: a number of runs when it is
// a service DAG, which adds a run at each restart, and days otherwise.
func HistRetention(days, runs int, service bool) (int, int) {
	const (
		defaultHistRetentionDays           = 30
		defaultServiceDAGHistRetentionRuns = 100
	)
	if days != 0 || runs != 0 {
		return days, runs
	}
	if service {
		return 0, defaultServiceDAGHistRetentionRuns
	}
	return defaultHistRetentionDays, 0
}

// initializeDefaults sets the default values for the DAG.
func (d *DAG) initializeDefaults() {
	const (
		defaultSlotRetentionDays = 730
		defaultMaxCleanUpTime    = 5 * time.Second
		defaultMaxActiveRuns     = 1
	)

	if d.Type == "" {
		d.Type = TypeGraph
	}
	if d.LogOutput == "" {
		d.LogOutput = LogOutputSeparate
	}
	d.HistRetentionDays, d.HistRetentionRuns = HistRetention(d.HistRetentionDays, d.HistRetentionRuns, d.RestartPolicy.Enabled())
	if d.SlotRetentionDays == 0 {
		d.SlotRetentionDays = defaultSlotRetentionDays
	}
	if d.MaxCleanUpTime == 0 {
		d.MaxCleanUpTime = defaultMaxCleanUpTime
	}
	if d.MaxActiveRuns == 0 {
		d.MaxActiveRuns = defaultMaxActiveRuns
	}
	if d.MaxOutputSize == 0 {
		d.MaxOutputSize = DefaultMaxOutputSize
	}
}

// InitializeDefaults exposes initializeDefaults for packages that prepare DAGs before execution.
func InitializeDefaults(d *DAG) {
	d.initializeDefaults()
}

// ArtifactsEnabled reports whether the DAG has artifact storage enabled.
func (d *DAG) ArtifactsEnabled() bool {
	return d != nil && d.Artifacts != nil && d.Artifacts.Enabled
}

// ParamsMap returns the parameters as a map.
func (d *DAG) ParamsMap() map[string]string {
	params := make(map[string]string)
	for _, p := range d.Params {
		key, value, found := strings.Cut(p, "=")
		if found {
			params[key] = value
		}
	}
	return params
}

// DateNames returns the names the DAG's dates block declares, as a non-nil
// map, so that a reference to any other name is known to be undeclared.
func (d *DAG) DateNames() map[string]any {
	names := make(map[string]any)
	if d == nil {
		return names
	}
	for _, spec := range d.Dates {
		names[spec.Name] = ""
	}
	return names
}

// EnvAsWritten returns Env with the DAG's own root entries as the DAG writes
// them, for an evaluation in another environment than the one of the load.
func (d *DAG) EnvAsWritten() []string {
	return slices.Concat(d.Env[:d.RootEnvSpan.Start], d.RootEnvText, d.Env[d.RootEnvSpan.End:])
}

// ParamDeclarations returns named parameters that can be referenced through ${params.name}.
func (d *DAG) ParamDeclarations() map[string]any {
	if d == nil || len(d.ParamDefs) == 0 {
		return nil
	}
	params := make(map[string]any, len(d.ParamDefs))
	for _, def := range d.ParamDefs {
		name := strings.TrimSpace(def.Name)
		if !isNamedValueParam(name) {
			continue
		}
		params[name] = nil
	}
	if len(params) == 0 {
		return nil
	}
	return params
}

// ParamValues returns named runtime parameter values for ${params.name}.
func (d *DAG) ParamValues() map[string]any {
	if d == nil {
		return nil
	}
	paramsMap := d.ParamsMap()
	if len(paramsMap) == 0 {
		return nil
	}
	params := make(map[string]any, len(paramsMap))
	for name, value := range paramsMap {
		if !isNamedValueParam(name) {
			continue
		}
		params[name] = value
	}
	if len(params) == 0 {
		return nil
	}
	return params
}

func isNamedValueParam(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case i == 0 && ((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')):
			continue
		case i > 0 && ((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_'):
			continue
		default:
			return false
		}
	}
	return true
}

// ProcGroup returns the name of the process group for this DAG.
// The process group name is used to identify and manage related DAG executions.
//
// Returns:
//   - If Queue is set: returns the Queue value
//   - If Queue is empty: returns the DAG name as the default
//
// The process group name is used by the process store to:
//  1. Manage heartbeat files for active DAG runs
//  2. Enforce concurrency limits (max concurrent runs) across DAGs in the same group
//
// This allows the scheduler to control how many DAGs can run simultaneously
// within the same process group.
func (d *DAG) ProcGroup() string {
	if d.Queue != "" {
		return d.Queue
	}
	return d.Name
}

// QueuePerRun reports whether the queue still reads values, as the queue of a
// definition loaded without them does. Each run then resolves its own queue,
// and ProcGroup names none of them.
func (d *DAG) QueuePerRun() bool {
	return cmnvalue.HasAnyReference(d.Queue)
}

// ErrDAGDisabled refuses a new run of a DAG that sets disabled: true.
var ErrDAGDisabled = errors.New("the DAG is disabled")

// DisabledError returns an error wrapping ErrDAGDisabled when the DAG sets
// disabled: true, and nil otherwise.
func (d *DAG) DisabledError() error {
	if d == nil || !d.Disabled {
		return nil
	}
	return fmt.Errorf("%w: %s sets disabled: true", ErrDAGDisabled, d.Name)
}

// ErrDAGUnplaced refuses to record a run of a DAG whose queue or worker selector
// is not resolved.
var ErrDAGUnplaced = errors.New("the queue or worker_selector of the DAG is not resolved")

// SuspendFlagName returns the filename stem used by the file-based suspend
// flag system. This intentionally follows DAG file naming, not dag.Name.
func (d *DAG) SuspendFlagName() string {
	if d == nil {
		return ""
	}
	base := strings.TrimSuffix(filepath.Base(d.Location), filepath.Ext(d.Location))
	if base != "" && base != "." {
		return base
	}
	return d.Name
}

// FileName returns the filename of the DAG without the extension.
func (d *DAG) FileName() string {
	if d.Location == "" {
		return ""
	}
	return fileutil.TrimYAMLFileExtension(filepath.Base(d.Location))
}

// AuthConfig represents Docker registry authentication configuration.
// This is a simplified structure for user convenience that will be
// converted to Docker's registry.AuthConfig format when needed.
type AuthConfig struct {
	// Username for registry authentication
	Username string `json:"username,omitempty"`
	// Password for registry authentication
	Password string `json:"password,omitempty"`
	// Auth can be used instead of username/password for pre-encoded credentials
	// This should be base64(username:password)
	Auth string `json:"auth,omitempty"`
}

// RunConfig contains configuration for controlling user interactions during DAG runs.
type RunConfig struct {
	// DisableParamEdit when set to true, prevents users from editing parameters when starting a DAG.
	DisableParamEdit bool `json:"disableParamEdit,omitempty"`
	// DisableRunIdEdit when set to true, prevents users from specifying custom run IDs.
	DisableRunIdEdit bool `json:"disableRunIdEdit,omitempty"`
}

// SSHConfig contains the SSH configuration for the DAG.
type SSHConfig struct {
	// User is the SSH user.
	User string `json:"user,omitempty"`
	// Host is the SSH host.
	Host string `json:"host,omitempty"`
	// Port is the SSH port. Default is "22".
	Port string `json:"port,omitempty"`
	// SSHAuth holds the key, password, and passphrase.
	SSHAuth
	// StrictHostKey enables strict host key checking. Defaults to true.
	StrictHostKey bool `json:"strictHostKey,omitempty"`
	// KnownHostFile is the path to the known_hosts file. Defaults to ~/.ssh/known_hosts.
	KnownHostFile string `json:"knownHostFile,omitempty"`
	// Shell is the command line that starts the remote shell, sent to the
	// server as written.
	Shell string `json:"shell,omitempty"`
	// ShellArgs are arguments after Shell, each passed as one argument.
	ShellArgs []string `json:"shellArgs,omitempty"`
	// Timeout is the connection timeout duration (e.g., "30s", "1m"). Defaults to 30s.
	Timeout string `json:"timeout,omitempty"`
	// Bastion is the jump host / bastion server configuration for connecting to the target host.
	Bastion *BastionConfig `json:"bastion,omitempty"`
}

// BastionConfig contains the configuration for a bastion/jump host.
type BastionConfig struct {
	// Host is the bastion host address.
	Host string `json:"host,omitempty"`
	// Port is the bastion SSH port. Default is "22".
	Port string `json:"port,omitempty"`
	// User is the bastion SSH user.
	User string `json:"user,omitempty"`
	// SSHAuth holds the bastion's key, password, and passphrase.
	SSHAuth
}

// S3Config contains the default S3 configuration for the DAG.
// This allows steps to inherit S3 settings without specifying them individually.
type S3Config struct {
	// Region is the AWS region (e.g., us-east-1).
	Region string `json:"region,omitempty"`
	// Endpoint is a custom S3-compatible endpoint URL.
	// Use this for S3-compatible services like MinIO, LocalStack, etc.
	Endpoint string `json:"endpoint,omitempty"`
	// AccessKeyID is the AWS access key ID.
	AccessKeyID string `json:"accessKeyId,omitempty"`
	// SecretAccessKey is the AWS secret access key.
	SecretAccessKey string `json:"secretAccessKey,omitempty"`
	// SessionToken is the AWS session token (for temporary credentials).
	SessionToken string `json:"sessionToken,omitempty"`
	// Profile is the AWS credentials profile name.
	Profile string `json:"profile,omitempty"`
	// ForcePathStyle enables path-style addressing (required for S3-compatible services).
	ForcePathStyle bool `json:"forcePathStyle,omitempty"`
	// DisableSSL disables SSL for the connection (for local testing only).
	DisableSSL bool `json:"disableSSL,omitempty"`
	// Bucket is the default S3 bucket name.
	// Can be overridden at the step level.
	Bucket string `json:"bucket,omitempty"`
}

// RedisConfig contains the default Redis configuration for the DAG.
// Steps with type: redis inherit this configuration.
type RedisConfig struct {
	// URL is the Redis connection URL (redis://user:pass@host:port/db).
	URL string `json:"url,omitempty"`
	// Host is the Redis host (alternative to URL).
	Host string `json:"host,omitempty"`
	// Port is the Redis port (default: 6379).
	Port int `json:"port,omitempty"`
	// Password is the authentication password.
	Password string `json:"password,omitempty"`
	// Username is the ACL username (Redis 6+).
	Username string `json:"username,omitempty"`
	// DB is the database number (0-15).
	DB int `json:"db,omitempty"`
	// TLS enables TLS connection.
	TLS bool `json:"tls,omitempty"`
	// TLSSkipVerify skips TLS certificate verification.
	TLSSkipVerify bool `json:"tlsSkipVerify,omitempty"`
	// Mode is the connection mode (standalone, sentinel, cluster).
	Mode string `json:"mode,omitempty"`
	// SentinelMaster is the sentinel master name.
	SentinelMaster string `json:"sentinelMaster,omitempty"`
	// SentinelAddrs is the list of sentinel addresses.
	SentinelAddrs []string `json:"sentinelAddrs,omitempty"`
	// ClusterAddrs is the list of cluster node addresses.
	ClusterAddrs []string `json:"clusterAddrs,omitempty"`
	// MaxRetries is the maximum number of retries.
	MaxRetries int `json:"maxRetries,omitempty"`
}

// HarnessConfig contains the default harness executor configuration for the DAG.
// Steps with type: harness inherit Config as their primary attempt and Fallback
// as ordered alternative provider configs.
type HarnessConfig struct {
	// Config contains the primary provider selection and CLI flags.
	Config map[string]any `json:"-"`
	// Fallback contains ordered alternative provider configs tried on failure.
	Fallback []map[string]any `json:"-"`
}

// KubernetesConfig contains default Kubernetes executor configuration for the DAG.
// It stores the raw executor config map so step-level overrides can be merged
// using executor-specific semantics during DAG build.
type KubernetesConfig map[string]any

func cloneHarnessConfig(cfg *HarnessConfig) *HarnessConfig {
	if cfg == nil {
		return nil
	}
	return &HarnessConfig{
		Config:   cloneConfigMap(cfg.Config),
		Fallback: cloneConfigMaps(cfg.Fallback),
	}
}

func cloneKubernetesConfig(cfg KubernetesConfig) KubernetesConfig {
	return KubernetesConfig(cloneConfigMap(map[string]any(cfg)))
}

func cloneConfigMap(cfg map[string]any) map[string]any {
	if cfg == nil {
		return nil
	}

	cloned := make(map[string]any, len(cfg))
	for key, value := range cfg {
		cloned[key] = cloneConfigValue(value)
	}
	return cloned
}

func cloneConfigMaps(cfgs []map[string]any) []map[string]any {
	if cfgs == nil {
		return nil
	}

	cloned := make([]map[string]any, len(cfgs))
	for i := range cfgs {
		cloned[i] = cloneConfigMap(cfgs[i])
	}
	return cloned
}

func cloneConfigValue(value any) any {
	switch v := value.(type) {
	case KubernetesConfig:
		return cloneKubernetesConfig(v)
	case map[string]any:
		return cloneConfigMap(v)
	case []any:
		cloned := make([]any, len(v))
		for i := range v {
			cloned[i] = cloneConfigValue(v[i])
		}
		return cloned
	case []string:
		return append([]string(nil), v...)
	case []map[string]any:
		return cloneConfigMaps(v)
	default:
		return value
	}
}

// Schedule contains the cron expression and the parsed cron schedule.
type Schedule struct {
	// Kind identifies the schedule type.
	Kind ScheduleKind `json:"kind,omitempty"`
	// Expression is the cron expression.
	Expression string `json:"expression,omitempty"`
	// At is the canonical RFC 3339 timestamp for one-off schedules.
	At string `json:"at,omitempty"`
	// Profile is the runtime profile name that activates this schedule.
	Profile string `json:"profile,omitempty"`
	// Calendar names the calendar whose business days the schedule fires
	// on. It is empty, or CalendarNone, for a schedule without one.
	Calendar string `json:"calendar,omitempty"`
	// BusinessDays keeps only the fires on these business days of the
	// month, counted from the start when positive and from the end when
	// negative.
	BusinessDays []int `json:"business_days,omitempty"`
	// Params is a JSON object of literal runtime parameter overrides.
	Params json.RawMessage `json:"params,omitempty"`
	// Parsed is the parsed cron schedule. A calendar schedule has none until
	// its calendar is bound.
	Parsed cron.Schedule `json:"-"`
	// AtTime is the parsed one-off schedule time.
	AtTime time.Time `json:"-"`
	// Warnings contains non-fatal schedule warnings.
	Warnings []string `json:"warnings,omitempty"`
}

// MarshalJSON implements the json.Marshaler interface.
func (s Schedule) MarshalJSON() ([]byte, error) {
	normalized, err := s.normalized()
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Kind         ScheduleKind    `json:"kind,omitempty"`
		Expression   string          `json:"expression,omitempty"`
		At           string          `json:"at,omitempty"`
		Profile      string          `json:"profile,omitempty"`
		Calendar     string          `json:"calendar,omitempty"`
		BusinessDays []int           `json:"business_days,omitempty"`
		Warnings     []string        `json:"warnings,omitempty"`
		Params       json.RawMessage `json:"params,omitempty"`
	}{
		Kind:         normalized.Kind,
		Expression:   normalized.Expression,
		At:           normalized.At,
		Profile:      normalized.Profile,
		Calendar:     normalized.Calendar,
		BusinessDays: normalized.BusinessDays,
		Warnings:     normalized.Warnings,
		Params:       normalized.Params,
	})
}

// UnmarshalJSON implements the json.Unmarshaler interface.
// It also parses the cron expression to populate the Parsed field.
func (s *Schedule) UnmarshalJSON(data []byte) error {
	var raw map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return err
	}
	delete(raw, "warnings")

	if len(raw) == 0 {
		*s = Schedule{}
		return nil
	}

	schedule, err := parseScheduleMap(raw, ScheduleParseOptions{AllowAt: true, AllowCalendar: true, AllowParams: true})
	if err != nil {
		return err
	}
	*s = schedule
	return nil
}

// HandlerOn contains the steps to be executed on different events in the DAG.
type HandlerOn struct {
	Init    *Step `json:"init,omitempty"`
	Failure *Step `json:"failure,omitempty"`
	Success *Step `json:"success,omitempty"`
	Abort   *Step `json:"abort,omitempty"`
	Exit    *Step `json:"exit,omitempty"`
	Wait    *Step `json:"wait,omitempty"`
}

// MailOn contains the conditions to send mail.
type MailOn struct {
	Failure bool `json:"failure,omitempty"`
	Success bool `json:"success,omitempty"`
	Wait    bool `json:"wait,omitempty"`
}

// SMTPConfig contains the SMTP configuration.
type SMTPConfig struct {
	Host     string              `json:"host,omitempty"`
	Port     string              `json:"port,omitempty"`
	Username string              `json:"username,omitempty"`
	Password string              `json:"password,omitempty"`
	OAuth    *oauthconfig.Config `json:"oauth,omitempty"`
	// Connection names the connection whose token signs in in place of
	// Password or OAuth.
	Connection string `json:"connection,omitempty"`
}

// MailConfig contains the mail configuration.
type MailConfig struct {
	From       string   `json:"from,omitempty"`
	To         []string `json:"to,omitempty"`
	Prefix     string   `json:"prefix,omitempty"`
	AttachLogs bool     `json:"attachLogs,omitempty"`
}

// OTelConfig contains the OpenTelemetry configuration.
type OTelConfig struct {
	Enabled  bool              `json:"enabled,omitempty"`
	Endpoint string            `json:"endpoint,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Insecure bool              `json:"insecure,omitempty"`
	Timeout  time.Duration     `json:"timeout,omitempty"`
	Resource map[string]any    `json:"resource,omitempty"`
}

// HandlerType is the type of the handler.
type HandlerType string

const (
	HandlerOnInit    HandlerType = "onInit"
	HandlerOnSuccess HandlerType = "onSuccess"
	HandlerOnFailure HandlerType = "onFailure"
	HandlerOnAbort   HandlerType = "onAbort"
	HandlerOnExit    HandlerType = "onExit"
	HandlerOnWait    HandlerType = "onWait"
)

func (h HandlerType) String() string {
	return string(h)
}
