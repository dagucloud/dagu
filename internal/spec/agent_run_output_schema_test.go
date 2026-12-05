// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The closed schema rules are checked at load.
func TestAgentRunOutputSchemaMustBeClosed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		schema string
		want   string
	}{
		{"open top level", "type: object\n      properties: { a: { type: string } }", "additionalProperties"},
		{"open nested object", "type: object\n      additionalProperties: false\n      properties:\n        a: { type: object, properties: { b: { type: string } } }", "additionalProperties"},
		{"open array item", "type: object\n      additionalProperties: false\n      properties:\n        a: { type: array, items: { type: object, properties: { b: { type: string } } } }", "additionalProperties"},
		{"required not listed", "type: object\n      additionalProperties: false\n      properties: { a: { type: string } }\n      required: [b]", "required"},
		{"tool_calls property", "type: object\n      additionalProperties: false\n      properties: { tool_calls: { type: array } }", "tool_calls"},
		{"not an object", "type: string", "type: object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: s
    action: agent.run
    output_schema:
      `+tc.schema+`
    with: { provider: claude, connection: test-endpoint, model: claude-test, prompt: hi }
`)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// An output_schema above 100000 bytes is a validation error.
func TestAgentRunOutputSchemaSizeLimit(t *testing.T) {
	t.Parallel()

	big := "type: object\n      additionalProperties: false\n      properties:\n        a: { type: string, description: \"" + strings.Repeat("x", 100000) + "\" }"
	_, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: s
    action: agent.run
    output_schema:
      `+big+`
    with: { provider: claude, connection: test-endpoint, model: claude-test, prompt: hi }
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "above the limit of 100000 bytes")

	_, err = loadAgentRun(t, t.TempDir(), `
steps:
  - id: s
    action: agent.run
    output_schema:
      type: object
      additionalProperties: false
      properties:
        a: { type: string, description: "`+strings.Repeat("x", 90000)+`" }
    with: { provider: claude, connection: test-endpoint, model: claude-test, prompt: hi }
`)
	require.NoError(t, err, "a schema below the limit loads")
}
