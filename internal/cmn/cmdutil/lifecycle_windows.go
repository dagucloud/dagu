// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package cmdutil

import (
	"errors"
	"os"
	"os/exec"
	"unsafe"

	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"golang.org/x/sys/windows"
)

type windowsManagedProcess struct {
	job         windows.Handle
	root        windows.Handle
	rootStarted int64
	assigned    bool
	degraded    bool
	released    bool
	releaseErr  error
}

func newManagedPlatformProcess() managedPlatformProcess {
	return &windowsManagedProcess{}
}

func (p *windowsManagedProcess) prepare(*exec.Cmd) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		p.degraded = true
		return nil
	}

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), //nolint:gosec // SetInformationJobObject takes the struct address as a uintptr.
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		p.degraded = true
		return nil
	}

	p.job = job
	return nil
}

func (p *windowsManagedProcess) afterStart(cmd *exec.Cmd) error {
	if p.job == 0 || cmd == nil || cmd.Process == nil {
		p.degraded = true
		return nil
	}

	var assignErr error
	if err := cmd.Process.WithHandle(func(handle uintptr) {
		procHandle := windows.Handle(handle)
		assignErr = windows.AssignProcessToJobObject(p.job, procHandle)
		if assignErr == nil {
			if started, ok := procutil.HandleStartTime(procHandle); ok {
				cur := windows.CurrentProcess()
				var dup windows.Handle
				if err := windows.DuplicateHandle(cur, procHandle, cur, &dup, windows.PROCESS_QUERY_LIMITED_INFORMATION, false, 0); err == nil {
					p.root = dup
					p.rootStarted = started
				}
			}
		}
	}); err != nil {
		assignErr = err
	}
	if assignErr != nil {
		p.degraded = true
		return nil
	}
	p.assigned = true
	return nil
}

func (p *windowsManagedProcess) stop(cmd *exec.Cmd, req StopRequest) (StopOutcome, error) {
	outcome := StopOutcome{
		RequestedMode: req.Intent.Mode,
		AppliedMode:   TerminationModeForce,
		Mechanism:     StopMechanismProcessTree,
		Contained:     false,
		Partial:       p.degraded,
		Reason:        req.Reason,
	}
	if cmd == nil || cmd.Process == nil {
		outcome.AppliedMode = req.Intent.Mode
		outcome.Mechanism = StopMechanismNone
		outcome.Contained = true
		return outcome, nil
	}
	// Release closed the job, which ended every process in it. The root's ID
	// may name another process by now, so nothing is stopped by it.
	if p.released {
		outcome.AppliedMode = req.Intent.Mode
		outcome.Mechanism = StopMechanismNone
		outcome.Contained = !p.degraded
		return outcome, nil
	}
	pid := uint32(cmd.Process.Pid) //nolint:gosec // Windows process IDs are DWORDs and always fit in uint32.
	if p.job != 0 && p.assigned {
		outcome.Mechanism = StopMechanismJobObject
		outcome.Contained = true
		if err := windows.TerminateJobObject(p.job, 1); err == nil {
			// Children spawned between cmd.Start and AssignProcessToJobObject
			// are outside the job; sweep the held root tree to terminate them.
			swept, treeErr := p.sweepRootTree(cmd, pid)
			if !swept || treeErr != nil {
				outcome.Contained = false
				outcome.Partial = true
				return outcome, treeErr
			}
			return outcome, nil
		} else if fallbackErr := killProcessTree(pid); fallbackErr != nil {
			outcome.Mechanism = StopMechanismProcessTree
			outcome.Contained = false
			outcome.Partial = true
			return outcome, errors.Join(err, fallbackErr)
		}
		outcome.Mechanism = StopMechanismProcessTree
		outcome.Contained = false
		outcome.Partial = true
		return outcome, nil
	}
	if err := killProcessTree(pid); err != nil {
		return outcome, err
	}
	return outcome, nil
}

func (p *windowsManagedProcess) release() error {
	if p == nil || p.released {
		if p == nil {
			return nil
		}
		return p.releaseErr
	}
	p.released = true
	if p.job != 0 {
		p.releaseErr = windows.CloseHandle(p.job)
		p.job = 0
	}
	if p.root != 0 {
		if err := windows.CloseHandle(p.root); p.releaseErr == nil {
			p.releaseErr = err
		}
		p.root = 0
	}
	return p.releaseErr
}

// sweepRootTree walks cmd's descendants using the duplicated root handle kept
// until release, so a concurrent Wait closing cmd.Process cannot hide pre-job
// children or allow PID reuse. Falls back to cmd.Process.WithHandle when no
// handle was captured. It reports whether the root tree walk ran.
func (p *windowsManagedProcess) sweepRootTree(cmd *exec.Cmd, pid uint32) (bool, error) {
	if p.root != 0 && pid != 0 {
		return true, killHeldTree(pid, p.rootStarted)
	}
	return killCommandTree(cmd)
}

// killCommandTree walks cmd's descendants while holding cmd.Process's handle
// open so a reused PID can never be targeted. It reports false when the handle
// is already closed (for example after Wait returned) or its start time cannot
// be read.
func killCommandTree(cmd *exec.Cmd) (bool, error) {
	if cmd == nil || cmd.Process == nil {
		return false, nil
	}
	pid := uint32(cmd.Process.Pid) //nolint:gosec // Windows process IDs are DWORDs and always fit in uint32.
	if pid == 0 {
		return false, nil
	}
	var swept bool
	var treeErr error
	if err := cmd.Process.WithHandle(func(handle uintptr) {
		if started, ok := procutil.HandleStartTime(windows.Handle(handle)); ok {
			swept = true
			treeErr = killHeldTree(pid, started)
		}
	}); err != nil {
		return false, nil
	}
	return swept, treeErr
}

// TerminateProcessGroup stops the process tree on Windows systems according to
// the requested lifecycle intent.
func TerminateProcessGroup(cmd *exec.Cmd, intent TerminationIntent) error {
	_, err := NewManagedProcess(cmd).Stop(StopRequest{Intent: intent})
	return err
}

// KillProcessGroup kills the process and its subprocess tree on Windows systems.
//
// Deprecated: use TerminateProcessGroup with a TerminationIntent.
func KillProcessGroup(cmd *exec.Cmd, sig os.Signal) error {
	return TerminateProcessGroup(cmd, TerminationFromSignal(sig))
}

// TerminateMultipleProcessGroups stops multiple process trees on Windows systems.
func TerminateMultipleProcessGroups(cmds map[string]*exec.Cmd, intent TerminationIntent) error {
	var lastErr error
	for _, cmd := range cmds {
		if err := TerminateProcessGroup(cmd, intent); err != nil {
			lastErr = err
		}
	}
	return lastErr
}

// KillMultipleProcessGroups kills multiple processes on Windows systems.
//
// Deprecated: use TerminateMultipleProcessGroups with a TerminationIntent.
func KillMultipleProcessGroups(cmds map[string]*exec.Cmd, sig os.Signal) error {
	return TerminateMultipleProcessGroups(cmds, TerminationFromSignal(sig))
}
