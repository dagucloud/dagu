// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package cmdutil

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"unsafe"

	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"golang.org/x/sys/windows"
)

type windowsManagedProcess struct {
	job        windows.Handle
	assigned   bool
	degraded   bool
	released   bool
	releaseErr error
}

func newManagedPlatformProcess() managedPlatformProcess {
	return &windowsManagedProcess{}
}

func (p *windowsManagedProcess) prepare(cmd *exec.Cmd) error {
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
	// A process that ran before it joined the job could start children outside
	// the job. It starts suspended, and afterStart resumes it inside the job.
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	return nil
}

func (p *windowsManagedProcess) afterStart(cmd *exec.Cmd) error {
	if p.job == 0 || cmd == nil || cmd.Process == nil {
		p.degraded = true
		return nil
	}

	var assignErr, resumeErr error
	if err := cmd.Process.WithHandle(func(handle uintptr) {
		process := windows.Handle(handle)
		assignErr = windows.AssignProcessToJobObject(p.job, process)
		resumeErr = resumeProcess(uint32(cmd.Process.Pid)) //nolint:gosec // Windows process IDs are DWORDs and always fit in uint32.
		// A canceled context can kill the process before it resumes. Wait
		// reports that end, so the start did not fail.
		if resumeErr != nil && !procutil.HandleIsAlive(process) {
			resumeErr = nil
		}
	}); err != nil {
		return err
	}
	p.assigned = assignErr == nil
	p.degraded = !p.assigned
	return resumeErr
}

// resumeProcess runs the process pid, which was created suspended. The caller
// holds the process open, so pid names no other process.
func resumeProcess(pid uint32) error {
	// exec.Cmd closes the thread handle that Windows returns with a new
	// process, so the thread is looked up by its owner.
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("list threads: %w", err)
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()

	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		// Security software can add running threads to a new process.
		if resumed, err := resumeThread(entry.ThreadID); err != nil || resumed {
			return err
		}
	}
	return fmt.Errorf("find the suspended thread of process %d: %w", pid, err)
}

// resumeThread resumes the thread id, and reports whether it was suspended.
func resumeThread(id uint32) (bool, error) {
	thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, id)
	if err != nil {
		return false, fmt.Errorf("open thread %d: %w", id, err)
	}
	defer func() { _ = windows.CloseHandle(thread) }()

	suspendCount, err := windows.ResumeThread(thread)
	if err != nil {
		return false, fmt.Errorf("resume thread %d: %w", id, err)
	}
	return suspendCount > 0, nil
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
	return p.releaseErr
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
