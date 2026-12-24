// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBoundedLog checks that the log empties its file when it starts, and
// starts the file anew with a notice once a write would take it over its
// bound, so that the file holds the newest lines. Of a write that does not
// fit beside the notice, the end is kept.
func TestBoundedLog(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "owner.log")
	require.NoError(t, os.WriteFile(path, []byte("the log of the last owner\n"), 0o600))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	l, err := startLog(file, 64)
	require.NoError(t, err)

	const notice = "The log reached 64 bytes, and started anew.\n"
	full := strings.Repeat("a", 50) + "\n"
	long := strings.Repeat("b", 29) + "\n"
	for _, tc := range []struct {
		write, want string
	}{
		{"first\n", "first\n"},
		{full, "first\n" + full},
		{"newest!\n", notice + "newest!\n"},
		{long, notice + long[len(long)-(64-len(notice)):]},
	} {
		n, err := l.Write([]byte(tc.write))
		require.NoError(t, err)
		assert.Equal(t, len(tc.write), n)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, tc.want, string(data))
	}
}
