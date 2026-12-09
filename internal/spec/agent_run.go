// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/llm"
)

// Spec 091 defines the action agent.run. The loader checks a step with this
// action, compiles it into harness.run and keeps an ir.AgentRun with the step.
// This version runs a step of the built-in provider claude. The loader then
// refuses a step that uses a part of the action that this version checks and
// does not run yet (agentRunRefusals). dagu validate shows every error of the
// step, and no DAG with such a step is saved, queued or run.

// agentRunWithKeys lists the keys of the with of an agent.run step. Spec 093
// gives connection, model and effort to every CLI provider.
var agentRunWithKeys = []string{
	"prompt", "system", "provider", "connection", "model", "effort",
	"dags", "tools", "skills", "max_tool_iterations", "max_tool_calls",
}

// agentRunClaudeKeys lists the keys that only the provider claude runs.
var agentRunClaudeKeys = []string{"system", "dags", "tools", "skills", "max_tool_iterations", "max_tool_calls"}

// agentRunPendingKeys lists the keys of Spec 091 that this version does not
// read yet. A step with one fails with an error that names the key.
var agentRunPendingKeys = []string{"mcp_servers"}

// agentRunAction is the name of the action.
const agentRunAction = "agent.run"

// claudeProvider is the only CLI provider whose flags Spec 091 defines.
const claudeProvider = "claude"

// effortLevels are the values of the key effort of agent.run and
// harness.run, from the lowest to the highest (Spec 093, "Keys").
var effortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// cliEffortLevels lists the effort levels of a CLI that accepts fewer
// than the levels of Spec 093 ("CLIs"). Another CLI accepts each level.
var cliEffortLevels = map[string][]string{
	"pi": {"low", "medium", "high", "xhigh"},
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

// agentRunNotSupported builds the error of a key that the provider cannot run.
// The form is fixed by Spec 091.
func agentRunNotSupported(field, key, provider, reason string) error {
	return ir.NewValidationError(field, nil,
		fmt.Errorf("key %q is not supported by the provider %q: %s", key, provider, reason))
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
		return nil, nil, append(errs, agentRunRefusals("", run, agentRunHarnesses(ctx))...)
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
	return &compiled, run, nil
}

// agentRunRefusals returns the errors that refuse the parts of an agent.run
// step that this version checks and does not run yet: a provider other than
// the built-in claude, and the keys dags, skills and max_tool_calls of a
// claude step. The field of each error starts with at.
func agentRunRefusals(at string, run *ir.AgentRun, defs ir.HarnessDefinitions) ir.ErrorList {
	if run.Provider == "" {
		return nil
	}
	if !isAgentRunClaude(run.Provider, defs) {
		return ir.ErrorList{ir.NewValidationError(at+"with.provider", nil, fmt.Errorf(
			"the provider %q of agent.run is not supported by this version of Dagu yet; it runs only the built-in provider %q",
			run.Provider, claudeProvider))}
	}
	cli := run.CLI
	if cli == nil {
		cli = &ir.AgentCLIConfig{}
	}
	var errs ir.ErrorList
	for _, later := range []struct {
		field, key string
		used       bool
	}{
		{"with.dags", "dags", len(cli.Tools) > 0},
		{"with.skills", "skills", len(cli.Skills) > 0},
		{"with.max_tool_calls", "max_tool_calls", run.MaxToolCalls > 0},
	} {
		if later.used {
			errs = append(errs, agentRunNotYet(at+later.field, later.key))
		}
	}
	return errs
}

// refuseFailedAgentRun appends the refusals of a compiled agent.run step that
// fails a later check of the step. The errors of another step stay as they
// are.
func refuseFailedAgentRun(ctx stepBuildContext, errs ir.ErrorList, run *ir.AgentRun) ir.ErrorList {
	if run == nil {
		return errs
	}
	return append(errs, agentRunRefusals("", run, agentRunHarnesses(ctx))...)
}

// validateAgentRunSteps refuses each agent.run step of the DAG, at any depth,
// that this version cannot run. The build of the DAG calls it after its other
// checks, so that the refusals come after every other error of the step.
func validateAgentRunSteps(dag *ir.DAG) ir.ErrorList {
	var errs ir.ErrorList
	walkSteps(dag, func(step ir.Step, path string) {
		if step.AgentRun != nil {
			errs = append(errs, agentRunRefusals(path+".", step.AgentRun, dag.Harnesses)...)
			if declaresToolCalls(step) {
				errs = append(errs, ir.NewValidationError(path+".outputs", nil, fmt.Errorf(
					"the output %q of an agent.run step lists the tool calls of its agent; the step cannot declare it, and its stdout.outputs must name each output", ir.AgentToolCallsOutput)))
			}
			if step.HasOutputSchema() && publishesBesideSchema(step) {
				errs = append(errs, ir.NewValidationError(path+".outputs", nil, fmt.Errorf(
					"an agent.run step with output_schema publishes each property of its result; it cannot also have stdout.outputs, the object form of output, or an output named as a property")))
			}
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
	add(inheritAgentRunModel(ctx, src, run))

	// A key that the provider can never run gets that error, not the one of a
	// later version.
	otherProvider := false
	if provider != "" {
		otherProvider = !isAgentRunClaude(provider, agentRunHarnesses(ctx))
		errs = append(errs, checkAgentRunProviderKeys(ctx, src, s, run, otherProvider)...)
	}
	if !otherProvider {
		errs = append(errs, compileAgentRunClaudeKeys(ctx, src, run)...)
	}
	for _, key := range agentRunPendingKeys {
		if src.has(key) && (!otherProvider || !slices.Contains(agentRunClaudeKeys, key)) {
			add(agentRunNotYet(src.field(key), key))
		}
	}
	if s.OutputSchema != nil && !otherProvider {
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
	return run, errs
}

// compileAgentRunClaudeKeys checks the keys dags, tools and skills of a step
// with the provider claude, and fills the compiled form. It reports the error
// of each key.
func compileAgentRunClaudeKeys(ctx stepBuildContext, src agentRunSource, run *ir.AgentRun) ir.ErrorList {
	var errs ir.ErrorList
	cli := &ir.AgentCLIConfig{}
	if raw, present := src.raw["dags"]; present {
		dags, err := parseDAGEntries(raw, src.field("dags"))
		if err == nil {
			cli.Tools, err = buildToolEntries(dags)
		}
		if err != nil {
			errs = append(errs, err)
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
	cli.Skills = skills
	run.CLI = cli
	// A key that compiles to nothing, such as dags: [], leaves nothing that
	// agentRunRefusals sees, so its refusal comes here.
	for _, key := range []struct {
		name  string
		empty bool
	}{
		{"dags", len(cli.Tools) == 0},
		{"skills", len(cli.Skills) == 0},
	} {
		if key.empty && src.has(key.name) {
			errs = append(errs, agentRunNotYet(src.field(key.name), key.name))
		}
	}
	return errs
}

// readAgentRunProvider reads the provider. It must be a literal name of a CLI
// provider (Spec 091, "Provider"). It returns "" with an error otherwise.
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
	if err := checkAgentRunProvider(ctx, provider); err != nil {
		return "", ir.NewValidationError(src.field("provider"), nil, err)
	}
	return provider, nil
}

// inheritAgentRunModel gives the step the connection and model of the
// DAG-level llm block (Spec 093 "Keys"). An agent node is untrusted, so a
// provider with an adapter that names no connection takes llm.connection,
// and a step on that connection with no model takes llm.model. A step on a
// connection with no model fails.
func inheritAgentRunModel(ctx stepBuildContext, src agentRunSource, run *ir.AgentRun) error {
	var dagLLM *ir.LLMConfig
	if ctx.dag != nil {
		dagLLM = ctx.dag.LLM
	}
	if dagLLM == nil || dagLLM.Connection == "" {
		dagLLM = nil
	}
	if run.Connection == "" && !src.has("connection") && dagLLM != nil && ir.HasHarnessAdapter(run.Provider, agentRunHarnesses(ctx)) {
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

// checkAgentRunProvider checks that the provider is a CLI provider (Spec 091,
// "Provider"): a harnesses entry of the DAG, except an ACP entry, or a built-in
// CLI provider that is not also a chat provider.
func checkAgentRunProvider(ctx stepBuildContext, provider string) error {
	if def, ok := agentRunHarnesses(ctx)[provider]; ok && def != nil {
		if def.Protocol == ir.HarnessProtocolACP {
			return fmt.Errorf("the provider %q is an ACP harness, which agent.run does not run", provider)
		}
		return nil
	}
	if isAgentRunCLIProvider(provider) {
		return nil
	}
	if _, err := llm.ParseProviderType(provider); err == nil {
		return fmt.Errorf("the provider %q is a chat provider, and agent.run runs a CLI provider; use chat.completion to call a model API", provider)
	}
	return fmt.Errorf("the provider is not a CLI provider or a harnesses entry; the CLI providers are %s",
		strings.Join(agentRunCLIProviderNames(), ", "))
}

// checkAgentRunProviderKeys checks the keys against the provider: a provider
// other than claude runs only prompt and the keys of Spec 093 (Spec 091, "Keys
// of the other providers"), a built-in CLI with no adapter cannot use a
// connection, and the CLI must accept the effort level (Spec 093, "CLIs").
func checkAgentRunProviderKeys(ctx stepBuildContext, src agentRunSource, s *step, run *ir.AgentRun, otherProvider bool) ir.ErrorList {
	var errs ir.ErrorList
	builtin := ir.IsEffectiveBuiltinCLIHarnessProvider(run.Provider, agentRunHarnesses(ctx))
	if otherProvider {
		reason := fmt.Sprintf("the provider %q supports only prompt, connection, model, effort and timeout_sec; Spec 091 defines the flags of claude only", run.Provider)
		for _, key := range agentRunClaudeKeys {
			if src.has(key) {
				errs = append(errs, agentRunNotSupported(src.field(key), key, run.Provider, reason))
			}
		}
		if s.OutputSchema != nil {
			errs = append(errs, agentRunNotSupported("output_schema", "output_schema", run.Provider, reason))
		}
	}
	if run.Connection != "" && builtin && !ir.HasHarnessAdapter(run.Provider, agentRunHarnesses(ctx)) {
		errs = append(errs, ir.NewValidationError(src.field("connection"), nil, adapterMissing(run.Provider)))
	}
	if levels, ok := cliEffortLevels[run.Provider]; ok && builtin && run.Effort != "" && !slices.Contains(levels, run.Effort) {
		errs = append(errs, ir.NewValidationError(src.field("effort"), nil, effortUnsupported(run.Provider, levels)))
	}
	return errs
}

// isAgentRunClaude reports whether the provider is the built-in CLI claude
// under the harnesses entries defs.
func isAgentRunClaude(provider string, defs ir.HarnessDefinitions) bool {
	return provider == claudeProvider && ir.IsEffectiveBuiltinCLIHarnessProvider(provider, defs)
}

// agentRunHarnesses returns the harnesses entries of the DAG.
func agentRunHarnesses(ctx stepBuildContext) ir.HarnessDefinitions {
	if ctx.dag == nil {
		return nil
	}
	return ctx.dag.Harnesses
}

// isAgentRunCLIProvider reports whether the name is a built-in CLI provider of
// Spec 091: a built-in CLI harness provider that is not also a chat provider.
func isAgentRunCLIProvider(name string) bool {
	if !ir.IsBuiltinCLIHarnessProvider(name) {
		return false
	}
	_, err := llm.ParseProviderType(name)
	return err != nil
}

// agentRunCLIProviderNames returns the built-in CLI providers of Spec 091,
// sorted.
func agentRunCLIProviderNames() []string {
	var names []string
	for _, name := range ir.BuiltinCLIHarnessProviderNames() {
		if isAgentRunCLIProvider(name) {
			names = append(names, name)
		}
	}
	return names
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
