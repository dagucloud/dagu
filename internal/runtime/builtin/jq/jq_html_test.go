// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package jq

import (
	"bytes"
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Output keeps &, < and > as they are, as jq does, instead of writing them
// as \u0026, \u003c and \u003e.
func TestJQExecutorKeepsHTMLCharacters(t *testing.T) {
	t.Parallel()

	const script = `{"url": "https://example.test/?a=1&b=2", "tag": "<b>"}`
	for _, tc := range []struct {
		name  string
		query string
		raw   bool
		want  string
	}{
		{"StringJSON", ".url", false, "\"https://example.test/?a=1&b=2\"\n"},
		{"ObjectJSON", "{tag}", false, "{\n    \"tag\": \"<b>\"\n}\n"},
		{"ObjectRaw", "{tag}", true, "{\"tag\":\"<b>\"}\n"},
		{"ArrayRaw", "[.url]", true, "[\"https://example.test/?a=1&b=2\"]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			step := ir.Step{
				Commands:       []ir.CommandEntry{{CmdWithArgs: tc.query}},
				Script:         script,
				ExecutorConfig: ir.ExecutorConfig{Type: "jq", Config: map[string]any{"raw": tc.raw}},
			}
			ctx := context.Background()
			exec, err := newJQ(ctx, step)
			require.NoError(t, err)
			var stdout, stderr bytes.Buffer
			exec.SetStdout(&stdout)
			exec.SetStderr(&stderr)

			require.NoError(t, exec.Run(ctx))
			assert.Equal(t, tc.want, stdout.String())
		})
	}
}
