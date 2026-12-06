// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"maps"
	"slices"
	"strings"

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
	schemaClosed     bool
	// inheritedNames holds the named params the base config declares and the
	// DAG does not. Overrides of them pass through without validation.
	inheritedNames map[string]struct{}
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
	// A map-form worker selector or top-level queue resolves as the DAG loads
	// and routes the run, so it needs the params' values: a load that would
	// defer every eval keeps evaluating when either field reads a value, unless
	// it leaves those fields unresolved.
	if ctx.opts.Has(buildFlagDeferParamEval) && !ctx.opts.Has(buildFlagDeferAllParamEvals) &&
		(workerSelectorReadsValues(ctx, d) || queueReadsValues(ctx, d)) {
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
				finalPairs, err = resolveLegacyRuntimePairs(plan.entries, plan.inheritedNames, ctx.opts.Parameters, ctx.opts.ParametersList)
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

func effectiveQueueTemplate(ctx buildContext, baseDef, childSpec *dag) string {
	if ctx.opts.QueueOverride != "" {
		return ""
	}
	if childSpec != nil && childSpec.Queue != nil {
		own, err := buildQueue(ctx, childSpec)
		if err == nil {
			return own
		}
		return ""
	}
	if baseDef != nil && baseDef.Queue != nil {
		baseQueue, err := buildQueue(ctx, baseDef)
		if err == nil {
			return baseQueue
		}
		return ""
	}
	return ""
}

func baseParamReferencedByLaterEval(entries []dagParamEntry, name string) bool {
	for _, later := range entries {
		if strings.TrimSpace(later.Eval) == "" {
			continue
		}
		if cmnvalue.HasReferenceToPath(later.Eval, "params."+name) || slices.Contains(cmnvalue.EnvReferenceNames(later.Eval), name) {
			return true
		}
	}
	return false
}

func configureBaseQueueParamEval(ctx buildContext, baseDef, childSpec *dag, buildOpts *buildOpts) map[string]struct{} {
	if !ctx.opts.Has(buildFlagDeferParamEval) || ctx.opts.Has(buildFlagDeferAllParamEvals) || ctx.opts.Has(buildFlagNoEval) {
		return nil
	}
	effectiveQueue := effectiveQueueTemplate(ctx, baseDef, childSpec)
	if !cmnvalue.HasAnyReference(effectiveQueue) || baseDef == nil {
		return nil
	}
	basePlan, err := buildDAGParamPlan(ctx, baseDef)
	if err != nil || len(basePlan.entries) == 0 {
		return nil
	}

	baseDeclared := make(map[string]struct{}, len(basePlan.entries))
	for _, entry := range basePlan.entries {
		if entry.Name != "" && !isPositionalName(entry.Name) {
			baseDeclared[entry.Name] = struct{}{}
		}
	}

	childDeclared := make(map[string]struct{})
	childStaticValues := make(map[string]string)
	childEvalTexts := []string{effectiveQueue}
	if childSpec != nil {
		if childPlan, childErr := buildDAGParamPlan(ctx, childSpec); childErr == nil {
			for _, entry := range childPlan.entries {
				if entry.Name != "" && !isPositionalName(entry.Name) {
					childDeclared[entry.Name] = struct{}{}
					if entry.HasValue && strings.TrimSpace(entry.Eval) == "" {
						childStaticValues[entry.Name] = entry.Value
					}
				}
				if trimmed := strings.TrimSpace(entry.Eval); trimmed != "" {
					childEvalTexts = append(childEvalTexts, trimmed)
				}
			}
			for _, def := range childPlan.paramDefs {
				if def.Name != "" && !isPositionalName(def.Name) {
					childDeclared[def.Name] = struct{}{}
				}
			}
			for name := range childPlan.schemaProperties {
				if name != "" && !isPositionalName(name) {
					childDeclared[name] = struct{}{}
				}
			}
		}
	}

	callerPairs, _ := parseOverridePairs(ctx.opts.Parameters, ctx.opts.ParametersList)
	callerOverridden := make(map[string]string, len(callerPairs))
	for _, pair := range callerPairs {
		if pair.Name == "" || isPositionalName(pair.Name) {
			continue
		}
		if _, inBase := baseDeclared[pair.Name]; !inBase {
			continue
		}
		callerOverridden[pair.Name] = pair.Value
	}

	effectiveBaseOverrides := make(map[string]string, len(childStaticValues)+len(callerOverridden))
	for name, val := range childStaticValues {
		if _, inBase := baseDeclared[name]; inBase {
			effectiveBaseOverrides[name] = val
		}
	}
	maps.Copy(effectiveBaseOverrides, callerOverridden)

	var unoverriddenEvalNames []string
	for _, entry := range basePlan.entries {
		if strings.TrimSpace(entry.Eval) == "" || entry.Name == "" || isPositionalName(entry.Name) {
			continue
		}
		if _, inChild := childDeclared[entry.Name]; inChild {
			continue
		}
		if _, inCaller := callerOverridden[entry.Name]; !inCaller {
			unoverriddenEvalNames = append(unoverriddenEvalNames, entry.Name)
		}
	}
	if len(unoverriddenEvalNames) == 0 {
		return nil
	}

	needsBaseEval := false
	for _, text := range childEvalTexts {
		if len(cmnvalue.EnvReferenceNames(text)) > 0 {
			needsBaseEval = true
			break
		}
		for _, name := range unoverriddenEvalNames {
			if cmnvalue.HasReferenceToPath(text, "params."+name) {
				needsBaseEval = true
				break
			}
		}
		if needsBaseEval {
			break
		}
	}
	if !needsBaseEval {
		return nil
	}

	skipped := make(map[string]struct{})
	seenOverride := make(map[string]struct{}, len(effectiveBaseOverrides))
	var overrideParams []string
	for i, entry := range basePlan.entries {
		if entry.Name == "" || isPositionalName(entry.Name) {
			continue
		}
		if val, overridden := effectiveBaseOverrides[entry.Name]; overridden {
			if _, seen := seenOverride[entry.Name]; !seen {
				seenOverride[entry.Name] = struct{}{}
				overrideParams = append(overrideParams, entry.Name+"="+val)
			}
			continue
		}
		if strings.TrimSpace(entry.Eval) == "" {
			continue
		}
		if _, inChild := childDeclared[entry.Name]; inChild && !baseParamReferencedByLaterEval(basePlan.entries[i+1:], entry.Name) {
			skipped[entry.Name] = struct{}{}
		}
	}

	buildOpts.Flags |= buildFlagBaseQueueReadsValues
	if len(overrideParams) > 0 {
		buildOpts.ParametersList = QuoteRuntimeParams(overrideParams, nil)
	}
	return skipped
}

func queueReadsValues(ctx buildContext, d *dag) bool {
	if ctx.opts.QueueOverride != "" {
		return false
	}
	if ctx.opts.Has(buildFlagBaseDefinition) {
		return ctx.opts.Has(buildFlagBaseQueueReadsValues)
	}
	if ctx.opts.Has(buildFlagDeferQueue) {
		return false
	}
	if d != nil && d.Queue != nil {
		own, err := buildQueue(ctx, d)
		return err == nil && cmnvalue.HasAnyReference(own)
	}
	return ctx.baseDAG != nil && cmnvalue.HasAnyReference(ctx.baseDAG.Queue)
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
		if name, _, ok := strings.Cut(param, "="); ok {
			add(name)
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
	if _, ok := extractParamsSchemaDeclaration(d.Params); ok {
		if ctx.opts.Has(buildFlagSkipSchemaValidation) {
			return buildLegacyParamPlan(extractSchemaValues(d.Params))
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
