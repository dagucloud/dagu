// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"fmt"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// verified is the stamp of the programs that this process verified last.
var verified struct {
	sync.Mutex
	stamp string
}

// verifyPrograms verifies the programs at paths with verify, unless they
// still have the stamp known or the one of the last check of this process,
// and returns their stamp. So a process that opens many sandboxes reads the
// programs once, and an owner does not read them again after the dagu that
// asked for the sandbox did.
func verifyPrograms(paths []string, known string, verify func() error) (string, error) {
	stamp, err := stampOf(paths)
	if err != nil {
		// verify tells which program is missing.
		if verr := verify(); verr != nil {
			return "", verr
		}
		return "", err
	}
	verified.Lock()
	defer verified.Unlock()
	if stamp == known || stamp == verified.stamp {
		return stamp, nil
	}
	if err := verify(); err != nil {
		return "", err
	}
	verified.stamp = stamp
	return stamp, nil
}

// stampOf identifies the files at paths as they are: a file that is
// replaced or written, or whose mode changes, has another stamp. It takes
// the files that symbolic links lead to.
func stampOf(paths []string) (string, error) {
	var b strings.Builder
	for _, path := range paths {
		var st unix.Stat_t
		if err := unix.Stat(path, &st); err != nil {
			return "", fmt.Errorf("stat %s: %w", path, err)
		}
		fmt.Fprintf(&b, "%d:%d:%d:%d.%d;", st.Dev, st.Ino, st.Size, st.Ctim.Sec, st.Ctim.Nsec)
	}
	return b.String(), nil
}
