// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The loader does not read mcp entries yet, so these tests call the parser of
// the entries directly.

// An inline entry keeps its URL and headers as templates. A named entry has no
// URL: the MCP server entry of the AI page holds it.
func TestMCPEntries(t *testing.T) {
	t.Parallel()

	entries, err := parseMCPEntries([]any{
		map[string]any{"name": "docs", "url": "${DOCS_URL}", "headers": map[string]any{"Authorization": "Bearer ${DOCS_TOKEN}"}, "allow": []any{"search"}},
		map[string]any{"name": "tracker", "allow": []any{"open"}},
	}, "with.mcp_servers")
	require.NoError(t, err)
	require.Len(t, entries, 2)

	assert.Equal(t, ir.ToolEntryMCP, entries[0].Kind)
	assert.Equal(t, "${DOCS_URL}", entries[0].MCP.URL)
	assert.Equal(t, "Bearer ${DOCS_TOKEN}", entries[0].MCP.Headers["Authorization"])
	assert.Equal(t, []string{"search"}, entries[0].MCP.Allow)

	assert.True(t, entries[1].IsNamedMCP())
	assert.Equal(t, []string{"open"}, entries[1].MCP.Allow)
}

// An error names the path of the entry.
func TestMCPEntryErrors(t *testing.T) {
	t.Parallel()

	entry := func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	allow := []any{"t"}
	tests := []struct {
		name    string
		entries []any
		message string
	}{
		{"unknown key", []any{entry("name", "docs", "url", "http://x", "allow", allow, "if", "true")}, `[0]: unknown field "if"`},
		{"params", []any{entry("name", "docs", "url", "http://x", "allow", allow, "params", map[string]any{})}, `[0]: unknown field "params"`},
		{"no name", []any{entry("url", "http://x", "allow", allow)}, "name is required"},
		{"bad name", []any{entry("name", "Docs", "url", "http://x", "allow", allow)}, "must match"},
		{"empty url", []any{entry("name", "docs", "url", "", "allow", allow)}, "url must be a non-empty string"},
		{"url not text", []any{entry("name", "docs", "url", 5, "allow", allow)}, "url must be a non-empty string"},
		{"bad scheme", []any{entry("name", "docs", "url", "ftp://x", "allow", allow)}, "http or https"},
		{"named with headers", []any{entry("name", "docs", "headers", map[string]any{"A": "x"}, "allow", allow)}, "headers is not valid on an mcp entry with no url"},
		{"named with a long name", []any{entry("name", "a"+strings.Repeat("b", 64), "allow", allow)}, "name of an mcp entry with no url must match ^[a-z][a-z0-9-]{0,63}$"},
		{"no allow", []any{entry("name", "docs", "url", "http://x")}, "allow is required"},
		{"empty allow", []any{entry("name", "docs", "url", "http://x", "allow", []any{})}, "allow is required"},
		{"named dagu", []any{entry("name", "dagu", "allow", allow)}, "name of the tool bridge"},
		{"duplicate name", []any{entry("name", "docs", "url", "http://x", "allow", allow), entry("name", "docs", "url", "http://y", "allow", allow)}, `mcp name "docs" is also the name of with.mcp_servers[0]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseMCPEntries(tt.entries, "with.mcp_servers")
			require.Error(t, err)
			assert.Contains(t, err.Error(), "with.mcp_servers[")
			assert.Contains(t, err.Error(), tt.message)
		})
	}
}
