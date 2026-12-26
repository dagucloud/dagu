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
	"golang.org/x/sys/unix"
)

// gitRoot returns the keeper of the git configuration of a new root folder
// of a sandbox, and the paths of its system configuration of git and of the
// file of the host's configuration.
func gitRoot(t *testing.T) (g *gitConfig, system, host string) {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "etc"), 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(root, ".dagu"), 0o755))
	return &gitConfig{root: root}, filepath.Join(root, systemGitConfig), filepath.Join(root, gitConfigFile)
}

func requireFile(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // a file of the test
	require.NoError(t, err)
	assert.Equal(t, text, string(data))
	info, err := os.Lstat(path)
	require.NoError(t, err)
	assert.Equal(t, mode, info.Mode(), path)
}

// The configuration of the host replaces the one before it, and the system
// configuration includes it once, before its own values, whose mode it
// keeps. A byte order mark stays first.
func TestKeepGitConfig(t *testing.T) {
	for _, tc := range []struct {
		name, system, want string
		mode               os.FileMode
	}{
		{name: "NoSystemConfig", want: gitInclude, mode: gitConfigMode},
		{name: "SystemConfig", system: "[user]\n\tname = Image\n", want: gitInclude + "[user]\n\tname = Image\n", mode: 0o600},
		{name: "ByteOrderMark", system: byteOrderMark + "[core]\n", want: byteOrderMark + gitInclude + "[core]\n", mode: 0o640},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, system, host := gitRoot(t)
			if tc.system != "" {
				require.NoError(t, os.WriteFile(system, []byte(tc.system), tc.mode))
			}

			require.NoError(t, g.keep("[user]\n\tname = First\n"))
			require.NoError(t, g.keep("[user]\n\tname = Host\n"))

			requireFile(t, host, "[user]\n\tname = Host\n", gitConfigMode)
			requireFile(t, system, tc.want, tc.mode)
		})
	}
}

// Init changes no file through a symbolic link that a program made, nor
// /etc/gitconfig while git holds its lock.
func TestKeepGitConfigRefuses(t *testing.T) {
	t.Run("SystemConfigLink", func(t *testing.T) {
		g, system, _ := gitRoot(t)
		target := filepath.Join(t.TempDir(), "gitconfig")
		require.NoError(t, os.WriteFile(target, []byte("[core]\n"), 0o644))
		require.NoError(t, os.Symlink(target, system))

		require.EqualError(t, g.keep("[user]\n"), "/etc/gitconfig is a symbolic link")
		requireFile(t, target, "[core]\n", 0o644)
	})
	t.Run("EtcLink", func(t *testing.T) {
		g, system, _ := gitRoot(t)
		elsewhere := t.TempDir()
		require.NoError(t, os.Remove(filepath.Dir(system)))
		require.NoError(t, os.Symlink(elsewhere, filepath.Dir(system)))

		require.ErrorIs(t, g.keep("[user]\n"), unix.ELOOP)
		assert.NoFileExists(t, filepath.Join(elsewhere, "gitconfig"))
	})
	t.Run("Locked", func(t *testing.T) {
		g, system, host := gitRoot(t)
		require.NoError(t, os.WriteFile(system, []byte("[core]\n"), 0o644))
		require.NoError(t, os.WriteFile(system+".lock", nil, 0o644))

		require.ErrorIs(t, g.keep("[user]\n"), unix.EEXIST)
		requireFile(t, system, "[core]\n", 0o644)
		assert.FileExists(t, system+".lock")
		requireFile(t, host, "[user]\n", gitConfigMode)
	})
	// A link at the file of the host's configuration is replaced, and not
	// followed.
	t.Run("HostConfigLink", func(t *testing.T) {
		g, _, host := gitRoot(t)
		target := filepath.Join(t.TempDir(), "x")
		require.NoError(t, os.WriteFile(target, nil, 0o644))
		require.NoError(t, os.Symlink(target, host))

		require.NoError(t, g.keep("[user]\n"))
		requireFile(t, host, "[user]\n", gitConfigMode)
		requireFile(t, target, "", 0o644)
	})
}
