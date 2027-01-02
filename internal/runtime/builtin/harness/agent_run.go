// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/aigateway"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/agentrun"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/agentstep"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/modelusage"
	"github.com/dagucloud/dagu/v3/internal/runtime/stepprocess"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
)

// The executor of an agent.run step (Spec 091). The step runs as harness.run
// on its model connection: the adapter of its provider points the CLI at the
// relay of the attempt (Spec 093), and without one, the driver of its
// provider gives the CLI the sign-in that it has on the host. The agent of
// the provider builds the command of the CLI and reads its stdout, and the
// executor keeps the raw stream of the CLI and takes the result and the
// failure kind of the attempt from that stream. A step with output_schema
// writes its typed result to stdout, from which the step publishes each
// property.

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
	reasonExit        = "exit"
	reasonInterrupted = "interrupted"
	reasonMCPConfig   = "mcp_config"
	reasonCommand     = "command"
	reasonJSONSchema  = "json_schema"
	reasonStdout      = "stdout"
)

// agentHarness runs an agent.run step.
type agentHarness struct {
	*harnessExecutor
	// provider names the provider of the current attempt, and cli is its
	// built-in CLI, or nil for an entry of harnesses. agent runs the
	// provider, or is nil for an ACP entry, and driver is the driver of a
	// CLI that agent.run drives, or nil.
	provider string
	cli      *agentcli.CLI
	agent    agentcli.Agent
	driver   *agentcli.Driver
	// program is the program by which the sandbox of a sandboxed step runs
	// the CLI of the current attempt.
	program string
	// schema checks the typed result, and reply asks a provider with no
	// schema input for it. Both are nil when the step has no output_schema.
	schema *agentrun.ResultSchema
	reply  *typedReply
	// toolCalls are the normalized tool calls of a successful attempt. They
	// are nil before the attempt succeeds.
	toolCalls []string
	// stdoutLog is the stdout log of the step, or "" when it has none.
	stdoutLog string
	// skills records the skills that the attempt gave the agent.
	skills []ir.SkillDefinition
	// tools records the effective catalog of the tool bridge, and subRuns
	// the child run of each call of the bridge in every attempt.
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
	agent := &agentHarness{harnessExecutor: base}
	if err := agent.useSignIns(ctx); err != nil {
		return nil, err
	}
	agent.setAttempt(base.configs[0])
	if base.step.HasOutputSchema() {
		schema, err := agentrun.NewResultSchema(base.step.OutputSchema)
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", base.step.Name, err)
		}
		agent.schema = schema
		if agent.reply, err = base.stepTypedReply(); err != nil {
			return nil, fmt.Errorf("step %q: %w", base.step.Name, err)
		}
	}
	return agent, nil
}

// useSignIns sets each attempt of a driven CLI without a model connection on
// the sign-in of its CLI, whose driver passes the model and the effort level.
// As on a connection, the step fails before any CLI starts when such an
// attempt needs a model and the references of its model resolve to none, or
// when ai.require_connections refuses the sign-in. The run checks that policy
// before its first step too, but not in a workflow test.
func (a *agentHarness) useSignIns(ctx context.Context) error {
	attempts := ir.HarnessAttempts(a.step.ExecutorConfig.Config)
	for i := range a.configs {
		cfg := &a.configs[i]
		driver := cfg.provider().Driver()
		if driver == nil || cfg.connection != "" {
			continue
		}
		if config.GetConfig(ctx).AI.RequireConnections {
			return fmt.Errorf("step %q: %w: ai.require_connections is on, and %s would use the CLI's own sign-in; set connection",
				a.step.Name, connection.ErrConnectionRequired, cfg.name)
		}
		// The flags of cfg hold a model ID that reads as a number as one.
		model, _ := attempts[i][modelKey].(string)
		cfg.takeModel(model)
		if err := driver.SignIn.ModelError(cfg.name, model); err != nil {
			return fmt.Errorf("step %q: %w", a.step.Name, err)
		}
	}
	return nil
}

// setAttempt makes the provider of cfg that of the next attempt.
func (a *agentHarness) setAttempt(cfg providerConfig) {
	provider := cfg.provider()
	a.provider = cfg.name
	a.cli, a.agent, a.driver = provider.CLI, provider.Agent(), provider.Driver()
}

// typedReply returns the typed reply that the current attempt, of cfg with
// args, asks for: that of the output_schema of the step for a provider with
// no schema input (Spec 067, "Typed reply"), or nil. A text agent whose CLI
// writes JSON of its own form asks for none.
func (a *agentHarness) typedReply(cfg providerConfig, args []string) *typedReply {
	if a.driver != nil && a.driver.Schema || a.ownJSON(cfg, args) {
		return nil
	}
	return a.reply
}

// ownJSON reports whether the current attempt, of cfg with args, runs a text
// agent whose CLI writes JSON of its own form, as an option of args can
// make it do (Spec 067, "Typed reply").
func (a *agentHarness) ownJSON(cfg providerConfig, args []string) bool {
	if a.driver != nil || a.agent == nil {
		return false
	}
	cfg.args = slices.Concat(cfg.args, args)
	return cfg.writesJSON()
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

// Run makes one attempt of the CLI, and one of each entry of the fallback
// after a failed one. A retry of the step is a new execution that
// retry_policy starts.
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

// run makes the attempts of the step. After a failed attempt, the next
// entry of the fallback runs, unless the step stopped or timed out, or the
// agent finished its task (Spec 091, "Fallback").
func (a *agentHarness) run(ctx context.Context) error {
	secrets := runSecrets(ctx)
	text, err := a.resolveText(ctx, secrets)
	if err != nil {
		return err
	}
	closeSandbox, err := a.openSandbox(ctx)
	if err != nil {
		return err
	}
	defer closeSandbox()
	for i, cfg := range a.configs {
		err = a.attempt(ctx, cfg, text.of(i), secrets)
		if err == nil {
			return nil
		}
		_, final := errors.AsType[noFallbackError](err)
		if final || ctx.Err() != nil || a.isStopRequested() || i+1 == len(a.configs) {
			return err
		}
		_, _ = fmt.Fprintf(a.stderrWriter(), "agent: attempt %d/%d with %s failed; trying fallback %d/%d with %s\n",
			i+1, len(a.configs), cfg.name, i+2, len(a.configs), a.configs[i+1].name)
	}
	return err
}

// attempt makes one attempt of the provider of cfg with text.
func (a *agentHarness) attempt(ctx context.Context, cfg providerConfig, text attemptText, secrets []string) error {
	a.setAttempt(cfg)
	a.skills = nil
	if a.sandbox != nil {
		// A driven CLI can run in an empty folder of its attempt, where it
		// sees no folder of the step, so it is looked for where none is.
		dir := a.workDir
		if a.driver != nil {
			dir = sandboxRootDir
		}
		var err error
		if a.program, err = a.sandboxProgram(ctx, cfg, dir); err != nil {
			return err
		}
	} else if a.driver != nil && a.driver.Preflight != nil {
		// The check depends on the host that runs the step, so it runs here
		// and not when Dagu loads the DAG. A CLI in a sandbox reads none of
		// the files of the host.
		if err := a.driver.Preflight(); err != nil {
			return err
		}
	}
	withSkills, err := a.provisionWorkDirSkills(ctx, cfg, text.prompt, secrets)
	if err != nil {
		return err
	}
	if !a.step.HoldsConversation() || a.chatMessage == nil {
		// A message goes as written. The first turn of its conversation
		// holds the list of the skills.
		text.prompt = withSkills
	}
	if typed := a.typedReply(cfg, text.args); typed != nil {
		text.prompt = typed.prompt(text.prompt)
	}
	if a.agent == nil {
		return a.runACPAgent(ctx, cfg, text)
	}
	turn, err := a.startChatTurn(ctx, a.cli, text.prompt, false)
	if err != nil {
		return err
	}
	defer turn.close(ctx)
	at, err := a.prepare(ctx, cfg, text, secrets, turn)
	if err != nil {
		return err
	}
	defer a.closeAttempt(ctx, at)
	exitCode, waitErr, err := a.execute(ctx, at)
	if err != nil {
		return err
	}
	transcript, err := a.outcome(ctx, at, exitCode, waitErr)
	if err == nil {
		err = a.publish(ctx, at, text, transcript)
	}
	if turn == nil {
		return err
	}
	return errors.Join(err, turn.keep(ctx, err == nil, a.turnReply(at.reply), at.masker.MaskString))
}

// agentAttempt is one attempt of an agent.run step: what its preparation
// started, which closeAttempt ends, and the command of its CLI.
type agentAttempt struct {
	*cliAttempt
	// masker masks the secrets of the run, those that another step fetches
	// while the CLI runs included, and those of the relay, the usage receiver,
	// the gateway and the bridge of the attempt.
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

// stepText is the text of the step with its value references resolved.
type stepText struct {
	prompt, stdin, system string
	// schema is the output_schema as one line of JSON, or "" for none.
	schema string
	// args holds the args of each attempt, in the order of the configs.
	args [][]string
}

// attemptText is the text that one attempt gives its CLI.
type attemptText struct {
	prompt, stdin, system, schema string
	args                          []string
}

// of returns the text of the attempt index.
func (t stepText) of(index int) attemptText {
	return attemptText{prompt: t.prompt, stdin: t.stdin, system: t.system, schema: t.schema, args: t.args[index]}
}

// resolveText returns the prompt, the stdin, the system text and the args of
// each attempt of the step with their value references of Spec 003
// resolved, with no command substitution. The inputs of the CLI hold none of
// secrets (Spec 091): a reference to the output of another step can carry
// one that the load cannot see, and a shell pattern passes as written. The
// prompt of a turn of a chat step that answers a message is the message as
// written, with no stdin. That of a step that runs again tells why.
func (a *agentHarness) resolveText(ctx context.Context, secrets []string) (text stepText, err error) {
	run := a.step.AgentRun
	if text.prompt, err = resolveField(ctx, "prompt", "the prompt", run.Prompt); err != nil {
		return stepText{}, err
	}
	if text.stdin, err = resolveField(ctx, "stdin", "the stdin", run.Stdin); err != nil {
		return stepText{}, err
	}
	if a.step.HoldsConversation() && a.chatMessage != nil {
		text.prompt, text.stdin = a.chatMessage.Content, ""
	} else {
		text.prompt = a.withFeedback(ctx, text.prompt, secrets)
	}
	if text.system, err = resolveField(ctx, "system", "the system text", run.System); err != nil {
		return stepText{}, err
	}
	checked := []cliText{{"prompt", text.prompt}, {"stdin", text.stdin}, {"system", text.system}}
	for i := range a.configs {
		args, attemptChecked, err := a.resolveAttempt(ctx, i)
		if err != nil {
			return stepText{}, err
		}
		text.args = append(text.args, args)
		checked = append(checked, attemptChecked...)
	}
	if run.CLI != nil && run.CLI.Builtin != nil && run.CLI.Builtin.Shell != nil {
		for _, list := range []struct {
			field    string
			patterns []string
		}{{"allow", run.CLI.Builtin.Shell.Allow}, {"deny", run.CLI.Builtin.Shell.Deny}} {
			for i, pattern := range list.patterns {
				checked = append(checked, cliText{fmt.Sprintf("tools.builtin.shell.%s[%d]", list.field, i), pattern})
			}
		}
	}
	if a.schema != nil {
		schema, err := jsonutil.MarshalUnescaped(a.step.OutputSchema)
		if err != nil {
			return stepText{}, executor.NewAgentError(ir.AgentKindError, 1, reasonJSONSchema, err)
		}
		// The schema is checked as it is passed, in each spelling of a
		// secret that the masker knows, its JSON escapes included.
		text.schema = string(schema)
		checked = append(checked, cliText{"output_schema", text.schema})
	}
	for _, arg := range checked {
		if holdsSecret(arg.text, secrets) {
			return stepText{}, fmt.Errorf("agent.run: the %s holds the value of a secret of the run, which never goes in the arguments of the CLI", arg.field)
		}
	}
	return text, nil
}

// cliText is a text that the CLI of an attempt gets, with the field of the
// step that it comes from.
type cliText struct {
	field, text string
}

// resolveAttempt returns the args of the attempt index, the step or an entry
// of its fallback, with their value references resolved, and the texts of
// the attempt that its CLI gets: its model and its args.
func (a *agentHarness) resolveAttempt(ctx context.Context, index int) ([]string, []cliText, error) {
	run := a.step.AgentRun
	prefix, written := "", run.Args
	if index > 0 {
		prefix, written = fmt.Sprintf("fallback[%d].", index-1), run.Fallback[index-1].Args
	}
	// The model of the attempt, with its references resolved.
	checked := []cliText{{prefix + "model", a.configs[index].model}}
	args := make([]string, len(written))
	for i, arg := range written {
		field := fmt.Sprintf("%sargs[%d]", prefix, i)
		resolved, err := resolveField(ctx, field, field, arg)
		if err != nil {
			return nil, nil, err
		}
		args[i] = resolved
		checked = append(checked, cliText{field, resolved})
	}
	return args, checked, nil
}

// resolveField resolves the value references of template, the value of the
// key field of the step, which an error calls name.
func resolveField(ctx context.Context, field, name, template string) (string, error) {
	resolved, err := runtime.ResolveString(ctx, template, cmnvalue.WorkflowField(field))
	if err != nil {
		return "", fmt.Errorf("agent.run: resolve %s: %w", name, err)
	}
	return resolved, nil
}

// prepare starts what one attempt of cfg with text needs before its CLI
// starts: the relay of its model connection, the MCP gateway and the tool
// bridge, the MCP config, the skills mount and the working directory, and
// builds the command of the CLI, which runs turn, the turn of a chat step,
// or nil. secrets are the values of the secrets of the run. On an error,
// what it started has ended.
func (a *agentHarness) prepare(ctx context.Context, cfg providerConfig, text attemptText, secrets []string, turn *chatTurn) (_ *agentAttempt, err error) {
	// The attempt appends its own secrets, which must not reach the backing
	// array of the caller's slice.
	secrets = slices.Clip(secrets)
	scope, err := a.attemptScope(ctx, text.system, secrets)
	if err != nil {
		return nil, err
	}

	var turns *aigateway.TurnLimit
	if relay, ok := a.turns().(agentcli.RelayTurns); ok && scope.maxTurns != nil {
		turns = &aigateway.TurnLimit{Max: *scope.maxTurns, IsTurn: relay.IsTurn}
	}
	cli, err := a.startAttempt(ctx, cfg, turns)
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
	} else if at.usage = startUsageReceiver(ctx, at.cfg, at.stepLog); at.usage != nil {
		secrets = append(secrets, at.usage.secret)
		if a.maskSecrets != nil {
			a.maskSecrets(at.usage.secret)
		}
		// The args of the step come before those that Dagu builds.
		text.args = slices.Concat(text.args, at.usage.args())
	} else {
		// A CLI without a receiver reports no usage that Dagu reads.
		modelusage.FromContext(ctx).MarkNotReported(at.cfg.name)
	}
	// The gateway and its listener end with the attempt. It starts first, so
	// that the bridge refuses a call whose arguments hold its secret.
	gateway, closeGateway, err := a.startGateway(ctx, scope.registry, at.calls, at.stepLog)
	if err != nil {
		return nil, err
	}
	at.gateway, at.closeGateway = gateway, closeGateway
	if gateway != nil {
		secrets = append(secrets, gateway.Secret())
	}
	// The bridge, its listener and its child runs end with the attempt.
	if at.bridge, err = a.startBridge(ctx, scope.registry, at.calls, secrets); err != nil {
		return nil, err
	}
	if at.bridge != nil {
		secrets = append(secrets, at.bridge.Secret())
	}
	at.masker = newStepMasker(ctx, secrets)
	// The system text lists the skills that the bridge serves, as the system
	// message of Spec 090 does.
	if skillSet := scope.registry.SkillSet(); skillSet != nil {
		scope.system = skillSet.AppendSection(scope.system, at.masker.MaskString)
		// The joined text can spell a secret that neither part holds.
		if holdsSecret(scope.system, runSecrets(ctx)) {
			return nil, errors.New("agent.run: the system text with the list of the skills holds the value of a secret of the run, which never goes in the arguments of the CLI")
		}
	}

	var servers []agentcli.Server
	if at.bridge != nil {
		servers = append(servers, mcpServer(agentcli.BridgeServer, at.bridge, a.step.Timeout))
	}
	if at.gateway != nil {
		servers = append(servers, mcpServer(agentcli.GatewayServer, at.gateway, a.step.Timeout))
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
		Prompt: text.prompt, Stdin: text.stdin, Args: text.args, Model: at.cfg.model, Effort: at.cfg.effort,
		System: scope.system, Tools: scope.tools, Servers: servers, MCP: delivery, MaxTurns: scope.maxTurns,
		SchemaJSON: text.schema, Turn: turn.agentTurn(),
	}
	if err := a.mountStepSkills(ctx, at, scope.registry); err != nil {
		return nil, err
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
		if at.gateway != nil {
			at.watched = append(at.watched, agentcli.GatewayServer)
		}
	}
	return at, nil
}

// attemptScope is what an attempt gives its agent beside the prompt.
type attemptScope struct {
	// tools are the tool keys of the step, and maxTurns its turn limit.
	tools    *ir.AgentCLIConfig
	maxTurns *int
	// registry is the catalog of the tool bridge, or nil for none.
	registry *agenttools.ToolRegistry
	// system is the system text.
	system string
}

// attemptScope returns the scope of an attempt with system, the resolved
// system text of the step, and records the catalog of its tool bridge.
// secrets are the values of the secrets of the run. A correction of a typed
// reply only reformats the reply, so its scope is empty.
func (a *agentHarness) attemptScope(ctx context.Context, system string, secrets []string) (attemptScope, error) {
	if a.correction != "" {
		return attemptScope{}, nil
	}
	registry, err := a.bridgeCatalog(ctx, secrets)
	if err != nil {
		return attemptScope{}, err
	}
	a.tools = toolDefinitions(registry, secrets)
	run := a.step.AgentRun
	return attemptScope{tools: run.CLI, maxTurns: run.MaxToolIterations, registry: registry, system: system}, nil
}

// mountStepSkills mounts the skills of the step for at, an attempt of a CLI
// that reads them from files, and records the skills that the attempt gives
// the agent: those that the mount read, or those of the bridge registry for
// a CLI that reads them through tools. A correction of a typed reply mounts
// none and keeps the record of the attempt that it corrects.
func (a *agentHarness) mountStepSkills(ctx context.Context, at *agentAttempt, registry *agenttools.ToolRegistry) error {
	if a.correction != "" {
		return nil
	}
	var skills []ir.SkillEntry
	if run := a.step.AgentRun; run.CLI != nil {
		skills = run.CLI.Skills
	}
	mount, err := a.mountSkills(ctx, skills, at.files, at.masker)
	if err != nil {
		return err
	}
	at.in.AgentDir = mount.dir
	if a.driver != nil {
		a.skills = skillDefinitions(mount.skills, at.masker)
	}
	if skillSet := registry.SkillSet(); skillSet != nil {
		a.skills = skillSet.Definitions(at.masker.MaskString)
	}
	return nil
}

// closeAttempt ends what the preparation of at started, the latest first,
// and keeps the child runs of its tool bridge.
func (a *agentHarness) closeAttempt(ctx context.Context, at *agentAttempt) {
	if at.spool != nil {
		_ = cleanupStdoutSpool(at.spool)
	}
	if at.bridge != nil {
		_ = at.bridge.Close()
		a.subRuns = append(a.subRuns, at.bridge.SubRuns()...)
	}
	at.closeGateway()
	at.close(ctx)
}

// execute runs the CLI of at and returns its exit code and the error of its
// process, or err as runCLI does.
func (a *agentHarness) execute(ctx context.Context, at *agentAttempt) (exitCode int, waitErr, err error) {
	// Another step can fetch a secret while the CLI runs (Spec 103).
	defer runtime.GetEnv(ctx).RunSecrets.Watch(at.masker.Add)()
	exitCode, waitErr, err = a.runCLI(ctx, at)
	if at.gateway != nil {
		// The check at start counts only the requests that came before the
		// CLI exited, so the gateway takes no later one.
		_ = at.gateway.Close()
	}
	return exitCode, waitErr, err
}

// outcome reads at, whose CLI exited with exitCode and waitErr, keeps its
// token usage and its stream, and returns the transcript of a success, and
// the AgentError of a failure. A failure of an attempt whose agent finished
// its task is a noFallbackError.
func (a *agentHarness) outcome(ctx context.Context, at *agentAttempt, exitCode int, waitErr error) (agentcli.Transcript, error) {
	transcript, err := a.parseStream(at.spool, exitCode)
	if err != nil {
		failure := a.endAttempt(at.stepLog, executor.NewAgentError(ir.AgentKindError, 1, reasonStdout, err))
		if exitCode == 0 {
			// The CLI ended its task, which a new attempt would repeat.
			return transcript, noFallbackError{failure}
		}
		return transcript, failure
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
	// (Spec 093, "Runs"). The relay's reading of the answers, or the events
	// that the CLI exported, stand over what the CLI reports of them.
	if !at.conn.meteredUsage() && !at.usage.settle(ctx) {
		if usage := transcript.Usage; usage != nil {
			used := *usage
			used.Provider, used.Model = at.cfg.name, at.cfg.model
			modelusage.FromContext(ctx).Add([]ir.ModelUsage{used})
		} else if at.usage != nil {
			modelusage.FromContext(ctx).MarkNotReported(at.cfg.name)
		}
	}
	if ctx.Err() != nil || a.isStopRequested() {
		return transcript, a.endAttempt(at.stepLog, executor.NewAgentError(ir.AgentKindError, exitCode, reasonInterrupted,
			errors.Join(ctx.Err(), waitErr, saveErr)))
	}
	if waitErr != nil && !isExitStatus(waitErr) {
		// The CLI ran and ended with no exit status, as when its sandbox
		// ended, so its cause decides the attempt: neither the stream, the
		// check at start, nor the relay tells how it went.
		return transcript, a.endAttempt(at.stepLog, executor.NewAgentError(ir.AgentKindError, exitCode, reasonExit, errors.Join(waitErr, saveErr)))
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
	// An agent that finished its task gets no fallback attempt, whatever
	// fails after it. One that never reached its bridge or gateway did not
	// do the task as configured, so the next entry runs (Spec 091,
	// "Fallback").
	if outcome.Kind == ir.AgentKindOK && !checkFailed {
		if saveErr != nil {
			return transcript, noFallbackError{a.endAttempt(at.stepLog, executor.NewAgentError(ir.AgentKindError, 1, reasonStdout, saveErr))}
		}
		return transcript, nil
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
		if kind == ir.AgentKindAuthRequired && a.driver != nil {
			cause = fmt.Errorf("%w; run `%s` as the user that runs Dagu, or set connection", cause, a.driver.SignIn.Command)
		}
		return transcript, a.endAttempt(at.stepLog, executor.NewAgentError(kind, exitCode, reason, cause))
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
	return transcript, a.endAttempt(at.stepLog, executor.NewAgentError(kind, exitCode, reason, cause))
}

// publish publishes the result of at, a successful attempt with text whose
// final answer is in transcript, with its typed reply when the provider has
// no schema input. A failure starts no fallback attempt, since the agent
// finished its task.
func (a *agentHarness) publish(ctx context.Context, at *agentAttempt, text attemptText, transcript agentcli.Transcript) error {
	if a.schema != nil && a.ownJSON(at.cfg, text.args) {
		// The JSON that the CLI wrote must match the schema as it is.
		transcript.Structured = []byte(transcript.Text)
	}
	if typed := a.typedReply(at.cfg, text.args); typed != nil {
		correct := func(ctx context.Context, prompt string) (string, error) {
			return a.runCorrection(ctx, at.cfg, attemptText{prompt: prompt, args: text.args}, at.masker)
		}
		var err error
		if transcript, err = a.typedResult(ctx, at.cfg.name, typed, transcript, at.masker, correct); err != nil {
			failure, ok := executor.AsAgentError(err)
			if !ok {
				failure = executor.NewAgentError(ir.AgentKindError, 1, reasonInterrupted, err)
			}
			return noFallbackError{a.endAttempt(at.stepLog, failure)}
		}
	}
	if failure := a.succeed(ctx, transcript, at.masker, at.calls); failure != nil {
		return noFallbackError{a.endAttempt(at.stepLog, failure)}
	}
	return nil
}

// typedResult returns transcript, that of a successful attempt of provider
// that asked for typed, with the typed result of its final text: the JSON of the
// text when it matches the output_schema, or else that of the reply of one
// correction, which correct runs on the prompt of the correction (Spec 067,
// "Typed reply"). When neither matches, the typed result is the JSON of the
// text, or the text, which the check of the result refuses. An empty text
// gets no correction. masker knows the secrets of the attempt, which no
// correction gets. It fails only when the step stops.
func (a *agentHarness) typedResult(ctx context.Context, provider string, typed *typedReply, transcript agentcli.Transcript,
	masker *masking.Masker, correct func(ctx context.Context, prompt string) (string, error)) (agentcli.Transcript, error) {
	reply := transcript.Text
	if len(reply) > maxTypedReplySize {
		transcript.Structured = []byte(reply)
		return transcript, nil
	}
	answer, reason := typed.check(reply)
	if reason != nil && reply != "" && len(reply) <= maxCorrectedReplySize && !masker.Matches(reply) {
		_, _ = fmt.Fprintf(a.stderrWriter(), "agent: the reply of %s does not match output_schema: %v; asking for a correction\n", provider, masker.MaskString(reason.Error()))
		corrected, err := correct(ctx, typed.correction(reply, reason))
		if err == nil {
			answer, err = typed.check(corrected)
		}
		stopped := ctx.Err() != nil || a.isStopRequested()
		switch {
		case stopped && err != nil:
			return transcript, err
		case stopped:
			return transcript, cmp.Or(ctx.Err(), context.Canceled)
		case err != nil:
			_, _ = fmt.Fprintf(a.stderrWriter(), "agent: the correction of %s gave no usable reply: %v\n", provider, masker.MaskString(err.Error()))
		default:
			reason = nil
		}
	}
	if reason != nil {
		// The check of the result decides on the reply as it is.
		answer = reply
		if found, ok := agentstep.JSONAnswer(reply); ok {
			answer = string(found)
		}
	}
	transcript.Structured = []byte(answer)
	return transcript, nil
}

// runCorrection runs the CLI of cfg once more, with text, the prompt of a
// correction of a typed reply and the args of the attempt, and returns the
// text of its final answer, masked by masker, the masker of the attempt
// that it corrects, and by its own.
func (a *agentHarness) runCorrection(ctx context.Context, cfg providerConfig, text attemptText, masker *masking.Masker) (string, error) {
	a.correction = text.prompt
	defer func() { a.correction = "" }()
	at, err := a.prepare(ctx, cfg, text, runSecrets(ctx), nil)
	if err != nil {
		return "", err
	}
	defer a.closeAttempt(ctx, at)
	exitCode, waitErr, err := a.execute(ctx, at)
	if err != nil {
		return "", err
	}
	transcript, err := a.outcome(ctx, at, exitCode, waitErr)
	if err != nil {
		return "", err
	}
	return masker.MaskString(at.masker.MaskString(transcript.Text)), nil
}

// turns returns how the CLI of the step keeps max_tool_iterations, or nil.
func (a *agentHarness) turns() agentcli.Turns {
	if a.driver == nil {
		return nil
	}
	return a.driver.Turns
}

// sandboxRootDir is the root folder of a sandbox. A command there sees no
// folder of the step.
const sandboxRootDir = "/"

// attemptWorkDir returns the working directory of the CLI (Spec 091,
// "Working directory"): that of the step for a provider that agent.run does
// not drive, or for a step that turns on a built-in tool, and an empty
// folder of the attempt otherwise. A correction of a typed reply turns on no
// built-in tool.
func (a *agentHarness) attemptWorkDir(files *attemptFiles) (string, error) {
	if run := a.step.AgentRun; a.driver == nil || a.correction == "" && run.CLI != nil && len(run.CLI.Builtin.Names()) > 0 {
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
// failure. A failed correction of a typed reply ends no attempt.
func (a *agentHarness) endAttempt(stepLog io.Writer, failure *executor.AgentError) error {
	if a.correction == "" {
		_, _ = fmt.Fprintf(stepLog, "agent: attempt ended %s\n", failure.Kind)
	}
	return failure
}

// runCLI runs the command of at in its working directory, on the host or in
// the sandbox of the step, on the relay of its model connection or on the
// CLI's own sign-in, with its stdout in its spool, which the live view shows
// in the step log, and keeps the tail of its stderr, which goes to its step
// log, in stderrTail. It returns the exit code and the error of the process,
// or err when the CLI did not start. The step's timeout or cancel stops the
// CLI with the exit code 124. It also stops the CLI once it tells that it did
// not reach one of the watched MCP servers (Spec 091, "Check at start").
func (a *agentHarness) runCLI(ctx context.Context, at *agentAttempt) (exitCode int, waitErr, err error) {
	if holdsSecret(at.in.WorkDir, runSecrets(ctx)) {
		return 0, nil, errors.New("agent.run: the working directory holds the value of a secret of the run, which never reaches the CLI")
	}
	tw := runtime.NewOutputTail(ctx, at.stepLog)
	var boxed *guest.Cmd
	// boxedStarted tells that the sandbox started the CLI. The start ends
	// after StartSandboxed returns, and Wait reports one that failed.
	var boxedStarted atomic.Bool
	if a.sandbox != nil {
		// The owner of the sandbox can take long to answer, and a stop takes
		// the lock, so the command in the sandbox is made before it.
		if boxed, err = a.boxedCommand(ctx, at, tw); err != nil {
			return 0, nil, err
		}
		boxed.Started = func() { boxedStarted.Store(true) }
	}
	a.mu.Lock()
	// Checked under the lock that registers the process, so a stop either
	// keeps it from starting or finds it to stop.
	if a.stopRequested {
		a.mu.Unlock()
		return 0, nil, context.Canceled
	}
	a.stderrTail = tw
	var process stepprocess.Process
	if boxed != nil {
		process = stepprocess.StartSandboxed(ctx, boxed)
	} else if process, err = a.startOnHost(ctx, at, tw); err != nil {
		a.mu.Unlock()
		return 0, nil, err
	}
	a.process = process
	a.mu.Unlock()
	view := newAgentLiveView(a.driver, at)
	view.follow(at.spool)
	defer view.end()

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
			_ = process.Stop(cmdutil.StopRequest{Intent: cmdutil.ForceTermination()})
		case waitErr := <-waitDone:
			killed := stopped || a.isStopRequested()
			at.turn.exit(waitErr, killed)
			if boxed != nil && !boxedStarted.Load() && !killed && ctx.Err() == nil {
				// The CLI did not start in the sandbox, as when a port of a
				// service is taken. It fails as a failed start on the host does.
				return 0, nil, fmt.Errorf("agent.run: %w", waitErr)
			}
			return exitCodeFromError(waitErr), waitErr, nil
		}
	}
}

// startOnHost starts the command of at on the host, with tw as its stderr.
// The caller holds a.mu, which placeTurn releases while it places the
// conversation of the turn of at.
func (a *agentHarness) startOnHost(ctx context.Context, at *agentAttempt, tw io.Writer) (stepprocess.Process, error) {
	cmd, err := a.invocationCommand(ctx, at.cfg, at.command.Args, at.command.Stdin, at.spool, tw)
	if err != nil {
		return nil, err
	}
	if a.driver != nil && at.conn == nil {
		if cmd.Env, err = a.signInEnviron(ctx, at, cmd.Env); err != nil {
			return nil, err
		}
	} else {
		cmd.Env = withoutSecretValues(cmd.Env, runSecrets(ctx), at.stepLog)
	}
	cmd.Env = at.cliEnv(cmd.Env)
	cmd.Dir = at.in.WorkDir
	if cmd.Dir != "" {
		if err := os.MkdirAll(cmd.Dir, 0o750); err != nil {
			return nil, fmt.Errorf("harness: failed to create working directory: %w", err)
		}
	}
	if err := a.placeTurn(ctx, at.turn, at.files, cmd); err != nil {
		return nil, err
	}
	process, err := startAgentProcess(ctx, cmd, a.step.Name, runSecrets(ctx), at.files.written)
	if err != nil {
		return nil, err
	}
	at.turn.started(process.PID())
	return process, nil
}

// signInEnviron returns env, the variables of the step, without those that
// hold a secret of the run, and with the sign-in that the CLI of at has on the
// host as its only credential (Spec 093 "The own sign-in with agent.run"). As
// on a model connection, the CLI does not start while a configuration of the
// host that no argument removes can change what it does.
func (a *agentHarness) signInEnviron(ctx context.Context, at *agentAttempt, env []string) ([]string, error) {
	if check := a.cli.Model.HostCheck; check != nil {
		if err := check(); err != nil {
			return nil, err
		}
	}
	secrets := runSecrets(ctx)
	var err error
	if name, folder := a.driver.SignIn.Folder(env); holdsSecret(folder, secrets) {
		// Without the variable, the CLI would use another account.
		err = fmt.Errorf("the variable %s, which tells where the sign-in is, holds the value of a secret of the run; "+
			"use another folder, or set connection", name)
	} else {
		// The sign-in comes after the filter, which would remove a folder that
		// it sets. The start fails instead when such a folder holds a secret.
		env, err = a.driver.SignIn.Environ(withoutSecretValues(env, secrets, at.stepLog), a.workDir, at.in.ConfigDir)
	}
	if err == nil {
		return env, nil
	}
	kind, reason := ir.AgentKindError, reasonCommand
	if errors.Is(err, fs.ErrNotExist) {
		kind, reason = ir.AgentKindAuthRequired, string(ir.AgentKindAuthRequired)
	}
	return nil, a.endAttempt(at.stepLog, executor.NewAgentError(kind, 0, reason, err))
}

// boxedCommand returns the command of at in the sandbox of the step, with tw
// as its stderr (Spec 117, "Agents"). It reaches what Dagu serves the
// attempt, and sees an empty folder in place of the folder of its system
// configuration, which no argument of the CLI removes.
func (a *agentHarness) boxedCommand(ctx context.Context, at *agentAttempt, tw io.Writer) (*guest.Cmd, error) {
	access := at.access()
	if at.bridge != nil {
		access.Services = append(access.Services, at.bridge.Port())
	}
	if at.gateway != nil {
		access.Services = append(access.Services, at.gateway.Port())
	}
	cli := sandboxCLI{
		args:  append([]string{a.program}, at.command.Args...),
		env:   at.cliEnv(withoutSecretValues(a.sandbox.Env(), runSecrets(ctx), at.stepLog)),
		stdin: at.command.Stdin, dir: at.in.WorkDir, access: access, stderr: tw,
	}
	cmd, err := a.sandboxCommand(ctx, at.files, cli, at.turn)
	if err != nil {
		return nil, err
	}
	if a.driver != nil && a.driver.SystemDir != "" {
		cmd.Hidden = []string{a.driver.SystemDir}
	}
	cmd.Stdout = at.spool
	if cmd.Env, err = agentProcessEnv(a.step.Name, cmd.Args, cmd.Env, runSecrets(ctx), at.files.written); err != nil {
		return nil, err
	}
	return cmd, nil
}

// cliEnv returns env, the variables of the step where the CLI runs, with the
// variables of what Dagu serves the attempt and then those of the command of
// at. Each replaces the variables of its name: a CLI reads the first.
func (at *agentAttempt) cliEnv(env []string) []string {
	env = at.environ(env)
	for _, entry := range at.command.Env {
		key, value, _ := strings.Cut(entry, "=")
		env = setEnv(env, key, value)
	}
	return env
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
// its text, and ends it with a line end.
func appendMasked(file, spool *os.File, masker *masking.Masker) error {
	masked := masking.NewLogMaskingWriter(file, masker)
	if _, err := io.Copy(masked, spool); err != nil {
		return err
	}
	ended, err := endsWithLineEnd(spool)
	if err == nil && !ended {
		_, err = masked.Write([]byte("\n"))
	}
	return errors.Join(err, masked.Flush())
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
