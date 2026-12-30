// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// commandLineFlag defines a CLI flag with its configuration options.
type commandLineFlag struct {
	name          string
	shorthand     string
	defaultValue  string
	usage         string
	required      bool
	isBool        bool
	isStringArray bool // Repeatable flag; each occurrence adds one value
	hidden        bool
	bindViper     bool
	viperKey      string // Custom viper key (if different from kebab-to-camel name)
}

// Base flags included in all commands
var (
	configFlag = commandLineFlag{
		name:      "config",
		shorthand: "c",
		usage:     "Path to the configuration file (default: $HOME/.config/dagu/config.yaml)",
		bindViper: true,
	}

	daguHomeFlag = commandLineFlag{
		name:  "dagu-home",
		usage: "Override DAGU_HOME for this command",
	}

	quietFlag = commandLineFlag{
		name:      "quiet",
		shorthand: "q",
		usage:     "Suppress output during dag-run",
		isBool:    true,
	}

	cpuProfileFlag = commandLineFlag{
		name:   "cpu-profile",
		usage:  "Enable CPU profiling (saves to cpu.pprof)",
		isBool: true,
	}

	showUnresolvedFlag = commandLineFlag{
		name:   "show-unresolved",
		usage:  "Also report references whose value only exists during a run",
		isBool: true,
	}

	noReuseFlag = commandLineFlag{
		name:   "no-reuse",
		usage:  "Recompute build steps instead of reusing prior materializations",
		isBool: true,
	}

	dryFormatFlag = commandLineFlag{
		name:         "format",
		shorthand:    "f",
		defaultValue: "text",
		usage:        "Output format for dry-run checks: text (default) or json",
	}
)

// Server and directory flags
var (
	dagsFlag = commandLineFlag{
		name:      "dags",
		shorthand: "d",
		usage:     "Directory containing DAG files (default: $HOME/.config/dagu/dags)",
		bindViper: true,
	}

	namespacesDirFlag = commandLineFlag{
		name:      "namespaces-dir",
		usage:     "Directory containing the DAG directories of namespaces (default: $HOME/.config/dagu/namespaces)",
		bindViper: true,
		viperKey:  "paths.namespaces_dir",
	}

	// legacyNamespacesDirFlag is the old name of --namespaces-dir, read in
	// its place until v3.1.
	legacyNamespacesDirFlag = commandLineFlag{
		name:      "projects-dir",
		usage:     "Deprecated: use --namespaces-dir",
		bindViper: true,
		viperKey:  "paths.projects_dir",
		hidden:    true,
	}

	hostFlag = commandLineFlag{
		name:         "host",
		shorthand:    "s",
		defaultValue: "localhost",
		usage:        "Server hostname or IP address (default: localhost)",
		bindViper:    true,
	}

	portFlag = commandLineFlag{
		name:         "port",
		shorthand:    "p",
		defaultValue: "8080",
		usage:        "Server port number (default: 8080)",
		bindViper:    true,
	}
)

// DAG execution flags
var (
	paramsFlag = commandLineFlag{
		name:      "params",
		shorthand: "p",
		usage:     "Parameters to pass to the dag-run (overrides DAG defaults; supports positional values and key=value pairs, e.g., P1=foo P2=bar)",
	}

	paramsStdinFlag = commandLineFlag{
		name:   "params-stdin",
		usage:  "Read run parameters from piped or redirected stdin (up to 1 MiB; -- and --params take precedence)",
		isBool: true,
	}

	nameFlag = commandLineFlag{
		name:      "name",
		shorthand: "N",
		usage:     "Override the DAG name (default: name from DAG definition or filename)",
	}

	queueFlag = commandLineFlag{
		name:      "queue",
		shorthand: "u",
		usage:     "Override the DAG-level queue definition",
	}

	labelsFlag = commandLineFlag{
		name:  "labels",
		usage: "Additional labels (comma-separated key=value or key-only, e.g., team=data,env=prod)",
	}

	tagsFlag = commandLineFlag{
		name:  "tags",
		usage: "Deprecated alias for --labels",
	}

	defaultWorkingDirFlag = commandLineFlag{
		name:  "default-working-dir",
		usage: "Default working directory for DAGs without explicit workingDir",
	}

	profileFlag = commandLineFlag{
		name:  "profile",
		usage: "Runtime profile to inject into the DAG run",
	}
)

// DAG run ID flags for different commands
var (
	dagRunIDFlag = commandLineFlag{
		name:      "run-id",
		shorthand: "r",
		usage:     "Unique dag-run ID for starting a new dag-run",
	}

	dagRunIDFlagRetry = commandLineFlag{
		name:      "run-id",
		shorthand: "r",
		usage:     "Unique dag-run ID to retry a dag-run",
		required:  true,
	}

	dagRunIDFlagStop = commandLineFlag{
		name:      "run-id",
		shorthand: "r",
		usage:     "dag-run ID for stopping a dag-run",
	}

	dagRunIDFlagRestart = commandLineFlag{
		name:      "run-id",
		shorthand: "r",
		usage:     "dag-run ID for restarting a dag-run",
	}

	dagRunIDFlagStatus = commandLineFlag{
		name:      "run-id",
		shorthand: "r",
		usage:     "dag-run ID for checking the status of a dag-run",
	}

	subDAGRunIDFlagStatus = commandLineFlag{
		name:      "sub-run-id",
		shorthand: "s",
		usage:     "Sub dag-run ID for checking the status of a nested dag-run (requires --run-id)",
	}

	statusFormatFlag = commandLineFlag{
		name:         "format",
		shorthand:    "f",
		defaultValue: "text",
		usage:        "Output format: text (default) or json",
	}

	dagRunFlagDequeue = commandLineFlag{
		name:      "dag-run",
		shorthand: "d",
		usage:     "<DAG-name>:<run-id> to dequeue a dag-run",
	}

	stepNameForRetry = commandLineFlag{
		name:  "step",
		usage: "Retry only the specified step (optional)",
	}

	downstreamForRetry = commandLineFlag{
		name:   "downstream",
		usage:  "Also retry reachable downstream steps (requires --step)",
		isBool: true,
	}

	bypassPreconditionsFlag = commandLineFlag{
		name:   "bypass-preconditions",
		usage:  "Skip step precondition evaluation for retried steps (requires --step)",
		isBool: true,
	}

	recursiveOutputFlag = commandLineFlag{
		name:   "recursive-output",
		usage:  "Expand sub-DAG runs in the status tree, showing each child's steps and output",
		isBool: true,
	}

	retryPathFlag = commandLineFlag{
		name:   "retry-path",
		usage:  "Internal persisted child DAG retry path",
		hidden: true,
	}
)

// Sub DAG run flags
var (
	rootDAGRunFlag = commandLineFlag{
		name:   "root",
		usage:  "[only for sub dag-runs] reference for the root dag-run",
		hidden: true,
	}

	parentDAGRunFlag = commandLineFlag{
		name:   "parent",
		usage:  "[only for sub dag-runs] reference for the parent dag-run",
		hidden: true,
	}
)

// Coordinator flags
var (
	coordinatorHostFlag = commandLineFlag{
		name:         "coordinator.host",
		shorthand:    "H",
		defaultValue: "127.0.0.1",
		usage:        "Coordinator gRPC server host (default: 127.0.0.1)",
		bindViper:    true,
	}

	coordinatorPortFlag = commandLineFlag{
		name:         "coordinator.port",
		shorthand:    "P",
		defaultValue: "50055",
		usage:        "Coordinator gRPC server port (default: 50055)",
		bindViper:    true,
	}

	coordinatorHealthPortFlag = commandLineFlag{
		name:         "coordinator.health-port",
		defaultValue: "8091",
		usage:        "Coordinator HTTP health check server port (default: 8091, 0 disables)",
		bindViper:    true,
		viperKey:     "coordinator.health_port",
	}

	coordinatorAdvertiseFlag = commandLineFlag{
		name:      "coordinator.advertise",
		shorthand: "A",
		usage:     "Address to advertise in service registry (default: auto-detected hostname)",
		bindViper: true,
	}
)

// Worker flags
var (
	workerIDFlag = commandLineFlag{
		name:      "worker.id",
		shorthand: "w",
		usage:     "Worker instance ID (default: hostname@PID)",
		bindViper: true,
	}

	workerMaxActiveRunsFlag = commandLineFlag{
		name:         "worker.max-active-runs",
		shorthand:    "m",
		defaultValue: "100",
		usage:        "Maximum number of active runs (default: 100)",
		bindViper:    true,
		viperKey:     "worker.max_active_runs",
	}

	workerLabelsFlag = commandLineFlag{
		name:      "worker.labels",
		shorthand: "l",
		usage:     "Worker labels for capability matching (format: key1=value1,key2=value2); keys and values are lowercased",
		bindViper: true,
	}

	workerHealthPortFlag = commandLineFlag{
		name:         "worker.health-port",
		defaultValue: "8092",
		usage:        "Worker HTTP health check server port (default: 8092, 0 disables)",
		bindViper:    true,
		viperKey:     "worker.health_port",
	}

	workerShutdownTimeoutFlag = commandLineFlag{
		name:      "worker.shutdown-timeout",
		usage:     "How long a stopping worker drains running DAG runs before it cancels them (default: 60s, 0 waits without a bound)",
		bindViper: true,
		viperKey:  "worker.shutdown_timeout",
	}

	workerCheckFlag = commandLineFlag{
		name:   "check",
		usage:  "Check the connection to each coordinator and exit, without taking tasks",
		isBool: true,
	}

	workerCoordinatorsFlag = commandLineFlag{
		name:      "worker.coordinators",
		usage:     "Required coordinator addresses (format: host1:port1,host2:port2)",
		bindViper: true,
	}

	workerInviteFlag = commandLineFlag{
		name:      "worker.invite",
		usage:     "Invite that lets the worker join its coordinators over built-in TLS (create one with dagu worker invite)",
		bindViper: true,
	}
)

// Peer TLS flags
var (
	peerInsecureFlag = commandLineFlag{
		name:      "peer.insecure",
		usage:     "Calls to a coordinator: true h2c; false TLS only; unset TLS when peer TLS files are set or the coordinator's CA is known, else h2c",
		isBool:    true,
		bindViper: true,
	}

	peerCertFileFlag = commandLineFlag{
		name:      "peer.cert-file",
		usage:     "Path to TLS certificate file for mutual TLS",
		bindViper: true,
		viperKey:  "peer.cert_file",
	}

	peerKeyFileFlag = commandLineFlag{
		name:      "peer.key-file",
		usage:     "Path to TLS key file for mutual TLS",
		bindViper: true,
		viperKey:  "peer.key_file",
	}

	peerClientCAFileFlag = commandLineFlag{
		name:      "peer.client-ca-file",
		usage:     "Path to CA certificate file for server verification",
		bindViper: true,
		viperKey:  "peer.client_ca_file",
	}

	peerSkipTLSVerifyFlag = commandLineFlag{
		name:      "peer.skip-tls-verify",
		usage:     "Skip TLS certificate verification (insecure)",
		isBool:    true,
		bindViper: true,
		viperKey:  "peer.skip_tls_verify",
	}

	peerCACertFileFlag = commandLineFlag{
		name:      "peer.ca-cert-file",
		usage:     "Path to the peer CA certificate",
		bindViper: true,
		viperKey:  "peer.ca_cert_file",
	}

	peerCAKeyFileFlag = commandLineFlag{
		name:      "peer.ca-key-file",
		usage:     "Path to the private key of --peer.ca-cert-file",
		bindViper: true,
		viperKey:  "peer.ca_key_file",
	}
)

// Cleanup and utility flags
var (
	retentionDaysFlag = commandLineFlag{
		name:         "retention-days",
		defaultValue: "0",
		usage:        "Number of days to retain history (0 = delete all, except active runs)",
	}

	dryRunFlag = commandLineFlag{
		name:   "dry-run",
		usage:  "Preview what would be deleted without actually deleting",
		isBool: true,
	}

	yesFlag = commandLineFlag{
		name:      "yes",
		shorthand: "y",
		usage:     "Skip confirmation prompt",
		isBool:    true,
	}

	lsNextFlag = commandLineFlag{
		name:      "next",
		shorthand: "n",
		usage:     "Show next scheduled run time",
		isBool:    true,
	}

	lsLocalTimeFlag = commandLineFlag{
		name:   "local-time",
		usage:  "Show next scheduled run time in the configured timezone instead of UTC",
		isBool: true,
	}

	lsLastFlag = commandLineFlag{
		name:      "last",
		shorthand: "l",
		usage:     "Show last run status and time",
		isBool:    true,
	}

	lsHistoryFlag = commandLineFlag{
		name:      "history",
		shorthand: "H",
		usage:     "Show a compact recent-history summary",
		isBool:    true,
	}

	lsSortLastFlag = commandLineFlag{
		name:      "sort-last",
		shorthand: "t",
		usage:     "Sort by last run time, newest first",
		isBool:    true,
	}

	lsReverseFlag = commandLineFlag{
		name:      "reverse",
		shorthand: "r",
		usage:     "Reverse sort order",
		isBool:    true,
	}

	rmHistoryFlag = commandLineFlag{
		name:      "history",
		shorthand: "H",
		usage:     "Delete DAG run history",
		isBool:    true,
	}

	rmDefinitionFlag = commandLineFlag{
		name:      "definition",
		shorthand: "d",
		usage:     "Delete the DAG YAML definition",
		isBool:    true,
	}

	rmOlderThanFlag = commandLineFlag{
		name:      "older-than",
		shorthand: "t",
		usage:     "With --history: delete runs older than duration (e.g. 10d, 24h, 1w). Omitted = delete all history",
	}

	rmForceFlag = commandLineFlag{
		name:      "force",
		shorthand: "f",
		usage:     "Skip confirmation prompt",
		isBool:    true,
	}

	pruneArtifactsOlderThanFlag = commandLineFlag{
		name:         "older-than",
		shorthand:    "t",
		defaultValue: "24h",
		usage:        "Only remove artifact entries older than duration (e.g. 10d, 24h, 1w). A minimum of 1h is enforced",
	}

	pruneArtifactsRootFlag = commandLineFlag{
		name:  "root",
		usage: "Artifact root to prune (default: configured paths.artifact_dir), such as a previous <data_dir>/artifacts or a DAG's artifacts.dir. Roots holding run history or logs are refused",
	}

	psDAGFlag = commandLineFlag{
		name:      "dag",
		shorthand: "d",
		usage:     "Filter by DAG name",
	}

	psRunIDFlag = commandLineFlag{
		name:      "run-id",
		shorthand: "r",
		usage:     "Filter by run ID (partial match supported)",
	}

	psFormatFlag = commandLineFlag{
		name:         "format",
		shorthand:    "f",
		defaultValue: "table",
		usage:        "Output format: table or json (default: table)",
	}
)

// Tunnel flags
var (
	tunnelFlag = commandLineFlag{
		name:      "tunnel",
		shorthand: "t",
		usage:     "Enable tunnel mode for remote access",
		isBool:    true,
		bindViper: true,
		viperKey:  "tunnel.enabled",
	}

	tunnelTokenFlag = commandLineFlag{
		name:      "tunnel-token",
		usage:     "Tailscale auth key for headless authentication",
		bindViper: true,
		viperKey:  "tunnel.token",
	}

	tunnelFunnelFlag = commandLineFlag{
		name:      "tunnel-funnel",
		usage:     "Enable Tailscale Funnel for public internet access (requires Tailscale provider)",
		isBool:    true,
		bindViper: true,
		viperKey:  "tunnel.tailscale.funnel",
	}

	tunnelHTTPSFlag = commandLineFlag{
		name:      "tunnel-https",
		usage:     "Use HTTPS for Tailscale (requires enabling HTTPS in Tailscale admin panel)",
		isBool:    true,
		bindViper: true,
		viperKey:  "tunnel.tailscale.https",
	}
)

// History command flags
var (
	historyFromFlag = commandLineFlag{
		name:  "from",
		usage: "Start date/time for filtering runs in UTC (format: 2006-01-02 or 2006-01-02T15:04:05Z)",
	}

	historyToFlag = commandLineFlag{
		name:  "to",
		usage: "End date/time for filtering runs in UTC (format: 2006-01-02 or 2006-01-02T15:04:05Z)",
	}

	historyLastFlag = commandLineFlag{
		name:  "last",
		usage: "Relative time period (examples: 7d, 24h, 1w, 30d). Cannot be combined with --from or --to",
	}

	historyStatusFlag = commandLineFlag{
		name:  "status",
		usage: "Filter by execution status; accepts a single value or comma-separated values (running, succeeded, failed, aborted, queued, waiting, rejected, not_started, partially_succeeded)",
	}

	historyRunIDFlag = commandLineFlag{
		name:  "run-id",
		usage: "Filter by run ID (supports partial match)",
	}

	historyLabelsFlag = commandLineFlag{
		name:  "labels",
		usage: "Filter by DAG labels, comma-separated with AND logic: key, key=value, globs with * and ?, and ! to negate (e.g., 'env=prod,!canary')",
	}

	historyTagsFlag = commandLineFlag{
		name:  "tags",
		usage: "Deprecated alias for --labels",
	}

	historyFormatFlag = commandLineFlag{
		name:         "format",
		shorthand:    "f",
		defaultValue: "table",
		usage:        "Output format: table, json, or csv (default: table)",
	}

	historyLimitFlag = commandLineFlag{
		name:         "limit",
		shorthand:    "l",
		defaultValue: "100",
		usage:        "Maximum number of results to display (default: 100, max: 1000)",
	}
)

// baseFlags are included in every command.
var baseFlags = []commandLineFlag{configFlag, daguHomeFlag, quietFlag, cpuProfileFlag, namespaceFlag, legacyNamespaceFlag}

// initFlags registers CLI flags on the provided Cobra command.
// Base flags (config, dagu-home, quiet, cpu-profile, namespace) are always
// included.
func initFlags(cmd *cobra.Command, additionalFlags ...commandLineFlag) {
	allFlags := append(baseFlags, additionalFlags...)

	for _, flag := range allFlags {
		registerFlag(cmd, flag)
	}
	if refusesNamespaceFlag(cmd.Name()) {
		_ = cmd.Flags().MarkHidden(namespaceFlag.name)
	}
}

// registerFlag adds a single flag to the command and marks it required if needed.
func registerFlag(cmd *cobra.Command, flag commandLineFlag) {
	if flag.isBool {
		cmd.Flags().BoolP(flag.name, flag.shorthand, false, flag.usage)
	} else if flag.isStringArray {
		cmd.Flags().StringArrayP(flag.name, flag.shorthand, nil, flag.usage)
	} else {
		cmd.Flags().StringP(flag.name, flag.shorthand, flag.defaultValue, flag.usage)
	}

	if flag.required {
		_ = cmd.MarkFlagRequired(flag.name)
	}
	if flag.hidden {
		_ = cmd.Flags().MarkHidden(flag.name)
	}
}

// bindFlags binds command-line flags to Viper for configuration lookup.
// Only flags with bindViper=true are bound.
func bindFlags(v *viper.Viper, cmd *cobra.Command, additionalFlags ...commandLineFlag) {
	allFlags := append([]commandLineFlag{configFlag}, additionalFlags...)

	for _, flag := range allFlags {
		if !flag.bindViper {
			continue
		}

		_ = v.BindPFlag(flag.configKey(), cmd.Flags().Lookup(flag.name))
	}
}

// setFlags returns, by config key, the bound flags set on the command line,
// such as "--coordinator.host" for "coordinator.host".
func setFlags(cmd *cobra.Command, flags []commandLineFlag) map[string]string {
	set := make(map[string]string)
	for _, flag := range flags {
		if flag.bindViper && cmd.Flags().Changed(flag.name) {
			set[flag.configKey()] = "--" + flag.name
		}
	}
	return set
}

// configKey returns the config key a bound flag sets.
func (f commandLineFlag) configKey() string {
	if f.viperKey != "" {
		return f.viperKey
	}
	return stringutil.KebabToCamel(f.name)
}
