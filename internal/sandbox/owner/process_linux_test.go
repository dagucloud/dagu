// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// processes returns the processes of this host whose command line holds
// all of parts.
func processes(parts ...string) []int {
	entries, _ := os.ReadDir("/proc")
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		line := string(bytes.ReplaceAll(cmdline, []byte{0}, []byte{' '}))
		match := true
		for _, part := range parts {
			match = match && strings.Contains(line, part)
		}
		if match {
			pids = append(pids, pid)
		}
	}
	return pids
}

// opensIn reports whether the process pid has a file in dir open.
func opensIn(pid int, dir string) bool {
	fds := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, _ := os.ReadDir(fds)
	for _, fd := range entries {
		target, _ := os.Readlink(filepath.Join(fds, fd.Name()))
		if strings.HasPrefix(target, dir) {
			return true
		}
	}
	return false
}

// owners returns the processes that hold the lock of the owner of the
// sandbox in dir. A child that an owner forks has the file open until it
// runs its program, but /proc/locks names only the process that took the
// lock.
func owners(dir string) []int {
	var st syscall.Stat_t
	if syscall.Stat(filepath.Join(dir, "owner.lock"), &st) != nil {
		return nil
	}
	file := fmt.Sprintf("%02x:%02x:%d", unix.Major(st.Dev), unix.Minor(st.Dev), st.Ino)
	data, err := os.ReadFile("/proc/locks")
	if err != nil {
		panic(err)
	}
	var pids []int
	for line := range strings.Lines(string(data)) {
		// "1: FLOCK  ADVISORY  WRITE 42 00:2f:1234 0 EOF", where a process
		// that waits for the lock has "->" before FLOCK.
		f := strings.Fields(line)
		if len(f) > 5 && f[1] == "FLOCK" && f[5] == file {
			pid, _ := strconv.Atoi(f[4])
			pids = append(pids, pid)
		}
	}
	return pids
}

// sandboxProcesses returns the processes of runsc for the sandbox in dir.
func sandboxProcesses(dir string) []int {
	return processes(filepath.Join(dir, "sandbox"))
}
