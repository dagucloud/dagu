// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sql_test

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sqlexec "github.com/dagucloud/dagu/v2/internal/runtime/builtin/sql"
)

// A value keeps &, < and > in json and jsonl output instead of being written
// as \u0026, \u003c and \u003e.
func TestJSONWritersKeepHTMLCharacters(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		new  func(*bytes.Buffer) sqlexec.ResultWriter
		want string
	}{
		{"JSON", func(b *bytes.Buffer) sqlexec.ResultWriter { return sqlexec.NewJSONWriter(b, "null") }, `"note": "a&b <x>"`},
		{"JSONL", func(b *bytes.Buffer) sqlexec.ResultWriter { return sqlexec.NewJSONLWriter(b, "null") }, `"note":"a&b <x>"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			writer := tc.new(&buf)
			require.NoError(t, writer.WriteHeader([]string{"note"}))
			require.NoError(t, writer.WriteRow([]any{"a&b <x>"}))
			require.NoError(t, writer.Close())

			assert.Contains(t, buf.String(), tc.want)
		})
	}
}
