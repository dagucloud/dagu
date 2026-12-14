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
// The provider of the step is any provider of harness.run, and each key of
// the step that needs a capability of the provider fails the step when the
// provider lacks it (agentRunNeeds). These errors follow every other error
// of the step, so dagu validate shows them all, and no DAG with such a step
// is saved, queued or run.

// agentRunWithKeys lists the keys of the with of an agent.run step.
var agentRunWithKeys = []string{
	"prompt", "system", "provider", "connection", "model", "effort",
	"dags", "tools", "skills", "max_tool_iterations", "max_tool_calls", mcpServersKey,
}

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

// CLIProtocolEffortLevels returns the effort levels that the CLI provider
// accepts on a model connection of protocol, from the lowest.
func CLIProtocolEffortLevels(provider string, protocol connection.Protocol) []string {
	if cli, ok := agentcli.Lookup(provider); ok && cli.Model != nil {
		if levels, ok := cli.Model.ProtocolEfforts[protocol]; ok {
			return slices.Clone(levels)
		}
	}
	return CLIEffortLevels(provider)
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
// harness.run with the provider of the step, on its model connection when
// it has one. The loader never changes the step it reads. A step with an
// error returns each error that it has, then the errors of its needs;
// validateAgentRunSteps checks the needs of a step with no other error.
func compileAgentRun(ctx stepBuildContext, s *step) (*step, *ir.AgentRun, error) {
	draft := s.AgentRun
	if draft == nil || !draft.ok {
		return nil, nil, ir.NewValidationError("agent_run", nil,
			fmt.Errorf("agent_run is not a key of a step; write the step with action: agent.run"))
	}
	src := agentRunSource{label: "with", raw: draft.with}
	run, errs := readAgentRun(ctx, src, s)
	if len(errs) > 0 {
		return nil, nil, appendAgentRunNeeds(ctx, errs, run, s)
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

// appendAgentRunNeeds appends to errs, the errors of the agent.run step s,
// the errors of the needs of run, its compiled form: the build of the DAG
// does not check a step that failed.
func appendAgentRunNeeds(ctx stepBuildContext, errs ir.ErrorList, run *ir.AgentRun, s *step) ir.ErrorList {
	if run == nil || run.Provider == "" {
		return errs
	}
	return append(errs, agentRunNeeds("", run, s.OutputSchema != nil, agentcli.Resolve(run.Provider, agentRunHarnesses(ctx)))...)
}

// validateAgentRunSteps checks each agent.run step of the DAG, at any depth,
// against the whole DAG, after its other checks, so that the errors of its
// needs come after every other error of the step. A step or a handler of the
// base config is checked against the harnesses entries of the DAG that
// inherits it: its provider must select the agent that it selected when the
// step was checked.
func validateAgentRunSteps(dag *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	walkSteps(dag, func(step ir.Step, path string) {
		if run := step.AgentRun; run != nil {
			provider, err := resolveAgentRunProvider(run.Provider, dag.Harnesses)
			if err == nil && run.ToolCalls != (provider.Driver() != nil) {
				err = fmt.Errorf("the provider %q selects another agent in this DAG than in its base config", run.Provider)
			}
			if err != nil {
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
			if err == nil {
				errs = append(errs, agentRunNeeds(path+".", run, step.HasOutputSchema(), provider)...)
			}
		}
	})
	return errs
}

// validateAgentRunConnections returns connection_required for each agent.run
// step of the DAG, at any depth, whose provider has a model adapter and that
// has no model connection: such a step never uses the CLI's own sign-in
// (Spec 093 "Policy"). A provider with no adapter runs on its own sign-in.
func validateAgentRunConnections(dag *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	walkSteps(dag, func(step ir.Step, path string) {
		run := step.AgentRun
		if run != nil && run.Connection == "" && agentcli.Resolve(run.Provider, dag.Harnesses).Model() != nil {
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
		if !slices.Contains(agentRunWithKeys, key) {
			add(unknownEntryKey(src.field(key), key, agentRunWithKeys))
		}
	}

	run := &ir.AgentRun{}
	provider, err := readAgentRunProvider(ctx, src)
	add(err)
	run.Provider = provider.Name
	run.ToolCalls = provider.Driver() != nil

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
	add(inheritAgentRunModel(ctx, src, run))

	errs = append(errs, compileAgentRunToolKeys(ctx, src, run, provider)...)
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
	if raw, present := src.raw[mcpServersKey]; present {
		if raw == nil {
			add(ir.NewValidationError(src.field(mcpServersKey), nil, fmt.Errorf("%s must be a list of entries, got null", mcpServersKey)))
		} else {
			run.MCPServers, err = parseMCPServers(raw, src.field(mcpServersKey))
			add(err)
		}
	}
	return run, errs
}

// compileAgentRunToolKeys checks the keys dags, tools and skills of a step
// of provider, and fills the compiled form. It reports the error of each
// key, and of each tool of dags whose name the provider reserves or a tool
// of the skills of the step takes.
func compileAgentRunToolKeys(ctx stepBuildContext, src agentRunSource, run *ir.AgentRun, provider agentcli.Provider) ir.ErrorList {
	var errs ir.ErrorList
	driver := provider.Driver()
	var reserved []string
	if driver != nil && provider.CLI.MCP != nil {
		reserved = provider.CLI.MCP.Reserved
	}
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
			if name := entry.ToolName(); slices.Contains(reserved, name) {
				errs = append(errs, ir.NewValidationError(src.field(fmt.Sprintf("dags[%d]", i)), nil,
					fmt.Errorf("the tool name %q is reserved for a tool of the provider %q", name, run.Provider)))
			}
		}
	}
	if raw, present := src.raw["tools"]; present {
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
	if driver != nil {
		_, skillTools = driver.Skills.(agentcli.SkillTools)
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

// readAgentRunProvider reads the provider. It must be the literal name of a
// built-in CLI or of an entry of harnesses (Spec 091, "Provider"). It
// returns the zero Provider with an error otherwise.
func readAgentRunProvider(ctx stepBuildContext, src agentRunSource) (agentcli.Provider, error) {
	name, present, err := src.str("provider")
	switch {
	case err != nil:
		return agentcli.Provider{}, err
	case !present:
		return agentcli.Provider{}, ir.NewValidationError(src.field("provider"), nil,
			fmt.Errorf("agent.run needs a provider; it names the CLI provider"))
	case value.HasAnyReference(name):
		return agentcli.Provider{}, ir.NewValidationError(src.field("provider"), nil,
			fmt.Errorf("provider must be a literal name, not a reference: Dagu routes the run when it loads the DAG"))
	}
	provider, err := resolveAgentRunProvider(name, agentRunHarnesses(ctx))
	if err != nil {
		return agentcli.Provider{}, ir.NewValidationError(src.field("provider"), nil, err)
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

// resolveAgentRunProvider returns the provider that name selects under defs,
// as harness.run selects it. The error does not print the name, which can
// hold a secret.
func resolveAgentRunProvider(name string, defs ir.HarnessDefinitions) (agentcli.Provider, error) {
	provider := agentcli.Resolve(name, defs)
	if provider.CLI == nil && provider.Definition == nil {
		quoted := make([]string, 0, len(agentcli.Names()))
		for _, cli := range agentcli.Names() {
			quoted = append(quoted, strconv.Quote(cli))
		}
		return agentcli.Provider{}, fmt.Errorf("the provider is neither a built-in CLI (%s) nor an entry of harnesses", strings.Join(quoted, ", "))
	}
	return provider, nil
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

// agentRunNeed is a key of an agent.run step and the capability of the
// provider that the key needs (Spec 091, "Capabilities").
type agentRunNeed struct {
	key        string
	capability string
	// uses reports whether a step uses the key; schema reports whether the
	// step has output_schema.
	uses func(run *ir.AgentRun, schema bool) bool
	// has reports whether the provider, whose driver is d or nil, has the
	// capability.
	has func(p agentcli.Provider, d *agentcli.Driver) bool
}

// agentRunNeedTable lists each key of an agent.run step that needs a
// capability of the provider.
var agentRunNeedTable = []agentRunNeed{
	{"system", "a system channel",
		func(r *ir.AgentRun, _ bool) bool { return r.System != "" },
		func(_ agentcli.Provider, d *agentcli.Driver) bool { return d != nil && d.System != nil }},
	{"dags", "a tool bridge",
		func(r *ir.AgentRun, _ bool) bool { return r.CLI != nil && len(r.CLI.Tools) > 0 },
		hasToolBridge},
	{"max_tool_calls", "a tool bridge",
		func(r *ir.AgentRun, _ bool) bool { return r.MaxToolCalls > 0 },
		hasToolBridge},
	{"tools", "control of its built-in tools",
		func(r *ir.AgentRun, _ bool) bool { return r.CLI != nil && r.CLI.Builtin != nil },
		func(_ agentcli.Provider, d *agentcli.Driver) bool { return d != nil && d.Tools != nil }},
	{"skills", "a skill delivery",
		func(r *ir.AgentRun, _ bool) bool { return r.CLI != nil && len(r.CLI.Skills) > 0 },
		func(_ agentcli.Provider, d *agentcli.Driver) bool { return d != nil && d.Skills != nil }},
	{"max_tool_iterations", "a turn limit",
		func(r *ir.AgentRun, _ bool) bool { return r.MaxToolIterations != nil },
		func(_ agentcli.Provider, d *agentcli.Driver) bool { return d != nil && d.Turns != nil }},
	{mcpServersKey, "an MCP gateway",
		func(r *ir.AgentRun, _ bool) bool { return r.MCPServers != nil },
		func(_ agentcli.Provider, d *agentcli.Driver) bool { return d != nil && d.GatewayMissed != nil }},
	{"output_schema", "a schema input",
		func(_ *ir.AgentRun, schema bool) bool { return schema },
		func(_ agentcli.Provider, d *agentcli.Driver) bool { return d != nil && d.Schema != nil }},
	{"connection", "a model adapter",
		func(r *ir.AgentRun, _ bool) bool { return r.Connection != "" },
		hasModelAdapter},
	{"model", "a model adapter",
		func(r *ir.AgentRun, _ bool) bool { return r.Model != "" },
		hasModelAdapter},
	{"effort", "a model adapter",
		func(r *ir.AgentRun, _ bool) bool { return r.Effort != "" },
		hasModelAdapter},
}

func hasToolBridge(p agentcli.Provider, d *agentcli.Driver) bool { return d != nil && p.CLI.MCP != nil }

func hasModelAdapter(p agentcli.Provider, _ *agentcli.Driver) bool { return p.Model() != nil }

// agentRunNeeds returns an error for each key of run, a step of provider,
// whose capability the provider lacks, for each built-in tool of the step
// that the provider cannot turn on alone or at all, and for each pair of its
// built-in tools that the provider cannot turn on together. schema reports
// whether the step has output_schema. The field of each error starts with
// at.
func agentRunNeeds(at string, run *ir.AgentRun, schema bool, provider agentcli.Provider) ir.ErrorList {
	driver := provider.Driver()
	var errs ir.ErrorList
	for _, need := range agentRunNeedTable {
		if need.uses(run, schema) && !need.has(provider, driver) {
			field := at + "with." + need.key
			if need.key == "output_schema" {
				field = at + need.key
			}
			errs = append(errs, ir.NewValidationError(field, nil,
				fmt.Errorf("the provider %q lacks %s, which %s needs", provider.Name, need.capability, need.key)))
		}
	}
	if run.CLI == nil || run.CLI.Builtin == nil || driver == nil || driver.Tools == nil {
		return errs
	}
	names := run.CLI.Builtin.Names()
	for _, name := range names {
		field := at + "with.tools." + toolCategoryBuiltin + "." + name
		if driver.Tools[name] == nil {
			errs = append(errs, ir.NewValidationError(field, nil,
				fmt.Errorf("the provider %q has no built-in tool %q", provider.Name, name)))
			continue
		}
		together := driver.Tools.Together(name)
		if !slices.ContainsFunc(together, func(other string) bool { return !slices.Contains(names, other) }) {
			continue
		}
		errs = append(errs, ir.NewValidationError(field, nil,
			fmt.Errorf("the provider %q turns on the built-in tool %q only with %s", provider.Name, name, strings.Join(together, ", "))))
	}
	for _, pair := range driver.ToolConflicts {
		if slices.Contains(names, pair[0]) && slices.Contains(names, pair[1]) {
			errs = append(errs, ir.NewValidationError(at+"with.tools."+toolCategoryBuiltin+"."+pair[1], nil,
				fmt.Errorf("the provider %q cannot turn on the built-in tool %q with %q", provider.Name, pair[1], pair[0])))
		}
	}
	return errs
}
