// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agentrun

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeStrictDuplicates(t *testing.T) {
	t.Parallel()

	for name, raw := range map[string]string{
		"top level": `{"a":1,"a":2}`,
		"nested":    `{"a":{"b":1,"b":2}}`,
		"in a list": `{"a":[{"b":1,"b":2}]}`,
	} {
		_, err := decodeStrict([]byte(raw))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "duplicate field")
	}

	value, err := decodeStrict([]byte(`{"a":12345678901234567890,"b":[1,{"c":null}]}`))
	require.NoError(t, err)
	assert.Equal(t, "12345678901234567890", value.(map[string]any)["a"].(interface{ String() string }).String())

	_, err = decodeStrict([]byte(`{"a":1} {"b":2}`))
	require.Error(t, err, "data after the value")
	_, err = decodeStrict([]byte(`{"a":`))
	require.Error(t, err)
}

func TestDecodeStrictInvalidUTF8(t *testing.T) {
	t.Parallel()

	_, err := decodeStrict([]byte("{\"a\":\"\xff\"}"))
	require.Error(t, err)

	value, err := decodeStrict([]byte(`{"a":"é"}`))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"a": "é"}, value)
}

// keep is a redact func that changes nothing.
func keep(text string) string { return text }

const closedSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "verdict": {"type": "string", "enum": ["accept", "reject"]},
    "score": {"type": "integer"}
  },
  "required": ["verdict"]
}`

func newSchema(t *testing.T) *ResultSchema {
	t.Helper()
	var schema map[string]any
	data, err := decodeStrict([]byte(closedSchema))
	require.NoError(t, err)
	schema = data.(map[string]any)
	// The schema decoder keeps json.Number; the loader hands plain numbers.
	schema["properties"].(map[string]any)["score"] = map[string]any{"type": "integer"}
	result, err := NewResultSchema(schema)
	require.NoError(t, err)
	return result
}

func TestResultSchemaCheck(t *testing.T) {
	t.Parallel()

	schema := newSchema(t)
	line, err := schema.Check([]byte(`{"score": 3, "verdict": "accept"}`), keep)
	require.Nil(t, err)
	assert.Equal(t, `{"score":3,"verdict":"accept"}`, string(line), "one line, keys in sorted order")

	for name, tc := range map[string]struct {
		raw    string
		reason ResultReason
		text   string
	}{
		"empty":            {"", ReasonNoResult, ""},
		"not json":         {`{"verdict":`, ReasonInvalidJSON, ""},
		"duplicate field":  {`{"verdict":"accept","verdict":"reject"}`, ReasonInvalidJSON, "duplicate field"},
		"unknown field":    {`{"verdict":"accept","extra":1}`, ReasonSchemaMismatch, "extra"},
		"wrong type":       {`{"verdict":"accept","score":"high"}`, ReasonSchemaMismatch, "score"},
		"enum":             {`{"verdict":"maybe"}`, ReasonSchemaMismatch, "maybe"},
		"required missing": {`{"score":1}`, ReasonSchemaMismatch, "verdict"},
		"not an object":    {`[1]`, ReasonSchemaMismatch, "object"},
	} {
		_, got := schema.Check([]byte(tc.raw), keep)
		require.NotNil(t, got, name)
		assert.Equal(t, tc.reason, got.Reason, name)
		assert.Contains(t, got.Error(), tc.text, name)
	}
}

// format is a note and is not enforced.
func TestResultSchemaDoesNotEnforceFormat(t *testing.T) {
	t.Parallel()

	schema, err := NewResultSchema(map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           map[string]any{"when": map[string]any{"type": "string", "format": "date-time"}},
	})
	require.NoError(t, err)
	line, resultErr := schema.Check([]byte(`{"when":"yesterday"}`), keep)
	require.Nil(t, resultErr)
	assert.Equal(t, `{"when":"yesterday"}`, string(line))
}

func TestResultErrorCutsTheValueAt80Bytes(t *testing.T) {
	t.Parallel()

	schema := newSchema(t)
	_, err := schema.Check([]byte(`{"verdict":"`+strings.Repeat("x", 300)+`"}`), keep)
	require.NotNil(t, err)
	assert.Less(t, len(err.Error()), 400)
	assert.NotContains(t, err.Error(), strings.Repeat("x", 250))
	assert.Contains(t, err.Error(), "(value: ")
}

func integerSchema(t *testing.T, field map[string]any) *ResultSchema {
	t.Helper()
	schema, err := NewResultSchema(map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           map[string]any{"n": field},
	})
	require.NoError(t, err)
	return schema
}

// The check must see the integer that the step emits, not a float64 copy
// rounded to 53 bits.
func TestCheckExactIntegers(t *testing.T) {
	t.Parallel()

	bounded := integerSchema(t, map[string]any{"type": "integer", "maximum": 1 << 53})
	line, err := bounded.Check([]byte(`{"n":9007199254740992}`), keep)
	require.Nil(t, err)
	assert.Equal(t, `{"n":9007199254740992}`, string(line))

	_, err = bounded.Check([]byte(`{"n":9007199254740993}`), keep)
	require.NotNil(t, err, "above the maximum by one")
	assert.Equal(t, ReasonSchemaMismatch, err.Reason)

	minimum := integerSchema(t, map[string]any{"type": "integer", "minimum": 18446744073709551615.0})
	_, err = minimum.Check([]byte(`{"n":18446744073709551614}`), keep)
	require.NotNil(t, err, "a uint64 below the minimum")
	assert.Equal(t, ReasonSchemaMismatch, err.Reason)

	open := integerSchema(t, map[string]any{"type": "integer"})
	line, err = open.Check([]byte(`{"n":12345678901234567891}`), keep)
	require.Nil(t, err)
	assert.Equal(t, `{"n":12345678901234567891}`, string(line), "every digit is kept")

	_, err = open.Check([]byte(`{"n":123456789012345678901234567890}`), keep)
	require.NotNil(t, err, "no exact check above 64 bits")
	assert.Equal(t, ReasonSchemaMismatch, err.Reason)

	_, err = open.Check([]byte(`{"n":1.5}`), keep)
	require.NotNil(t, err)
	assert.Equal(t, ReasonSchemaMismatch, err.Reason)

	// An integral value in decimal or exponent form is checked as exactly.
	for _, raw := range []string{`{"n":9007199254740993.0}`, `{"n":9.007199254740993e15}`, `{"n":90071992547409930e-1}`} {
		_, err = bounded.Check([]byte(raw), keep)
		require.NotNil(t, err, raw)
		assert.Equal(t, ReasonSchemaMismatch, err.Reason, raw)
	}
	line, err = open.Check([]byte(`{"n":2.5e3}`), keep)
	require.Nil(t, err)
	assert.Equal(t, `{"n":2500}`, string(line), "published in the form that was checked")
	for _, raw := range []string{`{"n":1e30}`, `{"n":18446744073709551616.0}`, `{"n":1e400}`, `{"n":1e99999999999999999999}`,
		`{"n":1e2147483647}`, `{"n":1e9223372036854775807}`} {
		_, err = open.Check([]byte(raw), keep)
		require.NotNil(t, err, raw)
		assert.Equal(t, ReasonSchemaMismatch, err.Reason, raw)
	}

	// A fraction is published as the float64 that the validator checked, so
	// the published value meets the schema.
	line, err = open.Check([]byte(`{"n":1.0000000000000001}`), keep)
	require.Nil(t, err)
	assert.Equal(t, `{"n":1}`, string(line))
	line, err = open.Check([]byte(`{"n":0.5e-2147483648}`), keep)
	require.Nil(t, err)
	assert.Equal(t, `{"n":0}`, string(line))
	line, err = open.Check([]byte(`{"n":-1e-400}`), keep)
	require.Nil(t, err)
	assert.Equal(t, `{"n":0}`, string(line), "the form that the step stores")

	// A fraction whose float64 is an integer above 2^53 has no text that
	// denotes the value that was checked.
	large := integerSchema(t, map[string]any{"type": "number", "minimum": 1000000000000000128.0})
	_, err = large.Check([]byte(`{"n":1000000000000000128.1}`), keep)
	require.NotNil(t, err)
	assert.Equal(t, ReasonSchemaMismatch, err.Reason)
	atLeast := integerSchema(t, map[string]any{"type": "number", "minimum": 1.5})
	line, err = atLeast.Check([]byte(`{"n":1.49999999999999999}`), keep)
	require.Nil(t, err)
	assert.Equal(t, `{"n":1.5}`, string(line))
	_, err = atLeast.Check([]byte(`{"n":1.4999999999999}`), keep)
	require.NotNil(t, err)
	assert.Equal(t, ReasonSchemaMismatch, err.Reason)

	number := integerSchema(t, map[string]any{"type": "number"})
	line, err = number.Check([]byte(`{"n":2.5e3}`), keep)
	require.Nil(t, err)
	assert.Equal(t, `{"n":2500}`, string(line), "published in the form that was checked")
}

// A deep value costs memory in proportion to its size, and nesting beyond
// the limit of encoding/json fails instead of growing the stack. A long key
// in an error is cut.
func TestCheckBoundsHostileInput(t *testing.T) {
	t.Parallel()

	schema, err := NewResultSchema(map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           map[string]any{"a": map[string]any{"type": "array"}},
	})
	require.NoError(t, err)
	deep := `{"a":` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}`
	_, resultErr := schema.Check([]byte(deep), keep)
	require.Nil(t, resultErr)

	tooDeep := `{"a":` + strings.Repeat("[", 20000) + strings.Repeat("]", 20000) + `}`
	_, resultErr = schema.Check([]byte(tooDeep), keep)
	require.NotNil(t, resultErr)
	assert.Equal(t, ReasonInvalidJSON, resultErr.Reason)

	key := strings.Repeat("k", 10000)
	_, resultErr = schema.Check([]byte(`{"`+key+`":1,"`+key+`":2}`), keep)
	require.NotNil(t, resultErr)
	assert.Equal(t, ReasonInvalidJSON, resultErr.Reason)
	assert.Contains(t, resultErr.Error(), "duplicate field")
	assert.Less(t, len(resultErr.Error()), 400)
}

// redact sees each key and string value after decoding, so a JSON escape
// that spells a secret differently cannot keep it out of the result or the
// error.
func TestCheckRedactsDecodedText(t *testing.T) {
	t.Parallel()

	redact := func(text string) string { return strings.ReplaceAll(text, "demo/key", "***") }
	schema, err := NewResultSchema(map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           map[string]any{"note": map[string]any{"type": "string", "maxLength": 5}},
	})
	require.NoError(t, err)
	line, resultErr := schema.Check([]byte(`{"note":"demo\/key"}`), redact)
	require.Nil(t, resultErr)
	assert.Equal(t, `{"note":"***"}`, string(line))

	_, resultErr = schema.Check([]byte(`{"note":"x demo\u002fkey"}`), redact)
	require.Nil(t, resultErr)
	_, resultErr = schema.Check([]byte(`{"note":"long text demo\/key"}`), redact)
	require.NotNil(t, resultErr)
	assert.NotContains(t, resultErr.Error(), "demo/key")
	assert.NotContains(t, resultErr.Error(), `demo\/key`)
	_, resultErr = schema.Check([]byte(`{"demo\/key":1,"demo/key":2}`), redact)
	require.NotNil(t, resultErr)
	assert.NotContains(t, resultErr.Error(), "demo/key")
}

// An error quotes no key of a duplicate field, and no digits of a number
// that redact would hide, so no spelling of a secret reaches it.
func TestCheckErrorsHoldNoSecret(t *testing.T) {
	t.Parallel()

	redact := func(text string) string { return strings.ReplaceAll(text, "246810", "***") }
	schema, err := NewResultSchema(map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           map[string]any{"pin": map[string]any{"type": "integer", "maximum": 5}},
	})
	require.NoError(t, err)
	_, resultErr := schema.Check([]byte(`{"pin":246810}`), redact)
	require.NotNil(t, resultErr)
	assert.Equal(t, ReasonSchemaMismatch, resultErr.Reason)
	assert.NotContains(t, resultErr.Error(), "246810")

	// The parts of the error can join into a secret.
	joined := func(text string) string { return strings.ReplaceAll(text, "246810})", "***") }
	_, resultErr = schema.Check([]byte(`{"pin":246810}`), joined)
	require.NotNil(t, resultErr)
	assert.NotContains(t, resultErr.Error(), "246810})")

	_, resultErr = schema.Check([]byte(`{"x\u000b246810":1,"x\u000b246810":2}`), redact)
	require.NotNil(t, resultErr)
	assert.Equal(t, ReasonInvalidJSON, resultErr.Reason)
	assert.NotContains(t, resultErr.Error(), "246810")
}
