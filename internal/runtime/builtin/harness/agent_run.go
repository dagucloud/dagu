// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agentrun"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/modelusage"
	"github.com/dagucloud/dagu/v2/internal/runtime/resourcelimit"
)

// The executor of an agent.run step (Spec 091). The step runs as harness.run
// on its model connection: the adapter of its provider points the CLI at the
// relay of the attempt (Spec 093). The agent of the provider builds the
// command of the CLI and reads its stdout, and the executor keeps the raw
// stream of the CLI and takes the result and the failure kind of the attempt
// from that stream. A step with output_schema writes its typed result to
// stdout, from which the step publishes each property.

var _ executor.OutputsProvider = (*agentHarness)(nil)
var _ executor.DeclaredOutputsProvider = (*agentHarness)(nil)
var _ executor.StdoutLogAware = (*agentHarness)(nil)
var _ executor.SkillDefinitionProvider = (*agentHarness)(nil)
var _ executor.ToolDefinitionProvider = (*agentHarness)(nil)
var _ executor.SubRunProvider = (*agentHarness)(nil)

const (
	// agentStreamSuffix ends the name of the file that holds the raw stream
	// of the CLI, next to the stdout log of the step.
	agentStreamSuffix = logpath.AgentStreamSuffix
)

// Reasons of a failed attempt of Spec 091, "Failure kinds".
const (
	reasonInterrupted = "interrupted"
	reasonMCPConfig   = "mcp_config"
	reasonCommand     = "command"
	reasonJSONSchema  = "json_schema"
	reasonStdout      = "stdout"
)

// agentHarness runs an agent.run step.
type agentHarness struct {
	*harnessExecutor
	// cli is the built-in CLI of the step's provider, or nil for an entry of
	// harnesses. agent runs the provider, or is nil for an ACP entry, and
	// driver is the driver of a CLI that agent.run drives, or nil.
	cli    *agentcli.CLI
	agent  agentcli.Agent
	driver *agentcli.Driver
	// schema checks the typed result. It is nil when the step has no
	// output_schema.
	schema *agentrun.ResultSchema
	// toolCalls are the normalized tool calls of a successful attempt. They
	// are nil before the attempt succeeds.
	toolCalls []string
	// stdoutLog is the stdout log of the step, or "" when it has none.
	stdoutLog string
	// skills records the skills that the attempt gave the agent.
	skills []ir.SkillDefinition
	// tools records the effective catalog of the tool bridge, and subRuns
	// the child run of each call of the bridge.
	tools   []ir.ToolDefinition
	subRuns []ir.SubDAGRun
}

// newAgentHarness returns the executor of the agent.run step of base. The
// step fails before its CLI starts on a worker whose coordinator does not run
// agent.run there.
func newAgentHarness(ctx context.Context, base *harnessExecutor) (executor.Executor, error) {
	// A run on a worker streams its logs to the coordinator.
	if rCtx, ok := runtime.LookupDAGContext(ctx); ok && rCtx.LogWriterFactory != nil && !rCtx.AgentRunOnWorker {
		return nil, fmt.Errorf("step %q: %w", base.step.Name, runtime.ErrAgentRunWithoutCoordinator)
	}
	provider := base.configs[0].provider()
	agent := &agentHarness{harnessExecutor: base, cli: provider.CLI, agent: provider.Agent(), driver: provider.Driver()}
	if base.step.HasOutputSchema() {
		schema, err := agentrun.NewResultSchema(base.step.OutputSchema)
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", base.step.Name, err)
		}
		agent.schema = schema
	}
	return agent, nil
}

// GetOutputs implements executor.OutputsProvider. A successful attempt of a
// driven CLI publishes tool_calls. A text or ACP agent, whose tool calls
// Dagu cannot tell, and a failed attempt publish nothing.
func (a *agentHarness) GetOutputs() map[string]any {
	if a.toolCalls == nil {
		return nil
	}
	return map[string]any{ir.AgentToolCallsOutput: a.toolCalls}
}

// GetSkillDefinitions implements executor.SkillDefinitionProvider: the name,
// the description and the hash of each skill that the step mounted.
func (a *agentHarness) GetSkillDefinitions() []ir.SkillDefinition { return a.skills }

// GetToolDefinitions implements executor.ToolDefinitionProvider: the
// effective catalog of the tool bridge, each tool with its source dag:<name>.
func (a *agentHarness) GetToolDefinitions() []ir.ToolDefinition { return a.tools }

// GetSubRuns implements executor.SubRunProvider: the child run of each call
// of the tool bridge.
func (a *agentHarness) GetSubRuns() []ir.SubDAGRun { return a.subRuns }

// SetStdoutLog implements executor.StdoutLogAware: the stream file goes
// next to the stdout log.
func (a *agentHarness) SetStdoutLog(path string) { a.stdoutLog = path }

// PublishesDeclaredOutputs implements executor.DeclaredOutputsProvider.
func (a *agentHarness) PublishesDeclaredOutputs() bool { return true }

// Run makes one attempt of the CLI. A retry of the step is a new execution
// that retry_policy starts.
func (a *agentHarness) Run(ctx context.Context) error {
	err := a.run(ctx)
	a.exitCode = 0
	if err != nil {
		a.exitCode = 1
		if agentErr, ok := executor.AsAgentError(err); ok {
			a.exitCode = agentErr.ExitCode()
		}
	}
	return err
}

func (a *agentHarness) run(ctx context.Context) error {
	// The check depends on the host that runs the step, so it runs here and
	// not when Dagu loads the DAG.
	if a.driver != nil && a.driver.Preflight != nil {
		if err := a.driver.Preflight(); err != nil {
			return err
		}
	}
	secrets := runSecrets(ctx)
	prompt, system, err := a.resolveText(ctx, secrets)
	if err != nil {
		return err
	}
	withSkills, err := a.provisionWorkDirSkills(ctx, prompt, secrets)
	if err != nil {
		return err
	}
	if !a.step.HoldsConversation() || a.chatMessage == nil {
		// A message goes as written. The first turn of its conversation
		// holds the list of the skills.
		prompt = withSkills
	}
	if a.agent == nil {
		return a.runACPAgent(ctx, prompt)
	}
	turn, err := a.startChatTurn(ctx, a.cli, prompt, false)
	if err != nil {
		return err
	}
	defer turn.close(ctx)
	at, err := a.prepare(ctx, prompt, system, secrets, turn)
	if err != nil {
		return err
	}
	defer a.closeAttempt(ctx, at)
	exitCode, waitErr, err := a.execute(ctx, at)
	if err != nil {
		return err
	}
	err = a.outcome(ctx, at, exitCode, waitErr)
	if turn == nil {
		return err
	}
	return errors.Join(err, turn.keep(ctx, err == nil, a.turnReply(at.reply), at.masker.MaskString))
}

// agentAttempt is one attempt of an agent.run step: what its preparation
// started, which closeAttempt ends, and the command of its CLI.
type agentAttempt struct {
	*cliAttempt
	// masker masks the secrets of the run and those of the relay, the
	// gateway and the bridge of the attempt.
	masker *masking.Masker
	// calls records each call that the gateway and the bridge admit.
	calls        *agenttools.CallLog
	gateway      *agenttools.MCPListener
	closeGateway func()
	bridge       *agenttools.Bridge
	in           agentcli.Input
	command      agentcli.Command
	// watched are the loopback servers whose connection the CLI reports
	// while it runs.
	watched []string
	// spool holds the stdout of the CLI.
	spool *os.File
	// turn is the turn of a chat step, or nil, and reply the text of the
	// final answer of its CLI.
	turn  *chatTurn
	reply string
}

// resolveText returns the prompt and the system text of the step with their
// value references of Spec 003 resolved, with no command substitution. The
// arguments of the CLI hold none of secrets (Spec 091): a reference to the
// output of another step can carry one that the load cannot see, and a
// shell pattern passes as written. The prompt of a turn of a chat step that
// answers a message is the message as written, and that of a turn of a step
// that holds a conversation after a push-back has its feedback.
func (a *agentHarness) resolveText(ctx context.Context, secrets []string) (prompt, system string, err error) {
	run := a.step.AgentRun
	if prompt, err = runtime.ResolveString(ctx, run.Prompt, cmnvalue.WorkflowField("prompt")); err != nil {
		return "", "", fmt.Errorf("agent.run: resolve the prompt: %w", err)
	}
	switch {
	case a.step.HoldsConversation() && a.chatMessage != nil:
		prompt = a.chatMessage.Content
	case a.step.HoldsConversation():
		prompt = a.withPushBack(prompt)
	}
	if system, err = runtime.ResolveString(ctx, run.System, cmnvalue.WorkflowField("system")); err != nil {
		return "", "", fmt.Errorf("agent.run: resolve the system text: %w", err)
	}
	// The model of the connection of the attempt, with its references
	// resolved.
	checked := []struct{ field, text string }{{"prompt", prompt}, {"system", system}, {"model", a.configs[0].model}}
	if run.CLI != nil && run.CLI.Builtin != nil && run.CLI.Builtin.Shell != nil {
		for _, list := range []struct {
			field    string
			patterns []string
		}{{"allow", run.CLI.Builtin.Shell.Allow}, {"deny", run.CLI.Builtin.Shell.Deny}} {
			for i, pattern := range list.patterns {
				checked = append(checked, struct{ field, text string }{fmt.Sprintf("tools.builtin.shell.%s[%d]", list.field, i), pattern})
			}
		}
	}
	for _, arg := range checked {
		if holdsSecret(arg.text, secrets) {
			return "", "", fmt.Errorf("agent.run: the %s holds the value of a secret of the run, which never goes in the arguments of the CLI", arg.field)
		}
	}
	return prompt, system, nil
}

// prepare starts what one attempt with prompt and system needs before its
// CLI starts: the relay of its model connection, the MCP gateway and the
// tool bridge, the MCP config, the skills mount and the working directory,
// and builds the command of the CLI, which runs turn, the turn of a chat
// step, or nil. secrets are the values of the secrets of the run. On an
// error, what it started has ended.
func (a *agentHarness) prepare(ctx context.Context, prompt, system string, secrets []string, turn *chatTurn) (_ *agentAttempt, err error) {
	run := a.step.AgentRun
	var jsonSchema []byte
	if a.schema != nil {
		if jsonSchema, err = jsonutil.MarshalUnescaped(a.step.OutputSchema); err != nil {
			return nil, executor.NewAgentError(ir.AgentKindError, 1, reasonJSONSchema, err)
		}
		// The schema argument is checked as it is passed, in each spelling
		// of a secret that the masker knows, its JSON escapes included.
		if holdsSecret(string(jsonSchema), secrets) {
			return nil, errors.New("agent.run: the output_schema holds the value of a secret of the run, which never goes in the arguments of the CLI")
		}
	}
	registry, err := a.bridgeCatalog(ctx, secrets)
	if err != nil {
		return nil, err
	}
	a.tools = toolDefinitions(registry, secrets)

	var turns *aigateway.TurnLimit
	if relay, ok := a.turns().(agentcli.RelayTurns); ok && run.MaxToolIterations != nil {
		turns = &aigateway.TurnLimit{Max: *run.MaxToolIterations, IsTurn: relay.IsTurn}
	}
	cli, err := a.startAttempt(ctx, a.configs[0], turns)
	if err != nil {
		return nil, err
	}
	at := &agentAttempt{cliAttempt: cli, calls: &agenttools.CallLog{}, closeGateway: func() {}, turn: turn}
	defer func() {
		if err != nil {
			a.closeAttempt(ctx, at)
		}
	}()
	if at.conn != nil {
		secrets = append(secrets, at.conn.relay.Secret())
	} else {
		// A CLI on its own sign-in reports no usage that Dagu reads.
		modelusage.FromContext(ctx).MarkNotReported(at.cfg.name)
	}
	// The gateway and its listener end with the attempt. It starts first, so
	// that the bridge refuses a call whose arguments hold its secret.
	gateway, closeGateway, err := a.startGateway(ctx, registry, at.calls, at.stepLog)
	if err != nil {
		return nil, err
	}
	at.gateway, at.closeGateway = gateway, closeGateway
	if gateway != nil {
		secrets = append(secrets, gateway.Secret())
	}
	// The bridge, its listener and its child runs end with the attempt.
	if at.bridge, err = a.startBridge(ctx, registry, at.calls, secrets); err != nil {
		return nil, err
	}
	if at.bridge != nil {
		secrets = append(secrets, at.bridge.Secret())
	}
	at.masker = newStepMasker(ctx, secrets)
	// The system text lists the skills that the bridge serves, as the system
	// message of Spec 090 does.
	if skillSet := registry.SkillSet(); skillSet != nil {
		system = skillSet.AppendSection(system, at.masker.MaskString)
		// The joined text can spell a secret that neither part holds.
		if holdsSecret(system, runSecrets(ctx)) {
			return nil, errors.New("agent.run: the system text with the list of the skills holds the value of a secret of the run, which never goes in the arguments of the CLI")
		}
	}

	var servers []agentcli.Server
	if at.bridge != nil {
		servers = append(servers, mcpServer(agentcli.BridgeServer, at.bridge, a.step.Timeout))
	}
	if gateway != nil {
		servers = append(servers, mcpServer(agentcli.GatewayServer, gateway, a.step.Timeout))
	}
	// A driven CLI that takes MCP servers gets the delivery also with no
	// server, so that it reaches none of its own.
	var delivery agentcli.Delivery
	if a.driver != nil && a.cli.MCP != nil && a.cli.MCP.Deliver != nil {
		if delivery, err = a.cli.MCP.Deliver(servers, at.files); err != nil {
			return nil, executor.NewAgentError(ir.AgentKindError, 1, reasonMCPConfig, err)
		}
	}
	at.in = agentcli.Input{
		Attempt: agentcli.Attempt{Options: at.cfg.flags, Args: at.cfg.args}, Files: at.files,
		Prompt: prompt, Model: at.cfg.model, Effort: run.Effort, System: system, Tools: run.CLI,
		Servers: servers, MCP: delivery, MaxTurns: run.MaxToolIterations, SchemaJSON: string(jsonSchema),
		Turn: turn.agentTurn(),
	}
	var skills []ir.SkillEntry
	if run.CLI != nil {
		skills = run.CLI.Skills
	}
	mount, err := a.mountSkills(ctx, skills, at.files, at.masker)
	if err != nil {
		return nil, err
	}
	at.in.AgentDir = mount.dir
	// The skills of a driven provider are those that the mount read, or the
	// bridge for one that reads them through tools.
	if a.driver != nil {
		a.skills = skillDefinitions(mount.skills, at.masker)
	}
	if skillSet := registry.SkillSet(); skillSet != nil {
		a.skills = skillSet.Definitions(at.masker.MaskString)
	}
	if at.spool, err = newStdoutSpool(); err != nil {
		return nil, fmt.Errorf("agent.run: create the stdout spool: %w", err)
	}
	if at.in.WorkDir, err = a.attemptWorkDir(at.files); err != nil {
		return nil, fmt.Errorf("agent.run: %w", err)
	}
	if a.driver != nil {
		if at.in.ConfigDir, err = at.files.Home(); err != nil {
			return nil, fmt.Errorf("agent.run: %w", err)
		}
	}
	if at.command, err = a.agent.Command(at.in); err != nil {
		return nil, executor.NewAgentError(ir.AgentKindError, 1, reasonCommand, err)
	}
	at.command.Env = append(at.command.Env, delivery.Env...)
	if a.driver != nil && a.driver.Watch != nil {
		if at.bridge != nil {
			at.watched = append(at.watched, agentcli.BridgeServer)
		}
		if gateway != nil {
			at.watched = append(at.watched, agentcli.GatewayServer)
		}
	}
	return at, nil
}

// closeAttempt ends what the preparation of at started, the latest first,
// and keeps the child runs of its tool bridge.
func (a *agentHarness) closeAttempt(ctx context.Context, at *agentAttempt) {
	if at.spool != nil {
		_ = cleanupStdoutSpool(at.spool)
	}
	if at.bridge != nil {
		_ = at.bridge.Close()
		a.subRuns = at.bridge.SubRuns()
	}
	at.closeGateway()
	at.close(ctx)
}

// execute runs the CLI of at and returns its exit code and the error of its
// process, or err when it did not start.
func (a *agentHarness) execute(ctx context.Context, at *agentAttempt) (exitCode int, waitErr, err error) {
	exitCode, waitErr, err = a.runCLI(ctx, at)
	if at.gateway != nil {
		// The check at start counts only the requests that came before the
		// CLI exited, so the gateway takes no later one.
		_ = at.gateway.Close()
	}
	return exitCode, waitErr, err
}

// outcome reads at, whose CLI exited with exitCode and waitErr, keeps its
// token usage and its stream, and returns nil for a success, whose result
// the step publishes, and the AgentError of a failure.
func (a *agentHarness) outcome(ctx context.Context, at *agentAttempt, exitCode int, waitErr error) error {
	transcript, err := a.parseStream(at.spool, exitCode)
	if err != nil {
		return a.endAttempt(at.stepLog, executor.NewAgentError(ir.AgentKindError, 1, reasonStdout, err))
	}
	at.reply = transcript.Text
	if usage := at.command.Usage; usage != nil {
		transcript.Usage = fileUsage(usage, at.stepLog)
	}
	saveErr := saveStream(ctx, a.step.Name, a.stdoutLog, at.spool, at.masker)

	// The CLI has exited, so the relay settles the reason that the gateway
	// gave the latest request, and the usage of every answer.
	var relayErr error
	if at.conn != nil {
		relayErr = at.conn.settle()
	}
	// The tokens of an attempt count whatever its outcome, a stop included
	// (Spec 093, "Runs"). The relay's reading of the answers stands over
	// what the CLI reports of them.
	if usage := transcript.Usage; usage != nil && !at.conn.meteredUsage() {
		used := *usage
		used.Provider, used.Model = at.cfg.name, at.cfg.model
		modelusage.FromContext(ctx).Add([]ir.ModelUsage{used})
	}
	if ctx.Err() != nil || a.isStopRequested() {
		return a.endAttempt(at.stepLog, executor.NewAgentError(ir.AgentKindError, exitCode, reasonInterrupted,
			errors.Join(ctx.Err(), waitErr, saveErr)))
	}
	relayFailure, _ := errors.AsType[*aigateway.Failure](relayErr)
	outcome := transcript.Outcome
	if outcome.Kind == ir.AgentKindOK && transcript.RelayConfirms && relayFailure != nil {
		// The CLI exited with 0 after a failed model request (Spec 091,
		// "Text and ACP agents").
		outcome = agentcli.Outcome{
			Kind: ir.AgentFailureKind(relayFailure.Reason.Kind()), Reason: string(relayFailure.Reason),
			Detail: "the CLI exited with code 0 after a failed model request",
		}
	}
	// The exited CLI decides the check at start, so the result does not
	// depend on whether the early stop of runCLI came first.
	var missedReason, missed string
	if at.bridge != nil {
		missedReason, missed = reasonBridgeUnavailable, a.driver.BridgeMissed(transcript, at.bridge.Reached())
	}
	if missed == "" && at.gateway != nil {
		missedReason, missed = reasonGatewayUnavailable, a.driver.GatewayMissed(transcript, at.gateway.Reached())
	}
	checkFailed := missed != ""
	if outcome.Kind == ir.AgentKindOK && !checkFailed {
		if saveErr != nil {
			return a.endAttempt(at.stepLog, executor.NewAgentError(ir.AgentKindError, 1, reasonStdout, saveErr))
		}
		if failure := a.succeed(ctx, transcript, at.masker, at.calls); failure != nil {
			return a.endAttempt(at.stepLog, failure)
		}
		return nil
	}

	// A bridge or a gateway that the CLI did not reach fails the attempt
	// with bridge_unavailable or gateway_unavailable; a failure of the kind
	// auth_required or rate_limited keeps its kind (Spec 091, "Check at
	// start").
	kind, reason, detail := outcome.Kind, outcome.Reason, outcome.Detail
	if checkFailed && !keepsAgentKind(kind) {
		kind, reason, detail = ir.AgentKindError, missedReason, missed
	}
	cause := errors.Join(errors.New(detail), saveErr)
	if at.conn == nil {
		return a.endAttempt(at.stepLog, executor.NewAgentError(kind, exitCode, reason, cause))
	}
	// The reason of the relay replaces the kind and the reason of the CLI
	// (Spec 094, "Failure Reasons"), except that provider_error, which names
	// no cause, leaves a kind that the CLI read from the answer. The stderr
	// of the CLI stays in the step log, which masks it.
	cause = at.conn.failed(cause, relayErr)
	if relayFailure != nil {
		failureKind := ir.AgentFailureKind(relayFailure.Reason.Kind())
		generic := relayFailure.Reason == aigateway.ReasonProviderError && keepsAgentKind(kind)
		if !generic && (!checkFailed || keepsAgentKind(failureKind)) {
			kind, reason = failureKind, string(relayFailure.Reason)
		}
	}
	return a.endAttempt(at.stepLog, executor.NewAgentError(kind, exitCode, reason, cause))
}

// turns returns how the CLI of the step keeps max_tool_iterations, or nil.
func (a *agentHarness) turns() agentcli.Turns {
	if a.driver == nil {
		return nil
	}
	return a.driver.Turns
}

// attemptWorkDir returns the working directory of the CLI (Spec 091,
// "Working directory"): that of the step for a provider that agent.run does
// not drive, or for a step that turns on a built-in tool, and an empty
// folder of the attempt otherwise.
func (a *agentHarness) attemptWorkDir(files *attemptFiles) (string, error) {
	if run := a.step.AgentRun; a.driver == nil || run.CLI != nil && len(run.CLI.Builtin.Names()) > 0 {
		return a.workDir, nil
	}
	return files.EmptyDir()
}

// succeed publishes the result of a successful attempt with transcript and,
// for a driven CLI, its tool calls, from those that the loopback servers
// recorded in calls. A text or ACP agent publishes no tool calls, since
// Dagu cannot tell them.
func (a *agentHarness) succeed(ctx context.Context, transcript agentcli.Transcript, masker *masking.Masker, calls *agenttools.CallLog) *executor.AgentError {
	var toolCalls []string
	if a.driver != nil {
		// A tool name comes from the agent, so it can hold the relay secret.
		names := a.driver.ToolCalls(transcript, calls.Calls())
		toolCalls = make([]string, 0, len(names))
		for _, name := range names {
			toolCalls = append(toolCalls, masker.MaskString(name))
		}
	}
	stdout, resultErr := a.resultText(transcript, masker, toolCalls, outputLimit(ctx))
	if resultErr != nil {
		return resultErr
	}
	if stdout != "" {
		if _, err := io.WriteString(a.stdoutWriter(), stdout); err != nil {
			return executor.NewAgentError(ir.AgentKindError, 1, reasonStdout, err)
		}
	}
	a.toolCalls = toolCalls
	return nil
}

// resultText returns the exact text that a successful attempt writes to
// stdout, with its line end, or "" for none: the typed result as one line of
// JSON when the step has output_schema, and else the text of the final
// answer. The typed result comes only from the structured output, never from
// the text. A typed result above limit bytes, the most that the step can
// publish, fails before Dagu decodes it, and the checked text fails when it,
// or its properties with toolCalls, are above limit.
func (a *agentHarness) resultText(result agentcli.Transcript, masker *masking.Masker, toolCalls []string, limit int) (string, *executor.AgentError) {
	if a.schema == nil {
		if result.Text == "" {
			return "", nil
		}
		return result.Text + "\n", nil
	}
	tooLarge := func(size int) *executor.AgentError {
		return executor.NewAgentError(ir.AgentKindError, 1, reasonStdout,
			fmt.Errorf("the typed result needs %d bytes, above max_output_size of %d bytes", size, limit))
	}
	if len(result.Structured) > limit {
		return "", tooLarge(len(result.Structured))
	}
	// The value comes from the agent, so it can hold the relay secret.
	line, err := a.schema.Check(result.Structured, masker.MaskString)
	if err != nil {
		return "", executor.NewAgentError(ir.AgentKindError, 1, string(err.Reason), err.Err)
	}
	// The text leaves Dagu as written, line end included, so a secret that
	// the check kept in any spelling, such as the digits of a number, fails
	// the attempt.
	text := string(line) + "\n"
	if masker.MaskString(text) != text {
		return "", executor.NewAgentError(ir.AgentKindError, 1, reasonStdout,
			errors.New("the typed result holds the value of a secret of the run"))
	}
	outputs, sizeErr := publishedSize(line, toolCalls)
	if sizeErr != nil {
		return "", executor.NewAgentError(ir.AgentKindError, 1, reasonStdout, sizeErr)
	}
	if size := max(len(text), outputs); size > limit {
		return "", tooLarge(size)
	}
	return text, nil
}

// publishedSize returns the size of the outputs that the step publishes from
// line, the checked typed result, with toolCalls.
func publishedSize(line []byte, toolCalls []string) (int, error) {
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	var outputs map[string]any
	if err := decoder.Decode(&outputs); err != nil {
		return 0, err
	}
	outputs[ir.AgentToolCallsOutput] = toolCalls
	data, err := jsonutil.MarshalUnescaped(outputs)
	return len(data), err
}

// outputLimit returns the most bytes that a step of the run can publish.
func outputLimit(ctx context.Context) int {
	if rCtx, ok := runtime.LookupDAGContext(ctx); ok && rCtx.DAG != nil && rCtx.DAG.MaxOutputSize > 0 {
		return rCtx.DAG.MaxOutputSize
	}
	return ir.DefaultMaxOutputSize
}

// runSecrets returns the values of the secrets of the run.
func runSecrets(ctx context.Context) []string {
	env, ok := runtime.LookupEnv(ctx)
	if !ok || env.Scope == nil {
		return nil
	}
	var values []string
	for _, value := range env.Scope.AllSecrets() {
		if value != "" {
			values = append(values, value)
		}
	}
	return values
}

// newStepMasker returns a masker of secrets and of the tokens of the step's
// identities. Unlike a secret of the run, such a token reaches the CLI.
func newStepMasker(ctx context.Context, secrets []string) *masking.Masker {
	masker := masking.NewValueMasker(secrets)
	runtime.GetEnv(ctx).Identity.MaskTokens(masker)
	return masker
}

// requiredEnv names the variables that the CLI needs to run. One that holds
// a secret stays, and the start of the CLI then fails (Spec 103).
var requiredEnv = map[string]bool{
	"HOME": true, "TMPDIR": true, "PATH": true, runenv.EnvKeyDAGUOutputFile: true,
}

// withoutSecretValues returns env without each variable whose value holds one
// of secrets (Spec 103). Such a variable can come from a step of the run that
// the agent step never names, such as the output: variable of an earlier
// step, so the CLI runs without it, and log names each variable once, never
// its value. A variable of requiredEnv stays: the final check of the
// environment of the CLI fails its start instead.
func withoutSecretValues(env, secrets []string, log io.Writer) []string {
	if len(secrets) == 0 {
		return env
	}
	masker := masking.NewValueMasker(secrets)
	kept := make([]string, 0, len(env))
	dropped := make(map[string]bool)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if requiredEnv[key] || !masker.Matches(value) {
			kept = append(kept, entry)
			continue
		}
		if !dropped[key] {
			dropped[key] = true
			_, _ = fmt.Fprintf(log, "agent: the variable %s holds the value of a secret of the run and does not reach the CLI\n", key)
		}
	}
	return kept
}

// holdsSecret reports whether text holds one of secrets, in any spelling that
// masking knows, a value equal to the mask included. It is the one test of a
// secret at the boundary of an agent step (Spec 103).
func holdsSecret(text string, secrets []string) bool {
	return masking.NewValueMasker(secrets).Matches(text)
}

// keepsAgentKind reports whether a failure of kind keeps its kind when the
// CLI did not reach the tool bridge or the MCP gateway, or when the gateway
// gave the latest request provider_error.
func keepsAgentKind(kind ir.AgentFailureKind) bool {
	return kind == ir.AgentKindAuthRequired || kind == ir.AgentKindRateLimited
}

// endAttempt writes the line of a failed attempt to stepLog, and returns
// failure.
func (a *agentHarness) endAttempt(stepLog io.Writer, failure *executor.AgentError) error {
	_, _ = fmt.Fprintf(stepLog, "agent: attempt ended %s\n", failure.Kind)
	return failure
}

// runCLI runs the command of at in its working directory, on the relay of
// its model connection or on the CLI's own sign-in, with its stdout in its
// spool, and keeps the tail of its stderr, which goes to its step log, in
// stderrTail. It returns the exit code and the error of the process, or err
// when the CLI did not start. The step's timeout or cancel stops the CLI
// with the exit code 124. It also stops the CLI once it tells that it did
// not reach one of the watched MCP servers (Spec 091, "Check at start").
func (a *agentHarness) runCLI(ctx context.Context, at *agentAttempt) (exitCode int, waitErr, err error) {
	a.mu.Lock()
	// Checked under the lock that registers the process, so a stop either
	// keeps it from starting or finds it to stop.
	if a.stopRequested {
		a.mu.Unlock()
		return 0, nil, context.Canceled
	}
	tw := executor.NewTailWriterWithEncoding(at.stepLog, 0, runtime.GetEnv(ctx).LogEncodingCharset)
	a.stderrTail = tw
	cmd, err := a.invocationCommand(ctx, at.cfg, at.command.Args, at.command.Stdin, at.spool, tw)
	if err != nil {
		a.mu.Unlock()
		return 0, nil, err
	}
	cmd.Env = withoutSecretValues(cmd.Env, runSecrets(ctx), at.stepLog)
	if at.conn != nil {
		cmd.Env = at.conn.environ(cmd.Env)
	}
	// A variable of the command replaces each of its name: a CLI reads the
	// first.
	for _, entry := range at.command.Env {
		key, value, _ := strings.Cut(entry, "=")
		cmd.Env = setEnv(cmd.Env, key, value)
	}
	cmd.Dir = at.in.WorkDir
	if holdsSecret(cmd.Dir, runSecrets(ctx)) {
		a.mu.Unlock()
		return 0, nil, errors.New("agent.run: the working directory holds the value of a secret of the run, which never reaches the CLI")
	}
	if cmd.Dir != "" {
		if err := os.MkdirAll(cmd.Dir, 0o750); err != nil {
			a.mu.Unlock()
			return 0, nil, fmt.Errorf("harness: failed to create working directory: %w", err)
		}
	}
	if err := a.placeTurn(ctx, at.turn, at.files, cmd); err != nil {
		a.mu.Unlock()
		return 0, nil, err
	}
	process, err := startAgentProcess(cmd, a.step.Name, runSecrets(ctx), at.files.written)
	if err != nil {
		a.mu.Unlock()
		return 0, nil, err
	}
	a.process = process
	at.turn.started(process.PID())
	if guard := resourcelimit.FromContext(ctx); guard != nil {
		if err := guard.AssignProcess(process.PID()); err != nil {
			logger.Warn(ctx, "Resource limits requested but process assignment failed", tag.Error(err))
		}
	}
	a.mu.Unlock()
	defer func() { _ = process.Release() }()

	waitDone := make(chan error, 1)
	go func() { waitDone <- process.Wait() }()
	var unreached chan struct{}
	if servers := at.watched; len(servers) > 0 {
		unreached = make(chan struct{})
		exited := make(chan struct{})
		watched := make(chan struct{})
		defer func() {
			close(exited)
			<-watched
		}()
		go func() {
			defer close(watched)
			if serversUnreached(at.spool.Name(), exited, servers, a.driver.Watch) {
				close(unreached)
			}
		}()
	}
	// stopped tells that Dagu stopped the CLI, which then did not exit on
	// its own.
	stopped := false
	for {
		select {
		case <-ctx.Done():
			_ = a.stop(cmdutil.StopRequest{Intent: cmdutil.ForceTermination(), Reason: cmdutil.StopReasonTimeout})
			<-waitDone
			return 124, ctx.Err(), nil
		case <-unreached:
			// Not a stop of the step: the attempt reports the server.
			unreached = nil
			stopped = true
			_, _ = process.Stop(cmdutil.StopRequest{Intent: cmdutil.ForceTermination()})
		case waitErr := <-waitDone:
			at.turn.exit(waitErr, stopped || a.isStopRequested())
			return exitCodeFromError(waitErr), waitErr, nil
		}
	}
}

// parseStream reads the stream of the CLI that exited with exitCode from
// spool.
func (a *agentHarness) parseStream(spool *os.File, exitCode int) (agentcli.Transcript, error) {
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return agentcli.Transcript{}, err
	}
	return a.agent.Parse(spool, exitCode)
}

// fileUsage returns the token usage that the CLI wrote to file, or nil when
// it wrote none. A file that cannot be read leaves a line in stepLog.
func fileUsage(file *agentcli.UsageFile, stepLog io.Writer) *ir.ModelUsage {
	content, err := fileutil.ReadFile(file.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var usage *ir.ModelUsage
	if err == nil {
		usage, err = file.Decode(content)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stepLog, "agent: read the token usage of the CLI: %v\n", err)
	}
	return usage
}

// saveStream appends the stream of the CLI in spool, masked, to the stream
// file next to stdout, the stdout log of the step, so the file keeps the
// stream of each retry, each ending with a line end. A failed append leaves
// the file as it was, so the next retry starts a new record. A step with no
// stdout log keeps no stream file. When the logs of the run go to another
// host, the stream file of the step goes there too.
func saveStream(ctx context.Context, step, stdout string, spool *os.File, masker *masking.Masker) error {
	info, err := spool.Stat()
	if err != nil || stdout == "" || info.Size() == 0 {
		return err
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if rCtx, ok := runtime.LookupDAGContext(ctx); ok && rCtx.LogWriterFactory != nil {
		return sendStream(ctx, rCtx.LogWriterFactory, step, spool, masker)
	}
	// The step is the only writer of the file. A handle without O_APPEND
	// writes at the end as well, and Windows can truncate it.
	file, err := os.OpenFile(stdout+agentStreamSuffix, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the step log of the run.
	if err != nil {
		return fmt.Errorf("open the stream file: %w", err)
	}
	start, err := file.Seek(0, io.SeekEnd)
	if err == nil {
		if err = appendMasked(file, spool, masker); err != nil {
			err = errors.Join(err, file.Truncate(start))
		}
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("write the stream file: %w", err)
	}
	return nil
}

// sendStream sends the stream of the CLI in spool, masked, as one record of
// the stream file of step to the host that keeps the logs of the run, through
// logs. A host that keeps no stream file fails the save, so no stream is lost
// unseen. The record is masked in a file of this host first, as appendMasked
// ends it with a line end as in a local run. A stop of the step does not stop
// the send, as the stream of an interrupted attempt is kept too.
func sendStream(ctx context.Context, logs runtime.LogWriterFactory, step string, spool *os.File, masker *masking.Masker) error {
	saver, ok := logs.(runtime.AgentStreamSaver)
	if !ok {
		return errors.New("save the stream file: the host that keeps the logs of this run keeps no stream file")
	}
	record, err := os.CreateTemp("", "dagu-agent-stream-*")
	if err != nil {
		return fmt.Errorf("save the stream file: %w", err)
	}
	defer func() {
		_ = record.Close()
		_ = fileutil.Remove(record.Name())
	}()
	if err := appendMasked(record, spool, masker); err != nil {
		return fmt.Errorf("save the stream file: %w", err)
	}
	if _, err := record.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("save the stream file: %w", err)
	}
	if err := saver.SaveAgentStream(context.WithoutCancel(ctx), step, record); err != nil {
		return fmt.Errorf("save the stream file: %w", err)
	}
	return nil
}

// appendMasked appends spool to file through masker, as a step log masks
// its text, and ends it with a line end. The line end that spool lacks
// passes through masker, so it completes no secret that ends with one.
func appendMasked(file, spool *os.File, masker *masking.Masker) error {
	masked := masking.NewLogMaskingWriter(file, masker)
	if _, err := io.Copy(masked, spool); err != nil {
		return err
	}
	ended, err := endsWithLineEnd(spool)
	if err == nil && !ended {
		_, err = masked.Write([]byte("\n"))
	}
	if err = errors.Join(err, masked.Flush()); err != nil {
		return err
	}
	// A mask can take the line end with the secret.
	if ended, err = endsWithLineEnd(file); err == nil && !ended {
		_, err = file.WriteString("\n")
	}
	return err
}

// endsWithLineEnd reports whether file is empty or ends with a line end.
func endsWithLineEnd(file *os.File) (bool, error) {
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return true, err
	}
	last := make([]byte, 1)
	if _, err := file.ReadAt(last, info.Size()-1); err != nil {
		return false, err
	}
	return last[0] == '\n', nil
}
