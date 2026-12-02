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

// Spec 103, "Step secrets". The step key secrets. buildStepTrust sets the key
// on the built step; validateStepTrust checks the rules that need the whole
// DAG.

// stepTrustKeys are the keys that a foreach body step and the block defaults
// cannot have.
var stepTrustKeys = []string{"secrets"}

// buildStepTrust sets the key secrets of the built step.
func buildStepTrust(s *step, result *ir.Step) {
	if s.Secrets != nil {
		result.Secrets = slices.Clone(s.Secrets)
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
	declared := make(map[string]struct{}, len(dag.Secrets))
	for _, secret := range dag.Secrets {
		declared[secret.Name] = struct{}{}
	}

	steps := trustSteps(dag)
	for _, ts := range steps {
		step := ts.step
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
	errs = append(errs, validateSecretReferences(dag, fields, steps, declared)...)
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
		if value, ok := def.Default.(string); ok && value != "" {
			fields = append(fields, ReferenceField{Path: fmt.Sprintf("params[%d]", i), Value: value, topLevelStepIndex: -1})
		}
		if def.Eval != "" {
			fields = append(fields, ReferenceField{Path: fmt.Sprintf("params[%d].eval", i), Value: def.Eval, topLevelStepIndex: -1})
		}
	}
	return fields
}

// secretSources maps the process variable that each env secret reads, when
// its name differs from the secret's, to the name of the secret.
func secretSources(dag *ir.DAG) map[string]string {
	sources := make(map[string]string)
	for _, secret := range dag.Secrets {
		if secret.Provider == "env" && secret.Key != "" && secret.Key != secret.Name {
			sources[secret.Key] = secret.Name
		}
	}
	return sources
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

// validateSecretReferences rejects a reference ${NAME} to a secret in a field of
// a step that does not get the secret. A step in the body of a foreach step has
// no list, so it gets no secret. A DAG-level field that reaches every step or
// a DAG precondition gets no secret either, nor the process variable that an
// env secret reads.
func validateSecretReferences(dag *ir.DAG, fields []ReferenceField, steps []trustStep, declared map[string]struct{}) ir.ErrorList {
	var errs ir.ErrorList
	byPath := stepsByPath(steps)
	sources := secretSources(dag)
	reported := make(map[string]struct{})
	for _, field := range fields {
		if field.OwnerStepPath == "" {
			if dagOnlyField(field.Path) {
				continue
			}
			reason := sharedFieldReason(field.Path)
			for _, name := range cmnvalue.EnvReferenceNames(field.Value) {
				_, isSecret := declared[name]
				secret, isSource := sources[name]
				var err error
				switch {
				case isSecret:
					err = fmt.Errorf("%s, so in a DAG with step scope it cannot refer to the secret %q; refer to it in a step that lists it",
						reason, name)
				case isSource:
					err = fmt.Errorf("%s, so in a DAG with step scope it cannot refer to the variable %q, the source of the secret %q; refer to the secret in a step that lists it",
						reason, name, secret)
				default:
					continue
				}
				errs = append(errs, ir.NewValidationError(field.noticeFieldPath(), nil, err))
			}
			continue
		}
		scope := ir.StepSecretScope{Scoped: true}
		owner, ok := byPath[field.OwnerStepPath]
		if ok {
			scope = dag.SecretScopeOf(*owner)
		}
		toBody := ok && owner.Foreach != nil && handedToBody(field.Path, field.OwnerStepPath)
		if toBody {
			scope = ir.StepSecretScope{Scoped: true}
		}
		for _, name := range cmnvalue.EnvReferenceNames(field.Value) {
			if _, isSecret := declared[name]; !isSecret || scope.Allows(name) {
				continue
			}
			key := field.OwnerStepPath + "\x00" + name
			if _, done := reported[key]; done {
				continue
			}
			reported[key] = struct{}{}
			err := fmt.Errorf("step %q refers to the secret %q, which it does not get; add %s to the secrets of the step",
				field.OwnerStepName, name, name)
			if toBody {
				err = fmt.Errorf("step %q passes the secret %q to the steps of foreach.steps, which get no secret",
					field.OwnerStepName, name)
			}
			errs = append(errs, ir.NewValidationError(field.noticeFieldPath(), nil, err))
		}
	}
	errs = append(errs, validateHarnessSecretReferences(dag, byPath, declared)...)
	return errs
}

// validateHarnessSecretReferences rejects a reference to a secret in the
// connection settings of a remote harness definition, when a harness step that
// uses the definition does not get the secret: the step resolves them with its
// own secrets.
func validateHarnessSecretReferences(dag *ir.DAG, byPath map[string]*ir.Step, declared map[string]struct{}) ir.ErrorList {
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
					if _, isSecret := declared[name]; !isSecret || scope.Allows(name) {
						continue
					}
					errs = append(errs, ir.NewValidationError(fmt.Sprintf("harnesses.%s.%s", provider, key), nil,
						fmt.Errorf("step %q uses the harness %q, which refers to the secret %q; add %s to the secrets of the step",
							step.Name, provider, name, name)))
				}
			}
		}
	}
	return errs
}
