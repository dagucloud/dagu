// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agentrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/jsonutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/google/jsonschema-go/jsonschema"
)

// ResultReason is the reason that a typed result fails. Each reason is a
// failure of the kind error.
type ResultReason string

// Reasons of Spec 091.
const (
	// ReasonNoResult: no result message, or no structured output.
	ReasonNoResult ResultReason = "no_result"
	// ReasonInvalidJSON: the result is not valid JSON, or has a duplicate field.
	ReasonInvalidJSON ResultReason = "invalid_json"
	// ReasonSchemaMismatch: the value does not match the schema, or has an unknown field.
	ReasonSchemaMismatch ResultReason = "schema_mismatch"
)

// valueCutBytes is the size at which an error cuts the value that it names.
// messageCutBytes is the same for the message of the validator, which echoes the
// value that it rejects.
const (
	valueCutBytes   = 80
	messageCutBytes = 200
)

// ResultError is the failure of a typed result.
type ResultError struct {
	Reason ResultReason
	Err    error
}

// Error implements error.
func (e *ResultError) Error() string {
	return fmt.Sprintf("typed result: %s: %v", e.Reason, e.Err)
}

// Unwrap returns the cause.
func (e *ResultError) Unwrap() error { return e.Err }

// ResultSchema is the closed output_schema of an agent.run step, prepared to
// check a result.
type ResultSchema struct {
	resolved *jsonschema.Resolved
}

// NewResultSchema prepares a schema. It fails when the schema cannot be
// resolved.
func NewResultSchema(schema map[string]any) (*ResultSchema, error) {
	data, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal output_schema: %w", err)
	}
	var parsed jsonschema.Schema
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse output_schema: %w", err)
	}
	resolved, err := parsed.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		return nil, fmt.Errorf("failed to resolve output_schema: %w", err)
	}
	return &ResultSchema{resolved: resolved}, nil
}

// Check decodes a result with the strict decoder, passes each key and string
// value through redact, and validates it against the schema. It returns the
// value that it validated as one line of JSON with the keys in sorted order.
// No result, or a JSON null, fails with ReasonNoResult. An unknown field, a
// duplicate field and a value of the wrong type fail. An error names the key
// and the value, cut at 80 bytes, and is redacted before each cut and again
// as a whole.
func (s *ResultSchema) Check(raw []byte, redact func(string) string) ([]byte, *ResultError) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, &ResultError{Reason: ReasonNoResult, Err: errors.New("the agent gave no result")}
	}
	// redact runs before the cut, so a cut never keeps part of a secret.
	quote := func(text string, limit int) string { return cutBytes(redact(text), limit) }
	// The assembled text can join the parts into a secret, so it is
	// redacted again as a whole.
	fail := func(reason ResultReason, text string) *ResultError {
		return &ResultError{Reason: reason, Err: errors.New(redact(text))}
	}
	decoded, err := decodeStrict(raw)
	if err != nil {
		return nil, fail(ReasonInvalidJSON, quote(err.Error(), messageCutBytes))
	}
	plain, published, resultErr := checkedValue(decoded, redact)
	if resultErr != nil {
		return nil, resultErr
	}
	line, err := normalizedLine(published)
	if err != nil {
		return nil, &ResultError{Reason: ReasonInvalidJSON, Err: err}
	}
	value := quote(string(line), valueCutBytes)
	if _, ok := published.(map[string]any); !ok {
		return nil, fail(ReasonSchemaMismatch, fmt.Sprintf("the result must be a JSON object (value: %s)", value))
	}
	if err := s.resolved.Validate(plain); err != nil {
		return nil, fail(ReasonSchemaMismatch, fmt.Sprintf("%s (value: %s)", quote(err.Error(), messageCutBytes), value))
	}
	return line, nil
}

// normalizedLine returns value as one line of JSON with its numbers in the
// form that the step stores for a published output, so the line, its size
// and the stored outputs agree.
func normalizedLine(value any) ([]byte, error) {
	data, err := jsonutil.MarshalUnescaped(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var stored any
	if err := decoder.Decode(&stored); err != nil {
		return nil, err
	}
	return jsonutil.MarshalUnescaped(cmnvalue.NormalizeJSONNumbers(stored))
}

// errInexactInteger marks an integer that the validator cannot compare exactly.
var errInexactInteger = errors.New("an integer of the result is outside the 64-bit range that the check compares exactly")

// checkedValue returns two copies of a value of decodeStrict, with each key
// and string passed through redact: plain for the validator, and published
// with each number in the form that the validator checked. The validator
// reads a json.Number as a string and compares a float64 copy of a number, so
// each number is classified exactly first: an integral value in any notation
// becomes an int64 or a uint64, published in plain digits, and fails outside
// that range; a fraction becomes a float64, published as that float64.
func checkedValue(value any, redact func(string) string) (plain, published any, err *ResultError) {
	switch typed := value.(type) {
	case map[string]any:
		plainObject := make(map[string]any, len(typed))
		publishedObject := make(map[string]any, len(typed))
		for key, item := range typed {
			name := redact(key)
			if _, duplicate := plainObject[name]; duplicate {
				return nil, nil, &ResultError{Reason: ReasonInvalidJSON, Err: errDuplicateField}
			}
			if plainObject[name], publishedObject[name], err = checkedValue(item, redact); err != nil {
				return nil, nil, err
			}
		}
		return plainObject, publishedObject, nil
	case []any:
		plainList := make([]any, len(typed))
		publishedList := make([]any, len(typed))
		for i, item := range typed {
			if plainList[i], publishedList[i], err = checkedValue(item, redact); err != nil {
				return nil, nil, err
			}
		}
		return plainList, publishedList, nil
	case string:
		text := redact(typed)
		return text, text, nil
	case json.Number:
		return checkedNumber(typed)
	default:
		return value, value, nil
	}
}

// checkedNumber returns the validator copy and the published copy of a
// number. Its errors quote no digits, since a number can be a secret.
func checkedNumber(number json.Number) (any, any, *ResultError) {
	if integer, ok := integralText(number.String()); ok {
		if n, err := strconv.ParseInt(integer, 10, 64); err == nil {
			return n, json.Number(integer), nil
		}
		if n, err := strconv.ParseUint(integer, 10, 64); err == nil {
			return n, json.Number(integer), nil
		}
		return nil, nil, &ResultError{Reason: ReasonSchemaMismatch, Err: errInexactInteger}
	}
	f, err := number.Float64()
	if err != nil {
		return nil, nil, &ResultError{Reason: ReasonSchemaMismatch, Err: errors.New("a number of the result is out of the float64 range")}
	}
	// A float64 above 2^53 with an integral value is written in fewer
	// digits than it holds, and those digits denote another integer.
	if f == math.Trunc(f) && math.Abs(f) > maxExactFloatInteger {
		return nil, nil, &ResultError{Reason: ReasonSchemaMismatch, Err: errors.New("a fraction of the result rounds to an integer above 2^53, which cannot be published as the value that was checked")}
	}
	return f, f, nil
}

// maxExactFloatInteger is 2^53, the largest integer up to which every
// integer has an exact float64.
const maxExactFloatInteger = 1 << 53

// maxIntegerDigits is the number of digits of the largest uint64.
const maxIntegerDigits = 20

// integralText reports whether a JSON number literal has an integral value,
// and returns that value in plain decimal digits, or a text of more than
// maxIntegerDigits digits when it is outside the 64-bit range.
func integralText(text string) (string, bool) {
	sign, rest := "", text
	if after, ok := strings.CutPrefix(rest, "-"); ok {
		sign, rest = "-", after
	}
	mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(rest), "e")
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0", true
	}
	// The exponent fits 32 bits and the text is far shorter than 2^31, so
	// the scale arithmetic in int64 cannot overflow.
	scale := -int64(len(fraction))
	if hasExponent {
		exp, err := strconv.ParseInt(exponent, 10, 32)
		if err != nil {
			// An exponent beyond 32 bits: an integral value far above 64
			// bits, or a fraction far below 1.
			return strings.Repeat("9", maxIntegerDigits+1), !strings.HasPrefix(exponent, "-")
		}
		scale += exp
	}
	for scale < 0 && strings.HasSuffix(digits, "0") {
		digits, scale = digits[:len(digits)-1], scale+1
	}
	switch {
	case scale < 0:
		return "", false
	case int64(len(digits))+scale > maxIntegerDigits:
		return strings.Repeat("9", maxIntegerDigits+1), true
	default:
		return sign + digits + strings.Repeat("0", int(scale)), true
	}
}
