// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package untrusted

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// probeHelperArg is the argument that makes a Dagu binary the probe of the
// switch to the restricted user. Dagu starts it as root with the user ID and
// the group ID as the next two arguments. It switches to them, as the start
// helper does, and exits; it signals no process, so a check at start leaves
// the processes of that user alone, also those of another worker.
const probeHelperArg = "__dagu-untrusted-probe__"

// probeTimeout bounds the probe.
const probeTimeout = 5 * time.Second

func init() {
	if len(os.Args) == 4 && os.Args[1] == probeHelperArg {
		os.Exit(runProbeHelper(os.Args[2], os.Args[3]))
	}
}

// runProbeHelper switches to the user and the group of its arguments, which
// checks its IDs, and exits with 0 when the switch succeeded.
func runProbeHelper(uidArg, gidArg string) int {
	uid, uidErr := strconv.Atoi(uidArg)
	gid, gidErr := strconv.Atoi(gidArg)
	if uidErr != nil || gidErr != nil || uid <= 0 || gid <= 0 {
		_, _ = fmt.Fprintln(os.Stderr, "invalid user or group ID")
		return 2
	}
	if err := changeToUser(uid, gid); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 3
	}
	return 0
}

// checkSwitch checks that the process can switch to the user and the group:
// a child switches to them and exits.
func checkSwitch(uid, gid uint32) error {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, selfExe, probeHelperArg, strconv.FormatUint(uint64(uid), 10), strconv.FormatUint(uint64(gid), 10)) //nolint:gosec // the binary of the worker
	cmd.Dir = "/"
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("switch to the user ID %d and the group ID %d: %w: %s", uid, gid, err, strings.TrimSpace(string(out)))
	}
	return nil
}
