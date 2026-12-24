// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package command

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// A program of a sandbox, as of an earlier step, can replace the stdin file
// of a sandboxed step, or a folder above its working directory, with a
// symbolic link to another place on the host, in a folder that Dagu shared
// with the sandbox. A link of the host itself is followed.
func TestSandboxedStepLinks(t *testing.T) {
	ctx := config.WithConfig(context.Background(), &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	dir, outside, project := tempDir(t), tempDir(t), tempDir(t)
	file, err := runtime.SandboxFolders(ctx).Share(dir)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	key := filepath.Join(outside, "id_ed25519")
	require.NoError(t, os.WriteFile(key, []byte("key"), 0o600))
	stdin := filepath.Join(dir, "input.txt")
	require.NoError(t, os.Symlink(key, stdin))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))
	workDir := filepath.Join(dir, "web", "app")

	sandboxed := &commandConfig{Ctx: ctx, Sandboxed: true, Dir: workDir}
	_, err = sandboxed.openStdin(stdin)
	require.ErrorContains(t, err, stdin+" is a symbolic link in "+dir+", which Dagu shared with a sandbox")
	require.ErrorContains(t, sandboxed.makeDir(), filepath.Join(dir, "web")+" is a symbolic link in "+dir)
	_, err = os.Stat(filepath.Join(outside, "app"))
	assert.ErrorIs(t, err, os.ErrNotExist)

	home := tempDir(t)
	require.NoError(t, os.Symlink(project, filepath.Join(home, "shop")))
	sandboxed = &commandConfig{Ctx: ctx, Sandboxed: true, Dir: filepath.Join(home, "shop", "app")}
	require.NoError(t, sandboxed.makeDir())
	assert.DirExists(t, filepath.Join(project, "app"))

	// A step on the host follows links as before.
	host := &commandConfig{Dir: workDir}
	file, err = host.openStdin(stdin)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	require.NoError(t, host.makeDir())
}

// tempDir returns a new folder with no symbolic link in its path, as /tmp
// is one on macOS.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}
