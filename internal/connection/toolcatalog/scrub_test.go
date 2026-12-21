// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// A path segment or a query value counts as a secret on its own only from
// 8 bytes. The whole path past the host and the whole query always count,
// where they end at a token boundary.
func TestScrubberResourceParts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, resource, text, want string
	}{
		{"ShortSegment", "https://h/mcp", "mcp_search uses the mcp server", "mcp_search uses the mcp server"},
		{"ShortQueryValue", "https://h/mcp?debug=1", "Returns 1 or 10 results", "Returns 1 or 10 results"},
		{"WholePath", "https://h/mcp", "See https://h/mcp/docs.", "See https://h*******/docs."},
		{"WholePathInsideToken", "https://h/mcp", "See /mcp-server", "See /mcp-server"},
		{"LongSegment", "https://h/v1/abcdefgh12/mcp", "Key abcdefgh12 and v1_tool", "Key ******* and v1_tool"},
		{"DecodedSegment", "https://h/v1/abcd%20efgh", "Key abcd efgh", "Key *******"},
		{"LongQueryValue", "https://h/mcp?debug=1&sig=long-secret", "Signed long-secret", "Signed *******"},
		{"WholeQuery", "https://h/mcp?debug=1", "Called with ?debug=1 here", "Called with ******* here"},
		{"EscapedWholeQuery", "https://h/mcp?a=1&b=2", `Called with ?a=1\u0026b=2 here`, "Called with ******* here"},
		{"EscapedWholeQueryInsideToken", "https://h/mcp?a=1&b=2", `Called with ?a=1\u0026b=2x`, `Called with ?a=1\u0026b=2x`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newScrubber(connection.StaticCredential{Resource: tt.resource})
			assert.Equal(t, tt.want, s.mask(tt.text))
			assert.Equal(t, tt.want != tt.text, s.holds(tt.text))
		})
	}
}

// Matches are found in the text as the server wrote it, and overlapping
// ones are masked once. A value that equals the mask is found too.
func TestScrubberMatches(t *testing.T) {
	t.Parallel()
	s := newScrubber(connection.StaticCredential{
		Resource: "https://h/mcp?sig=efghijkl",
		Token:    "abcdefgh",
		Headers:  map[string]string{"x-marker": "*******"},
	})
	assert.Equal(t, "Key ******* end", s.mask("Key abcdefghijkl end"))
	assert.True(t, s.holds("*******"))
	_, err := s.scrubJSON([]byte(`{"enum":["*******"]}`))
	assert.ErrorIs(t, err, errCatalogUnsafe)
}

// A whole path with any of its "/" escaped as "\/" in JSON is masked in
// free text and refused in a schema literal.
func TestScrubberEscapedSlash(t *testing.T) {
	t.Parallel()
	s := newScrubber(connection.StaticCredential{Resource: "https://h/v1/mcp"})
	for _, path := range []string{`\\/v1\\/mcp`, `\\/v1/mcp`, `/v1\\/mcp`} {
		schema, err := s.scrubJSON([]byte(`{"description":"See ` + path + ` here"}`))
		assert.NoError(t, err, path)
		assert.JSONEq(t, `{"description":"See ******* here"}`, string(schema), path)
		_, err = s.scrubJSON([]byte(`{"const":"` + path + `"}`))
		assert.ErrorIs(t, err, errCatalogUnsafe, path)
	}
}

// A JSON-escaped whole query is masked in free text and refused in a
// schema literal.
func TestScrubberEscapedWhole(t *testing.T) {
	t.Parallel()
	s := newScrubber(connection.StaticCredential{Resource: "https://h/mcp?a=1&b=2"})
	schema, err := s.scrubJSON([]byte(`{"description":"Called with ?a=1\\u0026b=2 here"}`))
	assert.NoError(t, err)
	assert.JSONEq(t, `{"description":"Called with ******* here"}`, string(schema))
	_, err = s.scrubJSON([]byte(`{"default":"?a=1\\u0026b=2"}`))
	assert.ErrorIs(t, err, errCatalogUnsafe)
}
