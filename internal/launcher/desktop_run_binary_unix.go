// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package launcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// runBinaryName is the name of the copy in the folder of its build.
const runBinaryName = "dagu"

// leaseFDVariable names, to a command launched with a lease, the descriptor
// that holds it.
const leaseFDVariable = "_DAGU_INTERNAL_RUN_BINARY_LEASE"

// leaseRunBinary opens binary and takes a shared lock on it. The lock is
// the lease: it holds while the file stays open in this process or in a
// command that inherits it.
func leaseRunBinary(binary string) (*os.File, error) {
	file, err := fileutil.Open(binary)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_SH); err != nil { //nolint:gosec // A file descriptor fits in an int.
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// removeUnleased removes folder, the folder of a copy, unless a lease holds
// binary, the copy: a shared lock conflicts with the exclusive one it tries.
// A folder without a binary holds an incomplete copy and goes too.
func removeUnleased(folder, binary string) {
	file, err := fileutil.Open(binary)
	switch {
	case err == nil:
		defer func() { _ = file.Close() }()
		if unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil { //nolint:gosec // A file descriptor fits in an int.
			return
		}
	case !errors.Is(err, fs.ErrNotExist):
		return
	}
	_ = fileutil.RemoveAll(folder)
}

// passRunBinaryLease gives cmd the lease of this process, if it holds one.
// The command inherits the open file, and with it the lock, at the
// descriptor that leaseFDVariable names.
func passRunBinaryLease(cmd *exec.Cmd) {
	lease := runBinaryLease.Load()
	if lease == nil {
		return
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, lease)
	// Extra files follow standard input, output, and error.
	cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d", leaseFDVariable, 2+len(cmd.ExtraFiles)))
}

// KeepRunBinaryLease keeps the lease on the run binary that the process
// that launched this one passed, if any, until this process exits, and
// passes it to the commands this process launches. Other processes that
// this process starts, such as steps, do not inherit it.
func KeepRunBinaryLease() {
	value, ok := os.LookupEnv(leaseFDVariable)
	if !ok {
		return
	}
	_ = os.Unsetenv(leaseFDVariable)
	fd, err := strconv.Atoi(value)
	if err != nil {
		return
	}
	syscall.CloseOnExec(fd)
	runBinaryLease.Store(os.NewFile(uintptr(fd), "run binary lease")) //nolint:gosec // A file descriptor is not negative.
}
