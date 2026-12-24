// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandboxstep

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Sandboxes run on Linux only, where a program of one can put a symbolic link
// in a shared folder.
func TestMakeExcluded(t *testing.T) {
	t.Run("MakesMissingFolders", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "node_modules"), 0o750))

		require.NoError(t, makeExcluded(dir, []string{"node_modules", ".venv", "web/node_modules"}))
		for _, entry := range []string{"node_modules", ".venv", "web/node_modules"} {
			info, err := os.Stat(filepath.Join(dir, entry))
			require.NoError(t, err)
			assert.True(t, info.IsDir(), entry)
		}
	})
	t.Run("RefusesFile", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".venv"), nil, 0o600))

		err := makeExcluded(dir, []string{".venv"})
		require.ErrorContains(t, err, "not a directory")
	})
	t.Run("RefusesSymbolicLink", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "node_modules")))

		err := makeExcluded(dir, []string{"node_modules"})
		require.ErrorContains(t, err, "is a symbolic link")
	})
	t.Run("RefusesFolderThroughSymbolicLink", func(t *testing.T) {
		dir, outside := t.TempDir(), t.TempDir()
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))

		require.ErrorContains(t, makeExcluded(dir, []string{"web/node_modules"}), "is a symbolic link")
		_, err := os.Stat(filepath.Join(outside, "node_modules"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
	// An earlier step replaced the working directory with a link to another
	// folder of the host.
	t.Run("RefusesWorkingDirectoryThroughSymbolicLink", func(t *testing.T) {
		dir, outside := t.TempDir(), t.TempDir()
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))

		require.ErrorContains(t, makeExcluded(filepath.Join(dir, "web"), []string{"node_modules"}), "is a symbolic link")
		_, err := os.Stat(filepath.Join(outside, "node_modules"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
}
