// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/spec/types"
	"github.com/go-viper/mapstructure/v2"
)

// buildContext is the context for building a DAG.
type buildContext struct {
	ctx   context.Context
	file  string
	opts  buildOpts
	index int

	customStepTypes *customStepTypeRegistry
	// skillLoads keeps the skills that the build of one file reads.
	skillLoads *skillLoads
	// baseDAG contains the built base-config DAG for the current document.
	// It is used while building child handlers and steps so DAG-level defaults
	// inherited from base config are visible during executor inference.
	baseDAG *ir.DAG
	// baseEnv is the env of the base config as written. A load that
	// evaluates env replaces its references in baseDAG with their values.
	baseEnv types.EnvValue
	// baseDefaults contains decoded step defaults inherited from base config.
	// They are merged with DAG-local defaults before building steps and handlers.
	baseDefaults *defaults

	// envScope is a shared state pointer for thread-safe environment variable handling.
	// It holds accumulated env vars (OS + DAG env) and is used by transformers
	// to expand variables without mutating global os.Env.
	// This is initialized by build() and populated by buildEnvs transformer.
	envScope *envScopeState

	// paramsState caches DAG-level parameter parsing/resolution during a single build.
	// This avoids reparsing params for Params, DefaultParams, ParamsJSON, and ParamDefs.
	paramsState *paramsState

	// valueReferenceNotices receives passive notices produced while building the DAG.
	valueReferenceNotices cmnvalue.ValueReferenceNoticeSink
}

// envScopeState holds mutable state that needs to be shared across transformers.
// Using a pointer allows value-passed buildContext to share state.
type envScopeState struct {
	scope             *cmnvalue.EnvScope
	buildEnv          map[string]string // Also store as map for WithVariables
	consts            map[string]any
	params            cmnvalue.Values
	paramsJSON        string
	paramDeclarations cmnvalue.Values
	acceptedParams    []string
}

type paramsState struct {
	cached bool
	result *paramsResult
	err    error
}

// stepBuildContext is the context for building a step.
type stepBuildContext struct {
	buildContext
	dag *ir.DAG
	// location names the step in an error, such as `Step "backup"`.
	location string
	// baseTemplate is the template of the base config whose expansion holds
	// the step, at any depth, or nil.
	baseTemplate *customStepType
}

func (c buildContext) WithOpts(opts buildOpts) buildContext {
	copy := c
	copy.opts = opts
	copy.paramsState = nil
	return copy
}

func (c buildContext) WithFile(file string) buildContext {
	copy := c
	copy.file = file
	return copy
}

func (c buildContext) WithCustomStepTypes(registry *customStepTypeRegistry) buildContext {
	copy := c
	copy.customStepTypes = registry
	return copy
}

// buildFlag represents a bitmask option that influences DAG building behaviour.
type buildFlag uint32

const (
	buildFlagNoEval buildFlag = 1 << iota
	buildFlagOnlyMetadata
	buildFlagAllowBuildErrors
	buildFlagSkipSchemaValidation
	buildFlagSkipBaseHandlers // Skip merging handlerOn from base config (for sub-DAG runs)
	buildFlagValidateRuntimeParams
	buildFlagDeferWorkerSelector
	buildFlagDeferQueue
	buildFlagBaseDefinition // Building a base config, before it merges into a DAG
	buildFlagRunValues      // The run's dates and context are known
	buildFlagDeferParamEval // Every params[].eval waits for the run
	// buildFlagDeferAllParamEvals keeps every params[].eval waiting for the
	// run, also when the worker selector or queue reads a value.
	buildFlagDeferAllParamEvals
	buildFlagKeepActionWith // Each action step keeps its with as written
	buildFlagSkipSkillRead  // A skills list gives names only; no folder is read
	buildFlagGivenSkills    // A skills list takes buildOpts.Skills; no folder is read
	buildFlagNoSchemaFetch  // A params schema that a path or URL names is not read
)

// buildOpts is used to control the behavior of the builder.
type buildOpts struct {
	// Base specifies the Base configuration file for the DAG.
	Base string
	// BaseFallback holds the base config files that apply, each over the
	// one before it, while Base does not exist.
	BaseFallback []string
	// BaseConfigContent is the raw base config YAML content.
	// When set, this takes precedence over Base file path.
	BaseConfigContent []byte
	// WorkspaceBaseConfigDir contains per-workspace base configs at <workspace>/base.yaml.
	WorkspaceBaseConfigDir string
	// Calendars loads the calendar files that schedules name.
	Calendars *CalendarSource
	// Parameters specifies the Parameters to the DAG.
	// Parameters are used to override the default Parameters in the DAG.
	Parameters string
	// ParametersList specifies the parameters to the DAG.
	ParametersList []string
	// Name overrides the entrypoint DAG name.
	Name string
	// QueueOverride names the run's queue in place of the DAG's queue field,
	// which then is not resolved.
	QueueOverride string
	// DefaultName is used when the entrypoint manifest omits a name.
	DefaultName string
	// DAGsDir is the directory containing the ir.DAG files.
	DAGsDir string
	// Skills are the skills of a run that a load with buildFlagGivenSkills
	// takes instead of reading the skill folders.
	Skills []ir.SkillEntry
	// DefaultWorkingDir is the default working directory for DAGs without explicit workingDir.
	DefaultWorkingDir string
	// SourceFile is the path the DAG was authored at. It is set when the
	// definition is loaded from a copy, so relative paths keep resolving
	// against the file the author wrote rather than the copy.
	SourceFile string
	// EntryFile is the path of the loaded file in its DAG directory.
	EntryFile string
	// Flags stores all boolean options controlling build behaviour.
	Flags buildFlag
	// BuildEnv provides pre-populated environment variables for the build.
	// These are added to envScope before building, allowing YAML to reference
	// them via ${VAR}. Used for retry/restart where dotenv values need to be
	// available during rebuild from YamlData.
	BuildEnv map[string]string
	// RuntimeResolved reports whether BuildEnv contains the complete runtime environment.
	RuntimeResolved bool
	// RunDates and RunContext are the run's dates and context, which a
	// param's eval may read. They are set with buildFlagRunValues.
	RunDates   cmnvalue.Values
	RunContext cmnvalue.BuiltinContext
}

// Has reports whether the flag is enabled on the current buildOpts.
func (o buildOpts) Has(flag buildFlag) bool {
	return o.Flags&flag != 0
}

// namesBaseConfig reports whether the load was told where the base config is.
// Without it, settings that the base config gives are missing from the DAG.
func (o buildOpts) namesBaseConfig() bool {
	return o.Base != "" || len(o.BaseFallback) > 0 || len(o.BaseConfigContent) > 0 || o.WorkspaceBaseConfigDir != ""
}

// parsePrecondition parses the precondition field.
func parsePrecondition(ctx buildContext, precondition any) ([]*ir.Condition, error) {
	switch v := precondition.(type) {
	case nil:
		return nil, nil

	case string:
		return parsePreconditionEntry(ctx, v)

	case []any:
		var ret []*ir.Condition
		for _, vv := range v {
			parsed, err := parsePreconditionEntry(ctx, vv)
			if err != nil {
				return nil, err
			}
			ret = append(ret, parsed...)
		}
		return ret, nil

	default:
		return nil, ir.NewValidationError("preconditions", v, ErrPreconditionMustBeArrayOrString)
	}
}

func parsePreconditionEntry(_ buildContext, precondition any) ([]*ir.Condition, error) {
	switch v := precondition.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil, ir.NewValidationError("preconditions", v, ErrPreconditionValueMustBeString)
		}
		return []*ir.Condition{{Condition: v}}, nil

	case map[string]any:
		var ret ir.Condition
		hasCondition := false
		hasEval := false
		hasExpected := false
		for key, vv := range v {
			switch strings.ToLower(key) {
			case "condition":
				val, ok := vv.(string)
				if !ok || strings.TrimSpace(val) == "" {
					return nil, ir.NewValidationError("preconditions", vv, ErrPreconditionValueMustBeString)
				}
				ret.Condition = val
				hasCondition = true

			case "eval":
				val, ok := vv.(string)
				if !ok || strings.TrimSpace(val) == "" {
					return nil, ir.NewValidationError("preconditions", vv, fmt.Errorf("eval must be a non-empty string: %w", ErrPreconditionValueMustBeString))
				}
				ret.Eval = val
				hasEval = true

			case "expected":
				val, ok := vv.(string)
				if !ok || strings.TrimSpace(val) == "" {
					return nil, ir.NewValidationError("preconditions", vv, ErrPreconditionValueMustBeString)
				}
				if err := validateMatchPattern(val); err != nil {
					return nil, ir.NewValidationError("preconditions", vv, fmt.Errorf("expected %w", err))
				}
				ret.Expected = val
				hasExpected = true

			case "negate":
				val, ok := vv.(bool)
				if !ok {
					return nil, ir.NewValidationError("preconditions", vv, ErrPreconditionNegateMustBeBool)
				}
				ret.Negate = val

			default:
				return nil, ir.NewValidationError("preconditions", key, fmt.Errorf("%w: %s", ErrPreconditionHasInvalidKey, key))

			}
		}

		if hasCondition && hasEval {
			return nil, ir.NewValidationError("preconditions", v, fmt.Errorf("only one of condition or eval is allowed"))
		}
		if !hasCondition && !hasEval {
			return nil, ir.NewValidationError("preconditions", v, fmt.Errorf("condition or eval is required"))
		}
		if hasEval && !hasExpected {
			return nil, ir.NewValidationError("preconditions", v, fmt.Errorf("expected is required when eval is set"))
		}
		if hasExpected && strings.TrimSpace(ret.Expected) == "" {
			return nil, ir.NewValidationError("preconditions", v, fmt.Errorf("expected is required when set"))
		}
		if err := ret.Validate(); err != nil {
			return nil, ir.NewValidationError("preconditions", v, err)
		}

		return []*ir.Condition{&ret}, nil

	default:
		return nil, ir.NewValidationError("preconditions", v, ErrPreconditionValueMustBeString)
	}
}

var (
	secretEnvNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	secretRefPathPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*(/[a-z0-9][a-z0-9-]*)*$`)
)

// parseSecretRefs parses secret references from the YAML definition.
func parseSecretRefs(ctx buildContext, d *dag) ([]secretref.Ref, error) {
	secretRefs := d.Secrets

	// Convert secretRef to secretref.Ref and validate
	secrets := make([]secretref.Ref, 0, len(secretRefs))
	names := make(map[string]bool)
	conflicts := reservedSecretNameConflicts()

	for i, def := range secretRefs {
		// Validate required fields
		if def.Name == "" {
			return nil, ir.NewValidationError("secrets", def, fmt.Errorf("secret at index %d: 'name' field is required", i))
		}
		if !secretEnvNamePattern.MatchString(def.Name) {
			return nil, ir.NewValidationError("secrets", def, fmt.Errorf("secret %q must be a valid environment variable name", def.Name))
		}
		if strings.HasPrefix(def.Name, "DAGU_") {
			return nil, ir.NewValidationError("secrets", def, fmt.Errorf("secret %q must not start with DAGU_", def.Name))
		}
		if source, ok := conflicts[def.Name]; ok {
			return nil, ir.NewValidationError("secrets", def, fmt.Errorf("secret %q collides with %s", def.Name, source))
		}

		// Check for duplicate names
		if names[def.Name] {
			return nil, ir.NewValidationError("secrets", def, fmt.Errorf("duplicate secret name %q", def.Name))
		}
		names[def.Name] = true

		hasRef := strings.TrimSpace(def.Ref) != ""
		hasProvider := strings.TrimSpace(def.Provider) != ""
		hasKey := strings.TrimSpace(def.Key) != ""
		if hasRef && (hasProvider || hasKey) {
			return nil, ir.NewValidationError("secrets", def, fmt.Errorf("secret %q: exactly one of 'ref' or 'provider' plus 'key' is required", def.Name))
		}
		if !hasRef && (!hasProvider || !hasKey) {
			return nil, ir.NewValidationError("secrets", def, fmt.Errorf("secret %q: exactly one of 'ref' or 'provider' plus 'key' is required", def.Name))
		}
		if hasRef && len(def.Options) > 0 {
			return nil, ir.NewValidationError("secrets", def, fmt.Errorf("secret %q: 'options' cannot be used with registry ref", def.Name))
		}
		if hasRef && !secretRefPathPattern.MatchString(def.Ref) {
			return nil, ir.NewValidationError("secrets", def, fmt.Errorf("secret %q: registry ref must be a slash-separated lowercase slug path", def.Name))
		}

		identity, options, err := parseSecretIdentity(ctx, def)
		if err != nil {
			return nil, ir.NewValidationError("secrets", nil, fmt.Errorf("secret %q: options.%s: %w", def.Name, identityKey, err))
		}

		secrets = append(secrets, secretref.Ref{
			Name:     def.Name,
			Ref:      def.Ref,
			Provider: def.Provider,
			Key:      def.Key,
			Options:  options,
			Identity: identity,
		})
	}

	return secrets, nil
}

func reservedSecretNameConflicts() map[string]string {
	conflicts := make(map[string]string)
	for _, name := range runenv.ReservedRunEnvNames() {
		conflicts[name] = "Dagu-managed runtime environment variable"
	}
	return conflicts
}

// generateTypedStepName generates a type-based name for a step after it's been built
func generateTypedStepName(existingNames map[string]struct{}, step *ir.Step, index int) string {
	var prefix string

	// Determine prefix based on the built step's properties
	if customType, _ := step.ExecutorConfig.Metadata["custom_type"].(string); customType != "" {
		prefix = customType
	} else if step.ExecutorConfig.Type != "" {
		prefix = step.ExecutorConfig.Type
	} else if step.Container != nil {
		prefix = "docker"
	} else if step.Parallel != nil {
		prefix = "parallel"
	} else if step.SubDAG != nil {
		prefix = "dag"
	} else if step.Script != "" {
		prefix = "script"
	} else if len(step.Commands) > 0 {
		prefix = "cmd"
	} else {
		prefix = "step"
	}

	// Generate unique name with the prefix
	counter := index + 1
	name := fmt.Sprintf("%s_%d", prefix, counter)

	for {
		if _, exists := existingNames[name]; !exists {
			existingNames[name] = struct{}{}
			return name
		}
		counter++
		name = fmt.Sprintf("%s_%d", prefix, counter)
	}
}

// normalizedStepData converts string to map[string]any for subsequent process
func normalizeStepData(_ buildContext, data []any) []any {
	// Convert string steps to map format for shorthand syntax support
	normalized := make([]any, len(data))
	for i, item := range data {
		switch step := item.(type) {
		case string:
			// Shorthand: convert string to map with command field
			normalized[i] = map[string]any{"command": step}
		default:
			// Keep as-is (already a map or other structure)
			normalized[i] = item
		}
	}
	return normalized
}

// validateHarnessPromptCommand rejects a step that names its prompt the way a
// DAG-level harness: block used to allow. That spelling is indistinguishable
// from a local command once normalized, so it is refused with the two spellings
// that say which one was meant.
func validateHarnessPromptCommand(ctx stepBuildContext, raw map[string]any) error {
	if raw == nil || ctx.dag == nil || ctx.dag.Harness == nil {
		return nil
	}
	// These are inferred ahead of harness, and each one runs the command.
	if ctx.dag.Container != nil || ctx.dag.SSH != nil || ctx.dag.Redis != nil {
		return nil
	}
	if _, hasCommand := raw["command"]; !hasCommand {
		return nil
	}
	for _, key := range []string{"action", "type", "exec", "container"} {
		if _, ok := raw[key]; ok {
			return nil
		}
	}
	// script: alongside command: was the way to hand an agent context on stdin,
	// so name the field that carries it now.
	agentForm := "`action: harness.run` with `with.prompt`"
	if _, hasScript := raw["script"]; hasScript {
		agentForm = "`action: harness.run` with `with.prompt` and `with.stdin`"
	}
	return ir.NewValidationError("command", raw["command"],
		fmt.Errorf("a DAG-level harness: block no longer sets the step type: "+
			"use %s to send this to the agent, or `run:` to execute it locally", agentForm))
}

// decodeStep decodes the step written as raw. location names the step in
// the error of a key that does not decode.
func decodeStep(raw map[string]any, location string) (*step, error) {
	if err := validateStepConfigAliasRaw(raw); err != nil {
		return nil, err
	}
	if err := rejectNullMCPServers(raw); err != nil {
		return nil, err
	}

	var st step
	md, _ := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		ErrorUnused: true,
		Result:      &st,
		TagName:     "yaml",
		DecodeHook:  typedUnionDecodeHook(),
	})
	if err := md.Decode(raw); err != nil {
		if errs := unknownFields(err, reflect.TypeFor[step](), within(location)); errs != nil {
			return nil, locatedErrors("steps", raw, errs)
		}
		return nil, atLocation(location, "steps", raw, err)
	}
	_, st.outputsSet = raw["outputs"]
	_, st.inputsSet = raw["inputs"]
	st.identitySet = hasRawKey(raw, identityKey)
	st.sandboxSet = hasRawKey(raw, sandboxKey)
	return &st, nil
}

func finalizeBuiltStepName(names map[string]struct{}, builtStep *ir.Step, idx int) {
	if builtStep.Name == "" {
		if builtStep.ID != "" {
			builtStep.Name = builtStep.ID
		} else {
			builtStep.Name = generateTypedStepName(names, builtStep, idx)
		}
	}
	// Register every resolved name (explicit, promoted, or generated) so that
	// subsequent auto-generated names skip it. generateTypedStepName already
	// registers internally, but map[string]struct{} insertion is idempotent.
	names[builtStep.Name] = struct{}{}
}

func buildConcreteStep(ctx stepBuildContext, s *step) (*ir.Step, error) {
	return s.build(ctx)
}

// buildStepFromRaw build ir.Step from give raw data (map[string]any)
func buildStepFromRaw(ctx stepBuildContext, idx int, raw map[string]any, names map[string]struct{}, defs *defaults) (*ir.Step, error) {
	if err := validateHarnessPromptCommand(ctx, raw); err != nil {
		return nil, err
	}
	location := stepLocation(raw, idx)
	normalizedRaw, err := normalizeStepExecutionRaw(raw, ctx.customStepTypes, location)
	if err != nil {
		return nil, err
	}
	st, err := decodeStep(normalizedRaw, location)
	if err != nil {
		return nil, err
	}
	builtStep, err := buildStepFromSpec(ctx, idx, st, normalizedRaw, names, defs, "")
	if err != nil {
		return nil, err
	}
	keepActionWith(ctx, builtStep, raw)
	return builtStep, nil
}

// keepActionWith sets the with object that raw, a step as written, gives
// its action, when the build keeps it. A step written without action keeps
// none.
func keepActionWith(ctx stepBuildContext, builtStep *ir.Step, raw map[string]any) {
	if _, ok := raw["action"]; !ok || !ctx.opts.Has(buildFlagKeepActionWith) {
		return
	}
	with, _ := raw["with"].(map[string]any)
	builtStep.ActionWith = cloneMap(with)
	if builtStep.ActionWith == nil {
		builtStep.ActionWith = map[string]any{}
	}
}

func buildStepFromSpec(
	ctx stepBuildContext,
	idx int,
	st *step,
	raw map[string]any,
	names map[string]struct{},
	defs *defaults,
	forcedName string,
) (*ir.Step, error) {
	written := raw
	ctx.location = builtStepLocation(raw, idx, forcedName)
	if raw != nil {
		_, hasRun := raw["run"]
		_, hasAction := raw["action"]
		if hasRun || hasAction {
			normalizedRaw, err := normalizeStepExecutionRaw(raw, ctx.customStepTypes, ctx.location)
			if err != nil {
				return nil, err
			}
			normalizedSpec, err := decodeStep(normalizedRaw, ctx.location)
			if err != nil {
				return nil, err
			}
			st = normalizedSpec
			raw = normalizedRaw
		}
	}

	stCopy := *st
	if raw != nil {
		_, stCopy.outputsSet = raw["outputs"]
		_, stCopy.inputsSet = raw["inputs"]
		stCopy.identitySet = hasRawKey(raw, identityKey)
		stCopy.sandboxSet = hasRawKey(raw, sandboxKey)
	}
	if forcedName != "" {
		stCopy.Name = forcedName
	}

	var builtStep *ir.Step
	var err error
	if registry := ctx.customStepTypes; registry != nil {
		if customType, ok := registry.Lookup(stCopy.Type); ok {
			builtStep, err = buildCustomStepFromSpec(ctx, &stCopy, raw, defs, customType, forcedName != "")
			if err != nil {
				return nil, err
			}
		}
	}
	if builtStep == nil {
		applyDefaults(&stCopy, defs, raw)
		builtStep, err = buildConcreteStep(ctx, &stCopy)
		if err != nil {
			return nil, err
		}
	}
	finalizeBuiltStepName(names, builtStep, idx)
	keepActionWith(ctx, builtStep, written)
	return builtStep, nil
}

// builtStepLocation names a step that buildStepFromSpec builds in an
// error: a handler by its field under handler_on, a step forcedName names
// by that name, and any other step as stepLocation names it.
func builtStepLocation(raw map[string]any, idx int, forcedName string) string {
	if field := handlerFieldName(ir.HandlerType(forcedName)); field != "" {
		return "handler_on." + field
	}
	if forcedName != "" {
		return fmt.Sprintf("Step %q", forcedName)
	}
	return stepLocation(raw, idx)
}

// injectChainDependencies adds implicit dependencies for chain type execution.
// In chain execution, each step depends on the immediately previous step(s).
func injectChainDependencies(dag *ir.DAG, prevSteps []*ir.Step, step *ir.Step) {
	// Early returns for cases where we shouldn't inject dependencies
	if dag.Type != ir.TypeChain || len(prevSteps) == 0 {
		return
	}

	// Build a set of existing dependencies for efficient lookup
	existingDeps := make(map[string]struct{}, len(step.Depends))
	for _, dep := range step.Depends {
		existingDeps[dep] = struct{}{}
	}

	// Add each previous step as a dependency if not already present
	for _, prevStep := range prevSteps {
		var depKey = prevStep.ID
		if depKey == "" {
			depKey = prevStep.Name
		}

		// Skip if this dependency already exists
		if _, exists := existingDeps[depKey]; exists {
			continue
		}

		// Also check alternate key (ID vs Name) to avoid duplicates
		altKey := getStepAlternateKey(prevStep, depKey)
		if altKey != "" {
			if _, exists := existingDeps[altKey]; exists {
				continue
			}
		}

		step.Depends = append(step.Depends, depKey)
		existingDeps[depKey] = struct{}{}
	}
}

// getStepAlternateKey returns the alternate identifier for a step, or empty string if none
func getStepAlternateKey(step *ir.Step, primaryKey string) string {
	if step.ID != "" && primaryKey == step.ID {
		return step.Name
	}
	if step.ID != "" && primaryKey == step.Name {
		return step.ID
	}
	return ""
}
