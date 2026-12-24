// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A program of a sandbox, such as an earlier attempt of the step, can replace
// the redirect file of a sandboxed step, or a folder above it, with a
// symbolic link to another place on the host. Sandboxes run on Linux only.
func TestSandboxedRedirectRefusesSymbolicLinks(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	bashrc := filepath.Join(outside, ".bashrc")
	require.NoError(t, os.WriteFile(bashrc, []byte("host"), 0o600))
	require.NoError(t, os.Symlink(bashrc, filepath.Join(dir, "build.log")))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "logs")))
	step := ir.Step{Name: "build", InheritsSandbox: true}

	for _, path := range []string{filepath.Join(dir, "build.log"), filepath.Join(dir, "logs", "new", "build.log")} {
		for _, artifact := range []bool{false, true} {
			var oc OutputCoordinator
			_, err := oc.setupFile(context.Background(), step, path, artifact)
			require.ErrorContains(t, err, "is a symbolic link", path)
		}
	}
	data, err := os.ReadFile(bashrc)
	require.NoError(t, err)
	assert.Equal(t, "host", string(data))
	_, err = os.Stat(filepath.Join(outside, "new"))
	assert.ErrorIs(t, err, os.ErrNotExist)

	// A missing folder of a redirect is still made.
	var oc OutputCoordinator
	file, err := oc.setupFile(context.Background(), step, filepath.Join(dir, "out", "build.log"), false)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}
