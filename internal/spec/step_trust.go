// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec/types"
)

// Spec 103, "Step secrets" and "Untrusted steps". The step keys secrets and
// untrusted. buildStepTrust checks the rules that need only the step;
// validateStepTrust checks the rules that need the whole DAG. setEffectiveTrust
// is the one place that gives the effective value of untrusted to each step.

// stepTrustKeys are the keys that a foreach body step and the block defaults
// cannot have.
var stepTrustKeys = []string{"secrets", "untrusted"}

// buildStepTrust sets the keys secrets and untrusted of the built step.
func buildStepTrust(s *step, result *ir.Step) ir.ErrorList {
	var errs ir.ErrorList
	if s.Secrets != nil {
		result.Secrets = slices.Clone(s.Secrets)
	}

	result.UntrustedKey = s.Untrusted
	implied := result.IsUntrusted()
	if s.Untrusted == nil {
		result.Untrusted = implied
		return errs
	}
	switch {
	case result.Container != nil:
		errs = append(errs, ir.NewValidationError("untrusted", *s.Untrusted,
			fmt.Errorf("untrusted is not valid on a step with container")))
	case result.ExecutorConfig.Type == "container":
		errs = append(errs, ir.NewValidationError("untrusted", *s.Untrusted,
			fmt.Errorf("untrusted is not valid on a step that runs in the container of the DAG")))
	case implied && !*s.Untrusted:
		errs = append(errs, ir.NewValidationError("untrusted", false,
			fmt.Errorf("an agent.run step with a CLI provider is always untrusted; remove untrusted: false")))
	case !implied && !runsLocalProcess(result):
		errs = append(errs, ir.NewValidationError("untrusted", *s.Untrusted,
			fmt.Errorf("untrusted is valid only on a step with run, command or script, or with the action harness.run")))
	}
	result.Untrusted = *s.Untrusted || implied
	return errs
}

// setEffectiveTrust gives each step its effective value of Untrusted (Spec 103,
// "Default of the key"). In a DAG that has an agent.run step, a step that runs a
// process is untrusted, unless it has untrusted: false. Secrets do not change
// the default. In another DAG, the key decides alone. The function clears
// UntrustedKey, so the built DAG holds only the effective value.
func setEffectiveTrust(dag *ir.DAG) {
	agentDAG := len(dag.AgentProviders()) > 0
	dag.WalkSteps(func(step *ir.Step) {
		if agentDAG && step.UntrustedKey == nil && runsLocalProcess(step) {
			step.Untrusted = true
		}
		step.UntrustedKey = nil
	})
}

// errSecretsUntrustedByDefault is the error for a step that lists secrets and
// has no key untrusted, in a DAG that has an agent.run step.
const errSecretsUntrustedByDefault = "step lists secrets but is untrusted by default in a DAG that has an agent.run step; " +
	"add untrusted: false to run it as the process user, or remove the secrets"

// stepsWithSecretsAndDefaultTrust returns the steps that list secrets, run a
// process and have no key untrusted, in a DAG that has an agent.run step. Such
// a step is untrusted by default and cannot have secrets (Spec 103, "Errors").
func stepsWithSecretsAndDefaultTrust(dag *ir.DAG) map[*ir.Step]struct{} {
	if len(dag.AgentProviders()) == 0 {
		return nil
	}
	found := make(map[*ir.Step]struct{})
	for _, ts := range trustSteps(dag) {
		if ts.step.Secrets != nil && ts.step.UntrustedKey == nil && runsLocalProcess(ts.step) {
			found[ts.step] = struct{}{}
		}
	}
	return found
}

// runsLocalProcess reports whether the step runs a process of the host: the
// command executor with a command or a script, or harness.run.
func runsLocalProcess(step *ir.Step) bool {
	if step.HumanTask != nil || step.SubDAG != nil || step.Parallel != nil ||
		step.Foreach != nil || step.Router != nil || step.Container != nil {
		return false
	}
	switch step.ExecutorConfig.Type {
	case "", "command", "shell":
		return len(step.Commands) > 0 || step.Script != ""
	case "harness":
		return step.Agent == nil
	default:
		return false
	}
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

// validateStepTrust checks the rules of Spec 103 that need the whole DAG and
// sets dag.SecretStepScope. writtenEnv is the DAG's own env as the YAML writes
// it.
func validateStepTrust(dag *ir.DAG, writtenEnv types.EnvValue) ir.ErrorList {
	var errs ir.ErrorList
	// This check needs the key before setEffectiveTrust clears it.
	secretsDefault := stepsWithSecretsAndDefaultTrust(dag)
	for _, ts := range trustSteps(dag) {
		if _, ok := secretsDefault[ts.step]; ok {
			errs = append(errs, ir.NewValidationError(ts.path+".secrets", ts.step.Secrets,
				errors.New(errSecretsUntrustedByDefault)))
		}
	}
	setEffectiveTrust(dag)
	declared := make(map[string]struct{}, len(dag.Secrets))
	for _, secret := range dag.Secrets {
		declared[secret.Name] = struct{}{}
	}

	steps := trustSteps(dag)
	for _, ts := range steps {
		step := ts.step
		// A step that the DAG container runs already failed buildStepTrust.
		if step.IsUntrusted() && dag.Container != nil && step.ExecutorConfig.Type != "container" {
			errs = append(errs, ir.NewValidationError(ts.path+".untrusted", step.Name,
				fmt.Errorf("untrusted step %q cannot run in the container of the DAG", step.Name)))
		}
		if step.Foreach != nil && step.Secrets != nil {
			errs = append(errs, ir.NewValidationError(ts.path+".secrets", step.Secrets,
				fmt.Errorf("step %q: a foreach step runs no process and the steps of foreach.steps get no secret, so the key \"secrets\" is not valid on it", step.Name)))
		}
		// The agent loop does not apply step scope, so an agent DAG keeps the
		// scope of Spec 069 until it does.
		if dag.IsAgent() && step.Secrets != nil {
			errs = append(errs, ir.NewValidationError(ts.path+".secrets", step.Secrets,
				fmt.Errorf("step %q: step secrets are not supported in an agent DAG yet", step.Name)))
		}
		errs = append(errs, validateSecretList(ts, declared, secretsDefault)...)
		// A body step can get a list from a custom action template, which the
		// raw key check of the body does not see.
		if step.Foreach == nil {
			continue
		}
		for i, body := range step.Foreach.Steps {
			if body.Secrets != nil {
				errs = append(errs, ir.NewValidationError(fmt.Sprintf("%s.foreach.steps[%d].secrets", ts.path, i), body.Secrets,
					errors.New(`the key "secrets" is not valid in a step of foreach.steps`)))
			}
		}
	}

	errs = append(errs, validateUntrustedOutputReferences(dag, steps)...)

	// An empty list also makes the step scope; JSON keeps only this flag of it.
	dag.SecretStepScope = dag.HasSecretStepScope()
	for _, ts := range steps {
		if ts.step.Secrets != nil {
			dag.SecretStepScope = true
		}
	}
	if !dag.SecretStepScope || len(declared) == 0 {
		return errs
	}
	fields := withWrittenEnv(ReferenceFields(dag), dag, writtenEnv)
	fields = append(fields, paramFields(dag)...)
	errs = append(errs, validateSecretReferences(dag, fields, steps)...)
	return errs
}

// validateSecretList checks the list secrets of one step: an untrusted step
// cannot have it, and each name occurs once and is declared by the DAG. A step
// in secretsDefault already has its error.
func validateSecretList(ts trustStep, declared map[string]struct{}, secretsDefault map[*ir.Step]struct{}) ir.ErrorList {
	step := ts.step
	if step.Secrets == nil {
		return nil
	}
	if _, ok := secretsDefault[step]; ok {
		return nil
	}
	if step.IsUntrusted() {
		return ir.ErrorList{ir.NewValidationError(ts.path+".secrets", step.Secrets,
			fmt.Errorf("untrusted step %q cannot have the key secrets", step.Name))}
	}
	var errs ir.ErrorList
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
	return errs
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
	if strings.HasPrefix(path, "preconditions[") {
		return "a DAG precondition runs in no step"
	}
	return "the field reaches every step"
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

// commandFieldSuffixes are the fields of a step that Dagu gives to a shell or
// runs as a command: run, command, script, and the shell with its arguments.
var commandFieldSuffixes = []string{".run", ".command", ".cmd_with_args", ".cmd_args_sys", ".shell_cmd_args", ".args[", ".shell", ".shell_args["}

// isCommandField reports whether the field of path, below the step of
// stepPath, is a command field.
func isCommandField(stepPath, path string) bool {
	rest, ok := strings.CutPrefix(path, stepPath)
	if !ok {
		return false
	}
	for _, suffix := range commandFieldSuffixes {
		if rest == suffix || strings.HasPrefix(rest, suffix+"[") || strings.HasPrefix(rest, suffix+".") ||
			(strings.HasSuffix(suffix, "[") && strings.HasPrefix(rest, suffix)) {
			return true
		}
	}
	return false
}

// untrustedSources returns the IDs and the names of the steps whose outputs are
// data of an agent: each untrusted step, and each foreach step with an
// untrusted step in its body.
func untrustedSources(steps []trustStep) map[string]string {
	sources := make(map[string]string)
	add := func(step *ir.Step) {
		if step.ID != "" {
			sources[step.ID] = step.Name
		}
		if step.Name != "" {
			sources[step.Name] = step.Name
		}
	}
	for _, ts := range steps {
		step := ts.step
		if step.IsUntrusted() {
			add(step)
			continue
		}
		if step.Foreach != nil {
			for _, body := range step.Foreach.Steps {
				if body.IsUntrusted() {
					add(step)
					break
				}
			}
		}
	}
	return sources
}

// validateUntrustedOutputReferences rejects a reference to an output of an
// untrusted step in the run, command, script or shell of a trusted step (Spec 103,
// "Trusted steps after an untrusted step"). Dagu puts the value of the
// reference in the text of the command, so the value of an agent would be
// shell code of a trusted step. The env of the step, its preconditions, its
// repeat_policy and the with of an action can have the reference.
func validateUntrustedOutputReferences(dag *ir.DAG, steps []trustStep) ir.ErrorList {
	sources := untrustedSources(steps)
	if len(sources) == 0 {
		return nil
	}
	byPath := stepsByPath(steps)
	var errs ir.ErrorList
	reported := make(map[string]struct{})
	for _, field := range ReferenceFields(dag) {
		if field.OwnerStepPath == "" || !isCommandField(field.OwnerStepPath, field.Path) {
			continue
		}
		if owner, ok := byPath[field.OwnerStepPath]; ok && owner.IsUntrusted() {
			continue
		}
		for _, ref := range cmnvalue.StepValueReferences(field.Value) {
			source, untrusted := sources[ref.Step]
			if !untrusted || source == field.OwnerStepName {
				continue
			}
			key := field.OwnerStepPath + "\x00" + ref.Text
			if _, done := reported[key]; done {
				continue
			}
			reported[key] = struct{}{}
			errs = append(errs, ir.NewValidationError(field.noticeFieldPath(), field.Value,
				fmt.Errorf("step %q: the field %s refers to %s, an output of the untrusted step %q; Dagu would put the value of the agent in the command: pass it through env and use \"$VAR\" in the command",
					field.OwnerStepName, field.noticeFieldPath(), ref.Text, source)))
		}
	}
	return errs
}

// validateSecretReferences rejects a reference ${NAME} to a secret, by its name
// or by the process variable that an env secret reads, in a field of a step
// that does not get the secret. A foreach step and a step in its body get no
// secret. A DAG-level field that reaches every step or a DAG precondition gets
// no secret either.
func validateSecretReferences(dag *ir.DAG, fields []ReferenceField, steps []trustStep) ir.ErrorList {
	var errs ir.ErrorList
	byPath := stepsByPath(steps)
	shared := sharedSecretNames(dag)
	reported := make(map[string]struct{})
	for _, field := range fields {
		if field.OwnerStepPath == "" {
			if dagOnlyField(field.Path) {
				continue
			}
			reason := sharedFieldReason(field.Path)
			for _, name := range cmnvalue.EnvReferenceNames(field.Value) {
				secret, ok := shared[name]
				if !ok {
					continue
				}
				errs = append(errs, ir.NewValidationError(field.noticeFieldPath(), nil,
					fmt.Errorf("%s, so in a DAG with step scope it cannot refer to %s; refer to the secret in a step that lists it",
						reason, secretReference(name, secret))))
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
			err := fmt.Errorf("step %q refers to %s, which it does not get; %s",
				field.OwnerStepName, what, listSecretHint(field.OwnerStepPath, secret))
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
		for _, attempt := range harnessAttempts(step.ExecutorConfig.Config) {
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
