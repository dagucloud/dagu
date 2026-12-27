// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestForget checks that init deletes what the sandbox keeps for the
// folders that the host removed, and only that, and follows no link that a
// program put among them.
func TestForget(t *testing.T) {
	keep, outside := tempDir(t), tempDir(t)
	s := newShares(tempDir(t), keep)
	kept := func(dir string) string { return filepath.Join(keep, keptName(dir), "node_modules") }
	for _, dir := range []string{"/w/gone", "/w/kept"} {
		require.NoError(t, os.MkdirAll(filepath.Join(kept(dir), "pkg"), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(outside, "file"), nil, 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(kept("/w/gone"), "link")))

	forgot, err := s.forget([]string{"/w/gone", "/w/none"})
	require.NoError(t, err)
	assert.Equal(t, []string{"/w/gone", "/w/none"}, forgot)
	assert.NoDirExists(t, kept("/w/gone"))
	require.NoError(t, s.emptyTrash())
	assertNames(t, filepath.Join(keep, trashName))
	assert.DirExists(t, filepath.Join(kept("/w/kept"), "pkg"))
	assert.FileExists(t, filepath.Join(outside, "file"))
}
