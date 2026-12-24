// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package owner

import (
	"bytes"
	"context"
	"debug/macho"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/vm"
)

// vmKind runs sandboxes as VMs on a Mac.
type vmKind struct {
	programs vm.Programs
	// exe is the executable of this process.
	exe string
}

func newKind() (kind, error) {
	programs, err := vm.FindPrograms()
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find the executable of this process: %w", err)
	}
	return vmKind{programs: programs, exe: exe}, nil
}

func (k vmKind) check() error {
	return vm.Check(k.programs)
}

// ownerCmd runs the executable at its path, which macOS cannot run once a
// new release replaced it there: the owner then refuses to serve, since its
// build is not that of this process.
func (k vmKind) ownerCmd() *exec.Cmd {
	cmd := exec.Command(k.exe, OwnerCommand) //nolint:gosec // the executable of this process
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

// build returns the Go build ID of the executable, which is that of this
// process while the executable did not change since this process started.
func (k vmKind) build() (string, error) {
	var st unix.Stat_t
	if err := unix.Stat(k.exe, &st); err != nil {
		return "", err
	}
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", os.Getpid())
	if err != nil {
		return "", fmt.Errorf("read the start of this process: %w", err)
	}
	changed := time.Unix(st.Ctim.Unix())
	started := time.Unix(proc.Proc.P_starttime.Unix())
	if !changed.Before(started) {
		return "", fmt.Errorf("%s changed after this process started, at %s; restart dagu to run its sandboxes", k.exe, changed.Format(time.RFC3339))
	}
	return goBuildID(k.exe)
}

// start verifies the programs at each start, since an upgrade can replace
// them while an owner of the release before runs. The VM reports its limits
// with the commands that reach them, so it never calls cfg.OnLimit.
func (k vmKind) start(ctx context.Context, cfg machineConfig) (machine, error) {
	if err := k.programs.Verify(); err != nil {
		return nil, err
	}
	return vm.Start(ctx, vm.Config{
		Programs: k.programs,
		Dir:      cfg.Dir,
		RootFS:   cfg.RootFS,
		CPUs:     cfg.CPUs,
		Memory:   cfg.Memory,
		Disk:     cfg.Disk,
		Log:      cfg.Log,
	})
}

// buildIDPrefix starts the Go build ID that the Go linker writes at the
// start of the text of a Mach-O executable, as a quoted string.
const buildIDPrefix = "\xff Go build ID: "

// goBuildID returns the Go build ID of the Mach-O executable at path.
func goBuildID(path string) (string, error) {
	f, err := macho.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	text := f.Section("__text")
	if text == nil {
		return "", fmt.Errorf("%s has no text", path)
	}
	head := make([]byte, 1<<10)
	n, err := text.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	quoted, ok := bytes.CutPrefix(head[:n], []byte(buildIDPrefix+`"`))
	if !ok {
		return "", fmt.Errorf("%s has no Go build ID", path)
	}
	end := bytes.IndexByte(quoted, '"')
	if end < 0 {
		return "", errors.New("the Go build ID is malformed")
	}
	return strconv.Unquote(`"` + string(quoted[:end+1]))
}
