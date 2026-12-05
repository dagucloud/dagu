// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package launcher

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// runBinaryName is the name of the copy in the folder of its build.
const runBinaryName = "dagu.exe"

// leaseRunBinary opens binary. The open handle is the lease: Go opens files
// without delete sharing, so Windows refuses to remove binary while the
// handle stays open.
func leaseRunBinary(binary string) (*os.File, error) {
	return fileutil.Open(binary)
}

// removeUnleased removes folder, the folder of a copy, unless a lease holds
// binary, the copy. Windows refuses to remove a binary that a handle holds
// or a process runs, so one attempt tells: fileutil.Remove would wait
// seconds for such a binary. A folder without a binary holds an incomplete
// copy and goes too.
func removeUnleased(folder, binary string) {
	if err := os.Remove(binary); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return
	}
	_ = fileutil.RemoveAll(folder)
}

// passRunBinaryLease passes nothing: a command holds the binary it runs, so
// a run launched from a copy holds a lease on it while it runs.
func passRunBinaryLease(*exec.Cmd) {}

// KeepRunBinaryLease does nothing on Windows, where a run holds the copy it
// runs.
func KeepRunBinaryLease() {}
