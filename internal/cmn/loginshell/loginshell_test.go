// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package loginshell

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// writeShell writes an executable shell script with body and returns its
// path. Dagu passes the script it runs as the fourth argument, after -l -i -c.
func writeShell(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "shell")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700))
	return path
}

func TestPATHFromProfile(t *testing.T) {
	home := t.TempDir()
	tools := filepath.Join(home, "tools")
	require.NoError(t, os.WriteFile(filepath.Join(home, ".profile"), []byte("export PATH=\""+tools+":$PATH\"\n"), 0o600))
	t.Setenv("HOME", home)

	path, err := PATH(context.Background(), "/bin/sh")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(path, tools+":"), "PATH %q", path)
}

// Startup files print text and the shell exits with an error, as an
// interactive shell without a terminal often does; only the PATH counts.
func TestPATHIgnoresOtherOutput(t *testing.T) {
	shell := writeShell(t, `echo "welcome"
PATH=/opt/tools/bin:/usr/bin:/bin
eval "$4"
echo "bye"
exit 1`)

	path, err := PATH(context.Background(), shell)
	require.NoError(t, err)
	require.Equal(t, "/opt/tools/bin:/usr/bin:/bin", path)
}

// A PATH without /usr/bin is still read, since reading it must not depend on
// the PATH.
func TestPATHWithoutSystemDirectories(t *testing.T) {
	shell := writeShell(t, `PATH=/opt/custom-tools
eval "$4"`)

	path, err := PATH(context.Background(), shell)
	require.NoError(t, err)
	require.Equal(t, "/opt/custom-tools", path)
}

// Whitespace is part of a directory name, so the PATH comes back exactly as
// the shell set it.
func TestPATHKeepsWhitespace(t *testing.T) {
	shell := writeShell(t, `PATH="/opt/my tools :/usr/bin:/bin "
eval "$4"`)

	path, err := PATH(context.Background(), shell)
	require.NoError(t, err)
	require.Equal(t, "/opt/my tools :/usr/bin:/bin ", path)
}

func TestPATHMarksResolution(t *testing.T) {
	shell := writeShell(t, `PATH="/resolving-$DAGU_RESOLVING_ENVIRONMENT:/usr/bin:/bin"
eval "$4"`)

	path, err := PATH(context.Background(), shell)
	require.NoError(t, err)
	require.Equal(t, "/resolving-1:/usr/bin:/bin", path)
}

func TestPATHFailures(t *testing.T) {
	tests := []struct {
		name  string
		shell string
		want  string
	}{
		{name: "relative shell", shell: "zsh", want: "not an absolute path"},
		{name: "missing shell", shell: "/nonexistent/shell", want: "run login shell"},
		{name: "no PATH printed", shell: writeShell(t, "echo hello"), want: "printed no PATH"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := PATH(context.Background(), tt.shell)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// A process that a startup file leaves in the background ends with the
// shell, so each start of Dagu leaves none behind.
func TestPATHEndsBackgroundProcesses(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	shell := writeShell(t, `sleep 60 &
echo $! > `+pidFile+`
PATH=/usr/bin:/bin
eval "$4"`)

	path, err := PATH(context.Background(), shell)
	require.NoError(t, err)
	require.Equal(t, "/usr/bin:/bin", path)
	requireProcessEnds(t, pidFile)
}

// A shell that hangs is ended together with the processes it started, and
// PATH returns once the deadline passes.
func TestPATHEndsHangingShell(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	shell := writeShell(t, `sleep 60 &
echo $! > `+pidFile+`
wait`)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := PATH(ctx, shell)
	require.ErrorContains(t, err, "printed no PATH within")
	require.Less(t, time.Since(start), 5*time.Second)
	requireProcessEnds(t, pidFile)
}

// requireProcessEnds fails the test unless the process whose ID pidFile holds
// has ended.
func requireProcessEnds(t *testing.T, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return syscall.Kill(pid, 0) == syscall.ESRCH
	}, 5*time.Second, 50*time.Millisecond, "the background process of the shell still runs")
}
