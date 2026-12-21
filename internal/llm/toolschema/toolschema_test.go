// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolschema_test

import (
	"encoding/json"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/llm/toolschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseParams(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected []toolschema.Param
	}{
		{
			name:     "EmptyString",
			input:    "",
			expected: nil,
		},
		{
			name:  "SingleRequiredParam",
			input: "query",
			expected: []toolschema.Param{
				{Name: "query", Type: "string", Required: true},
			},
		},
		{
			name:  "SingleParamWithDefault",
			input: "max_results=10",
			expected: []toolschema.Param{
				{Name: "max_results", Type: "integer", Default: int64(10), Required: false},
			},
		},
		{
			name:  "MultipleParams",
			input: "query max_results=10 include_images=true",
			expected: []toolschema.Param{
				{Name: "query", Type: "string", Required: true},
				{Name: "max_results", Type: "integer", Default: int64(10), Required: false},
				{Name: "include_images", Type: "boolean", Default: true, Required: false},
			},
		},
		{
			name:  "StringWithQuotes",
			input: `name="default value"`,
			expected: []toolschema.Param{
				{Name: "name", Type: "string", Default: "default value", Required: false},
			},
		},
		{
			name:  "QuotedDefaultWithEscapedQuote",
			input: `msg="he said \"hi\""`,
			expected: []toolschema.Param{
				{Name: "msg", Type: "string", Default: `he said "hi"`, Required: false},
			},
		},
		{
			// An escaped quote must not end the value, and an escaped
			// backslash must not escape the closing quote.
			name:  "QuotedDefaultWithEscapedQuoteAndSpace",
			input: `msg="say \"hello world\"" dir="C:\\" count=5`,
			expected: []toolschema.Param{
				{Name: "msg", Type: "string", Default: `say "hello world"`, Required: false},
				{Name: "dir", Type: "string", Default: `C:\`, Required: false},
				{Name: "count", Type: "integer", Default: int64(5), Required: false},
			},
		},
		{
			name:  "QuotedDefaultWithNewlineEscape",
			input: `body="line1\nline2"`,
			expected: []toolschema.Param{
				{Name: "body", Type: "string", Default: "line1\nline2", Required: false},
			},
		},
		{
			name:  "QuotedDefaultWithPlainBackslash",
			input: `path="C:\path"`,
			expected: []toolschema.Param{
				{Name: "path", Type: "string", Default: `C:\path`, Required: false},
			},
		},
		{
			name:  "FloatDefault",
			input: "temperature=0.7",
			expected: []toolschema.Param{
				{Name: "temperature", Type: "number", Default: 0.7, Required: false},
			},
		},
		{
			name:  "BooleanFalse",
			input: "verbose=false",
			expected: []toolschema.Param{
				{Name: "verbose", Type: "boolean", Default: false, Required: false},
			},
		},
		{
			name:  "EmptyArrayDefault",
			input: "filters=[]",
			expected: []toolschema.Param{
				{Name: "filters", Type: "array", Default: []any{}, Required: false},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			result, err := toolschema.ParseParams(tc.input)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestParamsFromDefs_PreservesRequiredWithDefault(t *testing.T) {
	t.Parallel()

	params := toolschema.ParamsFromDefs([]ir.ParamDef{
		{
			Name:     "query",
			Type:     ir.ParamDefTypeString,
			Required: true,
			Default:  "latest",
		},
	})

	require.Len(t, params, 1)
	assert.True(t, params[0].Required)
	assert.Equal(t, "latest", params[0].Default)
}

func TestParamsFromDefs_CarriesConstraints(t *testing.T) {
	t.Parallel()

	minimum := 1.0
	maximum := 10.0
	minLength := 2
	maxLength := 32
	pattern := "^[a-z-]+$"
	params := toolschema.ParamsFromDefs([]ir.ParamDef{
		{
			Name:        "angle",
			Type:        ir.ParamDefTypeString,
			Description: "Review lens for this pass.",
			Enum:        []any{"duplication", "complexity"},
			Minimum:     &minimum,
			Maximum:     &maximum,
			MinLength:   &minLength,
			MaxLength:   &maxLength,
			Pattern:     &pattern,
		},
	})

	require.Len(t, params, 1)
	assert.Equal(t, "Review lens for this pass.", params[0].Description)
	assert.Equal(t, []any{"duplication", "complexity"}, params[0].Enum)
	assert.Equal(t, &minimum, params[0].Minimum)
	assert.Equal(t, &maximum, params[0].Maximum)
	assert.Equal(t, &minLength, params[0].MinLength)
	assert.Equal(t, &maxLength, params[0].MaxLength)
	assert.Equal(t, &pattern, params[0].Pattern)
}

func TestInferTypeFromDefault(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		value        string
		expectedVal  any
		expectedType string
	}{
		{
			name:         "Integer",
			value:        "42",
			expectedVal:  int64(42),
			expectedType: "integer",
		},
		{
			name:         "NegativeInteger",
			value:        "-5",
			expectedVal:  int64(-5),
			expectedType: "integer",
		},
		{
			name:         "Float",
			value:        "3.14",
			expectedVal:  3.14,
			expectedType: "number",
		},
		{
			name:         "BooleanTrue",
			value:        "true",
			expectedVal:  true,
			expectedType: "boolean",
		},
		{
			name:         "BooleanFalse",
			value:        "false",
			expectedVal:  false,
			expectedType: "boolean",
		},
		{
			name:         "DoubleQuotedString",
			value:        `"hello world"`,
			expectedVal:  "hello world",
			expectedType: "string",
		},
		{
			name:         "SingleQuotedString",
			value:        `'test'`,
			expectedVal:  "test",
			expectedType: "string",
		},
		{
			name:         "DoubleQuotedWithEscapes",
			value:        `"he said \"hi\"\nnext line"`,
			expectedVal:  "he said \"hi\"\nnext line",
			expectedType: "string",
		},
		{
			name:         "DoubleQuotedWithUnrecognizedEscape",
			value:        `"C:\path"`,
			expectedVal:  `C:\path`,
			expectedType: "string",
		},
		{
			name:         "PlainString",
			value:        "hello",
			expectedVal:  "hello",
			expectedType: "string",
		},
		{
			name:         "EmptyArray",
			value:        "[]",
			expectedVal:  []any{},
			expectedType: "array",
		},
		{
			name:         "ArrayWithValues",
			value:        `["a","b"]`,
			expectedVal:  []any{"a", "b"},
			expectedType: "array",
		},
		{
			name:         "EmptyObject",
			value:        "{}",
			expectedVal:  map[string]any{},
			expectedType: "object",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			val, typ := toolschema.InferTypeFromDefault(tc.value)
			assert.Equal(t, tc.expectedVal, val)
			assert.Equal(t, tc.expectedType, typ)
		})
	}
}

func TestSplitParams(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{
			name:     "EmptyString",
			input:    "",
			expected: nil,
		},
		{
			name:     "SingleParam",
			input:    "query",
			expected: []string{"query"},
		},
		{
			name:     "MultipleParams",
			input:    "a b c",
			expected: []string{"a", "b", "c"},
		},
		{
			name:     "ParamWithQuotedValue",
			input:    `name="hello world" count=5`,
			expected: []string{`name="hello world"`, "count=5"},
		},
		{
			name:     "SingleQuotedValue",
			input:    `greeting='Hello, World!'`,
			expected: []string{`greeting='Hello, World!'`},
		},
		{
			name:     "MultipleSpaces",
			input:    "a   b    c",
			expected: []string{"a", "b", "c"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			result := toolschema.SplitParams(tc.input)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestBuild(t *testing.T) {
	t.Parallel()

	t.Run("EmptyParams", func(t *testing.T) {
		t.Parallel()

		result := toolschema.Build(nil)
		assert.Equal(t, "object", result["type"])
		assert.Empty(t, result["properties"])
		assert.Nil(t, result["required"])
	})

	t.Run("RequiredParam", func(t *testing.T) {
		t.Parallel()

		params := []toolschema.Param{
			{Name: "query", Type: "string", Required: true},
		}
		result := toolschema.Build(params)

		props := result["properties"].(map[string]any)
		assert.Contains(t, props, "query")

		queryProp := props["query"].(map[string]any)
		assert.Equal(t, "string", queryProp["type"])
		assert.Contains(t, queryProp["description"], "query parameter")

		required := result["required"].([]string)
		assert.Contains(t, required, "query")
	})

	t.Run("OptionalParamWithDefault", func(t *testing.T) {
		t.Parallel()

		params := []toolschema.Param{
			{Name: "limit", Type: "integer", Default: int64(10), Required: false},
		}
		result := toolschema.Build(params)

		props := result["properties"].(map[string]any)
		limitProp := props["limit"].(map[string]any)
		assert.Equal(t, "integer", limitProp["type"])
		assert.Equal(t, int64(10), limitProp["default"])

		assert.Nil(t, result["required"])
	})

	t.Run("ConstrainedParam", func(t *testing.T) {
		t.Parallel()

		minimum := 1.0
		maximum := 10.0
		minLength := 2
		maxLength := 32
		pattern := "^[a-z-]+$"
		params := []toolschema.Param{
			{
				Name:        "angle",
				Type:        "string",
				Description: "Review lens for this pass.",
				Enum:        []any{"duplication", "complexity"},
				Minimum:     &minimum,
				Maximum:     &maximum,
				MinLength:   &minLength,
				MaxLength:   &maxLength,
				Pattern:     &pattern,
			},
		}
		result := toolschema.Build(params)

		props := result["properties"].(map[string]any)
		angleProp := props["angle"].(map[string]any)
		assert.Equal(t, "Review lens for this pass.", angleProp["description"])
		assert.Equal(t, []any{"duplication", "complexity"}, angleProp["enum"])
		assert.Equal(t, 1.0, angleProp["minimum"])
		assert.Equal(t, 10.0, angleProp["maximum"])
		assert.Equal(t, 2, angleProp["minLength"])
		assert.Equal(t, 32, angleProp["maxLength"])
		assert.Equal(t, "^[a-z-]+$", angleProp["pattern"])
	})

	t.Run("MixedParams", func(t *testing.T) {
		t.Parallel()

		params := []toolschema.Param{
			{Name: "query", Type: "string", Required: true},
			{Name: "limit", Type: "integer", Default: int64(10), Required: false},
			{Name: "format", Type: "string", Required: true},
		}
		result := toolschema.Build(params)

		props := result["properties"].(map[string]any)
		assert.Len(t, props, 3)

		required := result["required"].([]string)
		assert.Len(t, required, 2)
		assert.Contains(t, required, "query")
		assert.Contains(t, required, "format")
	})
}

// TestInferTypeFromDefault_MalformedQuotes covers default-params a DAG author
// mistyped: an unterminated quote must not take the process down.
func TestInferTypeFromDefault_MalformedQuotes(t *testing.T) {
	t.Parallel()

	for _, value := range []string{`"`, `'`, ``, `"unterminated`, `trailing"`} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			decoded, kind := toolschema.InferTypeFromDefault(value)
			assert.Equal(t, "string", kind)
			assert.Equal(t, value, decoded, "a value that is not a quoted literal is kept as is")
		})
	}
}

func TestInferTypeFromDefault_NonFiniteFloatsRemainStrings(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "inf", "Infinity", "-Infinity"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			decoded, kind := toolschema.InferTypeFromDefault(value)
			assert.Equal(t, "string", kind)
			assert.Equal(t, value, decoded)
		})
	}

	schema, err := toolschema.ForDAG(&ir.DAG{DefaultParams: "mode=inf region=nan limit=-Infinity"})
	require.NoError(t, err)
	_, err = json.Marshal(schema)
	require.NoError(t, err)
}

func TestSplitParams_WhitespaceAndEscapedQuotes(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"a=1", "b=2", "c=3"}, toolschema.SplitParams("a=1\tb=2\nc=3\r\n"))
	assert.Equal(t,
		[]string{`msg="say \"wide world\""`, "count=2"},
		toolschema.SplitParams(`msg="say \"wide world\"" count=2`),
	)
	assert.Equal(t,
		[]string{`msg="foo\\"`, "count=2"},
		toolschema.SplitParams(`msg="foo\\" count=2`),
	)
}

func TestParseParams_WhitespaceMultilineAndAnchoredNames(t *testing.T) {
	t.Parallel()

	params, err := toolschema.ParseParams("a=1\tb=2\nc=true")
	require.NoError(t, err)
	assert.Equal(t, []toolschema.Param{
		{Name: "a", Type: "integer", Default: int64(1), Required: false},
		{Name: "b", Type: "integer", Default: int64(2), Required: false},
		{Name: "c", Type: "boolean", Default: true, Required: false},
	}, params)

	multiline, err := toolschema.ParseParams("msg=\"line1\nline2\" count=2")
	require.NoError(t, err)
	assert.Equal(t, []toolschema.Param{
		{Name: "msg", Type: "string", Default: "line1\nline2", Required: false},
		{Name: "count", Type: "integer", Default: int64(2), Required: false},
	}, multiline)

	// Invalid parameter tokens must not match substrings as parameter names.
	filtered, err := toolschema.ParseParams("--flag=1 123abc=val /path/to/file foo-bar=baz valid=ok")
	require.NoError(t, err)
	assert.Equal(t, []toolschema.Param{
		{Name: "valid", Type: "string", Default: "ok", Required: false},
	}, filtered)
}

// A bare name in params, such as "params: CITY", reaches the default-params
// string as the positional default 1="CITY".
func TestParseParams_PositionalName(t *testing.T) {
	t.Parallel()

	params, err := toolschema.ParseParams(`1="CITY" 2="hello world" COUNTRY="jp"`)
	require.NoError(t, err)
	assert.Equal(t, []toolschema.Param{
		{Name: "CITY", Type: "string", Required: true},
		{Name: "COUNTRY", Type: "string", Default: "jp", Required: false},
	}, params)
}
