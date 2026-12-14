// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Spec 091 defines the action agent.run. The loader checks a step with this
// action, compiles it into harness.run and keeps an ir.AgentRun with the step.
// This version runs a step of a built-in provider whose CLI has an agent
// driver (agentcli.Driver). The loader then refuses a step that uses a part of the action that this version
// checks and does not run yet (agentRunRefusals). dagu validate shows every
// error of the step, and no DAG with such a step is saved, queued or run.

// agentRunWithKeys lists the keys of the with of an agent.run step. Spec 093
// gives connection, model and effort to every CLI provider.
var agentRunWithKeys = []string{
	"prompt", "system", "provider", "connection", "model", "effort",
	"dags", "tools", "skills", "max_tool_iterations", "max_tool_calls", "sandbox",
}

// agentRunPendingKeys lists the keys of Spec 091 that this version does not
// read yet for some providers. A step with one fails with an error that
// names the key, unless agentRunReads reads it for the step's provider.
var agentRunPendingKeys = []string{mcpServersKey}

// agentRunAction is the name of the action.
const agentRunAction = "agent.run"

// effortLevels are the values of the key effort of agent.run and
// harness.run, from the lowest to the highest (Spec 093, "Keys").
var effortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// CLIEffortLevels returns the effort levels that the CLI provider accepts,
// from the lowest: those of its model adapter, or every level of Spec 093
// ("CLIs") when the adapter does not limit them.
func CLIEffortLevels(provider string) []string {
	if cli, ok := agentcli.Lookup(provider); ok && cli.Model != nil && cli.Model.Efforts != nil {
		return slices.Clone(cli.Model.Efforts)
	}
	return slices.Clone(effortLevels)
}

// agentRunDraft carries the with of an agent.run step from the normalization
// of the action to the build of the step. Only the normalizer creates it, and
// it has no exported field, so a YAML key cannot fill it.
type agentRunDraft struct {
	with map[string]any
	ok   bool
}

// normalizeAgentRunAction keeps the with of an agent.run step. The checks need
// the build context, so the build of the step makes them.
func normalizeAgentRunAction(normalized map[string]any, with map[string]any) error {
	if with == nil {
		with = map[string]any{}
	}
	normalized["agent_run"] = &agentRunDraft{with: with, ok: true}
	delete(normalized, "with")
	delete(normalized, "action")
	return nil
}

// agentRunSource is the with of an agent.run step.
type agentRunSource struct {
	// label names the layer in errors, for example "with".
	label string
	raw   map[string]any
}

func (a agentRunSource) field(key string) string {
	return a.label + "." + key
}

func (a agentRunSource) has(key string) bool {
	_, ok := a.raw[key]
	return ok
}

// str reads a key that must be a non-empty string.
func (a agentRunSource) str(key string) (string, bool, error) {
	raw, present := a.raw[key]
	if !present {
		return "", false, nil
	}
	text, ok := raw.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return "", true, ir.NewValidationError(a.field(key), nil, fmt.Errorf("%s must be a non-empty string", key))
	}
	return strings.TrimSpace(text), true, nil
}

// text reads a key that must be a string. The string can be empty.
func (a agentRunSource) text(key string) (string, bool, error) {
	raw, present := a.raw[key]
	if !present {
		return "", false, nil
	}
	text, ok := raw.(string)
	if !ok {
		return "", true, ir.NewValidationError(a.field(key), nil, fmt.Errorf("%s must be a string", key))
	}
	return text, true, nil
}

// integer reads a key that must be an integer of at least min.
func (a agentRunSource) integer(key string, minimum int) (int, bool, error) {
	raw, present := a.raw[key]
	if !present {
		return 0, false, nil
	}
	number, ok := asInt(raw)
	if !ok || number < minimum {
		return 0, true, ir.NewValidationError(a.field(key), nil,
			fmt.Errorf("%s must be an integer of at least %d", key, minimum))
	}
	return number, true, nil
}

// agentRunNotYet builds the error of a key of Spec 091 that this version does
// not read yet.
func agentRunNotYet(field, key string) error {
	return ir.NewValidationError(field, nil,
		fmt.Errorf("key %q of agent.run is not supported by this version of Dagu yet", key))
}

// enum reads a key that must be one of the values.
func (a agentRunSource) enum(key string, values ...string) (string, bool, error) {
	raw, present := a.raw[key]
	if !present {
		return "", false, nil
	}
	text, ok := raw.(string)
	if !ok || !slices.Contains(values, text) {
		return "", true, ir.NewValidationError(a.field(key), nil,
			fmt.Errorf("%s must be one of %s", key, strings.Join(values, ", ")))
	}
	return text, true, nil
}

// compileAgentRun checks an agent.run step and returns the step that it
// compiles to, with the compiled form to keep. The returned step runs as
// harness.run on the model connection of the step. The loader never changes
// the step it reads. A step with an error returns each error that it has,
// then its refusals; validateAgentRunSteps refuses a step with no error.
func compileAgentRun(ctx stepBuildContext, s *step) (*step, *ir.AgentRun, error) {
	draft := s.AgentRun
	if draft == nil || !draft.ok {
		return nil, nil, ir.NewValidationError("agent_run", nil,
			fmt.Errorf("agent_run is not a key of a step; write the step with action: agent.run"))
	}
	src := agentRunSource{label: "with", raw: draft.with}
	run, errs := readAgentRun(ctx, src, s)
	if len(errs) > 0 {
		return nil, nil, append(errs, agentRunRefusals("", run)...)
	}

	compiled := *s
	compiled.AgentRun = nil
	compiled.Config = nil
	compiled.Type = "harness"
	compiled.With = map[string]any{"provider": run.Provider}
	if run.Connection != "" {
		compiled.With[ir.HarnessConnectionKey] = run.Connection
	}
	if run.Model != "" {
		compiled.With["model"] = run.Model
	}
	if run.Effort != "" {
		compiled.With["effort"] = run.Effort
	}
	return &compiled, run, nil
}

// agentRunRefusals returns the errors that refuse the parts of an agent.run
// step that this version checks and does not run yet: each pending key. The
// field of each error starts with at. A caller appends them after every
// error of the step.
func agentRunRefusals(at string, run *ir.AgentRun) ir.ErrorList {
	var errs ir.ErrorList
	for _, key := range run.PendingKeys {
		errs = append(errs, agentRunNotYet(at+"with."+key, key))
	}
	return errs
}

// refuseFailedAgentRun appends the refusals of a compiled agent.run step that
// fails a later check of the step. The errors of another step stay as they
// are.
func refuseFailedAgentRun(errs ir.ErrorList, run *ir.AgentRun) ir.ErrorList {
	if run == nil {
		return errs
	}
	return append(errs, agentRunRefusals("", run)...)
}

// validateAgentRunSteps checks each agent.run step of the DAG, at any depth,
// against the whole DAG, and refuses each one that this version cannot run.
// The build of the DAG calls it after its other checks, so that the refusals
// come after every other error of the step. A step or a handler of the base
// config is checked against the harnesses entries of the DAG that inherits it.
func validateAgentRunSteps(dag *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	walkSteps(dag, func(step ir.Step, path string) {
		if step.AgentRun != nil {
			if err := checkAgentRunProvider(step.AgentRun.Provider, dag.Harnesses); err != nil {
				errs = append(errs, ir.NewValidationError(path+".with.provider", nil, err))
			}
			if declaresToolCalls(step) {
				errs = append(errs, ir.NewValidationError(path+".outputs", nil, fmt.Errorf(
					"the output %q of an agent.run step lists the tool calls of its agent; the step cannot declare it, and its stdout.outputs must name each output", ir.AgentToolCallsOutput)))
			}
			if step.HasOutputSchema() && publishesBesideSchema(step) {
				errs = append(errs, ir.NewValidationError(path+".outputs", nil, fmt.Errorf(
					"an agent.run step with output_schema publishes each property of its result; it cannot also have stdout.outputs, the object form of output, or an output named as a property")))
			}
			errs = append(errs, agentRunRefusals(path+".", step.AgentRun)...)
		}
	})
	return errs
}

// validateAgentRunConnections returns connection_required for each agent.run
// step of the DAG, at any depth, that has no model connection, since an agent
// node never uses the CLI's own sign-in (Spec 093 "Policy"). A step whose
// provider is not an agent provider gets only the error of its provider.
func validateAgentRunConnections(dag *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	walkSteps(dag, func(step ir.Step, path string) {
		run := step.AgentRun
		if run != nil && run.Connection == "" && checkAgentRunProvider(run.Provider, dag.Harnesses) == nil {
			errs = append(errs, ir.NewValidationError(path+".with.connection", nil, fmt.Errorf(
				"%w: an agent.run step runs its CLI on a model connection; set connection, or llm.connection of the DAG",
				connection.ErrConnectionRequired)))
		}
	})
	return errs
}

// publishesBesideSchema reports whether a step has a form of outputs that
// would replace the properties that its output_schema publishes: stdout.outputs,
// the object form of output, or an authored output named as a property.
func publishesBesideSchema(step ir.Step) bool {
	properties, _ := step.OutputSchema["properties"].(map[string]any)
	return step.HasStdoutOutputs() || step.HasStructuredOutput() ||
		slices.ContainsFunc(step.Outputs, func(output ir.StepOutputDeclaration) bool {
			_, named := properties[output.Name]
			return named && output.Source != ir.StepDeclaredOutputSourceCapture
		})
}

// declaresToolCalls reports whether a form of the step's outputs, each
// checked alone, can publish an output named as the one that lists the tool
// calls of an agent.run step, which would replace it: an authored output,
// the structured output, or stdout.outputs. stdout.outputs with no field
// and no fields publishes the keys of the decoded stdout, any name.
func declaresToolCalls(step ir.Step) bool {
	if slices.ContainsFunc(step.Outputs, func(output ir.StepOutputDeclaration) bool {
		return output.Name == ir.AgentToolCallsOutput && output.Source != ir.StepDeclaredOutputSourceCapture
	}) {
		return true
	}
	if _, ok := step.StructuredOutput[ir.AgentToolCallsOutput]; ok {
		return true
	}
	if step.StdoutOutputs == nil {
		return false
	}
	names, named := stdoutOutputNames(step.StdoutOutputs)
	return !named || slices.Contains(names, ir.AgentToolCallsOutput)
}

// readAgentRun reads the with of the step and the step keys that agent.run
// restricts. It reports every error, so that dagu validate prints them all.
func readAgentRun(ctx stepBuildContext, src agentRunSource, s *step) (*ir.AgentRun, ir.ErrorList) {
	var errs ir.ErrorList
	add := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	for _, key := range sortedKeys(src.raw) {
		if !slices.Contains(agentRunWithKeys, key) && !slices.Contains(agentRunPendingKeys, key) {
			add(unknownEntryKey(src.field(key), key, agentRunWithKeys))
		}
	}

	run := &ir.AgentRun{}
	provider, err := readAgentRunProvider(ctx, src)
	add(err)
	run.Provider = provider

	prompt, present, err := src.str("prompt")
	add(err)
	if !present {
		add(ir.NewValidationError(src.field("prompt"), nil, fmt.Errorf("agent.run needs a prompt")))
	}
	run.Prompt = prompt
	run.System, _, err = src.text("system")
	add(err)
	run.Connection, err = readAgentRunConnection(src)
	add(err)
	run.Model, _, err = src.str("model")
	add(err)
	run.Effort, _, err = src.enum("effort", effortLevels...)
	add(err)
	if number, present, err := src.integer("max_tool_iterations", 1); present {
		add(err)
		run.MaxToolIterations = &number
	}
	if number, present, err := src.integer("max_tool_calls", 1); present {
		add(err)
		run.MaxToolCalls = number
	}
	run.Sandbox, err = readAgentRunSandbox(src)
	add(err)
	add(inheritAgentRunModel(ctx, src, run))

	errs = append(errs, compileAgentRunToolKeys(ctx, src, run)...)
	if s.OutputSchema != nil {
		schema, ok := s.OutputSchema.(map[string]any)
		if !ok {
			add(ir.NewValidationError("output_schema", nil,
				fmt.Errorf("output_schema must be an inline JSON Schema object")))
		} else if err := validateAgentOutputSchema(schema); err != nil {
			add(ir.NewValidationError("output_schema", nil, err))
		}
	}
	if s.Container != nil {
		add(ir.NewValidationError("container", nil, fmt.Errorf("an agent.run step does not run in a container")))
	}
	if raw, present := src.raw[mcpServersKey]; present && agentRunReads(run.Provider, mcpServersKey) {
		if raw == nil {
			add(ir.NewValidationError(src.field(mcpServersKey), nil, fmt.Errorf("%s must be a list of entries, got null", mcpServersKey)))
		} else {
			run.MCPServers, err = parseMCPServers(raw, src.field(mcpServersKey))
			add(err)
		}
	}
	for _, key := range agentRunPendingKeys {
		if src.has(key) && !agentRunReads(run.Provider, key) {
			run.PendingKeys = append(run.PendingKeys, key)
		}
	}
	return run, errs
}

// agentRunReads reports whether this version reads the pending key of a step
// of the agent provider: mcp_servers only for a provider whose CLI reaches
// the MCP gateway.
func agentRunReads(provider, key string) bool {
	cli := agentCLI(provider)
	return key == mcpServersKey && cli != nil && cli.Agent.GatewayMissed != nil
}

// agentCLI returns the built-in CLI named provider when agent.run runs it,
// or nil.
func agentCLI(provider string) *agentcli.CLI {
	if cli, ok := agentcli.Lookup(provider); ok && cli.Agent != nil {
		return cli
	}
	return nil
}

// compileAgentRunToolKeys checks the keys dags, tools and skills of a step,
// and fills the compiled form. It reports the error of each key, of each
// built-in tool that the provider of the step does not have, and of each
// tool of dags whose name the provider reserves or a tool of the skills of
// the step takes.
func compileAgentRunToolKeys(ctx stepBuildContext, src agentRunSource, run *ir.AgentRun) ir.ErrorList {
	var errs ir.ErrorList
	agent := agentCLI(run.Provider)
	cli := &ir.AgentCLIConfig{}
	if raw, present := src.raw["dags"]; present {
		dags, err := parseDAGEntries(raw, src.field("dags"))
		if err == nil {
			cli.Tools, err = buildToolEntries(dags)
		}
		if err != nil {
			errs = append(errs, err)
		}
		for i, entry := range cli.Tools {
			if name := entry.ToolName(); agent != nil && slices.Contains(agent.MCP.Reserved, name) {
				errs = append(errs, ir.NewValidationError(src.field(fmt.Sprintf("dags[%d]", i)), nil,
					fmt.Errorf("the tool name %q is reserved for a tool of the provider %q", name, run.Provider)))
			}
		}
	}
	if raw, present := src.raw["tools"]; present {
		errs = append(errs, checkAgentRunBuiltinTools(src, run.Provider, raw)...)
		builtin, err := parseAgentRunTools(raw, src.field("tools"))
		if err != nil {
			errs = append(errs, err)
		}
		cli.Builtin = builtin
	}
	skills, err := parseSkillEntries(ctx.buildContext, src.raw["skills"], src.field("skills"))
	if err != nil {
		errs = append(errs, err)
	}
	var skillTools bool
	if agent != nil {
		_, skillTools = agent.Agent.Skills.(agentcli.SkillTools)
	}
	if len(skills) > 0 && skillTools {
		for i, entry := range cli.Tools {
			if name := entry.ToolName(); name == ir.LoadSkillToolName || name == ir.ReadSkillFileToolName {
				errs = append(errs, ir.NewValidationError(src.field(fmt.Sprintf("dags[%d]", i)), nil,
					fmt.Errorf("the tool name %q is reserved for a tool of the skills of the step", name)))
			}
		}
	}
	cli.Skills = skills
	run.CLI = cli
	return errs
}

// checkAgentRunBuiltinTools reports each built-in tool that the tool map
// tools names and the agent provider does not have (Spec 091, "Built-in
// tools"), whatever its settings. A step with no valid provider gets no such
// error.
func checkAgentRunBuiltinTools(src agentRunSource, provider string, tools any) ir.ErrorList {
	if provider == "" {
		return nil
	}
	toolMap, _ := tools.(map[string]any)
	builtin, _ := toolMap[toolCategoryBuiltin].(map[string]any)
	var has []string
	if cli := agentCLI(provider); cli != nil {
		has = cli.Agent.BuiltinTools
	}
	var errs ir.ErrorList
	for _, name := range builtinToolKeys {
		if _, named := builtin[name]; named && !slices.Contains(has, name) {
			errs = append(errs, ir.NewValidationError(src.field("tools."+toolCategoryBuiltin+"."+name), nil,
				fmt.Errorf("the provider %q has no built-in tool %q", provider, name)))
		}
	}
	return errs
}

// readAgentRunProvider reads the provider. It must be a literal name of an
// agent provider (Spec 091, "Provider"). It returns "" with an error otherwise.
func readAgentRunProvider(ctx stepBuildContext, src agentRunSource) (string, error) {
	provider, present, err := src.str("provider")
	switch {
	case err != nil:
		return "", err
	case !present:
		return "", ir.NewValidationError(src.field("provider"), nil,
			fmt.Errorf("agent.run needs a provider; it names the CLI provider"))
	case value.HasAnyReference(provider):
		return "", ir.NewValidationError(src.field("provider"), nil,
			fmt.Errorf("provider must be a literal name, not a reference: Dagu routes the run when it loads the DAG"))
	}
	if err := checkAgentRunProvider(provider, agentRunHarnesses(ctx)); err != nil {
		return "", ir.NewValidationError(src.field("provider"), nil, err)
	}
	return provider, nil
}

// inheritAgentRunModel gives the step the connection and model of the
// DAG-level llm block (Spec 093 "Keys"). An agent node never uses the CLI's
// own sign-in, so a provider with an adapter that names no connection takes
// llm.connection, and a step on that connection with no model takes
// llm.model. A step on a connection with no model fails.
func inheritAgentRunModel(ctx stepBuildContext, src agentRunSource, run *ir.AgentRun) error {
	var dagLLM *ir.LLMConfig
	if ctx.dag != nil {
		dagLLM = ctx.dag.LLM
	}
	if dagLLM == nil || dagLLM.Connection == "" {
		dagLLM = nil
	}
	if run.Connection == "" && !src.has("connection") && dagLLM != nil && agentcli.Resolve(run.Provider, agentRunHarnesses(ctx)).Model() != nil {
		run.Connection = dagLLM.Connection
	}
	if run.Connection == "" || src.has("model") {
		return nil
	}
	if dagLLM != nil && dagLLM.Connection == run.Connection {
		if len(dagLLM.Models) > 0 {
			return ir.NewValidationError("llm.model", nil, connectionBesideList(run.Connection))
		}
		run.Model = dagLLM.Model
	}
	if run.Model == "" {
		return ir.NewValidationError(src.field("model"), nil, missingConnectionModel(run.Connection))
	}
	return nil
}

// readAgentRunSandbox reads the key sandbox. It must be a literal boolean,
// since the worker that runs the step is chosen when the DAG loads (Spec 103,
// "Default and errors").
func readAgentRunSandbox(src agentRunSource) (bool, error) {
	raw, present := src.raw["sandbox"]
	if !present {
		return false, nil
	}
	sandbox, ok := raw.(bool)
	if !ok {
		return false, ir.NewValidationError(src.field("sandbox"), nil,
			fmt.Errorf("sandbox must be a literal true or false, not a reference: Dagu places the run on a worker when it loads the DAG"))
	}
	return sandbox, nil
}

// readAgentRunConnection reads the connection. It must be the literal name of
// a connection (Spec 093, "Keys").
func readAgentRunConnection(src agentRunSource) (string, error) {
	name, present, err := src.str("connection")
	switch {
	case err != nil || !present:
		return "", err
	case value.HasAnyReference(name):
		return "", ir.NewValidationError(src.field("connection"), nil,
			fmt.Errorf("connection must be a literal name, not a reference"))
	case connection.ValidateName(name) != nil:
		return "", ir.NewValidationError(src.field("connection"), nil,
			fmt.Errorf("connection must be up to 63 lowercase letters, digits, and hyphens, starting with a letter or digit"))
	}
	return name, nil
}

// checkAgentRunProvider checks that the provider is an agent provider and
// that no harnesses entry of defs takes its name (Spec 091, "Provider").
// The error does not print the value, which can hold a secret.
func checkAgentRunProvider(provider string, defs ir.HarnessDefinitions) error {
	if agentCLI(provider) != nil && agentcli.Resolve(provider, defs).CLI != nil {
		return nil
	}
	var quoted []string
	for _, cli := range agentcli.All() {
		if cli.Agent != nil {
			quoted = append(quoted, strconv.Quote(cli.Name))
		}
	}
	return fmt.Errorf("agent.run runs the agent providers %s", strings.Join(quoted, " and "))
}

// agentRunHarnesses returns the harnesses entries of the DAG.
func agentRunHarnesses(ctx stepBuildContext) ir.HarnessDefinitions {
	if ctx.dag == nil {
		return nil
	}
	return ctx.dag.Harnesses
}

func asInt(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int64:
		return int(v), v >= math.MinInt && v <= math.MaxInt
	case uint64:
		if v > math.MaxInt {
			return 0, false
		}
		return int(v), true
	default:
		return 0, false
	}
}
