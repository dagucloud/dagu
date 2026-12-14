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
	"os"
	"path/filepath"
	"strings"
	"time"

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
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agentrun"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/modelusage"
	"github.com/dagucloud/dagu/v2/internal/runtime/resourcelimit"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
)

// The executor of an agent.run step (Spec 091). The step runs as harness.run
// on its model connection: the adapter of its provider points the CLI at the
// relay of the attempt (Spec 093). The dialect of the provider gives the
// flags of Spec 091, and the executor keeps the raw stream of the CLI and
// takes the result and the failure kind of the attempt from that stream. A
// step with output_schema writes its typed result to stdout, from which the
// step publishes each property.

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
	reasonJSONSchema  = "json_schema"
	reasonStdout      = "stdout"
)

// agentHarness runs an agent.run step.
type agentHarness struct {
	*harnessExecutor
	// dialect is the dialect of the step's provider.
	dialect agentDialect
	// schema checks the typed result. It is nil when the step has no
	// output_schema.
	schema *agentrun.ResultSchema
	// toolCalls are the normalized tool calls of a successful attempt. They
	// are nil before the attempt succeeds.
	toolCalls []string
	// stdoutLog is the stdout log of the step, or "" when it has none.
	stdoutLog string
	// skills records the skills that the attempt mounted.
	skills []ir.SkillDefinition
	// tools records the effective catalog of the tool bridge, and subRuns
	// the child run of each call of the bridge.
	tools   []ir.ToolDefinition
	subRuns []ir.SubDAGRun
}

// agentDialect is the part of an agent.run attempt that differs from one
// agent provider to another: the command of its CLI, how the CLI reaches the
// tool bridge and the skills, and how its stdout reads.
type agentDialect struct {
	// check, when set, fails the attempt before its CLI starts.
	check func() error
	// emptyWorkDir runs the CLI in an empty folder of the attempt, which the
	// isolation of the step makes in the work directory of the run.
	emptyWorkDir bool
	// launch returns the command of the CLI for one attempt.
	launch func(in agentInvocation) agentCommand
	// bridgeConfig writes what tells the CLI about bridge and gateway, or
	// about none when they are nil, either in configDir, the config
	// directory of the attempt that the adapter made, or in a new folder of
	// step that the CLI can read and cannot change. It returns what launch
	// passes to the CLI, or "" for nothing, with the func that removes what
	// it wrote. That func may be nil when the dialect has nothing to remove,
	// such as a file in configDir, which the adapter removes.
	bridgeConfig func(step *sandbox.Step, configDir string, bridge *agenttools.Bridge, gateway *agenttools.MCPListener) (string, func() error, error)
	// bridgeToolPrefix starts the name that the CLI gives a tool of the
	// bridge, and maxToolNameLen is the longest such name that it accepts.
	bridgeToolPrefix string
	maxToolNameLen   int
	// mountSkills reads the skills of the step stepName and mounts them in a
	// new folder of the attempt that the CLI of step can read and cannot
	// change.
	mountSkills func(ctx context.Context, step *sandbox.Step, stepName string, skills []ir.SkillEntry) (skillMount, error)
	// parse reads stdout, all that the CLI wrote there.
	parse func(stdout io.Reader) (agentStream, error)
	// serversUnreached, when set, follows the file at path, the stdout of the
	// running CLI, and reports whether the CLI tells that it did not reach
	// one of the MCP servers servers. It returns false once exited is
	// closed. It is nil for a CLI that tells nothing about its MCP servers
	// while it runs.
	serversUnreached func(path string, exited <-chan struct{}, servers []string) bool
	// bridgeMissed tells, once the CLI exited, why the CLI of an attempt
	// with transcript did not reach bridge, or "" when it reached it.
	bridgeMissed func(transcript agentTranscript, bridge *agenttools.Bridge) string
	// gatewayMissed tells the same of the MCP gateway of the step. It is nil
	// for a CLI that this version gives no gateway.
	gatewayMissed func(transcript agentTranscript, gateway *agenttools.MCPListener) string
	// toolCalls returns the tool calls of an attempt with transcript and
	// bridge, which is nil for an attempt with no bridge.
	toolCalls func(transcript agentTranscript, bridge *agenttools.Bridge) []string
	// schemaFile makes launch get the output_schema of the step as a file,
	// not as one line of JSON.
	schemaFile bool
	// turnRequest, when set, reports whether a model request of the CLI
	// with body asks the model for a turn. It is set for a CLI with no
	// limit of turns of its own: the relay of the attempt then enforces
	// max_tool_iterations.
	turnRequest func(body []byte) bool
}

// agentDialects are the dialects of this version, by agent provider.
var agentDialects = map[string]agentDialect{
	connection.ConsumerClaude: {
		launch: claudeLaunch, bridgeConfig: writeMCPConfig,
		bridgeToolPrefix: bridgeToolPrefix, maxToolNameLen: maxCLIToolNameLen,
		mountSkills: mountSkills, parse: parseClaudeStream, serversUnreached: serversUnreached,
		bridgeMissed: claudeBridgeMissed, gatewayMissed: claudeGatewayMissed, toolCalls: claudeToolCalls,
	},
	connection.ConsumerCodex: {
		check: checkCodexHost, emptyWorkDir: true, launch: codexLaunch, bridgeConfig: codexBridgeConfig,
		bridgeToolPrefix: bridgeToolPrefix, maxToolNameLen: maxCodexToolNameLen,
		mountSkills: codexNoSkills, parse: parseCodexStream, bridgeMissed: codexBridgeMissed, toolCalls: codexToolCalls,
		schemaFile: true, turnRequest: codexTurnRequest,
	},
}

// agentCommand is the command of the CLI of one attempt.
type agentCommand struct {
	args []string
	// env holds the variables that the environment of the CLI gets after
	// those of the adapter, each in place of any of the same name.
	env []string
	// stdin is the stdin of the CLI, or nil for none.
	stdin io.Reader
	// dir is the working directory of the CLI, or "" for that of the step.
	dir string
}

// agentInvocation is what the command of one attempt of an agent.run step
// needs, in the terms of every provider.
type agentInvocation struct {
	// attempt is the config of the attempt: its provider, and its flags with
	// the defaults of the provider and the options of the relay.
	attempt providerConfig
	// configDir is the empty config directory of the attempt that the
	// adapter made.
	configDir string
	// workDir is the empty working directory of the attempt that the
	// isolation of the step made, or "" without isolation or when the
	// dialect asks for none.
	workDir string
	prompt  string
	model   string
	// effort is empty when the step has no key effort.
	effort string
	// system is the text of the key system with the list of the skills that
	// the tool bridge serves. It is empty when the step has neither.
	system string
	// tools holds the tool keys of the step. It is nil when the step has
	// none.
	tools *ir.AgentCLIConfig
	// bridge is the tool bridge of the attempt, or nil when it has none,
	// gateway the listener of its MCP gateway, or nil when it has none, and
	// bridgeConfig what the dialect's bridgeConfig returned.
	bridge       *agenttools.Bridge
	gateway      *agenttools.MCPListener
	bridgeConfig string
	// agentDir is the agent directory of the mounted skills. It is empty
	// when the step has no skill.
	agentDir string
	// timeout is the timeout of the step, or 0 when it has none.
	timeout time.Duration
	// maxTurns is nil when the step has no key max_tool_iterations.
	maxTurns *int
	// jsonSchema is the output_schema of the step as one line of JSON, and
	// schemaFile a file that holds it, which only a dialect with schemaFile
	// gets. Each is empty when the step has no output_schema.
	jsonSchema string
	schemaFile string
}

// agentStream is the parsed stdout of the CLI of an attempt.
type agentStream interface {
	// transcript returns what the attempt takes from the stream of a CLI
	// that exited with exitCode.
	transcript(exitCode int) agentTranscript
}

// agentTranscript is what an attempt takes from the stdout of its CLI.
type agentTranscript struct {
	// toolCalls are the normalized names of the tool calls of the agent, in
	// order.
	toolCalls []string
	// text is the text of the final answer, or "" for none.
	text string
	// structuredOutput is the typed result of a step with output_schema, as
	// the CLI wrote it.
	structuredOutput json.RawMessage
	// outcome is the class of the attempt.
	outcome agentOutcome
	// bridgeUnreached reports that the CLI told that it did not reach the
	// tool bridge, and gatewayConnected that it told that it connected to
	// the MCP gateway.
	bridgeUnreached  bool
	gatewayConnected bool
	// usage is the token usage that the CLI reported, with no provider and
	// no model, or nil when it reported none.
	usage *ir.ModelUsage
}

// agentOutcome is the class of one attempt.
type agentOutcome struct {
	kind executor.AgentFailureKind
	// reason is a short key such as max_tool_iterations or no_result.
	reason string
	// detail is a short text for the error, without the answer of the agent.
	detail string
}

// newAgentHarness returns the executor of the agent.run step of base. The
// step fails before its CLI starts on a worker whose coordinator does not run
// agent.run there.
func newAgentHarness(ctx context.Context, base *harnessExecutor) (executor.Executor, error) {
	// A run on a worker streams its logs to the coordinator.
	if rCtx, ok := runtime.LookupDAGContext(ctx); ok && rCtx.LogWriterFactory != nil && !rCtx.AgentRunOnWorker {
		return nil, fmt.Errorf("step %q: %w", base.step.Name, runtime.ErrAgentRunWithoutCoordinator)
	}
	dialect, ok := agentDialects[base.step.AgentRun.Provider]
	if !ok {
		return nil, fmt.Errorf("step %q: agent.run does not run the provider %q", base.step.Name, base.step.AgentRun.Provider)
	}
	agent := &agentHarness{harnessExecutor: base, dialect: dialect}
	if base.step.HasOutputSchema() {
		schema, err := agentrun.NewResultSchema(base.step.OutputSchema)
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", base.step.Name, err)
		}
		agent.schema = schema
	}
	return agent, nil
}

// GetOutputs implements executor.OutputsProvider. A successful attempt
// publishes tool_calls, and a failed one publishes nothing.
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
	if a.dialect.check != nil {
		if err := a.dialect.check(); err != nil {
			return err
		}
	}
	run := a.step.AgentRun
	// The prompt and the system text have the value references of Spec 003
	// and no command substitution.
	prompt, err := runtime.ResolveString(ctx, run.Prompt, cmnvalue.WorkflowField("prompt"))
	if err != nil {
		return fmt.Errorf("agent.run: resolve the prompt: %w", err)
	}
	system, err := runtime.ResolveString(ctx, run.System, cmnvalue.WorkflowField("system"))
	if err != nil {
		return fmt.Errorf("agent.run: resolve the system text: %w", err)
	}
	// The arguments of the CLI hold no secret (Spec 091): a reference to the
	// output of another step can carry one that the load cannot see, and a
	// shell pattern passes as written.
	secrets := runSecrets(ctx)
	// The adapter gave the attempt the model of its connection, with its
	// references resolved.
	model, _ := a.configs[0].flags["model"].(string)
	checked := []struct{ field, text string }{{"prompt", prompt}, {"system", system}, {"model", model}}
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
			return fmt.Errorf("agent.run: the %s holds the value of a secret of the run, which never goes in the arguments of the CLI", arg.field)
		}
	}
	var jsonSchema []byte
	if a.schema != nil {
		if jsonSchema, err = jsonutil.MarshalUnescaped(a.step.OutputSchema); err != nil {
			return executor.NewAgentError(executor.AgentKindError, 1, reasonJSONSchema, err)
		}
		// The schema argument is checked as it is passed, in each spelling
		// of a secret that the masker knows, its JSON escapes included.
		if holdsSecret(string(jsonSchema), secrets) {
			return errors.New("agent.run: the output_schema holds the value of a secret of the run, which never goes in the arguments of the CLI")
		}
	}

	registry, err := a.bridgeCatalog(ctx, secrets)
	if err != nil {
		return err
	}
	a.tools = toolDefinitions(registry, secrets)

	cfg := a.configs[0]
	var turns *aigateway.TurnLimit
	if run.MaxToolIterations != nil && a.dialect.turnRequest != nil {
		turns = &aigateway.TurnLimit{Max: *run.MaxToolIterations, IsTurn: a.dialect.turnRequest}
	}
	conn, err := a.startModelConnection(ctx, cfg, turns)
	if err != nil {
		return err
	}
	defer conn.close(ctx)
	secrets = append(secrets, conn.relay.Secret())
	// The bridge, its listener and its child runs end with the attempt.
	bridge, err := a.startBridge(ctx, registry, secrets)
	if err != nil {
		return err
	}
	if bridge != nil {
		defer func() {
			_ = bridge.Close()
			a.subRuns = bridge.SubRuns()
		}()
		secrets = append(secrets, bridge.Secret())
	}
	// The gateway and its listener end with the attempt.
	gateway, closeGateway, err := a.startGateway(ctx, registry, conn.stepLog)
	if err != nil {
		return err
	}
	defer closeGateway()
	if gateway != nil {
		secrets = append(secrets, gateway.Secret())
	}
	masker := masking.NewValueMasker(secrets)
	// The system text lists the skills that the bridge serves, as the system
	// message of Spec 090 does.
	if skillSet := registry.SkillSet(); skillSet != nil {
		system = skillSet.AppendSection(system, masker.MaskString)
		// The joined text can spell a secret that neither part holds.
		if holdsSecret(system, runSecrets(ctx)) {
			return errors.New("agent.run: the system text with the list of the skills holds the value of a secret of the run, which never goes in the arguments of the CLI")
		}
	}

	bridgeConfig, removeBridgeConfig, err := a.dialect.bridgeConfig(sandbox.FromContext(ctx), conn.configDir, bridge, gateway)
	if err != nil {
		return executor.NewAgentError(executor.AgentKindError, 1, reasonMCPConfig, err)
	}
	if removeBridgeConfig != nil {
		defer func() { _ = removeBridgeConfig() }()
	}
	var schemaFile string
	if a.dialect.schemaFile && jsonSchema != nil {
		path, removeSchemaFile, err := writeReadOnlyFile(sandbox.FromContext(ctx), "dagu-agent-schema-", "schema.json", jsonSchema)
		if err != nil {
			return executor.NewAgentError(executor.AgentKindError, 1, reasonJSONSchema, err)
		}
		defer func() { _ = removeSchemaFile() }()
		schemaFile = path
	}

	var skills []ir.SkillEntry
	if run.CLI != nil {
		skills = run.CLI.Skills
	}
	mount, err := a.mountSkills(ctx, skills, masker)
	defer func() {
		if err := mount.remove(); err != nil {
			_, _ = fmt.Fprintf(conn.stepLog, "agent: remove the agent directory: %v\n", pathCause(err))
		}
	}()
	if err != nil {
		return err
	}
	// The skills of a provider that reads them through tools are those that
	// the bridge read.
	a.skills = skillDefinitions(mount.skills, masker)
	if skillSet := registry.SkillSet(); skillSet != nil {
		a.skills = skillSet.Definitions(masker.MaskString)
	}

	spool, err := newStdoutSpool()
	if err != nil {
		return fmt.Errorf("agent.run: create the stdout spool: %w", err)
	}
	defer func() { _ = cleanupStdoutSpool(spool) }()

	// The dialect gets the options that point the CLI at the relay, as
	// harness.run passes them.
	cfg.flags = conn.flags(cfg.flags)
	var workDir string
	if a.dialect.emptyWorkDir {
		dir, removeWorkDir, err := sandbox.FromContext(ctx).WorkTempDir("dagu-agent-")
		if err != nil {
			return fmt.Errorf("agent.run: make the working directory of the CLI: %w", err)
		}
		defer func() {
			if err := removeWorkDir(); err != nil {
				_, _ = fmt.Fprintf(conn.stepLog, "agent: remove the working directory %s of the CLI: %v\n", dir, err)
			}
		}()
		workDir = dir
	}
	command := a.dialect.launch(agentInvocation{
		attempt: cfg, configDir: conn.configDir, workDir: workDir, prompt: prompt, model: model, effort: run.Effort, system: system,
		tools: run.CLI, bridge: bridge, gateway: gateway, bridgeConfig: bridgeConfig,
		agentDir: mount.dir, timeout: a.step.Timeout, maxTurns: run.MaxToolIterations, jsonSchema: string(jsonSchema),
		schemaFile: schemaFile,
	})
	// An argument is checked as the CLI gets it: an encoding, such as a TOML
	// string, can spell a secret that the text it encodes does not.
	for _, arg := range command.args {
		if holdsSecret(arg, runSecrets(ctx)) {
			return errors.New("agent.run: an argument of the CLI holds the value of a secret of the run, which never goes in the arguments of the CLI")
		}
	}
	var watched []string
	if a.dialect.serversUnreached != nil {
		if bridge != nil {
			watched = append(watched, agenttools.BridgeServerName)
		}
		if gateway != nil {
			watched = append(watched, agenttools.MCPGatewayServerName)
		}
	}
	// The parser reads the stream of the CLI as it comes, and the spool keeps
	// it masked, so no secret of the attempt reaches the disk.
	masked := masking.NewMaskingWriter(spool, masker)
	raw, parsed := a.parseStdout()
	exitCode, waitErr, err := a.runCLI(ctx, cfg, command, io.MultiWriter(raw, masked), spool.Name(), watched, conn)
	_ = raw.Close()
	result := <-parsed
	if gateway != nil {
		// The check at start counts only the requests that came before the
		// CLI exited, so the gateway takes no later one.
		_ = gateway.Close()
	}
	if err != nil {
		return err
	}
	if result.err == nil {
		result.err = masked.Flush()
	}
	if result.err != nil {
		return a.endAttempt(conn, executor.NewAgentError(executor.AgentKindError, 1, reasonStdout, result.err))
	}
	stream := result.stream
	saveErr := saveStream(ctx, a.step.Name, a.stdoutLog, spool, masker)

	transcript := stream.transcript(exitCode)
	if usage := transcript.usage; usage != nil {
		// The tokens of an attempt count whatever its outcome, a stop
		// included (Spec 093, "Runs").
		used := *usage
		used.Provider, used.Model = cfg.name, model
		modelusage.FromContext(ctx).Add([]ir.ModelUsage{used})
	}
	if ctx.Err() != nil || a.isStopRequested() {
		return a.endAttempt(conn, executor.NewAgentError(executor.AgentKindError, exitCode, reasonInterrupted,
			errors.Join(ctx.Err(), waitErr, saveErr)))
	}
	outcome := transcript.outcome
	// The exited CLI decides the check at start, so the result does not
	// depend on whether the early stop of runCLI came first.
	var missedReason, missed string
	if bridge != nil {
		missedReason, missed = reasonBridgeUnavailable, a.dialect.bridgeMissed(transcript, bridge)
	}
	if missed == "" && gateway != nil {
		missedReason, missed = reasonGatewayUnavailable, a.dialect.gatewayMissed(transcript, gateway)
	}
	checkFailed := missed != ""
	if outcome.kind == executor.AgentKindOK && !checkFailed {
		if saveErr != nil {
			return a.endAttempt(conn, executor.NewAgentError(executor.AgentKindError, 1, reasonStdout, saveErr))
		}
		// A tool name comes from the agent, so it can hold the relay secret.
		names := a.dialect.toolCalls(transcript, bridge)
		toolCalls := make([]string, 0, len(names))
		for _, name := range names {
			toolCalls = append(toolCalls, masker.MaskString(name))
		}
		stdout, resultErr := a.resultText(transcript, masker, toolCalls, outputLimit(ctx))
		if resultErr != nil {
			return a.endAttempt(conn, resultErr)
		}
		if stdout != "" {
			if _, err := io.WriteString(a.stdoutWriter(), stdout); err != nil {
				return a.endAttempt(conn, executor.NewAgentError(executor.AgentKindError, 1, reasonStdout, err))
			}
		}
		a.toolCalls = toolCalls
		return nil
	}

	// A bridge or a gateway that the CLI did not reach fails the attempt
	// with bridge_unavailable or gateway_unavailable; a failure of the kind
	// auth_required or rate_limited keeps its kind (Spec 091, "Check at
	// start").
	kind, reason, detail := outcome.kind, outcome.reason, outcome.detail
	if checkFailed && !keepsAgentKind(kind) {
		kind, reason, detail = executor.AgentKindError, missedReason, missed
	}
	// The CLI has exited, so the relay settles the reason that the gateway
	// gave the latest request. Its kind and reason replace those of the CLI
	// (Spec 094, "Failure Reasons"). The stderr of the CLI stays in the step
	// log, which masks it.
	cause := conn.failed(errors.Join(errors.New(detail), saveErr))
	if failure, ok := errors.AsType[*aigateway.Failure](conn.relay.Failure()); ok {
		if failureKind := executor.AgentFailureKind(failure.Reason.Kind()); !checkFailed || keepsAgentKind(failureKind) {
			kind, reason = failureKind, string(failure.Reason)
		}
	}
	return a.endAttempt(conn, executor.NewAgentError(kind, exitCode, reason, cause))
}

// resultText returns the exact text that a successful attempt writes to
// stdout, with its line end, or "" for none: the typed result as one line of
// JSON when the step has output_schema, and else the text of the final
// answer. The typed result comes only from the structured output, never from
// the text. A typed result above limit bytes, the most that the step can
// publish, fails before Dagu decodes it, and the checked text fails when it,
// or its properties with toolCalls, are above limit.
func (a *agentHarness) resultText(result agentTranscript, masker *masking.Masker, toolCalls []string, limit int) (string, *executor.AgentError) {
	if a.schema == nil {
		if result.text == "" {
			return "", nil
		}
		return result.text + "\n", nil
	}
	tooLarge := func(size int) *executor.AgentError {
		return executor.NewAgentError(executor.AgentKindError, 1, reasonStdout,
			fmt.Errorf("the typed result needs %d bytes, above max_output_size of %d bytes", size, limit))
	}
	if len(result.structuredOutput) > limit {
		return "", tooLarge(len(result.structuredOutput))
	}
	// The value comes from the agent, so it can hold the relay secret.
	line, err := a.schema.Check(result.structuredOutput, masker.MaskString)
	if err != nil {
		return "", executor.NewAgentError(executor.AgentKindError, 1, string(err.Reason), err.Err)
	}
	// The text leaves Dagu as written, line end included, so a secret that
	// the check kept in any spelling, such as the digits of a number, fails
	// the attempt.
	text := string(line) + "\n"
	if masker.MaskString(text) != text {
		return "", executor.NewAgentError(executor.AgentKindError, 1, reasonStdout,
			errors.New("the typed result holds the value of a secret of the run"))
	}
	outputs, sizeErr := publishedSize(line, toolCalls)
	if sizeErr != nil {
		return "", executor.NewAgentError(executor.AgentKindError, 1, reasonStdout, sizeErr)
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

// writeReadOnlyFile writes content to a file name in a new folder of step
// that the CLI can read and cannot change. It returns the path of the file,
// with the func that removes the folder.
func writeReadOnlyFile(step *sandbox.Step, pattern, name string, content []byte) (string, func() error, error) {
	dir, remove, err := step.ReadOnlyDir(pattern)
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, 0o400); err != nil {
		_ = remove()
		return "", nil, err
	}
	if err := step.ShareReadOnly(path); err != nil {
		_ = remove()
		return "", nil, err
	}
	return path, remove, nil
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
// CLI did not reach the tool bridge or the MCP gateway.
func keepsAgentKind(kind executor.AgentFailureKind) bool {
	return kind == executor.AgentKindAuthRequired || kind == executor.AgentKindRateLimited
}

// endAttempt writes the line of a failed attempt to the step log, and
// returns failure.
func (a *agentHarness) endAttempt(conn *modelConnection, failure *executor.AgentError) error {
	_, _ = fmt.Fprintf(conn.stepLog, "agent: attempt ended %s\n", failure.Kind)
	return failure
}

// runCLI runs command, the CLI of cfg, on the relay of conn, with its stdout
// written to stdout, and keeps the tail of its stderr in stderrTail. It
// returns the exit code and the error of the process once stdout has taken
// all that the CLI wrote, or err when the CLI did not start. The step's
// timeout or cancel stops the CLI with the exit code 124. It also stops the
// CLI once spool, the file that keeps its stdout, tells that it did not
// reach one of the MCP servers (Spec 091, "Check at start").
func (a *agentHarness) runCLI(ctx context.Context, cfg providerConfig, command agentCommand, stdout io.Writer, spool string, servers []string, conn *modelConnection) (exitCode int, waitErr, err error) {
	a.mu.Lock()
	// Checked under the lock that registers the process, so a stop either
	// keeps it from starting or finds it to stop.
	if a.stopRequested {
		a.mu.Unlock()
		return 0, nil, context.Canceled
	}
	tw := executor.NewTailWriterWithEncoding(conn.stepLog, 0, runtime.GetEnv(ctx).LogEncodingCharset)
	a.stderrTail = tw
	cmd, err := a.invocationCommand(ctx, cfg, command.args, command.stdin, stdout, tw)
	if err != nil {
		a.mu.Unlock()
		return 0, nil, err
	}
	cmd.Env = withoutSecretValues(cmd.Env, runSecrets(ctx), conn.stepLog)
	// A variable of the command replaces each of its name: a start under
	// isolation passes the list as it is, and a CLI reads the first.
	cmd.Env = conn.environ(cmd.Env)
	for _, entry := range command.env {
		key, value, _ := strings.Cut(entry, "=")
		cmd.Env = setEnv(cmd.Env, key, value)
	}
	if command.dir != "" {
		cmd.Dir = command.dir
	}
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
	process, err := sandbox.StartManagedProcess(ctx, cmd)
	if err != nil {
		a.mu.Unlock()
		return 0, nil, err
	}
	a.process = process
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
	if len(servers) > 0 {
		unreached = make(chan struct{})
		exited := make(chan struct{})
		watched := make(chan struct{})
		defer func() {
			close(exited)
			<-watched
		}()
		go func() {
			defer close(watched)
			if a.dialect.serversUnreached(spool, exited, servers) {
				close(unreached)
			}
		}()
	}
	for {
		select {
		case <-ctx.Done():
			_ = a.stop(cmdutil.StopRequest{Intent: cmdutil.ForceTermination(), Reason: cmdutil.StopReasonTimeout})
			<-waitDone
			return 124, ctx.Err(), nil
		case <-unreached:
			// Not a stop of the step: the attempt reports the server.
			unreached = nil
			_, _ = process.Stop(cmdutil.StopRequest{Intent: cmdutil.ForceTermination()})
		case waitErr := <-waitDone:
			return exitCodeFromError(waitErr), waitErr, nil
		}
	}
}

// parsedStream is the result of the parse of the stream of the CLI.
type parsedStream struct {
	stream agentStream
	err    error
}

// parseStdout parses the stream that the CLI writes to the returned pipe as
// it comes. Closing the pipe ends the stream, and the channel then gives the
// result.
func (a *agentHarness) parseStdout() (*io.PipeWriter, <-chan parsedStream) {
	r, w := io.Pipe()
	done := make(chan parsedStream, 1)
	go func() {
		stream, err := a.dialect.parse(r)
		// A parse that stops early still takes the rest, so the CLI never
		// waits on its stdout.
		_, _ = io.Copy(io.Discard, r)
		done <- parsedStream{stream: stream, err: err}
	}()
	return w, done
}

// saveStream appends the stream of the CLI in spool, masked, to the stream
// file next to stdout, the stdout log of the step, so the file keeps the
// stream of each retry, each ending with a line end. A failed append leaves
// the file as it was, so the next retry starts a new record. It opens the
// file as Dagu opens the stdout log, so it passes no link that an agent
// step made. A step with no stdout log keeps no stream file. When the logs
// of the run go to another host, the stream file of the step goes there too.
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
	file, err := runtime.OpenStepFile(ctx, stdout+agentStreamSuffix, os.O_CREATE|os.O_RDWR, 0o600)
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

// appendMasked appends spool to file through masker, and ends it with a
// line end. The line end that spool lacks passes through masker, so it
// completes no secret that ends with one.
func appendMasked(file, spool *os.File, masker *masking.Masker) error {
	masked := masking.NewMaskingWriter(file, masker)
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
