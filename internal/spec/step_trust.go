// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/spec/types"
)

// Spec 103, "Step secrets". The step key secrets. buildStepTrust reads it;
// validateStepTrust checks the rules that need the whole DAG.

// stepTrustKeys are the keys that a foreach body step and the block defaults
// cannot have.
var stepTrustKeys = []string{"secrets"}

// buildStepTrust sets the key secrets of the built step.
func buildStepTrust(s *step, result *ir.Step) ir.ErrorList {
	if s.Secrets != nil {
		result.Secrets = slices.Clone(s.Secrets)
	}
	return nil
}

// rejectStepTrustKeys returns an error when raw, the block at field, has a key
// of stepTrustKeys in any letter case, as the step decoder matches keys. where
// names the place for the error, and hint ends it when it is not empty.
func rejectStepTrustKeys(field string, raw map[string]any, where, hint string) error {
	for _, key := range stepTrustKeys {
		for rawKey, value := range raw {
			if !strings.EqualFold(rawKey, key) {
				continue
			}
			message := fmt.Sprintf("the key %q is not valid in %s", rawKey, where)
			if hint != "" {
				message += "; " + hint
			}
			return ir.NewValidationError(field+"."+rawKey, value, errors.New(message))
		}
	}
	return nil
}

// trustStep is a step of the DAG with the path of its spec field.
type trustStep struct {
	path string
	step *ir.Step
}

// trustSteps returns the steps and the handlers of the DAG.
func trustSteps(dag *ir.DAG) []trustStep {
	steps := make([]trustStep, 0, len(dag.Steps)+6)
	for i := range dag.Steps {
		steps = append(steps, trustStep{path: fmt.Sprintf("steps[%d]", i), step: &dag.Steps[i]})
	}
	for _, handler := range []struct {
		name string
		step *ir.Step
	}{
		{"init", dag.HandlerOn.Init},
		{"success", dag.HandlerOn.Success},
		{"failure", dag.HandlerOn.Failure},
		{"abort", dag.HandlerOn.Abort},
		{"exit", dag.HandlerOn.Exit},
		{"wait", dag.HandlerOn.Wait},
	} {
		if handler.step != nil {
			steps = append(steps, trustStep{path: "handler_on." + handler.name, step: handler.step})
		}
	}
	return steps
}

// eachTrustStep calls visit for each step and handler of the DAG, and for each
// step in the body of a foreach step at any depth, with the path of its spec
// field.
func eachTrustStep(dag *ir.DAG, visit func(path string, step *ir.Step)) {
	var walk func(path string, step *ir.Step)
	walk = func(path string, step *ir.Step) {
		visit(path, step)
		if step.Foreach == nil {
			return
		}
		for i := range step.Foreach.Steps {
			walk(fmt.Sprintf("%s.foreach.steps[%d]", path, i), &step.Foreach.Steps[i])
		}
	}
	for _, ts := range trustSteps(dag) {
		walk(ts.path, ts.step)
	}
}

// stepsByPath maps the spec path of each step, and of each step in the body of a
// foreach step, to the step. The paths are the owner paths of ReferenceFields.
func stepsByPath(steps []trustStep) map[string]*ir.Step {
	byPath := make(map[string]*ir.Step, len(steps))
	for _, ts := range steps {
		byPath[ts.path] = ts.step
		if ts.step.Foreach == nil {
			continue
		}
		for i := range ts.step.Foreach.Steps {
			byPath[fmt.Sprintf("%s.foreach.steps[%d]", ts.path, i)] = &ts.step.Foreach.Steps[i]
		}
	}
	return byPath
}

// foreachBodyTrustErrors rejects the key secrets on each step of the body of
// a foreach step, at any depth. A body step can get them from
// a custom action template, which the raw key check of the body does not see.
// It also rejects agent.run in the body: Spec 091 does not define an agent
// node there.
func foreachBodyTrustErrors(path string, step *ir.Step) ir.ErrorList {
	if step.Foreach == nil {
		return nil
	}
	var errs ir.ErrorList
	for i := range step.Foreach.Steps {
		body := &step.Foreach.Steps[i]
		bodyPath := fmt.Sprintf("%s.foreach.steps[%d]", path, i)
		if body.Secrets != nil {
			errs = append(errs, ir.NewValidationError(bodyPath+".secrets", body.Secrets,
				errors.New(`the key "secrets" is not valid in a step of foreach.steps`)))
		}
		if body.AgentRun != nil {
			errs = append(errs, ir.NewValidationError(bodyPath+".action", nil,
				errors.New("agent.run is not supported in a step of foreach.steps")))
		}
		errs = append(errs, foreachBodyTrustErrors(bodyPath, body)...)
	}
	return errs
}

// validateStepTrust checks the rules of Spec 103 that need the whole DAG and
// sets dag.SecretStepScope. writtenEnv is the DAG's own env as the YAML writes
// it.
func validateStepTrust(dag *ir.DAG, writtenEnv types.EnvValue) ir.ErrorList {
	var errs ir.ErrorList
	declared := make(map[string]struct{}, len(dag.Secrets))
	for _, secret := range dag.Secrets {
		declared[secret.Name] = struct{}{}
	}

	steps := trustSteps(dag)
	for _, ts := range steps {
		step := ts.step
		// An agent.run step runs its CLI as a process of this host.
		if step.AgentRun != nil && dag.Container != nil {
			errs = append(errs, ir.NewValidationError(ts.path+".action", nil,
				fmt.Errorf("agent.run step %q cannot run in the container of the DAG", step.Name)))
		}
		if step.AgentRun != nil && dag.IsAgent() {
			errs = append(errs, ir.NewValidationError(ts.path+".action", nil,
				errors.New("agent.run is not supported in a DAG of type: agent")))
		}
		if step.AgentRun != nil && step.Secrets != nil {
			errs = append(errs, ir.NewValidationError(ts.path+".secrets", step.Secrets,
				fmt.Errorf("agent.run step %q gets no secret, so it cannot have the key secrets", step.Name)))
			continue
		}
		if step.Foreach != nil && step.Secrets != nil {
			errs = append(errs, ir.NewValidationError(ts.path+".secrets", step.Secrets,
				fmt.Errorf("step %q: a foreach step runs no process and the steps of foreach.steps get no secret, so the key \"secrets\" is not valid on it", step.Name)))
		}
		seen := make(map[string]struct{}, len(step.Secrets))
		for _, name := range step.Secrets {
			if _, dup := seen[name]; dup {
				errs = append(errs, ir.NewValidationError(ts.path+".secrets", name,
					fmt.Errorf("step %q: the secret %q occurs two times in the list secrets", step.Name, name)))
				continue
			}
			seen[name] = struct{}{}
			if _, ok := declared[name]; !ok {
				errs = append(errs, ir.NewValidationError(ts.path+".secrets", name,
					fmt.Errorf("step %q: the list secrets names %q, which the secrets block of the DAG does not declare", step.Name, name)))
			}
		}
		errs = append(errs, foreachBodyTrustErrors(ts.path, step)...)
	}

	errs = append(errs, validateAgentOutputReferences(dag, steps)...)

	// An empty list also makes the step scope; JSON keeps only this flag of it.
	dag.SecretStepScope = dag.HasSecretStepScope()
	for _, ts := range steps {
		if ts.step.Secrets != nil {
			dag.SecretStepScope = true
		}
	}
	if !dag.DAGEnvReadsNoSecret() || len(declared) == 0 {
		return errs
	}
	fields := withWrittenEnv(ReferenceFields(dag), dag, writtenEnv)
	fields = append(fields, paramFields(dag)...)
	fields = append(fields, taskFields(dag)...)
	errs = append(errs, validateSecretReferences(dag, fields, steps)...)
	if dag.SecretStepScope {
		dag.RunStartSecrets = runStartSecrets(dag, fields)
	}
	return errs
}

// taskFields returns the description of each task of an agent DAG as a field
// of the agent step: the agent resolves it.
func taskFields(dag *ir.DAG) []ReferenceField {
	path := agentStepPath(dag)
	var fields []ReferenceField
	for i, task := range dag.Tasks {
		fields = append(fields, ReferenceField{
			Path: fmt.Sprintf("tasks[%d].description", i), Value: task.Description,
			OwnerStepName: ir.AgentStepName, OwnerStepPath: path, topLevelStepIndex: -1,
		})
	}
	return fields
}

// agentStepPath returns the path of the step that the agent of an agent DAG
// runs as, or "" when the DAG has none.
func agentStepPath(dag *ir.DAG) string {
	if !dag.IsAgent() {
		return ""
	}
	i := slices.IndexFunc(dag.Steps, func(step ir.Step) bool { return step.Name == ir.AgentStepName })
	if i < 0 {
		return ""
	}
	return fmt.Sprintf("steps[%d]", i)
}

// agentFieldError rejects a reference to a secret in a field of the agent of
// an agent DAG with step scope: the llm block or a task description, named as
// the author writes it. The agent gets no secret; only the code that calls
// the model reads the model key (Spec 032, Spec 103).
func agentFieldError(field ReferenceField, agentPath, name, secret string) error {
	path := strings.TrimPrefix(field.noticeFieldPath(), agentPath+".")
	reason, hint := "the agent gets no secret; only the model call reads the key that api_key_name names", ""
	if path == "llm.system" || strings.HasPrefix(path, "tasks[") {
		reason, hint = "the model reads this text", "; refer to the secret in an action that lists it"
	}
	return ir.NewValidationError(path, nil,
		fmt.Errorf("%s, so in an agent DAG with step scope it cannot refer to %s%s",
			reason, secretReference(name, secret), hint))
}

// runStartSecrets returns, sorted, the secrets that a DAG-level field that only
// Dagu reads refers to: the SSH login, smtp, mail_accounts, the mail
// configurations, registry_auths, s3 and otel. These fields resolve with every
// secret of the DAG (Spec 103, "Step scope"), so a worker resolves such a
// secret when the run starts, not when a step starts. So does the model key of
// an agent DAG, which the model call of the agent reads (Spec 032).
func runStartSecrets(dag *ir.DAG, fields []ReferenceField) []string {
	shared := sharedSecretNames(dag)
	found := make(map[string]struct{})
	add := func(text string) {
		for _, name := range cmnvalue.EnvReferenceNames(text) {
			if secret, ok := shared[name]; ok {
				found[secret] = struct{}{}
			}
		}
	}
	for _, field := range fields {
		if field.OwnerStepPath == "" && dagOnlyField(field.Path) {
			add(field.Value)
		}
	}
	for _, value := range []any{dag.SMTP, dag.MailAccounts, dag.ErrorMail, dag.InfoMail, dag.WaitMail, dag.RegistryAuths, dag.S3, dag.OTel} {
		eachString(reflect.ValueOf(value), add)
	}
	for _, name := range modelKeyNames(dag) {
		if !strings.HasPrefix(name, "$") {
			name = "${" + name + "}"
		}
		add(name)
	}
	return slices.Sorted(maps.Keys(found))
}

// modelKeyNames returns the variables that hold the model keys of an agent
// DAG: the api_key_name of each model, or else the default variable of its
// provider. A provider that resolves at run time may be any provider.
func modelKeyNames(dag *ir.DAG) []string {
	if !dag.IsAgent() || dag.LLM == nil {
		return nil
	}
	var names []string
	for _, model := range dag.LLM.GetModels() {
		if name := cmp.Or(model.APIKeyName, dag.LLM.APIKeyName); name != "" {
			names = append(names, name)
			continue
		}
		providers := llm.ProviderTypes()
		if provider, err := llm.ParseProviderType(model.Provider); err == nil {
			providers = []llm.ProviderType{provider}
		}
		for _, provider := range providers {
			if name := llm.DefaultAPIKeyEnvVar(provider); name != "" {
				names = append(names, name)
			}
		}
	}
	return names
}

// eachString calls visit with each string that v holds, in an exported field,
// an element or a map value.
func eachString(v reflect.Value, visit func(string)) {
	//nolint:exhaustive // Only these kinds can hold a string.
	switch v.Kind() {
	case reflect.String:
		visit(v.String())
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			eachString(v.Elem(), visit)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				eachString(v.Field(i), visit)
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			eachString(v.Index(i), visit)
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			eachString(iter.Value(), visit)
		}
	}
}

// validateAgentOutputReferences rejects a reference to an output of an
// agent.run step in a field whose text runs as a command (Spec 104), and a
// reference by name to a variable that holds such an output: the output:
// variable of the step, or an env entry set from the output. Dagu writes the
// value into that text, so the value would run as code with the rights of the
// worker. Only a plain $NAME that Dagu leaves to the shell stays valid. The
// prompt and the system text of an agent.run step take no such reference in
// any form, since the model reads them, and neither do the fixed inputs of the
// DAG tools in its with.dags.
func validateAgentOutputReferences(dag *ir.DAG, steps []trustStep) ir.ErrorList {
	scopes := agentOutputScopes(steps)
	if !slices.ContainsFunc(slices.Collect(maps.Values(scopes)), outputScope.hasSources) {
		return nil
	}
	byPath := agentEnvVariables(steps, scopes)
	var errs ir.ErrorList
	reported := make(map[string]struct{})
	report := func(field ReferenceField, what, source, hint string) {
		key := field.OwnerStepPath + "\x00" + what
		if _, done := reported[key]; done {
			return
		}
		reported[key] = struct{}{}
		advice := hint + " in a run that sh or bash runs on this host"
		if field.agentText {
			advice = "the prompt and the system text of agent.run take no data of an agent.run step"
			if field.fixedToolInput {
				advice = "a fixed input of a DAG tool of agent.run takes no data of an agent.run step"
			}
		}
		errs = append(errs, ir.NewValidationError(field.noticeFieldPath(), nil,
			fmt.Errorf("step %q refers to %s, data of the agent.run step %q: %s",
				field.OwnerStepName, what, source, advice)))
	}
	for _, field := range ReferenceFields(dag) {
		if field.OwnerStepPath == "" || !field.runsAsCommand() && !field.agentText {
			continue
		}
		scope := scopes[field.OwnerStepPath]
		for _, ref := range field.Field.StepTextReferences(field.Value) {
			if source, ok := scope.sources[ref.StepName]; ok {
				report(field, ref.Expression, source, `make it the whole value of an env entry, and read it as "$NAME"`)
			}
		}
		owner := byPath[field.OwnerStepPath]
		leftToShell := field.Field.ReachesShell() && owner.step != nil && shellReadsNames(dag, owner.step)
		for _, name := range cmnvalue.InsertedEnvNames(field.Value, leftToShell) {
			source, ok := scope.variables[name]
			if !ok {
				source, ok = owner.env[name]
			}
			if ok {
				report(field, fmt.Sprintf("the variable %q", name), source, fmt.Sprintf(`read it as "$%s"`, name))
			}
		}
	}
	return errs
}

// outputScope holds the agent.run steps whose data a step can refer to.
// sources maps the name and the ID of each to its name, and variables maps
// the output: variable of each to its name.
type outputScope struct {
	sources   map[string]string
	variables map[string]string
}

func (s outputScope) hasSources() bool { return len(s.sources) > 0 }

// with returns a copy of s that also holds each agent.run step of steps.
func (s outputScope) with(steps []*ir.Step) outputScope {
	scope := outputScope{sources: maps.Clone(s.sources), variables: maps.Clone(s.variables)}
	for _, step := range steps {
		if step.AgentRun == nil {
			continue
		}
		scope.sources[step.Name] = step.Name
		if step.ID != "" {
			scope.sources[step.ID] = step.Name
		}
		if step.Output != "" {
			scope.variables[step.Output] = step.Name
		}
	}
	return scope
}

// agentOutputScopes maps the path of each step, foreach body steps at any
// depth included, to its outputScope: the steps and handlers of the DAG, and
// for a body step also the steps of each body that holds it (Spec 018, "Body
// Step Scope").
func agentOutputScopes(steps []trustStep) map[string]outputScope {
	top := make([]*ir.Step, 0, len(steps))
	for _, ts := range steps {
		top = append(top, ts.step)
	}
	scopes := make(map[string]outputScope)
	var walk func(path string, step *ir.Step, scope outputScope)
	walk = func(path string, step *ir.Step, scope outputScope) {
		scopes[path] = scope
		if step.Foreach == nil {
			return
		}
		body := make([]*ir.Step, 0, len(step.Foreach.Steps))
		for i := range step.Foreach.Steps {
			body = append(body, &step.Foreach.Steps[i])
		}
		bodyScope := scope.with(body)
		for i, bodyStep := range body {
			walk(fmt.Sprintf("%s.foreach.steps[%d]", path, i), bodyStep, bodyScope)
		}
	}
	empty := outputScope{sources: map[string]string{}, variables: map[string]string{}}
	topScope := empty.with(top)
	for _, ts := range steps {
		walk(ts.path, ts.step, topScope)
	}
	return scopes
}

// shellReadsNames reports whether Dagu leaves a plain $NAME in the run or the
// script of step to the shell: the step runs a command on its host, and its
// shell, or else the shell of the DAG, is sh, bash or another POSIX shell.
func shellReadsNames(dag *ir.DAG, step *ir.Step) bool {
	switch step.ExecutorConfig.Type {
	case "", "command", "shell":
	default:
		return false
	}
	shell := step.Shell
	if shell == "" {
		shell = dag.Shell
	}
	return cmdutil.IsUnixLikeShell(shell) || cmdutil.IsNixShell(shell)
}

// agentEnvStep is a step with the names of its env entries that hold data of
// an agent.run step, each with that step.
type agentEnvStep struct {
	step *ir.Step
	env  map[string]string
}

// agentEnvVariables maps the path of each step, foreach body steps at any
// depth included, to the step and its env entries that hold data of an
// agent.run step in the outputScope of the step in scopes. A body step also
// gets the env of its foreach step.
func agentEnvVariables(steps []trustStep, scopes map[string]outputScope) map[string]agentEnvStep {
	byPath := make(map[string]agentEnvStep)
	var walk func(path string, step *ir.Step, inherited map[string]string)
	walk = func(path string, step *ir.Step, inherited map[string]string) {
		env := maps.Clone(inherited)
		if env == nil {
			env = make(map[string]string)
		}
		scope := scopes[path]
		for i, entry := range step.Env {
			name, value, _ := strings.Cut(entry, "=")
			for _, ref := range cmnvalue.StepEnvField(fmt.Sprintf("%s.env[%d]", path, i)).StepTextReferences(value) {
				if source, ok := scope.sources[ref.StepName]; ok {
					env[name] = source
				}
			}
			for _, ref := range cmnvalue.InsertedEnvNames(value, false) {
				if source, ok := scope.variables[ref]; ok {
					env[name] = source
				} else if source, ok := env[ref]; ok {
					env[name] = source
				}
			}
		}
		byPath[path] = agentEnvStep{step: step, env: env}
		if step.Foreach == nil {
			return
		}
		for i := range step.Foreach.Steps {
			walk(fmt.Sprintf("%s.foreach.steps[%d]", path, i), &step.Foreach.Steps[i], env)
		}
	}
	for _, ts := range steps {
		walk(ts.path, ts.step, nil)
	}
	return byPath
}

// withWrittenEnv returns fields with the DAG's own env entries as written.
// Loading resolves them from the process environment, which holds the value of
// an env secret, so a loaded value may no longer name the secret it read.
func withWrittenEnv(fields []ReferenceField, dag *ir.DAG, writtenEnv types.EnvValue) []ReferenceField {
	entries := writtenEnv.Entries()
	span := dag.RootEnvSpan
	if !dag.EnvEvaluated || span.End-span.Start != len(entries) {
		return fields
	}
	for i, entry := range entries {
		value := entry.Value
		path := fmt.Sprintf("env[%d]", span.Start+i)
		at := slices.IndexFunc(fields, func(f ReferenceField) bool { return f.OwnerStepPath == "" && f.Path == path })
		if at >= 0 {
			fields[at].Value = value
		} else if value != "" {
			fields = append(fields, ReferenceField{Path: path, Value: value, Field: cmnvalue.DAGEnvField(path), topLevelStepIndex: -1})
		}
	}
	return fields
}

// paramFields returns the default and the eval of each DAG param as DAG-level
// fields: a param joins the env of every step.
func paramFields(dag *ir.DAG) []ReferenceField {
	var fields []ReferenceField
	for i, def := range dag.ParamDefs {
		value, _ := def.Default.(string)
		fields = append(fields,
			ReferenceField{Path: fmt.Sprintf("params[%d]", i), Value: value, topLevelStepIndex: -1},
			ReferenceField{Path: fmt.Sprintf("params[%d].eval", i), Value: def.Eval, topLevelStepIndex: -1})
	}
	return fields
}

// sharedSecretNames maps each name that refers to a secret to the secret: the
// name of each secret, and the process variable that an env secret reads.
func sharedSecretNames(dag *ir.DAG) map[string]string {
	names := make(map[string]string)
	for _, secret := range dag.Secrets {
		names[secret.Name] = secret.Name
		if secret.Provider == "env" && secret.Key != "" {
			names[secret.Key] = secret.Name
		}
	}
	return names
}

// secretReference names what the reference name reaches: the secret itself,
// or the process variable that the env secret reads.
func secretReference(name, secret string) string {
	if name == secret {
		return fmt.Sprintf("the secret %q", secret)
	}
	return fmt.Sprintf("the variable %q, the source of the secret %q", name, secret)
}

// listSecretHint tells how the step at path can get the secret. A step of
// foreach.steps cannot list one.
func listSecretHint(path, secret string) string {
	if strings.Contains(path, ".foreach.steps[") {
		return "a step of foreach.steps gets no secret"
	}
	return fmt.Sprintf("add %s to the secrets of the step", secret)
}

// dagOnlyField reports whether path, a DAG-level field, is one that only Dagu
// reads and never hands to a process: the SSH login. Every other DAG-level
// field reaches a process (Spec 103, "Step scope").
func dagOnlyField(path string) bool {
	return strings.HasPrefix(path, "ssh.") && path != "ssh.shell"
}

// sharedFieldReason states why the DAG-level field at path gets no secret in a
// DAG with step scope.
func sharedFieldReason(path string) string {
	if isDAGPrecondition(path) {
		return "a DAG precondition runs in no step"
	}
	return "the field reaches every step"
}

// isDAGPrecondition reports whether path, a DAG-level field, is in a DAG
// precondition.
func isDAGPrecondition(path string) bool {
	return strings.HasPrefix(path, "preconditions[")
}

// handedToBody reports whether path, a field of the foreach step at
// ownerPath, is a value that the step hands to each body step: its env, its
// items and its key. A body step gets no secret, so neither do these fields.
func handedToBody(path, ownerPath string) bool {
	for _, prefix := range []string{".env[", ".foreach.items", ".foreach.key"} {
		if strings.HasPrefix(path, ownerPath+prefix) {
			return true
		}
	}
	return false
}

// validateSecretReferences rejects a reference ${NAME} to a secret, by its name
// or by the process variable that an env secret reads, in a field of a step
// that does not get the secret. In a DAG with step scope, a foreach step and
// a step in its body get no secret, and a DAG-level field that reaches every
// step or a DAG precondition gets none either. An agent.run step gets no
// secret, so in a DAG with one a DAG-level field that reaches every step
// gets none.
func validateSecretReferences(dag *ir.DAG, fields []ReferenceField, steps []trustStep) ir.ErrorList {
	var errs ir.ErrorList
	byPath := stepsByPath(steps)
	shared := sharedSecretNames(dag)
	agentPath := agentStepPath(dag)
	reported := make(map[string]struct{})
	for _, field := range fields {
		// validateToolInputSecrets refuses each secret in a fixed tool input,
		// whatever the step lists.
		if field.fixedToolInput {
			continue
		}
		if agentPath != "" && field.OwnerStepPath == agentPath {
			for _, name := range cmnvalue.EnvReferenceNames(field.Value) {
				if secret, ok := shared[name]; ok {
					errs = append(errs, agentFieldError(field, agentPath, name, secret))
				}
			}
			continue
		}
		if field.OwnerStepPath == "" {
			if dagOnlyField(field.Path) {
				continue
			}
			reason, where, hint := sharedFieldReason(field.Path), "in a DAG with step scope", "in a step that lists it"
			if !dag.SecretStepScope {
				// Only the agent.run steps get no secret: a DAG precondition,
				// which runs in no step, reads them all.
				if isDAGPrecondition(field.Path) {
					continue
				}
				where, hint = "in a DAG with an agent.run step", "in the step that uses it"
			}
			for _, name := range cmnvalue.EnvReferenceNames(field.Value) {
				secret, ok := shared[name]
				if !ok {
					continue
				}
				errs = append(errs, ir.NewValidationError(field.noticeFieldPath(), nil,
					fmt.Errorf("%s, so %s it cannot refer to %s; refer to the secret %s",
						reason, where, secretReference(name, secret), hint)))
			}
			continue
		}
		scope := ir.StepSecretScope{Scoped: true}
		owner, ok := byPath[field.OwnerStepPath]
		if ok {
			scope = dag.SecretScopeOf(*owner)
		}
		isForeach := ok && owner.Foreach != nil
		for _, name := range cmnvalue.EnvReferenceNames(field.Value) {
			secret, isSecret := shared[name]
			if !isSecret || scope.Allows(secret) {
				continue
			}
			key := field.OwnerStepPath + "\x00" + name
			if _, done := reported[key]; done {
				continue
			}
			reported[key] = struct{}{}
			what := secretReference(name, secret)
			hint := listSecretHint(field.OwnerStepPath, secret)
			if ok && owner.AgentRun != nil {
				hint = "an agent.run step gets no secret"
			}
			err := fmt.Errorf("step %q refers to %s, which it does not get; %s",
				field.OwnerStepName, what, hint)
			switch {
			case isForeach && handedToBody(field.Path, field.OwnerStepPath):
				err = fmt.Errorf("step %q passes %s to the steps of foreach.steps, which get no secret",
					field.OwnerStepName, what)
			case isForeach:
				err = fmt.Errorf("step %q refers to %s, but a foreach step gets no secret", field.OwnerStepName, what)
			}
			errs = append(errs, ir.NewValidationError(field.noticeFieldPath(), nil, err))
		}
	}
	errs = append(errs, validateHarnessSecretReferences(dag, byPath, shared)...)
	return errs
}

// validateHarnessSecretReferences rejects a reference to a secret in the
// connection settings of a remote harness definition, when a harness step that
// uses the definition does not get the secret: the step resolves them with its
// own secrets.
func validateHarnessSecretReferences(dag *ir.DAG, byPath map[string]*ir.Step, shared map[string]string) ir.ErrorList {
	var errs ir.ErrorList
	for _, path := range slices.Sorted(maps.Keys(byPath)) {
		step := byPath[path]
		if step.ExecutorConfig.Type != "harness" {
			continue
		}
		scope := dag.SecretScopeOf(*step)
		for _, attempt := range ir.HarnessAttempts(step.ExecutorConfig.Config) {
			provider := harnessProviderName(attempt)
			def := dag.Harnesses[provider]
			if def == nil || !def.IsRemote() {
				continue
			}
			fields := map[string]string{"url": def.URL, "ca_file": def.CAFile, "cwd": def.Cwd}
			for key, value := range def.Headers {
				fields["headers."+key] = value
			}
			for _, key := range slices.Sorted(maps.Keys(fields)) {
				for _, name := range cmnvalue.EnvReferenceNames(fields[key]) {
					secret, isSecret := shared[name]
					if !isSecret || scope.Allows(secret) {
						continue
					}
					errs = append(errs, ir.NewValidationError(fmt.Sprintf("harnesses.%s.%s", provider, key), nil,
						fmt.Errorf("step %q uses the harness %q, which refers to %s; %s",
							step.Name, provider, secretReference(name, secret), listSecretHint(path, secret))))
				}
			}
		}
	}
	return errs
}
