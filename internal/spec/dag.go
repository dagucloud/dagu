// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/mailer/oauthconfig"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	secretref "github.com/dagucloud/dagu/v3/internal/secret/ref"
	"github.com/dagucloud/dagu/v3/internal/spec/types"
	"github.com/go-viper/mapstructure/v2"
)

const (
	dagRunArtifactsDirEnvKey      = "DAG_RUN_ARTIFACTS_DIR"
	dagRunArtifactsDirContextPath = "context.paths.artifacts_dir"
)

var dagRunArtifactsDirReferencePattern = regexp.MustCompile(
	`(?:\$\{` + regexp.QuoteMeta(dagRunArtifactsDirEnvKey) + `\}` +
		`|\$\{env\.` + regexp.QuoteMeta(dagRunArtifactsDirEnvKey) + `\}` +
		`|\$\{` + regexp.QuoteMeta(dagRunArtifactsDirContextPath) + `\}` +
		`|\$` + regexp.QuoteMeta(dagRunArtifactsDirEnvKey) + `(?:\b|[^A-Za-z0-9_])` +
		`|\$env:` + regexp.QuoteMeta(dagRunArtifactsDirEnvKey) + `(?:\b|[^A-Za-z0-9_])` +
		`|%` + regexp.QuoteMeta(dagRunArtifactsDirEnvKey) + `%` +
		`|env\(["']` + regexp.QuoteMeta(dagRunArtifactsDirEnvKey) + `["']\))`,
)

// dag is the intermediate representation of a DAG specification.
// It mirrors the YAML structure and gets validated/transformed into ir.DAG.
type dag struct {
	// Name is the name of the DAG.
	Name string `yaml:"name,omitempty"`
	// Group is the group of the DAG for grouping DAGs on the UI.
	Group string `yaml:"group,omitempty"`
	// Description is the description of the DAG.
	Description string `yaml:"description,omitempty"`
	// Type is the execution type for steps (graph, chain, or agent).
	// Default is "graph" which uses dependency-based parallel execution.
	// "chain" executes steps in the order they are defined.
	// "agent" lets an LLM decide which step runs next.
	Type string `yaml:"type,omitempty"`
	// Tasks are the goals an agent DAG must satisfy before it concludes.
	Tasks []agentTask `yaml:"tasks,omitempty"`
	// Shell is the default shell to use for all steps in this DAG.
	// If not specified, the system default shell is used.
	// Can be overridden at the step level.
	// Can be a string (e.g., "bash -e") or an array (e.g., ["bash", "-e"]).
	Shell types.ShellValue `yaml:"shell,omitempty"`
	// ShellArgs is the list of additional arguments passed to the root shell.
	ShellArgs []string `yaml:"shell_args,omitempty"`
	// WorkingDir is working directory for DAG execution
	WorkingDir string `yaml:"working_dir,omitempty"`
	// Dotenv is the path to the dotenv file (string or []string).
	Dotenv types.StringOrArray `yaml:"dotenv,omitempty"`
	// Schedule is the cron schedule to run the DAG.
	Schedule types.ScheduleValue `yaml:"schedule,omitempty"`
	// Calendar is the calendar of start schedules that name none.
	Calendar string `yaml:"calendar,omitempty"`
	// Dates derives dates from the run's schedule slot. The loader passes
	// the mapping as single-entry mappings in document order.
	Dates any `yaml:"dates,omitempty"`
	// SkipIfSuccessful is the flag to skip the DAG on schedule when it is
	// executed manually before the schedule.
	SkipIfSuccessful *bool `yaml:"skip_if_successful,omitempty"`
	// Disabled set to true makes the DAG refuse every new run.
	Disabled *bool `yaml:"disabled,omitempty"`
	// CatchupWindow is the lookback horizon for missed intervals (e.g. "6h", "2d12h").
	// An explicit empty string disables inherited catch-up.
	CatchupWindow *string `yaml:"catchup_window,omitempty"`
	// OverlapPolicy controls catch-up overlap: "skip", "all", or "latest".
	OverlapPolicy *string `yaml:"overlap_policy,omitempty"`
	// LogDir is the directory where the logs are stored.
	LogDir string `yaml:"log_dir,omitempty"`
	// Artifacts config controls optional DAG run artifact storage.
	Artifacts *artifactsConfig `yaml:"artifacts,omitempty"`
	// LogOutput specifies how stdout and stderr are handled in log files.
	// Can be "separate" (default) for separate .out and .err files,
	// or "merged" for a single combined .log file.
	LogOutput types.LogOutputValue `yaml:"log_output,omitempty"`
	// Consts contains immutable values resolved while loading the DAG.
	Consts any `yaml:"consts,omitempty"`
	// Env is the environment variables setting.
	Env types.EnvValue `yaml:"env,omitempty"`
	// HandlerOn is the handler configuration.
	HandlerOn handlerOn `yaml:"handler_on,omitempty"`
	// handlerOnRaw preserves raw handler maps so explicit zero-value call-site
	// overrides remain distinguishable from omission during build.
	handlerOnRaw map[string]map[string]any
	// handlerOnAnyCase is the raw handler_on, whatever the letter case of its
	// key and of the names in it.
	handlerOnAnyCase map[string]any
	// defaultsRaw preserves the authored defaults map so explicit zero/empty
	// DAG-local overrides can replace inherited base defaults during merge.
	defaultsRaw map[string]any
	// StepTypes defines deprecated legacy step_types entries that expand to builtin-backed steps.
	StepTypes map[string]customStepTypeSpec `yaml:"step_types,omitempty"`
	// Actions defines reusable v2 actions that expand to builtin actions or run steps.
	Actions map[string]customStepTypeSpec `yaml:"actions,omitempty"`
	// Steps is the list of steps to run.
	Steps any `yaml:"steps,omitempty"` // []step or map[string]step
	// SMTP is the SMTP configuration.
	SMTP smtpConfig `yaml:"smtp,omitempty"`
	// MailAccounts maps email addresses to the accounts mail actions use.
	MailAccounts map[string]any `yaml:"mail_accounts,omitempty"`
	// MailOn is the mail configuration.
	MailOn *mailOn `yaml:"mail_on,omitempty"`
	// ErrorMail is the mail configuration for error.
	ErrorMail mailConfig `yaml:"error_mail,omitempty"`
	// InfoMail is the mail configuration for information.
	InfoMail mailConfig `yaml:"info_mail,omitempty"`
	// WaitMail is the mail configuration for wait status.
	WaitMail mailConfig `yaml:"wait_mail,omitempty"`
	// TimeoutSec is the timeout in seconds to finish the DAG.
	TimeoutSec int `yaml:"timeout_sec,omitempty"`
	// DelaySec is the wait in seconds after the start of each step before the
	// next one starts.
	DelaySec int `yaml:"delay_sec,omitempty"`
	// RestartWaitSec is the wait in seconds to when the DAG is restarted.
	RestartWaitSec int `yaml:"restart_wait_sec,omitempty"`
	// RestartPolicy is no|always|unless-stopped: whether the scheduler keeps a run of the DAG alive.
	RestartPolicy *string `yaml:"restart_policy,omitempty"`
	// HistRetentionDays is the retention days of the dag-runs history.
	HistRetentionDays *int `yaml:"hist_retention_days,omitempty"`
	// HistRetentionRuns is the number of dag-runs to retain in history.
	HistRetentionRuns *int `yaml:"hist_retention_runs,omitempty"`
	// SlotRetentionDays is how many days the record of each schedule slot is kept.
	SlotRetentionDays *int `yaml:"slot_retention_days,omitempty"`
	// Preconditions is the condition to run the DAG.
	Preconditions any `yaml:"preconditions,omitempty"`
	// MaxActiveRuns is the maximum number of concurrent dag-runs.
	MaxActiveRuns *int `yaml:"max_active_runs,omitempty"`
	// MaxActiveSteps is the maximum number of concurrent steps.
	MaxActiveSteps int `yaml:"max_active_steps,omitempty"`
	// Params is the default parameters for the steps.
	Params any `yaml:"params,omitempty"`
	// MaxCleanUpTimeSec is the maximum time in seconds to clean up the DAG.
	// It is a wait time to kill the processes when it is requested to stop.
	// If the time is exceeded, the process is killed.
	MaxCleanUpTimeSec *int `yaml:"max_clean_up_time_sec,omitempty"`
	// Labels is the labels for the DAG.
	Labels types.LabelsValue `yaml:"labels,omitempty"`
	// DeprecatedTags is the deprecated tags field for backward compatibility.
	DeprecatedTags types.LabelsValue `yaml:"tags,omitempty"`
	// Queue is the name of the queue to assign this DAG to.
	Queue *string `yaml:"queue,omitempty"`
	// RetryPolicy is the DAG-level retry policy.
	RetryPolicy *dagRetryPolicy `yaml:"retry_policy,omitempty"`
	// MaxOutputSize is the maximum size of the output for each step.
	MaxOutputSize int `yaml:"max_output_size,omitempty"`
	// Outputs maps result names to step output references (Spec 106).
	Outputs any `yaml:"outputs,omitempty"`
	// OTel is the OpenTelemetry configuration.
	OTel any `yaml:"otel,omitempty"`
	// WorkerSelector specifies required worker labels for execution.
	// Can be a map of label key-value pairs or the string "local" to force local execution.
	WorkerSelector any `yaml:"worker_selector,omitempty"`
	// Node set to "required" makes the DAG run only bound to one inventory
	// node (RFC 013).
	Node string `yaml:"node,omitempty"`
	// Container is the container definition for the DAG.
	// Can be a string (existing container name to exec into) or an object (container configuration).
	Container any `yaml:"container,omitempty"`
	// RunConfig contains configuration for controlling user interactions during DAG runs.
	RunConfig *runConfig `yaml:"run_config,omitempty"`
	// Resources contains CPU and memory limits requested for the DAG run.
	Resources *resourcesConfig `yaml:"resources,omitempty"`
	// Webhook contains DAG-level webhook trigger behavior configuration.
	Webhook *webhookConfig `yaml:"webhook,omitempty"`
	// Watch names the folder whose arriving files each start a run.
	Watch *watchConfig `yaml:"watch,omitempty"`
	// RegistryAuths maps registry hostnames to authentication configs.
	// Can be either a JSON string or a map of registry to auth config.
	RegistryAuths any `yaml:"registry_auths,omitempty"`
	// SSH is the default SSH configuration for the DAG.
	SSH *ssh `yaml:"ssh,omitempty"`
	// S3 is the default S3 configuration for the DAG.
	// Steps can inherit these settings without specifying them individually.
	S3 *s3Config `yaml:"s3,omitempty"`
	// LLM is the default LLM configuration for all chat steps in this DAG.
	// Steps can override this configuration by specifying their own llm field.
	LLM *llmConfig `yaml:"llm,omitempty"`
	// Redis is the default Redis configuration for all redis steps in this DAG.
	// Steps can override this configuration by specifying their own with fields.
	Redis *redisConfig `yaml:"redis,omitempty"`
	// Harnesses contains reusable custom harness definitions available to harness steps.
	Harnesses map[string]any `yaml:"harnesses,omitempty"`
	// Harness is the default harness configuration for all harness steps in this DAG.
	// Steps can override primary config keys and replace fallback entirely.
	Harness map[string]any `yaml:"harness,omitempty"`
	// Kubernetes is the default Kubernetes configuration for explicit k8s steps in this DAG.
	// Steps can override this configuration by specifying their own with fields.
	Kubernetes map[string]any `yaml:"kubernetes,omitempty"`
	// Secrets contains references to external secrets.
	Secrets []secretRef `yaml:"secrets,omitempty"`
	// Identity names the workload identities that the steps of the DAG get
	// (Spec 116).
	Identity any `yaml:"identity,omitempty"`
	// Sandbox is the sandbox of the steps that can run in one (Spec 117).
	Sandbox any `yaml:"sandbox,omitempty"`
	// sandboxSet reports that the DAG has the key sandbox, null included.
	sandboxSet bool
	// identitySet reports that the DAG has the key identity, null included.
	identitySet bool
	// Tools contains DAG-level CLI tool dependencies.
	Tools *toolsConfig `yaml:"tools,omitempty"`
	// Defaults defines default values for step configuration fields.
	// Steps inherit these defaults and can override them individually.
	Defaults any `yaml:"defaults,omitempty"`
}

// dagRetryPolicy defines the retry policy for a DAG run.
type dagRetryPolicy struct {
	Limit          any `yaml:"limit,omitempty"`
	IntervalSec    any `yaml:"interval_sec,omitempty"`
	Backoff        any `yaml:"backoff,omitempty"`
	MaxIntervalSec any `yaml:"max_interval_sec,omitempty"`
}

type artifactsConfig struct {
	Enabled *bool  `yaml:"enabled,omitempty"`
	Dir     string `yaml:"dir,omitempty"`
}

// handlerOn defines the steps to be executed on different events.
type handlerOn struct {
	Init    *step `yaml:"init,omitempty"`    // Step to execute before steps (after preconditions pass)
	Failure *step `yaml:"failure,omitempty"` // Step to execute on failure
	Success *step `yaml:"success,omitempty"` // Step to execute on success
	Abort   *step `yaml:"abort,omitempty"`   // Step to execute on abort
	Exit    *step `yaml:"exit,omitempty"`    // Step to execute on exit
	Wait    *step `yaml:"wait,omitempty"`    // Step to execute when DAG enters wait status (approval)
}

func (d *dag) rawHandler(name ir.HandlerType) map[string]any {
	if d == nil || d.handlerOnRaw == nil {
		return nil
	}

	key := handlerFieldName(name)
	if key == "" {
		return nil
	}
	return d.handlerOnRaw[key]
}

func handlerFieldName(name ir.HandlerType) string {
	switch name {
	case ir.HandlerOnInit:
		return "init"
	case ir.HandlerOnSuccess:
		return "success"
	case ir.HandlerOnFailure:
		return "failure"
	case ir.HandlerOnAbort:
		return "abort"
	case ir.HandlerOnExit:
		return "exit"
	case ir.HandlerOnWait:
		return "wait"
	default:
		return ""
	}
}

// smtpConfig defines the SMTP configuration.
type smtpConfig struct {
	Host     string              `yaml:"host,omitempty"`     // SMTP host
	Port     types.PortValue     `yaml:"port,omitempty"`     // SMTP port (can be string or number)
	Username string              `yaml:"username,omitempty"` // SMTP username
	Password string              `yaml:"password,omitempty"` // SMTP password
	OAuth    *oauthconfig.Config `yaml:"oauth,omitempty"`    // SMTP OAuth credentials
	// Connection names the connection whose token signs in.
	Connection string `yaml:"connection,omitempty"`
}

// IsZero returns true if all fields are empty/default.
func (s smtpConfig) IsZero() bool {
	return s == smtpConfig{}
}

// mailConfig defines the mail configuration.
type mailConfig struct {
	From       string              `yaml:"from,omitempty"`        // Sender email address
	To         types.StringOrArray `yaml:"to,omitempty"`          // Recipient email address(es) - can be string or []string
	Prefix     string              `yaml:"prefix,omitempty"`      // Prefix for the email subject
	AttachLogs bool                `yaml:"attach_logs,omitempty"` // Flag to attach logs to the email
}

// IsZero returns true if all fields are empty/default.
func (m mailConfig) IsZero() bool {
	return reflect.DeepEqual(m, mailConfig{})
}

// mailOn defines the conditions to send mail.
type mailOn struct {
	Failure bool `yaml:"failure,omitempty"` // Send mail on failure
	Success bool `yaml:"success,omitempty"` // Send mail on success
	Wait    bool `yaml:"wait,omitempty"`    // Send mail on wait status
}

// container defines the container configuration for the DAG.
type container struct {
	// Exec specifies an existing container to exec into.
	// Mutually exclusive with Image.
	Exec string `yaml:"exec,omitempty"`
	// Name is the container name to use. If empty, Docker generates a random name.
	Name string `yaml:"name,omitempty"`
	// Image is the container image to use.
	Image string `yaml:"image,omitempty"`
	// PullPolicy is the policy to pull the image (e.g., "Always", "IfNotPresent").
	PullPolicy any `yaml:"pull_policy,omitempty"`
	// Env specifies environment variables for the container.
	Env any `yaml:"env,omitempty"` // Can be a map or struct
	// EnvFile lists dotenv-syntax files whose variables are injected into the
	// container environment. Accepts a string or []string.
	EnvFile types.StringOrArray `yaml:"env_file,omitempty"`
	// Volumes specifies the volumes to mount in the container.
	Volumes []string `yaml:"volumes,omitempty"` // Map of volume names to volume definitions
	// User is the user to run the container as.
	User string `yaml:"user,omitempty"` // User to run the container as
	// WorkingDir is the working directory inside the container.
	WorkingDir string `yaml:"working_dir,omitempty"` // Working directory inside the container
	// Platform specifies the platform for the container (e.g., "linux/amd64").
	Platform string `yaml:"platform,omitempty"` // Platform for the container
	// Ports specifies the ports to expose from the container.
	Ports []string `yaml:"ports,omitempty"` // List of ports to expose
	// Network is the network configuration for the container.
	Network string `yaml:"network,omitempty"` // Network configuration for the container
	// KeepContainer is the flag to keep the container after the DAG run.
	KeepContainer bool `yaml:"keep_container,omitempty"` // Keep the container after the DAG run
	// Startup determines how the DAG-level container starts up.
	Startup string `yaml:"startup,omitempty"`
	// Command used when Startup == "command".
	Command []string `yaml:"command,omitempty"`
	// WaitFor readiness condition: running|healthy
	WaitFor string `yaml:"wait_for,omitempty"`
	// LogPattern regex to wait for in container logs.
	LogPattern string `yaml:"log_pattern,omitempty"`
	// RestartPolicy: no|always|unless-stopped
	RestartPolicy string `yaml:"restart_policy,omitempty"`
	// Healthcheck defines a custom healthcheck for the container.
	Healthcheck *healthcheck `yaml:"healthcheck,omitempty"`
	// Shell specifies the shell wrapper for executing step commands.
	Shell []string `yaml:"shell,omitempty"`
}

// healthcheck is the spec representation for custom health checks.
// Durations are specified as strings (e.g., "5s", "1m") for YAML convenience.
type healthcheck struct {
	// Test is the command to run. Must start with NONE, CMD, or CMD-SHELL.
	Test []string `yaml:"test,omitempty"`
	// Interval is the time between checks (e.g., "5s").
	Interval string `yaml:"interval,omitempty"`
	// Timeout is how long to wait for the check to complete (e.g., "3s").
	Timeout string `yaml:"timeout,omitempty"`
	// StartPeriod is the grace period for container initialization (e.g., "10s").
	StartPeriod string `yaml:"start_period,omitempty"`
	// Retries is the number of consecutive failures needed to mark unhealthy.
	Retries int `yaml:"retries,omitempty"`
}

// runConfig defines configuration for controlling user interactions during DAG runs.
type runConfig struct {
	DisableParamEdit bool `yaml:"disable_param_edit,omitempty"`  // Disable parameter editing when starting DAG
	DisableRunIdEdit bool `yaml:"disable_run_id_edit,omitempty"` // Disable custom run ID specification
}

type resourcesConfig struct {
	Limits *resourceLimits `yaml:"limits,omitempty"`
}

type resourceLimits struct {
	CPU    string `yaml:"cpu,omitempty"`
	Memory string `yaml:"memory,omitempty"`
}

type webhookConfig struct {
	ForwardHeaders []string `yaml:"forward_headers,omitempty"`
}

// watchConfig names a folder whose arriving files each start a run.
type watchConfig struct {
	// Path is the folder watched.
	Path string `yaml:"path,omitempty"`
	// Pattern is the glob a file's name must match, such as *.pdf.
	Pattern string `yaml:"pattern,omitempty"`
	// Interval is how often the folder is read, such as 30s; 10s by default.
	Interval string `yaml:"interval,omitempty"`
}

// ssh defines the SSH configuration for the DAG.
type ssh struct {
	// User is the SSH user.
	User string `yaml:"user,omitempty"`
	// Host is the SSH host.
	Host string `yaml:"host,omitempty"`
	// Port is the SSH port (can be string or number).
	Port types.PortValue `yaml:"port,omitempty"`
	// Key is a key path, {file: <path>}, or {secret: <ref>}: a private key, or
	// the public key of a key that ssh-agent holds.
	Key any `yaml:"key,omitempty"`
	// Password is a string or {secret: <ref>}.
	Password any `yaml:"password,omitempty"`
	// Passphrase unlocks an encrypted key: a string or {secret: <ref>}.
	Passphrase any `yaml:"passphrase,omitempty"`
	// StrictHostKey enables strict host key checking. Defaults to true if not specified.
	StrictHostKey *bool `yaml:"strict_host_key,omitempty"`
	// KnownHostFile is the path to the known_hosts file. Defaults to ~/.ssh/known_hosts.
	KnownHostFile string `yaml:"known_host_file,omitempty"`
	// Shell is the shell to use for remote command execution.
	// Supports string or array syntax (e.g., "bash -e" or ["bash", "-e"]).
	// If not specified, commands are executed directly without shell wrapping.
	Shell types.ShellValue `yaml:"shell,omitempty"`
	// Timeout is the connection timeout duration (e.g., "30s", "1m"). Defaults to 30s.
	Timeout string `yaml:"timeout,omitempty"`
	// Bastion is the jump host / bastion server configuration.
	Bastion *bastion `yaml:"bastion,omitempty"`
}

// bastion defines the bastion/jump host configuration.
type bastion struct {
	// Host is the bastion host address.
	Host string `yaml:"host,omitempty"`
	// Port is the bastion SSH port (can be string or number).
	Port types.PortValue `yaml:"port,omitempty"`
	// User is the bastion SSH user.
	User string `yaml:"user,omitempty"`
	// Key is a key path, {file: <path>}, or {secret: <ref>}: a private key, or
	// the public key of a key that ssh-agent holds.
	Key any `yaml:"key,omitempty"`
	// Password is a string or {secret: <ref>}.
	Password any `yaml:"password,omitempty"`
	// Passphrase unlocks an encrypted key: a string or {secret: <ref>}.
	Passphrase any `yaml:"passphrase,omitempty"`
}

// s3Config defines the default S3 configuration for the DAG.
// This allows steps to inherit S3 settings without specifying them individually.
type s3Config struct {
	// Region is the AWS region (e.g., us-east-1).
	Region string `yaml:"region,omitempty"`
	// Endpoint is a custom S3-compatible endpoint URL.
	// Use this for S3-compatible services like MinIO, LocalStack, etc.
	Endpoint string `yaml:"endpoint,omitempty"`
	// AccessKeyID is the AWS access key ID.
	AccessKeyID string `yaml:"access_key_id,omitempty"`
	// SecretAccessKey is the AWS secret access key.
	SecretAccessKey string `yaml:"secret_access_key,omitempty"`
	// SessionToken is the AWS session token (for temporary credentials).
	SessionToken string `yaml:"session_token,omitempty"`
	// Profile is the AWS credentials profile name.
	Profile string `yaml:"profile,omitempty"`
	// ForcePathStyle enables path-style addressing (required for S3-compatible services).
	ForcePathStyle bool `yaml:"force_path_style,omitempty"`
	// DisableSSL disables SSL for the connection (for local testing only).
	DisableSSL bool `yaml:"disable_ssl,omitempty"`
	// Bucket is the default S3 bucket name.
	// Can be overridden at the step level.
	Bucket string `yaml:"bucket,omitempty"`
}

// redisConfig defines the default Redis configuration for all redis steps in the DAG.
// Steps can override these settings by specifying their own with fields.
type redisConfig struct {
	// URL is the Redis connection URL (redis://user:pass@host:port/db).
	URL string `yaml:"url,omitempty"`
	// Host is the Redis host (alternative to URL).
	Host string `yaml:"host,omitempty"`
	// Port is the Redis port (default: 6379).
	Port int `yaml:"port,omitempty"`
	// Password is the authentication password.
	Password string `yaml:"password,omitempty"`
	// Username is the ACL username (Redis 6+).
	Username string `yaml:"username,omitempty"`
	// DB is the database number (0-15).
	DB int `yaml:"db,omitempty"`
	// TLS enables TLS connection.
	TLS bool `yaml:"tls,omitempty"`
	// TLSSkipVerify skips TLS certificate verification.
	TLSSkipVerify bool `yaml:"tls_skip_verify,omitempty"`
	// Mode is the connection mode (standalone, sentinel, cluster).
	Mode string `yaml:"mode,omitempty"`
	// SentinelMaster is the sentinel master name.
	SentinelMaster string `yaml:"sentinel_master,omitempty"`
	// SentinelAddrs is the list of sentinel addresses.
	SentinelAddrs []string `yaml:"sentinel_addrs,omitempty"`
	// ClusterAddrs is the list of cluster node addresses.
	ClusterAddrs []string `yaml:"cluster_addrs,omitempty"`
	// MaxRetries is the maximum number of retries.
	MaxRetries int `yaml:"max_retries,omitempty"`
}

// secretRef defines a reference to an external secret.
type secretRef struct {
	// Name is the environment variable name (required).
	Name string `yaml:"name"`
	// Ref is the workspace-local registry reference for a team-managed secret.
	Ref string `yaml:"ref,omitempty"`
	// Provider specifies the secret backend for a direct provider reference.
	Provider string `yaml:"provider"`
	// Key is the provider-specific identifier for a direct provider reference.
	Key string `yaml:"key"`
	// Options contains provider-specific configuration (optional).
	Options map[string]string `yaml:"options,omitempty"`
}

type toolsConfig struct {
	Provider string        `yaml:"provider,omitempty"`
	Registry *toolRegistry `yaml:"registry,omitempty"`
	Packages []toolPackage `yaml:"packages,omitempty"`
}

type toolRegistry struct {
	Name      string `yaml:"name,omitempty"`
	Type      string `yaml:"type,omitempty"`
	RepoOwner string `yaml:"repo_owner,omitempty"`
	RepoName  string `yaml:"repo_name,omitempty"`
	Ref       string `yaml:"ref,omitempty"`
	Path      string `yaml:"path,omitempty"`
}

type toolPackage struct {
	Name     string   `yaml:"name,omitempty"`
	Package  string   `yaml:"package,omitempty"`
	Version  string   `yaml:"version,omitempty"`
	Commands []string `yaml:"commands,omitempty"`
	Registry string   `yaml:"registry,omitempty"`
	Digest   string   `yaml:"digest,omitempty"`
}

// transform builds one part of a DAG and applies it to the result. name
// identifies the spec field in build errors.
type transform struct {
	name  string
	apply func(ctx buildContext, in *dag, out *ir.DAG) error
}

// dagField describes a spec field whose built value is assigned to a single
// field of the result.
func dagField[T any](
	name string,
	build func(buildContext, *dag) (T, error),
	assign func(*ir.DAG, T),
) transform {
	return transform{
		name: name,
		apply: func(ctx buildContext, in *dag, out *ir.DAG) error {
			v, err := build(ctx, in)
			if err != nil {
				return err
			}
			assign(out, v)
			return nil
		},
	}
}

type transformStage []transform

// Metadata stages are always run (for listing, scheduling, etc.).
var metadataIdentityStage = transformStage{
	dagField("name", buildName, func(out *ir.DAG, v string) { out.Name = v }),
	dagField("group", buildGroup, func(out *ir.DAG, v string) { out.Group = v }),
	dagField("description", buildDescription, func(out *ir.DAG, v string) { out.Description = v }),
	dagField("type", buildType, func(out *ir.DAG, v string) { out.Type = v }),
	dagField("labels", buildLabels, func(out *ir.DAG, v ir.Labels) { out.Labels = v }),
}

var metadataConstsStage = transformStage{
	dagField("consts", buildConsts, func(out *ir.DAG, v map[string]any) { out.Consts = v }),
}

// Params must run before env so that env: values can reference ${param_name}.
var metadataParamsEnvStage = transformStage{
	dagField("params", buildParams, func(out *ir.DAG, v []string) { out.Params = v }),
	dagField("default_params", buildDefaultParams, func(out *ir.DAG, v string) { out.DefaultParams = v }),
	dagField("param_defs", buildParamDefs, func(out *ir.DAG, v []ir.ParamDef) { out.ParamDefs = v }),
	dagField("param_schema", buildParamSchema, func(out *ir.DAG, v json.RawMessage) { out.ParamSchema = v }),
	dagField("params_json", buildParamsJSON, func(out *ir.DAG, v string) { out.ParamsJSON = v }),
	dagField("deferred_params", buildDeferredParams, func(out *ir.DAG, v []string) { out.DeferredParams = v }),
	dagField("evaluated_params", buildEvaluatedParams, func(out *ir.DAG, v []string) { out.EvaluatedParams = v }),
	dagField("accepted_params", buildAcceptedParams, func(out *ir.DAG, v []string) { out.AcceptedParams = v }),
	dagField("env", buildEnvs, func(out *ir.DAG, v []string) { out.Env = v }),
}

var metadataScheduleStage = transformStage{
	dagField("schedule", buildSchedule, func(out *ir.DAG, v []ir.Schedule) { out.Schedule = v }),
	dagField("calendar", buildCalendar, func(out *ir.DAG, v string) { out.Calendar = v }),
	dagField("dates", buildDates, func(out *ir.DAG, v []ir.DateSpec) { out.Dates = v }),
	dagField("watch", buildWatchConfig, func(out *ir.DAG, v *ir.WatchConfig) { out.Watch = v }),
	dagField("stop_schedule", buildStopSchedule, func(out *ir.DAG, v []ir.Schedule) { out.StopSchedule = v }),
	dagField("restart_schedule", buildRestartSchedule, func(out *ir.DAG, v []ir.Schedule) { out.RestartSchedule = v }),
}

var metadataExecutionPlacementStage = transformStage{
	{"worker_selector", applyWorkerSelector},
	dagField("timeout", buildTimeout, func(out *ir.DAG, v time.Duration) { out.Timeout = v }),
	dagField("delay", buildDelay, func(out *ir.DAG, v time.Duration) { out.Delay = v }),
	dagField("restart_wait", buildRestartWait, func(out *ir.DAG, v time.Duration) { out.RestartWait = v }),
	dagField("restart_policy", buildRestartPolicy, func(out *ir.DAG, v ir.RestartPolicy) { out.RestartPolicy = v }),
	dagField("max_active_runs", buildMaxActiveRuns, func(out *ir.DAG, v int) { out.MaxActiveRuns = v }),
	dagField("max_active_steps", buildMaxActiveSteps, func(out *ir.DAG, v int) { out.MaxActiveSteps = v }),
	dagField("queue", buildQueue, func(out *ir.DAG, v string) { out.Queue = v }),
	dagField("retry_policy", buildDAGRetryPolicy, func(out *ir.DAG, v *ir.DAGRetryPolicy) { out.RetryPolicy = v }),
	dagField("max_output_size", buildMaxOutputSize, func(out *ir.DAG, v int) { out.MaxOutputSize = v }),
	dagField("skip_if_successful", buildSkipIfSuccessful, func(out *ir.DAG, v bool) { out.SkipIfSuccessful = v }),
	dagField("disabled", buildDisabled, func(out *ir.DAG, v bool) { out.Disabled = v }),
	dagField("catchup_window", buildCatchupWindow, func(out *ir.DAG, v time.Duration) { out.CatchupWindow = v }),
	dagField("overlap_policy", buildOverlapPolicy, func(out *ir.DAG, v ir.OverlapPolicy) { out.OverlapPolicy = v }),
}

// metadataRetentionStage carries how long a DAG keeps its runs, which the
// scheduler reads to remove the runs past retention.
var metadataRetentionStage = transformStage{
	dagField("hist_retention_days", buildHistRetentionDays, func(out *ir.DAG, v int) { out.HistRetentionDays = v }),
	dagField("hist_retention_runs", buildHistRetentionRuns, func(out *ir.DAG, v int) { out.HistRetentionRuns = v }),
}

var metadataTransformStages = []transformStage{
	metadataIdentityStage,
	metadataConstsStage,
	metadataParamsEnvStage,
	metadataScheduleStage,
	metadataExecutionPlacementStage,
	metadataRetentionStage,
}

// Full stages are only run when building the full DAG (not metadata-only).
var fullRunOutputStage = transformStage{
	dagField("log_dir", buildLogDir, func(out *ir.DAG, v string) { out.LogDir = v }),
	dagField("artifacts", buildArtifacts, func(out *ir.DAG, v *ir.ArtifactsConfig) { out.Artifacts = v }),
	dagField("outputs", buildDAGOutputs, func(out *ir.DAG, v map[string]ir.DAGOutput) { out.Outputs = v }),
	dagField("log_output", buildLogOutput, func(out *ir.DAG, v ir.LogOutputMode) { out.LogOutput = v }),
}

var fullInteractionStage = transformStage{
	dagField("mail_on", buildMailOn, func(out *ir.DAG, v *ir.MailOn) { out.MailOn = v }),
	dagField("run_config", buildRunConfig, func(out *ir.DAG, v *ir.RunConfig) { out.RunConfig = v }),
	dagField("resources", buildResources, func(out *ir.DAG, v *ir.Resources) { out.Resources = v }),
	dagField("webhook", buildWebhookConfig, func(out *ir.DAG, v *ir.WebhookConfig) { out.Webhook = v }),
}

var fullRetentionStage = transformStage{
	dagField("slot_retention_days", buildSlotRetentionDays, func(out *ir.DAG, v int) { out.SlotRetentionDays = v }),
	dagField("max_clean_up_time_sec", buildMaxCleanUpTime, func(out *ir.DAG, v time.Duration) { out.MaxCleanUpTime = v }),
}

var fullExecutionDefaultsStage = transformStage{
	dagField("shell", buildShell, func(out *ir.DAG, v string) { out.Shell = v }),
	dagField("shell", buildShellDefaulted, func(out *ir.DAG, v bool) { out.ShellDefaulted = v }),
	dagField("shell_args", buildShellArgs, func(out *ir.DAG, v []string) { out.ShellArgs = v }),
	dagField("working_dir", buildWorkingDir, func(out *ir.DAG, v string) { out.WorkingDir = v }),
	dagField("container", buildContainer, func(out *ir.DAG, v *ir.Container) { out.Container = v }),
	dagField("registry_auths", buildRegistryAuths, func(out *ir.DAG, v map[string]*ir.AuthConfig) { out.RegistryAuths = v }),
	dagField("ssh", buildSSH, func(out *ir.DAG, v *ir.SSHConfig) { out.SSH = v }),
	dagField("node", buildNodeRequired, func(out *ir.DAG, v bool) { out.NodeRequired = v }),
	dagField("s3", buildS3, func(out *ir.DAG, v *ir.S3Config) { out.S3 = v }),
	dagField("mail_accounts", buildMailAccounts, func(out *ir.DAG, v ir.MailAccounts) { out.MailAccounts = v }),
	dagField("llm", buildLLM, func(out *ir.DAG, v *ir.LLMConfig) { out.LLM = v }),
	dagField("redis", buildRedis, func(out *ir.DAG, v *ir.RedisConfig) { out.Redis = v }),
	dagField("harnesses", buildHarnesses, func(out *ir.DAG, v ir.HarnessDefinitions) { out.Harnesses = v }),
	dagField("harness", buildHarness, func(out *ir.DAG, v *ir.HarnessConfig) { out.Harness = v }),
	dagField("kubernetes", buildKubernetes, func(out *ir.DAG, v ir.KubernetesConfig) { out.Kubernetes = v }),
	dagField("secrets", buildSecrets, func(out *ir.DAG, v []secretref.Ref) { out.Secrets = v }),
	dagField("identity", buildIdentity, func(out *ir.DAG, v []ir.Identity) { out.Identities = v }),
	dagField("tools", buildTools, func(out *ir.DAG, v *ir.ToolConfig) { out.Tools = v }),
	dagField("dotenv", buildDotenv, func(out *ir.DAG, v []string) { out.Dotenv = v }),
}

var fullNotificationStage = transformStage{
	dagField("smtp", buildSMTPConfig, func(out *ir.DAG, v *ir.SMTPConfig) { out.SMTP = v }),
	dagField("error_mail", buildErrMailConfig, func(out *ir.DAG, v *ir.MailConfig) { out.ErrorMail = v }),
	dagField("info_mail", buildInfoMailConfig, func(out *ir.DAG, v *ir.MailConfig) { out.InfoMail = v }),
	dagField("wait_mail", buildWaitMailConfig, func(out *ir.DAG, v *ir.MailConfig) { out.WaitMail = v }),
	dagField("preconditions", buildPreconditions, func(out *ir.DAG, v []*ir.Condition) { out.Preconditions = v }),
	dagField("otel", buildOTel, func(out *ir.DAG, v *ir.OTelConfig) { out.OTel = v }),
}

var fullAgentStage = transformStage{
	dagField("tasks", buildTasks, func(out *ir.DAG, v []ir.AgentTask) { out.Tasks = v }),
}

var fullTransformStages = []transformStage{
	fullRunOutputStage,
	fullAgentStage,
	fullInteractionStage,
	fullRetentionStage,
	fullExecutionDefaultsStage,
	fullNotificationStage,
}

// runTransformers executes all transformers in the pipeline
func runTransformers(ctx buildContext, spec *dag, result *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList

	errs = append(errs, runTransformerStages(ctx, spec, result, metadataTransformStages)...)

	// Run full transformers only when not in metadata-only mode
	if !ctx.opts.Has(buildFlagOnlyMetadata) {
		errs = append(errs, runTransformerStages(ctx, spec, result, fullTransformStages)...)
	}

	return errs
}

func runTransformerStages(ctx buildContext, spec *dag, out *ir.DAG, stages []transformStage) ir.ErrorList {
	var errs ir.ErrorList
	for _, stage := range stages {
		for _, t := range stage {
			if err := t.apply(ctx, spec, out); err != nil {
				errs = append(errs, wrapTransformError(t.name, err))
			}
		}
	}
	return errs
}

// wrapTransformError wraps an error with the transformer name if it's not already a ValidationError
func wrapTransformError(name string, err error) error {
	if _, ok := errors.AsType[*ir.ValidationError](err); ok {
		return err
	}
	return ir.NewValidationError(name, nil, err)
}

type dagBuildState struct {
	ctx    buildContext
	spec   *dag
	result *ir.DAG
	errs   ir.ErrorList
	// ownEnv counts the DAG's own env entries before base-config entries are
	// composed in front of them.
	ownEnv int
	// ownParamDefs holds the DAG's own params before those of the base config
	// are composed under them.
	ownParamDefs []ir.ParamDef
	// ownHandlers holds the DAG's own handlers before those of the base config
	// are composed under them.
	ownHandlers ir.HandlerOn
	// calendarWarnings reports calendars whose holidays run out soon.
	calendarWarnings []string
	// datesWarnings reports dates that no run of the DAG on its own can
	// resolve.
	datesWarnings []string
}

func newDAGBuildState(ctx buildContext, spec *dag) *dagBuildState {
	result := &ir.DAG{
		Location: ctx.file,
	}
	return &dagBuildState{
		ctx:    ctx,
		spec:   spec,
		result: result,
	}
}

func (s *dagBuildState) validateSpecShape() {
	if err := validateHistoryRetentionConfig(s.spec); err != nil {
		s.errs = append(s.errs, err)
	}
	s.errs = append(s.errs, validateRestartPolicyConfig(s.spec)...)
}

func (s *dagBuildState) prepareParamEnvStage() {
	baseScope := cmnvalue.NewEnvScope(nil, true)

	buildEnv := make(map[string]string, len(s.ctx.opts.BuildEnv))
	maps.Copy(buildEnv, s.ctx.opts.BuildEnv)
	if len(buildEnv) > 0 {
		baseScope = baseScope.WithEntries(buildEnv, cmnvalue.EnvSourceDotEnv)
	}
	baseScope = baseScope.WithMaskedSecrets(s.envSecretMasks(baseScope))
	var consts map[string]any
	if s.ctx.baseDAG != nil && len(s.ctx.baseDAG.Consts) > 0 {
		consts = maps.Clone(s.ctx.baseDAG.Consts)
	}

	s.ctx.envScope = &envScopeState{
		scope:    baseScope,
		buildEnv: buildEnv,
		consts:   consts,
	}
	s.ctx.paramsState = &paramsState{}
}

// envSecretMasks labels the value of each variable that an env secret reads.
func (s *dagBuildState) envSecretMasks(scope *cmnvalue.EnvScope) map[string]string {
	masks := make(map[string]string)
	add := func(provider, key string) {
		if value, ok := scope.Get(key); ok && provider == "env" {
			masks["env-secret:"+key] = value
		}
	}
	for _, secret := range s.spec.Secrets {
		add(secret.Provider, secret.Key)
	}
	if s.ctx.baseDAG != nil {
		for _, secret := range s.ctx.baseDAG.Secrets {
			add(secret.Provider, secret.Key)
		}
	}
	return masks
}

func (s *dagBuildState) runFieldStages() {
	s.errs = append(s.errs, runTransformers(s.ctx, s.spec, s.result)...)
	s.ownEnv = len(s.result.Env)
	s.ownParamDefs = s.result.ParamDefs
}

func (s *dagBuildState) composeInheritedContext() {
	if s.ctx.baseDAG == nil {
		return
	}

	merged, err := composeBuildDAGContext(s.ctx.baseDAG, s.result, s.spec)
	if err != nil {
		s.errs = append(s.errs, fmt.Errorf("failed to compose inherited DAG context: %w", err))
		return
	}
	s.result = merged
}

// bindScheduleCalendars gives each start schedule its effective calendar,
// its own or the DAG's, and binds the calendar so the schedule fires on its
// business days. A base config is left as written: its schedules take the
// calendar of the DAG it merges into.
func (s *dagBuildState) bindScheduleCalendars() {
	if s.ctx.opts.Has(buildFlagBaseDefinition) {
		return
	}
	now := time.Now()
	today := ir.DateOf(now)
	// reported holds the calendars already warned or failed about, so one
	// calendar shared by several schedules is reported once.
	reported := make(map[string]bool)
	for i := range s.result.Schedule {
		sched := &s.result.Schedule[i]
		if !sched.IsCron() {
			continue
		}
		calendarField := "calendar"
		if sched.Calendar == "" {
			sched.Calendar = s.result.Calendar
			calendarField = ""
		}
		if !sched.HasCalendar() {
			sched.Calendar = ""
			if len(sched.BusinessDays) > 0 {
				s.errs = append(s.errs, s.scheduleFieldError(i, "business_days",
					fmt.Errorf("business_days needs a calendar: set calendar on the entry or the DAG")))
			}
			continue
		}
		cal, err := resolveScheduleCalendar(s.ctx.opts.Calendars, sched.Calendar)
		if err != nil && !reported[sched.Calendar] {
			reported[sched.Calendar] = true
			s.errs = append(s.errs, s.scheduleFieldError(i, calendarField, err))
		}
		if cal == nil {
			// Unresolved calendar schedules stay unbound and never fire.
			sched.Parsed = nil
			continue
		}
		if err := sched.BindCalendar(cal); err != nil {
			s.errs = append(s.errs, ir.NewValidationError("schedule", sched.Expression, err))
			continue
		}
		if warning := CalendarExpiryWarning(cal.Name, cal.Through, today); warning != "" && !reported[cal.Name] {
			reported[cal.Name] = true
			s.calendarWarnings = append(s.calendarWarnings, warning)
		}
		// The search covers the same years as cron's, so a zero next fire
		// means the expression and the calendar never agree.
		if sched.Next(now).IsZero() {
			s.calendarWarnings = append(s.calendarWarnings, fmt.Sprintf(
				"schedule %q never fires: no time it matches falls on a business day of calendar %q",
				sched.Expression, sched.Calendar))
		}
	}
}

// validateScheduleParams checks literal overrides without evaluating dynamic
// defaults. Run admission still validates the fully resolved inputs.
func (s *dagBuildState) validateScheduleParams() {
	if s.ctx.opts.Has(buildFlagBaseDefinition) || s.ctx.opts.Has(buildFlagSkipSchemaValidation) ||
		!slices.ContainsFunc(s.result.Schedule, func(schedule ir.Schedule) bool { return len(schedule.Params) > 0 }) {
		return
	}
	plan, err := buildDAGParamPlan(s.ctx, s.spec)
	if err != nil {
		return // The params transformer reports an invalid declaration.
	}
	if plan.kind == dagParamKindExternalSchema && plan.schema == nil {
		return // A schema the load did not read checks nothing; admission does.
	}
	plan.inheritedNames = inheritedParamNames(s.ctx.baseDAG, plan)
	opts := s.ctx.opts
	opts.Flags |= buildFlagNoEval
	ctx := s.ctx.WithOpts(opts)
	for i, schedule := range s.result.Schedule {
		if len(schedule.Params) == 0 {
			continue
		}
		input := string(schedule.Params)
		switch plan.kind {
		case dagParamKindLegacy:
			if plan.schema == nil {
				_, err = resolveLegacyRuntimePairs(plan, input, nil)
			} else {
				_, err = resolveLegacyEntries(ctx, plan, input, nil, true)
			}
		case dagParamKindExternalSchema:
			_, err = resolveExternalSchemaEntries(plan, input, nil)
		case dagParamKindInlineSchema:
			_, err = resolveInlineSchemaEntries(plan, input, nil)
		}
		if err != nil {
			s.errs = append(s.errs, s.scheduleFieldError(i, "params", err))
		}
	}
}

// scheduleFieldError reports err at a field of start schedule i, or at the
// DAG's calendar when field is empty because the schedule took the DAG's.
// Errors about schedules or calendars inherited from a base config have no
// field in the document.
func (s *dagBuildState) scheduleFieldError(i int, field string, err error) error {
	if field == "" {
		if s.spec.Calendar != "" {
			return &FieldError{Path: "calendar", Err: err}
		}
	} else if path, ok := s.spec.Schedule.StartPath(i); ok {
		return &FieldError{Path: path + "." + field, Err: err}
	}
	return ir.NewValidationError("schedule", nil, err)
}

// resolveScheduleCalendar loads a calendar a schedule names. Without a
// source with a directory it returns only built-in calendars, and nil
// otherwise.
func resolveScheduleCalendar(source *CalendarSource, name string) (*ir.Calendar, error) {
	if cal, ok := ir.BuiltinCalendar(name); ok || source == nil || source.Dir() == "" {
		return cal, nil
	}
	return source.Calendar(name)
}

// BindScheduleCalendars binds the calendars that decoded start schedules
// name, such as schedules rebuilt from an index entry. A calendar that does
// not load leaves its schedule unbound, so it never fires.
func BindScheduleCalendars(schedules []ir.Schedule, source *CalendarSource) {
	for i := range schedules {
		sched := &schedules[i]
		if !sched.HasCalendar() {
			continue
		}
		if cal, err := resolveScheduleCalendar(source, sched.Calendar); err == nil && cal != nil {
			_ = sched.BindCalendar(cal)
		}
	}
}

func (s *dagBuildState) newPlacementResolver() (cmnvalue.Resolver, context.Context) {
	scope := cmnvalue.NewEnvScope(nil, true)
	if len(s.ctx.opts.BuildEnv) > 0 {
		scope = scope.WithEntries(s.ctx.opts.BuildEnv, cmnvalue.EnvSourceDotEnv)
	}
	for _, p := range s.result.Params {
		if k, v, ok := strings.Cut(p, "="); ok {
			scope = scope.WithEntry(k, v, cmnvalue.EnvSourceParam)
		}
	}
	// Merged env is ordered base-config entries first, DAG's own entries after,
	// so the DAG's own values win.
	for _, e := range s.result.Env {
		if k, v, ok := strings.Cut(e, "="); ok {
			scope = scope.WithEntry(k, v, cmnvalue.EnvSourceDAGEnv)
		}
	}

	consts := s.ctx.envScope.consts
	resolver := cmnvalue.NewResolver(
		cmnvalue.StaticScope{Consts: cmnvalue.Values(consts), Params: s.result.ParamDeclarations()},
		cmnvalue.RuntimeScope{
			Consts:     cmnvalue.Values(consts),
			Params:     s.result.ParamValues(),
			ParamsJSON: s.result.ParamsJSON,
			Env:        scope,
		},
		cmnvalue.WithValueReferenceNotices(buildNoticeSink(s.ctx.valueReferenceNotices, s.result.AcceptedParams)),
	)

	evalCtx := s.ctx.ctx
	if evalCtx == nil {
		evalCtx = context.Background()
	}
	return resolver, evalCtx
}

func (s *dagBuildState) resolveWorkerSelector() {
	if len(s.result.WorkerSelector) == 0 {
		return
	}
	if s.ctx.opts.Has(buildFlagNoEval) || s.ctx.opts.Has(buildFlagDeferWorkerSelector) {
		for k, v := range s.result.WorkerSelector {
			s.result.Unplaced = s.result.Unplaced || cmnvalue.HasAnyReference(k) || cmnvalue.HasAnyReference(v)
		}
		return
	}

	resolver, evalCtx := s.newPlacementResolver()
	field := cmnvalue.WorkflowField("worker_selector")
	resolved := make(map[string]string, len(s.result.WorkerSelector))
	for k, v := range s.result.WorkerSelector {
		resolvedKey, err := resolver.String(evalCtx, k, field)
		if err != nil {
			s.errs = append(s.errs, ir.NewValidationError("worker_selector", k, err))
			return
		}
		resolvedVal, err := resolver.String(evalCtx, v, field)
		if err != nil {
			s.errs = append(s.errs, ir.NewValidationError("worker_selector", v, err))
			return
		}
		if s.placementWaitsForCall(k, v, resolvedKey, resolvedVal) {
			s.result.Unplaced = true
			return
		}
		key := strings.TrimSpace(resolvedKey)
		if key == "" {
			err := fmt.Errorf("key %q resolved to an empty key", k)
			s.errs = append(s.errs, ir.NewValidationError("worker_selector", k, err))
			return
		}
		if _, ok := resolved[key]; ok {
			err := fmt.Errorf("keys resolve to duplicate key %q", key)
			s.errs = append(s.errs, ir.NewValidationError("worker_selector", k, err))
			return
		}
		resolved[key] = strings.TrimSpace(resolvedVal)
	}
	s.result.WorkerSelector = resolved
}

// placementWaitsForCall reports whether a queue or worker selector, given as
// written and as resolved, reads a param that waits for its eval. In a DAG after
// the first of a file, the field then stays as written: the call that runs the
// DAG resolves it.
func (s *dagBuildState) placementWaitsForCall(texts ...string) bool {
	return s.ctx.index > 0 && slices.ContainsFunc(texts, func(text string) bool {
		return readsParams(text, s.result.DeferredParams)
	})
}

// resolveQueue sets the queue the run is admitted to. An explicit override
// replaces the field, a literal name stays as written, and a name that reads
// values resolves like the worker selector unless the load defers it.
func (s *dagBuildState) resolveQueue() {
	if override := s.ctx.opts.QueueOverride; override != "" {
		s.setQueue(override, override)
		return
	}
	raw := s.result.Queue
	if !cmnvalue.HasAnyReference(raw) {
		s.setQueue(raw, raw)
		return
	}
	if s.ctx.opts.Has(buildFlagDeferQueue) {
		s.result.Unplaced = true
		return
	}
	// A name no run can pass leaves every run's queue unresolved, so the
	// DAG is invalid also when the load resolves no value.
	if name, ok := s.undeclaredQueueParam(raw); ok {
		s.errs = append(s.errs, ir.NewValidationError("queue", raw, fmt.Errorf("%w: params.%s", ir.ErrQueueNameUndeclaredParam, name)))
		return
	}
	if s.ctx.opts.Has(buildFlagNoEval) {
		s.result.Unplaced = true
		return
	}

	resolver, evalCtx := s.newPlacementResolver()
	resolved, err := resolver.String(evalCtx, raw, cmnvalue.WorkflowField("queue"))
	if err != nil {
		s.errs = append(s.errs, ir.NewValidationError("queue", raw, err))
		return
	}
	if s.placementWaitsForCall(raw, resolved) {
		s.result.Unplaced = true
		return
	}
	resolved = strings.TrimSpace(resolved)
	if resolved == "" {
		s.errs = append(s.errs, ir.NewValidationError("queue", raw, errors.New("queue resolved to an empty value")))
		return
	}
	s.setQueue(raw, resolved)
}

// undeclaredQueueParam returns a param that the queue raw reads and that no
// run of the DAG can pass.
func (s *dagBuildState) undeclaredQueueParam(raw string) (string, bool) {
	names := cmnvalue.ParamReferenceNames(raw)
	if len(names) == 0 {
		return "", false
	}
	// An external schema decides which params a run takes as the run starts.
	if _, ok := extractParamsSchemaDeclaration(s.spec.Params); ok {
		return "", false
	}
	plan, err := buildDAGParamPlan(s.ctx, s.spec)
	if err != nil {
		return "", false // The params transformer reports an invalid declaration.
	}
	plan.inheritedNames = inheritedParamNames(s.ctx.baseDAG, plan)
	for _, name := range names {
		if !plan.acceptsParam(name) {
			return name, true
		}
	}
	return "", false
}

// setQueue makes name, which the queue field raw gave, the DAG's queue once
// it is a valid queue name.
func (s *dagBuildState) setQueue(raw, name string) {
	if err := ir.ValidateQueueName(name); err != nil {
		s.errs = append(s.errs, ir.NewValidationError("queue", raw, err))
		return
	}
	s.result.Queue = name
}

// collectWarnings sets the DAG's build warnings: deprecated settings,
// schedule notes, and what step executors report about their configuration.
func (s *dagBuildState) collectWarnings() {
	s.result.BuildWarnings = nil

	// Both max_active_runs > 1 (concurrency) and max_active_runs < 0 (queue bypass) are deprecated.
	if s.result.Queue == "" && (s.result.MaxActiveRuns > 1 || s.result.MaxActiveRuns < 0) {
		s.result.BuildWarnings = append(s.result.BuildWarnings, fmt.Sprintf(
			"max_active_runs=%d is deprecated for local queues and will be ignored. "+
				"Use a global queue with 'queue:' field for concurrency control.",
			s.result.MaxActiveRuns,
		))
	}

	if base := s.ctx.baseDAG; base != nil && (len(base.ParamDefs) > 0 || len(base.Params) > 0 || len(base.ParamSchema) > 0) {
		s.result.BuildWarnings = append(s.result.BuildWarnings,
			"params in the base config are not supported. "+
				"Declare params in each DAG that uses them, or use consts in the base config for shared fixed values.")
	}

	for _, sched := range s.result.Schedule {
		s.result.BuildWarnings = append(s.result.BuildWarnings, sched.Warnings...)
	}
	for _, sched := range s.result.StopSchedule {
		s.result.BuildWarnings = append(s.result.BuildWarnings, sched.Warnings...)
	}
	for _, sched := range s.result.RestartSchedule {
		s.result.BuildWarnings = append(s.result.BuildWarnings, sched.Warnings...)
	}
	s.result.BuildWarnings = append(s.result.BuildWarnings, s.calendarWarnings...)
	s.result.BuildWarnings = append(s.result.BuildWarnings, s.datesWarnings...)
	if !s.ctx.opts.Has(buildFlagOnlyMetadata) {
		s.result.BuildWarnings = append(s.result.BuildWarnings, harnessWorkingDirWarnings(s.result)...)
		s.result.BuildWarnings = append(s.result.BuildWarnings, sandboxWarnings(s.ctx, s.result)...)
		effective := s.effectiveDAG()
		s.result.BuildWarnings = append(s.result.BuildWarnings, repeatPolicyWarnings(effective)...)
		s.result.BuildWarnings = append(s.result.BuildWarnings, unlimitedWaitWarnings(effective)...)
		s.result.BuildWarnings = append(s.result.BuildWarnings, negativePolicyWarnings(effective)...)
		s.result.BuildWarnings = append(s.result.BuildWarnings, executorConfigWarnings(effective)...)
		if s.ctx.opts.namesBaseConfig() {
			s.result.BuildWarnings = append(s.result.BuildWarnings, missingConfigWarnings(effective)...)
		}
		s.result.BuildWarnings = append(s.result.BuildWarnings, modelOutputInRunWarnings(s.result)...)
	}
}

// effectiveDAG returns the DAG as it runs. A local sub-DAG runs without the
// handlers of the base config.
func (s *dagBuildState) effectiveDAG() *ir.DAG {
	if s.ctx.index == 0 {
		return s.result
	}
	dag := *s.result
	dag.HandlerOn = s.ownHandlers
	return &dag
}

// harnessWorkingDirWarnings reports harness steps that leave the agent's
// workspace to an implicit working directory.
func harnessWorkingDirWarnings(dag *ir.DAG) []string {
	var warnings []string
	walkSteps(dag, func(step ir.Step, path string) {
		if step.ExecutorConfig.Type == "harness" && !harnessRunsRemotely(step.ExecutorConfig.Config, dag.Harnesses) {
			container := step.Container
			if container == nil {
				container = dag.Container
			}
			var message string
			if container != nil {
				if strings.TrimSpace(container.WorkingDir) == "" {
					message = "has no explicit container.working_dir; set working_dir in the effective container configuration to choose the agent workspace"
				}
			} else if step.Dir == "" && dag.WorkingDir == "" {
				message = "has no explicit working_dir; set working_dir on the step or DAG to choose the agent workspace"
			}
			if message != "" {
				warnings = append(warnings, fmt.Sprintf("DAG %q: harness step %q %s", dag.Name, path, message))
			}
		}
	})
	return warnings
}

// validateHarnessMCPServers checks mcp_servers in each harness.run step or
// handler that the DAG keeps, with the harness defaults merged in (Spec 067
// "MCP servers"). Only the step itself holds the key, never a fallback entry
// or the defaults. Each attempt of a step with the key runs a CLI that
// reaches the MCP gateway, outside a container, with no option that can set
// the CLI's MCP servers or tool permissions, by its name or by a value that
// the CLI would read as an option. A provider that is a reference is
// checked when the step starts, and a missing one fails elsewhere. The errors carry no value.
func validateHarnessMCPServers(dag *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	walkSteps(dag, func(step ir.Step, path string) {
		if step.ExecutorConfig.Type != "harness" || step.AgentRun != nil {
			return
		}
		add := func(field string, err error) {
			errs = append(errs, ir.NewValidationError(path+"."+field, nil, err))
		}
		for i, attempt := range ir.HarnessAttempts(step.ExecutorConfig.Config) {
			prefix := harnessAttemptField(i)
			// The step's own key is in HarnessMCPServers, so this one is
			// inherited or in a fallback entry.
			if _, exists := attempt[ir.HarnessMCPServersKey]; exists {
				add(prefix+ir.HarnessMCPServersKey, errors.New("declare mcp_servers on the harness.run step itself, not in harness defaults or a fallback entry"))
			}
			// The CLI gets its MCP servers from Dagu for mcp_servers and
			// for ask_user.
			if step.HarnessMCPServers == nil && !step.AskUser {
				continue
			}
			provider := harnessProviderName(attempt)
			if provider == "" || strings.Contains(provider, "${") {
				continue
			}
			harness, err := agentcli.Resolve(provider, dag.Harnesses).HarnessMCP()
			if err != nil {
				add(prefix+"provider", err)
				continue
			}
			for _, key := range harness.Refused.Keys(attempt) {
				add(prefix+key, ir.HarnessMCPOptionConflict(key))
			}
			for _, key := range ir.HarnessMCPSwitchValues(attempt) {
				add(prefix+key, ir.HarnessMCPSwitchValue(key))
			}
			// A malformed args fails the load elsewhere.
			args, _ := ir.HarnessArgs(attempt)
			for _, option := range harness.Refused.Args(args) {
				add(prefix+ir.HarnessArgsKey, agentcli.MCPArgConflict(option))
			}
		}
		if step.HarnessMCPServers != nil && (step.Container != nil || dag.Container != nil) {
			add("container", ir.ErrHarnessMCPContainer)
		}
	})
	return errs
}

// harnessRunsRemotely reports whether every provider attempt of a harness step
// connects to a remote ACP agent, which has no local workspace.
func harnessRunsRemotely(config map[string]any, defs ir.HarnessDefinitions) bool {
	for _, attempt := range ir.HarnessAttempts(config) {
		if def := defs[harnessProviderName(attempt)]; def == nil || !def.IsRemote() {
			return false
		}
	}
	return true
}

// repeatPolicyWarnings reports steps whose repeat policy never repeats them.
// A handler can still get a repeat mode, or repeat: false, from the handler of
// the base config.
func repeatPolicyWarnings(dag *ir.DAG) []string {
	var warnings []string
	walkSteps(dag, func(step ir.Step, path string) {
		if step.RepeatPolicyIgnored && !step.RepeatPolicyOff && step.RepeatPolicy.RepeatMode == "" {
			warnings = append(warnings, fmt.Sprintf(
				"DAG %q: step %q: repeat_policy has no repeat, condition, or exit_code, so the step does not repeat; "+
					"set repeat to while or until", dag.Name, path))
		}
	})
	return warnings
}

// unlimitedWaitWarnings reports the steps of a scheduled DAG that can wait
// without limit: no step fails, so nobody hears of it, and the schedule
// starts no run of the DAG meanwhile. A handler waits for an hour at most.
func unlimitedWaitWarnings(dag *ir.DAG) []string {
	if len(dag.Schedule) == 0 || dag.Timeout > 0 {
		return nil
	}
	var names []string
	for _, step := range dag.Steps {
		if waitsWithoutLimit(step) {
			names = append(names, step.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	subject := "the step " + names[0]
	if len(names) > 1 {
		subject = "the steps " + listNames(names)
	}
	return []string{subject + " can wait without limit, and the schedule starts no other run meanwhile; " +
		"set wait_timeout_sec, or 0 when this is intended"}
}

// waitsWithoutLimit reports whether step, or a step of its foreach body at
// any depth, can wait without limit that no wait_timeout_sec: 0 intends.
func waitsWithoutLimit(step ir.Step) bool {
	if step.WaitFor != nil && step.WaitFor.Timeout == 0 && !step.WaitFor.TimeoutSet {
		return true
	}
	return step.Foreach != nil && slices.ContainsFunc(step.Foreach.Steps, waitsWithoutLimit)
}

// negativePolicyWarnings reports negative numbers in the retry and repeat
// policies of steps.
func negativePolicyWarnings(dag *ir.DAG) []string {
	var warnings []string
	walkSteps(dag, func(step ir.Step, path string) {
		for _, message := range step.NegativePolicyValues {
			warnings = append(warnings, fmt.Sprintf("DAG %q: step %q: %s", dag.Name, path, message))
		}
	})
	return warnings
}

// missingConfigWarnings reports steps without the setting they cannot run
// without: a SQL step has no DSN, or a docker step has no container and
// neither it nor the DAG declares one.
func missingConfigWarnings(dag *ir.DAG) []string {
	var warnings []string
	walkSteps(dag, func(step ir.Step, path string) {
		if len(step.ExecutorConfig.Config) > 0 {
			return // The config schema reports what is missing.
		}
		var missing string
		switch step.ExecutorConfig.Type {
		case "postgres", "sqlite":
			missing = "with has no dsn"
		case "docker", "container":
			if step.Container != nil || dag.Container != nil {
				return
			}
			missing = "with has no image or container_name, and neither the step nor the DAG has a container"
		default:
			return
		}
		warnings = append(warnings, fmt.Sprintf(
			"DAG %q: step %q: %s, so the step fails when it runs", dag.Name, path, missing))
	})
	return warnings
}

// executorConfigWarnings returns the warnings each step's executor reports
// about its configuration.
func executorConfigWarnings(dag *ir.DAG) []string {
	var warnings []string
	walkSteps(dag, func(step ir.Step, path string) {
		for _, message := range registry.StepConfigWarnings(step) {
			warnings = append(warnings, fmt.Sprintf("DAG %q: step %q: %s", dag.Name, path, message))
		}
	})
	return warnings
}

// modelOutputInRunWarnings reports shell commands that have a model's reply
// written into their text. Dagu does not escape inserted values, and a reply can
// carry whatever text the model read, so it can run as shell code.
func modelOutputInRunWarnings(dag *ir.DAG) []string {
	models := make(map[string]ir.Step)
	commands := make(map[string]struct{})
	walkSteps(dag, func(step ir.Step, _ string) {
		if isModelStep(step) {
			models[step.Name] = step
			if step.ID != "" {
				models[step.ID] = step
			}
		}
		if step.ExecutorConfig.IsCommand() {
			commands[step.Name] = struct{}{}
		}
	})
	if len(models) == 0 {
		return nil
	}

	var warnings []string
	seen := make(map[string]struct{})
	for _, field := range ReferenceFields(dag) {
		if _, ok := commands[field.OwnerStepName]; !ok || !field.Field.ReachesShell() {
			continue
		}
		for _, ref := range field.Field.StepTextReferences(field.Value) {
			model, ok := models[ref.StepName]
			if !ok || !IsShellUnsafeModelOutput(model, ref.Field) {
				continue
			}
			warning := fmt.Sprintf(
				"DAG %q: step %q: %s writes model output into a shell command. "+
					"Dagu does not escape it, so quotes or $(...) in the text can run as shell code. "+
					"Pass it through env and read it from the environment instead.",
				dag.Name, field.OwnerStepName, ref.Expression,
			)
			if _, ok := seen[warning]; ok {
				continue
			}
			seen[warning] = struct{}{}
			warnings = append(warnings, warning)
		}
	}
	return warnings
}

// IsShellUnsafeModelOutput reports whether the named output of the step is model
// text that can run as shell code when written into a shell command (spec 067).
func IsShellUnsafeModelOutput(step ir.Step, output string) bool {
	return isModelStep(step) && !schemaExcludesShellSyntax(step, output)
}

// isModelStep reports whether a model writes the outputs of the step.
func isModelStep(step ir.Step) bool {
	switch step.ExecutorConfig.Type {
	case "harness", ir.ExecutorTypeChat, ir.ExecutorTypeAgent:
		return true
	}
	return false
}

// schemaExcludesShellSyntax reports whether the step's output schema limits the
// field to values the author chose or to non-text values.
func schemaExcludesShellSyntax(step ir.Step, field string) bool {
	properties, _ := step.OutputSchema["properties"].(map[string]any)
	property, _ := properties[field].(map[string]any)
	if _, ok := property["enum"]; ok {
		return true
	}
	switch property["type"] {
	case "boolean", "integer", "number":
		return true
	}
	return false
}

// walkSteps calls visit for every step of dag, including foreach bodies and
// handlers, with the step's path in the DAG.
func walkSteps(dag *ir.DAG, visit func(step ir.Step, path string)) {
	var walk func(ir.Step, string)
	walk = func(step ir.Step, path string) {
		visit(step, path)
		if step.Foreach != nil {
			for _, child := range step.Foreach.Steps {
				walk(child, path+".foreach.steps."+child.Name)
			}
		}
	}
	for _, step := range dag.Steps {
		walk(step, "steps."+step.Name)
	}
	for _, handler := range []struct {
		name string
		step *ir.Step
	}{
		{"init", dag.HandlerOn.Init},
		{"failure", dag.HandlerOn.Failure},
		{"success", dag.HandlerOn.Success},
		{"abort", dag.HandlerOn.Abort},
		{"exit", dag.HandlerOn.Exit},
		{"wait", dag.HandlerOn.Wait},
	} {
		if handler.step != nil {
			walk(*handler.step, "handler_on."+handler.name)
		}
	}
}

// buildActionGraph builds the handlers and steps of the DAG.
func (s *dagBuildState) buildActionGraph() {
	if s.ctx.opts.Has(buildFlagOnlyMetadata) {
		return
	}

	// Handlers and steps share the defaults, so an invalid defaults block is
	// reported once rather than under each of them.
	if defs, err := buildStepDefaults(s.ctx, s.spec); err != nil {
		s.errs = append(s.errs, err)
	} else {
		s.buildHandlersAndSteps(defs)
	}

	if err := injectAgentStep(s.result); err != nil {
		s.errs = append(s.errs, err)
	}
}

// buildHandlersAndSteps builds handlers and steps with defs applied and
// composes them with those inherited from base config.
func (s *dagBuildState) buildHandlersAndSteps(defs *defaults) {
	if handlerOn, err := buildHandlers(s.ctx, s.spec, s.result, defs); err != nil {
		for _, e := range splitLocated(err) {
			s.errs = append(s.errs, ir.NewValidationError("handlers", nil, e))
		}
	} else {
		s.ownHandlers = handlerOn
		composed, err := composeHandlerOn(s.result.HandlerOn, handlerOn, s.spec.handlerBringsCommand, s.spec.handlerSetsWait)
		if err != nil {
			s.errs = append(s.errs, ir.NewValidationError("handlers", nil, err))
		} else {
			s.result.HandlerOn = composed
		}
	}

	if steps, err := buildSteps(s.ctx, s.spec, s.result, defs); err != nil {
		for _, e := range splitLocated(err) {
			s.errs = append(s.errs, ir.NewValidationError("steps", nil, e))
		}
	} else {
		s.result.Steps = composeSteps(s.result.Steps, steps)
	}
}

// resolveIdentities settles which steps get the identity of the DAG.
// collectConnections needs that, as it declares only the identities in use.
func (s *dagBuildState) resolveIdentities() {
	if !s.ctx.opts.Has(buildFlagOnlyMetadata) {
		s.errs = append(s.errs, resolveStepIdentities(s.result)...)
	}
}

func (s *dagBuildState) validateResult() {
	if !s.ctx.opts.Has(buildFlagOnlyMetadata) {
		// Base handlers can be removed or replaced when composing a concrete
		// DAG. Infer dependencies only from the effective action graph.
		if !s.ctx.opts.Has(buildFlagBaseDefinition) {
			if err := inferHarnessSkillTools(s.result); err != nil {
				s.errs = append(s.errs, err)
			}
			s.errs = append(s.errs, validateHarnessMCPServers(s.result)...)
			s.errs = append(s.errs, validateChatSteps(s.result)...)
			s.errs = append(s.errs, validateAgentRunConnections(s.result)...)
		}
		if err := ValidateSteps(s.result); err != nil {
			s.errs = append(s.errs, err)
		}

		if len(s.result.WorkerSelector) > 0 && s.result.HasApprovalSteps() {
			s.errs = append(s.errs, ir.NewValidationError(
				"worker_selector",
				s.result.WorkerSelector,
				fmt.Errorf("DAG with approval steps cannot be dispatched to workers"),
			))
		}

		s.errs = append(s.errs, validateDAGOutputs(s.result)...)

		if err := validateAgent(s.result); err != nil {
			s.errs = append(s.errs, err)
		}
		s.errs = append(s.errs, validateNodeRequired(s.result)...)
		s.errs = append(s.errs, validateNodeCommandSteps(s.result)...)
		paramDefs := s.ownParamDefs
		if s.ctx.baseDAG != nil {
			paramDefs = slices.Concat(s.ctx.baseDAG.ParamDefs, paramDefs)
		}
		s.errs = append(s.errs, validateStepTrust(s.result, s.spec.Env.Prepend(s.ctx.baseEnv), paramDefs)...)
		// A DAG can still replace the identity, the steps, or the settings of
		// its base config.
		if !s.ctx.opts.Has(buildFlagBaseDefinition) {
			s.errs = append(s.errs, validateForeachIdentities(s.result)...)
			s.errs = append(s.errs, validateS3Identities(s.result)...)
			s.errs = append(s.errs, validateSSHBastion(s.result)...)
		}
		s.errs = append(s.errs, validateToolInputSecrets(s.result)...)
		s.errs = append(s.errs, validateCLIMCPSecrets(s.result)...)
	}

	if s.result.RestartPolicy.Enabled() && s.result.RestartWait < time.Second {
		s.errs = append(s.errs, ir.NewValidationError(
			"restart_wait_sec",
			s.result.RestartWait,
			fmt.Errorf("restart_wait_sec must be at least 1 when restart_policy is %q", s.result.RestartPolicy),
		))
	}

	if s.result.Name != "" {
		if err := ir.ValidateDAGName(s.result.Name); err != nil {
			s.errs = append(s.errs, ir.NewValidationError("name", s.result.Name, err))
		}
	}

	s.errs = append(s.errs, validateAgentRunSteps(s.result)...)
}

// capturePresolvedBuildEnv keeps the resolved env entries for a rebuild. They
// are stored with a run, so an entry that holds the value of an env secret is
// left out. A rebuild reads its variable again, as the secret does.
func (s *dagBuildState) capturePresolvedBuildEnv() {
	if s.ctx.opts.Has(buildFlagNoEval) {
		return
	}
	if len(s.ctx.envScope.buildEnv) > 0 {
		s.result.PresolvedBuildEnv = maps.Clone(s.ctx.envScope.buildEnv)
	}
	if len(s.result.PresolvedBuildEnv) == 0 {
		return
	}
	// A secret reads the env of the DAG before that of the process.
	scope := s.ctx.envScope.scope.WithEntries(buildenv.ToMap(s.result.Env), cmnvalue.EnvSourceDAGEnv)
	secrets := masking.NewValueMasker(slices.Collect(maps.Values(s.envSecretMasks(scope))))
	maps.DeleteFunc(s.result.PresolvedBuildEnv, func(_, value string) bool { return secrets.Matches(value) })
}

func (s *dagBuildState) keepGivenParams() {
	if params := s.ctx.opts.Parameters; params != "" {
		s.result.GivenParams = append(s.result.GivenParams, params)
	}
	s.result.GivenParams = append(s.result.GivenParams, s.ctx.opts.ParametersList...)
}

func (s *dagBuildState) markEnvEvaluated() {
	s.result.EnvEvaluated = !s.ctx.opts.Has(buildFlagNoEval)
	s.result.RuntimeResolved = s.ctx.opts.RuntimeResolved || (s.result.EnvEvaluated && len(s.result.Dotenv) == 0)
	s.result.RootEnvSpan = ir.EnvSpan{}
	if s.result.EnvEvaluated {
		end := len(s.result.Env)
		s.result.RootEnvSpan = ir.EnvSpan{Start: max(end-s.ownEnv, 0), End: end}
	}
}

func (s *dagBuildState) finish() (*ir.DAG, error) {
	// Field builders sharing one memoized result (params) surface the same
	// error instance once per consumer; collapse identical instances so the
	// reported list has one entry per distinct failure.
	errs := s.errs.Dedupe()
	if len(errs) > 0 {
		if s.ctx.opts.Has(buildFlagAllowBuildErrors) {
			s.result.BuildErrors = errs
		} else {
			return nil, fmt.Errorf("failed to build DAG: %w", errs)
		}
	}
	return s.result, nil
}

// build transforms the dag specification into a ir.DAG.
func (d *dag) build(ctx buildContext) (*ir.DAG, error) {
	state := newDAGBuildState(ctx, d)
	state.validateSpecShape()
	state.prepareParamEnvStage()
	state.runFieldStages()
	state.composeInheritedContext()
	state.bindScheduleCalendars()
	state.validateScheduleParams()
	state.validateDates()
	state.resolveWorkerSelector()
	state.resolveQueue()
	state.keepGivenParams()
	state.markEnvEvaluated()
	state.buildActionGraph()
	state.collectCredentialRefs()
	state.resolveIdentities()
	state.resolveSandboxes()
	state.collectConnections()
	state.collectWarnings()
	state.validateResult()
	state.capturePresolvedBuildEnv()
	return state.finish()
}

func composeBuildDAGContext(base, current *ir.DAG, currentSpec *dag) (*ir.DAG, error) {
	if base == nil {
		return current, nil
	}

	effective := base.Clone()
	if !currentSpec.SMTP.IsZero() && (smtpSignsInWithToken(base.SMTP) || smtpSignsInWithToken(current.SMTP)) {
		effective.SMTP = nil
	}
	separateInheritedLLM(effective, current.LLM)
	if err := merge(effective, current); err != nil {
		return nil, err
	}
	inheritSSHAuth(effective, base, current)
	inheritRegistryAuths(effective, base, current)
	effective.Unplaced = false // The load of current resolves what it inherits.
	inheritShell(effective, base, current, currentSpec)
	effective.Params = mergeInheritedParams(base.Params, current.Params)
	effective.AcceptedParams = current.AcceptedParams
	applyHistoryRetentionOverride(effective, currentSpec.HistRetentionDays != nil, currentSpec.HistRetentionRuns != nil)
	// Built-in defaults must not replace inherited values, while explicit
	// false and empty values must be able to disable inherited behavior.
	if currentSpec.OverlapPolicy == nil {
		effective.OverlapPolicy = base.OverlapPolicy
	}
	if currentSpec.MaxActiveRuns == nil {
		effective.MaxActiveRuns = base.MaxActiveRuns
	}
	if currentSpec.SkipIfSuccessful != nil {
		effective.SkipIfSuccessful = current.SkipIfSuccessful
	}
	if currentSpec.Disabled != nil {
		effective.Disabled = current.Disabled
	}
	if currentSpec.CatchupWindow != nil {
		effective.CatchupWindow = current.CatchupWindow
	}
	if currentSpec.Queue != nil {
		effective.Queue = current.Queue
	}
	// worker_selector is either labels or local, so one form replaces the
	// other. Labels add to inherited labels.
	switch {
	case current.ForceLocal:
		effective.WorkerSelector = nil
	case len(current.WorkerSelector) > 0:
		effective.ForceLocal = false
	}
	// A service DAG is neither scheduled nor retried at the DAG level, so what the
	// base configuration adds is dropped.
	if effective.RestartPolicy.Enabled() {
		effective.Schedule = nil
		effective.StopSchedule = nil
		effective.RestartSchedule = nil
		effective.RetryPolicy = nil
		// Days of runs do not bound the history of a DAG that restarts every
		// few seconds, so only a retention in its own file keeps days.
		if currentSpec.HistRetentionDays == nil {
			effective.HistRetentionDays = 0
		}
	}

	return effective, nil
}

// inheritShell sets the shell of effective, the merge of base and current. The
// default shell of the host, which a DAG without a shell gets, does not replace
// a shell that base chooses. The arguments that base gives its shell do not
// apply to a shell that current chooses, even if that is the default one.
func inheritShell(effective, base, current *ir.DAG, currentSpec *dag) {
	if !currentSpec.Shell.IsZero() {
		effective.Shell = current.Shell
		effective.ShellDefaulted = current.ShellDefaulted
		if !base.ShellDefaulted {
			effective.ShellArgs = current.ShellArgs
		}
		return
	}
	effective.ShellDefaulted = base.ShellDefaulted
	if !base.ShellDefaulted {
		effective.Shell = base.Shell
	}
}

// smtpSignsInWithToken reports whether cfg signs in with an OAuth token, so
// a DAG's smtp replaces it whole instead of mixing credentials with it.
func smtpSignsInWithToken(cfg *ir.SMTPConfig) bool {
	return cfg != nil && (cfg.OAuth != nil || cfg.Connection != "")
}

// mergeInheritedParams lists the inherited params before the DAG's own. A DAG
// value of an inherited param takes the inherited entry's place, so each name
// is listed once, in a stable order, with the value used at runtime.
func mergeInheritedParams(inherited, own []string) []string {
	if len(inherited) == 0 {
		return own
	}
	if len(own) == 0 {
		return inherited
	}
	ownValues := make(map[string]string, len(own))
	for _, param := range own {
		if name, _, ok := strings.Cut(param, "="); ok {
			ownValues[name] = param
		}
	}
	merged := make([]string, 0, len(inherited)+len(own))
	placed := make(map[string]struct{}, len(ownValues))
	for _, param := range inherited {
		if name, _, ok := strings.Cut(param, "="); ok {
			if value, overridden := ownValues[name]; overridden {
				merged = append(merged, value)
				placed[name] = struct{}{}
				continue
			}
		}
		merged = append(merged, param)
	}
	for _, param := range own {
		if name, _, ok := strings.Cut(param, "="); ok {
			if _, done := placed[name]; done {
				continue
			}
		}
		merged = append(merged, param)
	}
	return merged
}

func applyHistoryRetentionOverride(effective *ir.DAG, authoredDays, authoredRuns bool) {
	if authoredRuns {
		effective.HistRetentionDays = 0
	}
	if authoredDays {
		effective.HistRetentionRuns = 0
	}
}

// Builder functions - each returns a value instead of modifying result

func buildType(_ buildContext, d *dag) (string, error) {
	t := canonicalDAGType(d.Type)
	if t == "" {
		return ir.TypeGraph, nil
	}
	switch t {
	case ir.TypeGraph, ir.TypeChain, ir.TypeAgent, ir.TypeBuild:
		return t, nil
	default:
		return "", ir.NewValidationError("type", t, fmt.Errorf("invalid type: %s (must be one of: graph, chain, agent, build)", t))
	}
}

// legacyAgentDAGType is what agent DAGs were called before the rename.
const legacyAgentDAGType = "controller"

// canonicalDAGType trims an authored type and resolves its legacy spelling.
func canonicalDAGType(authored string) string {
	t := strings.TrimSpace(authored)
	if t == legacyAgentDAGType {
		return ir.TypeAgent
	}
	return t
}

// Builder functions - all return values instead of modifying result

func buildName(ctx buildContext, d *dag) (string, error) {
	if ctx.opts.Name != "" && ctx.index == 0 {
		return strings.TrimSpace(ctx.opts.Name), nil
	}
	if name := strings.TrimSpace(d.Name); name != "" {
		return name, nil
	}
	// Fallback to filename without extension only for the main DAG (index 0)
	// Sub-DAGs in multi-DAG files must have explicit names
	if ctx.index == 0 {
		if ctx.opts.DefaultName != "" {
			return strings.TrimSpace(ctx.opts.DefaultName), nil
		}
		return defaultName(ctx.file), nil
	}
	return "", nil
}

func buildGroup(_ buildContext, d *dag) (string, error) {
	return strings.TrimSpace(d.Group), nil
}

func buildDescription(_ buildContext, d *dag) (string, error) {
	return strings.TrimSpace(d.Description), nil
}

func buildTimeout(_ buildContext, d *dag) (time.Duration, error) {
	return time.Second * time.Duration(d.TimeoutSec), nil
}

func buildDelay(_ buildContext, d *dag) (time.Duration, error) {
	return time.Second * time.Duration(d.DelaySec), nil
}

func buildRestartWait(_ buildContext, d *dag) (time.Duration, error) {
	return time.Second * time.Duration(d.RestartWaitSec), nil
}

func buildRestartPolicy(_ buildContext, d *dag) (ir.RestartPolicy, error) {
	if d.RestartPolicy == nil {
		return ir.RestartPolicyNo, nil
	}
	policy, err := ir.ParseRestartPolicy(*d.RestartPolicy)
	if err != nil {
		return ir.RestartPolicyNo, ir.NewValidationError("restart_policy", *d.RestartPolicy, err)
	}
	return policy, nil
}

// validateBaseRestartPolicy rejects a base configuration that sets a restart
// policy: it applies to every DAG, so it would turn them all into services.
func validateBaseRestartPolicy(d *dag) error {
	if d.RestartPolicy == nil {
		return nil
	}
	policy, err := ir.ParseRestartPolicy(*d.RestartPolicy)
	if err != nil || !policy.Enabled() {
		return nil
	}
	return ir.NewValidationError(
		"restart_policy",
		*d.RestartPolicy,
		fmt.Errorf("restart_policy cannot be set in the base configuration: set it in the DAG that needs it"),
	)
}

// validateRestartPolicyConfig rejects what a service DAG (one the scheduler
// keeps alive) must not define itself: a schedule, which would start runs of its
// own, and a DAG-level retry policy, which would restart a failed run next to
// the restart policy. An invalid policy value is reported by buildRestartPolicy.
func validateRestartPolicyConfig(d *dag) []error {
	if d.RestartPolicy == nil {
		return nil
	}
	policy, err := ir.ParseRestartPolicy(*d.RestartPolicy)
	if err != nil || !policy.Enabled() {
		return nil
	}
	var errs []error
	if len(d.Schedule.Starts())+len(d.Schedule.Stops())+len(d.Schedule.Restarts()) > 0 {
		errs = append(errs, ir.NewValidationError(
			"restart_policy",
			*d.RestartPolicy,
			fmt.Errorf("restart_policy cannot be combined with schedule"),
		))
	}
	if d.RetryPolicy != nil {
		errs = append(errs, ir.NewValidationError(
			"restart_policy",
			*d.RestartPolicy,
			fmt.Errorf("restart_policy cannot be combined with retry_policy"),
		))
	}
	return errs
}

func buildLabels(_ buildContext, d *dag) (ir.Labels, error) {
	labelsValue := d.Labels
	if labelsValue.IsZero() {
		labelsValue = d.DeprecatedTags
	}
	if labelsValue.IsZero() {
		return nil, nil
	}
	var labels ir.Labels
	for _, entry := range labelsValue.Entries() {
		key := strings.ToLower(strings.TrimSpace(entry.Key()))
		if key == "" {
			continue
		}
		labels = append(labels, ir.Label{
			Key:   key,
			Value: strings.ToLower(strings.TrimSpace(entry.Value())),
		})
	}
	return labels, nil
}

func buildMaxActiveRuns(_ buildContext, d *dag) (int, error) {
	if d.MaxActiveRuns != nil && *d.MaxActiveRuns != 0 {
		return *d.MaxActiveRuns, nil
	}
	return 1, nil // Default
}

func buildMaxActiveSteps(_ buildContext, d *dag) (int, error) {
	return d.MaxActiveSteps, nil
}

func buildQueue(_ buildContext, d *dag) (string, error) {
	if d.Queue == nil {
		return "", nil
	}
	return strings.TrimSpace(*d.Queue), nil
}

func buildDAGRetryPolicy(_ buildContext, d *dag) (*ir.DAGRetryPolicy, error) {
	if d.RetryPolicy == nil {
		return nil, nil
	}

	// Root DAG retry must be concrete when the DAG is loaded because scheduler
	// retry decisions evaluate the persisted DAG snapshot without re-resolving
	// retry expressions at runtime.
	limit, err := parseDAGRetryLimit(d.RetryPolicy.Limit)
	if err != nil {
		return nil, err
	}

	interval, intervalStr, err := parseDAGRetryInterval(d.RetryPolicy.IntervalSec)
	if err != nil {
		return nil, err
	}

	backoff, err := parseDAGRetryBackoff(d.RetryPolicy.Backoff)
	if err != nil {
		return nil, err
	}

	maxInterval, err := parseDAGRetryMaxInterval(d.RetryPolicy.MaxIntervalSec)
	if err != nil {
		return nil, err
	}

	return &ir.DAGRetryPolicy{
		Limit:          limit,
		Interval:       interval,
		IntervalSecStr: intervalStr,
		Backoff:        backoff,
		MaxInterval:    maxInterval,
	}, nil
}

func buildMaxOutputSize(_ buildContext, d *dag) (int, error) {
	return d.MaxOutputSize, nil
}

func buildSkipIfSuccessful(_ buildContext, d *dag) (bool, error) {
	return d.SkipIfSuccessful != nil && *d.SkipIfSuccessful, nil
}

func buildDisabled(_ buildContext, d *dag) (bool, error) {
	return d.Disabled != nil && *d.Disabled, nil
}

func buildCatchupWindow(_ buildContext, d *dag) (time.Duration, error) {
	if d.CatchupWindow == nil || *d.CatchupWindow == "" {
		return 0, nil
	}
	return stringutil.ParseDuration(*d.CatchupWindow)
}

func buildOverlapPolicy(_ buildContext, d *dag) (ir.OverlapPolicy, error) {
	if d.OverlapPolicy == nil {
		return ir.OverlapPolicySkip, nil
	}
	return ir.ParseOverlapPolicy(*d.OverlapPolicy)
}

func buildLogDir(_ buildContext, d *dag) (string, error) {
	return d.LogDir, nil
}

func buildArtifacts(_ buildContext, d *dag) (*ir.ArtifactsConfig, error) {
	usesArtifactAction := dagUsesBuiltinArtifactAction(d)
	usesArtifactOutput := dagUsesArtifactOutput(d)
	// Browser and computer actions store screenshots, and browser downloads,
	// as artifacts but still run, without them, when artifacts are disabled
	// explicitly.
	usesScreenAction := dagUsesBuiltinAction(d, browserActionPrefix) || dagUsesBuiltinAction(d, computerActionPrefix)
	autoEnable := dagReferencesRunArtifactsDir(d) || usesArtifactAction || usesArtifactOutput || usesScreenAction ||
		dagSetsActionFlag(d, "mail.search", "save_attachments") ||
		dagSetsActionFlag(d, "mcp.call", "save_binary") || dagKeepsXlsxArtifact(d)

	if usesArtifactAction && d.Artifacts != nil && d.Artifacts.Enabled != nil && !*d.Artifacts.Enabled {
		return nil, ir.NewValidationError(
			"artifacts.enabled",
			*d.Artifacts.Enabled,
			fmt.Errorf("artifact actions require artifacts.enabled to be true"),
		)
	}
	if usesArtifactOutput && d.Artifacts != nil && d.Artifacts.Enabled != nil && !*d.Artifacts.Enabled {
		return nil, ir.NewValidationError(
			"artifacts.enabled",
			*d.Artifacts.Enabled,
			fmt.Errorf("artifact outputs require artifacts.enabled to be true"),
		)
	}

	if d.Artifacts == nil {
		if autoEnable {
			return &ir.ArtifactsConfig{Enabled: true}, nil
		}
		return nil, nil
	}

	cfg := &ir.ArtifactsConfig{
		Dir: d.Artifacts.Dir,
	}
	if d.Artifacts.Enabled != nil {
		cfg.Enabled = *d.Artifacts.Enabled
	} else if autoEnable {
		cfg.Enabled = true
	}
	if d.Artifacts.Enabled == nil && cfg.Dir == "" {
		if !cfg.Enabled {
			return nil, nil
		}
	}
	return cfg, nil
}

func dagReferencesRunArtifactsDir(d *dag) bool {
	return valueReferencesRunArtifactsDir(reflect.ValueOf(d))
}

// dagUsesBuiltinArtifactAction reports whether the spec declares a builtin
// artifact action. Only executable roots are searched: free-form data such as
// DAG parameters may legitimately carry an "action" key without describing a
// step to run.
//
// Step names are searched like any other map key, so a step is detected
// whichever name it is declared under.
func dagUsesBuiltinArtifactAction(d *dag) bool {
	return dagUsesBuiltinAction(d, artifactActionPrefix)
}

// dagUsesBuiltinAction reports whether the spec declares a builtin action
// whose name starts with prefix.
func dagUsesBuiltinAction(d *dag, prefix string) bool {
	return dagDeclaresAction(d, func(action string, _ reflect.Value) bool {
		return strings.HasPrefix(action, prefix)
	})
}

// dagSetsActionFlag reports whether a step of the given action writes
// with.<field>: true literally.
func dagSetsActionFlag(d *dag, action, field string) bool {
	return dagDeclaresAction(d, func(stepAction string, with reflect.Value) bool {
		if stepAction != action {
			return false
		}
		with, ok := derefForSearch(with)
		if !ok || with.Kind() != reflect.Map {
			return false
		}
		flag, ok := derefForSearch(with.MapIndex(reflect.ValueOf(field)))
		return ok && flag.Kind() == reflect.Bool && flag.Bool()
	})
}

// dagKeepsXlsxArtifact reports whether an xlsx writer step may keep its
// workbook as an artifact: artifact is literally true, or a value
// reference such as ${params.KEEP} that is only known at run time. Storage
// is enabled for the reference case so a value that resolves to true does
// not fail the step.
func dagKeepsXlsxArtifact(d *dag) bool {
	return dagDeclaresAction(d, func(action string, with reflect.Value) bool {
		if !strings.HasPrefix(action, "xlsx.") {
			return false
		}
		with, ok := derefForSearch(with)
		if !ok || with.Kind() != reflect.Map {
			return false
		}
		keep, ok := derefForSearch(with.MapIndex(reflect.ValueOf("artifact")))
		if !ok {
			return false
		}
		if keep.Kind() == reflect.Bool {
			return keep.Bool()
		}
		if keep.Kind() == reflect.String {
			text := keep.String()
			return cmnvalue.HasValueReference(text) || strings.EqualFold(strings.TrimSpace(text), "true")
		}
		return false
	})
}

// actionMatcher reports whether a step declaring action, with its with
// block, is the step being searched for.
type actionMatcher func(action string, with reflect.Value) bool

func dagDeclaresAction(d *dag, match actionMatcher) bool {
	if d == nil {
		return false
	}
	return actionInStepContainer(reflect.ValueOf(d.Steps), match) ||
		actionInStepContainer(reflect.ValueOf(d.HandlerOn), match) ||
		customStepSpecsUseBuiltinAction(d.StepTypes, match) ||
		customStepSpecsUseBuiltinAction(d.Actions, match)
}

func customStepSpecsUseBuiltinAction(specs map[string]customStepTypeSpec, match actionMatcher) bool {
	for _, spec := range specs {
		// A template is a single step declaration.
		if actionInStep(reflect.ValueOf(spec.Template), match) {
			return true
		}
	}
	return false
}

// actionInStepContainer searches a value holding step declarations. In
// map form the keys name the steps, so they are not field names and carry no
// meaning for this search.
func actionInStepContainer(v reflect.Value, match actionMatcher) bool {
	v, ok := derefForSearch(v)
	if !ok {
		return false
	}

	if v.Kind() == reflect.Map {
		iter := v.MapRange()
		for iter.Next() {
			if actionInStep(iter.Value(), match) {
				return true
			}
		}
		return false
	}

	if v.Kind() == reflect.Slice || v.Kind() == reflect.Array {
		for i := range v.Len() {
			item, ok := derefForSearch(v.Index(i))
			if !ok {
				continue
			}
			// A nested list declares steps that run at one position.
			if item.Kind() == reflect.Slice || item.Kind() == reflect.Array {
				if actionInStepContainer(item, match) {
					return true
				}
				continue
			}
			if actionInStep(item, match) {
				return true
			}
		}
		return false
	}

	// A struct groups steps by role, as the handlers do.
	if v.Kind() == reflect.Struct {
		t := v.Type()
		for i := range v.NumField() {
			if t.Field(i).PkgPath != "" {
				continue
			}
			if actionInStep(v.Field(i), match) {
				return true
			}
		}
	}

	return false
}

// actionInStep searches one step declaration. Within a step every
// params entry is a payload handed to a child DAG rather than step syntax,
// and a steps entry opens a nested container whose keys name steps again.
func actionInStep(v reflect.Value, match actionMatcher) bool {
	v, ok := derefForSearch(v)
	if !ok {
		return false
	}

	if v.Kind() == reflect.Map {
		iter := v.MapRange()
		for iter.Next() {
			key, value := iter.Key(), iter.Value()
			if key.Kind() != reflect.String {
				if actionInStep(value, match) {
					return true
				}
				continue
			}
			switch key.String() {
			case "params":
				continue
			case "steps":
				if actionInStepContainer(value, match) {
					return true
				}
				continue
			case "action":
				if action, ok := reflectString(value); ok && match(action, v.MapIndex(reflect.ValueOf("with"))) {
					return true
				}
			}
			if actionInStep(value, match) {
				return true
			}
		}
		return false
	}

	if v.Kind() == reflect.Slice || v.Kind() == reflect.Array {
		for i := range v.Len() {
			if actionInStep(v.Index(i), match) {
				return true
			}
		}
		return false
	}

	if v.Kind() == reflect.Struct {
		t := v.Type()
		for i := range v.NumField() {
			fieldInfo := t.Field(i)
			if fieldInfo.PkgPath != "" {
				continue
			}
			field := v.Field(i)
			switch fieldInfo.Name {
			case "Params":
				continue
			case "Steps":
				if actionInStepContainer(field, match) {
					return true
				}
				continue
			case "Action":
				if action, ok := reflectString(field); ok && match(action, v.FieldByName("With")) {
					return true
				}
			}
			if actionInStep(field, match) {
				return true
			}
		}
	}

	return false
}

// derefForSearch unwraps pointers and interfaces, reporting false when the
// value is absent.
func derefForSearch(v reflect.Value) (reflect.Value, bool) {
	if !v.IsValid() {
		return v, false
	}
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return v, false
		}
		v = v.Elem()
	}
	return v, true
}

func dagUsesArtifactOutput(d *dag) bool {
	if d == nil {
		return false
	}
	return valueUsesArtifactOutput(reflect.ValueOf(d.Steps)) ||
		valueUsesArtifactOutput(reflect.ValueOf(d.HandlerOn)) ||
		customStepSpecsUseArtifactOutput(d.StepTypes) ||
		customStepSpecsUseArtifactOutput(d.Actions)
}

func customStepSpecsUseArtifactOutput(specs map[string]customStepTypeSpec) bool {
	for _, spec := range specs {
		if valueUsesArtifactOutput(reflect.ValueOf(spec.Template)) {
			return true
		}
	}
	return false
}

func referencesArtifactsEnvVar(s string) bool {
	return dagRunArtifactsDirReferencePattern.MatchString(s)
}

// specVisitor searches a decoded spec tree for a condition. A nil callback
// never matches. Traversal stops at the first match.
type specVisitor struct {
	// expandValueProviders unwraps types exposing Value() any before matching.
	expandValueProviders bool
	// matchString reports whether a scalar string satisfies the search.
	matchString func(string) bool
	// matchNamed reports whether a map entry or exported struct field
	// satisfies the search.
	matchNamed func(name string, value reflect.Value) bool
}

func (vis specVisitor) visit(v reflect.Value) bool {
	if !v.IsValid() {
		return false
	}

	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return false
		}
		v = v.Elem()
	}

	if vis.expandValueProviders && v.CanInterface() {
		if provider, ok := v.Interface().(interface{ Value() any }); ok {
			return vis.visit(reflect.ValueOf(provider.Value()))
		}
	}

	switch v.Kind() {
	case reflect.String:
		return vis.matchString != nil && vis.matchString(v.String())
	case reflect.Array, reflect.Slice:
		for i := range v.Len() {
			if vis.visit(v.Index(i)) {
				return true
			}
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			key, value := iter.Key(), iter.Value()
			if key.Kind() == reflect.String && vis.named(key.String(), value) {
				return true
			}
			if vis.visit(key) || vis.visit(value) {
				return true
			}
		}
	case reflect.Struct:
		t := v.Type()
		for i := range v.NumField() {
			fieldInfo := t.Field(i)
			if fieldInfo.PkgPath != "" {
				continue
			}
			field := v.Field(i)
			if vis.named(fieldInfo.Name, field) {
				return true
			}
			if vis.visit(field) {
				return true
			}
		}
	case reflect.Invalid,
		reflect.Bool,
		reflect.Int,
		reflect.Int8,
		reflect.Int16,
		reflect.Int32,
		reflect.Int64,
		reflect.Uint,
		reflect.Uint8,
		reflect.Uint16,
		reflect.Uint32,
		reflect.Uint64,
		reflect.Uintptr,
		reflect.Float32,
		reflect.Float64,
		reflect.Complex64,
		reflect.Complex128,
		reflect.Chan,
		reflect.Func,
		reflect.Interface,
		reflect.Pointer,
		reflect.UnsafePointer:
		return false
	default:
		return false
	}

	return false
}

func (vis specVisitor) named(name string, value reflect.Value) bool {
	return vis.matchNamed != nil && vis.matchNamed(name, value)
}

// runArtifactsDirVisitor finds a reference to the run artifacts directory
// anywhere in the spec, including free-form data.
var runArtifactsDirVisitor = specVisitor{
	expandValueProviders: true,
	matchString:          referencesArtifactsEnvVar,
}

// artifactOutputVisitor finds a step redirecting an output stream to an
// artifact.
var artifactOutputVisitor = specVisitor{
	matchNamed: func(name string, value reflect.Value) bool {
		return isArtifactOutputField(name) && valueIsArtifactOutputConfig(value)
	},
}

func valueReferencesRunArtifactsDir(v reflect.Value) bool {
	return runArtifactsDirVisitor.visit(v)
}

func valueUsesArtifactOutput(v reflect.Value) bool {
	return artifactOutputVisitor.visit(v)
}

func isArtifactOutputField(name string) bool {
	return name == "stdout" || name == "stderr" || name == "Stdout" || name == "Stderr"
}

func valueIsArtifactOutputConfig(v reflect.Value) bool {
	if !v.IsValid() {
		return false
	}
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Map {
		return false
	}
	iter := v.MapRange()
	for iter.Next() {
		key := iter.Key()
		if key.Kind() == reflect.String && key.String() == "artifact" {
			return true
		}
	}
	return false
}

func reflectString(v reflect.Value) (string, bool) {
	if !v.IsValid() {
		return "", false
	}
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return "", false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.String {
		return "", false
	}
	return strings.TrimSpace(v.String()), true
}

func buildLogOutput(_ buildContext, d *dag) (ir.LogOutputMode, error) {
	if d.LogOutput.IsZero() {
		// Return empty to allow inheritance from base config.
		// Default is applied in ir.InitializeDefaults.
		return "", nil
	}
	return d.LogOutput.Mode(), nil
}

func buildMailOn(_ buildContext, d *dag) (*ir.MailOn, error) {
	if d.MailOn == nil {
		return nil, nil
	}
	return &ir.MailOn{
		Failure: d.MailOn.Failure,
		Success: d.MailOn.Success,
		Wait:    d.MailOn.Wait,
	}, nil
}

func buildRunConfig(_ buildContext, d *dag) (*ir.RunConfig, error) {
	if d.RunConfig == nil {
		return nil, nil
	}
	return &ir.RunConfig{
		DisableParamEdit: d.RunConfig.DisableParamEdit,
		DisableRunIdEdit: d.RunConfig.DisableRunIdEdit,
	}, nil
}

func buildResources(_ buildContext, d *dag) (*ir.Resources, error) {
	if d.Resources == nil || d.Resources.Limits == nil {
		return nil, nil
	}
	limits, err := ir.NewResourceLimits(d.Resources.Limits.CPU, d.Resources.Limits.Memory)
	if err != nil {
		return nil, err
	}
	if limits == nil {
		return nil, nil
	}
	return &ir.Resources{Limits: limits}, nil
}

// buildWatchConfig checks a watch block: a folder, a name pattern that
// filepath.Match takes, and an interval of at least a second.
func buildWatchConfig(_ buildContext, d *dag) (*ir.WatchConfig, error) {
	if d.Watch == nil {
		return nil, nil
	}
	path := strings.TrimSpace(d.Watch.Path)
	if path == "" {
		return nil, ir.NewValidationError("watch.path", d.Watch.Path, fmt.Errorf("the folder to watch is required"))
	}
	pattern := strings.TrimSpace(d.Watch.Pattern)
	if _, err := filepath.Match(pattern, ""); err != nil {
		return nil, ir.NewValidationError("watch.pattern", d.Watch.Pattern, err)
	}
	if pattern == "*" {
		pattern = ""
	}
	interval := ir.DefaultWatchInterval
	if raw := strings.TrimSpace(d.Watch.Interval); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return nil, ir.NewValidationError("watch.interval", d.Watch.Interval, fmt.Errorf("interval must be a duration such as 30s"))
		}
		if parsed < time.Second {
			return nil, ir.NewValidationError("watch.interval", d.Watch.Interval, fmt.Errorf("interval must be at least 1s"))
		}
		interval = parsed
	}
	return &ir.WatchConfig{Path: path, Pattern: pattern, Interval: interval}, nil
}

func buildWebhookConfig(_ buildContext, d *dag) (*ir.WebhookConfig, error) {
	if d.Webhook == nil {
		return nil, nil
	}

	headers := make([]string, 0, len(d.Webhook.ForwardHeaders))
	for i, raw := range d.Webhook.ForwardHeaders {
		header := ir.NormalizeWebhookForwardHeader(raw)
		if header == "" {
			return nil, ir.NewValidationError(
				fmt.Sprintf("webhook.forward_headers[%d]", i),
				raw,
				fmt.Errorf("header name cannot be empty"),
			)
		}
		if !ir.IsValidWebhookHeaderToken(header) {
			return nil, ir.NewValidationError(
				fmt.Sprintf("webhook.forward_headers[%d]", i),
				raw,
				fmt.Errorf("invalid HTTP header name"),
			)
		}
		if ir.IsDeniedWebhookForwardHeader(header) {
			return nil, ir.NewValidationError(
				fmt.Sprintf("webhook.forward_headers[%d]", i),
				raw,
				fmt.Errorf("authorization header cannot be forwarded"),
			)
		}
		headers = append(headers, header)
	}

	return &ir.WebhookConfig{ForwardHeaders: headers}, nil
}

func buildHistRetentionDays(_ buildContext, d *dag) (int, error) {
	if d.HistRetentionDays != nil {
		if *d.HistRetentionDays < 0 {
			return 0, fmt.Errorf("hist_retention_days must be >= 0")
		}
		return *d.HistRetentionDays, nil
	}
	return 0, nil
}

func buildHistRetentionRuns(_ buildContext, d *dag) (int, error) {
	if d.HistRetentionRuns != nil {
		if *d.HistRetentionRuns <= 0 {
			return 0, fmt.Errorf("hist_retention_runs must be > 0")
		}
		return *d.HistRetentionRuns, nil
	}
	return 0, nil
}

func buildSlotRetentionDays(_ buildContext, d *dag) (int, error) {
	if d.SlotRetentionDays != nil {
		if *d.SlotRetentionDays <= 0 {
			return 0, fmt.Errorf("slot_retention_days must be > 0")
		}
		return *d.SlotRetentionDays, nil
	}
	return 0, nil
}

func validateHistoryRetentionConfig(d *dag) error {
	if d.HistRetentionDays == nil || d.HistRetentionRuns == nil {
		return nil
	}
	return ir.NewValidationError(
		"hist_retention_runs",
		*d.HistRetentionRuns,
		fmt.Errorf("hist_retention_days and hist_retention_runs cannot both be specified"),
	)
}

func buildMaxCleanUpTime(_ buildContext, d *dag) (time.Duration, error) {
	if d.MaxCleanUpTimeSec != nil {
		return time.Second * time.Duration(*d.MaxCleanUpTimeSec), nil
	}
	return 0, nil
}

func buildEnvs(ctx buildContext, d *dag) ([]string, error) {
	entries, vars, err := loadEnvEntriesFromEnvValue(ctx, d.Env)
	if err != nil {
		return nil, err
	}

	// Add vars to the shared envScope state so subsequent transformers can use it.
	// This replaces the old pattern of using os.Setenv which caused race conditions.
	if ctx.envScope != nil && len(vars) > 0 {
		ctx.envScope.scope = ctx.envScope.scope.WithEntries(vars, cmnvalue.EnvSourceDAGEnv)
		maps.Copy(ctx.envScope.buildEnv, vars)
	}

	envs := make([]string, 0, len(entries))
	for _, entry := range entries {
		envs = append(envs, entry.String())
	}
	return envs, nil
}

func buildSchedule(_ buildContext, d *dag) ([]ir.Schedule, error) {
	if d.Schedule.IsZero() {
		return nil, nil
	}
	return slices.Clone(d.Schedule.Starts()), nil
}

func buildCalendar(_ buildContext, d *dag) (string, error) {
	name := strings.TrimSpace(d.Calendar)
	if name == "" {
		return "", nil
	}
	if err := ir.ValidateCalendarName(name); err != nil {
		return "", err
	}
	return name, nil
}

func buildStopSchedule(_ buildContext, d *dag) ([]ir.Schedule, error) {
	if d.Schedule.IsZero() {
		return nil, nil
	}
	return slices.Clone(d.Schedule.Stops()), nil
}

func buildRestartSchedule(_ buildContext, d *dag) ([]ir.Schedule, error) {
	if d.Schedule.IsZero() {
		return nil, nil
	}
	return slices.Clone(d.Schedule.Restarts()), nil
}

// paramsResult holds the result of parsing parameters
type paramsResult struct {
	Params        []string
	DefaultParams string
	ParamDefs     []ir.ParamDef
	ParamSchema   json.RawMessage
	ParamsJSON    string // JSON representation of resolved params (original payload when provided as JSON)
	// DeferredParams names the params whose eval waits for the run.
	DeferredParams []string
	// EvaluatedParams names the params whose eval ran.
	EvaluatedParams []string
	// AcceptedParams holds the value of ir.DAG.AcceptedParams.
	AcceptedParams []string
}

func buildParams(ctx buildContext, d *dag) ([]string, error) {
	result, err := parseParamsInternal(ctx, d)
	if err != nil {
		return nil, err
	}
	// Add resolved params to envScope so env: can reference ${param_name}
	if ctx.envScope != nil {
		ctx.envScope.paramDeclarations = paramDeclarationsFromResult(result)
		ctx.envScope.params = paramValuesFromResult(result)
		ctx.envScope.paramsJSON = result.ParamsJSON
		ctx.envScope.acceptedParams = result.AcceptedParams
		ctx.envScope.deferredParams = result.DeferredParams
		for _, def := range result.ParamDefs {
			if def.Eval != "" {
				ctx.envScope.evalParams = append(ctx.envScope.evalParams, def.Name)
			}
		}
		if len(result.Params) > 0 {
			paramVars := make(map[string]string, len(result.Params))
			for _, p := range result.Params {
				if k, v, ok := strings.Cut(p, "="); ok {
					paramVars[k] = v
				}
			}
			ctx.envScope.scope = ctx.envScope.scope.WithEntries(paramVars, cmnvalue.EnvSourceParam)
		}
	}
	return result.Params, nil
}

func paramDeclarationsFromResult(result *paramsResult) cmnvalue.Values {
	if result == nil {
		return nil
	}
	declarations := make(cmnvalue.Values)
	for _, def := range result.ParamDefs {
		if isParamReferenceName(def.Name) {
			declarations[def.Name] = ""
		}
	}
	if len(declarations) == 0 {
		return nil
	}
	return declarations
}

func paramValuesFromResult(result *paramsResult) cmnvalue.Values {
	if result == nil || len(result.Params) == 0 {
		return nil
	}
	params := make(cmnvalue.Values)
	for _, param := range result.Params {
		name, value, ok := strings.Cut(param, "=")
		if ok && isParamReferenceName(name) {
			params[name] = value
		}
	}
	if len(params) == 0 {
		return nil
	}
	return params
}

func buildDefaultParams(ctx buildContext, d *dag) (string, error) {
	result, err := parseParamsInternal(ctx, d)
	if err != nil {
		return "", err
	}
	return result.DefaultParams, nil
}

func buildParamDefs(ctx buildContext, d *dag) ([]ir.ParamDef, error) {
	result, err := parseParamsInternal(ctx, d)
	if err != nil {
		return nil, err
	}
	return result.ParamDefs, nil
}

func buildParamsJSON(ctx buildContext, d *dag) (string, error) {
	result, err := parseParamsInternal(ctx, d)
	if err != nil {
		return "", err
	}
	return result.ParamsJSON, nil
}

func buildDeferredParams(ctx buildContext, d *dag) ([]string, error) {
	result, err := parseParamsInternal(ctx, d)
	if err != nil {
		return nil, err
	}
	return result.DeferredParams, nil
}

func buildEvaluatedParams(ctx buildContext, d *dag) ([]string, error) {
	result, err := parseParamsInternal(ctx, d)
	if err != nil {
		return nil, err
	}
	return result.EvaluatedParams, nil
}

func buildAcceptedParams(ctx buildContext, d *dag) ([]string, error) {
	result, err := parseParamsInternal(ctx, d)
	if err != nil {
		return nil, err
	}
	return result.AcceptedParams, nil
}

func buildParamSchema(ctx buildContext, d *dag) (json.RawMessage, error) {
	result, err := parseParamsInternal(ctx, d)
	if err != nil {
		return nil, err
	}
	return cloneParamSchema(result.ParamSchema), nil
}

// detectJSONParams checks if the input string is valid JSON and returns it if so.
// Returns empty string if the input is not JSON.
func detectJSONParams(input string) string {
	input = strings.TrimSpace(input)
	if (strings.HasPrefix(input, "{") && strings.HasSuffix(input, "}")) ||
		(strings.HasPrefix(input, "[") && strings.HasSuffix(input, "]")) {
		var js json.RawMessage
		if json.Unmarshal([]byte(input), &js) == nil {
			return input
		}
	}
	return ""
}

// buildResolvedParamsJSON returns a JSON representation of the resolved params.
// If the raw input was JSON, the original payload is returned to preserve structure.
func buildResolvedParamsJSON(paramPairs []paramPair, rawInput string) (string, error) {
	if rawJSON := detectJSONParams(rawInput); rawJSON != "" {
		return rawJSON, nil
	}
	return marshalParamPairs(paramPairs)
}

func parseDAGRetryInterval(v any) (time.Duration, string, error) {
	if v == nil {
		return 60 * time.Second, "", nil
	}
	return parseDAGRetrySeconds("retry_policy.interval_sec", v)
}

func parseDAGRetryBackoff(v any) (float64, error) {
	backoff, err := parseBackoffValue(v, "retry_policy.backoff")
	if err != nil {
		return 0, ir.NewValidationError("retry_policy.backoff", v, err)
	}
	return backoff, nil
}

func parseDAGRetryMaxInterval(v any) (time.Duration, error) {
	if v == nil {
		return time.Hour, nil
	}
	maxInterval, _, err := parseDAGRetrySeconds("retry_policy.max_interval_sec", v)
	return maxInterval, err
}

// parseDAGRetrySeconds parses a DAG retry policy field given in positive
// seconds. The string it returns is the field's value when given as a string.
func parseDAGRetrySeconds(fieldName string, v any) (time.Duration, string, error) {
	seconds, raw, err := parseConcreteDAGRetryInt(fieldName, v, false)
	if err != nil {
		return 0, "", err
	}
	d, err := ir.DurationFromSeconds(int64(seconds))
	if err != nil {
		return 0, "", ir.NewValidationError(fieldName, v, err)
	}
	return d, raw, nil
}

func parseDAGRetryLimit(v any) (int, error) {
	if v == nil {
		return 0, ir.NewValidationError("retry_policy.limit", nil, fmt.Errorf("limit is required when retry_policy is specified"))
	}
	limit, _, err := parseConcreteDAGRetryInt("retry_policy.limit", v, true)
	if err != nil {
		return 0, err
	}
	return limit, nil
}

func parseConcreteDAGRetryInt(fieldName string, val any, allowZero bool) (int, string, error) {
	invalidPositiveValue := func(value any) (int, string, error) {
		operator := "> 0"
		if allowZero {
			operator = ">= 0"
		}
		return 0, "", ir.NewValidationError(fieldName, value, fmt.Errorf("%s must be %s", fieldLabel(fieldName), operator))
	}

	switch v := val.(type) {
	case int:
		if v < 0 || (!allowZero && v == 0) {
			return invalidPositiveValue(v)
		}
		return v, "", nil
	case int64:
		if v < 0 || (!allowZero && v == 0) {
			return invalidPositiveValue(v)
		}
		if v > math.MaxInt {
			return 0, "", ir.NewValidationError(fieldName, v, fmt.Errorf("value %d exceeds maximum int", v))
		}
		return int(v), "", nil
	case uint64:
		if !allowZero && v == 0 {
			return invalidPositiveValue(v)
		}
		if v > math.MaxInt {
			return 0, "", ir.NewValidationError(fieldName, v, fmt.Errorf("value %d exceeds maximum int", v))
		}
		return int(v), "", nil
	case string:
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return 0, "", ir.NewValidationError(fieldName, v, fmt.Errorf("%s must be an integer or numeric string", fieldLabel(fieldName)))
		}
		if parsed < 0 || (!allowZero && parsed == 0) {
			return invalidPositiveValue(v)
		}
		return parsed, v, nil
	default:
		return 0, "", ir.NewValidationError(fieldName, val, fmt.Errorf("invalid type: %T", val))
	}
}

// fieldLabel returns the last segment of a field path, such as limit for
// retry_policy.limit.
func fieldLabel(fieldName string) string {
	if idx := strings.LastIndex(fieldName, "."); idx >= 0 {
		return fieldName[idx+1:]
	}
	return fieldName
}

// marshalParamPairs converts the final param pairs into a JSON object string.
// Returns an empty string when there are no params to serialize.
func marshalParamPairs(paramPairs []paramPair) (string, error) {
	if len(paramPairs) == 0 {
		return "", nil
	}

	payload := make(map[string]string, len(paramPairs))
	for _, pair := range paramPairs {
		if pair.Name == "" {
			continue
		}
		payload[pair.Name] = pair.Value
	}

	if len(payload) == 0 {
		return "", nil
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal params to JSON: %w", err)
	}
	return string(data), nil
}

func parseParamsInternal(ctx buildContext, d *dag) (*paramsResult, error) {
	if ctx.paramsState != nil && ctx.paramsState.cached {
		return ctx.paramsState.result, ctx.paramsState.err
	}

	result, err := buildDAGParamsResult(ctx, d)
	if err != nil {
		// Every params field builder returns this same instance, so attributing
		// it to 'params' here lets the build report it once instead of once per
		// derived field (see dagBuildState.finish).
		if _, ok := errors.AsType[*ir.ValidationError](err); !ok {
			err = ir.NewValidationError("params", nil, err)
		}
	}
	if ctx.paramsState != nil {
		ctx.paramsState.cached = true
		ctx.paramsState.result = result
		ctx.paramsState.err = err
	}
	return result, err
}

// applyWorkerSelector sets both WorkerSelector and ForceLocal, leaving each
// field untouched when the spec does not select a value for it.
func applyWorkerSelector(ctx buildContext, in *dag, out *ir.DAG) error {
	ws, forceLocal, err := buildWorkerSelector(ctx, in)
	if err != nil {
		return err
	}

	if ws != nil {
		out.WorkerSelector = ws
	}
	if forceLocal {
		out.ForceLocal = true
	}

	return nil
}

func buildWorkerSelector(_ buildContext, d *dag) (map[string]string, bool, error) {
	if d.WorkerSelector == nil {
		return nil, false, nil
	}

	switch v := d.WorkerSelector.(type) {
	case string:
		trimmed := strings.TrimSpace(v)
		if strings.EqualFold(trimmed, "local") {
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("unsupported worker_selector string value %q; the only allowed string value is \"local\"", trimmed)

	case map[string]string:
		if len(v) == 0 {
			return nil, false, nil
		}
		ret := make(map[string]string)
		for key, val := range v {
			ret[strings.TrimSpace(key)] = strings.TrimSpace(val)
		}
		return ret, false, nil

	case map[string]any:
		if len(v) == 0 {
			return nil, false, nil
		}
		ret := make(map[string]string)
		for key, val := range v {
			ret[strings.TrimSpace(key)] = strings.TrimSpace(fmt.Sprint(val))
		}
		return ret, false, nil

	case map[any]any:
		if len(v) == 0 {
			return nil, false, nil
		}
		ret := make(map[string]string)
		for key, val := range v {
			strKey, ok := key.(string)
			if !ok {
				return nil, false, fmt.Errorf("worker_selector keys must be strings, got %T", key)
			}
			ret[strings.TrimSpace(strKey)] = strings.TrimSpace(fmt.Sprint(val))
		}
		return ret, false, nil

	default:
		return nil, false, fmt.Errorf("worker_selector must be a map or \"local\", got %T", d.WorkerSelector)
	}
}

// shellResult holds both shell and args for internal use
type shellResult struct {
	Shell string
	Args  []string
}

func parseShellInternal(_ buildContext, d *dag) (*shellResult, error) {
	if d.Shell.IsZero() {
		return &shellResult{Shell: cmdutil.GetShellCommand(""), Args: nil}, nil
	}

	// For array form, Command() returns first element, Arguments() returns rest
	if d.Shell.IsArray() {
		shell := d.Shell.Command()
		// Empty array should fall back to default shell
		if shell == "" {
			return &shellResult{Shell: cmdutil.GetShellCommand(""), Args: nil}, nil
		}
		// Shell expansion is deferred to runtime - see runtime/env.go Shell()
		args := d.Shell.Arguments()
		return &shellResult{Shell: shell, Args: args}, nil
	}

	// For string form, need to split command and args
	command := d.Shell.Command()
	if command == "" {
		return &shellResult{Shell: cmdutil.GetShellCommand(""), Args: nil}, nil
	}

	// Shell expansion is deferred to runtime - see runtime/env.go Shell()
	shell, args, err := cmdutil.SplitCommand(command)
	if err != nil {
		return nil, ir.NewValidationError("shell", d.Shell.Value(), fmt.Errorf("failed to parse shell command: %w", err))
	}
	return &shellResult{Shell: strings.TrimSpace(shell), Args: args}, nil
}

func buildShell(ctx buildContext, d *dag) (string, error) {
	result, err := parseShellInternal(ctx, d)
	if err != nil {
		return "", err
	}
	return result.Shell, nil
}

// buildShellDefaulted reports that the DAG chooses no shell, so that
// parseShellInternal gives it the default shell of the host.
func buildShellDefaulted(_ buildContext, d *dag) (bool, error) {
	return d.Shell.Command() == "", nil
}

func buildShellArgs(ctx buildContext, d *dag) ([]string, error) {
	result, err := parseShellInternal(ctx, d)
	if err != nil {
		return nil, err
	}
	return append(result.Args, d.ShellArgs...), nil
}

func buildWorkingDir(ctx buildContext, d *dag) (string, error) {
	if d.WorkingDir != "" {
		return resolveWorkingDirPath(d.WorkingDir, authoredFile(ctx))
	}
	if ctx.opts.DefaultWorkingDir != "" {
		return ctx.opts.DefaultWorkingDir, nil
	}
	// Return empty to allow inheritance from base config.
	// Default is applied post-merge in loadDAG.
	return "", nil
}

// authoredFile returns the path the DAG was written at. It differs from the
// file being read whenever a definition is executed from a copy, which is the
// case for a sub-workflow defined in the same document and for a task a worker
// received from the coordinator.
func authoredFile(ctx buildContext) string {
	if ctx.opts.SourceFile != "" {
		return ctx.opts.SourceFile
	}
	return ctx.file
}

// resolveWorkingDirPath resolves the working directory path at build time.
// Absolute paths, home dir (~), and variable ($) paths are stored as-is for runtime expansion.
// Relative paths are resolved against the DAG file location.
func resolveWorkingDirPath(wd, dagFile string) (string, error) {
	if filepath.IsAbs(wd) || strings.HasPrefix(wd, "~") || strings.HasPrefix(wd, "$") {
		return wd, nil
	}
	if dagFile != "" {
		return filepath.Join(filepath.Dir(dagFile), wd), nil
	}
	return wd, nil
}

func buildContainer(ctx buildContext, d *dag) (*ir.Container, error) {
	return buildContainerField(ctx, d.Container)
}

// buildContainerField handles both string and object forms of container field.
// String form: "container-name" -> exec into existing container
// Object form: {image: "...", ...} or {exec: "...", ...} -> create new or exec into existing
func buildContainerField(ctx buildContext, raw any) (*ir.Container, error) {
	if raw == nil {
		return nil, nil
	}

	switch v := raw.(type) {
	case string:
		// String mode: exec into existing container with defaults
		name := strings.TrimSpace(v)
		if name == "" {
			return nil, ir.NewValidationError("container", nil,
				fmt.Errorf("container name cannot be empty"))
		}
		return &ir.Container{
			Exec: name,
		}, nil

	case map[string]any:
		// Object mode: decode and validate
		var c container
		decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
			Result:           &c,
			ErrorUnused:      true,
			WeaklyTypedInput: true,
			TagName:          "yaml",
			DecodeHook:       typedUnionDecodeHook(),
		})
		if err != nil {
			return nil, ir.NewValidationError("container", nil,
				fmt.Errorf("failed to create decoder: %w", err))
		}
		if err := decoder.Decode(v); err != nil {
			if errs := unknownFields(err, reflect.TypeFor[container](), within("container")); errs != nil {
				return nil, locatedErrors("container", nil, errs)
			}
			return nil, ir.NewValidationError("container", nil,
				fmt.Errorf("failed to decode container: %w", err))
		}
		return buildContainerFromSpec(ctx, &c)

	case *container:
		// Already decoded container struct (for backward compatibility)
		if v == nil {
			return nil, nil
		}
		return buildContainerFromSpec(ctx, v)

	default:
		return nil, ir.NewValidationError("container", nil,
			fmt.Errorf("container must be a string or object, got %T", raw))
	}
}

// buildContainerFromSpec is a shared function that builds a ir.Container from a container spec.
// It is used by both DAG-level and step-level container configuration.
func buildContainerFromSpec(_ buildContext, c *container) (*ir.Container, error) {
	// Validate mutual exclusivity
	if c.Exec != "" && c.Image != "" {
		return nil, ir.NewValidationError("container", nil,
			fmt.Errorf("'exec' and 'image' are mutually exclusive"))
	}

	// Require one of exec or image
	if c.Exec == "" && c.Image == "" {
		return nil, ir.NewValidationError("container", nil,
			fmt.Errorf("either 'exec' or 'image' must be specified"))
	}

	// Handle exec mode
	if c.Exec != "" {
		// Validate no incompatible fields in exec mode
		var invalidFields []string
		if c.Name != "" {
			invalidFields = append(invalidFields, "name")
		}
		if c.PullPolicy != nil {
			invalidFields = append(invalidFields, "pull_policy")
		}
		if len(c.Volumes) > 0 {
			invalidFields = append(invalidFields, "volumes")
		}
		if len(c.Ports) > 0 {
			invalidFields = append(invalidFields, "ports")
		}
		if c.Network != "" {
			invalidFields = append(invalidFields, "network")
		}
		if c.Platform != "" {
			invalidFields = append(invalidFields, "platform")
		}
		if c.Startup != "" {
			invalidFields = append(invalidFields, "startup")
		}
		if len(c.Command) > 0 {
			invalidFields = append(invalidFields, "command")
		}
		if c.WaitFor != "" {
			invalidFields = append(invalidFields, "wait_for")
		}
		if c.LogPattern != "" {
			invalidFields = append(invalidFields, "log_pattern")
		}
		if c.RestartPolicy != "" {
			invalidFields = append(invalidFields, "restart_policy")
		}
		if c.KeepContainer {
			invalidFields = append(invalidFields, "keep_container")
		}
		if c.Healthcheck != nil {
			invalidFields = append(invalidFields, "healthcheck")
		}

		if len(invalidFields) > 0 {
			return nil, ir.NewValidationError("container", nil,
				fmt.Errorf("fields %v cannot be used with 'exec'", invalidFields))
		}

		// Collect raw env pairs without evaluation — evaluation is deferred
		// to runtime so that DAG-level env, params, and step outputs are in scope.
		envs, err := collectRawPairs(c.Env)
		if err != nil {
			return nil, ir.NewValidationError("container.env", c.Env, err)
		}

		// Build exec-mode container
		return &ir.Container{
			Exec:       strings.TrimSpace(c.Exec),
			User:       c.User,
			WorkingDir: c.WorkingDir,
			Env:        envs,
			EnvFile:    c.EnvFile.Values(),
			Shell:      c.Shell,
		}, nil
	}

	// Handle image mode (existing behavior)
	pullPolicy, err := ir.ParsePullPolicy(c.PullPolicy)
	if err != nil {
		return nil, ir.NewValidationError("container.pull_policy", c.PullPolicy, err)
	}

	// Collect raw env pairs without evaluation — evaluation is deferred
	// to runtime so that DAG-level env, params, and step outputs are in scope.
	envs, err := collectRawPairs(c.Env)
	if err != nil {
		return nil, ir.NewValidationError("container.env", c.Env, err)
	}

	// Parse healthcheck if provided
	var hc *ir.Healthcheck
	if c.Healthcheck != nil {
		var err error
		hc, err = parseHealthcheck(c.Healthcheck)
		if err != nil {
			return nil, ir.NewValidationError("container.healthcheck", c.Healthcheck, err)
		}
	}

	return &ir.Container{
		Name:          strings.TrimSpace(c.Name),
		Image:         c.Image,
		PullPolicy:    pullPolicy,
		Env:           envs,
		EnvFile:       c.EnvFile.Values(),
		Volumes:       c.Volumes,
		User:          c.User,
		WorkingDir:    c.WorkingDir,
		Platform:      c.Platform,
		Ports:         c.Ports,
		Network:       c.Network,
		KeepContainer: c.KeepContainer,
		Startup:       ir.ContainerStartup(strings.ToLower(strings.TrimSpace(c.Startup))),
		Command:       c.Command,
		WaitFor:       ir.ContainerWaitFor(strings.ToLower(strings.TrimSpace(c.WaitFor))),
		LogPattern:    c.LogPattern,
		RestartPolicy: strings.TrimSpace(c.RestartPolicy),
		Healthcheck:   hc,
		Shell:         c.Shell,
	}, nil
}

// parseHealthcheck converts a spec healthcheck to a ir.Healthcheck with validation.
func parseHealthcheck(h *healthcheck) (*ir.Healthcheck, error) {
	if h == nil {
		return nil, nil
	}

	// Validate test field
	if len(h.Test) == 0 {
		return nil, fmt.Errorf("test is required")
	}

	// First element must be a valid command type
	validPrefixes := map[string]bool{
		"NONE":      true,
		"CMD":       true,
		"CMD-SHELL": true,
	}
	if !validPrefixes[h.Test[0]] {
		return nil, fmt.Errorf("test must start with NONE, CMD, or CMD-SHELL, got %q", h.Test[0])
	}

	// NONE should be the only element
	if h.Test[0] == "NONE" && len(h.Test) > 1 {
		return nil, fmt.Errorf("NONE healthcheck should not have additional arguments")
	}

	// CMD and CMD-SHELL need at least one more element (the command)
	if (h.Test[0] == "CMD" || h.Test[0] == "CMD-SHELL") && len(h.Test) < 2 {
		return nil, fmt.Errorf("%s healthcheck requires a command", h.Test[0])
	}

	// Validate retries
	if h.Retries < 0 {
		return nil, fmt.Errorf("retries must be non-negative, got %d", h.Retries)
	}

	hc := &ir.Healthcheck{
		Test:    h.Test,
		Retries: h.Retries,
	}

	// Parse duration strings
	if h.Interval != "" {
		d, err := time.ParseDuration(h.Interval)
		if err != nil {
			return nil, fmt.Errorf("invalid interval %q: %w", h.Interval, err)
		}
		hc.Interval = d
	}

	if h.Timeout != "" {
		d, err := time.ParseDuration(h.Timeout)
		if err != nil {
			return nil, fmt.Errorf("invalid timeout %q: %w", h.Timeout, err)
		}
		hc.Timeout = d
	}

	if h.StartPeriod != "" {
		d, err := time.ParseDuration(h.StartPeriod)
		if err != nil {
			return nil, fmt.Errorf("invalid start_period %q: %w", h.StartPeriod, err)
		}
		hc.StartPeriod = d
	}

	return hc, nil
}

func buildRegistryAuths(_ buildContext, d *dag) (map[string]*ir.AuthConfig, error) {
	if d.RegistryAuths == nil {
		return nil, nil
	}

	// No expansion at build time - credentials are evaluated at runtime.
	// See runtime/agent/agent.go where RegistryAuths are evaluated before use.

	var entries map[string]any
	switch v := d.RegistryAuths.(type) {
	case string:
		return map[string]*ir.AuthConfig{"_json": {Auth: v}}, nil
	case map[string]any:
		entries = v
	case map[any]any:
		entries = withStringKeys(v)
	default:
		return nil, ir.NewValidationError("registry_auths", d.RegistryAuths, fmt.Errorf("invalid type: %T", d.RegistryAuths))
	}

	registryAuths := make(map[string]*ir.AuthConfig, len(entries))
	var errs ir.ErrorList
	for _, registry := range slices.Sorted(maps.Keys(entries)) {
		auth, err := buildRegistryAuth("registry_auths."+registry, entries[registry])
		if err != nil {
			errs = append(errs, err)
			continue
		}
		registryAuths[registry] = auth
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return registryAuths, nil
}

// buildRegistryAuth builds the login of one registry at path: the encoded
// login as a string, or a map of its fields.
func buildRegistryAuth(path string, raw any) (*ir.AuthConfig, error) {
	var fields map[string]any
	switch v := raw.(type) {
	case string:
		return &ir.AuthConfig{Auth: v}, nil
	case map[string]any:
		fields = v
	case map[any]any:
		fields = withStringKeys(v)
	}
	username, _ := fields["username"].(string)
	return ir.ParseAuthConfig(path, username, fields["password"], fields["auth"])
}

// withStringKeys returns the entries of m whose keys are strings.
func withStringKeys(m map[any]any) map[string]any {
	result := make(map[string]any, len(m))
	for key, value := range m {
		if name, ok := key.(string); ok {
			result[name] = value
		}
	}
	return result
}

// inheritRegistryAuths sets the registry logins of a DAG built on a base. The
// field-by-field merge would mix the forms of a credential across layers.
func inheritRegistryAuths(effective, base, current *ir.DAG) {
	for registry, own := range current.RegistryAuths {
		if inherited, ok := base.RegistryAuths[registry]; ok {
			merged := inherited.Override(*own)
			effective.RegistryAuths[registry] = &merged
		}
	}
}

func buildSSH(_ buildContext, d *dag) (*ir.SSHConfig, error) {
	if d.SSH == nil {
		return nil, nil
	}

	shell, shellArgs := parseSSHShell(d.SSH.Shell)
	auth, err := ir.ParseSSHAuth("ssh", d.SSH.Key, d.SSH.Password, d.SSH.Passphrase)
	if err != nil {
		return nil, err
	}
	bastion, err := buildBastionConfig(d.SSH.Bastion)
	if err != nil {
		return nil, err
	}

	return &ir.SSHConfig{
		User:          d.SSH.User,
		Host:          d.SSH.Host,
		Port:          defaultPort(d.SSH.Port.String(), "22"),
		SSHAuth:       auth,
		StrictHostKey: d.SSH.StrictHostKey == nil || *d.SSH.StrictHostKey,
		KnownHostFile: d.SSH.KnownHostFile,
		Shell:         shell,
		ShellArgs:     shellArgs,
		Timeout:       d.SSH.Timeout,
		Bastion:       bastion,
	}, nil
}

// parseSSHShell returns the remote shell and its arguments. A string is a
// command line that the remote shell reads as written, so it is not split.
// In a list, each item after the first is one argument.
func parseSSHShell(shellVal types.ShellValue) (string, []string) {
	command := strings.TrimSpace(shellVal.Command())
	if command == "" {
		return "", nil
	}
	return command, shellVal.Arguments()
}

// buildBastionConfig builds bastion configuration from spec.
func buildBastionConfig(bastion *bastion) (*ir.BastionConfig, error) {
	if bastion == nil {
		return nil, nil
	}
	auth, err := ir.ParseSSHAuth("ssh.bastion", bastion.Key, bastion.Password, bastion.Passphrase)
	if err != nil {
		return nil, err
	}
	return &ir.BastionConfig{
		Host:    bastion.Host,
		Port:    defaultPort(bastion.Port.String(), "22"),
		User:    bastion.User,
		SSHAuth: auth,
	}, nil
}

// defaultPort returns the port if non-empty, otherwise returns the default value.
func defaultPort(port, defaultVal string) string {
	if port == "" {
		return defaultVal
	}
	return port
}

func buildS3(_ buildContext, d *dag) (*ir.S3Config, error) {
	if d.S3 == nil {
		return nil, nil
	}

	return &ir.S3Config{
		Region:          d.S3.Region,
		Endpoint:        d.S3.Endpoint,
		AccessKeyID:     d.S3.AccessKeyID,
		SecretAccessKey: d.S3.SecretAccessKey,
		SessionToken:    d.S3.SessionToken,
		Profile:         d.S3.Profile,
		ForcePathStyle:  d.S3.ForcePathStyle,
		DisableSSL:      d.S3.DisableSSL,
		Bucket:          d.S3.Bucket,
	}, nil
}

func buildLLM(ctx buildContext, d *dag) (*ir.LLMConfig, error) {
	if d.LLM == nil {
		return nil, nil
	}

	cfg := d.LLM

	// Validate provider if specified (optional at DAG level)
	if err := validateLLMProvider(cfg.Provider); err != nil {
		return nil, ir.NewValidationError("llm.provider", cfg.Provider, err)
	}
	// The connection is the default of chat.completion steps and of agent.run
	// steps, beside the provider that other steps and the agent loop use
	// (Spec 093 "Keys").
	if cfg.Connection != "" {
		if err := validateLiteralName(cfg.Connection); err != nil {
			return nil, ir.NewValidationError("llm.connection", cfg.Connection, err)
		}
	}

	// Get model string or entries (optional at DAG level)
	var modelString string
	var models []ir.ModelEntry

	if !cfg.Model.IsZero() {
		if cfg.Model.IsArray() {
			var err error
			models, err = convertModelEntries(cfg.Model.Entries())
			if err != nil {
				return nil, err
			}
		} else {
			modelString = cfg.Model.String()
		}
	}

	// Validate temperature range if specified
	if cfg.Temperature != nil {
		if *cfg.Temperature < 0.0 || *cfg.Temperature > 2.0 {
			return nil, ir.NewValidationError("llm.temperature", *cfg.Temperature,
				fmt.Errorf("temperature must be between 0.0 and 2.0"))
		}
	}

	// Validate top_p range if specified
	if cfg.TopP != nil {
		if *cfg.TopP < 0.0 || *cfg.TopP > 1.0 {
			return nil, ir.NewValidationError("llm.top_p", *cfg.TopP,
				fmt.Errorf("top_p must be between 0.0 and 1.0"))
		}
	}

	// Validate max_tokens if specified
	if cfg.MaxTokens != nil {
		if *cfg.MaxTokens < 1 {
			return nil, ir.NewValidationError("llm.max_tokens", *cfg.MaxTokens,
				fmt.Errorf("max_tokens must be at least 1"))
		}
	}
	// Zero would leave a chat step no round in which to call the model.
	if cfg.MaxToolIterations != nil && *cfg.MaxToolIterations < 1 {
		return nil, ir.NewValidationError("llm.max_tool_iterations", *cfg.MaxToolIterations,
			fmt.Errorf("max_tool_iterations must be at least 1"))
	}
	if err := validateAgentLLMLimits(cfg, canonicalDAGType(d.Type) == ir.TypeAgent); err != nil {
		return nil, err
	}
	if err := validateProviderOrder(cfg, models); err != nil {
		return nil, err
	}
	// The files a model reads belong with the prompt that asks about them.
	if !cfg.Files.IsZero() {
		return nil, ir.NewValidationError("llm.files", cfg.Files.Value(),
			fmt.Errorf("files is not valid in a DAG-level llm block; set it on a chat.completion step, under with"))
	}
	if cfg.MaxFileChars != nil {
		return nil, ir.NewValidationError("llm.max_file_chars", *cfg.MaxFileChars,
			fmt.Errorf("max_file_chars is not valid in a DAG-level llm block; set it on a chat.completion step, under with"))
	}
	if cfg.MCPServers != nil {
		return nil, ir.NewValidationError("llm.mcp_servers", nil, errMCPServersChatOnly)
	}
	// Every step would share them.
	if cfg.Chat != nil {
		return nil, ir.NewValidationError("llm.chat", *cfg.Chat,
			fmt.Errorf("chat is not valid in a DAG-level llm block; set it on a chat.completion step, under with"))
	}
	if cfg.AskUser != nil {
		return nil, ir.NewValidationError("llm.ask_user", *cfg.AskUser,
			fmt.Errorf("ask_user is not valid in a DAG-level llm block; set it on a chat.completion step, under with"))
	}
	if cfg.Conversation != nil {
		return nil, ir.NewValidationError("llm.conversation", nil, errChatCompletionConversation)
	}

	thinking, err := buildThinkingConfig(cfg.Thinking)
	if err != nil {
		return nil, err
	}

	tools, err := parseChatTools(cfg.DAGs, cfg.Tools, "llm")
	if err != nil {
		return nil, err
	}
	toolEntries, err := buildToolEntries(tools)
	if err != nil {
		return nil, err
	}
	skills, err := parseSkillEntries(ctx, cfg.Skills, "llm.skills")
	if err != nil {
		return nil, err
	}
	if err := validateToolLimits(cfg); err != nil {
		return nil, err
	}

	return &ir.LLMConfig{
		Provider:    cfg.Provider,
		Model:       modelString,
		Models:      models,
		Connection:  cfg.Connection,
		System:      cfg.System,
		Temperature: cfg.Temperature,
		MaxTokens:   cfg.MaxTokens,
		TopP:        cfg.TopP,
		BaseURL:     cfg.BaseURL,
		APIKeyName:  cfg.APIKeyName,
		Stream:      cfg.Stream,
		Thinking:    thinking,
		ToolEntries: toolEntries,
		Skills:      skills,
		WebSearch:   buildWebSearchConfig(cfg.WebSearch),

		ProviderOrder:         cfg.ProviderOrder,
		MaxTools:              cfg.MaxTools,
		ToolResultMaxBytes:    cfg.ToolResultMaxBytes,
		MaxToolIterations:     cfg.MaxToolIterations,
		MaxContextTokens:      cfg.MaxContextTokens,
		ObservationMaxBytes:   cfg.ObservationMaxBytes,
		ObservationKeepRecent: cfg.ObservationKeepRecent,
	}, nil
}

func buildRedis(_ buildContext, d *dag) (*ir.RedisConfig, error) {
	if d.Redis == nil {
		return nil, nil
	}

	return &ir.RedisConfig{
		URL:            d.Redis.URL,
		Host:           d.Redis.Host,
		Port:           d.Redis.Port,
		Password:       d.Redis.Password,
		Username:       d.Redis.Username,
		DB:             d.Redis.DB,
		TLS:            d.Redis.TLS,
		TLSSkipVerify:  d.Redis.TLSSkipVerify,
		Mode:           d.Redis.Mode,
		SentinelMaster: d.Redis.SentinelMaster,
		SentinelAddrs:  d.Redis.SentinelAddrs,
		ClusterAddrs:   d.Redis.ClusterAddrs,
		MaxRetries:     d.Redis.MaxRetries,
	}, nil
}

func buildHarnesses(_ buildContext, d *dag) (ir.HarnessDefinitions, error) {
	defs, err := parseHarnessDefinitions(d.Harnesses)
	if err != nil {
		return nil, err
	}
	return defs, nil
}

func parseHarnessDefinitions(raw map[string]any) (ir.HarnessDefinitions, error) {
	if raw == nil {
		return nil, nil
	}

	defs := make(ir.HarnessDefinitions, len(raw))
	for name, value := range raw {
		trimmedName := strings.TrimSpace(name)
		if trimmedName == "" {
			return nil, ir.NewValidationError("harnesses", name, fmt.Errorf("harness name is required"))
		}
		if value == nil {
			defs[trimmedName] = nil
			continue
		}

		specMap, ok := value.(map[string]any)
		if !ok {
			return nil, ir.NewValidationError(
				fmt.Sprintf("harnesses.%s", trimmedName),
				value,
				fmt.Errorf("harness definition must be an object or null"),
			)
		}

		def, err := parseHarnessDefinition(trimmedName, specMap)
		if err != nil {
			return nil, err
		}
		defs[trimmedName] = def
	}

	return defs, nil
}

// parseHarnessDefinition validates a named CLI or ACP harness and applies CLI defaults.
func parseHarnessDefinition(name string, raw map[string]any) (*ir.HarnessDefinition, error) {
	def := &ir.HarnessDefinition{
		PromptMode:     ir.HarnessPromptModeArg,
		PromptPosition: ir.HarnessPromptPositionBeforeFlags,
		FlagStyle:      ir.HarnessFlagStyleGNULong,
	}

	for key, value := range raw {
		switch key {
		case "binary":
			binary, ok := value.(string)
			if !ok {
				return nil, ir.NewValidationError(
					fmt.Sprintf("harnesses.%s.binary", name),
					value,
					fmt.Errorf("binary must be a string"),
				)
			}
			def.Binary = strings.TrimSpace(binary)

		case "transport", "url", "cwd", "ca_file":
			text, ok := value.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.%s", name, key), value, fmt.Errorf("%s must be a non-empty string", key))
			}
			switch key {
			case "transport":
				def.Transport = ir.HarnessTransport(text)
			case "url":
				def.URL = text
			case "cwd":
				def.Cwd = text
			case "ca_file":
				def.CAFile = text
			}
		case "bearer_subprotocol":
			enabled, ok := value.(bool)
			if !ok {
				return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.%s", name, key), value, fmt.Errorf("bearer_subprotocol must be a boolean"))
			}
			def.BearerSubprotocol = enabled
		case "headers":
			headers, err := harnessStringMap(value)
			if err != nil {
				return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.headers", name), value, fmt.Errorf("headers must map names to strings"))
			}
			def.Headers = headers
		case "protocol":
			protocol, ok := value.(string)
			if !ok || (ir.HarnessProtocol(protocol) != ir.HarnessProtocolCLI && ir.HarnessProtocol(protocol) != ir.HarnessProtocolACP) {
				return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.protocol", name), value, fmt.Errorf("protocol must be cli or acp"))
			}
			def.Protocol = ir.HarnessProtocol(protocol)
		case "prefix_args":
			prefixArgs, err := harnessStringSlice(value)
			if err != nil {
				return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.prefix_args", name), value, err)
			}
			def.PrefixArgs = prefixArgs
		case "prompt_mode":
			mode, ok := value.(string)
			if !ok {
				return nil, ir.NewValidationError(
					fmt.Sprintf("harnesses.%s.prompt_mode", name),
					value,
					fmt.Errorf("prompt_mode must be a string"),
				)
			}
			def.PromptMode = ir.HarnessPromptMode(strings.TrimSpace(mode))
		case "prompt_flag":
			promptFlag, ok := value.(string)
			if !ok {
				return nil, ir.NewValidationError(
					fmt.Sprintf("harnesses.%s.prompt_flag", name),
					value,
					fmt.Errorf("prompt_flag must be a string"),
				)
			}
			def.PromptFlag = strings.TrimSpace(promptFlag)
		case "prompt_position":
			position, ok := value.(string)
			if !ok {
				return nil, ir.NewValidationError(
					fmt.Sprintf("harnesses.%s.prompt_position", name),
					value,
					fmt.Errorf("prompt_position must be a string"),
				)
			}
			def.PromptPosition = ir.HarnessPromptPosition(strings.TrimSpace(position))
		case "flag_style":
			flagStyle, ok := value.(string)
			if !ok {
				return nil, ir.NewValidationError(
					fmt.Sprintf("harnesses.%s.flag_style", name),
					value,
					fmt.Errorf("flag_style must be a string"),
				)
			}
			def.FlagStyle = ir.HarnessFlagStyle(strings.TrimSpace(flagStyle))
		case "option_flags":
			optionFlags, err := harnessStringMap(value)
			if err != nil {
				return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.option_flags", name), value, err)
			}
			def.OptionFlags = optionFlags
		default:
			return nil, ir.NewValidationError(
				fmt.Sprintf("harnesses.%s.%s", name, key),
				value,
				fmt.Errorf("unknown harness definition key %q", key),
			)
		}
	}

	if def.IsRemote() {
		for _, key := range []string{"binary", "prefix_args", "option_flags", "flag_style"} {
			if _, exists := raw[key]; exists {
				return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.%s", name, key), raw[key], fmt.Errorf("%s is not supported with remote transport", key))
			}
		}
	} else {
		for _, key := range []string{"url", "headers", "cwd", "ca_file"} {
			if _, exists := raw[key]; exists {
				return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.%s", name, key), raw[key], fmt.Errorf("%s requires a remote transport", key))
			}
		}
	}

	if _, exists := raw["bearer_subprotocol"]; exists && def.Transport != ir.HarnessTransportWebSocket {
		return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.bearer_subprotocol", name), raw["bearer_subprotocol"], fmt.Errorf("bearer_subprotocol requires transport: websocket"))
	}
	if !def.IsRemote() && def.Binary == "" {
		return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.binary", name), raw["binary"], fmt.Errorf("binary is required"))
	}
	if err := def.ValidateConnection(); err != nil {
		return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s", name), nil, err)
	}

	if def.Protocol == ir.HarnessProtocolACP {
		for _, key := range []string{"prompt_mode", "prompt_flag", "prompt_position"} {
			if _, exists := raw[key]; exists {
				return nil, ir.NewValidationError(fmt.Sprintf("harnesses.%s.%s", name, key), raw[key], fmt.Errorf("ACP sends prompts over the protocol; %s is not supported", key))
			}
		}
	}

	switch def.PromptMode {
	case ir.HarnessPromptModeArg, ir.HarnessPromptModeFlag, ir.HarnessPromptModeStdin:
	default:
		return nil, ir.NewValidationError(
			fmt.Sprintf("harnesses.%s.prompt_mode", name),
			def.PromptMode,
			fmt.Errorf("prompt_mode must be one of: arg, flag, stdin"),
		)
	}

	switch def.PromptPosition {
	case ir.HarnessPromptPositionBeforeFlags, ir.HarnessPromptPositionAfterFlags:
	default:
		return nil, ir.NewValidationError(
			fmt.Sprintf("harnesses.%s.prompt_position", name),
			def.PromptPosition,
			fmt.Errorf("prompt_position must be one of: before_flags, after_flags"),
		)
	}

	switch def.FlagStyle {
	case ir.HarnessFlagStyleGNULong, ir.HarnessFlagStyleSingleDash:
	default:
		return nil, ir.NewValidationError(
			fmt.Sprintf("harnesses.%s.flag_style", name),
			def.FlagStyle,
			fmt.Errorf("flag_style must be one of: gnu_long, single_dash"),
		)
	}

	if def.PromptMode == ir.HarnessPromptModeFlag && def.PromptFlag == "" {
		return nil, ir.NewValidationError(
			fmt.Sprintf("harnesses.%s.prompt_flag", name),
			raw["prompt_flag"],
			fmt.Errorf("prompt_flag is required when prompt_mode is flag"),
		)
	}

	if def.PromptMode != ir.HarnessPromptModeFlag && def.PromptFlag != "" {
		return nil, ir.NewValidationError(
			fmt.Sprintf("harnesses.%s.prompt_flag", name),
			def.PromptFlag,
			fmt.Errorf("prompt_flag is only valid when prompt_mode is flag"),
		)
	}

	return def, nil
}

func harnessStringSlice(raw any) ([]string, error) {
	switch v := raw.(type) {
	case nil:
		return nil, nil
	case []string:
		return append([]string(nil), v...), nil
	case []any:
		values := make([]string, len(v))
		for i := range v {
			s, ok := v[i].(string)
			if !ok {
				return nil, fmt.Errorf("value at index %d must be a string", i)
			}
			values[i] = strings.TrimSpace(s)
		}
		return values, nil
	default:
		return nil, fmt.Errorf("must be an array of strings")
	}
}

func harnessStringMap(raw any) (map[string]string, error) {
	switch v := raw.(type) {
	case nil:
		return nil, nil
	case map[string]string:
		return maps.Clone(v), nil
	case map[string]any:
		values := make(map[string]string, len(v))
		for key, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("value for key %q must be a string", key)
			}
			values[key] = strings.TrimSpace(s)
		}
		return values, nil
	default:
		return nil, fmt.Errorf("must be an object with string values")
	}
}

func buildHarness(ctx buildContext, d *dag) (*ir.HarnessConfig, error) {
	if d.Harness == nil {
		return nil, nil
	}

	config := cloneMap(d.Harness)
	if _, ok := config["skills"]; ok {
		return nil, ir.NewValidationError("harness.skills", nil, fmt.Errorf("declare skills on each harness.run step with with.skills"))
	}
	if _, ok := config[ir.HarnessChatKey]; ok {
		return nil, ir.NewValidationError("harness."+ir.HarnessChatKey, nil, fmt.Errorf("chat is not valid in DAG-level harness defaults; set it on each chat step"))
	}
	if _, ok := config[ir.HarnessAskUserKey]; ok {
		return nil, ir.NewValidationError("harness."+ir.HarnessAskUserKey, nil, fmt.Errorf("ask_user is not valid in DAG-level harness defaults; set it on each step that asks"))
	}
	if _, ok := config[ir.HarnessConversationKey]; ok {
		return nil, ir.NewValidationError("harness."+ir.HarnessConversationKey, nil, fmt.Errorf("conversation is not valid in DAG-level harness defaults; set it on each step that continues the conversation"))
	}
	// ACP config option IDs belong to one agent, so no DAG-wide value fits every step.
	if _, ok := config["session_config"]; ok {
		return nil, ir.NewValidationError("harness.session_config", nil, fmt.Errorf("declare session_config on each harness.run step with with.session_config"))
	}
	if err := validateHarnessArgs("harness.", config); err != nil {
		return nil, err
	}
	fallbacks, err := extractHarnessFallback(config)
	if err != nil {
		return nil, ir.NewValidationError("harness", d.Harness, err)
	}
	for i, fallback := range fallbacks {
		for _, key := range []string{ir.HarnessChatKey, ir.HarnessAskUserKey, ir.HarnessConversationKey} {
			if _, ok := fallback[key]; ok {
				return nil, ir.NewValidationError(fmt.Sprintf("harness.fallback[%d].%s", i, key), nil,
					fmt.Errorf("declare %s on the step itself, not in harness defaults or a fallback entry", key))
			}
		}
	}

	if err := registry.ValidateExecutorConfig("harness", config); err != nil {
		return nil, ir.NewValidationError("harness", d.Harness, err)
	}
	defs, err := parseHarnessDefinitions(d.Harnesses)
	if err != nil {
		return nil, err
	}
	if ctx.baseDAG != nil && ctx.baseDAG.Harnesses != nil {
		effective := ctx.baseDAG.Clone()
		if defs != nil {
			if err := merge(effective, &ir.DAG{Harnesses: defs}); err != nil {
				return nil, err
			}
		}
		defs = effective.Harnesses
	}
	// The error names the key at fault; the value of a key, args included,
	// can hold a secret.
	if err := validateHarnessProviderConfig(defs, config); err != nil {
		return nil, ir.NewValidationError("harness", nil, err)
	}
	for i := range fallbacks {
		if err := registry.ValidateExecutorConfig("harness", fallbacks[i]); err != nil {
			return nil, ir.NewValidationError(fmt.Sprintf("harness.fallback[%d]", i), fallbacks[i], err)
		}
		if err := validateHarnessProviderConfig(defs, fallbacks[i]); err != nil {
			return nil, ir.NewValidationError(fmt.Sprintf("harness.fallback[%d]", i), nil, err)
		}
	}

	return &ir.HarnessConfig{
		Config:   config,
		Fallback: fallbacks,
	}, nil
}

func buildSecrets(_ buildContext, d *dag) ([]secretref.Ref, error) {
	if len(d.Secrets) == 0 {
		return nil, nil
	}
	return parseSecretRefs(d)
}

func buildTools(_ buildContext, d *dag) (*ir.ToolConfig, error) {
	if d.Tools == nil {
		return nil, nil
	}

	provider := strings.TrimSpace(d.Tools.Provider)
	if provider == "" {
		provider = "aqua"
	}
	if provider != "aqua" {
		return nil, fmt.Errorf("unsupported tools provider %q", provider)
	}
	if len(d.Tools.Packages) == 0 {
		return nil, fmt.Errorf("packages is required")
	}

	cfg := &ir.ToolConfig{
		Provider: provider,
		Packages: make([]ir.ToolPackage, 0, len(d.Tools.Packages)),
	}
	registry, err := buildToolRegistry(d.Tools.Registry)
	if err != nil {
		return nil, err
	}
	cfg.Registry = registry

	seenCommands := make(map[string]struct{})
	for i, pkg := range d.Tools.Packages {
		item, err := buildToolPackage(pkg, seenCommands)
		if err != nil {
			return nil, fmt.Errorf("packages[%d]: %w", i, err)
		}
		cfg.Packages = append(cfg.Packages, item)
	}
	return cfg, nil
}

func buildToolRegistry(registry *toolRegistry) (*ir.ToolRegistry, error) {
	if registry == nil {
		return nil, nil
	}

	name := strings.TrimSpace(registry.Name)
	typ := strings.TrimSpace(registry.Type)
	ref := strings.TrimSpace(registry.Ref)
	if typ == "" {
		typ = "standard"
	}
	if name == "" {
		if typ == "local" {
			name = "local"
		} else {
			name = "standard"
		}
	}

	switch typ {
	case "standard":
		// The ref stays empty when the DAG does not pin one; the installer
		// resolves the effective standard registry ref at install time.
		return &ir.ToolRegistry{
			Name: name,
			Type: typ,
			Ref:  ref,
		}, nil
	case "github_content":
		if ref == "" {
			return nil, fmt.Errorf("registry.ref is required")
		}
		repoOwner := strings.TrimSpace(registry.RepoOwner)
		repoName := strings.TrimSpace(registry.RepoName)
		path := strings.TrimSpace(registry.Path)
		if repoOwner == "" {
			return nil, fmt.Errorf("registry.repo_owner is required")
		}
		if repoName == "" {
			return nil, fmt.Errorf("registry.repo_name is required")
		}
		if path == "" {
			return nil, fmt.Errorf("registry.path is required")
		}
		return &ir.ToolRegistry{
			Name:      name,
			Type:      typ,
			RepoOwner: repoOwner,
			RepoName:  repoName,
			Ref:       ref,
			Path:      path,
		}, nil
	case "local":
		path := strings.TrimSpace(registry.Path)
		if err := ir.ValidateWorkerAbsPath(path); err != nil {
			return nil, fmt.Errorf("registry.path: %w", err)
		}
		return &ir.ToolRegistry{
			Name: name,
			Type: typ,
			Path: path,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported tools registry type %q", typ)
	}
}

func buildToolPackage(pkg toolPackage, seenCommands map[string]struct{}) (ir.ToolPackage, error) {
	name := strings.TrimSpace(pkg.Name)
	packageName := strings.TrimSpace(pkg.Package)
	version := strings.TrimSpace(pkg.Version)
	registry := strings.TrimSpace(pkg.Registry)
	if packageName == "" {
		return ir.ToolPackage{}, fmt.Errorf("package is required")
	}
	if version == "" {
		return ir.ToolPackage{}, fmt.Errorf("version is required")
	}
	if strings.EqualFold(version, "latest") {
		return ir.ToolPackage{}, fmt.Errorf("version must be pinned, got %q", version)
	}
	commands := make([]string, 0, len(pkg.Commands))
	for _, command := range pkg.Commands {
		command = strings.TrimSpace(command)
		if command == "" {
			return ir.ToolPackage{}, fmt.Errorf("commands cannot contain an empty value")
		}
		if !isToolCommandName(command) {
			return ir.ToolPackage{}, fmt.Errorf("command %q must be an executable name, not a path or shell fragment", command)
		}
		if _, ok := seenCommands[command]; ok {
			return ir.ToolPackage{}, fmt.Errorf("duplicate command %q", command)
		}
		seenCommands[command] = struct{}{}
		commands = append(commands, command)
	}
	if name == "" {
		name = toolPackageDisplayName(packageName, commands)
	}
	digest, err := normalizeToolDigest(pkg.Digest)
	if err != nil {
		return ir.ToolPackage{}, err
	}
	return ir.ToolPackage{
		Name:     name,
		Package:  packageName,
		Version:  version,
		Commands: commands,
		Registry: registry,
		Digest:   digest,
	}, nil
}

func normalizeToolDigest(digest string) (string, error) {
	digest = strings.ToLower(strings.TrimSpace(digest))
	if digest == "" {
		return "", nil
	}
	hex, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hex) != 64 {
		return "", fmt.Errorf(`digest must be "sha256:<64 hex>", got %q`, digest)
	}
	for _, r := range hex {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		default:
			return "", fmt.Errorf(`digest must be "sha256:<64 hex>", got %q`, digest)
		}
	}
	return digest, nil
}

func toolPackageDisplayName(packageName string, commands []string) string {
	if len(commands) != 0 {
		return commands[0]
	}
	if i := strings.LastIndex(packageName, "/"); i != -1 {
		return packageName[i+1:]
	}
	return packageName
}

func isToolCommandName(command string) bool {
	if command == "" {
		return false
	}
	for _, r := range command {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-' || r == '+':
		default:
			return false
		}
	}
	return true
}

func extractHarnessFallback(config map[string]any) ([]map[string]any, error) {
	raw, ok := config["fallback"]
	if !ok {
		return nil, nil
	}
	delete(config, "fallback")

	switch v := raw.(type) {
	case nil:
		return nil, nil
	case []map[string]any:
		return cloneMapSlice(v), nil
	case []any:
		fallbacks := make([]map[string]any, len(v))
		for i := range v {
			item, ok := v[i].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("harness: fallback[%d] must be an object", i)
			}
			fallbacks[i] = cloneMap(item)
		}
		return fallbacks, nil
	default:
		return nil, fmt.Errorf("harness: fallback must be an array of objects")
	}
}

func validateHarnessProviderConfig(defs ir.HarnessDefinitions, cfg map[string]any) error {
	if cfg == nil {
		return fmt.Errorf("harness: config is required")
	}
	if _, exists := cfg["binary"]; exists {
		return fmt.Errorf("harness: config.binary is not supported; define a named harness under top-level harnesses and reference it via config.provider")
	}
	if _, exists := cfg["prompt_args"]; exists {
		return fmt.Errorf("harness: config.prompt_args is not supported; define a named harness under top-level harnesses and reference it via config.provider")
	}

	providerName, _ := cfg["provider"].(string)
	if strings.TrimSpace(providerName) == "" {
		return fmt.Errorf("harness: config.provider is required")
	}
	if strings.Contains(providerName, "${") {
		return nil
	}
	provider := agentcli.Resolve(providerName, defs)
	if provider.Definition == nil && provider.CLI == nil {
		known := append(agentcli.Names(), sortedKeys(defs)...)
		return suggest(fmt.Errorf("unknown provider %q", providerName), providerName, known)
	}
	return provider.ArgsError(cfg)
}

func buildDotenv(_ buildContext, d *dag) ([]string, error) {
	if d.Dotenv.IsZero() {
		return []string{".env"}, nil
	}
	return d.Dotenv.Values(), nil
}

func composeSteps(inherited, current []ir.Step) []ir.Step {
	if current == nil {
		return inherited
	}
	return current
}

// composeHandlerOn merges the handlers of a DAG over those of its base config.
// hasCommand reports whether the DAG says what a handler runs, and setsWait
// whether it sets a field of the wait on it.
func composeHandlerOn(inherited, current ir.HandlerOn, hasCommand, setsWait func(ir.HandlerType) bool) (ir.HandlerOn, error) {
	dest := &ir.DAG{
		HandlerOn: cloneHandlerOn(inherited),
	}
	src := &ir.DAG{
		HandlerOn: current,
	}
	if err := merge(dest, src); err != nil {
		return inherited, err
	}
	// Unlike an omitted key, an explicitly empty skills or mcp_servers list
	// clears the inherited one. Preserve this distinction across zero-value
	// merges.
	for _, handler := range []struct {
		name                           ir.HandlerType
		inherited, authored, effective *ir.Step
	}{
		{ir.HandlerOnInit, inherited.Init, current.Init, dest.HandlerOn.Init},
		{ir.HandlerOnFailure, inherited.Failure, current.Failure, dest.HandlerOn.Failure},
		{ir.HandlerOnSuccess, inherited.Success, current.Success, dest.HandlerOn.Success},
		{ir.HandlerOnAbort, inherited.Abort, current.Abort, dest.HandlerOn.Abort},
		{ir.HandlerOnExit, inherited.Exit, current.Exit, dest.HandlerOn.Exit},
		{ir.HandlerOnWait, inherited.Wait, current.Wait, dest.HandlerOn.Wait},
	} {
		authored, effective := handler.authored, handler.effective
		if authored == nil || effective == nil {
			continue
		}
		// An identity, false included, stays with the command it was written
		// for.
		if authored.Identities != nil || hasCommand(handler.name) {
			effective.Identities = authored.Identities
		}
		// So does a wait, which replaces the inherited one as a whole, none
		// included. A handler that sets neither keeps the inherited wait, and
		// otherwise its own from defaults.
		switch {
		case hasCommand(handler.name) || setsWait(handler.name):
			effective.WaitFor = authored.WaitFor
		case handler.inherited != nil && handler.inherited.WaitFor != nil:
			effective.WaitFor = handler.inherited.WaitFor
		}
		// A handler of another action, agent.run included, which compiles
		// to harness, names none of the skills of an inherited harness.run
		// handler.
		if authored.ExecutorConfig.Type != "harness" || authored.AgentRun != nil {
			if authored.ExecutorConfig.Type != "" {
				effective.HarnessSkills = nil
			}
			continue
		}
		if authored.HarnessMCPServers != nil && len(authored.HarnessMCPServers) == 0 {
			effective.HarnessMCPServers = authored.HarnessMCPServers
		}
		raw, ok := authored.ExecutorConfig.Config["skills"]
		if !ok {
			continue
		}
		// The list replaces the inherited one, skill names included.
		effective.HarnessSkills = authored.HarnessSkills
		skills, err := ir.ParseHarnessSkills(raw)
		if err == nil && len(skills) == 0 {
			effective.ExecutorConfig.Config = cloneMap(effective.ExecutorConfig.Config)
			effective.ExecutorConfig.Config["skills"] = raw
		}
	}
	return dest.HandlerOn, nil
}

func cloneHandlerOn(handlerOn ir.HandlerOn) ir.HandlerOn {
	return ir.HandlerOn{
		Init:    cloneStepPointer(handlerOn.Init),
		Failure: cloneStepPointer(handlerOn.Failure),
		Success: cloneStepPointer(handlerOn.Success),
		Abort:   cloneStepPointer(handlerOn.Abort),
		Exit:    cloneStepPointer(handlerOn.Exit),
		Wait:    cloneStepPointer(handlerOn.Wait),
	}
}

func cloneStepPointer(step *ir.Step) *ir.Step {
	if step == nil {
		return nil
	}
	cloned := *step
	// A merge into the clone writes into its wait, so the clone gets its own.
	if step.WaitFor != nil {
		wait := *step.WaitFor
		wait.Conditions = slices.Clone(wait.Conditions)
		cloned.WaitFor = &wait
	}
	return &cloned
}

// buildStepDefaults merges the DAG's step defaults over those inherited from
// base config.
func buildStepDefaults(ctx buildContext, d *dag) (*defaults, error) {
	localDefs, err := decodeDefaults(d.Defaults)
	if err != nil {
		return nil, err
	}
	return mergeDefaults(ctx.baseDefaults, localDefs, d.defaultsRaw), nil
}

// buildHandlers builds the handler_on steps of d with defs applied.
func buildHandlers(ctx buildContext, d *dag, result *ir.DAG, defs *defaults) (ir.HandlerOn, error) {
	buildCtx := stepBuildContext{buildContext: ctx, dag: result, handler: true}
	var handlerOn ir.HandlerOn
	var err error

	// buildHandler is a helper that builds a single handler step.
	buildHandler := func(s *step, name ir.HandlerType) (*ir.Step, error) {
		if s == nil {
			return nil, nil
		}
		rawHandler := d.rawHandler(name)
		location := builtStepLocation(rawHandler, 0, name.String())
		if err := validateHarnessPromptCommand(buildCtx, rawHandler); err != nil {
			return nil, locateStep(location, "handlers", rawHandler, err)
		}
		handler, err := buildStepFromSpec(buildCtx, 0, s, rawHandler, map[string]struct{}{}, defs, name.String())
		if err != nil {
			return nil, locateStep(location, "handlers", rawHandler, err)
		}
		if handler.HumanTask != nil {
			return nil, fmt.Errorf("action human.task cannot be used in handler_on.%s", handlerFieldName(name))
		}
		if found, ok := conversationStepIn(*handler); ok {
			return nil, fmt.Errorf("%s cannot be used in handler_on.%s", conversationSteps(found), handlerFieldName(name))
		}
		return handler, nil
	}

	if handlerOn.Init, err = buildHandler(d.HandlerOn.Init, ir.HandlerOnInit); err != nil {
		return handlerOn, err
	}
	if handlerOn.Exit, err = buildHandler(d.HandlerOn.Exit, ir.HandlerOnExit); err != nil {
		return handlerOn, err
	}
	if handlerOn.Success, err = buildHandler(d.HandlerOn.Success, ir.HandlerOnSuccess); err != nil {
		return handlerOn, err
	}
	if handlerOn.Failure, err = buildHandler(d.HandlerOn.Failure, ir.HandlerOnFailure); err != nil {
		return handlerOn, err
	}

	if handlerOn.Abort, err = buildHandler(d.HandlerOn.Abort, ir.HandlerOnAbort); err != nil {
		return handlerOn, err
	}

	if handlerOn.Wait, err = buildHandler(d.HandlerOn.Wait, ir.HandlerOnWait); err != nil {
		return handlerOn, err
	}

	return handlerOn, nil
}

func buildSMTPConfig(_ buildContext, d *dag) (*ir.SMTPConfig, error) {
	if d.SMTP.IsZero() {
		return nil, nil
	}

	if d.SMTP.Connection != "" {
		return buildSMTPConnection(d.SMTP)
	}
	if d.SMTP.OAuth != nil {
		if strings.TrimSpace(d.SMTP.Password) != "" {
			return nil, errors.New("smtp password and oauth are mutually exclusive")
		}
		if strings.TrimSpace(d.SMTP.Username) == "" {
			return nil, errors.New("smtp username is required with oauth")
		}
		if err := oauthconfig.ValidateStructure(d.SMTP.OAuth); err != nil {
			return nil, err
		}
	}

	return &ir.SMTPConfig{
		Host:     d.SMTP.Host,
		Port:     d.SMTP.Port.String(),
		Username: d.SMTP.Username,
		Password: d.SMTP.Password,
		OAuth:    d.SMTP.OAuth,
	}, nil
}

// buildSMTPConnection builds an smtp that signs in with a connection's
// token. Its host must be one of the connection's bound hosts, and a port
// left out is the submission port.
func buildSMTPConnection(cfg smtpConfig) (*ir.SMTPConfig, error) {
	switch {
	case cfg.Password != "" || cfg.OAuth != nil:
		return nil, errors.New("smtp connection cannot be combined with password or oauth")
	case strings.TrimSpace(cfg.Host) == "":
		return nil, errors.New("smtp host is required with connection")
	case strings.TrimSpace(cfg.Username) == "":
		return nil, errors.New("smtp username is required with connection")
	}
	if err := validateLiteralName(cfg.Connection); err != nil {
		return nil, fmt.Errorf("smtp connection %w", err)
	}
	port := cfg.Port.String()
	if port == "" {
		port = mailDefaultPorts["smtp"][ir.MailSecurityStartTLS]
	}
	return &ir.SMTPConfig{Host: cfg.Host, Port: port, Username: cfg.Username, Connection: cfg.Connection}, nil
}

func buildErrMailConfig(_ buildContext, d *dag) (*ir.MailConfig, error) {
	return buildMailConfigInternal(d.ErrorMail)
}

func buildInfoMailConfig(_ buildContext, d *dag) (*ir.MailConfig, error) {
	return buildMailConfigInternal(d.InfoMail)
}

func buildWaitMailConfig(_ buildContext, d *dag) (*ir.MailConfig, error) {
	return buildMailConfigInternal(d.WaitMail)
}

func buildPreconditions(ctx buildContext, d *dag) ([]*ir.Condition, error) {
	return parsePrecondition(ctx, d.Preconditions)
}

func buildOTel(_ buildContext, d *dag) (*ir.OTelConfig, error) {
	if d.OTel == nil {
		return nil, nil
	}

	switch v := d.OTel.(type) {
	case map[string]any:
		config := &ir.OTelConfig{}

		if enabled, ok := v["enabled"].(bool); ok {
			config.Enabled = enabled
		}
		if endpoint, ok := v["endpoint"].(string); ok {
			config.Endpoint = endpoint
		}
		if headers, ok := v["headers"].(map[string]any); ok {
			config.Headers = make(map[string]string)
			for key, val := range headers {
				if strVal, ok := val.(string); ok {
					config.Headers[key] = strVal
				}
			}
		}
		if insecure, ok := v["insecure"].(bool); ok {
			config.Insecure = insecure
		}
		if timeout, ok := v["timeout"].(string); ok {
			duration, err := time.ParseDuration(timeout)
			if err != nil {
				return nil, ir.NewValidationError("otel.timeout", timeout, err)
			}
			config.Timeout = duration
		}
		if resource, ok := v["resource"].(map[string]any); ok {
			config.Resource = resource
		}

		return config, nil

	default:
		return nil, ir.NewValidationError("otel", v, fmt.Errorf("otel must be a map"))
	}
}

// buildSteps builds the steps of d, in array or map syntax, with defs applied.
func buildSteps(ctx buildContext, d *dag, result *ir.DAG, defs *defaults) ([]ir.Step, error) {
	buildCtx := stepBuildContext{buildContext: ctx, dag: result}
	names := make(map[string]struct{})

	switch v := d.Steps.(type) {
	case nil:
		return nil, nil

	case []any:
		steps, err := buildStepsFromArray(buildCtx, ctx, v, result, names, defs)
		if err != nil {
			return nil, err
		}
		return finishBuiltSteps(steps)

	case map[string]any:
		steps, err := buildStepsFromMap(buildCtx, v, result, names, defs)
		if err != nil {
			return nil, err
		}
		return finishBuiltSteps(steps)

	default:
		return nil, ir.NewValidationError("steps", v, ErrStepsMustBeArrayOrMap)
	}
}

// validateBuiltStepForDAG applies the post-build rules a step must satisfy
// whichever syntax declared it.
func validateBuiltStepForDAG(result *ir.DAG, st *ir.Step) error {
	if err := validateNoDependsForChainType(result, st); err != nil {
		return err
	}
	return validateNoRouterForChainType(result, st)
}

// finishBuiltSteps applies the transformations that close out a step list.
func finishBuiltSteps(steps []ir.Step) ([]ir.Step, error) {
	// Resolve router targets and order each target after its routers.
	if err := transformRouterSteps(steps); err != nil {
		return nil, err
	}
	return steps, nil
}

// buildStepsFromArray builds the array syntax, in which each entry is either a
// single step or a nested array whose steps share the previous entry as their
// chain dependency.
func buildStepsFromArray(
	buildCtx stepBuildContext,
	ctx buildContext,
	entries []any,
	result *ir.DAG,
	names map[string]struct{},
	defs *defaults,
) ([]ir.Step, error) {
	var builtSteps []*ir.Step
	var prevSteps []*ir.Step

	for i, raw := range normalizeStepData(ctx, entries) {
		group, err := stepGroupFromRaw(ctx, raw)
		if err != nil {
			return nil, err
		}

		var current []*ir.Step
		for _, item := range group {
			st, err := buildStepFromRaw(buildCtx, i, item, names, defs)
			if err != nil {
				return nil, locateStep(stepLocation(item, i), "steps", item, err)
			}
			if err := validateBuiltStepForDAG(result, st); err != nil {
				return nil, err
			}

			injectChainDependencies(result, prevSteps, st)
			builtSteps = append(builtSteps, st)
			current = append(current, st)
		}
		prevSteps = current
	}

	var steps []ir.Step
	for _, st := range builtSteps {
		steps = append(steps, *st)
	}
	return steps, nil
}

// stepGroupFromRaw returns the raw steps declared at one position of the steps
// array. A nested array yields every step it declares.
func stepGroupFromRaw(ctx buildContext, raw any) ([]map[string]any, error) {
	switch v := raw.(type) {
	case map[string]any:
		return []map[string]any{v}, nil

	case []any:
		nested := normalizeStepData(ctx, v)
		group := make([]map[string]any, 0, len(nested))
		for _, item := range nested {
			step, ok := item.(map[string]any)
			if !ok {
				return nil, ir.NewValidationError("steps", raw, ErrInvalidStepData)
			}
			group = append(group, step)
		}
		return group, nil

	default:
		return nil, ir.NewValidationError("steps", raw, ErrInvalidStepData)
	}
}

// buildStepsFromMap builds the map syntax, in which each key names its step.
func buildStepsFromMap(
	buildCtx stepBuildContext,
	entries map[string]any,
	result *ir.DAG,
	names map[string]struct{},
	defs *defaults,
) ([]ir.Step, error) {
	stepsMap := make(map[string]step)
	md, _ := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		ErrorUnused: true,
		Result:      &stepsMap,
		DecodeHook:  typedUnionDecodeHook(),
	})
	if err := md.Decode(entries); err != nil {
		if errs := unknownFields(err, reflect.TypeFor[map[string]step](), mapStepLocation); errs != nil {
			return nil, locatedErrors("steps", entries, errs)
		}
		return nil, ir.NewValidationError("steps", entries, err)
	}

	var steps []ir.Step
	for name, st := range stepsMap {
		rawStep, _ := entries[name].(map[string]any)
		location := builtStepLocation(rawStep, 0, name)
		if err := validateHarnessPromptCommand(buildCtx, rawStep); err != nil {
			return nil, locateStep(location, "steps", rawStep, err)
		}
		builtStep, err := buildStepFromSpec(buildCtx, 0, &st, rawStep, names, defs, name)
		if err != nil {
			return nil, locateStep(location, "steps", rawStep, err)
		}
		if err := validateBuiltStepForDAG(result, builtStep); err != nil {
			return nil, err
		}

		steps = append(steps, *builtStep)
	}

	// Sort steps by name for deterministic output when built from a map.
	// Go map iteration is non-deterministic, which causes the SSE watcher's
	// JSON hash to change on every poll, triggering unnecessary broadcasts.
	slices.SortFunc(steps, func(a, b ir.Step) int {
		return strings.Compare(a.Name, b.Name)
	})
	return steps, nil
}

// buildMailConfigInternal builds a ir.MailConfig from the mail configuration.
func buildMailConfigInternal(def mailConfig) (*ir.MailConfig, error) {
	if def.IsZero() {
		return nil, nil
	}

	// StringOrArray already parsed during YAML unmarshal
	rawAddresses := def.To.Values()

	// Trim whitespace and filter out empty entries
	var toAddresses []string
	for _, addr := range rawAddresses {
		trimmed := strings.TrimSpace(addr)
		if trimmed != "" {
			toAddresses = append(toAddresses, trimmed)
		}
	}

	return &ir.MailConfig{
		From:       strings.TrimSpace(def.From),
		To:         toAddresses,
		Prefix:     strings.TrimSpace(def.Prefix),
		AttachLogs: def.AttachLogs,
	}, nil
}

// validateNoDependsForChainType ensures that steps in chain type DAGs do not have explicit depends.
// Chain type DAGs should have fully automatic sequential execution with no manual dependency control.
func validateNoDependsForChainType(dag *ir.DAG, step *ir.Step) error {
	if dag.Type != ir.TypeChain {
		return nil
	}
	if len(step.Depends) > 0 || step.ExplicitlyNoDeps {
		return ir.NewValidationError("depends", step.Depends,
			fmt.Errorf("step '%s': %w", step.Name, ir.ErrDependsNotAllowedInChainType))
	}
	return nil
}

// validateNoRouterForChainType returns an error if a router step is used in chain mode
func validateNoRouterForChainType(dag *ir.DAG, step *ir.Step) error {
	if dag.Type != ir.TypeChain {
		return nil
	}
	if step.Router != nil {
		return ir.NewValidationError("type", step.Name,
			fmt.Errorf("step '%s': router steps require type 'graph'; change DAG type from 'chain' to 'graph' to use router steps", step.Name))
	}
	return nil
}

// transformRouterSteps resolves the targets of router steps. A route names
// its target by step name or id, and each target is rewritten to the step
// name. Each target depends on its routers, which decide when it runs
// (Spec 040). It modifies the steps slice in place.
func transformRouterSteps(steps []ir.Step) error {
	// Index steps by name and id; pointers let targets be modified in place.
	stepIndex := make(map[string]*ir.Step)
	for i := range steps {
		stepIndex[steps[i].Name] = &steps[i]
		if steps[i].ID != "" {
			stepIndex[steps[i].ID] = &steps[i]
		}
	}

	for i := range steps {
		if steps[i].Router == nil {
			continue
		}

		routerName := steps[i].Name
		for _, route := range steps[i].Router.Routes {
			for j, ref := range route.Targets {
				target, ok := stepIndex[ref]
				if !ok {
					return unknownStepRef("routes", ref, steps, func(name string) bool { return name != routerName },
						fmt.Errorf("router %q references non-existent step %q", routerName, ref))
				}
				route.Targets[j] = target.Name
				if !slices.Contains(target.Depends, routerName) {
					target.Depends = append(target.Depends, routerName)
				}
			}
		}
	}

	return nil
}
