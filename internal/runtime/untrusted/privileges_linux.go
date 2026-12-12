// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package untrusted

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// processPrivileges reads /proc/self/status.
func processPrivileges() (privileges, error) {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return privileges{}, fmt.Errorf("read /proc/self/status: %w", err)
	}
	return parseStatus(string(data))
}

// parseStatus reads the lines Uid, CapEff and NoNewPrivs of the text of
// /proc/<pid>/status. A line that is absent or invalid is an error.
func parseStatus(status string) (privileges, error) {
	var priv privileges
	var haveUID, haveCaps, haveNNP bool
	for line := range strings.SplitSeq(status, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "Uid":
			fields := strings.Fields(value)
			if len(fields) < 2 {
				return privileges{}, fmt.Errorf("/proc/self/status: invalid line Uid %q", value)
			}
			euid, err := strconv.Atoi(fields[1])
			if err != nil {
				return privileges{}, fmt.Errorf("/proc/self/status: invalid line Uid %q", value)
			}
			priv.euid, haveUID = euid, true
		case "CapEff":
			caps, err := strconv.ParseUint(value, 16, 64)
			if err != nil {
				return privileges{}, fmt.Errorf("/proc/self/status: invalid line CapEff %q", value)
			}
			priv.capEff, haveCaps = caps, true
		case "NoNewPrivs":
			switch value {
			case "0":
				priv.noNewPrivs = false
			case "1":
				priv.noNewPrivs = true
			default:
				return privileges{}, fmt.Errorf("/proc/self/status: invalid line NoNewPrivs %q", value)
			}
			haveNNP = true
		}
	}
	switch {
	case !haveUID:
		return privileges{}, errors.New("/proc/self/status has no line Uid")
	case !haveCaps:
		return privileges{}, errors.New("/proc/self/status has no line CapEff")
	case !haveNNP:
		return privileges{}, errors.New("/proc/self/status has no line NoNewPrivs")
	}
	return priv, nil
}

// checkIsolationSupport checks the process before an isolated untrusted step:
// the checks 7 and 8 of an agent worker, and the protections of the kernel that
// the isolation needs. A hard link of the restricted user to a file that it
// cannot write is forbidden (fs.protected_hardlinks), a process of the
// restricted user cannot trace a process that it did not start
// (kernel.yama.ptrace_scope), and Dagu can see each process of the restricted
// user (no hidepid on /proc).
func checkIsolationSupport() error {
	priv, err := processPrivileges()
	if err != nil {
		return err
	}
	if err := priv.checkChange(); err != nil {
		return fmt.Errorf("%w: the change to the restricted user needs the user ID 0 and the capabilities %s", err, capabilityNames())
	}
	if !priv.noNewPrivs {
		return errors.New("NoNewPrivs is 0 in /proc/self/status, not 1: the restricted user needs the flag no-new-privileges")
	}
	data, err := os.ReadFile("/proc/sys/fs/protected_hardlinks")
	if err != nil {
		return fmt.Errorf("read /proc/sys/fs/protected_hardlinks: %w", err)
	}
	if value := strings.TrimSpace(string(data)); value != "1" {
		return fmt.Errorf("fs.protected_hardlinks is %q, not \"1\": the restricted user could link a file of the worker", value)
	}
	data, err = os.ReadFile(ptraceScopeFile)
	if err != nil {
		return fmt.Errorf("read %s: %w: without Yama, the restricted user could trace the kill helper", ptraceScopeFile, err)
	}
	if err := checkPtraceScope(string(data)); err != nil {
		return err
	}
	mountinfo, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("read /proc/self/mountinfo: %w", err)
	}
	ids, err := config.CurrentProcessIDs()
	if err != nil {
		return err
	}
	if option, hidden := procHidePID(string(mountinfo), append([]uint32{ids.EGID}, ids.Groups...)); hidden {
		return fmt.Errorf("/proc has the option %s: Dagu cannot see each process of the restricted user", option)
	}
	return nil
}

// ptraceScopeFile holds kernel.yama.ptrace_scope.
const ptraceScopeFile = "/proc/sys/kernel/yama/ptrace_scope"

// checkPtraceScope checks the text of kernel.yama.ptrace_scope. A value of 1 or
// more stops a process of the restricted user from tracing the kill helper,
// which runs as that user but is not its child.
func checkPtraceScope(value string) error {
	value = strings.TrimSpace(value)
	if scope, err := strconv.Atoi(value); err != nil || scope < 1 {
		return fmt.Errorf("kernel.yama.ptrace_scope is %q, not 1 or more: the restricted user could trace the kill helper", value)
	}
	return nil
}

// procHidePID returns the option hidepid of the mount /proc when it hides
// processes from the worker. With the option gid of a group of the worker
// (groups), the worker sees each process, and the mount is accepted.
func procHidePID(mountinfo string, groups []uint32) (string, bool) {
	for line := range strings.SplitSeq(mountinfo, "\n") {
		before, after, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		fields := strings.Fields(before)
		if len(fields) < 5 || fields[4] != "/proc" {
			continue
		}
		tail := strings.Fields(after)
		if len(tail) < 3 || tail[0] != "proc" {
			continue
		}
		options := tail[2]
		if len(fields) > 5 {
			options += "," + fields[5]
		}
		hide, exempt := "", false
		for option := range strings.SplitSeq(options, ",") {
			name, value, _ := strings.Cut(option, "=")
			switch name {
			case "hidepid":
				if value != "0" && value != "off" {
					hide = option
				}
			case "gid":
				if id, err := strconv.ParseUint(value, 10, 32); err == nil && slices.Contains(groups, uint32(id)) {
					exempt = true
				}
			}
		}
		if hide != "" && !exempt {
			return hide, true
		}
	}
	return "", false
}
