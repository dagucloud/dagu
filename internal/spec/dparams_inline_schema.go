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
		schemaPatterns:   schemaPatternKeys(root),
		schemaOpen:       schemaAdmitsAdditionalProperties(root),
		namesUnknown:     schemaComposesProperties(root),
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

// schemaAdmitsAdditionalProperties reports whether a params schema sets
// additionalProperties to admit names beyond its properties. A schema that
// leaves it out admits none, so a run passes only the params it declares.
func schemaAdmitsAdditionalProperties(root *jsonschema.Schema) bool {
	if root == nil || root.AdditionalProperties == nil {
		return false
	}
	ap := root.AdditionalProperties
	return ap.Not == nil || !isEmptySchema(ap.Not)
}

// schemaComposesProperties reports whether a params schema can declare
// properties outside its root properties, through $ref or a composition
// keyword.
func schemaComposesProperties(root *jsonschema.Schema) bool {
	return root != nil && (root.Ref != "" || root.DynamicRef != "" ||
		len(root.AllOf) > 0 || len(root.AnyOf) > 0 || len(root.OneOf) > 0 ||
		root.If != nil || len(root.DependentSchemas) > 0)
}

func schemaPatternKeys(root *jsonschema.Schema) []string {
	if root == nil {
		return nil
	}
	return slices.Collect(maps.Keys(root.PatternProperties))
}

func isEmptySchema(s *jsonschema.Schema) bool {
	return s != nil && reflect.ValueOf(*s).IsZero()
}
