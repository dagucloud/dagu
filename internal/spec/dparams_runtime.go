// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/jsonschema-go/jsonschema"
)

const maxInt64AsUint = ^uint64(0) >> 1
const maxIntValue = int(^uint(0) >> 1)
const maxSafeFloat64Integer = 1 << 53

// ResolveRuntimeParamsOptions controls how a DAG is reloaded for runtime param validation.
type ResolveRuntimeParamsOptions struct {
	BaseConfig             string
	WorkspaceBaseConfigDir string
	// DAGsDir is the DAGs directory whose skills directory the steps read.
	// Without it the steps take their skills from Skills.
	DAGsDir string
	// Skills are the skills that a load without DAGsDir takes. Nil means
	// the skills that the DAG holds.
	Skills []ir.SkillEntry
	// QueueOverride names the run's queue in place of the DAG's queue field:
	// see WithQueue.
	QueueOverride string
}

// QuoteRuntimeParams quotes persisted params so values containing spaces survive
// re-parsing when a DAG is rebuilt from status metadata.
func QuoteRuntimeParams(params []string, paramDefs []ir.ParamDef) []string {
	positionalKeys := positionalParamKeys(paramDefs)
	quoted := make([]string, len(params))
	for i, p := range params {
		if k, v, ok := strings.Cut(p, "="); ok {
			if _, isPositional := positionalKeys[k]; isPositional {
				quoted[i] = QuoteParamValue(v)
				continue
			}
			quoted[i] = k + "=" + QuoteParamValue(v)
		} else {
			quoted[i] = QuoteParamValue(p)
		}
	}
	return quoted
}

// QuoteParamValue quotes one value for the runtime param parser. The parser
// reads a backslash before a quote as an escaped quote, so a trailing backslash
// is spelled as a hex escape, which strconv.Unquote reads back.
func QuoteParamValue(value string) string {
	quoted := strconv.Quote(value)
	if strings.HasSuffix(value, `\`) {
		return strings.TrimSuffix(quoted, `\\"`) + `\x5c"`
	}
	return quoted
}

// ResolveRuntimeParams reloads a DAG from its source with runtime params applied.
// It is intended for entry points that need the same coercion and validation path
// as execution without duplicating loader setup.
func ResolveRuntimeParams(ctx context.Context, dag *ir.DAG, params any, opts ResolveRuntimeParamsOptions) (*ir.DAG, error) {
	if dag == nil {
		return nil, nil
	}

	loadOpts, err := runtimeParamLoadOptions(dag, params, opts)
	if err != nil {
		return nil, err
	}

	var resolved *ir.DAG
	switch {
	case dag.Location != "":
		resolved, err = Load(ctx, dag.Location, loadOpts...)
	case len(dag.YamlData) > 0:
		resolved, err = LoadYAML(ctx, dag.YamlData, loadOpts...)
	default:
		return nil, fmt.Errorf("DAG source is required to resolve runtime params")
	}
	if err != nil {
		return nil, err
	}
	resolved.SourceFile = dag.SourceFile
	KeepIdentityFile(resolved, dag)
	// Runtime params do not change whether the DAG takes new runs. A local
	// DAG reloaded from a copy of its own document would otherwise take a
	// disabling base config as its own.
	resolved.Disabled = dag.Disabled
	if dag.BaseConfigWorkspace != nil {
		resolved.BaseConfigWorkspace = dag.BaseConfigWorkspace
	}
	// Only the DAG's own file tells its workspace, not a copy of its text.
	if dag.Location == "" || dag.Location != dag.SourceFile {
		resolved.IdentityWorkspace = dag.IdentityWorkspace
	}
	return resolved, nil
}

// StartParams returns the params that start a run of dag, which was loaded with
// the run's params: those params as given, and the values that the load
// computed, so the run keeps the values that placed it.
func StartParams(dag *ir.DAG) string {
	return ParamsWith(dag, slices.DeleteFunc(slices.Clone(dag.Params), func(param string) bool {
		name, _, _ := strings.Cut(param, "=")
		return !slices.Contains(dag.EvaluatedParams, name)
	}))
}

// ParamsWith returns the params that dag was loaded with, as one text, and each
// of values, written name=value, whose param they do not set. A JSON payload
// stays one, as it was written, unless other entries came with it.
func ParamsWith(dag *ir.DAG, values []string) string {
	text := strings.Join(dag.GivenParams, " ")
	pairs, err := parseOverridePairs("", dag.GivenParams)
	if err != nil {
		return text // The load that reads the params reports the error.
	}
	added := make(map[string]any)
	for _, param := range values {
		name, value, _ := strings.Cut(param, "=")
		if !slices.ContainsFunc(pairs, func(pair paramPair) bool { return pair.Name == name }) {
			added[name] = value
		}
	}
	// Several entries were read one by one, so they are not one payload.
	single := len(dag.GivenParams) < 2
	if single && len(added) == 0 {
		return text
	}
	if payload := detectJSONParams(text); single && payload != "" {
		body, end := payload[:len(payload)-1], payload[len(payload)-1:]
		if strings.TrimSpace(body[1:]) != "" {
			body += ","
		}
		members := jsonParamText(added)
		if end == "}" {
			return body + strings.TrimPrefix(members, "{")
		}
		return body + members + end
	}
	// Quoted again, a malformed value cannot take in the one after it.
	parts := make([]string, 0, len(pairs)+len(added))
	for _, pair := range append(pairs, jsonObjectParams(added)...) {
		part := QuoteParamValue(pair.Value)
		if pair.Name != "" {
			part = pair.Name + "=" + part
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " ")
}

// ReusableValues returns, as name=value and in order, the values that an
// earlier run computed and that a run of dag which reuses it takes over. source
// is the definition of the earlier run and recorded are its params. dag is
// loaded with DeferAllParamEvals, so it names every param that is to compute.
//
// A param takes its value over when its definition is as it was and so are the
// values before it, which its eval may read. An eval that reads the run's dates
// or context is for its own run.
func ReusableValues(dag, source *ir.DAG, recorded []string) []string {
	now, then := evalDefinitions(dag), evalDefinitions(source)
	settled := dag.Params
	var values []string
	for _, param := range recorded {
		if len(settled) > 0 && settled[0] == param {
			settled = settled[1:]
			continue
		}
		name, _, _ := strings.Cut(param, "=")
		eval, _ := now[name]["eval"].(string)
		if !slices.Contains(dag.DeferredParams, name) || !reflect.DeepEqual(now[name], then[name]) ||
			cmnvalue.HasReferenceToNamespace(eval, "dates", "context") {
			break
		}
		values = append(values, param)
	}
	return values
}

// evalDefinitions returns, by name, the params of dag and its base config that
// have an eval, as written.
func evalDefinitions(dag *ir.DAG) map[string]map[string]any {
	if dag == nil {
		return nil
	}
	defs := make(map[string]map[string]any)
	base, _ := BaseConfigValues(dag.BaseConfigData)
	documents, _ := Documents(dag.YamlData)
	for _, document := range append([]map[string]any{base}, documents[:min(len(documents), 1)]...) {
		params, _ := document["params"].([]any)
		for _, param := range params {
			def, _ := param.(map[string]any)
			if name, ok := def["name"].(string); ok && def["eval"] != nil {
				defs[name] = def
			}
		}
	}
	return defs
}

// ReloadRuntimeSnapshot reloads a DAG from its captured source with runtime
// parameters and additional compiler options applied. Captured YAML is
// authoritative when available.
func ReloadRuntimeSnapshot(
	ctx context.Context,
	dag *ir.DAG,
	params any,
	opts ResolveRuntimeParamsOptions,
	additional ...LoadOption,
) (*ir.DAG, error) {
	if dag == nil {
		return nil, nil
	}

	loadOpts, err := runtimeParamLoadOptions(dag, params, opts)
	if err != nil {
		return nil, err
	}
	loadOpts = append(loadOpts, additional...)

	switch {
	case len(dag.YamlData) > 0:
		return LoadYAML(ctx, dag.YamlData, loadOpts...)
	case dag.Location != "":
		return Load(ctx, dag.Location, loadOpts...)
	case dag.SourceFile != "":
		return Load(ctx, dag.SourceFile, loadOpts...)
	default:
		return nil, fmt.Errorf("DAG source is required to reload runtime snapshot")
	}
}

func runtimeParamLoadOptions(dag *ir.DAG, params any, opts ResolveRuntimeParamsOptions) ([]LoadOption, error) {
	loadOpts := make([]LoadOption, 0, 3)

	switch value := params.(type) {
	case nil:
		loadOpts = append(loadOpts, WithParams(""))
	case string:
		loadOpts = append(loadOpts, WithParams(value))
	case []string:
		loadOpts = append(loadOpts, WithParams(QuoteRuntimeParams(value, dag.ParamDefs)))
	default:
		return nil, fmt.Errorf("invalid runtime params type %T", params)
	}

	if dag.Name != "" {
		loadOpts = append(loadOpts, WithName(dag.Name))
	}
	// A child copied to a temporary location keeps resolving relative paths,
	// such as a params schema, against the file it was authored in.
	if dag.SourceFile != "" {
		loadOpts = append(loadOpts, WithSourceFile(dag.SourceFile))
	}
	if opts.BaseConfig != "" {
		loadOpts = append(loadOpts, WithBaseConfig(opts.BaseConfig))
	}
	if opts.WorkspaceBaseConfigDir != "" {
		loadOpts = append(loadOpts, WithWorkspaceBaseConfigDir(opts.WorkspaceBaseConfigDir))
	}
	if opts.DAGsDir != "" {
		loadOpts = append(loadOpts, WithDAGsDir(opts.DAGsDir))
	} else {
		skills := opts.Skills
		if skills == nil {
			skills = ir.SkillEntries(dag)
		}
		loadOpts = append(loadOpts, WithSkills(skills))
	}
	if opts.QueueOverride != "" {
		loadOpts = append(loadOpts, WithQueue(opts.QueueOverride))
	}
	if len(dag.BaseConfigData) > 0 {
		loadOpts = append(loadOpts, WithBaseConfigContent(dag.BaseConfigData))
	}

	return loadOpts, nil
}

// positionalParamKeys returns the numbers of the unnamed params before the
// first named one. Only their values go back to the same params without a key:
// the number of a later one also counts the named params before it.
func positionalParamKeys(paramDefs []ir.ParamDef) map[string]struct{} {
	keys := make(map[string]struct{})
	for i, def := range paramDefs {
		if def.Name != "" {
			break
		}
		keys[strconv.Itoa(i+1)] = struct{}{}
	}
	return keys
}

func resolveLegacyRuntimePairs(plan *dagParamPlan, rawParams string, paramsList []string) ([]paramPair, error) {
	finalPairs := runtimePairsFromEntries(plan.entries)
	declaredNames := declaredRuntimeParamNames(plan.entries)

	if rawParams != "" {
		overridePairs, err := parseRuntimeLegacyOverrideInput(rawParams)
		if err != nil {
			return nil, ir.NewValidationError("params", rawParams, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
		}
		overridePairs, passThroughPairs := splitPassThroughOverridePairs(overridePairs, declaredNames, plan.inheritedNames)
		if err := plan.rejectUndeclaredParams(overridePairs); err != nil {
			return nil, err
		}
		overrideParams(&finalPairs, overridePairs)
		finalPairs = appendPassThroughPairs(finalPairs, passThroughPairs)
	}

	if len(paramsList) > 0 {
		overridePairs, err := parseRuntimeLegacyOverrideInput(paramsList)
		if err != nil {
			return nil, ir.NewValidationError("params", paramsList, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
		}
		overridePairs, passThroughPairs := splitPassThroughOverridePairs(overridePairs, declaredNames, plan.inheritedNames)
		if err := plan.rejectUndeclaredParams(overridePairs); err != nil {
			return nil, err
		}
		overrideParams(&finalPairs, overridePairs)
		finalPairs = appendPassThroughPairs(finalPairs, passThroughPairs)
	}

	return finalPairs, nil
}

func parseRuntimeLegacyOverrideInput(value any) ([]paramPair, error) {
	var (
		pairs []paramPair
		envs  []string
	)
	if err := parseParams(value, &pairs, &envs); err != nil {
		return nil, err
	}
	return pairs, nil
}

func resolveLegacyEntries(ctx buildContext, plan *dagParamPlan, rawParams string, paramsList []string, metadataMode bool) ([]dagParamEntry, error) {
	overridePairs, err := parseOverridePairs(rawParams, paramsList)
	if err != nil {
		return nil, err
	}
	overridePairs, passThroughPairs := splitPassThroughOverridePairs(overridePairs, declaredRuntimeParamNamesForPlan(plan), plan.inheritedNames)
	if err := plan.rejectUndeclaredParams(overridePairs); err != nil {
		return nil, err
	}

	entries, overridden, err := applyOverridePairsTracked(plan.entries, overridePairs)
	if err != nil {
		return nil, err
	}

	// The env resolves after the params, so an eval reads the process env and
	// the params before it, and none of the env that a process before this one
	// resolved for the run.
	scope := cmnvalue.NewEnvScope(nil, true)
	params := make(cmnvalue.Values)
	paramDeclarations := paramDeclarationsForPlan(plan)
	waiting := false
	for i := range entries {
		if i < len(plan.entries) {
			if !overridden[i] && waitsForRun(ctx, plan.entries[i].Eval, waiting) {
				waiting = true
				entries[i].Value, entries[i].HasValue, entries[i].Deferred = "", false, true
				continue
			}
			if err := resolveLegacyEntry(ctx, &entries[i], plan.entries[i], overridden[i], &scope, params, paramDeclarations, i); err != nil {
				return nil, err
			}
			continue
		}
		addEntryToParamScope(&scope, entries[i], i)
		addEntryToParamValues(params, entries[i])
	}

	if plan.schema == nil {
		return appendPassThroughEntries(entries, passThroughPairs), nil
	}

	// A param that waits for the run is neither required nor defaulted now:
	// its eval decides its value when the run starts.
	schema := plan.schema
	if waiting {
		deferred, _ := evalParamNames(entries)
		schema, err = withoutRequired(plan.schema, deferred)
		if err != nil {
			return nil, err
		}
	}
	entries, err = validateSchemaBackedEntries(entries, schema, plan.schemaProperties, plan.schemaOrder, metadataMode, false)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if entries[i].Deferred {
			entries[i].Value, entries[i].HasValue = "", false
		}
	}

	return appendPassThroughEntries(entries, passThroughPairs), nil
}

// withoutRequired returns schema with names left out of its required list.
func withoutRequired(schema *jsonschema.Resolved, names []string) (*jsonschema.Resolved, error) {
	required := schema.Schema().Required
	kept := slices.DeleteFunc(slices.Clone(required), func(name string) bool {
		return slices.Contains(names, name)
	})
	if len(kept) == len(required) {
		return schema, nil
	}
	clone := schema.Schema().CloneSchemas()
	clone.Required = kept
	// The defaults were checked when schema resolved. Checking them again
	// would compare float64 defaults with exact enum members.
	resolved, err := clone.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("failed to prepare parameter schema: %w", err)
	}
	return resolved, nil
}

func parseOverridePairs(rawParams string, paramsList []string) ([]paramPair, error) {
	noEvalCtx := buildContext{opts: buildOpts{Flags: buildFlagNoEval}}
	var pairs []paramPair
	if rawParams != "" {
		parsed, err := parseParamValue(noEvalCtx, rawParams)
		if err != nil {
			return nil, ir.NewValidationError("params", rawParams, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
		}
		pairs = append(pairs, parsed...)
	}
	if len(paramsList) > 0 {
		parsed, err := parseParamValue(noEvalCtx, paramsList)
		if err != nil {
			return nil, ir.NewValidationError("params", paramsList, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
		}
		pairs = append(pairs, parsed...)
	}
	return pairs, nil
}

func applyOverridePairsTracked(entries []dagParamEntry, override []paramPair) ([]dagParamEntry, []bool, error) {
	result := cloneParamEntries(entries)
	overridden := make([]bool, len(result))
	positionalIndex := 0
	var numbered []paramPair

	for _, pair := range override {
		if pair.Name == "" {
			if len(entries) == 0 {
				result = append(result, dagParamEntry{Value: pair.Value, HasValue: true})
				overridden = append(overridden, true)
				continue
			}
			if positionalIndex >= len(entries) {
				return nil, nil, fmt.Errorf("too many positional params: expected at most %d, got %d", len(entries), positionalIndex+1)
			}
			result[positionalIndex].Value = pair.Value
			result[positionalIndex].HasValue = true
			overridden[positionalIndex] = true
			positionalIndex++
			continue
		}

		found := false
		for i := range result {
			if result[i].Name != pair.Name {
				continue
			}
			result[i].Value = pair.Value
			result[i].HasValue = true
			overridden[i] = true
			found = true
			break
		}
		switch {
		case found:
		case isPositionalName(pair.Name):
			numbered = append(numbered, pair)
		default:
			result = append(result, dagParamEntry{Name: pair.Name, Value: pair.Value, HasValue: true})
			overridden = append(overridden, true)
		}
	}

	// The number of an unnamed param depends on which params before it have a
	// value, so the named values come first.
	names := runtimeParamNames(result)
	for _, pair := range numbered {
		if i := slices.Index(names, pair.Name); i >= 0 {
			result[i].Value, result[i].HasValue = pair.Value, true
			overridden[i] = true
			continue
		}
		result = append(result, dagParamEntry{Name: pair.Name, Value: pair.Value, HasValue: true})
		overridden = append(overridden, true)
	}

	return result, overridden, nil
}

// rejectUndeclaredParams rejects the named overrides that a run of the DAG
// cannot pass. A param becomes an environment variable of every step, so a
// caller sets only the names the DAG chose to take.
func (p *dagParamPlan) rejectUndeclaredParams(overrides []paramPair) error {
	var unknown []string
	for _, pair := range overrides {
		if pair.Name != "" && !isPositionalName(pair.Name) && !p.acceptsParam(pair.Name) {
			unknown = append(unknown, pair.Name)
		}
	}
	if len(unknown) == 0 {
		return nil
	}

	var accepted []string
	if p.kind == dagParamKindLegacy {
		accepted = slices.Collect(maps.Keys(legacyParamNames(p.entries)))
	} else {
		accepted = slices.Collect(maps.Keys(p.schemaNames))
	}
	if len(accepted) == 0 {
		return fmt.Errorf("unknown parameter(s): %s; the DAG declares no named parameters", quotedNames(unknown))
	}
	sort.Strings(accepted)
	return fmt.Errorf(
		"unknown parameter(s): %s; accepted parameters are: %s",
		quotedNames(unknown),
		strings.Join(accepted, ", "),
	)
}

// legacyParamNames returns the names a legacy params list declares: its
// named entries and its bare words, as `params: [TARGET]` declares a param
// named TARGET without a default.
func legacyParamNames(entries []dagParamEntry) map[string]struct{} {
	names := make(map[string]struct{})
	for _, e := range entries {
		switch {
		case e.Name != "" && !isPositionalName(e.Name):
			names[e.Name] = struct{}{}
		case isParamReferenceName(e.Value):
			names[e.Value] = struct{}{}
		}
	}
	return names
}

// acceptsParam reports whether a run of the DAG can pass the named param: a
// name the DAG or its base config declares, an internal runtime param, or a
// name a params schema admits through patternProperties or
// additionalProperties. A plan that cannot list the declared names accepts
// every name.
func (p *dagParamPlan) acceptsParam(name string) bool {
	if p.namesUnknown || isInternalRuntimeParam(name) || isDeclaredRuntimeParam(p.inheritedNames, name) {
		return true
	}
	if p.kind == dagParamKindLegacy {
		_, declared := legacyParamNames(p.entries)[name]
		return declared
	}
	_, declared := p.schemaNames[name]
	return declared || p.schemaOpen || p.schemaPatternAllows(name)
}

// closedParamNames returns the names that the DAG and its base config declare,
// sorted, when acceptsParam reports no other name but the internal runtime
// params. It returns nil when the DAG declares no named param, and when an
// external schema, which is read again as a run starts, decides the names.
func (p *dagParamPlan) closedParamNames() []string {
	if p.kind == dagParamKindExternalSchema || p.namesUnknown || p.schemaOpen || len(p.schemaPatterns) > 0 {
		return nil
	}
	var names []string
	if p.kind == dagParamKindLegacy {
		names = sortedKeys(legacyParamNames(p.entries))
	} else {
		names = sortedKeys(p.schemaNames)
	}
	if len(names) == 0 {
		return nil
	}
	names = append(names, sortedKeys(p.inheritedNames)...)
	slices.Sort(names)
	return names
}

// schemaPatternAllows reports whether a patternProperties entry of the schema
// may allow the named param. A pattern Go cannot compile allows it.
func (p *dagParamPlan) schemaPatternAllows(name string) bool {
	for _, pattern := range p.schemaPatterns {
		re, err := regexp.Compile(pattern)
		if err != nil || re.MatchString(name) {
			return true
		}
	}
	return false
}

// splitPassThroughOverridePairs separates the overrides that skip the DAG's
// own param validation: internal runtime params the DAG does not declare, and
// params inherited from the base config.
func splitPassThroughOverridePairs(pairs []paramPair, declaredNames, inheritedNames map[string]struct{}) (userPairs []paramPair, passThroughPairs []paramPair) {
	for _, pair := range pairs {
		if isDeclaredRuntimeParam(inheritedNames, pair.Name) ||
			(isInternalRuntimeParam(pair.Name) && !isDeclaredRuntimeParam(declaredNames, pair.Name)) {
			passThroughPairs = append(passThroughPairs, pair)
			continue
		}
		userPairs = append(userPairs, pair)
	}
	return userPairs, passThroughPairs
}

func appendPassThroughEntries(entries []dagParamEntry, passThroughPairs []paramPair) []dagParamEntry {
	if len(passThroughPairs) == 0 {
		return entries
	}

	normalizedPassThroughPairs := appendPassThroughPairs(nil, passThroughPairs)
	result := make([]dagParamEntry, 0, len(entries)+len(normalizedPassThroughPairs))
	result = append(result, entries...)
	for _, pair := range normalizedPassThroughPairs {
		result = append(result, dagParamEntry{
			Name:     pair.Name,
			Value:    pair.Value,
			HasValue: true,
		})
	}
	return result
}

func appendPassThroughPairs(existing []paramPair, passThroughPairs []paramPair) []paramPair {
	if len(passThroughPairs) == 0 {
		return existing
	}

	result := append([]paramPair(nil), existing...)
	indexByName := make(map[string]int, len(result))
	for i, pair := range result {
		if pair.Name == "" {
			continue
		}
		indexByName[pair.Name] = i
	}

	for _, pair := range passThroughPairs {
		if pair.Name == "" {
			result = append(result, pair)
			continue
		}
		if idx, ok := indexByName[pair.Name]; ok {
			result[idx].Value = pair.Value
			continue
		}
		indexByName[pair.Name] = len(result)
		result = append(result, pair)
	}

	return result
}

func declaredRuntimeParamNames(entries []dagParamEntry) map[string]struct{} {
	if len(entries) == 0 {
		return nil
	}

	names := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.Name == "" {
			continue
		}
		names[entry.Name] = struct{}{}
	}
	if len(names) == 0 {
		return nil
	}
	return names
}

func declaredRuntimeParamNamesForPlan(plan *dagParamPlan) map[string]struct{} {
	if len(plan.schemaProperties) == 0 {
		return declaredRuntimeParamNames(plan.entries)
	}

	names := make(map[string]struct{}, len(plan.schemaProperties))
	for name := range plan.schemaProperties {
		names[name] = struct{}{}
	}
	return names
}

func isDeclaredRuntimeParam(declaredNames map[string]struct{}, name string) bool {
	if len(declaredNames) == 0 {
		return false
	}
	_, ok := declaredNames[name]
	return ok
}

func isInternalRuntimeParam(name string) bool {
	switch name {
	case "WEBHOOK_PAYLOAD":
		return true
	case "WEBHOOK_HEADERS":
		return true
	case ir.WatchFileParam, ir.WatchNameParam:
		return true
	default:
		return false
	}
}

func runtimePairsFromEntries(entries []dagParamEntry) []paramPair {
	names := runtimeParamNames(entries)
	pairs := make([]paramPair, 0, len(entries))
	for i, entry := range entries {
		if entry.HasValue {
			pairs = append(pairs, paramPair{Name: names[i], Value: entry.Value})
		}
	}
	return pairs
}

// runtimeParamNames returns the name that each entry has in a run, and "" for
// an entry that gets no value. An unnamed entry is named by its number among
// those with a value, which counts an eval that has yet to run.
func runtimeParamNames(entries []dagParamEntry) []string {
	names := make([]string, len(entries))
	number := 0
	for i, entry := range entries {
		if !entry.HasValue && strings.TrimSpace(entry.Eval) == "" {
			continue
		}
		number++
		names[i] = entry.Name
		if entry.Name == "" {
			names[i] = strconv.Itoa(number)
		}
	}
	return names
}

// waitsForRun reports whether a param's eval waits for the run, which loads
// its DAG with the run's values. A load that needs the params to place the run
// evaluates what it can before: an eval that reads no dates or context and
// follows none that waits.
func waitsForRun(ctx buildContext, eval string, afterWaiting bool) bool {
	if strings.TrimSpace(eval) == "" || ctx.opts.Has(buildFlagNoEval) || ctx.opts.Has(buildFlagRunValues) {
		return false
	}
	return afterWaiting || !ctx.opts.Has(buildFlagEvalPlacement) ||
		cmnvalue.HasReferenceToNamespace(eval, "dates", "context")
}

func resolveLegacyEntry(
	ctx buildContext,
	entry *dagParamEntry,
	base dagParamEntry,
	overridden bool,
	scope **cmnvalue.EnvScope,
	params cmnvalue.Values,
	paramDeclarations cmnvalue.Values,
	index int,
) error {
	if overridden || strings.TrimSpace(base.Eval) == "" || ctx.opts.Has(buildFlagNoEval) {
		addEntryToParamScope(scope, *entry, index)
		addEntryToParamValues(params, *entry)
		return nil
	}

	entry.Evaluated = true
	evalCtx := ctx.ctx
	if evalCtx == nil {
		evalCtx = context.Background()
	}
	consts := cmnvalue.Values(inheritedConsts(ctx))
	var runtimeScope cmnvalue.RuntimeScope
	if *scope != nil {
		runtimeScope.Env = *scope
	}
	runtimeScope.Consts = consts
	runtimeScope.Params = params
	staticScope := cmnvalue.StaticScope{Consts: consts, Params: paramDeclarations}
	if ctx.opts.Has(buildFlagRunValues) {
		runtimeScope.Dates = ctx.opts.RunDates
		runtimeScope.BuiltinContext = ctx.opts.RunContext
		staticScope.Dates = ctx.opts.RunDates
	}
	fieldPath := fmt.Sprintf("params[%d].eval", index)
	reportNamespaceUnavailableStepOutputReferences(ctx.valueReferenceNotices, fieldPath, base.Eval)
	resolver := cmnvalue.NewResolver(
		staticScope,
		runtimeScope,
		cmnvalue.WithValueReferenceNotices(buildNoticeSink(ctx.valueReferenceNotices, nil)),
	)
	value, err := resolver.String(evalCtx, base.Eval, cmnvalue.DynamicParamEvalField(fieldPath))
	if err != nil {
		if base.HasValue {
			entry.Value = base.Value
			entry.HasValue = true
			addEntryToParamScope(scope, *entry, index)
			addEntryToParamValues(params, *entry)
			return nil
		}
		return ir.NewValidationError(
			"params",
			base.Eval,
			fmt.Errorf("%w: parameter %q eval failed: %v", ErrInvalidParamValue, paramScopeName(base, index), err),
		)
	}

	entry.Value = value
	entry.HasValue = true
	addEntryToParamScope(scope, *entry, index)
	addEntryToParamValues(params, *entry)
	return nil
}

func addEntryToParamScope(scope **cmnvalue.EnvScope, entry dagParamEntry, index int) {
	if scope == nil || *scope == nil || !entry.HasValue {
		return
	}
	name := paramScopeName(entry, index)
	if name == "" {
		return
	}
	*scope = (*scope).WithEntry(name, entry.Value, cmnvalue.EnvSourceParam)
}

func addEntryToParamValues(params cmnvalue.Values, entry dagParamEntry) {
	if params == nil || !entry.HasValue {
		return
	}
	name := strings.TrimSpace(entry.Name)
	if !isParamReferenceName(name) {
		return
	}
	params[name] = entry.Value
}

func paramScopeName(entry dagParamEntry, index int) string {
	if entry.Name != "" {
		return entry.Name
	}
	return strconv.Itoa(index + 1)
}

func normalizeTypedParamValue(value any, paramType string) (any, error) {
	switch paramType {
	case ir.ParamDefTypeString:
		if value == nil {
			return "", nil
		}
		return cmnvalue.FormatScalar(value), nil

	case ir.ParamDefTypeInteger:
		switch v := value.(type) {
		case string:
			return coerceStringToType(v, paramType)
		default:
			number, err := toInt64(value)
			if err != nil {
				return nil, err
			}
			return number, nil
		}

	case ir.ParamDefTypeNumber:
		switch v := value.(type) {
		case string:
			return coerceStringToType(v, paramType)
		default:
			number, err := toFloat64(value)
			if err != nil {
				return nil, err
			}
			return number, nil
		}

	case ir.ParamDefTypeBoolean:
		switch v := value.(type) {
		case string:
			return coerceStringToType(v, paramType)
		case bool:
			return v, nil
		default:
			return nil, fmt.Errorf("expected a boolean")
		}

	default:
		return nil, fmt.Errorf("unsupported type %q", paramType)
	}
}

func coerceStringToType(value, paramType string) (any, error) {
	switch paramType {
	case ir.ParamDefTypeString:
		return value, nil

	case ir.ParamDefTypeInteger:
		number, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("cannot coerce %q to integer", value)
		}
		return number, nil

	case ir.ParamDefTypeNumber:
		number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			return nil, fmt.Errorf("cannot coerce %q to number", value)
		}
		return number, nil

	case ir.ParamDefTypeBoolean:
		switch {
		case strings.EqualFold(value, "true"):
			return true, nil
		case strings.EqualFold(value, "false"):
			return false, nil
		default:
			return nil, fmt.Errorf("cannot coerce %q to boolean", value)
		}

	default:
		return nil, fmt.Errorf("unsupported type %q", paramType)
	}
}

func toFloat64(value any) (float64, error) {
	switch v := value.(type) {
	case float64:
		return v, nil
	case float32:
		return float64(v), nil
	case int:
		return signedIntToFloat64(int64(v))
	case int8:
		return signedIntToFloat64(int64(v))
	case int16:
		return signedIntToFloat64(int64(v))
	case int32:
		return signedIntToFloat64(int64(v))
	case int64:
		return signedIntToFloat64(v)
	case uint:
		return unsignedIntToFloat64(uint64(v))
	case uint8:
		return unsignedIntToFloat64(uint64(v))
	case uint16:
		return unsignedIntToFloat64(uint64(v))
	case uint32:
		return unsignedIntToFloat64(uint64(v))
	case uint64:
		return unsignedIntToFloat64(v)
	default:
		return 0, fmt.Errorf("got %T", value)
	}
}

func signedIntToFloat64(value int64) (float64, error) {
	if value < -maxSafeFloat64Integer || value > maxSafeFloat64Integer {
		return 0, fmt.Errorf("integer exceeds float64 safe range")
	}
	return float64(value), nil
}

func unsignedIntToFloat64(value uint64) (float64, error) {
	if value > maxSafeFloat64Integer {
		return 0, fmt.Errorf("integer exceeds float64 safe range")
	}
	return float64(value), nil
}

func toInt(value any) (int, error) {
	number, err := toInt64(value)
	if err != nil {
		return 0, err
	}
	if number < -int64(maxIntValue)-1 || number > int64(maxIntValue) {
		return 0, fmt.Errorf("integer overflow")
	}
	return int(number), nil
}

func toInt64(value any) (int64, error) {
	switch v := value.(type) {
	case int:
		return int64(v), nil
	case int8:
		return int64(v), nil
	case int16:
		return int64(v), nil
	case int32:
		return int64(v), nil
	case int64:
		return v, nil
	case uint:
		return int64FromUint64(uint64(v))
	case uint8:
		return int64(v), nil
	case uint16:
		return int64(v), nil
	case uint32:
		return int64(v), nil
	case uint64:
		return int64FromUint64(v)
	case float32:
		if float32(int64(v)) != v {
			return 0, fmt.Errorf("expected an integer")
		}
		return int64(v), nil
	case float64:
		if float64(int64(v)) != v {
			return 0, fmt.Errorf("expected an integer")
		}
		return int64(v), nil
	default:
		return 0, fmt.Errorf("got %T", value)
	}
}

func int64FromUint64(value uint64) (int64, error) {
	if value > maxInt64AsUint {
		return 0, fmt.Errorf("integer overflow")
	}
	return int64(value), nil
}

func cloneParamEntries(entries []dagParamEntry) []dagParamEntry {
	if len(entries) == 0 {
		return nil
	}
	cloned := make([]dagParamEntry, len(entries))
	copy(cloned, entries)
	return cloned
}

func cloneParamDefs(defs []ir.ParamDef) []ir.ParamDef {
	if len(defs) == 0 {
		return nil
	}
	cloned := make([]ir.ParamDef, len(defs))
	copy(cloned, defs)
	for i := range cloned {
		if len(cloned[i].Enum) > 0 {
			cloned[i].Enum = append([]any(nil), cloned[i].Enum...)
		}
	}
	return cloned
}

func containsTypedValue(values []any, target any) bool {
	for _, item := range values {
		if reflect.DeepEqual(item, target) {
			return true
		}
	}
	return false
}
