// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/opencodehost"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	dockerexec "github.com/dagucloud/dagu/v3/internal/runtime/builtin/docker"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/modelusage"
	"github.com/dagucloud/dagu/v3/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v3/internal/runtime/stepprocess"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
	"github.com/goccy/go-yaml"
	dockerclient "github.com/moby/moby/client"
)

// workingDirMode is the mode of a working directory that a step creates.
const workingDirMode = 0o750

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
var _ executor.ChatTurnAware = (*harnessExecutor)(nil)
var _ executor.QuestionAsker = (*harnessExecutor)(nil)
var _ executor.TurnReceiptSettler = (*harnessExecutor)(nil)

type providerConfig struct {
	name string
	// cli is the built-in CLI of the attempt, or nil for an entry of
	// harnesses, which definition holds.
	cli        *agentcli.CLI
	definition *ir.HarnessDefinition
	flags      map[string]any
	// args go after the prefix arguments of the CLI: the adapter of a model
	// connection can add them.
	args []string
	// mode is how an attempt of a CLI that has a managed server runs.
	mode agentcli.ManagedMode
	// skillAgent is the agent of the provider in the skills installer, or
	// nil when the installer does not know the provider.
	skillAgent *agentcli.SkillAgent
	// skillRoot is the folder of the working directory whose skills folder
	// gets the skills of the step for the attempt, or "" when the step has
	// none.
	skillRoot string
	// connection is the model connection of an attempt of a CLI with an
	// adapter, or "". model and effort are the model and the effort level
	// of an attempt on it, or "" for none.
	connection    string
	model, effort string
}

type containerRunResult struct {
	exitCode int
	err      error
}

type harnessExecutor struct {
	mu                     sync.Mutex
	process                stepprocess.Process
	skillCancel            context.CancelFunc
	gatewayCancel          context.CancelFunc
	turnCancel             context.CancelFunc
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
	// sandbox is the sandbox of a sandboxed step while it runs, and gate
	// holds back its opening and what follows until the CLI starts.
	sandbox *sandboxstep.Sandbox
	gate    stepprocess.Gate
	// chatMessage is the person's message that the turn of a chat step
	// answers, or nil for a turn on the step's prompt.
	chatMessage *ir.ChatMessage
	// promptSeen tells that the ACP agent of a conversation may have seen the
	// prompt of the turn, which Dagu then never sends again by itself.
	promptSeen bool
	// kept is the turn of an ACP agent that the step ends with, or nil before
	// that turn is kept and once its receipt is dropped. mu guards it.
	kept *keptTurn
	// questions records the calls of ask_user of a step with ask_user, or
	// is nil.
	questions   *agenttools.Questions
	repeatCheck *executor.RepeatCheck
	// typed is the check of the reply of the current attempt against the
	// output_schema of the step, or nil. correction replaces the prompt of
	// the run that corrects a rejected reply.
	typed               *typedReply
	correction          string
	agentSession        *ir.AgentSession
	progressCallback    func()
	maskSecrets         func(values ...string)
	managedHost         opencodehost.Config
	promptSubmitted     bool
	determinedStatus    ir.NodeStatus
	hasDeterminedStatus bool
	// reconcileInterval and jobGracePeriod replace managedReconcileInterval
	// and managedJobGracePeriod when set.
	reconcileInterval time.Duration
	jobGracePeriod    time.Duration
	// mcpSession is the MCP gateway policy of the latest attempt, whose
	// holds of a 429 the next attempt keeps.
	mcpSession *agenttools.MCPSession
	// projectSkills are the skills of the skills directory that each attempt
	// gets.
	projectSkills []ir.SkillEntry
	// skillPrompt ends the prompt of the current attempt: it names the
	// skills of the step and where the attempt's provider finds them.
	skillPrompt string
	// skillFiles holds the skills of each attempt in a sandbox, in a folder
	// of its own, and skillDir is that of the current attempt. Both are
	// unset for a step without a sandbox, whose working directory holds
	// the skills.
	skillFiles *attemptFiles
	skillDir   string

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
	gatewayCancel, turnCancel := e.gatewayCancel, e.turnCancel
	process := e.process
	cli := e.containerClient
	containerCancel := e.containerCancel
	sharedContainerCancel := e.sharedContainerCancel
	e.containerCancel = nil
	e.sharedContainerCancel = nil
	e.mu.Unlock()

	if req.Intent.IsTermination() {
		e.gate.Stop()
	}
	if skillCancel != nil && req.Intent.IsTermination() {
		skillCancel()
	}
	if gatewayCancel != nil && req.Intent.IsTermination() {
		gatewayCancel()
	}
	if turnCancel != nil && req.Intent.IsTermination() {
		turnCancel()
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
		return errors.Join(stopErr, process.Stop(req))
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

// SetChatMessage implements executor.ChatTurnAware.
func (e *harnessExecutor) SetChatMessage(message ir.ChatMessage) {
	e.chatMessage = &message
}

// AskedQuestion implements executor.QuestionAsker: whether the CLI of the
// turn called ask_user.
func (e *harnessExecutor) AskedQuestion() bool {
	return e.questions != nil && e.questions.Asked()
}

// turnReply returns the reply that the record of a turn keeps: the
// questions of a turn that asked the person, or reply.
func (e *harnessExecutor) turnReply(reply string) string {
	if e.AskedQuestion() {
		return e.questions.Text()
	}
	return reply
}

func (e *harnessExecutor) SetRepeatCheck(check executor.RepeatCheck) {
	e.repeatCheck = &check
}

// effectivePrompt is the prompt of the current run of the CLI: the task of
// the step with the format of its typed reply, or a correction of that reply.
func (e *harnessExecutor) effectivePrompt() string {
	if e.correction != "" {
		return e.correction
	}
	if e.typed != nil {
		return e.typed.prompt(e.taskPrompt())
	}
	return e.taskPrompt()
}

// taskPrompt is the prompt with the context of a push-back and of a
// failed repeat check, when the step has them. A turn of a chat step that
// answers a message has the message as written.
func (e *harnessExecutor) taskPrompt() string {
	if e.chatMessage != nil {
		return e.chatMessage.Content
	}
	prompt := e.prompt + e.skillPrompt
	if e.pushBackIteration > 0 {
		var previous string
		// A conversation that Dagu keeps holds the earlier run.
		if e.pushBackPreviousStdout != "" && !e.step.HoldsConversation() {
			previous = "Previous stdout log: " + e.pushBackPreviousStdout
		}
		prompt += e.pushBackContext(previous, e.feedbackList())
	}
	if e.repeatCheck != nil {
		prompt += e.repeatContext("Last output: " + e.repeatCheck.OutputFile)
	}
	return prompt
}

// repeatContext returns the part of a prompt about the failed repeat check of
// the step. output tells the agent the output of the check.
func (e *harnessExecutor) repeatContext(output string) string {
	var sb strings.Builder
	sb.WriteString("\n\n## Repeat Context\n\n")
	if e.repeatCheck.Limit > 0 {
		fmt.Fprintf(&sb, "Attempt: %d of %d\n", e.repeatCheck.Attempt, e.repeatCheck.Limit)
	} else {
		fmt.Fprintf(&sb, "Attempt: %d\n", e.repeatCheck.Attempt)
	}
	fmt.Fprintf(&sb, "The check `%s` failed. %s\n", e.repeatCheck.Command, output)
	sb.WriteString("The work is done only when this check passes. Read the output and fix what it reports, even if the task above does not mention it.")
	return sb.String()
}

// pushBackContext returns the part of a prompt about the push-back of the
// step. previous tells the agent the output of the earlier run, and feedback
// is what the person wrote. Each is left out when it is empty.
func (e *harnessExecutor) pushBackContext(previous, feedback string) string {
	var sb strings.Builder
	sb.WriteString("\n\n## Push-back Context\n\n")
	fmt.Fprintf(&sb, "Push-back iteration: %d\n", e.pushBackIteration)
	if previous != "" {
		sb.WriteString(previous + "\n")
	}
	if feedback != "" {
		sb.WriteString("\nReviewer feedback:\n" + feedback)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// feedbackList returns the inputs of the push-back of the step as a list.
func (e *harnessExecutor) feedbackList() string {
	var sb strings.Builder
	for _, key := range slices.Sorted(maps.Keys(e.pushBackInputs)) {
		fmt.Fprintf(&sb, "- %s: %s\n", key, e.pushBackInputs[key])
	}
	return sb.String()
}

// Run tries providers in order and publishes only the successful attempt's output.
func (e *harnessExecutor) Run(ctx context.Context) error {
	var lastErr error

	closeSandbox, err := e.openSandbox(ctx)
	if err != nil {
		e.setupFailed(ctx)
		return err
	}
	defer closeSandbox()

	for i, cfg := range e.configs {
		if cfg.skillRoot != "" {
			if _, err := e.provisionSkills(ctx, cfg); err != nil {
				e.setupFailed(ctx)
				return err
			}
		}
		var err error
		if e.typed, err = e.newTypedReply(cfg); err != nil {
			e.exitCode = 1
			return err
		}
		stdout, err := e.runOnce(ctx, cfg)
		if err == nil && e.typed != nil {
			stdout, err = e.typeReply(ctx, cfg, stdout)
		}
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
			if stopped || errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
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

// openSandbox opens the sandbox of a sandboxed step, which its attempts
// share, its fallbacks included, and returns the func that ends its use. A
// step on the host has none.
func (e *harnessExecutor) openSandbox(ctx context.Context) (func(), error) {
	if !e.step.Sandboxed() {
		return func() {}, nil
	}
	// The path follows the rule of runtime.SandboxFolders, as for a
	// sandboxed run step.
	if err := runtime.SandboxFolders(ctx).MkdirAll(e.workDir, workingDirMode); err != nil {
		return nil, fmt.Errorf("%s: failed to create working directory: %w", e.errorPrefix(), err)
	}
	box, err := e.gate.Open(ctx, e.stderrWriter(), e.configs[0].binaryName())
	if err != nil {
		return nil, err
	}
	e.sandbox = box
	e.skillFiles = &attemptFiles{prefix: "dagu-skills-"}
	return func() {
		e.skillFiles.close(e.stderrWriter())
		stepprocess.Close(ctx, box)
	}, nil
}

// errorPrefix starts an error of the code that harness.run and agent.run
// share: agent.run for an agent.run step, and harness otherwise.
func (e *harnessExecutor) errorPrefix() string {
	if e.step.AgentRun != nil {
		return "agent.run"
	}
	return "harness"
}

// setupFailed sets the exit code of a step whose setup failed before an
// attempt: that of a timeout or a stop that ended it, and 1 otherwise.
func (e *harnessExecutor) setupFailed(ctx context.Context) {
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
}

func (e *harnessExecutor) isStopRequested() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopRequested
}

// runOnce dispatches one provider attempt to its protocol and execution backend.
func (e *harnessExecutor) runOnce(ctx context.Context, cfg providerConfig) (*os.File, error) {
	if e.sandbox != nil {
		if cfg.mode.Managed {
			_, _ = fmt.Fprintln(e.stderrWriter(), "harness: using the OpenCode CLI instead of a managed session because the step runs in a sandbox")
		}
		return e.runSubprocessOnce(ctx, cfg)
	}
	hasRootContainer := rootContainerConfigured(ctx)
	if cfg.definition != nil && cfg.definition.Protocol == ir.HarnessProtocolACP {
		// An ACP agent does not report what its models used.
		modelusage.FromContext(ctx).MarkNotReported(cfg.name)
		return e.runACP(ctx, cfg, agentcli.FoldScript(e.effectivePrompt(), e.turnScript()))
	}
	managed := cfg.mode.Managed && e.step.Container == nil && !hasRootContainer
	if managed && runtime.GetEnv(ctx).Identity != nil {
		// The managed host runs every session with its own environment.
		if cfg.mode.Required {
			e.exitCode = 1
			return nil, errors.New("harness: managed OpenCode cannot use the identity of a step")
		}
		_, _ = fmt.Fprintln(e.stderrWriter(), "harness: using the OpenCode CLI instead of a managed session because the step has an identity")
	} else if managed {
		host, available, err := opencodehost.ConfigFromContext(ctx)
		if err != nil && cfg.mode.Required {
			return nil, fmt.Errorf("harness: managed OpenCode is unavailable: %w", err)
		}
		fallbackReported := false
		if err == nil && available {
			stdout, managedErr := e.runManagedOpenCode(ctx, cfg, host)
			if managedErr == nil || cfg.mode.Required || ctx.Err() != nil || e.isStopRequested() {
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
			_, _ = fmt.Fprintf(e.stderrWriter(), "harness: managed OpenCode startup failed; using the CLI: %v\n", managedErr)
			fallbackReported = true
		} else if err != nil {
			_, _ = fmt.Fprintf(e.stderrWriter(), "harness: managed OpenCode is unavailable; using the CLI: %v\n", err)
			fallbackReported = true
		}
		if cfg.mode.Required {
			return nil, errors.New("harness: managed OpenCode requires a Dagu server or worker execution host")
		}
		if !fallbackReported {
			_, _ = fmt.Fprintln(e.stderrWriter(), "harness: using the OpenCode CLI instead of a managed session because no managed execution host is available")
		}
	} else if cfg.mode.Managed {
		if cfg.mode.Required {
			return nil, errors.New("harness: managed OpenCode is not supported inside containers")
		}
		_, _ = fmt.Fprintln(e.stderrWriter(), "harness: using the OpenCode CLI instead of a managed session because the step runs in a container")
	} else if cfg.mode.Reason != "" {
		_, _ = fmt.Fprintln(e.stderrWriter(), "harness: using the OpenCode CLI instead of a managed session: "+cfg.mode.Reason)
	}

	// Dagu reads no usage of a CLI in a container, which runs on its own
	// sign-in. On the host, the attempt reads it (runSubprocessOnce).
	if e.step.Container != nil || hasRootContainer {
		modelusage.FromContext(ctx).MarkNotReported(cfg.name)
	}

	if e.step.Container != nil {
		return e.runContainerOnce(ctx, cfg)
	}

	if hasRootContainer {
		return e.runSharedContainerOnce(ctx, cfg)
	}

	return e.runSubprocessOnce(ctx, cfg)
}

func rootContainerConfigured(ctx context.Context) bool {
	env, ok := runtime.LookupEnv(ctx)
	return ok && env.DAG != nil && env.DAG.Container != nil
}

// containerOutputFilePath returns the path of the output file of a step in its
// container, or an empty path for a step that runs its CLI on the host or in
// a sandbox.
func containerOutputFilePath(ctx context.Context, step ir.Step) string {
	if step.Container == nil && !rootContainerConfigured(ctx) {
		return ""
	}
	return dockerexec.NewOutputFilePath()
}

// containerOutputFile returns the output file of the step attempt of ctx for
// the CLI in its container, or nil for the correction of a typed reply, which
// must keep what the task wrote.
func (e *harnessExecutor) containerOutputFile(ctx context.Context) *dockerexec.OutputFile {
	if e.correction != "" {
		return nil
	}
	return dockerexec.StepOutputFile(ctx)
}

// runSubprocessOnce runs the agent CLI as a subprocess of the host or, for a
// sandboxed step, of its sandbox (the non-container path). An attempt on a
// model connection runs it through the relay of the attempt, which reads
// the usage of its models from the answers; one on the CLI's own sign-in has
// the CLI export that usage to a receiver of the attempt, when the CLI can.
func (e *harnessExecutor) runSubprocessOnce(ctx context.Context, cfg providerConfig) (*os.File, error) {
	program := cfg.binaryName()
	if e.sandbox != nil {
		var err error
		if program, err = e.sandboxProgram(ctx, cfg, e.workDir); err != nil {
			e.exitCode = 1
			return nil, err
		}
	}
	at, err := e.startAttempt(ctx, cfg, nil)
	if err != nil {
		e.exitCode = 1
		return nil, err
	}
	defer at.close(ctx)
	turn, err := e.startChatTurn(ctx, cfg.cli, e.effectivePrompt(), true)
	if err != nil {
		e.exitCode = 1
		return nil, err
	}
	defer turn.close(ctx)
	cfg, stderr, conn := at.cfg, at.stepLog, at.conn
	if conn == nil {
		if at.usage = startUsageReceiver(ctx, cfg, stderr); at.usage != nil {
			defer at.usage.close()
			cfg.args = append(slices.Clone(cfg.args), at.usage.args()...)
		}
	}
	if e.correction == "" && (e.step.HarnessMCPServers != nil || e.questions != nil) {
		if at.gateway, err = e.startAttemptGateway(ctx, cfg, stderr, at.files); err != nil {
			e.exitCode = 1
			return nil, err
		}
		defer at.gateway.close()
	}

	// A stopped step reports the stop, not a failure of the command that it
	// no longer starts.
	if e.isStopRequested() {
		return nil, context.Canceled
	}
	tw := runtime.NewOutputTail(ctx, stderr)
	args, stdin, err := cfg.buildInvocation(e.effectivePrompt(), e.turnScript())
	if err != nil {
		e.exitCode = 1
		return nil, err
	}
	// Another step can fetch a secret while the CLI runs (Spec 103).
	masker := newStepMasker(ctx, append(runSecrets(ctx), at.secrets()...))
	defer runtime.GetEnv(ctx).RunSecrets.Watch(masker.Add)()
	view := newLiveView(cfg, stderr, masker)
	args = slices.Concat(view.args(), args, turn.args())
	if at.gateway != nil {
		args = slices.Concat(at.gateway.args, args)
	}
	if e.skillDir != "" && cfg.skillAgent != nil && cfg.skillAgent.DirOption != "" {
		args = slices.Concat([]string{cfg.skillAgent.DirOption, sandboxSkillsDir}, args)
	}
	// The owner of the sandbox can take long to answer, and a stop takes
	// the lock, so the command in the sandbox is made before it.
	var boxed *guest.Cmd
	var signIn sandboxstep.SignIn
	if e.sandbox != nil {
		access := at.access()
		for _, path := range e.promptFiles() {
			access.Shares = append(access.Shares, client.Share{Path: path, ReadOnly: true})
		}
		env := at.environ(e.sandbox.Env())
		if at.conn == nil {
			if signIn, err = e.sandbox.SignIn(at.cfg.cli); err != nil {
				e.exitCode = 1
				return nil, fmt.Errorf("harness: %w", err)
			}
			env = append(env, signIn.Env...)
			access.Shares = append(access.Shares, signIn.Shares...)
		}
		cli := sandboxCLI{
			args: append([]string{program}, args...), env: env, stdin: stdin,
			dir: e.workDir, access: access, links: signIn.Links, stderr: tw,
		}
		if boxed, err = e.sandboxCommand(ctx, at.files, cli, turn); err != nil {
			e.exitCode = 1
			return nil, err
		}
	}

	e.mu.Lock()
	// Checked under the lock that registers the backend, so a stop either
	// keeps it from starting or finds it to stop.
	if e.stopRequested {
		e.mu.Unlock()
		return nil, context.Canceled
	}
	e.stderrTail = tw

	stdout, err := newStdoutSpool()
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, fmt.Errorf("harness: failed to create stdout spool: %w", err)
	}

	var start func() (stepprocess.Process, error)
	if boxed != nil {
		boxed.Stdout = stdout
		start = func() (stepprocess.Process, error) { return stepprocess.StartSandboxed(ctx, boxed), nil }
	} else if start, err = e.hostStart(ctx, cfg, at, args, stdin, stdout, tw, turn); err != nil {
		e.exitCode = 1
		_ = cleanupStdoutSpool(stdout)
		e.mu.Unlock()
		return nil, err
	}

	out, err := e.startAndWaitLocked(ctx, start, stdout, tw, turn, view)
	// The CLI has exited, so the relay settles the reason that the gateway
	// gave the latest request, and the relay or the receiver the usage of
	// every model request, whatever the outcome of the attempt.
	var reason error
	if conn != nil {
		reason = conn.settle()
	}
	if !conn.meteredUsage() && !at.usage.settle(ctx) {
		modelusage.FromContext(ctx).MarkNotReported(cfg.name)
	}
	var missed error
	if err == nil && at.gateway != nil {
		missed = at.gateway.missed()
	}
	if turn != nil {
		if keepErr := turn.keep(ctx, err == nil && missed == nil, e.turnReply(turn.reply), masker.MaskString); keepErr != nil {
			e.exitCode = 1
			_ = cleanupStdoutSpool(out)
			return nil, errors.Join(err, missed, keepErr)
		}
	}
	if missed != nil {
		e.exitCode = 1
		_ = cleanupStdoutSpool(out)
		return nil, missed
	}
	if err != nil && conn != nil {
		return out, conn.failed(err, reason)
	}
	if err != nil && e.sandbox != nil {
		return out, e.signInHint(cfg, signIn, err)
	}
	return out, err
}

// signInHint adds to err, the failure of an attempt in the sandbox of the
// step, how to give its CLI a sign-in or a key, when the CLI said that it
// has neither. signIn is what the attempt got of the sign-in that Dagu
// keeps.
func (e *harnessExecutor) signInHint(cfg providerConfig, signIn sandboxstep.SignIn, err error) error {
	if cfg.cli == nil || cfg.cli.Sandbox == nil || cfg.cli.Sandbox.NotSignedIn == "" || !strings.Contains(err.Error(), cfg.cli.Sandbox.NotSignedIn) {
		return err
	}
	if hint := e.sandbox.NotSignedIn(cfg.cli, cfg.binaryName(), signIn); hint != "" {
		return fmt.Errorf("%w\n%s", err, hint)
	}
	return err
}

// hostStart returns the start of the CLI of attempt at on the host, with
// the variables and the files of its connection, usage receiver, gateway,
// and chat turn, any of which can be nil.
func (e *harnessExecutor) hostStart(ctx context.Context, cfg providerConfig, at *cliAttempt, args []string, stdin []byte,
	stdout *os.File, stderr io.Writer, turn *chatTurn,
) (func() (stepprocess.Process, error), error) {
	cmd, err := e.invocationCommand(ctx, cfg, args, stdin, stdout, stderr)
	if err != nil {
		return nil, err
	}
	cmd.Env = at.environ(cmd.Env)
	if cmd.Dir != "" {
		if err := os.MkdirAll(cmd.Dir, workingDirMode); err != nil {
			return nil, fmt.Errorf("harness: failed to create working directory: %w", err)
		}
	}
	if err := e.placeTurn(ctx, turn, at.files, cmd); err != nil {
		return nil, err
	}
	return startHost(ctx, cmd, turn), nil
}

// startHost returns the start of cmd on the host for startAndWaitLocked,
// which records the process in turn.
func startHost(ctx context.Context, cmd *exec.Cmd, turn *chatTurn) func() (stepprocess.Process, error) {
	return func() (stepprocess.Process, error) {
		process, err := stepprocess.StartHost(ctx, cmd)
		if err != nil {
			return nil, err
		}
		turn.started(process.PID())
		return process, nil
	}
}

// sandboxProgram returns the program by which the sandbox of the step runs
// the CLI of an attempt in dir, as Sandbox.AgentCLI takes it (Spec 117,
// "Agents"). A stop ends the download of a build of the CLI.
func (e *harnessExecutor) sandboxProgram(ctx context.Context, cfg providerConfig, dir string) (string, error) {
	var program string
	err := e.gate.Do(ctx, func(ctx context.Context) (err error) {
		program, err = e.sandbox.AgentCLI(ctx, dir, cfg.binaryName())
		return err
	})
	switch {
	case errors.Is(err, stepprocess.ErrStoppedBeforeStart):
		return "", err
	case err != nil:
		return "", fmt.Errorf("%s: %w", e.errorPrefix(), err)
	}
	return program, nil
}

// sandboxCLI is the command of the CLI of an attempt in the sandbox of the
// step.
type sandboxCLI struct {
	// args are the program of the CLI in the sandbox and its arguments.
	args []string
	// env holds the variables of the command, and stdin its input, or nil.
	env   []string
	stdin []byte
	// dir is the working directory of the command. Only a command in the
	// working directory of the step sees the folders of the step.
	dir string
	// access is what the command reaches of the host, besides the
	// conversation of its turn and the skills of the step. It holds the
	// folders of the attempt from before the command is made, so not the
	// private one of the conversation.
	access client.Access
	// links are the symbolic links that the command sees in the sandbox.
	links  []guest.Link
	stderr io.Writer
}

// sandboxCommand returns the command of cli, the CLI of an attempt with
// files, for turn, which can be nil. The command gets the variables of cli
// but those that turn refuses, and sees the conversation of turn and the
// skills of the step. The caller sets its standard output.
func (e *harnessExecutor) sandboxCommand(ctx context.Context, files *attemptFiles, cli sandboxCLI, turn *chatTurn) (*guest.Cmd, error) {
	env := turn.environ(cli.env)
	conversation, err := turn.placeInSandbox(ctx, env, cli.dir, files)
	if err != nil {
		return nil, err
	}
	access := cli.access
	access.Shares = append(access.Shares, conversation...)
	if e.skillDir != "" {
		access.Shares = append(access.Shares, client.Share{Path: sandboxSkillsDir, Source: e.skillDir})
	}
	cmd, err := e.sandbox.CommandIn(ctx, cli.dir, access, cli.args)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", e.errorPrefix(), err)
	}
	cmd.Env = env
	cmd.Links = cli.links
	cmd.Stderr = cli.stderr
	if cli.stdin != nil {
		cmd.Stdin = bytes.NewReader(cli.stdin)
	}
	return cmd, nil
}

// promptFiles returns the files of the host that the prompt of a harness.run
// step names for the CLI to read: the output of the repeat check that failed,
// and the stdout log of the run that a person pushed back.
func (e *harnessExecutor) promptFiles() []string {
	var files []string
	if e.repeatCheck != nil {
		files = append(files, e.repeatCheck.OutputFile)
	}
	if e.pushBackIteration > 0 && e.pushBackPreviousStdout != "" {
		files = append(files, e.pushBackPreviousStdout)
	}
	return files
}

func (e *harnessExecutor) invocationCommand(ctx context.Context, cfg providerConfig, args []string, stdin []byte, stdout *os.File, stderr io.Writer) (*exec.Cmd, error) {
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
		cmd.Stdin = bytes.NewReader(stdin)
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
	tw := runtime.NewOutputTail(ctx, e.stderrWriter())
	e.stderrTail = tw

	args, stdin, err := cfg.buildInvocation(e.effectivePrompt(), e.turnScript())
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, err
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
	userEnv := containerUserEnv(env)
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

	dcfg.Identity = env.Identity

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
		ec, re := cli.Run(runCtx, runCmd, stdin, stdout, tw, e.containerOutputFile(ctx))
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
		stdoutTail, tailErr := readSpoolTail(ctx, stdout)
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
	tw := runtime.NewOutputTail(ctx, e.stderrWriter())
	e.stderrTail = tw

	args, stdin, err := cfg.buildInvocation(e.effectivePrompt(), e.turnScript())
	if err != nil {
		e.exitCode = 1
		e.mu.Unlock()
		return nil, err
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

	defer cli.RemoveIdentityConfig(ctx, env.Identity)
	runCmd := append([]string{cfg.binaryName()}, args...)
	exitCode, runErr := cli.Exec(runCtx, runCmd, stdin, stdout, tw, dockerexec.ExecOptions{
		Env:               sharedContainerHarnessEnv(containerUserEnv(env)),
		Identity:          env.Identity,
		Direct:            true,
		TerminateOnCancel: true,
		OutputFile:        e.containerOutputFile(ctx),
	})
	e.exitCode = exitCode
	if runErr != nil {
		if ctx.Err() != nil && (errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded)) {
			e.exitCode = 124
		} else if exitCode == 0 {
			e.exitCode = exitCodeFromError(runErr)
		}
		stdoutTail, tailErr := readSpoolTail(ctx, stdout)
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

// containerUserEnv returns the variables of the user for a container, without
// the DAG_DIR that Dagu gives the run, a path of the host.
func containerUserEnv(env runtime.Env) map[string]string {
	envs := env.UserEnvsMap()
	if envs[runenv.EnvKeyDAGDir] == env.DAGDir {
		delete(envs, runenv.EnvKeyDAGDir)
	}
	return envs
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

// startAndWaitLocked starts the process of a CLI, waits for it to end, and
// returns stdout, the spool that the process writes to, in the form of the
// stdout of the step. turn is the turn of a conversation and view the live
// view of the attempt, either of which can be nil. The caller holds e.mu,
// which it releases.
func (e *harnessExecutor) startAndWaitLocked(ctx context.Context, start func() (stepprocess.Process, error), stdout *os.File, tw *executor.TailWriter, turn *chatTurn, view *liveView) (*os.File, error) {
	process, err := start()
	if err != nil {
		e.exitCode = exitCodeFromError(err)
		_ = cleanupStdoutSpool(stdout)
		e.mu.Unlock()
		return nil, formatProcessFailure(err, tw.Tail(), "")
	}
	e.process = process
	provisioning := e.skillCancel != nil
	e.mu.Unlock()
	view.follow(stdout)

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- process.Wait()
	}()

	select {
	case <-ctx.Done():
		req := cmdutil.StopRequest{Intent: cmdutil.ForceTermination(), Reason: cmdutil.StopReasonTimeout}
		if provisioning {
			// Internal cleanup must not overwrite the externally requested stop code.
			_ = process.Stop(req)
		} else {
			_ = e.stop(req)
		}
		<-waitDone
		view.end()
		e.exitCode = 124
		_ = cleanupStdoutSpool(stdout)
		return nil, ctx.Err()
	case err := <-waitDone:
		view.end()
		turn.exit(err, e.isStopRequested())
		stdout, viewErr := view.reply(stdout)
		if viewErr != nil {
			e.exitCode = 1
			_ = cleanupStdoutSpool(stdout)
			return nil, errors.Join(err, viewErr)
		}
		if replyErr := turn.readReply(stdout, outputLimit(ctx)); replyErr != nil {
			e.exitCode = 1
			_ = cleanupStdoutSpool(stdout)
			return nil, replyErr
		}
		if err != nil {
			e.exitCode = exitCodeFromError(err)
			stdoutTail, tailErr := readSpoolTail(ctx, stdout)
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
	if err := checkArgs(configs); err != nil {
		return nil, err
	}
	for _, use := range uses {
		useModelConnection(&configs[use.Attempt], use)
	}
	if step.Sandboxed() {
		if err := sandboxAttempts(step, configs); err != nil {
			return nil, err
		}
	}

	prompt := extractPrompt(step)
	for i := range configs {
		if len(skills) == 0 && len(workDirSkills(step, configs[i])) == 0 {
			continue
		}
		if err := configureSkillProvider(&configs[i], len(skills) > 0); err != nil {
			return nil, err
		}
		if err := validateSkillWorkingDirectory(configs[i], env.WorkingDir); err != nil {
			return nil, err
		}
	}
	if err := checkMCPServers(step, env.DAG, configs, prompt); err != nil {
		return nil, err
	}

	e := &harnessExecutor{
		stdout:        os.Stdout,
		stderr:        os.Stderr,
		step:          step,
		configs:       configs,
		skills:        skills,
		projectSkills: workDirSkills(step, configs[0]),
		prompt:        prompt,
		script:        step.Script,
		workDir:       env.WorkingDir,
	}
	if step.AskUser {
		e.questions = &agenttools.Questions{}
	}
	if step.AgentRun != nil {
		return newAgentHarness(ctx, e)
	}
	return e, nil
}

// sandboxAttempts readies the attempts of a sandboxed step, configs, to run
// in its sandbox (Spec 117, "Agents"): each CLI of harness.run gets the
// options with which it works without asking. One of agent.run gets none,
// since a sandbox does not change what the step grants it. It fails for
// what runs on the host, which the load of the DAG refuses.
func sandboxAttempts(step ir.Step, configs []providerConfig) error {
	for i := range configs {
		cfg := &configs[i]
		switch {
		case cfg.definition != nil && cfg.definition.Protocol == ir.HarnessProtocolACP:
			return fmt.Errorf("harness: the ACP agent %q cannot run in a sandbox", cfg.name)
		case cfg.mode.Required:
			return errors.New("harness: managed OpenCode cannot run in a sandbox")
		case cfg.cli != nil && step.AgentRun == nil:
			cfg.flags = cfg.cli.Sandbox.UnattendedOptions(cfg.flags)
		}
	}
	return nil
}

// workDirSkills returns the skills of the skills directory that an attempt
// of step with cfg gets in the working directory: those of a harness.run
// step, and those of an agent.run step whose provider, that of cfg, takes
// them there (Spec 091 "Skills").
func workDirSkills(step ir.Step, cfg providerConfig) []ir.SkillEntry {
	run := step.AgentRun
	if run == nil {
		return step.HarnessSkills
	}
	if _, ok := cfg.provider().Skills().(agentcli.SkillWorkDir); !ok || run.CLI == nil {
		return nil
	}
	return run.CLI.Skills
}

// dropInheritedRemoteOptions removes DAG-level options that a step inherited
// before its provider resolved to a remote ACP agent, which accepts none.
// Options set on the step itself remain, so the attempt still rejects them.
// A DAG-level session is dropped for any ACP agent, local or remote.
func dropInheritedRemoteOptions(cfg *providerConfig, metadata map[string]any) {
	if cfg.definition == nil || cfg.definition.Protocol != ir.HarnessProtocolACP {
		return
	}
	remote := cfg.definition.IsRemote()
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
		if key == acpSessionKey || (remote && !agentcli.IsReservedKey(key)) {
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
		if err == nil {
			err = takeArgs(attempts[i])
		}
		if err != nil {
			if i == 0 {
				return nil, err
			}
			return nil, fmt.Errorf("harness: invalid fallback[%d]: %w", i-1, err)
		}
		if resolved.definition == nil || resolved.definition.Protocol != ir.HarnessProtocolACP {
			// Only an ACP agent takes these as opaque strings; a CLI keeps the coercion of its flags.
			for _, key := range []string{acpSessionKey, acpSessionConfigKey} {
				if value, ok := attempts[i][key]; ok {
					attempts[i][key] = normalizeConfigValue(value)
				}
			}
		}
		resolved.flags = mergeProviderDefaultConfig(resolved.cli, attempts[i])
		if managed := resolved.provider().Invocation().Managed; managed != nil {
			mode, managedErr := managed(resolved.flags)
			if managedErr != nil {
				if i == 0 {
					return nil, managedErr
				}
				return nil, fmt.Errorf("harness: invalid fallback[%d]: %w", i-1, managedErr)
			}
			resolved.mode = mode
		}
		configs = append(configs, resolved)
	}

	return configs, nil
}

// checkArgs fails when an attempt of configs holds args beside a key that
// its provider cannot take (Spec 067 "Arguments"). It runs once the
// provider of each attempt has resolved and the options that a remote ACP
// agent does not inherit are gone.
func checkArgs(configs []providerConfig) error {
	for i, cfg := range configs {
		if err := cfg.provider().ArgsError(cfg.flags); err != nil {
			if i == 0 {
				return err
			}
			return fmt.Errorf("harness: invalid fallback[%d]: %w", i-1, err)
		}
	}
	return nil
}

// takeArgs replaces args in attempt with its strings, which Invocation.Flags
// passes as written.
func takeArgs(attempt map[string]any) error {
	if _, ok := attempt[ir.HarnessArgsKey]; !ok {
		return nil
	}
	args, err := ir.HarnessArgs(attempt)
	if err != nil {
		return fmt.Errorf("harness: %w", err)
	}
	attempt[ir.HarnessArgsKey] = args
	return nil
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
	provider := agentcli.Resolve(providerName, defs)
	switch {
	case provider.Definition != nil:
		return providerConfig{name: providerName, definition: cloneDefinition(provider.Definition)}, nil
	case provider.CLI != nil:
		return providerConfig{name: providerName, cli: provider.CLI}, nil
	}
	return providerConfig{}, fmt.Errorf("harness: unknown provider %q; registered: %v", providerName, knownProviders(defs))
}

func mergeProviderDefaultConfig(cli *agentcli.CLI, cfg map[string]any) map[string]any {
	merged := cloneConfigMap(cfg)
	if cli == nil {
		return merged
	}
	defaults := maps.Clone(cli.Harness.Defaults)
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
		// ACP session IDs and option values are opaque strings: "001" stays
		// "001". So is each argument of args, which the CLI gets as written.
		if key == acpSessionKey || key == acpSessionConfigKey || key == ir.HarnessArgsKey {
			normalized[key] = cloneConfigValue(value)
			continue
		}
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
		if len(step.Commands) > 0 || step.AgentRun != nil && step.AgentRun.Prompt != "" {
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

// provider returns the provider of the attempt.
func (cfg providerConfig) provider() agentcli.Provider {
	return agentcli.Provider{Name: cfg.name, Definition: cfg.definition, CLI: cfg.cli}
}

// invocation returns how the attempt runs its CLI.
func (cfg providerConfig) invocation() agentcli.Invocation {
	return cfg.provider().Invocation()
}

func (cfg providerConfig) binaryName() string {
	return cfg.invocation().Binary
}

func (cfg providerConfig) buildInvocation(prompt, script string) ([]string, []byte, error) {
	args, stdin, err := cfg.invocation().Args(agentcli.Attempt{Options: cfg.flags, Args: cfg.args}, prompt, script)
	if err != nil {
		return nil, nil, fmt.Errorf("harness: %w for provider %q", err, cfg.name)
	}
	return args, stdin, nil
}

func knownProviders(defs ir.HarnessDefinitions) []string {
	known := make(map[string]struct{})
	for _, name := range agentcli.Names() {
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

func cleanupStdoutSpool(file *os.File) error {
	if file == nil {
		return nil
	}

	name := file.Name()
	closeErr := file.Close()
	removeErr := fileutil.Remove(name)
	if closeErr != nil {
		return closeErr
	}
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return removeErr
	}
	return nil
}

// readSpoolTail returns the end of file for the error of the step.
func readSpoolTail(ctx context.Context, file *os.File) (string, error) {
	if file == nil {
		return "", nil
	}
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	tw := runtime.NewOutputTail(ctx, io.Discard)
	if err := tw.WriteEnd(file, info.Size()); err != nil {
		return "", err
	}
	return strings.TrimRight(tw.Tail(), "\r\n"), nil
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

// isExitStatus reports whether err, the error of the end of a process on
// the host or in a sandbox, tells how the process exited.
func isExitStatus(err error) bool {
	_, onHost := errors.AsType[*exec.ExitError](err)
	_, inSandbox := errors.AsType[*guest.ExitError](err)
	return onHost || inSandbox
}

func exitCodeFromError(err error) int {
	if err == nil {
		return 0
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	if exitErr, ok := errors.AsType[*guest.ExitError](err); ok {
		return exitErr.Code
	}
	return 1
}

func init() {
	caps := registry.ExecutorCapabilities{
		Command:          true,
		Script:           true,
		Container:        true,
		Identity:         true,
		Sandbox:          true,
		WritesOutputFile: true,
		OutputFilePath:   containerOutputFilePath,
	}
	executor.RegisterExecutor("harness", newHarness, validateHarnessStep, caps)
}
