// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"encoding/json"
	"fmt"
	"sort"
)

// maxAgentSchemaBytes is the size limit of an output_schema as one line of JSON.
// The schema goes to the command line of a CLI agent as one argument.
const maxAgentSchemaBytes = 100000

// validateAgentOutputSchema checks that an output_schema is closed, as an
// agent.run step needs. The error names the path of the schema node.
//
// The rules are: type object with properties, additionalProperties false in
// each object schema, each name of required in properties, no property named
// tool_calls at the top level, each top-level property named as an output,
// no patternProperties or reference at the top level, and at most
// maxAgentSchemaBytes bytes.
func validateAgentOutputSchema(schema map[string]any) error {
	data, err := json.Marshal(schema)
	if err != nil {
		return fmt.Errorf("output_schema cannot be encoded as JSON")
	}
	if len(data) > maxAgentSchemaBytes {
		return fmt.Errorf("output_schema is %d bytes as one line of JSON, above the limit of %d bytes",
			len(data), maxAgentSchemaBytes)
	}
	if schema["type"] != "object" {
		return fmt.Errorf("output_schema must declare type: object")
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return fmt.Errorf("output_schema must have properties, a map of property names to schemas")
	}
	if _, clash := properties["tool_calls"]; clash {
		return fmt.Errorf("output_schema must not have a property named tool_calls; the step publishes it")
	}
	// Each top-level property is an output that a later step reads by name.
	for _, name := range sortedKeys(properties) {
		if !declaredOutputNamePattern.MatchString(name) {
			return fmt.Errorf("output_schema property %q must match %s, so that ${steps.<id>.outputs.<name>} can read it",
				name, declaredOutputNamePattern)
		}
	}
	// A pattern names no output, and a reference makes another schema the
	// top level, which draft 07 reads in place of these properties.
	for _, keyword := range []string{"patternProperties", "$ref", "$dynamicRef", "$recursiveRef"} {
		if _, ok := schema[keyword]; ok {
			return fmt.Errorf("output_schema must not have %s at the top level; each output is a named property of the top level", keyword)
		}
	}
	if err := validateClosedSchemaNode(schema, "output_schema"); err != nil {
		return err
	}
	// The error of the resolver can quote the schema, so it is not shown.
	if _, err := resolveSchemaData(data); err != nil {
		return fmt.Errorf("output_schema is not a valid JSON Schema: check each $ref, the type of each keyword and each default")
	}
	return nil
}

// validateClosedSchemaNode walks a schema node and the schemas below it, under
// every keyword that the validator applies, those of draft 2020-12 included.
func validateClosedSchemaNode(node map[string]any, path string) error {
	if isObjectSchema(node) {
		if additional, ok := node["additionalProperties"].(bool); !ok || additional {
			return fmt.Errorf("%s is an object schema and must set additionalProperties: false", path)
		}
		properties, _ := node["properties"].(map[string]any)
		required, _ := node["required"].([]any)
		for i, item := range required {
			name, ok := item.(string)
			if !ok {
				return fmt.Errorf("%s.required[%d] must be a property name", path, i)
			}
			if _, listed := properties[name]; !listed {
				return fmt.Errorf("%s.required[%d] names a property that is not listed under properties", path, i)
			}
		}
	}

	// Keywords whose value is a map from a name to a schema.
	for _, keyword := range []string{"properties", "patternProperties", "definitions", "$defs", "dependencies", "dependentSchemas"} {
		children, ok := node[keyword].(map[string]any)
		if !ok {
			continue
		}
		names := make([]string, 0, len(children))
		for name := range children {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if child, ok := children[name].(map[string]any); ok {
				if err := validateClosedSchemaNode(child, path+"."+keyword+"."+name); err != nil {
					return err
				}
			}
		}
	}
	// Keywords whose value is one schema or a list of schemas.
	for _, keyword := range []string{"items", "prefixItems", "additionalItems", "unevaluatedItems", "contains", "not", "if", "then", "else",
		"propertyNames", "unevaluatedProperties", "contentSchema", "anyOf", "allOf", "oneOf"} {
		switch child := node[keyword].(type) {
		case map[string]any:
			if err := validateClosedSchemaNode(child, path+"."+keyword); err != nil {
				return err
			}
		case []any:
			for i, item := range child {
				if sub, ok := item.(map[string]any); ok {
					if err := validateClosedSchemaNode(sub, fmt.Sprintf("%s.%s[%d]", path, keyword, i)); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// objectSchemaKeywords lists the keywords of draft 07 and draft 2020-12 that
// admit properties of an object. Keywords that only restrict an object, such
// as required, do not make a node an object schema.
var objectSchemaKeywords = []string{
	"properties", "additionalProperties", "patternProperties", "unevaluatedProperties",
}

// isObjectSchema reports whether a schema node describes an object: it types
// the value as object, or it has a keyword that admits properties.
func isObjectSchema(node map[string]any) bool {
	switch typed := node["type"].(type) {
	case string:
		if typed == "object" {
			return true
		}
	case []any:
		for _, item := range typed {
			if item == "object" {
				return true
			}
		}
	}
	for _, keyword := range objectSchemaKeywords {
		if _, ok := node[keyword]; ok {
			return true
		}
	}
	return false
}
