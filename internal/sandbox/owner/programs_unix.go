// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// programs are the programs that run sandboxes.
type programs interface {
	// Paths returns the paths of the programs that Verify reads.
	Paths() ([]string, error)
	// Verify checks that each program is the one of the release of this
	// process. It reads every program.
	Verify() error
}

// verifier remembers the stamp of the programs that it verified last.
type verifier struct {
	mu    sync.Mutex
	stamp string
}

// verified is the verifier of this process.
var verified verifier

// errProgramsChanged is the error of a check during which a program
// changed, so that the stamp may not be that of the programs that passed.
var errProgramsChanged = errors.New("the programs that run sandboxes changed while Dagu verified them; try again")

// verify verifies p, unless its programs still have the stamp known or the
// one that v verified last, and returns their stamp. So a process that
// opens many sandboxes reads the programs once, and an owner does not read
// them again after the dagu that asked for the sandbox did.
func (v *verifier) verify(p programs, known string) (string, error) {
	paths, err := p.Paths()
	if err != nil {
		return "", err
	}
	stamp, err := stampOf(paths)
	if err != nil {
		// Verify tells which program is missing.
		if verr := p.Verify(); verr != nil {
			return "", verr
		}
		return "", err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if stamp == known || stamp == v.stamp {
		return stamp, nil
	}
	if err := p.Verify(); err != nil {
		return "", err
	}
	if after, err := stampOf(paths); err != nil || after != stamp {
		return "", errProgramsChanged
	}
	v.stamp = stamp
	return stamp, nil
}

// stampOf identifies the files at paths, or those that symbolic links
// there lead to, as they are: a file that is replaced has another device
// or inode, and a write or a change of mode sets its change time.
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
