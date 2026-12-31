// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
)

// Resolver resolves workflow values for semantic fields.
type Resolver struct {
	static                      StaticScope
	runtime                     RuntimeScope
	notices                     ValueReferenceNoticeSink
	rejectUnqualifiedItemFields bool
}

// ResolverOption configures a Resolver.
type ResolverOption func(*Resolver)

// NewResolver creates a resolver for the provided static and runtime scopes.
func NewResolver(static StaticScope, runtime RuntimeScope, opts ...ResolverOption) Resolver {
	r := Resolver{static: static, runtime: runtime}
	for _, opt := range opts {
		opt(&r)
	}
	return r
}

// WithValueReferenceNotices reports unresolved value references to sink.
func WithValueReferenceNotices(sink ValueReferenceNoticeSink) ResolverOption {
	return func(r *Resolver) {
		r.notices = sink
	}
}

// RejectUnqualifiedItemFields makes resolution fail when a field resolved with
// foreach item scope contains ${<as>.<field>}, the current item's field
// written without the foreach namespace, and nothing else resolves it.
func RejectUnqualifiedItemFields() ResolverOption {
	return func(r *Resolver) {
		r.rejectUnqualifiedItemFields = true
	}
}

// String resolves raw according to field.
func (r Resolver) String(ctx context.Context, raw string, field Field) (string, error) {
	return r.resolveString(ctx, raw, field)
}

// ReportNotices reports a notice for each value reference in raw that the
// resolver's scopes leave unresolved for field. It resolves nothing: no value
// is expanded and no command runs.
func (r Resolver) ReportNotices(ctx context.Context, raw string, field Field) {
	if raw == "" || r.notices == nil || !policyForField(field).strict {
		return
	}
	r = r.forField(field)
	_, _, _ = resolveBindings(r.withRuntimeEnv(ctx), raw, r.bindingScope(), field, r.notices)
}

// ResolveRef resolves an exact scoped reference to a non-empty string.
func (r Resolver) ResolveRef(ctx context.Context, token string, field Field) (string, error) {
	r = r.forField(field)
	ref, ok := parseExactRef(token)
	if !ok {
		return "", fieldError(field, fmt.Errorf("must be one complete scoped value reference"))
	}

	value, err := bindingValue(ctx, ref.Expr, r.bindingScope(), true)
	if err == nil {
		err = maskedReadsFrom(ctx).rejected()
	}
	if err != nil {
		return "", fieldError(field, fmt.Errorf("failed to resolve %s: %w", token, err))
	}
	text, ok := value.(string)
	if !ok {
		return "", fieldError(field, fmt.Errorf("%s must resolve to a string, got %T", token, value))
	}
	if strings.TrimSpace(text) == "" {
		return "", fieldError(field, fmt.Errorf("%s resolved to an empty string", token))
	}
	return text, nil
}

func fieldError(field Field, err error) error {
	if field.path == "" {
		return err
	}
	return fmt.Errorf("%s: %w", field.path, err)
}

// Int resolves raw according to field and converts the result to an integer.
func (r Resolver) Int(ctx context.Context, raw string, field Field) (int, error) {
	value, err := r.resolveString(ctx, raw, field)
	if err != nil {
		return 0, err
	}
	v, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("failed to convert %q to int: %w", value, err)
	}
	return v, nil
}

// Object resolves every string leaf in obj according to field.
func (r Resolver) Object(ctx context.Context, obj any, field Field) (any, error) {
	r = r.forField(field)
	if len(field.pathKeys) > 0 {
		switch entries := obj.(type) {
		case map[string]any:
			return resolveEntries(ctx, r, entries, field)
		case map[string]string:
			return resolveEntries(ctx, r, entries, field)
		}
	}
	ctx = r.withRuntimeEnv(ctx)
	v := reflect.ValueOf(obj)

	transform := func(ctx context.Context, s string) (string, error) {
		return r.resolveString(ctx, s, field)
	}

	result, err := walkValue(ctx, v, transform)
	if err == nil {
		err = maskedReadsFrom(ctx).rejected()
	}
	if err != nil {
		return obj, err
	}
	return result.Interface(), nil
}

// resolveEntries resolves each entry of obj with the field for its key and
// keeps the map's type.
func resolveEntries[V any](ctx context.Context, r Resolver, obj map[string]V, field Field) (any, error) {
	result := make(map[string]V, len(obj))
	for key, entry := range obj {
		if any(entry) == nil {
			result[key] = entry
			continue
		}
		resolved, err := r.Object(ctx, entry, field.Key(key))
		if err != nil {
			return obj, err
		}
		value, ok := resolved.(V)
		if !ok {
			return obj, fmt.Errorf("type assertion failed: expected %T, got %T", entry, resolved)
		}
		result[key] = value
	}
	return result, nil
}

func (r Resolver) resolveString(ctx context.Context, raw string, field Field) (string, error) {
	if raw == "" {
		return "", nil
	}
	r = r.forField(field)
	policy := policyForField(field)
	ctx = r.withRuntimeEnv(ctx)
	if policy.strict && r.rejectUnqualifiedItemFields {
		if err := r.unqualifiedItemFieldError(ctx, raw, field, policy); err != nil {
			return "", fieldError(field, err)
		}
	}
	resolved := raw
	var protected protectedReferences
	if policy.strict {
		var err error
		resolved, protected, err = resolveBindings(ctx, raw, r.bindingScope(), field, r.notices)
		if err != nil {
			if field.path != "" {
				return "", fmt.Errorf("%s: %w", field.path, err)
			}
			return "", err
		}
		if protected.all != nil {
			ctx = context.WithValue(ctx, protectedReferencesKey{}, protected)
		}
	}
	var evaluated string
	var err error
	if policy.object == objectEvalPipeline {
		evaluated, err = evalStringValue(ctx, resolved, buildOptions(r.optionsFor(policy)))
	} else {
		evaluated, err = evalString(ctx, resolved, r.optionsFor(policy)...)
	}
	if err != nil {
		return "", err
	}
	if err := maskedReadsFrom(ctx).rejected(); err != nil {
		return "", fieldError(field, err)
	}
	return restoreProtectedReferences(evaluated, protected.all), nil
}

// unqualifiedItemFieldError reports the first ${<as>.<field>} in raw that no
// ${name.path} source resolves, where <as> is the current foreach item alias.
func (r Resolver) unqualifiedItemFieldError(ctx context.Context, raw string, field Field, policy resolverPolicy) error {
	alias, ok := foreachItemAlias(r.runtime.Foreach)
	if !ok {
		return nil
	}
	tokens := unqualifiedItemFieldReferences(raw, alias, field.escapesDollar())
	if len(tokens) == 0 {
		return nil
	}
	lookup := newResolver(ctx, buildOptions(r.optionsFor(policy)))
	for _, token := range tokens {
		path := strings.TrimSuffix(strings.TrimPrefix(token, "${"+alias), "}")
		if _, ok := lookup.resolveReference(ctx, alias, path); !ok {
			return fmt.Errorf("%s does not reference the foreach item; use ${foreach.%s", token, token[2:])
		}
	}
	return nil
}

// foreachItemAlias returns the name item scope stores the current item under.
// The index and key entries share the scope, so foreach.as cannot take their
// names.
func foreachItemAlias(scope Values) (string, bool) {
	for name := range scope {
		if name != "index" && name != "key" {
			return name, true
		}
	}
	return "", false
}

// forField returns the resolver for field. A command of a sandbox reads no
// variable of the tools of the DAG, which belong to this host (Spec 117).
// Root env reads no variable of another run from the process (Spec 006).
func (r Resolver) forField(field Field) Resolver {
	if field.command.Target == CommandTargetSandbox && r.runtime.Env != nil {
		r.runtime.Env = r.runtime.Env.Except(EnvSourceTools)
	}
	if field.hidesInheritedRunEnv() {
		r.runtime.Env = r.runtime.Env.withoutInheritedRunEnv()
	}
	return r
}

func (r Resolver) bindingScope() RuntimeScope {
	if r.runtime.Consts != nil || r.runtime.Params != nil || r.runtime.ParamsJSON != "" || r.runtime.Env != nil || len(r.runtime.Steps) > 0 || r.runtime.Foreach != nil || r.runtime.Inputs != nil || r.runtime.Outputs != nil || len(r.runtime.BuiltinContext.values) > 0 || r.runtime.Dates != nil || r.runtime.Node != nil {
		scope := r.runtime
		if scope.Consts == nil {
			scope.Consts = r.static.Consts
		}
		scope.declaredDates = r.static.Dates
		return scope
	}
	return RuntimeScope{Consts: r.static.Consts, declaredDates: r.static.Dates}
}

func (r Resolver) withRuntimeEnv(ctx context.Context) context.Context {
	if r.runtime.Env == nil {
		return ctx
	}
	return WithEnvScope(ctx, r.runtime.Env)
}

func (r Resolver) optionsFor(policy resolverPolicy) []option {
	opts := make([]option, 0, len(policy.options)+2)
	if r.runtime.Env != nil {
		//nolint:exhaustive // envVariablesNone intentionally contributes no explicit variable map.
		switch policy.envVariables {
		case envVariablesUser:
			if vars := r.runtime.Env.AllUserEnvs(); len(vars) > 0 {
				opts = append(opts, withVariables(vars))
			}
		case envVariablesAll:
			if vars := r.runtime.Env.ToMap(); len(vars) > 0 {
				opts = append(opts, withVariables(vars))
			}
		}
	}
	if len(r.runtime.Steps) > 0 {
		opts = append(opts, withStepMap(r.runtime.Steps))
	}
	opts = append(opts, policy.options...)
	return opts
}

type objectPolicy int

const (
	_ objectPolicy = iota
	objectEvalPipeline
)

type envVariablesPolicy int

const (
	envVariablesNone envVariablesPolicy = iota
	envVariablesUser
	envVariablesAll
)

type resolverPolicy struct {
	strict       bool
	object       objectPolicy
	envVariables envVariablesPolicy
	options      []option
}

func policyForField(field Field) resolverPolicy {
	policy := policyForKind(field)
	if field.isPath {
		policy.options = append(policy.options, withoutDollarEscape(), withoutEscapedDollarRecognition())
	}
	if field.hidesInheritedRunEnv() {
		policy.options = append(policy.options, withoutInheritedRunEnv())
	}
	return policy
}

func policyForKind(field Field) resolverPolicy {
	switch field.kind {
	case fieldWorkflow,
		fieldStepDir,
		fieldDAGWorkingDir,
		fieldAgentWorkingDir,
		fieldContainer,
		fieldSubDAGName,
		fieldSubDAGParams,
		fieldParallelItem,
		fieldParallelItemParam,
		fieldParallelSubDAG,
		fieldStepArtifactOutput:
		return workflowValuePolicy()
	case fieldConstLoad:
		return resolverPolicy{strict: true, options: []option{withoutSubstitute()}}
	case fieldStaticValidation:
		return resolverPolicy{strict: true, options: []option{withoutSubstitute()}}
	case fieldWorkflowObject:
		return workflowValuePolicy()
	case fieldConditionValue, fieldConditionRuntimeValue:
		return resolverPolicy{strict: true, options: []option{withoutSubstitute()}}
	case fieldConditionEval:
		return resolverPolicy{strict: true, envVariables: envVariablesUser, options: []option{withOSExpansion(), withShellCommandSubstitution()}}
	case fieldDAGEnv:
		return resolverPolicy{strict: true, envVariables: envVariablesUser, options: []option{withOSExpansion(), withoutSubstitute()}}
	case fieldRuntimeDAGEnv:
		return resolverPolicy{strict: true, envVariables: envVariablesUser, options: []option{withoutSubstitute()}}
	case fieldDAGEnvCompletion:
		return resolverPolicy{strict: true, envVariables: envVariablesUser, options: []option{withoutSubstitute(), withoutDollarEscape(), withResolvedInput()}}
	case fieldStepEnv, fieldContainerEnv:
		return resolverPolicy{strict: true, options: []option{withoutSubstitute()}}
	case fieldDynamicParamEval:
		return resolverPolicy{strict: true, envVariables: envVariablesUser, options: []option{withOSExpansion(), withShellCommandSubstitution()}}
	case fieldDotenvPath:
		return resolverPolicy{strict: true, options: []option{withOSExpansion(), withoutSubstitute()}}
	case fieldHostConfigObject:
		return resolverPolicy{strict: true, object: objectEvalPipeline, envVariables: envVariablesUser, options: []option{withoutSubstitute()}}
	case fieldLogPath:
		return resolverPolicy{options: []option{withOSExpansion(), withoutSubstitute()}}
	case fieldServerBasePath, fieldCoordinatorArtifactBaseDir:
		return resolverPolicy{options: []option{withOSExpansion(), withoutSubstitute()}}
	case fieldStructuredOutputPath, fieldStructuredOutputLiteral:
		return resolverPolicy{strict: true, options: []option{withoutExpandShell(), withoutSubstitute()}}
	case fieldRetryInteger, fieldRepeatInteger:
		return resolverPolicy{strict: true, options: []option{withOSExpansion(), withoutSubstitute()}}
	case fieldDAGShell, fieldStepShell:
		return resolverPolicy{strict: true, options: append([]option{withoutSubstitute()}, commandPolicyOptions(field.command)...)}
	case fieldShellCommand:
		options := append([]option{withoutSubstitute()}, commandPolicyOptions(field.command)...)
		if commandDefersShellVars(field.command) {
			options = append(options, onlyReplaceVars())
		}
		return resolverPolicy{strict: true, options: options}
	case fieldDirectCommand:
		return resolverPolicy{strict: true, options: append(directCommandBaseOptions(field.command), commandPolicyOptions(field.command)...)}
	case fieldConditionCommand:
		options := append(conditionCommandBaseOptions(field.command), commandPolicyOptions(field.command)...)
		if commandDefersShellVars(field.command) {
			// A condition must not decide on a masked value, also when the
			// shell is the one that reads it.
			options = append(options, onlyReplaceVars(), withDeferredReadTracking())
		}
		return resolverPolicy{strict: true, options: options}
	case fieldCommandScript:
		options := append([]option{withoutSubstitute()}, commandPolicyOptions(field.command)...)
		if commandDefersShellVars(field.command) {
			options = append(options, onlyReplaceVars())
		}
		return resolverPolicy{strict: true, options: options}
	case fieldTemplateScript:
		return resolverPolicy{options: []option{withNoExpansion()}}
	case fieldExecutorConfig:
		return resolverPolicy{strict: true, envVariables: envVariablesUser, options: []option{withoutSubstitute()}}
	case fieldTemplateConfig:
		return resolverPolicy{strict: true, envVariables: envVariablesUser, options: []option{withoutSubstitute()}}
	}

	return workflowValuePolicy()
}

func workflowValuePolicy() resolverPolicy {
	return resolverPolicy{strict: true, options: []option{withoutSubstitute()}}
}

func directCommandBaseOptions(command CommandContext) []option {
	options := []option{withoutSubstitute()}
	if command.Target == CommandTargetLocal {
		options = append(options, withOSExpansion())
	}
	return options
}

func conditionCommandBaseOptions(command CommandContext) []option {
	options := []option{withoutSubstitute()}
	if command.Target == CommandTargetLocal {
		options = append(options, withOSExpansion())
	}
	return options
}

func commandPolicyOptions(command CommandContext) []option {
	switch command.Target {
	case CommandTargetLocal, CommandTargetSandbox:
		return localCommandPolicyOptions(command)
	case CommandTargetDocker:
		if command.ShellConfigured {
			return []option{withoutDollarEscape()}
		}
		return nil
	case CommandTargetSSH:
		if command.ShellConfigured {
			return []option{withoutDollarEscape()}
		}
		return []option{withoutExpandShell()}
	}

	return nil
}

func commandDefersShellVars(command CommandContext) bool {
	if (command.Target != CommandTargetLocal && command.Target != CommandTargetSandbox) || !command.ShellConfigured {
		return false
	}
	if len(command.Shell) == 0 {
		return true
	}
	shell := command.Shell[0]
	return cmdutil.IsUnixLikeShell(shell) || cmdutil.IsNixShell(shell)
}

func localCommandPolicyOptions(command CommandContext) []option {
	if !command.ShellConfigured {
		return nil
	}
	shell := command.Shell
	if len(shell) == 0 || shell[0] == "direct" {
		if command.Target == CommandTargetSandbox {
			// The variables of the host do not reach a sandbox.
			return nil
		}
		return []option{withOSExpansion()}
	}
	opts := []option{withoutDollarEscape()}
	switch {
	case cmdutil.IsPowerShell(shell[0]):
		opts = append(opts, withoutExpandEnv(), withQuotedRefStyle(quotedRefPowerShell))
	case cmdutil.IsUnixLikeShell(shell[0]) || cmdutil.IsNixShell(shell[0]):
		opts = append(opts, withoutExpandEnv())
	}
	return opts
}

// StepOutputReferences returns braced step output references found in raw.
func StepOutputReferences(raw string) []StepOutputReference {
	return Field{}.StepOutputReferences(raw)
}

// StepOutputReferences returns the braced step output references the field
// resolves in raw.
func (f Field) StepOutputReferences(raw string) []StepOutputReference {
	refs := scanReferences(raw, f.escapesDollar())
	out := make([]StepOutputReference, 0, len(refs))
	for _, ref := range refs {
		if ref.StepOutput == nil {
			continue
		}
		out = append(out, *ref.StepOutput)
	}
	return out
}
