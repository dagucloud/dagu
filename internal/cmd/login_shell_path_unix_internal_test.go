// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/require"
)

func TestStartedByServiceManager(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	unit := env(map[string]string{"INVOCATION_ID": "6c1f"})
	names := func(pid int) string {
		return map[int]string{812: "systemd", 4242: "bash"}[pid]
	}
	tests := []struct {
		name   string
		goos   string
		ppid   int
		getenv func(string) string
		want   bool
	}{
		{name: "launchd parent", goos: "darwin", ppid: 1, getenv: env(nil), want: true},
		{name: "terminal on macOS", goos: "darwin", ppid: 4242, getenv: env(map[string]string{"XPC_SERVICE_NAME": "0"}), want: false},
		{name: "systemd system unit", goos: "linux", ppid: 1, getenv: unit, want: true},
		{name: "systemd user unit", goos: "linux", ppid: 812, getenv: unit, want: true},
		// A shell inherits INVOCATION_ID from the unit that started its
		// terminal, such as a tmux server, but systemd is not its parent.
		{name: "terminal under a unit", goos: "linux", ppid: 4242, getenv: unit, want: false},
		{name: "terminal on Linux", goos: "linux", ppid: 1, getenv: env(nil), want: false},
		{name: "other platform", goos: "freebsd", ppid: 1, getenv: unit, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, startedByServiceManager(tt.goos, tt.ppid, tt.getenv, names))
		})
	}
}

func TestMergePathLists(t *testing.T) {
	tests := []struct {
		name          string
		first, second string
		want          string
	}{
		{name: "first wins order", first: "/opt/homebrew/bin:/usr/bin", second: "/usr/bin:/bin", want: "/opt/homebrew/bin:/usr/bin:/bin"},
		{name: "drops empty entries", first: ":/a::/b", second: "/c:", want: "/a:/b:/c"},
		{name: "empty first", first: "", second: "/usr/bin:/bin", want: "/usr/bin:/bin"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, mergePathLists(tt.first, tt.second))
		})
	}
}

func TestApplyLoginShellPath(t *testing.T) {
	shell := filepath.Join(t.TempDir(), "shell")
	require.NoError(t, os.WriteFile(shell, []byte("#!/bin/sh\nPATH=/shell/bin:/usr/bin\neval \"$4\"\n"), 0o700))

	tests := []struct {
		name  string
		mode  string
		shell string
		want  string
		// prefix is set when the fallback directories, which depend on the
		// host, may follow want.
		prefix bool
	}{
		{name: "always", mode: config.LoginShellPathAlways, shell: shell, want: "/shell/bin:/usr/bin:/bin"},
		{name: "never", mode: config.LoginShellPathNever, shell: shell, want: "/usr/bin:/bin"},
		{name: "shell fails", mode: config.LoginShellPathAlways, shell: "relative", want: "/usr/bin:/bin", prefix: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PATH", "/usr/bin:/bin")
			t.Setenv("SHELL", tt.shell)
			cfg := &config.Config{Core: config.Core{
				LoginShellPath: tt.mode,
				BaseEnv:        config.NewBaseEnv([]string{"PATH=/usr/bin:/bin", "HOME=/home/u"}),
			}}

			applyLoginShellPath(context.Background(), cfg)

			if tt.prefix {
				require.Regexp(t, "^"+tt.want+"(:|$)", os.Getenv("PATH"))
			} else {
				require.Equal(t, tt.want, os.Getenv("PATH"))
			}
			require.Contains(t, cfg.Core.BaseEnv.AsSlice(), "PATH="+os.Getenv("PATH"))
			require.Contains(t, cfg.Core.BaseEnv.AsSlice(), "HOME=/home/u")
		})
	}
}
