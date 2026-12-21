// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A line of the longest length is read, its line end not counted, and a
// longer line is dropped with the next line read.
func TestEachLineLimit(t *testing.T) {
	t.Parallel()
	longest := strings.Repeat("a", maxStreamLine)
	stdout := io.MultiReader(strings.NewReader(longest), strings.NewReader("\n"),
		strings.NewReader(longest), strings.NewReader("a\nend"))
	var lines []int
	drops := 0
	err := eachLine(stdout, func(line []byte) { lines = append(lines, len(line)) }, func() { drops++ })
	require.NoError(t, err)
	assert.Equal(t, []int{maxStreamLine, len("end")}, lines)
	assert.Equal(t, 1, drops)
}
