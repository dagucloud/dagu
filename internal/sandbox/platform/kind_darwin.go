// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/vm"
	"github.com/dagucloud/dagu/v2/internal/upgrade"
)

// self is the executable of this process as it was when the process
// started, which an upgrade may replace since.
var self = findSelf()

// executable is an executable of dagu.
type executable struct {
	// path is its path, with no symbolic link in it.
	path string
	// build is its Go build ID.
	build string
	// err tells why it was not found, or is nil.
	err error
}

// findSelf finds the executable of this process. On macOS, os.Executable
// returns the path that started the process, which may pass through a
// symbolic link, and the programs of sandboxes are beside the file that the
// link leads to.
func findSelf() executable {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return executable{err: fmt.Errorf("find the executable of this process: %w", err)}
	}
	build, err := goBuildID(exe)
	if err != nil {
		return executable{err: fmt.Errorf("identify the build of dagu: %w", err)}
	}
	return executable{path: exe, build: build}
}

// vmKind runs sandboxes as VMs on a Mac.
type vmKind struct {
	programs vm.Programs
}

func unsupported() error {
	return vm.Unsupported()
}

func systemKind(string) (Kind, error) {
	if self.err != nil {
		return nil, self.err
	}
	return vmKind{programs: vm.ProgramsBeside(self.path)}, nil
}

// Check returns what this Mac lacks to start a sandbox. It reads the
// programs only when they changed since they last passed.
func (k vmKind) Check() error {
	_, verifyErr := k.Verify("")
	return vm.Check(verifyErr, programsFix(self.path, self.build, k.programs, upgrade.DetectInstallMethod()))
}

// OwnerCmd runs the executable at its path, which macOS cannot run once a
// new release replaced it there: the owner then refuses to serve, since its
// build is not that of this process.
func (vmKind) OwnerCmd() *exec.Cmd {
	cmd := exec.Command(self.path, ownerwire.Command) //nolint:gosec // the executable of this process
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

// Build returns the Go build ID of the executable when this process
// started.
func (vmKind) Build() (string, error) {
	return self.build, nil
}

func (k vmKind) Verify(known string) (string, error) {
	return verified.verify(k.programs, known)
}

// Start runs the programs as they are when it opens them, checked again
// only when they are not those that the dagu that asked verified, or this
// process did last, as after an upgrade replaced them. It reports to
// cfg.OnLimit only the end at the memory limit: the VM reports the kills at
// the limit and a full disk with the commands that reach them.
func (k vmKind) Start(ctx context.Context, cfg Config) (Machine, error) {
	opened, err := k.programs.Open()
	if err != nil {
		return nil, err
	}
	defer opened.Close()
	if _, err := verified.verify(opened, cfg.Programs); err != nil {
		return nil, err
	}
	end := Limit{Ended: true, Text: fmt.Sprintf("the sandbox ran out of memory at its limit of %s, and files in memory hold it, which no kill frees, so Dagu ended the sandbox",
		sandbox.FormatSize(cfg.Memory))}
	return vm.Start(ctx, vm.Config{
		Programs:     opened,
		Dir:          cfg.Dir,
		RootFS:       cfg.RootFS,
		CPUs:         cfg.CPUs,
		Memory:       cfg.Memory,
		Disk:         cfg.Disk,
		Log:          cfg.Log,
		Started:      cfg.Started,
		OnMemoryHeld: func() { cfg.OnLimit(end) },
	})
}

// buildIDPrefix starts the Go build ID that the Go linker writes at the
// start of the text of an executable, as a quoted string.
const buildIDPrefix = "\xff Go build ID: \""

// buildIDSpan is how much of the start of a Mach-O executable holds the
// start of its text, as go tool buildid reads.
const buildIDSpan = 32 << 10

// goBuildID returns the Go build ID of the Mach-O executable at path.
func goBuildID(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // the executable of this process
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, buildIDSpan)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	_, quoted, ok := bytes.Cut(head[:n], []byte(buildIDPrefix))
	end := bytes.IndexByte(quoted, '"')
	if !ok || end < 0 {
		return "", fmt.Errorf("%s has no Go build ID", path)
	}
	return strconv.Unquote(`"` + string(quoted[:end+1]))
}
