// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package types

import (
	"fmt"
	"math"

	"github.com/goccy/go-yaml"
)

// FailOnValue represents the conditions that fail a step whose command
// succeeded.
//
// YAML example:
//
//	fail_on:
//	  exit_code: [0]
//	  output: ["pattern1", "re:pattern2"]
type FailOnValue struct {
	raw      any      // Original value for error reporting
	isSet    bool     // Whether the field was set in YAML
	exitCode []int    // Exit codes that fail the step
	output   []string // Output patterns that fail the step
}

// UnmarshalYAML implements BytesUnmarshaler for goccy/go-yaml.
func (f *FailOnValue) UnmarshalYAML(data []byte) error {
	f.isSet = true

	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("fail_on unmarshal error: %w", err)
	}
	f.raw = raw

	switch v := raw.(type) {
	case map[string]any:
		return f.parseMap(v)

	case nil:
		f.isSet = false
		return nil

	default:
		return fmt.Errorf("fail_on must be a map, got %T", v)
	}
}

func (f *FailOnValue) parseMap(m map[string]any) error {
	for key, v := range m {
		switch key {
		case "exit_code":
			if err := rejectFractionalExitCodes(v); err != nil {
				return fmt.Errorf("fail_on.exit_code: %w", err)
			}
			codes, err := parseIntArray(v)
			if err != nil {
				return fmt.Errorf("fail_on.exit_code: %w", err)
			}
			f.exitCode = codes
		case "output":
			outputs, err := parseStringArray(v)
			if err != nil {
				return fmt.Errorf("fail_on.output: %w", err)
			}
			f.output = outputs
		default:
			return fmt.Errorf("fail_on: unknown key %q", key)
		}
	}
	return nil
}

// rejectFractionalExitCodes returns an error for a number with a fraction,
// which parseIntArray would truncate to a different exit code.
func rejectFractionalExitCodes(v any) error {
	items, ok := v.([]any)
	if !ok {
		items = []any{v}
	}
	for _, item := range items {
		if f, ok := item.(float64); ok && f != math.Trunc(f) {
			return fmt.Errorf("expected an integer, got %v", f)
		}
	}
	return nil
}

// IsZero returns true if fail_on was not set in YAML.
func (f FailOnValue) IsZero() bool { return !f.isSet }

// Value returns the original raw value for error reporting.
func (f FailOnValue) Value() any { return f.raw }

// ExitCode returns exit codes that fail the step.
func (f FailOnValue) ExitCode() []int { return f.exitCode }

// Output returns output patterns that fail the step.
func (f FailOnValue) Output() []string { return f.output }
