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
	stampFile    = "stamp"
	useLockFile  = "use.lock"
)

// gvisorKind runs gVisor sandboxes.
type gvisorKind struct {
	programs gvisor.Programs
	// pinned is the copy of the programs that the owner runs at their paths
	// once its first start pinned it, and nil before. Only the loop of the
	// owner starts sandboxes, so it needs no lock.
	pinned *heldCopy
}

// heldCopy is a copy of the programs that a process holds.
type heldCopy struct {
	dir string
	// stamp is the stamp of the programs of the copy when they were last
	// checked.
	stamp string
	lock  *flock.Flock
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
	if k.pinned != nil && k.checkCopy() != nil {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	build, err := k.build()
	if err != nil {
		return err
	}
	return gvisor.Check(k.programs, exe, programsFix(exe, build))
}

func (*gvisorKind) ownerCmd() *exec.Cmd {
	cmd := exec.Command(selfExe, OwnerCommand)
	cmd.SysProcAttr = gvisor.OwnerAttr()
	return cmd
}

func (*gvisorKind) build() (string, error) {
	return goBuildID(selfExe)
}

func (k *gvisorKind) verify(known string) (string, error) {
	return verified.verify(k.programs, known)
}

// start runs the copy of the programs that the owner pins at its first
// start, since an upgrade can replace those beside dagu while the owner
// runs: runsc saves the sandbox, and starts it again after a kill of runsc.
// Each later start checks the copy, which a write in place, unlike an
// upgrade, changes.
func (k *gvisorKind) start(ctx context.Context, cfg machineConfig) (machine, error) {
	if k.pinned == nil {
		if err := k.pin(ctx, cfg); err != nil {
			return nil, err
		}
	} else if err := k.checkCopy(); err != nil {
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

// pin holds the copy of the programs of this release in cfg.Copies, which
// it makes from those beside dagu when it is missing, and puts it at their
// path for the life of the owner.
func (k *gvisorKind) pin(ctx context.Context, cfg machineConfig) error {
	files, err := gvisor.Files()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.Copies, dirMode); err != nil {
		return err
	}
	if err := checkExec(cfg.Copies); err != nil {
		return err
	}
	held, err := holdCopy(ctx, cfg.Copies, key(files), copyAt, k.programs.CopyTo, &verified, cfg.Log)
	if err != nil {
		return err
	}
	if err := k.programs.Pin(gvisor.Programs{Dir: held.dir}); err != nil {
		return errors.Join(err, held.lock.Unlock())
	}
	k.pinned = held
	return nil
}

// checkCopy checks the pinned copy, which it reads only when it changed
// since it was checked.
func (k *gvisorKind) checkCopy() error {
	_, err := verified.verify(copyAt(k.pinned.dir), k.pinned.stamp)
	return err
}

// copied is a copy of the programs, which no install of dagu changes.
type copied struct {
	gvisor.Programs
}

// copyAt returns the copy of the programs in dir.
func copyAt(dir string) programs {
	return copied{gvisor.Programs{Dir: dir}}
}

// Verify checks the copy. Its error names the copy rather than the install.
func (c copied) Verify() error {
	err := c.Programs.Verify()
	if programsErr, ok := errors.AsType[*gvisor.ProgramsError](err); ok {
		return fmt.Errorf("the copy of the sandbox programs in %s is not that of this release: %s",
			c.Dir, strings.ReplaceAll(programsErr.Err.Error(), "\n", "; "))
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

// holdCopy returns the copy of the programs of release in the folder
// copies, which it holds until its lock is released, or the process ends.
// at gives the programs of a copy in a folder. A copy is checked with v,
// which reads it only when its programs no longer have the stamp that its
// stamp file holds. A copy that is missing, or that fails and that no
// process holds, is made again with copyTo, which checks what it copies.
// holdCopy removes the copies of other releases that no process holds, and
// tells log of a copy that it makes again, and of what it could not remove.
func holdCopy(ctx context.Context, copies, release string, at func(dir string) programs, copyTo func(dir string) error, v *verifier, log io.Writer) (*heldCopy, error) {
	unlock, err := lockWait(ctx, newLock(filepath.Join(copies, copyLockFile)))
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := sweepCopies(copies, release); err != nil {
		_, _ = fmt.Fprintf(log, "Dagu could not remove the sandbox programs of other releases: %s\n", strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	dir := filepath.Join(copies, release)
	stamp, err := checkCopy(dir, at, v, log)
	if err != nil {
		return nil, err
	}
	if stamp == "" {
		if stamp, err = makeCopy(dir, at, copyTo); err != nil {
			return nil, err
		}
	}
	lock := newLock(filepath.Join(dir, useLockFile))
	if err := lock.RLock(); err != nil {
		return nil, err
	}
	return &heldCopy{dir: dir, stamp: stamp, lock: lock}, nil
}

// checkCopy checks the copy in dir, and returns the stamp of its programs,
// or "" when there is none. It removes a copy that fails, as after a write
// in place, and tells log, unless a process holds it.
func checkCopy(dir string, at func(dir string) programs, v *verifier, log io.Writer) (string, error) {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	known, err := os.ReadFile(filepath.Join(dir, stampFile)) //nolint:gosec // a file of the folder of sandboxes
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	stamp, bad := v.verify(at(dir), string(known))
	if bad == nil {
		if stamp != string(known) {
			// The copy was read, and the next owner need not read it again.
			if err := writeStamp(dir, stamp); err != nil {
				return "", err
			}
		}
		return stamp, nil
	}
	removed, err := removeCopy(dir)
	switch {
	case err != nil:
		return "", errors.Join(bad, err)
	case !removed:
		return "", fmt.Errorf("%w; the owner of a running sandbox holds it, so Dagu can make it again only once that sandbox stops", bad)
	}
	_, _ = fmt.Fprintf(log, "%s; Dagu makes it again\n", bad)
	return "", nil
}

// makeCopy makes the copy in dir with copyTo, and returns the stamp of its
// programs. It makes the copy in a new folder, which it renames to dir once
// the copy and its stamp file are whole, so that no owner finds a copy in
// part.
func makeCopy(dir string, at func(dir string) programs, copyTo func(dir string) error) (string, error) {
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".copy-")
	if err != nil {
		return "", err
	}
	stamp, err := fillCopy(tmp, at, copyTo)
	if err == nil {
		err = os.Rename(tmp, dir)
	}
	if err != nil {
		return "", errors.Join(err, sandbox.RemoveAll(tmp))
	}
	return stamp, nil
}

// fillCopy copies the programs into dir with copyTo, and writes their
// stamp, which it returns, to the stamp file.
func fillCopy(dir string, at func(dir string) programs, copyTo func(dir string) error) (string, error) {
	if err := copyTo(dir); err != nil {
		return "", err
	}
	paths, err := at(dir).Paths()
	if err != nil {
		return "", err
	}
	stamp, err := stampOf(paths)
	if err != nil {
		return "", err
	}
	return stamp, writeStamp(dir, stamp)
}

// writeStamp writes stamp to the stamp file of the copy in dir.
func writeStamp(dir, stamp string) error {
	return os.WriteFile(filepath.Join(dir, stampFile), []byte(stamp), fileMode)
}

// sweepCopies removes each copy in copies but the one of release, unless a
// process holds it.
func sweepCopies(copies, release string) error {
	entries, err := os.ReadDir(copies)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() && e.Name() != release {
			_, err := removeCopy(filepath.Join(copies, e.Name()))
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
