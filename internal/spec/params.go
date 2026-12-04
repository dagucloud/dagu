// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

func overrideParams(paramPairs *[]paramPair, override []paramPair) error {
	if err := rejectUnknownNamedParams(*paramPairs, override); err != nil {
		return err
	}

	// Override the default parameters with the command line parameters
	pairsIndex := make(map[string]int)
	for i, paramPair := range *paramPairs {
		if paramPair.Name != "" {
			pairsIndex[paramPair.Name] = i
		}
	}
	for i, paramPair := range override {
		if paramPair.Name == "" {
			// For positional parameters
			if i < len(*paramPairs) {
				(*paramPairs)[i] = paramPair
			} else {
				*paramPairs = append(*paramPairs, paramPair)
			}
			continue
		}

		if foundIndex, ok := pairsIndex[paramPair.Name]; ok {
			(*paramPairs)[foundIndex] = paramPair
		} else {
			*paramPairs = append(*paramPairs, paramPair)
		}
	}
	return nil
}

// rejectUnknownNamedParams checks that all named overrides match a declared
// parameter name. It only enforces this when at least one default has a
// non-empty, non-numeric Name (i.e. the DAG declares named params).
// Positional defaults get numeric names like "1", "2" from parseParams;
// these are excluded from the declared set so they don't block named overrides.
func rejectUnknownNamedParams(declared []paramPair, overrides []paramPair) error {
	declaredNames := make(map[string]struct{})
	for _, p := range declared {
		if p.Name != "" && !isPositionalName(p.Name) {
			declaredNames[p.Name] = struct{}{}
		}
	}
	if len(declaredNames) == 0 {
		return nil // all positional or no defaults — accept everything
	}

	var unknown []string
	for _, p := range overrides {
		if p.Name == "" || isPositionalName(p.Name) {
			continue
		}
		if _, ok := declaredNames[p.Name]; !ok {
			unknown = append(unknown, p.Name)
		}
	}
	if len(unknown) == 0 {
		return nil
	}

	accepted := make([]string, 0, len(declaredNames))
	for name := range declaredNames {
		accepted = append(accepted, name)
	}
	sort.Strings(accepted)

	return fmt.Errorf(
		"unknown parameter(s): %s; accepted parameters are: %s",
		quotedNames(unknown),
		strings.Join(accepted, ", "),
	)
}

// isPositionalName returns true if the name is a numeric index assigned to
// positional params (e.g. "1", "2", "3").
func isPositionalName(name string) bool {
	_, err := strconv.Atoi(name)
	return err == nil
}

func quotedNames(names []string) string {
	sort.Strings(names)
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	return strings.Join(quoted, ", ")
}

// parseParams parses and processes the parameters for the DAG.
// Parameter values are always treated as literal strings — no variable
// expansion or command substitution is performed.
func parseParams(value any, params *[]paramPair, envs *[]string) error {
	noEvalCtx := buildContext{opts: buildOpts{Flags: buildFlagNoEval}}

	paramPairs, err := parseParamValue(noEvalCtx, value)
	if err != nil {
		return ir.NewValidationError("params", value, fmt.Errorf("%w: %s", ErrInvalidParamValue, err))
	}

	for index, paramPair := range paramPairs {
		*params = append(*params, paramPair)

		if paramPair.Name != "" {
			*envs = append(*envs, paramPair.String())
		}

		if paramPair.Name == "" {
			(*params)[index].Name = strconv.Itoa(index + 1)
		}
	}

	return nil
}

// parseParamValue parses the parameters for the DAG.
func parseParamValue(ctx buildContext, input any) ([]paramPair, error) {
	switch v := input.(type) {
	case nil:
		return nil, nil

	case string:
		return parseStringParams(ctx, v)

	case []any:
		return parseMapParams(ctx, v)

	case []string:
		return parseListParams(ctx, v)

	// At this point, the schema input can be two cases:
	// 1. a map with a "schema" key and a "values" key
	// e.g. { "schema": "./schema.json", "values": { "batch_size": 10, "environment": "dev" } }
	// 2. a map with no "schema" key
	// e.g. { "batch_size": 10, "environment": "dev" }
	case map[string]any:
		if _, ok := extractParamsSchemaDeclaration(v); !ok {
			return parseMapParams(ctx, []any{v})
		}

		values, ok := v["values"]
		if !ok {
			return []paramPair{}, nil // Schema-only mode, no values to validate
		}

		return parseMapParams(ctx, []any{values})
	default:
		return nil, ir.NewValidationError("params", v, fmt.Errorf("%w: %T", ErrInvalidParamValue, v))

	}
}

func parseListParams(ctx buildContext, input []string) ([]paramPair, error) {
	var params []paramPair

	for _, v := range input {
		parsedParams, err := parseStringParams(ctx, v)
		if err != nil {
			return nil, err
		}
		params = append(params, parsedParams...)
	}

	return params, nil
}

func parseMapParams(ctx buildContext, input []any) ([]paramPair, error) {
	var params []paramPair

	for _, m := range input {
		switch m := m.(type) {
		case string:
			parsedParams, err := parseStringParams(ctx, m)
			if err != nil {
				return nil, err
			}
			params = append(params, parsedParams...)

		case map[string]any:
			// Iterate deterministically to avoid random param order from Go maps.
			keys := make([]string, 0, len(m))
			for name := range m {
				keys = append(keys, name)
			}
			sort.Strings(keys)

			for _, name := range keys {
				value := m[name]
				var valueStr string

				switch v := value.(type) {
				case string:
					valueStr = v

				default:
					valueStr = fmt.Sprintf("%v", v)

				}

				paramPair := paramPair{name, valueStr}
				params = append(params, paramPair)
			}

		default:
			return nil, ir.NewValidationError("params", m, fmt.Errorf("%w: %T", ErrInvalidParamValue, m))
		}
	}

	return params, nil
}

// scanParamTokens splits params text into its tokens: each a value, after a
// name and "=" when one is given. A value is a double-quoted string, in which
// a backslash escapes the byte after it, a backquoted string, or the text up
// to the next space or double quote; quotes stay on the value. A double quote
// that no other ends is skipped. It reads the text once, so a large value
// costs one pass.
func scanParamTokens(input string) []paramToken {
	var tokens []paramToken
	for i := 0; i < len(input); {
		token, end, ok := paramTokenAt(input, i)
		if !ok {
			i++
			continue
		}
		tokens = append(tokens, token)
		i = end
	}
	return tokens
}

// paramTokenAt reads the token that starts at i, with a name when the value
// after the "=" reads as one, and returns where the token ends.
func paramTokenAt(s string, i int) (paramToken, int, bool) {
	j := i
	for j < len(s) && !isParamSpace(s[j]) && s[j] != '=' && s[j] != '"' {
		j++
	}
	if j > i && j < len(s) && s[j] == '=' {
		if end, ok := paramValueEnd(s, j+1); ok {
			return paramToken{Name: s[i:j], Value: s[j+1 : end]}, end, true
		}
	}
	if end, ok := paramValueEnd(s, i); ok {
		return paramToken{Value: s[i:end]}, end, true
	}
	return paramToken{}, 0, false
}

// paramValueEnd returns the end of the value that starts at p.
func paramValueEnd(s string, p int) (int, bool) {
	if p >= len(s) {
		return 0, false
	}
	switch s[p] {
	case '"':
		return quotedParamEnd(s, p)
	case '`':
		if k := strings.IndexByte(s[p+1:], '`'); k >= 0 {
			return p + k + 2, true
		}
	}
	end := p
	for end < len(s) && !isParamSpace(s[end]) && s[end] != '"' {
		end++
	}
	return end, end > p
}

// quotedParamEnd returns the end of the double-quoted value at p. A backslash
// escapes the byte after it, so \" does not end the value and \\ is one
// backslash, as strconv.Quote writes them; when no unescaped double quote
// ends it, it ends at the last \".
func quotedParamEnd(s string, p int) (int, bool) {
	lastEscaped := -1
	for q := p + 1; q < len(s); q++ {
		switch {
		case s[q] == '\\' && q+1 < len(s):
			q++
			if s[q] == '"' {
				lastEscaped = q
			}
		case s[q] == '"':
			return q + 1, true
		}
	}
	return lastEscaped + 1, lastEscaped >= 0
}

// isParamSpace reports whether c separates params: an ASCII space, tab,
// line feed, form feed, or carriage return.
func isParamSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\f', '\r':
		return true
	}
	return false
}

// tryParseJSONParams attempts to parse the input as JSON and convert it to paramPairs.
// Returns an error if the input is not valid JSON.
func tryParseJSONParams(input string) ([]paramPair, error) {
	decoded, ok := decodeJSONNumbers(input)
	if !ok {
		return nil, fmt.Errorf("not valid JSON")
	}

	switch v := decoded.(type) {
	case map[string]any:
		return jsonObjectParams(v), nil
	case []any:
		var params []paramPair
		for _, item := range v {
			if obj, ok := item.(map[string]any); ok {
				params = append(params, jsonObjectParams(obj)...)
				continue
			}
			params = append(params, paramPair{Name: "", Value: jsonParamText(item)})
		}
		return params, nil
	default:
		return nil, fmt.Errorf("not valid JSON")
	}
}

// jsonObjectParams returns one named param per member of obj, in name order.
func jsonObjectParams(obj map[string]any) []paramPair {
	names := slices.Sorted(maps.Keys(obj))
	params := make([]paramPair, 0, len(names))
	for _, name := range names {
		params = append(params, paramPair{Name: name, Value: jsonParamText(obj[name])})
	}
	return params
}

// jsonParamText returns the param text of a value decoded from JSON: a string
// as is, and any other value as JSON with its numbers as written.
func jsonParamText(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return fmt.Sprint(value)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func parseStringParams(_ buildContext, input string) ([]paramPair, error) {
	input = strings.TrimSpace(input)

	// Check if input looks like a JSON object or array
	if (strings.HasPrefix(input, "{") && strings.HasSuffix(input, "}")) ||
		(strings.HasPrefix(input, "[") && strings.HasSuffix(input, "]")) {
		params, err := tryParseJSONParams(input)
		if err == nil {
			return params, nil
		}
		// If JSON parsing fails, fall through to token parsing
	}

	var params []paramPair

	for _, token := range scanParamTokens(input) {
		name := token.Name
		value := token.Value

		if strings.HasPrefix(value, `"`) {
			if unquoted, err := unquoteParamValue(value); err == nil {
				value = unquoted
			} else {
				// Fallback for malformed strings (e.g., unterminated quotes)
				value = strings.Trim(value, `"`)
				value = strings.ReplaceAll(value, `\"`, `"`)
			}
		}

		params = append(params, paramPair{name, value})
	}

	return params, nil
}

func unquoteParamValue(value string) (string, error) {
	backslashes := 0
	for i := range len(value) {
		c := value[i]
		// Line continuations retain the literal fallback instead of losing LF.
		if c == '\n' && backslashes%2 == 1 {
			return "", strconv.ErrSyntax
		}
		if c == '\\' {
			backslashes++
		} else {
			backslashes = 0
		}
	}
	return strconv.Unquote(strings.ReplaceAll(value, "\n", `\n`))
}

type paramPair struct {
	Name  string
	Value string
}

func (p paramPair) String() string {
	if p.Name != "" {
		return fmt.Sprintf("%s=%s", p.Name, p.Value)
	}
	return p.Value
}

func (p paramPair) Escaped() string {
	if p.Name != "" {
		return fmt.Sprintf("%s=%q", p.Name, p.Value)
	}
	return fmt.Sprintf("%q", p.Value)
}

// SmartEscape returns a string representation that only quotes values when
// necessary (empty, or containing spaces/tabs/newlines/double-quotes).
// This allows variable references like ${ITEM.xxx} to remain unquoted so
// that their expanded content can be re-split into separate KEY=VALUE pairs.
func (p paramPair) SmartEscape() string {
	needsQuoting := p.Value == "" || strings.ContainsAny(p.Value, " \t\n\"")
	if p.Name != "" {
		if needsQuoting {
			return fmt.Sprintf("%s=%q", p.Name, p.Value)
		}
		return fmt.Sprintf("%s=%s", p.Name, p.Value)
	}
	if needsQuoting {
		return fmt.Sprintf("%q", p.Value)
	}
	return p.Value
}
