// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package platform

import (
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/gvisor"
	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/upgrade"
)

// selfExe runs the executable of this process, also after a new release
// replaced its file.
const selfExe = "/proc/self/exe"

// The files of the folder of the copies of programs, which the layout of
// package storage shows.
const (
	copyLockFile = "copy.lock"
	useLockFile  = "use.lock"
)

// lockPoll is how often a process checks a lock that another holds.
const lockPoll = 50 * time.Millisecond

// remakeCopy tells when Dagu makes a copy of the programs that fails anew.
const remakeCopy = "Dagu makes it again at a start once every sandbox that uses it is idle and its owner ended."

// gvisorKind runs gVisor sandboxes.
type gvisorKind struct {
	programs gvisor.Programs
	// copies is the folder of the copies of the programs in the folder of
	// the sandboxes of the host.
	copies string
	// held is the copy of the programs that the owner runs once its first
	// start held it, and nil before. Only the loop of the owner starts
	// sandboxes, so it needs no lock.
	held *heldCopy
}

// heldCopy is a copy of the programs that a process holds.
type heldCopy struct {
	dir      string
	programs programs
	lock     *flock.Flock
	// checked remembers the stamp of the programs of the copy when they
	// last passed.
	checked verifier
}

// check checks the copy, which it reads only when it changed since it last
// passed.
func (h *heldCopy) check() error {
	_, err := h.checked.verify(h.programs, "")
	return err
}

func unsupported() error {
	return gvisor.Unsupported()
}

// systemKind returns the kind of the sandboxes whose copies of the
// programs are in the folder copies.
func systemKind(copies string) (Kind, error) {
	programs, err := gvisor.FindPrograms()
	if err != nil {
		return nil, err
	}
	return &gvisorKind{programs: programs, copies: copies}, nil
}

// Check returns what this host lacks to start a sandbox with the programs
// that the owner runs: its copy once it holds one, and else those beside
// dagu, which it reads only when they changed since they last passed. A
// copy that fails is no lack of the host: the start names it, and no
// install changes it.
func (k *gvisorKind) Check() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if k.held != nil {
		if k.held.check() != nil {
			return nil
		}
		return gvisor.Check(gvisor.Programs{Dir: k.held.dir}, nil, exe, remakeCopy, k.copies)
	}
	build, err := k.Build()
	if err != nil {
		return err
	}
	_, verifyErr := k.Verify("")
	return gvisor.Check(k.programs, verifyErr, exe, programsFix(exe, build, k.programs, upgrade.DetectInstallMethod()), k.copies)
}

func (*gvisorKind) OwnerCmd() *exec.Cmd {
	cmd := exec.Command(selfExe, ownerwire.Command)
	cmd.SysProcAttr = gvisor.OwnerAttr()
	return cmd
}

func (*gvisorKind) Build() (string, error) {
	return goBuildID(selfExe)
}

func (k *gvisorKind) Verify(known string) (string, error) {
	return verified.verify(k.programs, known)
}

// Start runs a copy of the programs, which the owner holds from its first
// start: an upgrade can replace or remove those beside dagu while the owner
// runs, and runsc saves the sandbox, and starts it again after a kill of
// runsc. Each later start checks the copy, which a write in place changes.
func (k *gvisorKind) Start(ctx context.Context, cfg Config) (Machine, error) {
	if k.held == nil {
		files, err := gvisor.Files()
		if err != nil {
			return nil, err
		}
		held, err := holdCopy(ctx, k.copies, copyName(files), copyAt, k.programs.CopyTo, cfg.Log)
		if err != nil {
			return nil, err
		}
		k.held = held
	} else if err := k.held.check(); err != nil {
		return nil, fmt.Errorf("%w; %s", err, remakeCopy)
	}
	m, err := gvisor.Start(ctx, gvisor.Config{
		Programs: gvisor.Programs{Dir: k.held.dir},
		Dir:      cfg.Dir,
		RootFS:   cfg.RootFS,
		CPUs:     cfg.CPUs,
		Memory:   cfg.Memory,
		Disk:     cfg.Disk,
		Log:      cfg.Log,
		OnLimit: func(l gvisor.Limit) {
			cfg.OnLimit(Limit{Group: l.Group, Ended: l.Ended, Text: l.Text})
		},
	})
	if err != nil {
		return nil, err
	}
	// gvisor.Start keeps nothing in the folder that only these settings
	// start with, so Started follows it.
	if err := cfg.Started(); err != nil {
		m.Kill()
		return nil, err
	}
	return m, nil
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

// holdCopy returns the copy of the programs of release in the folder
// copies, which it holds until its lock is released, or the process ends.
// at gives the programs of a copy in a folder. holdCopy reads all of a copy
// that exists, since a process that can write the folder can change it, and
// makes the copy with copyTo, which checks what it copies, when it is
// missing, or fails and no process holds it. It removes the copies of
// other releases that no process holds, and tells log of a copy that it
// makes again, and of what it could not remove.
func holdCopy(ctx context.Context, copies, release string, at func(dir string) programs, copyTo func(dir string) error, log io.Writer) (*heldCopy, error) {
	if err := os.MkdirAll(copies, 0o700); err != nil {
		return nil, err
	}
	copying := newLock(filepath.Join(copies, copyLockFile))
	locked, err := copying.TryLockContext(ctx, lockPoll)
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, ctx.Err()
	}
	defer func() { _ = copying.Unlock() }()
	if err := sweepCopies(copies, release); err != nil {
		_, _ = fmt.Fprintf(log, "Dagu could not remove the sandbox programs of other releases: %s\n", strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	dir := filepath.Join(copies, release)
	held := &heldCopy{dir: dir, programs: at(dir), lock: newLock(filepath.Join(dir, useLockFile))}
	found, err := held.checkFound(log)
	if err != nil {
		return nil, err
	}
	if !found {
		if err := held.make(copyTo); err != nil {
			return nil, err
		}
	}
	if err := held.lock.RLock(); err != nil {
		return nil, err
	}
	return held, nil
}

// checkFound checks the copy, and reports whether there is one that
// passes. It removes a copy that fails, as after a write in place, and
// tells log, unless a process holds it.
func (h *heldCopy) checkFound(log io.Writer) (bool, error) {
	if _, err := os.Stat(h.dir); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	bad := h.check()
	if bad == nil {
		return true, nil
	}
	removed, err := removeCopy(h.dir)
	switch {
	case err != nil:
		return false, errors.Join(bad, err)
	case !removed:
		return false, fmt.Errorf("%w; the owner of a running sandbox holds it, so Dagu can make it again only once that sandbox stops", bad)
	}
	_, _ = fmt.Fprintf(log, "%s; Dagu makes it again\n", bad)
	return false, nil
}

// make makes the copy with copyTo in a new folder, which it renames to the
// folder of the copy once the copy is whole, so that no owner finds a copy
// in part.
func (h *heldCopy) make(copyTo func(dir string) error) error {
	tmp, err := os.MkdirTemp(filepath.Dir(h.dir), ".copy-")
	if err != nil {
		return err
	}
	err = copyTo(tmp)
	if err == nil {
		err = os.Rename(tmp, h.dir)
	}
	if err != nil {
		return errors.Join(err, sandbox.RemoveAll(tmp))
	}
	// copyTo checked what it copied, so the copy needs no read until it
	// changes.
	paths, err := h.programs.Paths()
	if err != nil {
		return err
	}
	h.checked.stamp, err = stampOf(paths)
	return err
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

// copyName returns the name of the folder of the copy of the programs
// whose files are files. The list in a list keeps the names of the copies
// that hosts have.
func copyName(files []gvisor.File) string {
	data, err := json.Marshal([]any{files})
	if err != nil {
		// A list of files always marshals.
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

// newLock returns the lock of the file at path, which it makes if missing.
func newLock(path string) *flock.Flock {
	return flock.New(path, flock.SetFlag(os.O_CREATE|os.O_RDWR), flock.SetPermissions(0o600))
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
