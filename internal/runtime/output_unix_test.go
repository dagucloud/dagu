// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A program of a sandbox, such as an earlier attempt of the step, can replace
// the redirect file of a sandboxed step, or a folder above it, in a folder
// that Dagu shared with it, with a symbolic link to another place on the
// host.
func TestSandboxedRedirectRefusesSymbolicLinks(t *testing.T) {
	ctx := config.WithConfig(context.Background(), &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	outside := t.TempDir()
	shared, err := SandboxFolders(ctx).Share(dir)
	require.NoError(t, err)
	require.NoError(t, shared.Close())
	bashrc := filepath.Join(outside, ".bashrc")
	require.NoError(t, os.WriteFile(bashrc, []byte("host"), 0o600))
	require.NoError(t, os.Symlink(bashrc, filepath.Join(dir, "build.log")))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "logs")))
	step := ir.Step{Name: "build", InheritsSandbox: true}

	for _, path := range []string{filepath.Join(dir, "build.log"), filepath.Join(dir, "logs", "new", "build.log")} {
		for _, artifact := range []bool{false, true} {
			var oc OutputCoordinator
			_, err := oc.setupFile(ctx, step, path, artifact)
			require.ErrorContains(t, err, "is a symbolic link in "+dir, path)
		}
	}
	data, err := os.ReadFile(bashrc)
	require.NoError(t, err)
	assert.Equal(t, "host", string(data))
	_, err = os.Stat(filepath.Join(outside, "new"))
	assert.ErrorIs(t, err, os.ErrNotExist)

	// A missing folder of a redirect is still made.
	var oc OutputCoordinator
	file, err := oc.setupFile(ctx, step, filepath.Join(dir, "out", "build.log"), false)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}
