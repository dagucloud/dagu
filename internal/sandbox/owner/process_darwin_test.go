// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
)

// vmProcess is the command of the process in which the Virtualization
// framework runs a VM. It is a child of launchd, not of the helper.
const vmProcess = "/System/Library/Frameworks/Virtualization.framework/Versions/A/XPCServices/com.apple.Virtualization.VirtualMachine.xpc/Contents/MacOS/com.apple.Virtualization.VirtualMachine"

// processes returns the processes of this host whose command line holds
// all of parts.
func processes(parts ...string) []int {
	out, err := exec.Command("ps", "-axww", "-o", "pid=,command=").Output()
	if err != nil {
		panic(err)
	}
	var pids []int
	for line := range strings.Lines(string(out)) {
		pidText, command, _ := strings.Cut(strings.TrimSpace(line), " ")
		pid, err := strconv.Atoi(pidText)
		if err != nil || pid == os.Getpid() {
			continue
		}
		match := true
		for _, part := range parts {
			match = match && strings.Contains(command, part)
		}
		if match {
			pids = append(pids, pid)
		}
	}
	return pids
}

// opensIn reports whether the process pid has a file in dir open, also one
// that was deleted since.
func opensIn(pid int, dir string) bool {
	// lsof fails when the process ended.
	out, _ := exec.Command("lsof", "-F", "n", "-p", strconv.Itoa(pid)).Output()
	for line := range strings.Lines(string(out)) {
		if name, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "n"); ok && strings.HasPrefix(name, dir+"/") {
			return true
		}
	}
	return false
}

// owners returns the owners that have the lock of the owner of the sandbox
// in dir open. macOS does not tell which process holds a lock, but of the
// owners, only that of the sandbox keeps the file open.
func owners(dir string) []int {
	var pids []int
	for _, pid := range processes(" " + ownerwire.Command) {
		if opens(pid, filepath.Join(dir, "owner.lock")) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// opens reports whether the process pid has the file at path open.
func opens(pid int, path string) bool {
	// lsof exits with 1 when no process has the file open.
	out, _ := exec.Command("lsof", "-t", "--", path).Output()
	return slices.Contains(strings.Fields(string(out)), strconv.Itoa(pid))
}

// sandboxProcesses returns the processes of the VM of the sandbox in dir:
// its helper, and the process of the Virtualization framework.
func sandboxProcesses(dir string) []int {
	return append(helperProcesses(dir), vmProcesses(dir)...)
}

// helperProcesses returns the helpers of the VM of the sandbox in dir.
func helperProcesses(dir string) []int {
	return processes(filepath.Join(dir, "sandbox"))
}

// vmProcesses returns the processes in which the Virtualization framework
// runs the VM of the sandbox in dir, which have the disk of the VM open.
func vmProcesses(dir string) []int {
	var pids []int
	for _, pid := range processes(vmProcess) {
		if opensIn(pid, filepath.Join(dir, "sandbox")) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// sandboxProgram reports that args name no program of a sandbox: the test
// binary for macOS cannot run in the Linux VM.
func sandboxProgram([]string) (int, bool) {
	return 0, false
}
