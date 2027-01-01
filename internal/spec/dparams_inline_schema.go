// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/jsonschema-go/jsonschema"
)

type inlineJSONSchemaClassification struct {
	valid               bool
	propertiesPresent   bool
	malformedProperties any
}

// isInlineJSONSchema returns true when params is a top-level JSON Schema object
// using the canonical object form. This keeps legacy params maps compatible.
func isInlineJSONSchema(input any) bool {
	return classifyInlineJSONSchema(input).valid
}

func classifyInlineJSONSchema(input any) inlineJSONSchemaClassification {
	m, ok := input.(map[string]any)
	if !ok {
		return inlineJSONSchemaClassification{}
	}
	// External schema format takes precedence.
	if _, ok := extractParamsSchemaDeclaration(input); ok {
		return inlineJSONSchemaClassification{}
	}
	typeName, ok := m["type"].(string)
	if !ok || strings.TrimSpace(typeName) != "object" {
		return inlineJSONSchemaClassification{}
	}
	props, ok := m["properties"]
	if !ok {
		return inlineJSONSchemaClassification{}
	}

	if _, ok := props.(map[string]any); ok {
		return inlineJSONSchemaClassification{
			valid:             true,
			propertiesPresent: true,
		}
	}

	return inlineJSONSchemaClassification{
		propertiesPresent:   true,
		malformedProperties: props,
	}
}

func malformedInlineJSONSchemaShapeError(input any) error {
	classification := classifyInlineJSONSchema(input)
	if !classification.propertiesPresent || classification.valid {
		return nil
	}

	return ir.NewValidationError(
		"params",
		classification.malformedProperties,
		fmt.Errorf("inline JSON Schema properties must be an object keyed by parameter name"),
	)
}

func buildInlineSchemaParamPlan(input any, skipValidation bool) (*dagParamPlan, error) {
	root, resolved, err := parseInlineSchema(input, !skipValidation)
	if err != nil {
		return nil, err
	}

	schemaOrder := topLevelSchemaOrder(root)
	schemaProperties := map[string]*jsonschema.Schema{}
	if root != nil {
		maps.Copy(schemaProperties, root.Properties)
	}

	typedDefaults := explicitInlineSchemaDefaults(root)
	if !skipValidation {
		typedDefaults, err = validateSchemaMap(typedDefaults, resolved, true)
		if err != nil {
			return nil, err
		}
	}

	plan := &dagParamPlan{
		kind:             dagParamKindInlineSchema,
		schema:           resolved,
		schemaOrder:      schemaOrder,
		schemaProperties: schemaProperties,
		schemaNames:      schemaParamNames(root),
		schemaPatterns:   schemaPatternKeys(root),
		schemaOpen:       schemaAdmitsOtherNames(root),
		entries:          entriesFromTypedMap(typedDefaults, schemaOrder),
	}

	if paramDefs, ok := deriveExternalSchemaParamDefs(root, typedDefaults); ok {
		plan.paramDefs = paramDefs
	}

	return plan, nil
}

func parseInlineSchema(input any, validate bool) (*jsonschema.Schema, *jsonschema.Resolved, error) {
	m, ok := input.(map[string]any)
	if !ok {
		return nil, nil, ir.NewValidationError("params", input, fmt.Errorf("%w: expected an object for inline JSON Schema", ErrInvalidParamValue))
	}

	stripped := make(map[string]any, len(m))
	maps.Copy(stripped, m)
	delete(stripped, "readOnly")
	delete(stripped, "readonly")

	raw, err := json.Marshal(stripped)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshal inline param schema: %w", err)
	}

	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, nil, fmt.Errorf("failed to parse inline param schema: %w", err)
	}
	if !validate {
		keepExactEnums(&schema, raw)
		return &schema, nil, nil
	}

	resolved, err := schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to resolve inline param schema: %w", err)
	}
	keepExactEnums(resolved.Schema(), raw)
	return resolved.Schema(), resolved, nil
}

func explicitInlineSchemaDefaults(root *jsonschema.Schema) map[string]any {
	if root == nil || len(root.Properties) == 0 {
		return map[string]any{}
	}

	defaults := make(map[string]any, len(root.Properties))
	for name, property := range root.Properties {
		if property == nil || len(property.Default) == 0 {
			continue
		}
		if _, ok := schemaScalarType(property); !ok {
			continue
		}
		value, ok := decodeDefault(property)
		if !ok {
			continue
		}
		defaults[name] = value
	}
	return defaults
}

func resolveInlineSchemaEntries(plan *dagParamPlan, rawParams string, paramsList []string) ([]dagParamEntry, error) {
	if plan.schema != nil {
		return resolveExternalSchemaEntries(plan, rawParams, paramsList)
	}
	return resolveInlineSchemaEntriesNoValidation(plan, rawParams, paramsList)
}

func resolveInlineSchemaEntriesNoValidation(plan *dagParamPlan, rawParams string, paramsList []string) ([]dagParamEntry, error) {
	overridePairs, err := parseOverridePairs(rawParams, paramsList)
	if err != nil {
		return nil, err
	}
	overridePairs, passThroughPairs := splitPassThroughOverridePairs(overridePairs, declaredRuntimeParamNamesForPlan(plan), plan.inheritedNames)

	values := make(map[string]any, len(plan.entries)+len(overridePairs))
	for _, entry := range plan.entries {
		if !entry.HasValue || entry.Name == "" {
			continue
		}
		values[entry.Name] = entry.Value
	}

	for _, pair := range overridePairs {
		if pair.Name == "" {
			return nil, fmt.Errorf("positional parameters are not supported for schema-backed params")
		}
	}
	if err := plan.rejectUndeclaredParams(overridePairs); err != nil {
		return nil, err
	}
	for _, pair := range overridePairs {
		values[pair.Name] = pair.Value
	}

	return appendPassThroughEntries(entriesFromTypedMap(values, plan.schemaOrder), passThroughPairs), nil
}

// paramSchemas returns the schemas that can declare params of a params
// schema: root and those that it composes. A $ref brings in every definition
// of root, as it names one of them.
func paramSchemas(root *jsonschema.Schema) []*jsonschema.Schema {
	var schemas []*jsonschema.Schema
	add := func(parts ...*jsonschema.Schema) {
		for _, part := range parts {
			if part != nil && !slices.Contains(schemas, part) {
				schemas = append(schemas, part)
			}
		}
	}
	add(root)
	for i := 0; i < len(schemas); i++ {
		s := schemas[i]
		add(s.AllOf...)
		add(s.AnyOf...)
		add(s.OneOf...)
		add(s.If, s.Then, s.Else)
		add(slices.Collect(maps.Values(s.DependentSchemas))...)
		add(slices.Collect(maps.Values(s.DependencySchemas))...)
		if s.Ref != "" || s.DynamicRef != "" {
			add(slices.Collect(maps.Values(root.Defs))...)
			add(slices.Collect(maps.Values(root.Definitions))...)
		}
	}
	return schemas
}

// schemaParamNames returns the names under the properties of the schemas
// that can declare params of root.
func schemaParamNames(root *jsonschema.Schema) map[string]struct{} {
	names := make(map[string]struct{})
	for _, s := range paramSchemas(root) {
		for name := range s.Properties {
			names[name] = struct{}{}
		}
	}
	return names
}

// schemaAdmitsOtherNames reports whether a params schema sets
// additionalProperties or unevaluatedProperties to admit names beyond its
// properties. A schema that leaves them out admits none, so a run passes only
// the params it declares.
func schemaAdmitsOtherNames(root *jsonschema.Schema) bool {
	return slices.ContainsFunc(paramSchemas(root), func(s *jsonschema.Schema) bool {
		return schemaAdmitsAdditionalProperties(s) || admitsSomeValue(s.UnevaluatedProperties)
	})
}

// schemaAdmitsAdditionalProperties reports whether a schema sets
// additionalProperties to admit names beyond its properties.
func schemaAdmitsAdditionalProperties(s *jsonschema.Schema) bool {
	return s != nil && admitsSomeValue(s.AdditionalProperties)
}

// admitsSomeValue reports whether s is set to anything but false.
func admitsSomeValue(s *jsonschema.Schema) bool {
	return s != nil && (s.Not == nil || !isEmptySchema(s.Not))
}

func schemaPatternKeys(root *jsonschema.Schema) []string {
	var patterns []string
	for _, s := range paramSchemas(root) {
		patterns = slices.AppendSeq(patterns, maps.Keys(s.PatternProperties))
	}
	return patterns
}

func isEmptySchema(s *jsonschema.Schema) bool {
	return s != nil && reflect.ValueOf(*s).IsZero()
}
