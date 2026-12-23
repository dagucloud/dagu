// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveJSONPath_Errors(t *testing.T) {
	tests := []struct {
		name    string
		jsonStr string
		path    string
	}{
		{
			name:    "InvalidJSON",
			jsonStr: `{"a":`,
			path:    ".a",
		},
		{
			name:    "ParseError",
			jsonStr: `{"a":1}`,
			path:    ".[invalid",
		},
		{
			name:    "NoResult",
			jsonStr: `{"a":1}`,
			path:    "empty",
		},
		{
			name:    "ErrorResult",
			jsonStr: `"not_an_object"`,
			path:    ".bar.baz",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ok := resolveJSONPath(context.Background(), "VAR", tt.jsonStr, tt.path)
			assert.False(t, ok)
		})
	}
}

func TestExpandReferences_ComplexJSON(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		dataMap map[string]string
		want    string
	}{
		{
			name:  "ArrayAccess",
			input: "${DATA.items.[1].name}",
			dataMap: map[string]string{
				"DATA": `{"items": [{"name": "first"}, {"name": "second"}, {"name": "third"}]}`,
			},
			want: "second",
		},
		{
			name:  "BooleanValue",
			input: "${CONFIG.enabled}",
			dataMap: map[string]string{
				"CONFIG": `{"enabled": true}`,
			},
			want: "true",
		},
		{
			name:  "NumberValue",
			input: "${CONFIG.port}",
			dataMap: map[string]string{
				"CONFIG": `{"port": 8080}`,
			},
			want: "8080",
		},
		{
			name:  "NullValue",
			input: "${CONFIG.optional}",
			dataMap: map[string]string{
				"CONFIG": `{"optional": null}`,
			},
			want: "<nil>",
		},
		{
			name:  "DeeplyNested",
			input: "${DATA.level1.level2.level3.value}",
			dataMap: map[string]string{
				"DATA": `{"level1": {"level2": {"level3": {"value": "deep"}}}}`,
			},
			want: "deep",
		},
		{
			name:  "ArrayOfObjects",
			input: "${USERS.[0].email}",
			dataMap: map[string]string{
				"USERS": `[{"name": "Alice", "email": "alice@example.com"}, {"name": "Bob", "email": "bob@example.com"}]`,
			},
			want: "alice@example.com",
		},
		{
			name:  "SpecialCharactersInJSON",
			input: "${DATA.message}",
			dataMap: map[string]string{
				"DATA": `{"message": "Hello \"World\" with 'quotes'"}`,
			},
			want: `Hello "World" with 'quotes'`,
		},
	}

	ctx := context.Background()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := expandReferences(ctx, tt.input, tt.dataMap)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestResolveJSONNumbers(t *testing.T) {
	t.Parallel()
	// Numbers insert as base-10 decimal text (Spec 003): whole numbers in full,
	// never in exponent form, and other numbers in their shortest round-trippable
	// decimal form.
	for _, tt := range []struct{ number, want string }{
		{"42", "42"},
		{"1.0", "1"},
		{"1e3", "1000"},
		{"1000000", "1000000"},
		{"1045000", "1045000"},
		{"-1045000.5", "-1045000.5"},
		{"1e21", "1000000000000000000000"},
		{"0.0000042", "0.0000042"},
		{"1e-7", "0.0000001"},
		{"1.2300e+19", "12300000000000000000"},
		{"9007199254740993", "9007199254740993"},
	} {
		raw := `{"number":` + tt.number + `}`
		got, ok := resolveJSONPath(t.Context(), "value", raw, ".number")
		assert.True(t, ok)
		assert.Equal(t, tt.want, got)
		got, ok = resolveDeclaredStepOutput(t.Context(), "step", "number", map[string]StepInfo{"step": {DeclaredOutputs: &raw}})
		assert.True(t, ok)
		assert.Equal(t, tt.want, got)
	}

	got, ok := resolveJSONPath(t.Context(), "value", `{"a":1.0,"b":9007199254740993}`, ".")
	assert.True(t, ok)
	assert.Equal(t, `{"a":1,"b":9007199254740993}`, got)
}

// A resolved container keeps the characters the value holds, matching the way
// the same payload is persisted.
func TestResolveJSONLiterals(t *testing.T) {
	t.Parallel()
	const raw = `{"note":"a < b & c > d"}`
	got, ok := resolveJSONPath(t.Context(), "value", raw, ".")
	assert.True(t, ok)
	assert.Equal(t, raw, got)
	got, ok = resolveJSONPath(t.Context(), "value", raw, ".note")
	assert.True(t, ok)
	assert.Equal(t, "a < b & c > d", got)
}

// Numbers decode to float64, except an integer a float64 cannot hold exactly,
// which keeps every digit as a json.Number. The input json.Unmarshal rejects
// is rejected.
func TestDecodeJSONArray(t *testing.T) {
	t.Parallel()

	t.Run("numbers", func(t *testing.T) {
		t.Parallel()
		got, err := DecodeJSONArray([]byte(`[7, 1.5, 1e3, 9007199254740992, 9007199254740993, -9007199254740993, 18446744073709551616, {"id": 9007199254740993}]`))
		require.NoError(t, err)
		assert.Equal(t, []any{
			float64(7), 1.5, float64(1000), float64(1 << 53),
			json.Number("9007199254740993"), json.Number("-9007199254740993"), json.Number("18446744073709551616"),
			map[string]any{"id": json.Number("9007199254740993")},
		}, got)
	})

	t.Run("negative zero keeps its sign", func(t *testing.T) {
		t.Parallel()
		got, err := DecodeJSONArray([]byte(`[-0]`))
		require.NoError(t, err)
		require.Equal(t, []any{float64(0)}, got)
		assert.True(t, math.Signbit(got[0].(float64)))
	})

	t.Run("null", func(t *testing.T) {
		t.Parallel()
		got, err := DecodeJSONArray([]byte(`null`))
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("invalid", func(t *testing.T) {
		t.Parallel()
		for _, input := range []string{`[1] true`, `{"a": 1}`, `[1e400]`, `[`} {
			_, err := DecodeJSONArray([]byte(input))
			assert.Error(t, err, input)
		}
	})
}
