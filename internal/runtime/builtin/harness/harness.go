// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/opencodehost"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	dockerexec "github.com/dagucloud/dagu/v2/internal/runtime/builtin/docker"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/modelusage"
	"github.com/dagucloud/dagu/v2/internal/runtime/resourcelimit"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
	"github.com/goccy/go-yaml"
	dockerclient "github.com/moby/moby/client"
)

var _ executor.Executor = (*harnessExecutor)(nil)
var _ executor.Stopper = (*harnessExecutor)(nil)
var _ executor.ExitCoder = (*harnessExecutor)(nil)
var _ executor.ChatMessageHandler = (*harnessExecutor)(nil)
var _ executor.AgentSessionHandler = (*harnessExecutor)(nil)
var _ executor.ProgressCallbackAware = (*harnessExecutor)(nil)
var _ executor.NodeStatusDeterminer = (*harnessExecutor)(nil)
var _ executor.PushBackAware = (*harnessExecutor)(nil)
var _ executor.PushBackPreviousStdoutAware = (*harnessExecutor)(nil)
var _ executor.RepeatCheckAware = (*harnessExecutor)(nil)
var _ executor.SecretMaskerAware = (*harnessExecutor)(nil)

const failedStdoutTailLimit = 1024

type providerConfig struct {
	name       string
	provider   *providerDescriptor
	definition *ir.HarnessDefinition
	flags      map[string]any
	managed    bool
	required   bool
	modeReason string
	skillAgent string
	// connection is the model connection of an attempt of a CLI with an
	// adapter, or "".
	connection string
}

type containerRunResult struct {
	exitCode int
	err      error
}

type harnessExecutor struct {
	mu                     sync.Mutex
	process                *cmdutil.ManagedProcess
	skillCancel            context.CancelFunc
	gatewayCancel          context.CancelFunc
	acpCancel              context.CancelFunc
	acpClient              *acpHarnessClient
	acpStopCode            int
	managedCancel          context.CancelFunc
	stopRequested          bool
	stdout                 io.Writer
	stderr                 io.Writer
	exitCode               int
	stderrTail             *executor.TailWriter
	step                   ir.Step
	configs                []providerConfig
	skills                 []ir.HarnessSkill
	prompt                 string
	script                 string // piped to stdin if present
	workDir                string
	contextMessages        []ir.LLMMessage
	savedMessages          []ir.LLMMessage
	pushBackInputs         map[string]string
	pushBackIteration      int
	pushBackPreviousStdout string
	repeatCheck            *executor.RepeatCheck
	agentSession           *ir.AgentSession
	progressCallback       func()
	maskSecrets            func(values ...string)
	managedHost            opencodehost.Config
	promptSubmitted        bool
	determinedStatus       ir.NodeStatus
	hasDeterminedStatus    bool
	// reconcileInterval and jobGracePeriod replace managedReconcileInterval
	// and managedJobGracePeriod when set.
	reconcileInterval time.Duration
	jobGracePeriod    time.Duration
	// mcpSession is the MCP gateway policy of the latest attempt, whose
	// holds of a 429 the next attempt keeps.
	mcpSession *agenttools.MCPSession

	// container-run state (SDK path); set under mu while a containerized step runs
	containerClient *dockerexec.Client
	containerCancel context.CancelFunc

	// shared-container exec state; set while running in the DAG-level container
	sharedContainerCancel context.CancelFunc
}

func (e *harnessExecutor) ExitCode() int {
	return e.exitCode
}

func (e *harnessExecutor) SetStdout(out io.Writer) {
	e.stdout = out
}

func (e *harnessExecutor) SetStderr(out io.Writer) {
	e.stderr = out
}

func (e *harnessExecutor) SetContext(msgs []ir.LLMMessage) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.contextMessages = append([]ir.LLMMessage(nil), msgs...)
}

func (e *harnessExecutor) GetMessages() []ir.LLMMessage {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.savedMessages == nil {
		return append([]ir.LLMMessage(nil), e.contextMessages...)
	}
	return append([]ir.LLMMessage(nil), e.savedMessages...)
}

func (e *harnessExecutor) SetAgentSession(session *ir.AgentSession) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.agentSession = ir.CloneAgentSession(session)
}

func (e *harnessExecutor) GetAgentSession() *ir.AgentSession {
	e.mu.Lock()
	defer e.mu.Unlock()
	return ir.CloneAgentSession(e.agentSession)
}

func (e *harnessExecutor) SetProgressCallback(callback func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.progressCallback = callback
}

func (e *harnessExecutor) DetermineNodeStatus() (ir.NodeStatus, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.hasDeterminedStatus {
		return e.determinedStatus, nil
	}
	return ir.NodeRunning, nil
}

func (e *harnessExecutor) Kill(sig os.Signal) error {
	return e.Stop(cmdutil.TerminationFromSignal(sig))
}

func (e *harnessExecutor) Stop(intent cmdutil.TerminationIntent) error {
	return e.stop(cmdutil.StopRequest{Intent: intent})
}

// stop cancels an ACP turn or forwards the stop request to the active execution backend.
func (e *harnessExecutor) stop(req cmdutil.StopRequest) error {
	e.mu.Lock()
	host := e.managedHost
	sessionID := ""
	if e.agentSession != nil {
		sessionID = e.agentSession.SessionID
	}
	workDir := e.workDir
	if req.Intent.IsTermination() {
		e.stopRequested = true
		e.acpStopCode = 143
		if req.Intent.IsForce() {
			e.acpStopCode = 137
		}
		if sig, ok := req.Intent.Signal.(syscall.Signal); ok && sig > 0 {
			e.acpStopCode = 128 + int(sig)
		}
	}
	acpCancel, acpClient := e.acpCancel, e.acpClient
	managedCancel := e.managedCancel
	skillCancel := e.skillCancel
	gatewayCancel := e.gatewayCancel
	process := e.process
	cli := e.containerClient
	containerCancel := e.containerCancel
	sharedContainerCancel := e.sharedContainerCancel
	e.containerCancel = nil
	e.sharedContainerCancel = nil
	e.mu.Unlock()

	if skillCancel != nil && req.Intent.IsTermination() {
		skillCancel()
	}
	if gatewayCancel != nil && req.Intent.IsTermination() {
		gatewayCancel()
	}
	if acpCancel != nil && req.Intent.IsTermination() {
		// A graceful stop lets the agent end its turn; the run escalates to a
		// forced stop once max_clean_up_time_sec elapses.
		if req.Intent.IsForce() || !acpClient.cancelTurn() {
			acpCancel()
		}
		return nil
	}
	if managedCancel != nil && req.Intent.IsTermination() {
		// The managed run interrupts its session and confirms that it stopped.
		managedCancel()
		return nil
	}
	var stopErr error
	if host.URL != "" && sessionID != "" {
		stopErr = abortManagedOpenCode(context.Background(), host, sessionID, workDir)
	}
	if process != nil {
		_, err := process.Stop(req)
		return errors.Join(stopErr, err)
	}
	// Containerized runs are cancelled before the SDK stop so a cancelled
	// step cannot leave a running container.
	if containerCancel != nil {
		containerCancel()
	}
	if cli != nil {
		return errors.Join(stopErr, cli.Stop(req.Intent.Signal))
	}
	if sharedContainerCancel != nil {
		sharedContainerCancel()
	}
	return stopErr
}

// SetSecretMasker implements executor.SecretMaskerAware: the step's logs
// and outputs mask the relay secret of each attempt on a model connection.
func (e *harnessExecutor) SetSecretMasker(mask func(values ...string)) {
	e.maskSecrets = mask
}

func (e *harnessExecutor) SetPushBackContext(inputs map[string]string, iteration int) {
	e.pushBackInputs = maps.Clone(inputs)
	e.pushBackIteration = iteration
}

func (e *harnessExecutor) SetPushBackPreviousStdout(path string) {
	e.pushBackPreviousStdout = path
}

func (e *harnessExecutor) SetRepeatCheck(check executor.RepeatCheck) {
	e.repeatCheck = &check
}

// effectivePrompt is the prompt with the context of a push-back and of a
// failed repeat check, when the step has them.
func (e *harnessExecutor) effectivePrompt() string {
	prompt := e.pushBackPrompt()
	if e.repeatCheck == nil {
		return prompt
	}
	var sb strings.Builder
	sb.WriteString(prompt)
	sb.WriteString("\n\n## Repeat Context\n\n")
	if e.repeatCheck.Limit > 0 {
		fmt.Fprintf(&sb, "Attempt: %d of %d\n", e.repeatCheck.Attempt, e.repeatCheck.Limit)
	} else {
		fmt.Fprintf(&sb, "Attempt: %d\n", e.repeatCheck.Attempt)
	}
	fmt.Fprintf(&sb, "The check `%s` failed. Last output: %s\n", e.repeatCheck.Command, e.repeatCheck.OutputFile)
	sb.WriteString("The work is done only when this check passes. Read the output and fix what it reports, even if the task above does not mention it.")
	return sb.String()
}

func (e *harnessExecutor) pushBackPrompt() string {
	if e.pushBackIteration == 0 {
		return e.prompt
	}

	var sb strings.Builder
	sb.WriteString(e.prompt)
	sb.WriteString("\n\n## Push-back Context\n\n")
	fmt.Fprintf(&sb, "Push-back iteration: %d\n", e.pushBackIteration)
	if e.pushBackPreviousStdout != "" {
		fmt.Fprintf(&sb, "Previous stdout log: %s\n", e.pushBackPreviousStdout)
	}

	keys := make([]string, 0, len(e.pushBackInputs))
	for key := range e.pushBackInputs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		sb.WriteString("\nReviewer feedback:\n")
		for _, key := range keys {
			fmt.Fprintf(&sb, "- %s: %s\n", key, e.pushBackInputs[key])
		}
	}

	return strings.TrimRight(sb.String(), "\n")
}

// Run tries providers in order and publishes only the successful attempt's output.
func (e *harnessExecutor) Run(ctx context.Context) error {
	var lastErr error

	for i, cfg := range e.configs {
		if len(e.skills) > 0 {
			if err := e.provisionSkills(ctx, cfg.skillAgent); err != nil {
				e.mu.Lock()
				stopCode := e.acpStopCode
				stopped := e.stopRequested
				e.mu.Unlock()
				switch {
				case errors.Is(ctx.Err(), context.DeadlineExceeded):
					e.exitCode = 124
				case stopped && stopCode != 0:
					e.exitCode = stopCode
				default:
					e.exitCode = 1
				}
				return err
			}
		}
		stdout, err := e.runOnce(ctx, cfg)
		if err == nil {
			e.exitCode = 0
			if writeErr := e.writeStdout(stdout); writeErr != nil {
				e.exitCode = 1
				return fmt.Errorf("harness: failed to write stdout: %w", writeErr)
			}
			return nil
		}

		lastErr = err
		if cfg.definition != nil && cfg.definition.Protocol == ir.HarnessProtocolACP {
			e.mu.Lock()
			stopped, stopCode := e.stopRequested, e.acpStopCode
			e.mu.Unlock()
			if stopped || errors.Is(err, context.Canceled) {
				if stopCode != 0 {
					e.exitCode = stopCode
				}
				return err
			}
		}
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				e.exitCode = 124 // Standard timeout exit code
			}
			if errors.Is(err, ctx.Err()) {
				return err
			}
			// Cancellation can race a real failure, such as a missing binary.
			return errors.Join(ctx.Err(), err)
		}
		if e.isStopRequested() {
			// A graceful stop leaves ctx intact; a stopped step starts no fallback.
			e.mu.Lock()
			stopCode := e.acpStopCode
			e.mu.Unlock()
			if stopCode != 0 {
				e.exitCode = stopCode
			}
			return err
		}
		if _, final := errors.AsType[noFallbackError](err); final {
			return err
		}
		if i+1 < len(e.configs) {
			next := e.configs[i+1]
			_, _ = fmt.Fprintf(
				e.stderrWriter(),
				"harness: attempt %d/%d with %s failed; trying fallback %d/%d with %s\n",
				i+1,
				len(e.configs),
				cfg.name,
				i+2,
				len(e.configs),
				next.name,
			)
		}
	}

	if lastErr != nil {
		return lastErr
	}
	return nil
}

func (e *harnessExecutor) isStopRequested() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopRequested
}

// runOnce dispatches one provider attempt to its protocol and execution backend.
func (e *harnessExecutor) runOnce(ctx context.Context, cfg providerConfig) (*os.File, error) {
	hasRootContainer := rootContainerConfigured(ctx)
	if cfg.definition != nil && cfg.definition.Protocol == ir.HarnessProtocolACP {
		// An ACP agent does not report what its models used.
		modelusage.FromContext(ctx).MarkNotReported(cfg.name)
		return e.runACP(ctx, cfg)
	}
	if cfg.managed && e.step.Container == nil && !hasRootContainer {
		host, available, err := opencodehost.ConfigFromContext(ctx)
		if err != nil && cfg.required {
			return nil, fmt.Errorf("harness: managed OpenCode is unavailable: %w", err)
		}
		fallbackReported := false
		if err == nil && available {
			stdout, managedErr := e.runManagedOpenCode(ctx, cfg, host)
			if managedErr == nil || cfg.required || ctx.Err() != nil || e.isStopRequested() {
				return stdout, managedErr
			}
			e.mu.Lock()
			sessionStarted := e.agentSession != nil && e.agentSession.SessionID != ""
			if !sessionStarted {
				e.agentSession = nil
				e.managedHost = opencodehost.Config{}
			}
			e.mu.Unlock()
			if sessionStarted {
				return nil, managedErr
			}
			_, _ = fmt.Fprintf(e.stderrWriter(), "harness: managed OpenCode startup failed; using legacy CLI: %v\n", managedErr)
			fallbackReported = true
		} else if err != nil {
			_, _ = fmt.Fprintf(e.stderrWriter(), "harness: managed OpenCode is unavailable; using legacy CLI: %v\n", err)
			fallbackReported = true
		}
		if cfg.required {
			return nil, errors.New("harness: managed OpenCode requires a Dagu server or worker execution host")
		}
		if !fallbackReported {
			_, _ = fmt.Fprintln(e.stderrWriter(), "harness: using legacy OpenCode CLI because no managed execution host is available")
		}
	} else if cfg.managed {
		if cfg.required {
			return nil, errors.New("harness: managed OpenCode is not supported inside containers")
		}
		_, _ = fmt.Fprintln(e.stderrWriter(), "harness: using legacy OpenCode CLI because the step runs in a container")
	} else if cfg.modeReason != "" {
		_, _ = fmt.Fprintln(e.stderrWriter(), "harness: using legacy OpenCode CLI: "+cfg.modeReason)
	}

	// A coding agent's command line does not report what its models used.
	modelusage.FromContext(ctx).MarkNotReported(cfg.name)

	if e.step.Container != nil {
		return e.runContainerOnce(ctx, cfg)
	}

	if hasRootContainer {
		return e.runSharedContainerOnce(ctx, cfg)
	}

	return e.runHostSubprocessOnce(ctx, cfg)
}

func rootContainerConfigured(ctx context.Context) bool {
	env, ok := runtime.LookupEnv(ctx)
	return ok && env.DAG != nil && env.DAG.Container != nil
}

// runHostSubprocessOnce runs the agent CLI as a host subprocess (the
// non-container path). An attempt on a model connection runs it through the
// relay of the attempt.
func (e *harnessExecutor) runHostSubprocessOnce(ctx context.Context, cfg providerConfig) (*os.File, error) {
	stderr := e.stderrWriter()
	var conn *modelConnection
	if cfg.connection != "" {
		var err error
		if conn, err = e.startModelConnection(ctx, cfg, nil); err != nil {
			e.exitCode = 1
			return nil, err
		}
		defer conn.close(ctx)
		stderr = conn.stepLog
		cfg.flags = conn.flags(cfg.flags)
	}
	var gateway *attemptGateway
	if e.step.HarnessMCPServers != nil {
		if conn == nil {
			// The gateway writes the line of each call beside the CLI's stderr.
			stderr = &lockedWriter{w: stderr}
		}
		var err error
		if gateway, err = e.startAttemptGateway(ctx, stderr); err != nil {
			e.exitCode = 1
			return nil, err
		}
		defer gateway.close()
	}

	e.mu.Lock()
	// Checked under the lock that registers the backend, so a stop either
	// keeps it from starting or finds it to stop.
	if e.stopRequested {
		e.mu.Unlock()
		return nil, context.Canceled
	}

	env := runtime.GetEnv(ctx)
	tw := executor.NewTailWriterWithEncoding(stderr, 0, env.LogEncodingCharset)
	e.stderrTail = tw
	args, stdin, err := cfg.buildInvocation(e.effectivePrompt(), e.script)
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, err
	}
	if gateway != nil {
		args = append(gateway.args(), args...)
	}

	stdout, err := newStepSpool(ctx)
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, fmt.Errorf("harness: failed to create stdout spool: %w", err)
	}

	cmd, err := e.invocationCommand(ctx, cfg, args, stdin, stdout, tw)
	if err != nil {
		e.exitCode = exitCodeFromError(err)
		_ = cleanupStdoutSpool(stdout)
		e.mu.Unlock()
		return nil, err
	}
	if conn != nil {
		cmd.Env = conn.environ(cmd.Env)
	}
	if gateway != nil {
		cmd.Env = loopbackNoProxy(cmd.Env)
	}

	if cmd.Dir != "" {
		if err := os.MkdirAll(cmd.Dir, 0o750); err != nil {
			e.exitCode = 1
			_ = cleanupStdoutSpool(stdout)
			e.mu.Unlock()
			return nil, fmt.Errorf("harness: failed to create working directory: %w", err)
		}
	}

	out, err := e.startAndWaitLocked(ctx, cmd, stdout, tw, env.LogEncodingCharset)
	if err == nil && gateway != nil {
		if missed := gateway.missed(); missed != nil {
			e.exitCode = 1
			_ = cleanupStdoutSpool(out)
			return nil, missed
		}
	}
	if err != nil && conn != nil {
		return out, conn.failed(err)
	}
	return out, err
}

func (e *harnessExecutor) invocationCommand(ctx context.Context, cfg providerConfig, args []string, stdin io.Reader, stdout *os.File, stderr io.Writer) (*exec.Cmd, error) {
	envs := runtime.AllEnvsMap(ctx)
	binaryPath, err := resolveBinaryPath(cfg.binaryName(), e.workDir, envs)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("harness: %q CLI not found in PATH; install it first: %w", cfg.binaryName(), err)
		}
		return nil, fmt.Errorf("harness: failed to resolve binary %q: %w", cfg.binaryName(), err)
	}

	cmd := exec.CommandContext(ctx, binaryPath, args...) //nolint:gosec // Running the DAG's harness CLI is the step's purpose.
	// The managed process owns cancellation so the entire process group stops
	// before the cancellation result is reported.
	cmd.Cancel = nil
	if len(cmd.Args) > 0 {
		cmd.Args[0] = cfg.binaryName()
	}
	cmd.Env = append(cmd.Env, runtime.AllEnvs(ctx)...)
	if err := adaptBatchCommand(cmd, func(name string) (string, error) {
		return resolveBinaryPath(name, e.workDir, envs)
	}); err != nil {
		return nil, err
	}
	cmd.Dir = e.workDir
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if stdin != nil {
		cmd.Stdin = stdin
	}
	return cmd, nil
}

// mergedContainerEnv merges inherited engine env and explicit container.env into
// full KEY=value entries (explicit wins by key). Used as the SDK container's
// Config.Env, so secret values are passed as container env, never in argv.
func mergedContainerEnv(inherited, explicit []string) []string {
	merged := append([]string(nil), inherited...)
	indexByKey := make(map[string]int, len(merged))
	for i, entry := range merged {
		key, _, ok := strings.Cut(entry, "=")
		if ok && key != "" {
			indexByKey[key] = i
		}
	}
	for _, entry := range explicit {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			continue
		}
		if idx, exists := indexByKey[key]; exists {
			merged[idx] = entry
			continue
		}
		indexByKey[key] = len(merged)
		merged = append(merged, entry)
	}
	return merged
}

// buildHarnessContainerRunConfig builds the Moby SDK container config for running
// the agent CLI inside a container, plus the command slice to hand to the client.
// Pure (no daemon/IO) so it is unit-testable. The agent binary becomes the
// container entrypoint (image mode) so an image ENTRYPOINT does not double it.
func buildHarnessContainerRunConfig(
	workDir string,
	ct ir.Container,
	registryAuths map[string]*ir.AuthConfig,
	binaryName string,
	args []string,
	inheritedEnv []string,
	envs map[string]string,
) (*dockerexec.Config, []string, error) {
	if strings.TrimSpace(binaryName) == "" {
		return nil, nil, fmt.Errorf("harness: empty container command")
	}

	host, err := dockerexec.ResolveDaemonHost(envs)
	if err != nil {
		return nil, nil, err
	}

	mergedEnv := mergedContainerEnv(inheritedEnv, ct.Env)

	cfg, err := dockerexec.LoadConfig(workDir, ct, registryAuths)
	if err != nil {
		return nil, nil, fmt.Errorf("harness: failed to build container config: %w", err)
	}
	cfg.DaemonHost = host
	cfg.ShouldStart = true

	var runCmd []string
	if ct.IsExecMode() {
		// exec into an existing container: no image entrypoint to collide with,
		// so the command is the full [binary, args...]. Env goes on ExecOptions.
		if cfg.ExecOptions == nil {
			cfg.ExecOptions = &dockerclient.ExecCreateOptions{}
		}
		cfg.ExecOptions.Env = mergedEnv
		runCmd = append([]string{binaryName}, args...)
		return cfg, runCmd, nil
	}

	// image mode: agent binary is the entrypoint, args are the command. Setting
	// Entrypoint=[binary] avoids doubling an image-level ENTRYPOINT (e.g. the
	// reviewer-claude image has ENTRYPOINT ["claude"]).
	//
	// That entrypoint+args shaping is correct only on the container-CREATE path.
	// A named container (container.name) can resolve to an already-running
	// container, in which case Client.Run execs the args INTO it; docker exec
	// ignores the image/Config entrypoint, so the agent binary would be dropped
	// and the wrong command run. The harness container model is a fresh ephemeral
	// container, so reject container.name in image mode; targeting an existing
	// container is the job of exec mode (container.exec).
	if strings.TrimSpace(ct.Name) != "" {
		return nil, nil, fmt.Errorf("harness: container.name is not supported for an image-mode container step (it would exec into an existing container without the agent entrypoint); use exec mode (container.exec) to run inside an existing container")
	}
	if cfg.Container == nil {
		return nil, nil, fmt.Errorf("harness: container config missing for image %q", ct.Image)
	}
	cfg.Container.Entrypoint = []string{binaryName}
	cfg.Container.Cmd = []string{}
	cfg.Container.Env = mergedEnv
	runCmd = append([]string(nil), args...)
	return cfg, runCmd, nil
}

// runContainerOnce runs the agent CLI inside a container by driving Dagu's Moby
// SDK Client (create + start + stream + auto-remove), against the daemon socket
// chosen by the DAGU_CONTAINER_RUNTIME service setting. No docker/podman CLI subprocess is used.
func (e *harnessExecutor) runContainerOnce(ctx context.Context, cfg providerConfig) (*os.File, error) {
	e.mu.Lock()
	// Checked under the lock that registers the backend, so a stop either
	// keeps it from starting or finds it to stop.
	if e.stopRequested {
		e.mu.Unlock()
		return nil, context.Canceled
	}

	env := runtime.GetEnv(ctx)
	tw := executor.NewTailWriterWithEncoding(e.stderrWriter(), 0, env.LogEncodingCharset)
	e.stderrTail = tw

	args, stdin, err := cfg.buildInvocation(e.effectivePrompt(), e.script)
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, err
	}
	if stdin != nil {
		// Client.Run has no stdin. The script + container combination is rejected
		// earlier at validation (validateHarnessStep); this guards the remaining
		// stdin source — a custom harness with prompt_mode: stdin — which can only
		// be known after provider resolution. The CLI providers we containerize
		// (claude/codex/copilot) pass the prompt as argv, not stdin.
		e.exitCode = 1
		e.mu.Unlock()
		return nil, fmt.Errorf("harness: containerized harness does not support stdin input (prompt_mode: stdin); use a provider that passes the prompt as arguments")
	}

	expanded, err := dockerexec.EvalContainerFields(ctx, *e.step.Container)
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, fmt.Errorf("harness: failed to evaluate container config: %w", err)
	}

	// Inject only USER-declared env (DAG env, step env, outputs, secrets, params)
	// into the container, NOT the engine's OS env. The container has its own
	// HOME/PATH/USER from its image; injecting the engine container's os.Environ
	// would clobber them (e.g. HOME=/home/iand.guest, which is unwritable as the
	// image's uid and breaks the agent CLI). This mirrors the docker executor,
	// which injects only ct.Env.
	userEnv := env.UserEnvsMap()
	inheritedEnv := make([]string, 0, len(userEnv))
	for k, v := range userEnv {
		inheritedEnv = append(inheritedEnv, k+"="+v)
	}

	dcfg, runCmd, err := buildHarnessContainerRunConfig(
		e.workDir,
		expanded,
		dockerexec.RegistryAuthFromContext(ctx),
		cfg.binaryName(),
		args,
		inheritedEnv,
		// Runtime/socket selection comes from the engine PROCESS env only, so a
		// DAG/step env: cannot override the service-level DAGU_CONTAINER_RUNTIME
		// or DAGU_PODMAN_HOST and redirect the daemon socket.
		dockerexec.ServiceRuntimeEnv(),
	)
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, err
	}

	// Apply DAG resource limits to the harness container, mirroring the native
	// docker executor (newDocker) and the DAG-level container path (agent.go).
	// The host-subprocess harness path is constrained via the resourcelimit guard
	// on the child PID, but a daemon-created container is only constrained through
	// its HostConfig, so without this a containerized harness.run step would run
	// unbounded by the DAG's configured CPU/memory limits.
	if env.DAG != nil && env.DAG.Resources.HasLimits() &&
		!dockerexec.ApplyResourceLimitsToConfig(dcfg, env.DAG.Resources.Limits) {
		logger.Warn(ctx, "Resource limits requested but cannot be applied to the harness container")
	}

	stdout, err := newStdoutSpool()
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, fmt.Errorf("harness: failed to create stdout spool: %w", err)
	}

	// Publish the cancellable run context BEFORE the (potentially slow)
	// InitializeClient and release e.mu across init. Exec-mode readiness can wait
	// up to ~120s inside InitializeClient; Node.Stop dispatches to this executor's
	// Stop (it does not cancel the run ctx once an executor exists), and Stop needs
	// e.mu. Holding e.mu across init would block Stop until init returned. Mirrors
	// the native docker executor, which sets its cancel before InitializeClient.
	// The client itself is published only after init succeeds.
	runCtx, cancel := context.WithCancel(ctx)
	e.containerCancel = cancel
	e.mu.Unlock()

	cli, err := dockerexec.InitializeClient(runCtx, dcfg)
	if err != nil {
		e.mu.Lock()
		e.containerCancel = nil
		e.exitCode = 1
		e.mu.Unlock()
		cancel()
		_ = cleanupStdoutSpool(stdout)
		return nil, fmt.Errorf("harness: failed to initialize container client: %w", err)
	}

	e.mu.Lock()
	e.containerClient = cli
	e.mu.Unlock()

	defer func() {
		// Clear the client references under the lock BEFORE closing the client, so
		// a concurrent Stop()/Kill() cannot observe a non-nil containerClient and
		// then call Stop() on a client whose Close() has nil'd the underlying SDK
		// handle.
		e.mu.Lock()
		e.containerClient = nil
		e.containerCancel = nil
		e.mu.Unlock()
		cli.Close(ctx)
		cancel()
	}()

	// Run the container in a goroutine and watch ctx so a cancelled step
	// (timeout_sec is ctx-only; the runner does not call Kill) can set exit 124.
	// Client.Run stops the container as part of its own cancellation path, so the
	// cancel branch waits for it to unwind rather than stopping the container here.
	runDone := make(chan containerRunResult, 1)
	go func() {
		ec, re := cli.Run(runCtx, runCmd, stdout, tw)
		runDone <- containerRunResult{exitCode: ec, err: re}
	}()

	var exitCode int
	var runErr error
	select {
	case <-ctx.Done():
		// Client.Run owns cancellation cleanup and stops the container before it returns.
		// Closing the client here would race that teardown, so wait for Run to finish.
		runErr = waitForCanceledContainerRun(ctx, runDone)
		e.exitCode = 124
		_ = cleanupStdoutSpool(stdout)
		return nil, runErr
	case res := <-runDone:
		exitCode, runErr = res.exitCode, res.err
	}

	e.exitCode = exitCode
	if runErr != nil {
		if exitCode == 0 {
			e.exitCode = exitCodeFromError(runErr)
		}
		stdoutTail, tailErr := readSpoolTail(stdout, failedStdoutTailLimit, env.LogEncodingCharset)
		_ = cleanupStdoutSpool(stdout)
		if tailErr != nil {
			return nil, fmt.Errorf("harness: failed to read stdout tail: %w", tailErr)
		}
		if stdoutTail != "" {
			_, _ = fmt.Fprintf(e.stderrWriter(), "recent stdout (tail):\n%s\n", stdoutTail)
		}
		return nil, formatProcessFailure(runErr, tw.Tail(), stdoutTail)
	}

	if _, err := stdout.Seek(0, io.SeekStart); err != nil {
		e.exitCode = 1
		_ = cleanupStdoutSpool(stdout)
		return nil, fmt.Errorf("harness: failed to rewind stdout spool: %w", err)
	}
	return stdout, nil
}

func waitForCanceledContainerRun(ctx context.Context, runDone <-chan containerRunResult) error {
	result := <-runDone
	if result.err != nil {
		return result.err
	}
	return ctx.Err()
}

func (e *harnessExecutor) runSharedContainerOnce(ctx context.Context, cfg providerConfig) (*os.File, error) {
	e.mu.Lock()
	// Checked under the lock that registers the backend, so a stop either
	// keeps it from starting or finds it to stop.
	if e.stopRequested {
		e.mu.Unlock()
		return nil, context.Canceled
	}

	env := runtime.GetEnv(ctx)
	tw := executor.NewTailWriterWithEncoding(e.stderrWriter(), 0, env.LogEncodingCharset)
	e.stderrTail = tw

	args, stdin, err := cfg.buildInvocation(e.effectivePrompt(), e.script)
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, err
	}
	if stdin != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, fmt.Errorf("harness: containerized harness does not support stdin input (prompt_mode: stdin); use a provider that passes the prompt as arguments")
	}

	cli := dockerexec.GetContainerClient(ctx)
	if cli == nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, fmt.Errorf("harness: root-level container is configured but no shared container client is available")
	}

	stdout, err := newStdoutSpool()
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, fmt.Errorf("harness: failed to create stdout spool: %w", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	e.sharedContainerCancel = cancel
	e.mu.Unlock()

	defer func() {
		e.mu.Lock()
		e.sharedContainerCancel = nil
		e.mu.Unlock()
		cancel()
	}()

	runCmd := append([]string{cfg.binaryName()}, args...)
	exitCode, runErr := cli.Exec(runCtx, runCmd, stdout, tw, dockerexec.ExecOptions{
		Env:               sharedContainerHarnessEnv(env.UserEnvsMap()),
		Direct:            true,
		TerminateOnCancel: true,
	})
	e.exitCode = exitCode
	if runErr != nil {
		if ctx.Err() != nil && (errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded)) {
			e.exitCode = 124
		} else if exitCode == 0 {
			e.exitCode = exitCodeFromError(runErr)
		}
		stdoutTail, tailErr := readSpoolTail(stdout, failedStdoutTailLimit, env.LogEncodingCharset)
		_ = cleanupStdoutSpool(stdout)
		if tailErr != nil {
			return nil, fmt.Errorf("harness: failed to read stdout tail: %w", tailErr)
		}
		if stdoutTail != "" {
			_, _ = fmt.Fprintf(e.stderrWriter(), "recent stdout (tail):\n%s\n", stdoutTail)
		}
		return nil, formatProcessFailure(runErr, tw.Tail(), stdoutTail)
	}

	if _, err := stdout.Seek(0, io.SeekStart); err != nil {
		e.exitCode = 1
		_ = cleanupStdoutSpool(stdout)
		return nil, fmt.Errorf("harness: failed to rewind stdout spool: %w", err)
	}
	return stdout, nil
}

var sharedContainerHostPathEnvKeys = map[string]struct{}{
	"PWD":                                      {},
	runenv.EnvKeyDAGWikiDir:                    {},
	runenv.EnvKeyDAGDocsDir:                    {},
	runenv.EnvKeyDAGRunArtifactsDir:            {},
	runenv.EnvKeyDAGRunLogFile:                 {},
	runenv.EnvKeyDAGRunStepStderrFile:          {},
	runenv.EnvKeyDAGRunStepStdoutFile:          {},
	runenv.EnvKeyDAGRunWorkDir:                 {},
	runenv.EnvKeyDAGPushBackPreviousStdoutFile: {},
}

func sharedContainerHarnessEnv(userEnv map[string]string) []string {
	keys := make([]string, 0, len(userEnv))
	for key := range userEnv {
		if _, hostPath := sharedContainerHostPathEnvKeys[key]; hostPath {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)

	envs := make([]string, 0, len(keys))
	for _, key := range keys {
		envs = append(envs, key+"="+userEnv[key])
	}
	return envs
}

func (e *harnessExecutor) startAndWaitLocked(ctx context.Context, cmd *exec.Cmd, stdout *os.File, tw *executor.TailWriter, logEncoding string) (*os.File, error) {
	process, err := sandbox.StartManagedProcess(ctx, cmd)
	if err != nil {
		e.exitCode = exitCodeFromError(err)
		_ = cleanupStdoutSpool(stdout)
		e.mu.Unlock()
		return nil, formatProcessFailure(err, tw.Tail(), "")
	}
	e.process = process
	provisioning := e.skillCancel != nil
	if guard := resourcelimit.FromContext(ctx); guard != nil {
		if err := guard.AssignProcess(process.PID()); err != nil {
			logger.Warn(ctx, "Resource limits requested but process assignment failed", tag.Error(err))
		}
	}
	e.mu.Unlock()
	defer func() { _ = process.Release() }()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- process.Wait()
	}()

	select {
	case <-ctx.Done():
		req := cmdutil.StopRequest{Intent: cmdutil.ForceTermination(), Reason: cmdutil.StopReasonTimeout}
		if provisioning {
			// Internal cleanup must not overwrite the externally requested stop code.
			_, _ = process.Stop(req)
		} else {
			_ = e.stop(req)
		}
		<-waitDone
		e.exitCode = 124
		_ = cleanupStdoutSpool(stdout)
		return nil, ctx.Err()
	case err := <-waitDone:
		if err != nil {
			e.exitCode = exitCodeFromError(err)
			stdoutTail, tailErr := readSpoolTail(stdout, failedStdoutTailLimit, logEncoding)
			_ = cleanupStdoutSpool(stdout)
			if tailErr != nil {
				return nil, fmt.Errorf("harness: failed to read stdout tail: %w", tailErr)
			}
			if stdoutTail != "" {
				_, _ = fmt.Fprintf(e.stderrWriter(), "recent stdout (tail):\n%s\n", stdoutTail)
			}
			return nil, formatProcessFailure(err, tw.Tail(), stdoutTail)
		}
		if _, err := stdout.Seek(0, io.SeekStart); err != nil {
			e.exitCode = 1
			_ = cleanupStdoutSpool(stdout)
			return nil, fmt.Errorf("harness: failed to rewind stdout spool: %w", err)
		}
		return stdout, nil
	}
}

func (e *harnessExecutor) writeStdout(stdout *os.File) error {
	if stdout == nil {
		return nil
	}
	defer func() {
		_ = cleanupStdoutSpool(stdout)
	}()

	_, err := io.Copy(e.stdoutWriter(), stdout)
	return err
}

func (e *harnessExecutor) stdoutWriter() io.Writer {
	if e.stdout == nil {
		return io.Discard
	}
	return e.stdout
}

func (e *harnessExecutor) stderrWriter() io.Writer {
	if e.stderr == nil {
		return io.Discard
	}
	return e.stderr
}

// reservedKeys are config keys consumed by the harness executor itself, not passed as CLI flags.
var reservedKeys = map[string]bool{
	"provider":       true,
	"fallback":       true,
	"skills":         true,
	"managed":        true,
	acpPermissionKey: true,
}

// configToFlags converts config map entries into CLI flags.
// Keys become --key, values are type-dependent:
//   - string → --key value
//   - bool true → --key (false is omitted)
//   - number → --key N
//   - []any → --key v1 --key v2 (repeated)
//
// Reserved keys are skipped. Built-in providers normalize snake_case keys to
// kebab-case. Keys are sorted for deterministic output.
func configToFlags(cfg map[string]any, definition *ir.HarnessDefinition) []string {
	keys := make([]string, 0, len(cfg))
	for k := range cfg {
		if reservedKeys[k] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var args []string
	for _, key := range keys {
		flag := flagTokenForKey(key, definition)
		switch v := cfg[key].(type) {
		case bool:
			if v {
				args = append(args, flag)
			}
		case string:
			if v != "" {
				args = append(args, flag, v)
			}
		case int:
			args = append(args, flag, strconv.Itoa(v))
		case int8:
			args = append(args, flag, strconv.FormatInt(int64(v), 10))
		case int16:
			args = append(args, flag, strconv.FormatInt(int64(v), 10))
		case int32:
			args = append(args, flag, strconv.FormatInt(int64(v), 10))
		case int64:
			args = append(args, flag, strconv.FormatInt(v, 10))
		case uint:
			args = append(args, flag, strconv.FormatUint(uint64(v), 10))
		case uint8:
			args = append(args, flag, strconv.FormatUint(uint64(v), 10))
		case uint16:
			args = append(args, flag, strconv.FormatUint(uint64(v), 10))
		case uint32:
			args = append(args, flag, strconv.FormatUint(uint64(v), 10))
		case uint64:
			args = append(args, flag, strconv.FormatUint(v, 10))
		case float32:
			args = append(args, flag, strconv.FormatFloat(float64(v), 'f', -1, 32))
		case float64:
			if v == float64(int(v)) {
				args = append(args, flag, strconv.Itoa(int(v)))
			} else {
				args = append(args, flag, strconv.FormatFloat(v, 'f', -1, 64))
			}
		case []string:
			for _, item := range v {
				args = append(args, flag, item)
			}
		case []any:
			for _, item := range v {
				args = append(args, flag, fmt.Sprint(item))
			}
		}
	}
	return args
}

func newHarness(ctx context.Context, step ir.Step) (executor.Executor, error) {
	if err := validatePromptCommand(step); err != nil {
		return nil, err
	}
	if len(step.HarnessPromptFiles) > 0 {
		return nil, fmt.Errorf("harness: prompt files must be resolved before executor creation")
	}
	env := runtime.GetEnv(ctx)
	uses, err := checkModelConnections(ctx, step, env.DAG)
	if err != nil {
		return nil, err
	}

	var skills []ir.HarnessSkill
	if raw, ok := step.ExecutorConfig.Config["skills"]; ok {
		var err error
		skills, err = ir.ParseHarnessSkills(raw)
		if err != nil {
			return nil, err
		}
	}
	cfg := normalizeConfigMap(step.ExecutorConfig.Config)
	delete(cfg, "skills")
	var defs ir.HarnessDefinitions
	if env.DAG != nil {
		defs = env.DAG.Harnesses
	}
	configs, err := buildProviderConfigs(cfg, defs)
	if err != nil {
		return nil, err
	}
	dropInheritedRemoteOptions(&configs[0], step.ExecutorConfig.Metadata)
	for _, use := range uses {
		cliAdapters[use.Provider].options(&configs[use.Attempt], use)
	}

	prompt := extractPrompt(step)
	if len(skills) > 0 {
		for i := range configs {
			if err := configureSkillProvider(&configs[i]); err != nil {
				return nil, err
			}
			if err := validateSkillWorkingDirectory(configs[i], env.WorkingDir); err != nil {
				return nil, err
			}
		}
		prompt = skillPrompt(prompt, skills)
	}
	if err := checkMCPServers(step, env.DAG, configs, prompt); err != nil {
		return nil, err
	}

	e := &harnessExecutor{
		stdout:  os.Stdout,
		stderr:  os.Stderr,
		step:    step,
		configs: configs,
		skills:  skills,
		prompt:  prompt,
		script:  step.Script,
		workDir: env.WorkingDir,
	}
	if step.AgentRun != nil {
		return newAgentHarness(ctx, e)
	}
	return e, nil
}

// dropInheritedRemoteOptions removes DAG-level options that a step inherited
// before its provider resolved to a remote ACP agent, which accepts none.
// Options set on the step itself remain, so the attempt still rejects them.
func dropInheritedRemoteOptions(cfg *providerConfig, metadata map[string]any) {
	if cfg.definition == nil || !cfg.definition.IsRemote() {
		return
	}
	var keys []string
	switch inherited := metadata[ir.HarnessInheritedOptionsKey].(type) {
	case []string:
		keys = inherited
	case []any: // decoded from a persisted step
		for _, key := range inherited {
			if name, ok := key.(string); ok {
				keys = append(keys, name)
			}
		}
	}
	for _, key := range keys {
		if !reservedKeys[key] {
			delete(cfg.flags, key)
		}
	}
}

func buildProviderConfigs(cfg map[string]any, defs ir.HarnessDefinitions) ([]providerConfig, error) {
	if err := validateProviderConfigs(cfg); err != nil {
		return nil, err
	}

	primary, fallbacks, err := extractFallbackConfigs(cfg)
	if err != nil {
		return nil, err
	}

	attempts := make([]map[string]any, 0, 1+len(fallbacks))
	attempts = append(attempts, primary)
	attempts = append(attempts, fallbacks...)

	configs := make([]providerConfig, 0, len(attempts))
	for i := range attempts {
		resolved, err := resolveProvider(attempts[i], defs)
		if err != nil {
			if i == 0 {
				return nil, err
			}
			return nil, fmt.Errorf("harness: invalid fallback[%d]: %w", i-1, err)
		}
		resolved.flags = mergeProviderDefaultConfig(resolved.provider, attempts[i])
		if resolved.name == "opencode" && resolved.definition == nil {
			mode, managedErr := opencodehost.Mode(resolved.flags)
			if managedErr != nil {
				if i == 0 {
					return nil, managedErr
				}
				return nil, fmt.Errorf("harness: invalid fallback[%d]: %w", i-1, managedErr)
			}
			resolved.managed = mode.Managed
			resolved.required = mode.Required
			resolved.modeReason = mode.Reason
		}
		configs = append(configs, resolved)
	}

	return configs, nil
}

func extractFallbackConfigs(cfg map[string]any) (map[string]any, []map[string]any, error) {
	primary := cloneConfigMap(cfg)
	raw, ok := primary["fallback"]
	if !ok {
		return primary, nil, nil
	}
	delete(primary, "fallback")

	fallbacks, err := fallbackConfigsFromValue(raw)
	if err != nil {
		return nil, nil, err
	}
	return primary, fallbacks, nil
}

func fallbackConfigsFromValue(raw any) ([]map[string]any, error) {
	switch v := raw.(type) {
	case nil:
		return nil, nil
	case []map[string]any:
		return cloneFallbackConfigs(v), nil
	case []any:
		fallbacks := make([]map[string]any, len(v))
		for i := range v {
			item, ok := v[i].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("harness: fallback[%d] must be an object", i)
			}
			fallbacks[i] = cloneConfigMap(item)
		}
		return fallbacks, nil
	default:
		return nil, fmt.Errorf("harness: fallback must be an array of objects")
	}
}

func resolveProvider(cfg map[string]any, defs ir.HarnessDefinitions) (providerConfig, error) {
	providerName, _ := cfg["provider"].(string)
	if providerName == "" {
		return providerConfig{}, fmt.Errorf("harness: config.provider is required")
	}
	if isTemplatedValue(providerName) {
		return providerConfig{}, fmt.Errorf("harness: unresolved provider template %q", providerName)
	}
	if defs != nil {
		if def, ok := defs[providerName]; ok && def != nil {
			return providerConfig{
				name:       providerName,
				definition: cloneDefinition(def),
			}, nil
		}
	}
	if ir.IsBuiltinCLIHarnessProvider(providerName) {
		provider, err := getProvider(providerName)
		if err != nil {
			return providerConfig{}, err
		}
		return providerConfig{
			name:     provider.name,
			provider: provider,
		}, nil
	}
	return providerConfig{}, fmt.Errorf("harness: unknown provider %q; registered: %v", providerName, knownProviders(defs))
}

func mergeProviderDefaultConfig(provider *providerDescriptor, cfg map[string]any) map[string]any {
	merged := cloneConfigMap(cfg)
	if provider == nil {
		return merged
	}
	defaults := maps.Clone(provider.defaultConfig)
	if len(defaults) == 0 {
		return merged
	}
	defaults = ir.NormalizeBuiltinHarnessFlagKeys(defaults)
	merged = ir.NormalizeBuiltinHarnessFlagKeys(merged)
	withDefaults := cloneConfigMap(defaults)
	maps.Copy(withDefaults, merged)
	return withDefaults
}

func normalizeConfigMap(cfg map[string]any) map[string]any {
	if cfg == nil {
		return nil
	}

	normalized := make(map[string]any, len(cfg))
	for key, value := range cfg {
		normalized[key] = normalizeConfigValue(value)
	}
	return normalized
}

func normalizeConfigValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		return normalizeConfigMap(v)
	case []any:
		normalized := make([]any, len(v))
		for i := range v {
			normalized[i] = normalizeConfigValue(v[i])
		}
		return normalized
	case []string:
		normalized := make([]string, len(v))
		for i := range v {
			normalized[i] = fmt.Sprint(coerceScalarString(v[i]))
		}
		return normalized
	case []map[string]any:
		normalized := make([]map[string]any, len(v))
		for i := range v {
			normalized[i] = normalizeConfigMap(v[i])
		}
		return normalized
	case string:
		return coerceScalarString(v)
	default:
		return value
	}
}

func coerceScalarString(value string) any {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return value
	}

	var parsed any
	if err := yaml.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return value
	}

	switch parsed.(type) {
	case bool, int, int64, uint64, float32, float64:
		return parsed
	default:
		return value
	}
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

func cloneFallbackConfigs(cfgs []map[string]any) []map[string]any {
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
		return cloneFallbackConfigs(v)
	default:
		return value
	}
}

func extractPrompt(step ir.Step) string {
	if len(step.Commands) == 0 {
		return ""
	}
	cmd := step.Commands[0]
	if cmd.CmdWithArgs != "" {
		return cmd.CmdWithArgs
	}
	if cmd.Command == "" {
		return ""
	}
	if len(cmd.Args) > 0 {
		return cmd.Command + " " + strings.Join(cmd.Args, " ")
	}
	return cmd.Command
}

func validateHarnessStep(step ir.Step) error {
	if err := validatePromptCommand(step); err != nil {
		return err
	}
	// A containerized harness step runs the agent via the Moby SDK Client.Run,
	// which has no stdin; script input is piped to stdin only on the host
	// subprocess path. Reject the script + container combination at validation
	// time (fail fast at DAG load) instead of letting it pass and fail at run
	// time, since the executor advertises both Script and Container capability.
	// Use container.exec or drop script: to run a scripted harness in a container.
	if step.Container != nil && strings.TrimSpace(step.Script) != "" {
		return ir.NewValidationError("script", nil,
			fmt.Errorf("action %q does not support script with a container; the containerized agent has no stdin", "harness"))
	}
	cfg := step.ExecutorConfig.Config
	if cfg == nil {
		return ir.NewValidationError("with", nil, fmt.Errorf("config is required"))
	}

	if err := validateProviderConfigs(cfg); err != nil {
		return ir.NewValidationError("with", nil, err)
	}
	return nil
}

func validatePromptCommand(step ir.Step) error {
	if len(step.HarnessPromptFiles) > 0 {
		if len(step.Commands) > 0 || step.AgentRun != nil {
			return ir.NewValidationError("with.prompt_files", nil, fmt.Errorf("with.prompt and with.prompt_files are mutually exclusive"))
		}
		return nil
	}
	if step.AgentRun != nil {
		// An agent.run step keeps its prompt in the compiled form, not in the
		// command, so that no command substitution can run on it.
		return nil
	}
	if len(step.Commands) > 1 {
		return ir.NewValidationError("command", nil, fmt.Errorf("action %q supports only one command", "harness"))
	}
	if len(step.Commands) == 0 || extractPrompt(step) == "" {
		return ir.NewValidationError("command", nil, fmt.Errorf("command field (prompt) is required"))
	}
	return nil
}

func validateProviderConfigs(cfg map[string]any) error {
	if err := validateProviderConfig(cfg, true); err != nil {
		return err
	}

	fallbacks, err := fallbackConfigsFromValue(cfg["fallback"])
	if err != nil {
		return err
	}
	for i := range fallbacks {
		if err := validateProviderConfig(fallbacks[i], false); err != nil {
			return fmt.Errorf("harness: invalid fallback[%d]: %w", i, err)
		}
	}
	return nil
}

func validateProviderConfig(cfg map[string]any, allowFallback bool) error {
	for _, key := range []string{"prompt_files", "prompt-files"} {
		if _, exists := cfg[key]; exists {
			return fmt.Errorf("harness: prompt_files is a step input, not a provider option")
		}
	}
	if _, exists := cfg["binary"]; exists {
		return fmt.Errorf("harness: config.binary is not supported; define a named harness under top-level harnesses and reference it via config.provider")
	}
	if _, exists := cfg["prompt_args"]; exists {
		return fmt.Errorf("harness: config.prompt_args is not supported; define a named harness under top-level harnesses and reference it via config.provider")
	}
	if !allowFallback {
		if _, exists := cfg["skills"]; exists {
			return fmt.Errorf("harness: declare skills on the step, not inside fallback providers")
		}
		if _, exists := cfg["fallback"]; exists {
			return fmt.Errorf("harness: config.fallback is not supported inside fallback providers")
		}
	}
	if providerStr, _ := cfg["provider"].(string); providerStr == "" {
		return fmt.Errorf("harness: config.provider is required")
	}
	return nil
}

func (cfg providerConfig) binaryName() string {
	if cfg.provider != nil {
		return cfg.provider.binary
	}
	if cfg.definition != nil {
		return cfg.definition.Binary
	}
	return ""
}

func (cfg providerConfig) buildInvocation(prompt, script string) ([]string, io.Reader, error) {
	if cfg.provider != nil {
		return cfg.provider.buildInvocation(cfg.flags, prompt, script)
	}

	if cfg.definition == nil {
		return nil, nil, fmt.Errorf("harness: provider %q is not configured", cfg.name)
	}

	args := append([]string(nil), cfg.definition.PrefixArgs...)
	flags := configToFlags(cfg.flags, cfg.definition)

	switch cfg.definition.PromptMode {
	case ir.HarnessPromptModeArg:
		promptArgs := []string{prompt}
		if cfg.definition.PromptPosition == ir.HarnessPromptPositionAfterFlags {
			args = append(args, flags...)
			args = append(args, promptArgs...)
		} else {
			args = append(args, promptArgs...)
			args = append(args, flags...)
		}
		if script == "" {
			return args, nil, nil
		}
		return args, strings.NewReader(script), nil
	case ir.HarnessPromptModeFlag:
		promptArgs := []string{cfg.definition.PromptFlag, prompt}
		if cfg.definition.PromptPosition == ir.HarnessPromptPositionAfterFlags {
			args = append(args, flags...)
			args = append(args, promptArgs...)
		} else {
			args = append(args, promptArgs...)
			args = append(args, flags...)
		}
		if script == "" {
			return args, nil, nil
		}
		return args, strings.NewReader(script), nil
	case ir.HarnessPromptModeStdin:
		args = append(args, flags...)
		return args, strings.NewReader(promptAndScript(prompt, script)), nil
	default:
		return nil, nil, fmt.Errorf("harness: unsupported prompt_mode %q for provider %q", cfg.definition.PromptMode, cfg.name)
	}
}

func flagTokenForKey(key string, definition *ir.HarnessDefinition) string {
	if definition != nil && definition.OptionFlags != nil {
		if token, ok := definition.OptionFlags[key]; ok && strings.TrimSpace(token) != "" {
			return token
		}
	}
	if definition == nil {
		key = strings.ReplaceAll(key, "_", "-")
	}
	if definition != nil && definition.FlagStyle == ir.HarnessFlagStyleSingleDash {
		return "-" + key
	}
	return "--" + key
}

func promptAndScript(prompt, script string) string {
	switch {
	case prompt == "":
		return script
	case script == "":
		return prompt
	default:
		return prompt + "\n\n" + script
	}
}

func knownProviders(defs ir.HarnessDefinitions) []string {
	known := make(map[string]struct{})
	for _, name := range ir.BuiltinCLIHarnessProviderNames() {
		known[name] = struct{}{}
	}
	for name, def := range defs {
		if def == nil {
			continue
		}
		known[name] = struct{}{}
	}
	names := make([]string, 0, len(known))
	for name := range known {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// cloneDefinition copies a reusable harness definition without sharing mutable options.
func cloneDefinition(def *ir.HarnessDefinition) *ir.HarnessDefinition {
	return ir.CloneHarnessDefinition(def)
}

func isTemplatedValue(value string) bool {
	return strings.Contains(value, "${")
}

func resolveBinaryPath(binaryName, workDir string, envs map[string]string) (string, error) {
	if strings.TrimSpace(binaryName) == "" {
		return "", fmt.Errorf("empty binary name")
	}

	if hasPathSeparator(binaryName) {
		candidate := binaryName
		if !filepath.IsAbs(candidate) && workDir != "" {
			candidate = filepath.Join(workDir, candidate)
		}
		resolved, err := exec.LookPath(candidate)
		if err != nil {
			return "", err
		}
		return resolved, nil
	}

	pathValue := envPathValue(envs)
	if pathValue == "" {
		pathValue = os.Getenv("PATH")
	}

	baseDir := workDir
	if baseDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve working directory for PATH lookup: %w", err)
		}
		baseDir = wd
	}

	var lastErr error
	for _, dir := range filepath.SplitList(pathValue) {
		if dir == "" {
			dir = "."
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(baseDir, dir)
		}
		candidate := filepath.Join(dir, binaryName)
		resolved, err := exec.LookPath(candidate)
		if err == nil {
			return resolved, nil
		}
		if !errors.Is(err, exec.ErrNotFound) {
			lastErr = err
		}
	}

	if lastErr != nil {
		return "", lastErr
	}
	return "", &exec.Error{Name: binaryName, Err: exec.ErrNotFound}
}

// envPathValue returns PATH from envs; Windows env names are case-insensitive.
func envPathValue(envs map[string]string) string {
	if v := envs["PATH"]; v != "" || goruntime.GOOS != "windows" {
		return v
	}
	for k, v := range envs {
		if strings.EqualFold(k, "PATH") && v != "" {
			return v
		}
	}
	return ""
}

func hasPathSeparator(path string) bool {
	return strings.Contains(path, string(os.PathSeparator)) || strings.Contains(path, "/")
}

func newStdoutSpool() (*os.File, error) {
	return os.CreateTemp("", "dagu-harness-stdout-*")
}

// stepSpoolName is the name of the spool in the folder that newStepSpool
// makes for it.
const stepSpoolName = "stdout"

// newStepSpool creates the spool of the raw stdout of the step's CLI. Under
// isolation it is in a folder of its own in the private folder of the step,
// which the step's processes cannot write; cleanupStdoutSpool removes the
// folder with the spool. Otherwise the CLI runs as the user of the worker,
// and the spool is in the temp folder of the system.
func newStepSpool(ctx context.Context) (*os.File, error) {
	step := sandbox.FromContext(ctx)
	if !step.Isolated() {
		return newStdoutSpool()
	}
	dir, remove, err := step.ReadOnlyDir("dagu-harness-stdout-")
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, stepSpoolName), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // dir is a new folder of this step.
	if err != nil {
		_ = remove()
		return nil, err
	}
	return file, nil
}

func cleanupStdoutSpool(file *os.File) error {
	if file == nil {
		return nil
	}

	name := file.Name()
	closeErr := file.Close()
	removeErr := fileutil.Remove(name)
	if removeErr == nil && filepath.Base(name) == stepSpoolName {
		removeErr = os.Remove(filepath.Dir(name))
	}
	if closeErr != nil {
		return closeErr
	}
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return removeErr
	}
	return nil
}

func readSpoolTail(file *os.File, max int, encoding string) (string, error) {
	if file == nil || max <= 0 {
		return "", nil
	}

	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() == 0 {
		return "", nil
	}

	start := int64(0)
	if info.Size() > int64(max) {
		start = info.Size() - int64(max)
	}

	buf := make([]byte, info.Size()-start)
	if _, err := file.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}

	return strings.TrimRight(fileutil.DecodeString(encoding, buf), "\r\n"), nil
}

func formatProcessFailure(err error, stderrTail, stdoutTail string) error {
	stderrTail = strings.TrimRight(stderrTail, "\r\n")
	stdoutTail = strings.TrimRight(stdoutTail, "\r\n")

	switch {
	case stderrTail != "" && stdoutTail != "":
		return fmt.Errorf("%w\nrecent stderr:\n%s\nrecent stdout:\n%s", err, stderrTail, stdoutTail)
	case stderrTail != "":
		return fmt.Errorf("%w\nrecent stderr:\n%s", err, stderrTail)
	case stdoutTail != "":
		return fmt.Errorf("%w\nrecent stdout:\n%s", err, stdoutTail)
	default:
		return err
	}
}

func exitCodeFromError(err error) int {
	if err == nil {
		return 0
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	return 1
}

func init() {
	caps := registry.ExecutorCapabilities{
		Command:   true,
		Script:    true,
		Container: true,
	}
	executor.RegisterExecutor("harness", newHarness, validateHarnessStep, caps)
}
