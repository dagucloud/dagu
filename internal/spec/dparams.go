// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/google/jsonschema-go/jsonschema"
)

type dagParamKind uint8

const (
	dagParamKindLegacy dagParamKind = iota
	dagParamKindExternalSchema
	dagParamKindInlineSchema
)

type dagParamPlan struct {
	kind             dagParamKind
	entries          []dagParamEntry
	paramDefs        []ir.ParamDef
	schema           *jsonschema.Resolved
	schemaOrder      []string
	schemaProperties map[string]*jsonschema.Schema
	// schemaNames holds the names that a params schema declares, in its own
	// properties and in those of the schemas that it composes.
	schemaNames map[string]struct{}
	// schemaPatterns holds the patternProperties patterns of a params
	// schema, also when the load skips schema validation.
	schemaPatterns []string
	// schemaOpen marks a schema that explicitly admits names beyond its
	// properties.
	schemaOpen bool
	// inheritedNames holds the named params the base config declares and the
	// DAG does not. Overrides of them pass through without validation.
	inheritedNames map[string]struct{}
	// namesUnknown marks a plan that stands in for an external schema the
	// load did not read, so it cannot list the declared names. The load that
	// reads the schema decides which names a run passes.
	namesUnknown bool
}

type dagParamEntry struct {
	Name     string
	Value    string
	HasValue bool
	Eval     string
	// Deferred marks an eval that waits for the run's values.
	Deferred bool
	// Evaluated marks a value that the load's eval decided.
	Evaluated bool
}

func buildDAGParamsResult(ctx buildContext, d *dag) (*paramsResult, error) {
	if err := validateRawParamsUTF8(ctx.opts.Parameters, ctx.opts.ParametersList); err != nil {
		return nil, err
	}
	plan, err := buildDAGParamPlan(ctx, d)
	if err != nil {
		return nil, err
	}
	if err := finalizeDAGParamPlan(plan); err != nil {
		return nil, err
	}
	plan.inheritedNames = inheritedParamNames(ctx.baseDAG, plan)

	resolveRuntimeParams := shouldResolveRuntimeParams(ctx)
	defaultEntries := cloneParamEntries(plan.entries)
	defaultPairs := runtimePairsFromEntries(defaultEntries)
	finalPairs := defaultPairs
	var deferred, evaluated []string

	switch plan.kind {
	case dagParamKindLegacy:
		if plan.schema == nil {
			finalPairs = defaultPairs
			if resolveRuntimeParams {
				finalPairs, err = resolveLegacyRuntimePairs(plan, ctx.opts.Parameters, ctx.opts.ParametersList)
				if err != nil {
					return nil, err
				}
			}
			break
		}

		if resolveRuntimeParams {
			finalEntries, err := resolveLegacyEntries(ctx, plan, ctx.opts.Parameters, ctx.opts.ParametersList, false)
			if err != nil {
				return nil, err
			}
			finalPairs = runtimePairsFromEntries(finalEntries)
			deferred, evaluated = evalParamNames(finalEntries)

			// Eval-backed inline params may depend on mutable state or perform command
			// execution, so reuse the execution-time resolution instead of running
			// the same expressions again just to populate DefaultParams.
			if paramPlanHasEval(plan) && !ctx.opts.Has(buildFlagNoEval) {
				defaultPairs = finalPairs
				break
			}
		}

		defaultEntries, err = resolveLegacyEntries(ctx, plan, "", nil, true)
		if err != nil {
			return nil, err
		}
		defaultPairs = runtimePairsFromEntries(defaultEntries)
		if !resolveRuntimeParams {
			finalPairs = defaultPairs
			deferred, evaluated = evalParamNames(defaultEntries)
		}

	case dagParamKindExternalSchema:
		if resolveRuntimeParams {
			finalEntries, err := resolveExternalSchemaEntries(plan, ctx.opts.Parameters, ctx.opts.ParametersList)
			if err != nil {
				return nil, err
			}
			finalPairs = runtimePairsFromEntries(finalEntries)
		}

	case dagParamKindInlineSchema:
		if resolveRuntimeParams {
			finalEntries, err := resolveInlineSchemaEntries(plan, ctx.opts.Parameters, ctx.opts.ParametersList)
			if err != nil {
				return nil, err
			}
			finalPairs = runtimePairsFromEntries(finalEntries)
		}
	}

	if err := validateParamPairsUTF8(finalPairs); err != nil {
		return nil, err
	}

	defaultParts := make([]string, 0, len(defaultPairs))
	for _, pair := range defaultPairs {
		defaultParts = append(defaultParts, pair.Escaped())
	}
	defaultParams := strings.Join(defaultParts, " ")

	params := make([]string, 0, len(finalPairs))
	for _, pair := range finalPairs {
		params = append(params, pair.String())
	}

	rawOverride := ctx.opts.Parameters
	if rawOverride == "" && len(ctx.opts.ParametersList) == 1 {
		rawOverride = ctx.opts.ParametersList[0]
	}
	paramsJSON, err := buildResolvedParamsJSON(finalPairs, rawOverride)
	if err != nil {
		return nil, err
	}

	paramSchema, err := buildRenderableParamSchema(plan.schema)
	if err != nil {
		return nil, err
	}

	return &paramsResult{
		Params:          params,
		DefaultParams:   defaultParams,
		ParamDefs:       cloneParamDefs(plan.paramDefs),
		ParamSchema:     paramSchema,
		ParamsJSON:      paramsJSON,
		DeferredParams:  deferred,
		EvaluatedParams: evaluated,
		AcceptedParams:  plan.closedParamNames(),
	}, nil
}

// placementReadsValues reports whether the map-form worker selector or the
// top-level queue that the load resolves for d, its own or its base config's,
// may read a param, or the working directory whose files go to a worker. These
// fields matter before the run starts, so the load evaluates the params for
// them. base may be nil.
func placementReadsValues(ctx buildContext, d, base *dag) bool {
	if !ctx.opts.Has(buildFlagDeferWorkerSelector) {
		if selectorReadsValues(ctx, d) || base != nil && selectorReadsValues(ctx, base) {
			return true
		}
		if ctx.sendsFiles && (mayReadParam(d.WorkingDir) || d.WorkingDir == "" && base != nil && mayReadParam(base.WorkingDir)) {
			return true
		}
	}
	if ctx.opts.Has(buildFlagDeferQueue) || ctx.opts.QueueOverride != "" {
		return false
	}
	queue := d.Queue
	if queue == nil && base != nil {
		queue = base.Queue
	}
	return queue != nil && mayReadParam(*queue)
}

func selectorReadsValues(ctx buildContext, d *dag) bool {
	selector, _, err := buildWorkerSelector(ctx, d)
	if err != nil {
		return false // The build of d reports the invalid selector.
	}
	for key, value := range selector {
		if mayReadParam(key) || mayReadParam(value) {
			return true
		}
	}
	return false
}

// sendsFiles reports whether a step in the raw definition value names files that
// Dagu packs for the worker that runs it.
func sendsFiles(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for key, field := range v {
			if key == "dependencies" || key == "prompt_files" || sendsFiles(field) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, sendsFiles)
	}
	return false
}

// mayReadParam reports whether raw has a reference that may read a param. One to
// a constant does not; one to an env entry may, through the entry.
func mayReadParam(raw string) bool {
	return cmnvalue.HasReferenceBesides(raw, "consts")
}

// evalParamNames returns the names of the params whose eval waits for the run,
// and of those whose eval ran.
func evalParamNames(entries []dagParamEntry) (deferred, evaluated []string) {
	for i, entry := range entries {
		switch {
		case entry.Deferred:
			deferred = append(deferred, paramScopeName(entry, i))
		case entry.Evaluated:
			evaluated = append(evaluated, paramScopeName(entry, i))
		}
	}
	return deferred, evaluated
}

func shouldResolveRuntimeParams(ctx buildContext) bool {
	return ctx.opts.Has(buildFlagValidateRuntimeParams) || ctx.opts.Parameters != "" || len(ctx.opts.ParametersList) > 0
}

func finalizeDAGParamPlan(plan *dagParamPlan) error {
	if plan == nil {
		return nil
	}
	return validateParamReferenceNames(plan.paramDefs)
}

func validateParamReferenceNames(defs []ir.ParamDef) error {
	for _, def := range defs {
		name := strings.TrimSpace(def.Name)
		if name == "" || isPositionalName(name) {
			continue
		}
		if isParamReferenceName(name) {
			continue
		}
		return ir.NewValidationError(
			"params",
			name,
			fmt.Errorf("%w: parameter name %q must match ^[A-Za-z][A-Za-z0-9_]*$", ErrInvalidParamValue, name),
		)
	}
	return nil
}

func paramDeclarationsForPlan(plan *dagParamPlan) cmnvalue.Values {
	if plan == nil || len(plan.paramDefs) == 0 {
		return nil
	}
	params := make(cmnvalue.Values, len(plan.paramDefs))
	for _, def := range plan.paramDefs {
		name := strings.TrimSpace(def.Name)
		if !isParamReferenceName(name) {
			continue
		}
		params[name] = nil
	}
	if len(params) == 0 {
		return nil
	}
	return params
}

// inheritedParamNames returns the named params the base config declares or sets
// that the DAG does not declare itself.
func inheritedParamNames(base *ir.DAG, plan *dagParamPlan) map[string]struct{} {
	if base == nil {
		return nil
	}
	names := make(map[string]struct{})
	add := func(name string) {
		if name != "" && !isPositionalName(name) {
			names[name] = struct{}{}
		}
	}
	for _, def := range base.ParamDefs {
		add(def.Name)
	}
	for _, param := range base.Params {
		name, value, ok := strings.Cut(param, "=")
		if !ok {
			continue
		}
		add(name)
		// A bare word in the base's params list declares its name too.
		if isPositionalName(name) && isParamReferenceName(value) {
			add(value)
		}
	}
	for _, entry := range plan.entries {
		delete(names, entry.Name)
	}
	for _, def := range plan.paramDefs {
		delete(names, def.Name)
	}
	for name := range plan.schemaProperties {
		delete(names, name)
	}
	if len(names) == 0 {
		return nil
	}
	return names
}

func paramPlanHasEval(plan *dagParamPlan) bool {
	for _, entry := range plan.entries {
		if strings.TrimSpace(entry.Eval) != "" {
			return true
		}
	}
	return false
}

func buildDAGParamPlan(ctx buildContext, d *dag) (*dagParamPlan, error) {
	if decl, ok := extractParamsSchemaDeclaration(d.Params); ok {
		if ctx.opts.Has(buildFlagSkipSchemaValidation) {
			plan, err := buildLegacyParamPlan(extractSchemaValues(d.Params))
			if err != nil {
				return nil, err
			}
			plan.namesUnknown = true
			return plan, nil
		}
		if _, isRef := decl.(string); isRef && ctx.opts.Has(buildFlagNoSchemaFetch) {
			return &dagParamPlan{kind: dagParamKindExternalSchema}, nil
		}
		// A relative schema path is anchored to the file the author wrote, not
		// to the temporary copy a worker or an in-process child runs from.
		return buildExternalSchemaParamPlan(d.Params, d.WorkingDir, authoredFile(ctx))
	}
	if err := malformedInlineJSONSchemaShapeError(d.Params); err != nil {
		return nil, err
	}
	if isInlineJSONSchema(d.Params) {
		return buildInlineSchemaParamPlan(d.Params, ctx.opts.Has(buildFlagSkipSchemaValidation))
	}
	return buildLegacyParamPlan(d.Params)
}

func buildLegacyParamPlan(input any) (*dagParamPlan, error) {
	noEvalCtx := buildContext{opts: buildOpts{Flags: buildFlagNoEval}}
	plan := &dagParamPlan{kind: dagParamKindLegacy}
	seenNames := map[string]struct{}{}

	switch v := input.(type) {
	case nil:
		return plan, nil

	case string:
		pairs, err := parseStringParams(noEvalCtx, v)
		if err != nil {
			return nil, ir.NewValidationError("params", v, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
		}
		if err := appendLegacyPairs(plan, pairs, seenNames); err != nil {
			return nil, err
		}
		return plan, nil

	case []string:
		pairs, err := parseListParams(noEvalCtx, v)
		if err != nil {
			return nil, ir.NewValidationError("params", v, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
		}
		if err := appendLegacyPairs(plan, pairs, seenNames); err != nil {
			return nil, err
		}
		return plan, nil

	case map[string]any:
		pairs, err := parseMapParams(noEvalCtx, []any{v})
		if err != nil {
			return nil, ir.NewValidationError("params", v, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
		}
		if err := appendLegacyPairs(plan, pairs, seenNames); err != nil {
			return nil, err
		}
		return plan, nil

	case []any:
		var hasInlineDefinitions bool
		for _, item := range v {
			switch value := item.(type) {
			case string:
				pairs, err := parseStringParams(noEvalCtx, value)
				if err != nil {
					return nil, ir.NewValidationError("params", item, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
				}
				if err := appendLegacyPairs(plan, pairs, seenNames); err != nil {
					return nil, err
				}

			case map[string]any:
				inlineDef, err := detectInlineParamDefinition(value)
				if err != nil {
					return nil, ir.NewValidationError("params", item, err)
				}
				if inlineDef != nil {
					hasInlineDefinitions = true
					paramDef, entry, err := parseInlineParamDefinition(inlineDef.name, inlineDef.fields)
					if err != nil {
						return nil, ir.NewValidationError("params", item, err)
					}
					if err := rememberParamName(seenNames, paramDef.Name); err != nil {
						return nil, err
					}
					plan.paramDefs = append(plan.paramDefs, paramDef)
					plan.entries = append(plan.entries, entry)
					continue
				}

				pairs, err := parseMapParams(noEvalCtx, []any{value})
				if err != nil {
					return nil, ir.NewValidationError("params", item, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
				}
				if err := appendLegacyPairs(plan, pairs, seenNames); err != nil {
					return nil, err
				}

			default:
				return nil, ir.NewValidationError("params", item, fmt.Errorf("%w: %T", ErrInvalidParamValue, item))
			}
		}

		if hasInlineDefinitions {
			compiledSchema, err := compileInlineParamSchema(plan.paramDefs)
			if err != nil {
				return nil, err
			}
			plan.schema = compiledSchema.resolved
			plan.schemaProperties = compiledSchema.properties
			plan.schemaOrder = compiledSchema.order
			plan.entries, err = validateSchemaBackedEntries(plan.entries, plan.schema, plan.schemaProperties, plan.schemaOrder, true, false)
			if err != nil {
				return nil, err
			}
		}

		return plan, nil

	default:
		return nil, ir.NewValidationError("params", v, fmt.Errorf("%w: %T", ErrInvalidParamValue, v))
	}
}

func buildExternalSchemaParamPlan(input any, workingDir, dagLocation string) (*dagParamPlan, error) {
	resolvedSchema, err := resolveSchemaFromParams(input, workingDir, dagLocation)
	if err != nil {
		return nil, ir.NewValidationError("params", nil, fmt.Errorf("failed to get JSON schema: %w", err))
	}
	if resolvedSchema == nil {
		return &dagParamPlan{kind: dagParamKindExternalSchema}, nil
	}

	values := extractSchemaValues(input)
	noEvalCtx := buildContext{opts: buildOpts{Flags: buildFlagNoEval}}
	basePairs, err := parseParamValue(noEvalCtx, values)
	if err != nil {
		return nil, ir.NewValidationError("params", values, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
	}

	root := resolvedSchema.Schema()
	schemaOrder := topLevelSchemaOrder(root)
	schemaProperties := map[string]*jsonschema.Schema{}
	if root != nil {
		maps.Copy(schemaProperties, root.Properties)
	}

	typedDefaults, err := schemaPairsToMap(basePairs, schemaProperties, true)
	if err != nil {
		return nil, err
	}
	typedDefaults, err = validateSchemaMap(typedDefaults, resolvedSchema, true)
	if err != nil {
		return nil, err
	}
	entries, err := keepUntypedValueText(entriesFromTypedMap(typedDefaults, schemaOrder), typedDefaults, basePairs, resolvedSchema, schemaProperties)
	if err != nil {
		return nil, err
	}

	plan := &dagParamPlan{
		kind:             dagParamKindExternalSchema,
		schema:           resolvedSchema,
		schemaOrder:      schemaOrder,
		schemaProperties: schemaProperties,
		schemaNames:      schemaParamNames(root),
		schemaPatterns:   schemaPatternKeys(root),
		schemaOpen:       schemaAdmitsOtherNames(root),
		entries:          entries,
	}

	// The start form offers untyped values as the run would receive them.
	formDefaults := maps.Clone(typedDefaults)
	for _, entry := range entries {
		if _, typed := schemaScalarType(schemaProperties[entry.Name]); !typed {
			formDefaults[entry.Name] = entry.Value
		}
	}
	paramDefs, ok := deriveExternalSchemaParamDefs(root, formDefaults)
	if ok {
		plan.paramDefs = paramDefs
	}

	return plan, nil
}

func appendLegacyPairs(plan *dagParamPlan, pairs []paramPair, seenNames map[string]struct{}) error {
	for _, pair := range pairs {
		if err := rememberParamName(seenNames, pair.Name); err != nil {
			return err
		}
		plan.entries = append(plan.entries, dagParamEntry{
			Name:     pair.Name,
			Value:    pair.Value,
			HasValue: true,
		})
		plan.paramDefs = append(plan.paramDefs, ir.ParamDef{
			Name:    pair.Name,
			Type:    ir.ParamDefTypeString,
			Default: pair.Value,
		})
	}
	return nil
}

func rememberParamName(seenNames map[string]struct{}, name string) error {
	if name == "" {
		return nil
	}
	if !isPositionalName(name) && !isParamReferenceName(name) {
		return ir.NewValidationError(
			"params",
			name,
			fmt.Errorf("%w: parameter name %q must match ^[A-Za-z][A-Za-z0-9_]*$", ErrInvalidParamValue, name),
		)
	}
	if _, exists := seenNames[name]; exists {
		return ir.NewValidationError(
			"params",
			name,
			fmt.Errorf("%w: duplicate parameter name %q", ErrInvalidParamValue, name),
		)
	}
	seenNames[name] = struct{}{}
	return nil
}

func isParamReferenceName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case i == 0 && ((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')):
			continue
		case i > 0 && ((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_'):
			continue
		default:
			return false
		}
	}
	return true
}

func validateSchemaBackedEntries(entries []dagParamEntry, schema *jsonschema.Resolved, schemaProperties map[string]*jsonschema.Schema, schemaOrder []string, metadataMode bool, allowSchemaFallbackJSON bool) ([]dagParamEntry, error) {
	namedPairs := make([]paramPair, 0, len(entries))
	for _, entry := range entries {
		if !entry.HasValue || entry.Name == "" {
			continue
		}
		namedPairs = append(namedPairs, paramPair{Name: entry.Name, Value: entry.Value})
	}

	typedMap, err := schemaPairsToMap(namedPairs, schemaProperties, allowSchemaFallbackJSON)
	if err != nil {
		return nil, err
	}

	typedMap, err = validateSchemaMap(typedMap, schema, metadataMode)
	if err != nil {
		return nil, err
	}

	return mergeTypedMapIntoEntries(entries, typedMap, schemaOrder), nil
}

func validateRawParamsUTF8(rawParams string, paramsList []string) error {
	if !utf8.ValidString(rawParams) {
		return ir.NewValidationError(
			"params",
			rawParams,
			fmt.Errorf("%w: parameter must be valid UTF-8", ErrInvalidParamValue),
		)
	}
	for _, p := range paramsList {
		if !utf8.ValidString(p) {
			return ir.NewValidationError(
				"params",
				p,
				fmt.Errorf("%w: parameter must be valid UTF-8", ErrInvalidParamValue),
			)
		}
	}
	return nil
}

func validateParamPairsUTF8(pairs []paramPair) error {
	for _, pair := range pairs {
		if !utf8.ValidString(pair.Name) || !utf8.ValidString(pair.Value) {
			return ir.NewValidationError(
				"params",
				pair.String(),
				fmt.Errorf("%w: parameter %q must be valid UTF-8", ErrInvalidParamValue, pair.Name),
			)
		}
	}
	return nil
}
