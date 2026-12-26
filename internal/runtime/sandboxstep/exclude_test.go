// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package sandboxstep

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// A folder that the sandbox finds at a path in another shared folder has its
// place made there on this host, below no link that a sandbox can have left.
func TestMakeMountPoints(t *testing.T) {
	folders := sandbox.NewFolders(t.TempDir())
	work, config, state := t.TempDir(), t.TempDir(), t.TempDir()
	shares := []owner.Share{
		{Path: "/work/config/state/x", Source: state},
		{Path: "/work", Source: work},
		{Path: "/work/config", Source: config},
		{Path: "/root/.claude/projects/x", Source: state},
	}
	require.NoError(t, makeMountPoints(folders, shares))
	assert.DirExists(t, filepath.Join(work, "config"))
	assert.NoDirExists(t, filepath.Join(work, "config", "state"))
	assert.DirExists(t, filepath.Join(config, "state", "x"))

	outside := t.TempDir()
	require.NoError(t, os.RemoveAll(filepath.Join(config, "state")))
	require.NoError(t, os.Symlink(outside, filepath.Join(config, "state")))
	require.ErrorContains(t, makeMountPoints(folders, shares), "is a symbolic link")
	assert.NoDirExists(t, filepath.Join(outside, "x"))
}

func TestMakeExcluded(t *testing.T) {
	folders := sandbox.NewFolders(t.TempDir())
	t.Run("MakesMissingFolders", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "node_modules"), 0o750))

		require.NoError(t, makeExcluded(folders, dir, []string{"node_modules", ".venv", "web/node_modules"}))
		for _, entry := range []string{"node_modules", ".venv", "web/node_modules"} {
			info, err := os.Stat(filepath.Join(dir, entry))
			require.NoError(t, err)
			assert.True(t, info.IsDir(), entry)
		}
	})
	t.Run("RefusesFile", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".venv"), nil, 0o600))

		err := makeExcluded(folders, dir, []string{".venv"})
		require.ErrorContains(t, err, "not a directory")
	})
	// A link below the working directory is refused before any sandbox
	// shared the folder.
	t.Run("RefusesSymbolicLink", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "node_modules")))

		err := makeExcluded(folders, dir, []string{"node_modules"})
		require.ErrorContains(t, err, "is a symbolic link")
	})
	t.Run("RefusesFolderThroughSymbolicLink", func(t *testing.T) {
		dir, outside := t.TempDir(), t.TempDir()
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))

		require.ErrorContains(t, makeExcluded(folders, dir, []string{"web/node_modules"}), "is a symbolic link")
		_, err := os.Stat(filepath.Join(outside, "node_modules"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
	// The working directory passes through a link of the host.
	t.Run("FollowsLinkAboveWorkingDirectory", func(t *testing.T) {
		dir, project := t.TempDir(), t.TempDir()
		require.NoError(t, os.Symlink(project, filepath.Join(dir, "web")))

		require.NoError(t, makeExcluded(folders, filepath.Join(dir, "web"), []string{"node_modules"}))
		assert.DirExists(t, filepath.Join(project, "node_modules"))
	})
}
