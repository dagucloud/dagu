// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGlobIn(t *testing.T) {
	t.Parallel()

	// Glob characters in dir are part of its name.
	dir := filepath.Join(t.TempDir(), "data[1]")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "2026"), 0o750))
	for _, name := range []string{"b.log", "a.log", "c.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "2026", name), nil, 0o600))
	}

	matches, err := GlobIn(dir, "*/*.log")
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, "2026", "a.log"), filepath.Join(dir, "2026", "b.log")}, matches)

	_, err = GlobIn(filepath.Join(dir, "2026"), "../*/*.log")
	require.ErrorIs(t, err, fs.ErrInvalid)
}
