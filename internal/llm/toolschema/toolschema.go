// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package toolschema derives LLM function-calling parameter schemas from DAG
// parameter definitions.
package toolschema

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Param is a single tool parameter.
type Param struct {
	Name        string
	Type        string // "string", "integer", "number", "boolean", "array", "object"
	Default     any
	Description string
	Required    bool
	Enum        []any
	Minimum     *float64
	Maximum     *float64
	MinLength   *int
	MaxLength   *int
	Pattern     *string
}

// paramRegex matches "name" or "name=value" patterns in param strings.
var paramRegex = regexp.MustCompile(`(?s)^([a-zA-Z_][a-zA-Z0-9_]*)(?:=(.*))?$`)

// positionalNameRegex matches a positional default such as 1="CITY" whose
// value is a bare name.
var positionalNameRegex = regexp.MustCompile(`^[0-9]+="([a-zA-Z_][a-zA-Z0-9_]*)"$`)

// ForDAG returns the JSON Schema describing the parameters a DAG accepts when
// invoked as a tool. Rich parameter definitions take precedence over the
// positional default-params string.
func ForDAG(dag *ir.DAG) (map[string]any, error) {
	params, err := ParamsForDAG(dag)
	if err != nil {
		return nil, err
	}
	return Build(params), nil
}

// ParamsForDAG lists the parameters a DAG accepts, preferring its rich
// definitions and falling back to its default-params string.
func ParamsForDAG(dag *ir.DAG) ([]Param, error) {
	if dag == nil {
		return nil, nil
	}

	params := ParamsFromDefs(dag.ParamDefs)
	if len(params) == 0 {
		var err error
		params, err = ParseParams(dag.DefaultParams)
		if err != nil {
			return nil, err
		}
	}
	return params, nil
}

// ParamsFromDefs converts rich parameter definitions into tool parameters.
func ParamsFromDefs(defs []ir.ParamDef) []Param {
	if len(defs) == 0 {
		return nil
	}

	params := make([]Param, 0, len(defs))
	for _, def := range defs {
		if def.Name == "" {
			continue
		}
		param := Param{
			Name:        def.Name,
			Type:        def.Type,
			Required:    def.Required,
			Default:     def.Default,
			Description: def.Description,
			Enum:        def.Enum,
			Minimum:     def.Minimum,
			Maximum:     def.Maximum,
			MinLength:   def.MinLength,
			MaxLength:   def.MaxLength,
			Pattern:     def.Pattern,
		}
		if param.Type == "" {
			param.Type = "string"
		}
		params = append(params, param)
	}
	return params
}

// ParseParams parses a default-params string such as
// "param1 param2=default2 param3=10" into tool parameters. Parameters without a
// default are required. A positional default whose value is a bare name, such
// as 1="param1", also names a required parameter.
func ParseParams(defaultParams string) ([]Param, error) {
	if defaultParams == "" {
		return nil, nil
	}

	parts := SplitParams(defaultParams)
	params := make([]Param, 0, len(parts))

	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if positional := positionalNameRegex.FindStringSubmatch(part); positional != nil {
			part = positional[1]
		}

		match := paramRegex.FindStringSubmatch(part)
		if match == nil {
			continue
		}

		name := match[1]
		defaultValue := ""
		if len(match) > 2 {
			defaultValue = match[2]
		}

		param := Param{
			Name:     name,
			Required: defaultValue == "",
		}

		if defaultValue != "" {
			param.Default, param.Type = InferTypeFromDefault(defaultValue)
		} else {
			param.Type = "string"
		}

		params = append(params, param)
	}

	return params, nil
}

// SplitParams splits a param string on whitespace, respecting quotes. Inside
// double quotes, a backslash escapes the next character, as in Go's %q output.
func SplitParams(s string) []string {
	var parts []string
	var current strings.Builder
	inQuote := false
	quoteChar := rune(0)
	escaped := false

	for _, ch := range s {
		switch {
		case escaped:
			escaped = false
			current.WriteRune(ch)
		case ch == '\\' && quoteChar == '"':
			escaped = true
			current.WriteRune(ch)
		case (ch == '"' || ch == '\'') && !inQuote:
			inQuote = true
			quoteChar = ch
			current.WriteRune(ch)
		case ch == quoteChar && inQuote:
			inQuote = false
			quoteChar = 0
			current.WriteRune(ch)
		case unicode.IsSpace(ch) && !inQuote:
			if current.Len() > 0 {
				parts = append(parts, current.String())
				current.Reset()
			}
		default:
			current.WriteRune(ch)
		}
	}

	if current.Len() > 0 {
		parts = append(parts, current.String())
	}

	return parts
}

// InferTypeFromDefault infers a JSON Schema type from a default value literal,
// returning the decoded value alongside the type name.
func InferTypeFromDefault(value string) (any, string) {
	// Strip surrounding quotes. The length guard matters: a lone quote satisfies
	// both prefix and suffix, and slicing it would panic.
	if len(value) >= 2 && strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`) {
		// Default params built from parameter definitions are quoted with %q, so
		// decode Go escapes before the value reaches the model. A hand-written
		// value that is not a valid quoted literal keeps the outer-quote strip.
		if unquoted, err := strconv.Unquote(value); err == nil {
			return unquoted, "string"
		}
		return value[1 : len(value)-1], "string"
	}
	if len(value) >= 2 && strings.HasPrefix(value, `'`) && strings.HasSuffix(value, `'`) {
		return value[1 : len(value)-1], "string"
	}

	if i, err := strconv.ParseInt(value, 10, 64); err == nil {
		return i, "integer"
	}

	if f, err := strconv.ParseFloat(value, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return f, "number"
	}

	if value == "true" {
		return true, "boolean"
	}
	if value == "false" {
		return false, "boolean"
	}

	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		var arr []any
		if err := json.Unmarshal([]byte(value), &arr); err == nil {
			return arr, "array"
		}
	}

	if strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(value), &obj); err == nil {
			return obj, "object"
		}
	}

	return value, "string"
}

// Build assembles a JSON Schema object from tool parameters.
func Build(params []Param) map[string]any {
	properties := make(map[string]any)
	var required []string

	for _, param := range params {
		description := param.Description
		if description == "" {
			description = fmt.Sprintf("%s parameter", param.Name)
		}
		prop := map[string]any{
			"type":        param.Type,
			"description": description,
		}

		if param.Default != nil {
			prop["default"] = param.Default
		}
		if len(param.Enum) > 0 {
			prop["enum"] = param.Enum
		}
		if param.Minimum != nil {
			prop["minimum"] = *param.Minimum
		}
		if param.Maximum != nil {
			prop["maximum"] = *param.Maximum
		}
		if param.MinLength != nil {
			prop["minLength"] = *param.MinLength
		}
		if param.MaxLength != nil {
			prop["maxLength"] = *param.MaxLength
		}
		if param.Pattern != nil && *param.Pattern != "" {
			prop["pattern"] = *param.Pattern
		}

		properties[param.Name] = prop

		if param.Required {
			required = append(required, param.Name)
		}
	}

	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}

	if len(required) > 0 {
		schema["required"] = required
	}

	return schema
}
