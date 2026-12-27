// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package sandboxstep

import (
	"context"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/sandbox/clicache"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// A step and the shells of a sandbox hold each build of an agent CLI that
// they take, so that Dagu deletes none of them until they end and release
// them.
func TestHeldCLIs(t *testing.T) {
	host := storage.Host{Dir: t.TempDir()}
	release := agentcli.ReleaseOf("claude")
	build, ok := release.Build(goruntime.GOARCH, agentcli.LibcMusl)
	require.True(t, ok)
	placeBuild(t, host, "claude", build)

	step := &Sandbox{host: host, log: io.Discard}
	program, err := step.addCLI(context.Background(), "claude", agentcli.LibcMusl)
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Dir(program)}, step.tools)
	shell := &ShellSandbox{host: host, log: io.Discard}
	dirs, err := shell.addCLIs(context.Background(), agentcli.LibcMusl, "")
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Dir(program)}, dirs)

	for _, held := range [][]*clicache.Held{step.clis, shell.clis} {
		require.False(t, removeBuild(t, host))
		require.NoError(t, releaseCLIs(held))
	}
	require.True(t, removeBuild(t, host))
}

// placeBuild puts build, a build of the CLI name, in place on host, as a
// download leaves it, so that none is downloaded.
func placeBuild(t *testing.T, host storage.Host, name string, build agentcli.Build) {
	t.Helper()
	folder := filepath.Join(host.Dir, "clis", build.SHA256)
	require.NoError(t, os.MkdirAll(folder, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(folder, name), nil, 0o755)) //nolint:gosec // a program of the test
}

// removeBuild deletes the only build on host unless a step or a shell holds
// it, and reports whether it is gone.
func removeBuild(t *testing.T, host storage.Host) bool {
	t.Helper()
	clis := filepath.Join(host.Dir, "clis")
	stored, err := clicache.List(clis)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	gone, err := clicache.Remove(clis, stored[0])
	require.NoError(t, err)
	return gone
}
