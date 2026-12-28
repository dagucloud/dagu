// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec117_sandbox_test

import (
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// getTermios is the request that reads the modes of a terminal.
const getTermios = unix.TIOCGETA

// processesIn returns the processes that have a file in dir open.
func processesIn(dir string) []int {
	// lsof exits with 1 when it finds none.
	out, _ := exec.Command("lsof", "-t", "+D", dir).Output() //nolint:gosec // a folder of the test
	var pids []int
	for _, field := range strings.Fields(string(out)) {
		if pid, err := strconv.Atoi(field); err == nil && pid != os.Getpid() && !slices.Contains(pids, pid) {
			pids = append(pids, pid)
		}
	}
	return pids
}
