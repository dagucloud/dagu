// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A program of a sandbox, such as an earlier step, can replace the stdin file
// of a sandboxed step, or a folder above its working directory, with a
// symbolic link to another place on the host. Sandboxes run on Linux only.
func TestSandboxedStepRefusesSymbolicLinks(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	key := filepath.Join(outside, "id_ed25519")
	require.NoError(t, os.WriteFile(key, []byte("key"), 0o600))
	stdin := filepath.Join(dir, "input.txt")
	require.NoError(t, os.Symlink(key, stdin))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))
	workDir := filepath.Join(dir, "web", "app")

	sandboxed := &commandConfig{Sandboxed: true, Dir: workDir}
	_, err := sandboxed.openStdin(stdin)
	require.ErrorContains(t, err, "is a symbolic link")
	require.ErrorContains(t, sandboxed.makeDir(), "is a symbolic link")
	_, err = os.Stat(filepath.Join(outside, "app"))
	assert.ErrorIs(t, err, os.ErrNotExist)

	// A step on the host follows links as before.
	host := &commandConfig{Dir: workDir}
	file, err := host.openStdin(stdin)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	require.NoError(t, host.makeDir())
}
