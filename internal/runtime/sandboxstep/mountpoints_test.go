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
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
)

// A folder that the sandbox finds at a path in another shared folder has its
// place made there on this host, below no link that a sandbox can have left.
func TestMakeMountPoints(t *testing.T) {
	folders := sandbox.NewFolders(t.TempDir())
	work, config, state := t.TempDir(), t.TempDir(), t.TempDir()
	shares := []client.Share{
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
