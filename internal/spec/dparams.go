// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"maps"
	"strings"
	"unicode/utf8"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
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
	// schemaPatterns holds the patternProperties patterns of a params
	// schema, also when the load skips schema validation.
	schemaPatterns []string
	// schemaOpen marks a schema whose additionalProperties admits names
	// beyond its properties.
	schemaOpen bool
	// inheritedNames holds the named params the base config declares and the
	// DAG does not. Overrides of them pass through without validation.
	inheritedNames map[string]struct{}
	// namesUnknown marks a plan that cannot list the declared names: one
	// that stands in for an external schema the load did not read, or a
	// schema that declares its properties through $ref or composition. The
	// schema's validation decides which names a run passes.
	namesUnknown bool
}

type dagParamEntry struct {
	Name     string
	Value    string
	HasValue bool
	Eval     string
	// Deferred marks an eval that waits for the run's values.
	Deferred bool
}

func buildDAGParamsResult(ctx buildContext, d *dag) (*paramsResult, error) {
	if err := validateRawParamsUTF8(ctx.opts.Parameters, ctx.opts.ParametersList); err != nil {
		return nil, err
	}
	// A map-form worker selector or top-level queue resolves as the DAG loads
	// and routes the run, so it needs the params' values: a load that would
	// defer every eval keeps evaluating when either field reads a value, unless
	// it leaves those fields unresolved.
	if ctx.opts.Has(buildFlagDeferParamEval) && !ctx.opts.Has(buildFlagDeferAllParamEvals) &&
		(workerSelectorReadsValues(ctx, d) || dagQueueReadsValues(ctx, d)) {
		opts := ctx.opts
		opts.Flags &^= buildFlagDeferParamEval
		ctx = ctx.WithOpts(opts)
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
	var deferred []string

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
			deferred = deferredParamNames(finalEntries)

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
			deferred = deferredParamNames(defaultEntries)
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
		Params:         params,
		DefaultParams:  defaultParams,
		ParamDefs:      cloneParamDefs(plan.paramDefs),
		ParamSchema:    paramSchema,
		ParamsJSON:     paramsJSON,
		DeferredParams: deferred,
		AcceptedParams: plan.closedParamNames(),
	}, nil
}

// workerSelectorReadsValues reports whether the map-form worker selector the
// DAG resolves as it loads, its own or its base config's, reads any value.
func workerSelectorReadsValues(ctx buildContext, d *dag) bool {
	readsValues := func(selector map[string]string) bool {
		for key, value := range selector {
			if cmnvalue.HasAnyReference(key) || cmnvalue.HasAnyReference(value) {
				return true
			}
		}
		return false
	}
	if own, _, err := buildWorkerSelector(ctx, d); err == nil && readsValues(own) {
		return true
	}
	return ctx.baseDAG != nil && readsValues(ctx.baseDAG.WorkerSelector)
}

// dagQueueReadsValues reports whether the queue the DAG resolves as it loads,
// its own or its base config's, reads any value. The build of a base config
// leaves the answer to buildBaseDAG, which knows the DAG the base merges into.
func dagQueueReadsValues(ctx buildContext, d *dag) bool {
	if ctx.opts.Has(buildFlagBaseDefinition) {
		return false
	}
	var inherited *string
	if ctx.baseDAG != nil {
		inherited = &ctx.baseDAG.Queue
	}
	return queueReadsValues(ctx, d.Queue, inherited)
}

// queueReadsValues reports whether the queue a load resolves reads any value:
// the DAG's own queue when it sets one, else the inherited one. An explicit
// queue override replaces both.
func queueReadsValues(ctx buildContext, own, inherited *string) bool {
	if ctx.opts.QueueOverride != "" {
		return false
	}
	if own != nil {
		return cmnvalue.HasAnyReference(*own)
	}
	return inherited != nil && cmnvalue.HasAnyReference(*inherited)
}

func deferredParamNames(entries []dagParamEntry) []string {
	var names []string
	for i, entry := range entries {
		if entry.Deferred {
			names = append(names, paramScopeName(entry, i))
		}
	}
	return names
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
		return nil, fmt.Errorf("failed to get JSON schema: %w", err)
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
		schemaPatterns:   schemaPatternKeys(root),
		schemaOpen:       schemaAdmitsAdditionalProperties(root),
		namesUnknown:     schemaComposesProperties(root),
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
