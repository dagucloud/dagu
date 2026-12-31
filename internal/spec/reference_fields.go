// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

type ReferenceField struct {
	Path          string
	Value         string
	noticePath    string
	OwnerStepName string
	OwnerStepID   string
	// OwnerStepPath is the spec path of the owning step, such as "steps[0]" or
	// "handler_on.exit". It is empty for ir.DAG-level fields.
	OwnerStepPath string
	Field         cmnvalue.Field
	// topLevelStepIndex is the index into DAG.Steps of the top-level step that
	// owns the field, including fields of foreach body steps. It is -1 for
	// DAG-level and handler fields.
	topLevelStepIndex int
	// commandCheck marks the text of a condition that is checked by running it
	// as a command.
	commandCheck bool
	// fixedToolInput marks a text of a fixed input of a DAG tool, which the
	// child run gets as a param.
	fixedToolInput bool
	// agentText marks the prompt, the system text or a fixed input of a DAG
	// tool of an agent.run step, which can hold private data.
	agentText bool
	// cliMCPCredential marks the url or a header value of an inline entry of
	// mcp_servers on a step that runs a CLI, which takes no secret.
	cliMCPCredential bool
}

type referenceFieldWalker struct {
	fields []ReferenceField
	// topLevelStepIndex is stamped on every field added while walking a
	// top-level step and its foreach bodies.
	topLevelStepIndex int
}

func ReferenceFields(dag *ir.DAG) []ReferenceField {
	w := referenceFieldWalker{topLevelStepIndex: -1}
	w.walkDAG(dag)
	return w.fields
}

func (w *referenceFieldWalker) add(field ReferenceField) {
	if field.Value == "" {
		return
	}
	field.topLevelStepIndex = w.topLevelStepIndex
	w.fields = append(w.fields, field)
}

func (f ReferenceField) noticeFieldPath() string {
	if f.noticePath != "" {
		return f.noticePath
	}
	return f.Path
}

func (w *referenceFieldWalker) walkDAG(dag *ir.DAG) {
	if dag == nil {
		return
	}
	root := ReferenceField{Field: cmnvalue.WorkflowField("")}
	w.walkEnvWith("env", dag.Env, root, cmnvalue.DAGEnvField)
	for i, dotenv := range dag.Dotenv {
		path := fmt.Sprintf("dotenv[%d]", i)
		w.add(root.withPathValue(path, dotenv).withField(cmnvalue.DotenvPathField(path)))
	}
	w.add(root.withPathValue("shell", dag.Shell).withField(cmnvalue.DAGShellField("shell")))
	for i, arg := range dag.ShellArgs {
		path := fmt.Sprintf("shell_args[%d]", i)
		w.add(root.withPathValue(path, arg).withField(cmnvalue.DAGShellField(path)))
	}
	w.add(root.withPathValue("working_dir", dag.WorkingDir).withField(cmnvalue.DAGWorkingDirField("working_dir")))
	w.add(root.withPathValue("queue", dag.Queue).withField(cmnvalue.WorkflowField("queue")))
	w.walkConditions("preconditions", dag.Preconditions, root)
	w.walkContainer("container", dag.Container, root)
	w.walkSandbox(sandboxKey, dag.Sandbox, root)
	w.walkSSH("ssh", dag.SSH, root)

	for i := range dag.Steps {
		w.topLevelStepIndex = i
		w.walkStep(fmt.Sprintf("steps[%d]", i), dag.Steps[i])
	}
	w.topLevelStepIndex = -1
	w.walkHandlerStep("handler_on.init", dag.HandlerOn.Init)
	w.walkHandlerStep("handler_on.success", dag.HandlerOn.Success)
	w.walkHandlerStep("handler_on.failure", dag.HandlerOn.Failure)
	w.walkHandlerStep("handler_on.abort", dag.HandlerOn.Abort)
	w.walkHandlerStep("handler_on.exit", dag.HandlerOn.Exit)
	w.walkHandlerStep("handler_on.wait", dag.HandlerOn.Wait)
}

func (w *referenceFieldWalker) walkHandlerStep(path string, step *ir.Step) {
	if step == nil {
		return
	}
	w.walkStep(path, *step)
}

func (w *referenceFieldWalker) walkStep(path string, step ir.Step) {
	base := ReferenceField{
		OwnerStepName: step.Name,
		OwnerStepID:   step.ID,
		OwnerStepPath: path,
		Field:         cmnvalue.WorkflowField(""),
	}
	command := registry.CommandResolution(context.Background(), step)
	scriptCommand := registry.ScriptResolution(context.Background(), step)

	w.add(base.withPathValue(path+".run", step.Script).withField(scriptReferenceField(path+".run", step, scriptCommand)))
	if !literalJQFilter(step) {
		w.walkStepCommands(path, step, base, command)
	}
	w.add(base.withPathValue(path+".shell", step.Shell).withField(cmnvalue.StepShellField(path + ".shell")))
	for i, arg := range step.ShellArgs {
		fieldPath := fmt.Sprintf("%s.shell_args[%d]", path, i)
		w.add(base.withPathValue(fieldPath, arg).withField(cmnvalue.StepShellField(fieldPath)))
	}

	w.walkStringLeaves(path+".with", step.ExecutorConfig.Config, base.withField(registry.ConfigField(step, path+".with")))
	if step.HumanTask != nil {
		fieldPath := path + ".with.prompt"
		w.add(base.withPathValue(fieldPath, step.HumanTask.Prompt).withField(cmnvalue.WorkflowField(fieldPath)))
		for i, artifact := range step.HumanTask.Artifacts {
			artifactPath := fmt.Sprintf("%s.with.artifacts[%d]", path, i)
			w.add(base.withPathValue(artifactPath, artifact).withField(cmnvalue.StepArtifactOutputField(artifactPath)))
		}
	}
	w.add(base.withPathValue(path+".working_dir", step.Dir).withField(cmnvalue.StepDirField(path + ".working_dir")))
	if step.WaitFor != nil {
		for i, condition := range step.WaitFor.Conditions {
			fieldPath := path + ".wait_for"
			if len(step.WaitFor.Conditions) > 1 {
				fieldPath = fmt.Sprintf("%s[%d]", fieldPath, i)
			}
			w.add(base.withPathValue(fieldPath, condition).withField(cmnvalue.WorkflowField(fieldPath)))
		}
	}
	w.walkEnvWith(path+".env", step.Env, base, cmnvalue.StepEnvField)
	w.walkConditions(path+".preconditions", step.Preconditions, base)
	w.walkRouter(path+".with", step.Router, base)
	w.walkRetryPolicy(path+".retry_policy", step.RetryPolicy, base)
	w.walkRepeatPolicy(path+".repeat_policy", step.RepeatPolicy, base)
	if step.RepeatPolicy.Condition != nil {
		w.addConditionText(path+".repeat_policy.condition", step.RepeatPolicy.Condition, base)
		w.addNumericExpected(path+".repeat_policy.expected", step.RepeatPolicy.Condition.Expected, base)
	}
	w.walkSubDAG(path+".child_dag", step.SubDAG, base)
	if step.Parallel != nil {
		w.walkParallel(path+".parallel", step.Parallel, base)
	}
	if step.Foreach != nil {
		w.walkForeach(path+".foreach", step.Foreach, base)
	}
	w.add(base.withPathValue(path+".stdin", step.Stdin).withField(cmnvalue.StepArtifactOutputField(path + ".stdin")))
	w.add(base.withPathValue(path+".stdout", step.Stdout).withField(cmnvalue.StepArtifactOutputField(path + ".stdout")))
	w.add(base.withPathValue(path+".stdout.artifact", step.StdoutArtifact).withField(cmnvalue.StepArtifactOutputField(path + ".stdout.artifact")))
	w.add(base.withPathValue(path+".stderr", step.Stderr).withField(cmnvalue.StepArtifactOutputField(path + ".stderr")))
	w.add(base.withPathValue(path+".stderr.artifact", step.StderrArtifact).withField(cmnvalue.StepArtifactOutputField(path + ".stderr.artifact")))
	if step.StdoutOutputs != nil {
		w.walkStdoutOutputs(path+".stdout.outputs", step.StdoutOutputs, base)
	}
	w.walkStructuredOutput(path+".output", step.StructuredOutput, base)
	w.walkContainer(path+".container", step.Container, base)
	w.walkSandbox(path+"."+sandboxKey, step.Sandbox, base)
	w.walkLLM(path+".llm", step.LLM, base)
	w.walkMessages(path+".messages", step.Messages, base)
	w.walkAgentRun(path, step.AgentRun, base)
	cli := base
	cli.cliMCPCredential = true
	w.walkMCPServers(path+".with.mcp_servers", step.HarnessMCPServers, cli)
}

// walkAgentRun adds the fields of an agent.run step that no other walker
// reaches: the prompt, the stdin, the system text, the args of the step and
// of each entry of its fallback, the fixed inputs of the DAG tools, and the
// url and header values of its inline mcp_servers entries.
func (w *referenceFieldWalker) walkAgentRun(path string, agent *ir.AgentRun, base ReferenceField) {
	if agent == nil {
		return
	}
	cli := base
	cli.cliMCPCredential = true
	w.walkMCPServers(path+".with.mcp_servers", agent.MCPServers, cli)
	base.agentText = true
	promptPath := path + ".with.prompt"
	w.add(base.withPathValue(promptPath, agent.Prompt).withField(cmnvalue.WorkflowField(promptPath)))
	stdinPath := path + ".with.stdin"
	w.add(base.withPathValue(stdinPath, agent.Stdin).withField(cmnvalue.WorkflowField(stdinPath)))
	systemPath := path + ".with.system"
	w.add(base.withPathValue(systemPath, agent.System).withField(cmnvalue.WorkflowField(systemPath)))
	w.walkAgentRunArgs(path+".with", agent.Args, base)
	for i, entry := range agent.Fallback {
		w.walkAgentRunArgs(fmt.Sprintf("%s.with.fallback[%d]", path, i), entry.Args, base)
	}
	if agent.CLI != nil {
		w.walkToolEntries(path+".with.dags", agent.CLI.Tools, base)
	}
}

// walkAgentRunArgs adds each of args, the args of an agent.run attempt at
// path, which the step resolves when it starts.
func (w *referenceFieldWalker) walkAgentRunArgs(path string, args []string, base ReferenceField) {
	for i, arg := range args {
		argPath := fmt.Sprintf("%s.args[%d]", path, i)
		w.add(base.withPathValue(argPath, arg).withField(cmnvalue.WorkflowField(argPath)))
	}
}

// walkMCPServers adds the url and the header values of each inline entry of
// mcp_servers at path, which the step resolves when it starts.
func (w *referenceFieldWalker) walkMCPServers(path string, servers []ir.MCPServer, base ReferenceField) {
	for i, server := range servers {
		if !server.Inline() {
			continue
		}
		urlPath := fmt.Sprintf("%s[%d].url", path, i)
		w.add(base.withPathValue(urlPath, server.URL).withField(cmnvalue.ExecutorConfigField(urlPath)))
		for _, name := range sortedKeys(server.Headers) {
			headerPath := fmt.Sprintf("%s[%d].headers.%s", path, i, name)
			w.add(base.withPathValue(headerPath, server.Headers[name]).withField(cmnvalue.ExecutorConfigField(headerPath)))
		}
	}
}

func (w *referenceFieldWalker) walkStepCommands(path string, step ir.Step, base ReferenceField, command cmnvalue.CommandContext) {
	w.add(base.withPathValue(path+".command", step.Command).withField(cmnvalue.DirectCommandField(path+".command", command)))
	w.add(base.withPathValue(path+".cmd_with_args", step.CmdWithArgs).withField(cmnvalue.ShellCommandField(path+".cmd_with_args", command)))
	w.add(base.withPathValue(path+".cmd_args_sys", step.CmdArgsSys).withField(cmnvalue.DirectCommandField(path+".cmd_args_sys", command)))
	w.add(base.withPathValue(path+".shell_cmd_args", step.ShellCmdArgs).withField(cmnvalue.ShellCommandField(path+".shell_cmd_args", command)))
	for i, arg := range step.Args {
		fieldPath := fmt.Sprintf("%s.args[%d]", path, i)
		w.add(base.withPathValue(fieldPath, arg).withField(cmnvalue.DirectCommandField(fieldPath, command)))
	}
	for i, cmd := range step.Commands {
		noticePath := commandEntryNoticePath(path, i, len(step.Commands))
		commandPath := fmt.Sprintf("%s.run[%d].command", path, i)
		w.add(base.withPathValue(commandPath, cmd.Command).
			withNoticePath(noticePath).
			withField(cmnvalue.DirectCommandField(commandPath, command)))
		cmdWithArgsPath := fmt.Sprintf("%s.run[%d].cmd_with_args", path, i)
		w.add(base.withPathValue(cmdWithArgsPath, cmd.CmdWithArgs).
			withNoticePath(noticePath).
			withField(cmnvalue.ShellCommandField(cmdWithArgsPath, command)))
		for j, arg := range cmd.Args {
			argPath := fmt.Sprintf("%s.run[%d].args[%d]", path, i, j)
			w.add(base.withPathValue(argPath, arg).
				withNoticePath(noticePath).
				withField(cmnvalue.DirectCommandField(argPath, command)))
		}
	}
}

func scriptReferenceField(path string, step ir.Step, command cmnvalue.CommandContext) cmnvalue.Field {
	if step.ExecutorConfig.IsVerbatimScript() {
		return cmnvalue.TemplateScriptField(path)
	}
	if step.ExecutorConfig.IsCommand() {
		return cmnvalue.CommandScriptField(path, command)
	}
	return cmnvalue.ShellCommandField(path, command)
}

func commandEntryNoticePath(stepPath string, index, count int) string {
	if count == 1 {
		return stepPath + ".run"
	}
	return fmt.Sprintf("%s.run[%d]", stepPath, index)
}

func (w *referenceFieldWalker) walkRetryPolicy(path string, policy ir.RetryPolicy, base ReferenceField) {
	w.add(base.withPathValue(path+".limit", policy.LimitStr).withField(cmnvalue.RetryIntegerField(path + ".limit")))
	w.add(base.withPathValue(path+".interval_sec", policy.IntervalSecStr).withField(cmnvalue.RetryIntegerField(path + ".interval_sec")))
}

func (w *referenceFieldWalker) walkRepeatPolicy(path string, policy ir.RepeatPolicy, base ReferenceField) {
	w.add(base.withPathValue(path+".limit", policy.LimitStr).withField(cmnvalue.RepeatIntegerField(path + ".limit")))
	w.add(base.withPathValue(path+".interval_sec", policy.IntervalStr).withField(cmnvalue.RepeatIntegerField(path + ".interval_sec")))
	w.add(base.withPathValue(path+".max_interval_sec", policy.MaxIntervalStr).withField(cmnvalue.RepeatIntegerField(path + ".max_interval_sec")))
}

func (w *referenceFieldWalker) walkSubDAG(path string, subDAG *ir.SubDAG, base ReferenceField) {
	if subDAG == nil {
		return
	}
	w.add(base.withPathValue(path+".name", subDAG.Name).withField(cmnvalue.SubDAGNameField(path + ".name")))
	w.add(base.withPathValue(path+".params", subDAG.Params).withField(cmnvalue.SubDAGParamsField(path + ".params")))
}

func (w *referenceFieldWalker) walkLLM(path string, llm *ir.LLMConfig, base ReferenceField) {
	if llm == nil {
		return
	}
	w.add(base.withPathValue(path+".system", llm.System).withField(cmnvalue.WorkflowField(path + ".system")))
	w.add(base.withPathValue(path+".provider", llm.Provider).withField(cmnvalue.ExecutorConfigField(path + ".provider")))
	w.add(base.withPathValue(path+".model", llm.Model).withField(cmnvalue.ExecutorConfigField(path + ".model")))
	w.add(base.withPathValue(path+".base_url", llm.BaseURL).withField(cmnvalue.ExecutorConfigField(path + ".base_url")))
	for i, model := range llm.Models {
		modelPath := fmt.Sprintf("%s.model[%d]", path, i)
		w.add(base.withPathValue(modelPath+".provider", model.Provider).withField(cmnvalue.ExecutorConfigField(modelPath + ".provider")))
		w.add(base.withPathValue(modelPath+".name", model.Name).withField(cmnvalue.ExecutorConfigField(modelPath + ".name")))
		w.add(base.withPathValue(modelPath+".base_url", model.BaseURL).withField(cmnvalue.ExecutorConfigField(modelPath + ".base_url")))
	}
	w.walkToolEntries(path+".dags", llm.ToolEntries, base)
	w.walkMCPServers(path+".mcp_servers", llm.MCPServers, base)
}

// walkToolEntries adds the fields of the tool entries that the step resolves
// when it starts: the fixed inputs of a DAG entry, with each text of an object
// or list value. dagsPath is the path of the key dags.
func (w *referenceFieldWalker) walkToolEntries(dagsPath string, entries []ir.ToolEntry, base ReferenceField) {
	for i, entry := range entries {
		if entry.Kind != ir.ToolEntryDAG {
			continue
		}
		for _, name := range sortedKeys(entry.Params) {
			if entry.Params[name].FromAI {
				continue
			}
			fieldPath := fmt.Sprintf("%s[%d].params.%s", dagsPath, i, name)
			input := base.withField(cmnvalue.WorkflowField(fieldPath))
			input.fixedToolInput = true
			w.walkStringLeaves(fieldPath, entry.Params[name].Value, input)
		}
	}
}

func (w *referenceFieldWalker) walkMessages(path string, messages []ir.PromptMessage, base ReferenceField) {
	for i, message := range messages {
		fieldPath := fmt.Sprintf("%s[%d].content", path, i)
		w.add(base.withPathValue(fieldPath, message.Content).withField(cmnvalue.WorkflowField(fieldPath)))
	}
}

func (w *referenceFieldWalker) walkConditions(path string, conditions []*ir.Condition, base ReferenceField) {
	for i, condition := range conditions {
		if condition == nil {
			continue
		}
		w.addConditionText(fmt.Sprintf("%s[%d].condition", path, i), condition, base)
		evalPath := fmt.Sprintf("%s[%d].eval", path, i)
		w.add(base.withPathValue(evalPath, condition.Eval).withField(cmnvalue.ConditionEvalField(evalPath)))
		w.addNumericExpected(fmt.Sprintf("%s[%d].expected", path, i), condition.Expected, base)
		for j, expected := range condition.ExpectedAny {
			w.addNumericExpected(fmt.Sprintf("%s[%d].expected_any[%d]", path, i, j), expected, base)
		}
	}
}

func (w *referenceFieldWalker) addConditionText(fieldPath string, condition *ir.Condition, base ReferenceField) {
	field := base.withPathValue(fieldPath, condition.Condition).withField(cmnvalue.ConditionValueField(fieldPath))
	field.commandCheck = condition.RunsCommand()
	w.add(field)
}

// walkRouter adds the value of a router step and the numeric patterns of its
// routes, which the route condition of each target resolves.
func (w *referenceFieldWalker) walkRouter(path string, router *ir.RouterConfig, base ReferenceField) {
	if router == nil {
		return
	}
	valuePath := path + ".value"
	w.add(base.withPathValue(valuePath, router.Value).withField(cmnvalue.ConditionValueField(valuePath)))
	for _, route := range router.Routes {
		w.addNumericExpected(path+".routes."+route.Pattern, route.Pattern, base)
	}
}

// addNumericExpected records expected only when it is a numeric comparison,
// which is the one form that resolves a value reference. A literal or regex
// pattern stays literal, so reporting it here would describe a resolution that
// never happens.
func (w *referenceFieldWalker) addNumericExpected(fieldPath, expected string, base ReferenceField) {
	if !stringutil.HasNumericPrefix(expected) {
		return
	}
	w.add(base.withPathValue(fieldPath, expected).withField(cmnvalue.ConditionValueField(fieldPath)))
}

func (w *referenceFieldWalker) walkEnvWith(path string, env []string, base ReferenceField, fieldForPath func(string) cmnvalue.Field) {
	for i, entry := range env {
		_, value, ok := strings.Cut(entry, "=")
		if !ok {
			value = entry
		}
		fieldPath := fmt.Sprintf("%s[%d]", path, i)
		w.add(base.withPathValue(fieldPath, value).withField(fieldForPath(fieldPath)))
	}
}

func (w *referenceFieldWalker) walkParallel(path string, parallel *ir.ParallelConfig, base ReferenceField) {
	w.add(base.withPathValue(path+".variable", parallel.Variable).withField(cmnvalue.ParallelItemField(path + ".variable")))
	for i, item := range parallel.Items {
		itemPath := fmt.Sprintf("%s.items[%d]", path, i)
		w.add(base.withPathValue(itemPath+".value", item.Value).withField(cmnvalue.ParallelItemField(itemPath + ".value")))
		for _, key := range sortedStringKeys(item.Params) {
			fieldPath := itemPath + ".params." + key
			w.add(base.withPathValue(fieldPath, item.Params[key]).withField(cmnvalue.ParallelItemParamField(fieldPath)))
		}
	}
}

func (w *referenceFieldWalker) walkForeach(path string, foreach *ir.ForeachConfig, base ReferenceField) {
	w.add(base.withPathValue(path+".items", foreach.ItemsExpr).withField(cmnvalue.WorkflowField(path + ".items")))
	w.walkStringLeaves(path+".items", foreach.Items, base.withField(cmnvalue.WorkflowField(path+".items")))
	w.add(base.withPathValue(path+".key", foreach.Key).withField(cmnvalue.WorkflowField(path + ".key")))
	for i, step := range foreach.Steps {
		w.walkStep(fmt.Sprintf("%s.steps[%d]", path, i), step)
	}
	for _, key := range sortedStringKeys(foreach.Collect) {
		fieldPath := path + ".collect." + key
		w.add(base.withPathValue(fieldPath, foreach.Collect[key]).withField(cmnvalue.WorkflowField(fieldPath)))
	}
}

func (w *referenceFieldWalker) walkStdoutOutputs(path string, outputs *ir.StepOutputsConfig, base ReferenceField) {
	for _, key := range sortedStringKeys(outputs.Fields) {
		entry := outputs.Fields[key]
		if entry.HasValue {
			fieldPath := path + ".fields." + key + ".value"
			w.walkStringLeaves(fieldPath, entry.Value, base.withField(cmnvalue.StructuredOutputLiteralField(fieldPath)))
		}
	}
}

func (w *referenceFieldWalker) walkStructuredOutput(path string, output map[string]ir.StepOutputEntry, base ReferenceField) {
	for _, key := range sortedStringKeys(output) {
		entry := output[key]
		if entry.HasValue {
			fieldPath := path + "." + key + ".value"
			w.walkStringLeaves(fieldPath, entry.Value, base.withField(cmnvalue.StructuredOutputLiteralField(fieldPath)))
		}
		fieldPath := path + "." + key + ".path"
		w.add(base.withPathValue(fieldPath, entry.Path).withField(cmnvalue.StructuredOutputPathField(fieldPath)))
	}
}

func (w *referenceFieldWalker) walkContainer(path string, container *ir.Container, base ReferenceField) {
	if container == nil {
		return
	}
	w.add(base.withPathValue(path+".exec", container.Exec).withField(cmnvalue.ContainerField(path + ".exec")))
	w.add(base.withPathValue(path+".image", container.Image).withField(cmnvalue.ContainerField(path + ".image")))
	w.add(base.withPathValue(path+".name", container.Name).withField(cmnvalue.ContainerField(path + ".name")))
	w.add(base.withPathValue(path+".user", container.User).withField(cmnvalue.ContainerField(path + ".user")))
	w.add(base.withPathValue(path+".working_dir", container.WorkingDir).withField(cmnvalue.ContainerField(path + ".working_dir")))
	w.add(base.withPathValue(path+".network", container.Network).withField(cmnvalue.ContainerField(path + ".network")))
	for i, value := range container.Volumes {
		fieldPath := fmt.Sprintf("%s.volumes[%d]", path, i)
		w.add(base.withPathValue(fieldPath, value).withField(cmnvalue.ContainerField(fieldPath)))
	}
	for i, value := range container.Ports {
		fieldPath := fmt.Sprintf("%s.ports[%d]", path, i)
		w.add(base.withPathValue(fieldPath, value).withField(cmnvalue.ContainerField(fieldPath)))
	}
	w.walkEnvWith(path+".env", container.Env, base, cmnvalue.ContainerEnvField)
	for i, value := range container.EnvFile {
		fieldPath := fmt.Sprintf("%s.env_file[%d]", path, i)
		w.add(base.withPathValue(fieldPath, value).withField(cmnvalue.ContainerField(fieldPath)))
	}
	for i, value := range container.Command {
		fieldPath := fmt.Sprintf("%s.command[%d]", path, i)
		w.add(base.withPathValue(fieldPath, value).
			withField(cmnvalue.DirectCommandField(fieldPath, cmnvalue.CommandContext{Target: cmnvalue.CommandTargetDocker})))
	}
	for i, value := range container.Shell {
		fieldPath := fmt.Sprintf("%s.shell[%d]", path, i)
		w.add(base.withPathValue(fieldPath, value).withField(cmnvalue.ShellCommandField(fieldPath, cmnvalue.CommandContext{Target: cmnvalue.CommandTargetDocker, ShellConfigured: true})))
	}
}

// walkSandbox emits the keys of a sandbox that can hold references.
func (w *referenceFieldWalker) walkSandbox(path string, sandbox *ir.Sandbox, base ReferenceField) {
	if sandbox == nil {
		return
	}
	w.add(base.withPathValue(path+".image", sandbox.Image).withField(cmnvalue.WorkflowField(path + ".image")))
	w.add(base.withPathValue(path+".name", sandbox.Name).withField(cmnvalue.WorkflowField(path + ".name")))
}

// walkSSH emits the DAG-level SSH fields that resolve with the steps[].with
// rules. Shell arguments come from the ssh.shell value.
func (w *referenceFieldWalker) walkSSH(path string, cfg *ir.SSHConfig, base ReferenceField) {
	if cfg == nil {
		return
	}
	add := func(fieldPath, value string) {
		w.add(base.withPathValue(fieldPath, value).withField(cmnvalue.ExecutorConfigField(fieldPath)))
	}
	add(path+".user", cfg.User)
	add(path+".host", cfg.Host)
	add(path+".port", cfg.Port)
	add(path+".key", cfg.Key)
	add(path+".password", cfg.Password)
	add(path+".passphrase", cfg.Passphrase)
	add(path+".known_host_file", cfg.KnownHostFile)
	add(path+".shell", cfg.Shell)
	for _, arg := range cfg.ShellArgs {
		add(path+".shell", arg)
	}
	if cfg.Bastion != nil {
		add(path+".bastion.host", cfg.Bastion.Host)
		add(path+".bastion.port", cfg.Bastion.Port)
		add(path+".bastion.user", cfg.Bastion.User)
		add(path+".bastion.key", cfg.Bastion.Key)
		add(path+".bastion.password", cfg.Bastion.Password)
		add(path+".bastion.passphrase", cfg.Bastion.Passphrase)
	}
}

func (w *referenceFieldWalker) walkStringLeaves(path string, raw any, base ReferenceField) {
	switch value := raw.(type) {
	case nil:
		return
	case string:
		w.add(base.withPathValue(path, value))
	case []string:
		for i, item := range value {
			w.add(base.withPathValue(fmt.Sprintf("%s[%d]", path, i), item))
		}
	case []any:
		for i, item := range value {
			w.walkStringLeaves(fmt.Sprintf("%s[%d]", path, i), item, base)
		}
	case map[string]any:
		for _, key := range sortedStringKeys(value) {
			w.walkStringLeaves(path+"."+key, value[key], base.withField(base.Field.Key(key)))
		}
	case map[string]string:
		for _, key := range sortedStringKeys(value) {
			w.add(base.withField(base.Field.Key(key)).withPathValue(path+"."+key, value[key]))
		}
	default:
		w.walkReflectStringLeaves(path, raw, base)
	}
}

func (w *referenceFieldWalker) walkReflectStringLeaves(path string, raw any, base ReferenceField) {
	rv := reflect.ValueOf(raw)
	if !rv.IsValid() {
		return
	}
	//nolint:exhaustive // Only collections can contain string leaves.
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		for i := range rv.Len() {
			w.walkStringLeaves(fmt.Sprintf("%s[%d]", path, i), rv.Index(i).Interface(), base)
		}
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return
		}
		keys := make([]string, 0, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			keys = append(keys, iter.Key().String())
		}
		slices.Sort(keys)
		for _, key := range keys {
			w.walkStringLeaves(path+"."+key, rv.MapIndex(reflect.ValueOf(key)).Interface(), base)
		}
	}
}

func sortedStringKeys[M ~map[string]V, V any](m M) []string {
	return slices.Sorted(maps.Keys(m))
}

func (f ReferenceField) withPathValue(path, value string) ReferenceField {
	f.Path = path
	f.Value = value
	if f.Field.Path() == "" {
		f.Field = cmnvalue.WorkflowField(path)
	}
	return f
}

func (f ReferenceField) withField(field cmnvalue.Field) ReferenceField {
	f.Field = field
	return f
}

func (f ReferenceField) withNoticePath(path string) ReferenceField {
	f.noticePath = path
	return f
}
