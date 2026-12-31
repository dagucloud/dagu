// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"runtime/debug"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v3/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
)

// ErrExecutableMissing marks a launch that failed because the executable does
// not exist, such as when the binary of a running process was deleted.
var ErrExecutableMissing = errors.New("executable does not exist")

// CommandError wraps a command execution error with captured output.
// It preserves the original error for unwrapping (e.g., for exit code extraction).
type CommandError struct {
	Err    error
	Stdout string
	Stderr string
}

func (e *CommandError) Error() string {
	parts := []string{fmt.Sprintf("command failed: %v", e.Err)}
	if e.Stdout != "" {
		parts = append(parts, fmt.Sprintf("stdout: %s", e.Stdout))
	}
	if e.Stderr != "" {
		parts = append(parts, fmt.Sprintf("stderr: %s", e.Stderr))
	}
	return strings.Join(parts, "\n")
}

func (e *CommandError) Unwrap() error {
	return e.Err
}

// cappedBuffer is a buffer that keeps only the last maxSize bytes.
// This prevents memory exhaustion from verbose command output.
type cappedBuffer struct {
	data    []byte
	maxSize int
}

const defaultMaxBufferSize = 64 * 1024 // 64KB

func newCappedBuffer(maxSize int) *cappedBuffer {
	return &cappedBuffer{
		data:    make([]byte, 0, maxSize),
		maxSize: maxSize,
	}
}

func (b *cappedBuffer) Write(p []byte) (n int, err error) {
	n = len(p)
	if len(p) >= b.maxSize {
		// If input is larger than max, keep only the last maxSize bytes
		b.data = append(b.data[:0], p[len(p)-b.maxSize:]...)
		return n, nil
	}
	// Append and trim to maxSize
	b.data = append(b.data, p...)
	if len(b.data) > b.maxSize {
		b.data = b.data[len(b.data)-b.maxSize:]
	}
	return n, nil
}

func (b *cappedBuffer) String() string {
	return string(b.data)
}

// SubCmdBuilder centralizes CLI command argument construction.
type SubCmdBuilder struct {
	executable string
	configFile string
	baseEnv    config.BaseEnv
	// homeEnv is the DAGU_HOME entry of the base environment, if any. A
	// --dagu-home flag sets it there and not in the process environment.
	homeEnv string
	// namespace, when set, is passed to each command as --namespace.
	namespace string
}

// NewSubCmdBuilder returns a new SubCmdBuilder initialized from cfg.
// It sets Executable to cfg.Paths.Executable, ConfigFile to cfg.Paths.ConfigFileUsed,
// and base environment to cfg.Core.BaseEnv. Its commands address the
// default namespace until ForNamespace names another.
func NewSubCmdBuilder(cfg *config.Config) *SubCmdBuilder {
	return &SubCmdBuilder{
		executable: cfg.Paths.Executable,
		configFile: cfg.Paths.ConfigFileUsed,
		baseEnv:    cfg.Core.BaseEnv,
		homeEnv:    envEntry(cfg.Core.BaseEnv.AsSlice(), daguHomeEnvKey),
		// A child must not address a namespace by its working directory.
		namespace: namespace.DefaultName,
	}
}

// ForNamespace returns a copy of b whose commands address the named namespace
// with --namespace, whatever the child's working directory or environment.
func (b *SubCmdBuilder) ForNamespace(name string) *SubCmdBuilder {
	clone := *b
	clone.namespace = name
	return &clone
}

// namespaceArgs returns the --namespace argument of the builder's namespace.
func (b *SubCmdBuilder) namespaceArgs() []string {
	if b.namespace == "" {
		return nil
	}
	return []string{namespaceFlagPrefix + b.namespace}
}

// ExecutableMissing reports whether the executable the built commands run
// does not exist.
func (b *SubCmdBuilder) ExecutableMissing() bool {
	return executableMissing(b.executable)
}

const (
	daguHomeEnvKey      = "DAGU_HOME"
	namespaceFlagPrefix = "--namespace="
)

// runPlacedEnv keeps a launched run on this host, so a run its caller placed
// is not dispatched again. An older binary ignores it.
var runPlacedEnv = runenv.EnvKeyRunPlaced + "=1"

// envEntry returns the last KEY=value entry of env for key, or "".
func envEntry(env []string, key string) string {
	prefix := key + "="
	entry := ""
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			entry = e
		}
	}
	return entry
}

func (b *SubCmdBuilder) filteredEnv(extra ...string) []string {
	env := b.baseEnv.AsSlice()
	if len(env) == 0 {
		env = os.Environ()
	}
	env = filterExecutionEnv(env)
	env = append(env, extra...)
	return env
}

// parentEnv is the process environment for commands that run a DAG, with
// the DAGU_HOME of the configuration so that the child uses the same home.
func (b *SubCmdBuilder) parentEnv(extra ...string) []string {
	env := filterExecutionEnv(os.Environ())
	if b.homeEnv != "" {
		env = slices.DeleteFunc(env, func(e string) bool {
			return strings.HasPrefix(e, daguHomeEnvKey+"=")
		})
		env = append(env, b.homeEnv)
	}
	env = append(env, extra...)
	return env
}

func filterExecutionEnv(env []string) []string {
	filtered := env[:0]
	for _, entry := range env {
		if strings.HasPrefix(entry, runenv.EnvKeyQueueDispatchRetry+"=") ||
			strings.HasPrefix(entry, runenv.EnvKeyRunPlaced+"=") ||
			strings.HasPrefix(entry, runenv.EnvKeyDAGDefinitionID+"=") ||
			strings.HasPrefix(entry, runenv.EnvKeyParallelItem+"=") {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// Start creates a start command spec. The command runs the run on this
// host: the caller has already decided that it does not go to the
// coordinator.
func (b *SubCmdBuilder) Start(dag *ir.DAG, opts StartOptions) CmdSpec {
	args := []string{"start"}

	if opts.Params != "" {
		args = append(args, "--params-stdin")
	}
	if opts.Quiet {
		args = append(args, "-q")
	}

	if opts.DAGRunID != "" {
		args = append(args, fmt.Sprintf("--run-id=%s", opts.DAGRunID))
	}
	if opts.NameOverride != "" {
		args = append(args, fmt.Sprintf("--name=%s", opts.NameOverride))
	}
	if opts.FromRunID != "" {
		args = append(args, fmt.Sprintf("--from-run-id=%s", opts.FromRunID))
	}
	if opts.SourceFile != nil {
		args = append(args, fmt.Sprintf("--source-file=%s", *opts.SourceFile))
	}
	args = append(args, entryFileArgs(dag)...)
	if opts.TriggerType != "" {
		args = append(args, fmt.Sprintf("--trigger-type=%s", opts.TriggerType))
	}
	if opts.TriggerActor != "" {
		args = append(args, fmt.Sprintf("--trigger-actor=%s", opts.TriggerActor))
	}
	if labels := effectiveLabels(opts.Labels, opts.Tags); labels != "" {
		args = append(args, fmt.Sprintf("--labels=%s", labels))
	}
	if opts.ScheduleTime != "" {
		args = append(args, fmt.Sprintf("--schedule-time=%s", opts.ScheduleTime))
	}
	if opts.ProfileName != "" {
		args = append(args, fmt.Sprintf("--profile=%s", opts.ProfileName))
	}
	if opts.NoReuse {
		args = append(args, "--no-reuse")
	}
	args = append(args, workerLabelArgs(opts.WorkerSelector)...)
	args = append(args, nodeArgs(opts.TargetNodes)...)
	args = append(args, b.namespaceArgs()...)
	if b.configFile != "" {
		args = append(args, "--config", b.configFile)
	}
	target := dag.Location
	if opts.Target != "" {
		target = opts.Target
	}
	args = append(args, target)

	return CmdSpec{
		Executable:      b.executable,
		Args:            args,
		Params:          opts.Params,
		Env:             b.parentEnv(append(definitionIDEnv(opts.DefinitionID), runPlacedEnv)...),
		BuildEnv:        append([]string{}, dag.Env...),
		RuntimeResolved: dag.RuntimeResolved,
	}
}

// Enqueue creates an enqueue command spec.
func (b *SubCmdBuilder) Enqueue(dag *ir.DAG, opts EnqueueOptions) CmdSpec {
	args := []string{"enqueue"}

	if opts.Params != "" {
		args = append(args, "--params-stdin")
	}
	if opts.Quiet {
		args = append(args, "-q")
	}
	if opts.DAGRunID != "" {
		args = append(args, fmt.Sprintf("--run-id=%s", opts.DAGRunID))
	}
	if opts.NameOverride != "" {
		args = append(args, fmt.Sprintf("--name=%s", opts.NameOverride))
	}
	args = append(args, b.namespaceArgs()...)
	if b.configFile != "" {
		args = append(args, "--config", b.configFile)
	}
	if opts.Queue != "" {
		args = append(args, "--queue", opts.Queue)
	}
	if opts.SourceFile != nil {
		args = append(args, fmt.Sprintf("--source-file=%s", *opts.SourceFile))
	}
	args = append(args, entryFileArgs(dag)...)
	if opts.TriggerType != "" {
		args = append(args, fmt.Sprintf("--trigger-type=%s", opts.TriggerType))
	}
	if opts.TriggerActor != "" {
		args = append(args, fmt.Sprintf("--trigger-actor=%s", opts.TriggerActor))
	}
	if labels := effectiveLabels(opts.Labels, opts.Tags); labels != "" {
		args = append(args, fmt.Sprintf("--labels=%s", labels))
	}
	if opts.ScheduleTime != "" {
		args = append(args, fmt.Sprintf("--schedule-time=%s", opts.ScheduleTime))
	}
	if opts.ProfileName != "" {
		args = append(args, fmt.Sprintf("--profile=%s", opts.ProfileName))
	}
	if opts.NoReuse {
		args = append(args, "--no-reuse")
	}
	args = append(args, workerLabelArgs(opts.WorkerSelector)...)
	args = append(args, nodeArgs(opts.TargetNodes)...)
	args = append(args, dag.Location)

	return CmdSpec{
		Executable:      b.executable,
		Args:            args,
		Params:          opts.Params,
		Env:             b.filteredEnv(definitionIDEnv(opts.DefinitionID)...),
		BuildEnv:        append([]string{}, dag.Env...),
		RuntimeResolved: dag.RuntimeResolved,
		Stdout:          os.Stdout,
		Stderr:          os.Stderr,
	}
}

// Dequeue creates a dequeue command spec.
func (b *SubCmdBuilder) Dequeue(dag *ir.DAG, dagRun ir.DAGRunRef) CmdSpec {
	queueName := dag.ProcGroup()
	args := []string{"dequeue", queueName, fmt.Sprintf("--dag-run=%s", dagRun.String())}

	args = append(args, b.namespaceArgs()...)
	if b.configFile != "" {
		args = append(args, "--config", b.configFile)
	}

	return CmdSpec{
		Executable: b.executable,
		Args:       args,
		Env:        b.filteredEnv(),
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
	}
}

// Restart creates a restart command spec.
func (b *SubCmdBuilder) Restart(dag *ir.DAG, opts RestartOptions) CmdSpec {
	args := []string{"restart"}

	if opts.Quiet {
		args = append(args, "-q")
	}
	if opts.ScheduleTime != "" {
		args = append(args, fmt.Sprintf("--schedule-time=%s", opts.ScheduleTime))
	}
	args = append(args, b.namespaceArgs()...)
	if b.configFile != "" {
		args = append(args, "--config", b.configFile)
	}
	args = append(args, dag.Location)

	return CmdSpec{
		Executable:      b.executable,
		Args:            args,
		Env:             b.parentEnv(definitionIDEnv(opts.DefinitionID)...),
		BuildEnv:        append([]string{}, dag.Env...),
		RuntimeResolved: dag.RuntimeResolved,
	}
}

// Retry creates a retry command spec. The command runs the retry on this
// host, as Start does.
func (b *SubCmdBuilder) Retry(dag *ir.DAG, opts RetryOptions) CmdSpec {
	args := []string{"retry", fmt.Sprintf("--run-id=%s", opts.DAGRunID), "-q"}

	if opts.Step != "" {
		args = append(args, fmt.Sprintf("--step=%s", opts.Step))
	}
	if opts.IncludeDownstream && opts.Step != "" {
		args = append(args, "--downstream")
	}
	if opts.BypassPreconditions && opts.Step != "" {
		args = append(args, "--bypass-preconditions")
	}
	if !opts.Root.Zero() {
		args = append(args, fmt.Sprintf("--root=%s", opts.Root.String()))
	}
	if opts.TriggerActor != "" {
		args = append(args, fmt.Sprintf("--trigger-actor=%s", opts.TriggerActor))
	}
	if path := opts.RetryPath.Encode(); path != "" {
		args = append(args, "--retry-path="+path)
	}

	args = append(args, b.namespaceArgs()...)
	if b.configFile != "" {
		args = append(args, "--config", b.configFile)
	}
	target := dag.Name
	if opts.Target != "" {
		target = opts.Target
	}
	args = append(args, target)

	spec := CmdSpec{
		Executable:      b.executable,
		Args:            args,
		Env:             b.parentEnv(runPlacedEnv),
		BuildEnv:        append([]string{}, dag.Env...),
		RuntimeResolved: dag.RuntimeResolved,
	}
	if opts.QueueDispatch {
		spec.Env = append(spec.Env, runenv.EnvKeyQueueDispatchRetry+"=1")
	}
	return spec
}

// MaxParamsSize is the most bytes of params a started or enqueued run takes.
const MaxParamsSize = 1 << 20

// CmdSpec describes a command to be executed with all its configuration.
type CmdSpec struct {
	Executable string
	Args       []string
	// Params are the run's params, passed on the command's standard input
	// so their size is not bound by the platform's command-line limit.
	Params          string
	Env             []string
	BuildEnv        []string
	RuntimeResolved bool
	Stdout          io.Writer
	Stderr          io.Writer
	// OnExit, when set, runs once after the command exits, with the result
	// of waiting for it. The command counts as running, for the Idle of its
	// ProcessRegistry and for StopRuns, until OnExit returns. It does not run
	// for a command that fails to start.
	OnExit func(error)
}

// StartOptions contains options for initiating a dag-run.
type StartOptions struct {
	Params   string // Parameters to pass to the DAG
	Quiet    bool   // Whether to run in quiet mode
	DAGRunID string // ID for the dag-run

	NameOverride string  // Optional DAG name override
	FromRunID    string  // Historic dag-run ID to use as a template
	Target       string  // Optional CLI argument override (DAG name or file path)
	SourceFile   *string // Optional source provenance override, including an explicit empty value
	TriggerType  string  // How this DAG run was initiated (scheduler, manual, webhook, subdag)
	TriggerActor string  // Attributable actor that initiated the DAG run
	Labels       string  // Additional labels (comma-separated)
	Tags         string  // Deprecated: use Labels.
	ScheduleTime string  // RFC 3339 timestamp of when this run was scheduled
	ProfileName  string  // Runtime profile name
	DefinitionID string  // Stable DAG definition identity
	NoReuse      bool    // Disable build materialization reuse
	// WorkerSelector replaces the DAG's worker_selector for this run.
	WorkerSelector map[string]string
	// TargetNodes narrows the run's steps with nodes (RFC 013).
	TargetNodes []string
}

// EnqueueOptions contains options for enqueuing a dag-run.
type EnqueueOptions struct {
	Params       string // Parameters to pass to the DAG
	Quiet        bool   // Whether to run in quiet mode
	DAGRunID     string // ID for the dag-run
	Queue        string // Queue name to enqueue to
	NameOverride string // Optional DAG name override
	TriggerType  string // How this DAG run was initiated (scheduler, manual, webhook, subdag)
	TriggerActor string // Attributable actor that initiated the DAG run
	Labels       string // Additional labels (comma-separated)
	Tags         string // Deprecated: use Labels.
	ScheduleTime string // RFC 3339 timestamp of when this run was scheduled
	ProfileName  string // Runtime profile name
	DefinitionID string // Stable DAG definition identity
	NoReuse      bool   // Disable build materialization reuse
	// SourceFile overrides the source file of the DAG, also with an empty value.
	SourceFile *string
	// WorkerSelector replaces the DAG's worker_selector for this run.
	WorkerSelector map[string]string
	// TargetNodes narrows the run's steps with nodes (RFC 013).
	TargetNodes []string
}

// entryFileArgs names the DAG of a file that the command is given by where the
// file's links lead.
func entryFileArgs(dag *ir.DAG) []string {
	if dag.IdentityFile == "" {
		return nil
	}
	return []string{"--entry-file=" + dag.IdentityFile}
}

// workerLabelArgs renders a per-run worker selector as repeatable
// --worker-label flags, in key order so a spec is the same for the same input.
func workerLabelArgs(selector map[string]string) []string {
	args := make([]string, 0, len(selector))
	for _, key := range slices.Sorted(maps.Keys(selector)) {
		args = append(args, fmt.Sprintf("--worker-label=%s=%s", key, selector[key]))
	}
	return args
}

// nodeArgs renders a run's node list as repeatable --node flags.
func nodeArgs(names []string) []string {
	args := make([]string, 0, len(names))
	for _, name := range names {
		args = append(args, "--node="+name)
	}
	return args
}

func definitionIDEnv(id string) []string {
	if id == "" {
		return nil
	}
	return []string{runenv.EnvKeyDAGDefinitionID + "=" + id}
}

// RetryOptions contains options for retrying a dag-run.
type RetryOptions struct {
	DAGRunID          string
	Step              string
	IncludeDownstream bool
	// BypassPreconditions skips step precondition evaluation for retried steps.
	BypassPreconditions bool
	Root                ir.DAGRunRef
	RetryPath           dagrun.RetryPath
	TriggerActor        string
	QueueDispatch       bool
	// Target names the DAG in place of its name, such as the file of a
	// library DAG, whose runs are found through the file.
	Target string
}

// RestartOptions contains options for restarting a dag-run.
type RestartOptions struct {
	Quiet        bool   // Whether to run in quiet mode
	ScheduleTime string // RFC 3339 timestamp of when this run was scheduled
	DefinitionID string // Stable DAG definition identity
}

// Run executes the command and waits for it to complete.
// If the command fails and output was captured, it is included in the error for debugging.
// Uses capped buffers to prevent memory exhaustion from verbose command output.
func Run(ctx context.Context, spec CmdSpec) error {
	stdout := newCappedBuffer(defaultMaxBufferSize)
	stderr := newCappedBuffer(defaultMaxBufferSize)

	cmd, cleanup, err := newCommand(ctx, spec, true)
	if err != nil {
		return err
	}
	defer cleanupTransport(cleanup)
	cmd.Stdout = io.MultiWriter(stdout, fileOrDefault(spec.Stdout, os.Stdout))
	cmd.Stderr = io.MultiWriter(stderr, fileOrDefault(spec.Stderr, os.Stderr))

	wait, err := startTracked(ctx, cmd)
	if err != nil {
		return buildCommandError(markMissingExecutable(cmd, err), stdout, stderr)
	}
	if err := wait(spec.OnExit); err != nil {
		return buildCommandError(err, stdout, stderr)
	}
	return nil
}

// markMissingExecutable marks a start failure of cmd with ErrExecutableMissing
// when its executable does not exist.
func markMissingExecutable(cmd *exec.Cmd, err error) error {
	if executableMissing(cmd.Path) {
		return fmt.Errorf("%w: %w", ErrExecutableMissing, err)
	}
	return err
}

// executableMissing reports whether nothing exists at path and nothing is
// found for it the way a command looks it up, through PATH for a bare name
// or PATHEXT on Windows.
func executableMissing(path string) bool {
	if path == "" {
		return false
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	_, err := exec.LookPath(path)
	return err != nil
}

// buildCommandError constructs an error that includes captured output for debugging.
// It preserves the original error for unwrapping (e.g., for exit code extraction via errors.As).
func buildCommandError(err error, stdout, stderr *cappedBuffer) error {
	return &CommandError{
		Err:    err,
		Stdout: strings.TrimSpace(strings.ToValidUTF8(stdout.String(), string(utf8.RuneError))),
		Stderr: strings.TrimSpace(strings.ToValidUTF8(stderr.String(), string(utf8.RuneError))),
	}
}

// fileOrDefault returns the file if non-nil, otherwise returns the default.
func fileOrDefault(writer io.Writer, defaultWriter io.Writer) io.Writer {
	if writer != nil {
		return writer
	}
	return defaultWriter
}

func effectiveLabels(labels, tags string) string {
	if labels != "" {
		return labels
	}
	return tags
}

// StartResult describes an asynchronously started subprocess.
type StartResult struct {
	PID          int
	PIDStartedAt int64
	Done         <-chan error
}

// Start executes the command without waiting for it to complete.
func Start(ctx context.Context, spec CmdSpec) error {
	_, err := StartProcess(ctx, spec)
	return err
}

// StartProcess executes the command without waiting for it to complete and
// returns the started process identity plus an eventual completion signal.
func StartProcess(ctx context.Context, spec CmdSpec) (*StartResult, error) {
	cmd, cleanup, err := newCommand(ctx, spec, false)
	if err != nil {
		return nil, err
	}
	wait, err := startTracked(ctx, cmd)
	if err != nil {
		cleanupTransport(cleanup)
		return nil, fmt.Errorf("failed to start command: %w", markMissingExecutable(cmd, err))
	}

	pid := cmd.Process.Pid
	startedAt, _ := procutil.StartTime(pid)
	done := make(chan error, 1)
	go execWithRecovery(ctx, func() {
		defer close(done)
		defer cleanupTransport(cleanup)
		done <- wait(spec.OnExit)
	})

	return &StartResult{
		PID:          pid,
		PIDStartedAt: startedAt,
		Done:         done,
	}, nil
}

// newCommand creates an exec.Cmd from the spec with proper configuration.
// nolint:gosec
func newCommand(ctx context.Context, spec CmdSpec, withContext bool) (*exec.Cmd, func() error, error) {
	var cmd *exec.Cmd
	if withContext {
		cmd = exec.CommandContext(ctx, spec.Executable, spec.Args...)
		if ProcessRegistryFrom(ctx) != nil {
			// Registered runs stop through signal propagation so they can
			// finish cleanup and persist their terminal status.
			cmd.Cancel = nil
		}
	} else {
		cmd = exec.Command(spec.Executable, spec.Args...)
	}

	cmdutil.SetupCommand(cmd)
	launchOutsideService(cmd)
	launchOutsideJobs(cmd)
	if spec.Params != "" {
		cmd.Stdin = strings.NewReader(spec.Params)
	}
	var env []string
	if spec.Env != nil {
		env = append([]string{}, spec.Env...)
	}
	extraEnv, cleanup, err := buildenv.Prepare(buildenv.NewSnapshot(spec.BuildEnv, spec.RuntimeResolved))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to prepare presolved build env transport: %w", err)
	}
	if len(extraEnv) > 0 {
		env = append(env, extraEnv...)
		// The command claims the transport file from the process it regards
		// as its parent.
		if parent := serviceParentPID(); parent != 0 {
			env = append(env, buildenv.StandInParentEnv(parent))
		}
	}
	cmd.Env = withLocalCoordinator(withCoordinator(withRunProfile(env)))
	passRunBinaryLease(cmd)
	stdout, stderr := defaultOutput()
	cmd.Stdout = fileOrDefault(spec.Stdout, stdout)
	cmd.Stderr = fileOrDefault(spec.Stderr, stderr)

	return cmd, cleanup, nil
}

func cleanupTransport(cleanup func() error) {
	if cleanup == nil {
		return
	}
	_ = cleanup()
}

// execWithRecovery executes a function with panic recovery and detailed error reporting
// It captures stack traces and provides structured error information for debugging
func execWithRecovery(ctx context.Context, fn func()) {
	defer func() {
		if panicObj := recover(); panicObj != nil {
			stack := debug.Stack()

			// Convert panic object to error
			var err error
			switch v := panicObj.(type) {
			case error:
				err = v
			case string:
				err = fmt.Errorf("panic: %s", v)
			default:
				err = fmt.Errorf("panic: %v", v)
			}

			// Log with structured information
			logger.Error(ctx, "Recovered from panic",
				slog.String("err", err.Error()),
				slog.String("errType", fmt.Sprintf("%T", panicObj)),
				slog.String("stackTrace", string(stack)),
			)
		}
	}()

	// Execute the function
	fn()
}
