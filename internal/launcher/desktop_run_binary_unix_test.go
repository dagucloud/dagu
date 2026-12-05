// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package launcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// A command launched in desktop mode gets the profile of the launching
// process and inherits its lease, which holds the copy for as long as the
// command runs, also after the launching process released its own.
func TestLaunchPassesRunBinaryLease(t *testing.T) {
	binary := useRunBinary(t, writeBuild(t, "build"), filepath.Join(t.TempDir(), "run-binaries"))
	PassRunProfile("DAGU_TEST_PROFILE=passed")
	t.Cleanup(func() { runProfile.Store(nil) })
	out := filepath.Join(t.TempDir(), "out")

	started, err := StartProcess(context.Background(), CmdSpec{
		Executable: "/bin/sh",
		Args:       []string{"-c", `printf '%s %s' "$DAGU_TEST_PROFILE" "$` + leaseFDVariable + `" > "$1" && exec sleep 60`, "sh", out},
		Env:        os.Environ(),
	})
	require.NoError(t, err)
	stop := func() {
		_ = syscall.Kill(started.PID, syscall.SIGKILL)
		<-started.Done
	}
	t.Cleanup(stop)
	require.Eventually(t, func() bool {
		content, err := os.ReadFile(out) //nolint:gosec // test-owned file
		return err == nil && string(content) == "passed 3"
	}, 10*time.Second, 20*time.Millisecond)

	releaseRunBinaryLease()
	folder := filepath.Dir(binary)
	removeUnleased(folder, binary)
	require.FileExists(t, binary, "the launched command holds the lease")

	stop()
	removeUnleased(folder, binary)
	assert.NoDirExists(t, folder)
}

// A launched command keeps the lease that it inherits until it exits, and
// the processes that it starts otherwise, such as steps, do not inherit it.
func TestKeepRunBinaryLease(t *testing.T) {
	binary := useRunBinary(t, writeBuild(t, "build"), filepath.Join(t.TempDir(), "run-binaries"))
	// Stands in for the descriptor that a launched command inherits, which
	// is not closed on exec.
	fd, err := unix.Dup(int(runBinaryLease.Load().Fd())) //nolint:gosec // A file descriptor fits in an int.
	require.NoError(t, err)
	releaseRunBinaryLease()
	t.Setenv(leaseFDVariable, strconv.Itoa(fd))

	KeepRunBinaryLease()

	_, ok := os.LookupEnv(leaseFDVariable)
	assert.False(t, ok, "the process removes the variable")
	folder := filepath.Dir(binary)
	removeUnleased(folder, binary)
	require.FileExists(t, binary, "the process keeps the lease")

	step := exec.Command("sleep", "60")
	require.NoError(t, step.Start())
	t.Cleanup(func() {
		_ = step.Process.Kill()
		_ = step.Wait()
	})
	releaseRunBinaryLease()
	removeUnleased(folder, binary)
	assert.NoDirExists(t, folder, "a process that it started holds no lease")
}
