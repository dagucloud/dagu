// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package launcher

import (
	"fmt"
	"os/exec"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// procIsProcessInJob is IsProcessInJob of kernel32, which x/sys/windows
// does not wrap.
var procIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// breakawayFromJob makes each command launched afterwards leave the job
// objects of this process.
var breakawayFromJob atomic.Bool

// LaunchOutsideJobs reports whether this process runs inside no job object,
// so that ending a job ends no command it launches. When it does, each
// command it launches afterwards also breaks away from a job that this
// process joins later, and fails to start where that job forbids it.
func LaunchOutsideJobs() (bool, error) {
	inJob, err := isInJob(windows.CurrentProcess())
	if err != nil || inJob {
		return false, err
	}
	breakawayFromJob.Store(true)
	return true, nil
}

// isInJob reports whether process runs inside a job object.
func isInJob(process windows.Handle) (bool, error) {
	var result int32
	ok, _, err := procIsProcessInJob.Call(uintptr(process), 0, uintptr(unsafe.Pointer(&result))) //nolint:gosec // Win32 takes the result address as uintptr
	if ok == 0 {
		return false, fmt.Errorf("check for a job object: %w", err)
	}
	return result != 0, nil
}

// launchOutsideJobs has cmd break away from the job objects of this process
// once LaunchOutsideJobs found it in none.
func launchOutsideJobs(cmd *exec.Cmd) {
	if !breakawayFromJob.Load() {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_BREAKAWAY_FROM_JOB
}
