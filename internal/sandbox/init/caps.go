// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// commandCapabilities are the capabilities of the commands, which run as
// root: those that a container runtime gives root by default, and
// CAP_NET_ADMIN, as gVisor gives init. Without CAP_SYS_ADMIN, which init
// keeps for itself, a command mounts and unmounts nothing, and enters no
// other mount namespace, so it uncovers no share and no excluded folder.
// Without CAP_SYS_PTRACE and CAP_DAC_READ_SEARCH, it reaches no file
// through init, nor one by its handle.
var commandCapabilities = []uintptr{
	unix.CAP_AUDIT_WRITE, unix.CAP_CHOWN, unix.CAP_DAC_OVERRIDE, unix.CAP_FOWNER, unix.CAP_FSETID, unix.CAP_KILL,
	unix.CAP_MKNOD, unix.CAP_NET_ADMIN, unix.CAP_NET_BIND_SERVICE, unix.CAP_NET_RAW, unix.CAP_SETFCAP,
	unix.CAP_SETGID, unix.CAP_SETPCAP, unix.CAP_SETUID, unix.CAP_SYS_CHROOT,
}

// confineCommands keeps every capability but commandCapabilities from the
// programs that init starts from now on. A program that runs as root takes
// the bounding and the inheritable set of the thread that started it, and
// confineCommands removes the others from both, on each thread of init.
// Init keeps its own capabilities.
func confineCommands() error {
	for c := uintptr(0); ; c++ {
		if slices.Contains(commandCapabilities, c) {
			continue
		}
		_, _, errno := syscall.AllThreadsSyscall(unix.SYS_PRCTL, unix.PR_CAPBSET_DROP, c, 0)
		if errors.Is(errno, unix.EINVAL) {
			// The kernel has no capability c, nor one after it.
			break
		}
		if errno != 0 {
			return fmt.Errorf("drop capability %d from the bounding set: %w", c, errno)
		}
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var sets [2]unix.CapUserData
	if err := unix.Capget(&header, &sets[0]); err != nil {
		return fmt.Errorf("read the capabilities of init: %w", err)
	}
	keep := commandCapabilityBits()
	for i := range sets {
		sets[i].Inheritable &= keep[i]
	}
	_, _, errno := syscall.AllThreadsSyscall(unix.SYS_CAPSET, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&sets[0])), 0) //nolint:gosec // capset takes the addresses of its header and sets.
	if errno != 0 {
		return fmt.Errorf("drop capabilities from the inheritable set: %w", errno)
	}
	return nil
}

// helperCapabilities bounds the capabilities of the programs that the kernel
// starts by itself. A write only takes capabilities away, and needs some that
// no command has.
const helperCapabilities = "/proc/sys/kernel/usermodehelper/bset"

// confineKernelHelpers keeps every capability but commandCapabilities from
// the programs that the kernel starts from now on. A command, as root,
// chooses such a program, as the one that takes core dumps in
// /proc/sys/kernel/core_pattern, and the kernel would run it with the
// capabilities that confineCommands keeps from the command.
func confineKernelHelpers() error {
	keep := commandCapabilityBits()
	if err := os.WriteFile(helperCapabilities, fmt.Appendf(nil, "%d %d", keep[0], keep[1]), 0); err != nil {
		return fmt.Errorf("drop capabilities from the programs of the kernel: %w", err)
	}
	return nil
}

// commandCapabilityBits returns commandCapabilities as the bits of a set,
// those of the lower 32 capabilities first.
func commandCapabilityBits() [2]uint32 {
	var bits [2]uint32
	for _, c := range commandCapabilities {
		bits[c/32] |= 1 << (c % 32)
	}
	return bits
}
