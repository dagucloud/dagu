// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package data

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Output keeps &, < and > as they are, in JSON, in a raw object and in a CSV
// cell that holds a nested value, instead of writing them as \u0026, \u003c
// and \u003e.
func TestDataOutputKeepsHTMLCharacters(t *testing.T) {
	t.Parallel()

	t.Run("ConvertToJSON", func(t *testing.T) {
		t.Parallel()
		out := runDataConvert(t, map[string]any{
			"from": "csv",
			"to":   "json",
			"data": "note\na&b <x>\n",
		})
		assert.Contains(t, out.String(), `"note": "a&b <x>"`)
	})

	t.Run("PickRawObject", func(t *testing.T) {
		t.Parallel()
		out := runDataPick(t, map[string]any{
			"from":   "json",
			"select": ".o",
			"raw":    true,
			"data":   `{"o":{"k":"a&b <x>"}}`,
		})
		assert.Equal(t, "{\"k\":\"a&b <x>\"}\n", out.String())
	})

	t.Run("ConvertNestedValueToCSV", func(t *testing.T) {
		t.Parallel()
		out := runDataConvert(t, map[string]any{
			"from": "json",
			"to":   "csv",
			"data": `[{"o":{"k":"a&b <x>"}}]`,
		})
		assert.Contains(t, out.String(), `a&b <x>`)
	})
}
