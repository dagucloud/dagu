// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package owner

import (
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/gofrs/flock"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/gvisor"
)

// selfExe runs the executable of this process, also after a new release
// replaced its file.
const selfExe = "/proc/self/exe"

// The files of the folder of the copies of programs, which layout.go
// shows.
const (
	copyLockFile = "copy.lock"
	useLockFile  = "use.lock"
)

// gvisorKind runs gVisor sandboxes.
type gvisorKind struct {
	programs gvisor.Programs
	// copy is the copy of the programs that the owner runs at their paths,
	// once its first start pinned it, and hold is the lock by which the
	// owner holds it. Only the loop of the owner starts sandboxes, so they
	// need no lock.
	copy gvisor.Programs
	hold *flock.Flock
}

func newKind() (kind, error) {
	programs, err := gvisor.FindPrograms()
	if err != nil {
		return nil, err
	}
	return &gvisorKind{programs: programs}, nil
}

func (k *gvisorKind) check() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return gvisor.Check(k.programs, exe)
}

func (*gvisorKind) ownerCmd() *exec.Cmd {
	cmd := exec.Command(selfExe, OwnerCommand)
	cmd.SysProcAttr = gvisor.OwnerAttr()
	return cmd
}

func (*gvisorKind) build() (string, error) {
	return goBuildID(selfExe)
}

// start pins a copy of the programs at the first start, since an upgrade
// can replace them while the owner runs, and its sandboxes keep the
// programs of its release. Each start checks the copy, which a write in
// place, unlike an upgrade, changes.
func (k *gvisorKind) start(ctx context.Context, cfg machineConfig) (machine, error) {
	if k.hold == nil {
		if err := k.pin(ctx, cfg); err != nil {
			return nil, err
		}
	}
	if err := k.copy.Verify(); err != nil {
		return nil, err
	}
	return gvisor.Start(ctx, gvisor.Config{
		Programs: k.programs,
		Dir:      cfg.Dir,
		RootFS:   cfg.RootFS,
		CPUs:     cfg.CPUs,
		Memory:   cfg.Memory,
		Disk:     cfg.Disk,
		Log:      cfg.Log,
		OnLimit: func(l gvisor.Limit) {
			cfg.OnLimit(limit{Group: l.Group, Ended: l.Ended, Text: l.Text})
		},
	})
}

// pin checks that the programs beside dagu are those of its release, and
// puts the copy of them in cfg.Programs at their paths for the life of the
// owner.
func (k *gvisorKind) pin(ctx context.Context, cfg machineConfig) error {
	if err := k.programs.Verify(); err != nil {
		return err
	}
	files, err := gvisor.Files()
	if err != nil {
		return err
	}
	dir, hold, err := holdCopy(ctx, cfg.Programs, key(files), k.programs.CopyTo, cfg.Log)
	if err != nil {
		return err
	}
	k.copy = gvisor.Programs{Dir: dir}
	if err := k.programs.Pin(k.copy); err != nil {
		return errors.Join(err, hold.Unlock())
	}
	k.hold = hold
	return nil
}

// holdCopy returns the folder of the copy of the programs of release in
// programs, which copyTo makes in a new folder when it is missing, and
// holds the copy until the lock is released, or the process ends. It
// removes the copies of other releases that no process holds, and tells
// log what it could not remove.
func holdCopy(ctx context.Context, programs, release string, copyTo func(dir string) error, log io.Writer) (string, *flock.Flock, error) {
	if err := os.MkdirAll(programs, dirMode); err != nil {
		return "", nil, err
	}
	unlock, err := lockWait(ctx, newLock(filepath.Join(programs, copyLockFile)))
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	if err := sweepCopies(programs, release); err != nil {
		_, _ = fmt.Fprintf(log, "Dagu could not remove the sandbox programs of other releases: %s\n", strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	dir := filepath.Join(programs, release)
	if err := makeCopy(dir, copyTo); err != nil {
		return "", nil, err
	}
	lock := newLock(filepath.Join(dir, useLockFile))
	if err := lock.RLock(); err != nil {
		return "", nil, err
	}
	return dir, lock, nil
}

// makeCopy makes the copy in dir with copyTo unless dir exists, so that no
// owner finds a copy in part.
func makeCopy(dir string, copyTo func(dir string) error) error {
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".copy-")
	if err != nil {
		return err
	}
	if err := copyTo(tmp); err != nil {
		return errors.Join(err, sandbox.RemoveAll(tmp))
	}
	if err := os.Rename(tmp, dir); err != nil {
		return errors.Join(err, sandbox.RemoveAll(tmp))
	}
	return nil
}

// sweepCopies removes each copy in programs but the one of release, unless
// a process holds it.
func sweepCopies(programs, release string) error {
	entries, err := os.ReadDir(programs)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() && e.Name() != release {
			errs = append(errs, sweepCopy(filepath.Join(programs, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// sweepCopy removes the copy in dir unless a process holds it. Only
// holdCopy makes the lock of a copy, under copy.lock, so a copy without it
// was made or removed in part.
func sweepCopy(dir string) error {
	lock := flock.New(filepath.Join(dir, useLockFile), flock.SetFlag(os.O_RDWR))
	ok, err := lock.TryLock()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return sandbox.RemoveAll(dir)
	case err != nil || !ok:
		return err
	}
	defer func() { _ = lock.Unlock() }()
	return sandbox.RemoveAll(dir)
}

// goBuildID returns the Go build ID of the executable at path, which the
// Go linker keeps in an ELF note.
func goBuildID(path string) (string, error) {
	f, err := elf.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	section := f.Section(".note.go.buildid")
	if section == nil {
		return "", fmt.Errorf("%s has no Go build ID", path)
	}
	note, err := section.Data()
	if err != nil {
		return "", err
	}
	// A note is the sizes of its name and its description, its type, the
	// name "Go\x00\x00", and the description, the build ID.
	const header = 12
	if len(note) < header {
		return "", errors.New("the Go build ID note is too short")
	}
	order := f.ByteOrder
	nameSize, descSize := order.Uint32(note), order.Uint32(note[4:])
	start := header + (uint64(nameSize)+3)&^3
	if nameSize != 4 || start+uint64(descSize) > uint64(len(note)) || descSize == 0 {
		return "", errors.New("the Go build ID note is malformed")
	}
	return string(note[start : start+uint64(descSize)]), nil
}
