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
