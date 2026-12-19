// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package redis_test

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	redisexec "github.com/dagucloud/dagu/v2/internal/runtime/builtin/redis"
)

// A result keeps &, < and > in json and jsonl output instead of being written
// as \u0026, \u003c and \u003e.
func TestResultWriter_KeepsHTMLCharacters(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		format string
		value  any
		want   string
	}{
		{"JSON", "json", []string{"a&b <x>"}, `"a&b <x>"`},
		{"JSONL", "jsonl", []string{"a&b <x>"}, "\"a&b <x>\"\n"},
		{"JSONLScalar", "jsonl", "a&b <x>", "\"a&b <x>\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			writer := redisexec.NewResultWriter(&buf, tc.format, "null")
			require.NoError(t, writer.Write(tc.value))
			require.NoError(t, writer.Flush())

			assert.Contains(t, buf.String(), tc.want)
		})
	}
}
