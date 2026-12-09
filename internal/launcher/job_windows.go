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

// LaunchOutsideJobs reports whether ending a job object ends no command
// that this process launches: it runs inside no job object, or inside one
// that lets each process it starts leave the job without asking. Outside
// any job, each command it launches afterwards also asks to break away
// from a job that this process joins later.
func LaunchOutsideJobs() (bool, error) {
	inJob, err := isInJob(windows.CurrentProcess())
	if err != nil {
		return false, err
	}
	if inJob {
		return releasesChildren()
	}
	breakawayFromJob.Store(true)
	return true, nil
}

// releasesChildren reports whether the job object of this process, the
// innermost one when jobs nest, lets each process it starts leave the job
// without asking. Some Windows sessions place every process of the user in
// such a job.
func releasesChildren() (bool, error) {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	// A zero job handle queries the job of the calling process.
	err := windows.QueryInformationJobObject(0, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil) //nolint:gosec // the buffer is the structure the call fills
	if err != nil {
		return false, fmt.Errorf("read the limits of the job object: %w", err)
	}
	return info.BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK != 0, nil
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
