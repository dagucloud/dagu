// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agentrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/jsonutil"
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

// Check decodes a result with the strict decoder and validates it against the
// schema. It returns the result as one line of JSON with the keys in sorted
// order. No result, or a JSON null, fails with ReasonNoResult. An unknown
// field, a duplicate field and a value of the wrong type fail. The error names
// the key and the value, cut at 80 bytes.
func (s *ResultSchema) Check(raw []byte) ([]byte, *ResultError) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, &ResultError{Reason: ReasonNoResult, Err: errors.New("the agent gave no result")}
	}
	decoded, err := decodeStrict(raw)
	if err != nil {
		return nil, &ResultError{Reason: ReasonInvalidJSON,
			Err: fmt.Errorf("%s (value: %s)", cutBytes(err.Error(), messageCutBytes), cutBytes(string(raw), valueCutBytes))}
	}
	object, ok := decoded.(map[string]any)
	if !ok {
		return nil, &ResultError{Reason: ReasonSchemaMismatch,
			Err: fmt.Errorf("the result must be a JSON object, got %T (value: %s)", decoded, cutBytes(string(raw), valueCutBytes))}
	}
	plain, err := validatorValue(object)
	if err != nil {
		return nil, &ResultError{Reason: ReasonSchemaMismatch, Err: fmt.Errorf("%w (value: %s)", err, cutBytes(string(raw), valueCutBytes))}
	}
	if err := s.resolved.Validate(plain); err != nil {
		return nil, &ResultError{Reason: ReasonSchemaMismatch,
			Err: fmt.Errorf("%s (value: %s)", cutBytes(err.Error(), messageCutBytes), cutBytes(string(raw), valueCutBytes))}
	}
	line, err := jsonutil.MarshalUnescaped(object)
	if err != nil {
		return nil, &ResultError{Reason: ReasonInvalidJSON, Err: err}
	}
	return line, nil
}

// errInexactInteger marks an integer that the validator cannot compare exactly.
var errInexactInteger = errors.New("the integer is outside the 64-bit range that the check compares exactly")

// errInexactNumber marks a fraction that a float64 rounds to an integral
// value or out of range.
var errInexactNumber = errors.New("the fraction has no float64 that the check compares exactly")

// validatorValue returns a copy of a value of decodeStrict with numbers that the
// validator compares exactly: an integer becomes an int64 or a uint64, any other
// number a float64. The validator reads a json.Number as a string, and a float64
// copy of an integer above 2^53 is rounded, so a value could pass a bound that
// the published value breaks.
func validatorValue(value any) (any, error) {
	switch typed := value.(type) {
	case map[string]any:
		object := make(map[string]any, len(typed))
		for key, item := range typed {
			converted, err := validatorValue(item)
			if err != nil {
				return nil, err
			}
			object[key] = converted
		}
		return object, nil
	case []any:
		list := make([]any, len(typed))
		for i, item := range typed {
			converted, err := validatorValue(item)
			if err != nil {
				return nil, err
			}
			list[i] = converted
		}
		return list, nil
	case json.Number:
		return validatorNumber(typed)
	default:
		return value, nil
	}
}

// validatorNumber classifies the literal exactly before any rounding: an
// integral value in any notation, such as 2.5e3, becomes an int64 or a
// uint64, and fails outside that range. A fraction becomes a float64, and
// fails when the float64 rounds it to an integral value, which an integer
// type would then accept.
func validatorNumber(number json.Number) (any, error) {
	text := number.String()
	if integer, ok := integralText(text); ok {
		if n, err := strconv.ParseInt(integer, 10, 64); err == nil {
			return n, nil
		}
		if n, err := strconv.ParseUint(integer, 10, 64); err == nil {
			return n, nil
		}
		return nil, fmt.Errorf("%s: %w", cutBytes(text, valueCutBytes), errInexactInteger)
	}
	f, err := number.Float64()
	if err != nil || f == math.Trunc(f) {
		return nil, fmt.Errorf("%s: %w", cutBytes(text, valueCutBytes), errInexactNumber)
	}
	return f, nil
}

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
