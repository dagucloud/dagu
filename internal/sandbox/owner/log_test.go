// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBoundedLog checks that the log takes writes up to its bound, says once
// that it is full, and drops later writes, also small ones.
func TestBoundedLog(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	l := newBoundedLog(&out, 8)
	for _, text := range []string{"1234", "5678", "9", "a"} {
		n, err := l.Write([]byte(text))
		require.NoError(t, err)
		assert.Equal(t, len(text), n)
	}
	assert.Equal(t, "12345678\nThe log reached 8 bytes, and drops what comes after until the owner ends.\n", out.String())
}
