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
	"golang.org/x/sys/unix"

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

// check returns what this host lacks to start a sandbox. Once the owner
// pinned its copy, the copy is at the path of the programs beside dagu, and
// a copy that no longer verifies is no lack of the host: the start names
// it, and no install changes it.
func (k *gvisorKind) check() error {
	if k.hold != nil && verifyCopy(k.copy.Dir) != nil {
		return nil
	}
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
// programs of its release. Each later start checks the copy, which a write
// in place, unlike an upgrade, changes.
func (k *gvisorKind) start(ctx context.Context, cfg machineConfig) (machine, error) {
	if k.hold == nil {
		if err := k.pin(ctx, cfg); err != nil {
			return nil, err
		}
	} else if err := verifyCopy(k.copy.Dir); err != nil {
		return nil, fmt.Errorf("%w; Dagu makes it again at a start once every sandbox that uses it is idle and its owner ended", err)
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
	if err := os.MkdirAll(cfg.Programs, dirMode); err != nil {
		return err
	}
	if err := checkExec(cfg.Programs); err != nil {
		return err
	}
	dir, hold, err := holdCopy(ctx, cfg.Programs, key(files), k.programs.CopyTo, verifyCopy, cfg.Log)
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

// verifyCopy checks the copy of the programs in dir. Its error names the
// copy, which no install of dagu changes, rather than the install.
func verifyCopy(dir string) error {
	err := gvisor.Programs{Dir: dir}.Verify()
	if programsErr, ok := errors.AsType[*gvisor.ProgramsError](err); ok {
		return fmt.Errorf("the copy of the sandbox programs in %s is not that of this release: %s",
			dir, strings.ReplaceAll(programsErr.Err.Error(), "\n", "; "))
	}
	return err
}

// checkExec fails when dir is on a file system mounted noexec, from which
// an owner cannot run its copy of the programs.
func checkExec(dir string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return fmt.Errorf("statfs %s: %w", dir, err)
	}
	if st.Flags&unix.ST_NOEXEC != 0 {
		return fmt.Errorf("sandboxes run their programs from %s, whose file system is mounted noexec; mount it without noexec", dir)
	}
	return nil
}

// holdCopy returns the folder of the copy of the programs of release in the
// folder programs, and holds the copy until the lock is released, or the
// process ends. copyTo makes the copy in a new folder when it is missing,
// or when verify fails it and no process holds it, and verify checks each
// new copy. holdCopy removes the copies of other releases that no process
// holds, and tells log of a copy that it makes again, and of what it could
// not remove.
func holdCopy(ctx context.Context, programs, release string, copyTo, verify func(dir string) error, log io.Writer) (string, *flock.Flock, error) {
	unlock, err := lockWait(ctx, newLock(filepath.Join(programs, copyLockFile)))
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	if err := sweepCopies(programs, release); err != nil {
		_, _ = fmt.Fprintf(log, "Dagu could not remove the sandbox programs of other releases: %s\n", strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	dir := filepath.Join(programs, release)
	if err := removeBadCopy(dir, verify, log); err != nil {
		return "", nil, err
	}
	if err := makeCopy(dir, copyTo, verify); err != nil {
		return "", nil, err
	}
	lock := newLock(filepath.Join(dir, useLockFile))
	if err := lock.RLock(); err != nil {
		return "", nil, err
	}
	return dir, lock, nil
}

// removeBadCopy removes the copy in dir when verify fails it, as after a
// power loss or a write in place, and tells log. It fails when a process
// holds that copy.
func removeBadCopy(dir string, verify func(dir string) error, log io.Writer) error {
	_, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	bad := verify(dir)
	if bad == nil {
		return nil
	}
	removed, err := removeCopy(dir)
	switch {
	case err != nil:
		return errors.Join(bad, err)
	case !removed:
		return fmt.Errorf("%w; the owner of a running sandbox holds it, so Dagu can make it again only once that sandbox stops", bad)
	}
	_, _ = fmt.Fprintf(log, "%s; Dagu makes it again\n", bad)
	return nil
}

// makeCopy makes the copy in dir with copyTo unless dir exists. It makes
// the copy in a new folder, checks it with verify, and renames it to dir,
// so that no owner finds a copy in part.
func makeCopy(dir string, copyTo, verify func(dir string) error) error {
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
	if err := verify(tmp); err != nil {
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
			_, err := removeCopy(filepath.Join(programs, e.Name()))
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// removeCopy removes the copy in dir unless a process holds it, and reports
// whether it did. Only holdCopy makes the lock of a copy, under copy.lock,
// so a copy without it was made or removed in part.
func removeCopy(dir string) (bool, error) {
	lock := flock.New(filepath.Join(dir, useLockFile), flock.SetFlag(os.O_RDWR))
	ok, err := lock.TryLock()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// A copy made or removed in part, which no process holds.
	case err != nil || !ok:
		return false, err
	default:
		defer func() { _ = lock.Unlock() }()
	}
	if err := sandbox.RemoveAll(dir); err != nil {
		return false, err
	}
	return true, nil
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
