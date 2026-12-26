// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// lockPoll is how often a start checks whether a VM still has the disk.
const lockPoll = 50 * time.Millisecond

// disk is the disk that a sandbox starts with.
type disk struct {
	// path is the file of the disk.
	path string
	// kept tells whether it holds the files of an earlier start.
	kept bool
	// discarded tells why the disk of an earlier start was deleted, or is
	// nil.
	discarded error
}

// prepareDisk returns the disk of the sandbox in dir, size bytes large: that
// of an earlier start, once no VM has it, or a larger clone of it when size
// is larger, which init then grows the file system of, or else a new one. A
// disk of an earlier start whose superblock is damaged is deleted for a new
// one. A disk does not shrink.
func prepareDisk(ctx context.Context, dir string, size int64) (disk, error) {
	// One that a start left, as when its owner was killed.
	if err := os.Remove(filepath.Join(dir, grownDiskFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return disk{}, err
	}
	path := filepath.Join(dir, diskFile)
	f, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // in the folder of the sandbox
	if errors.Is(err, fs.ErrNotExist) {
		return newDisk(dir, size)
	}
	if err != nil {
		return disk{}, err
	}
	defer func() { _ = f.Close() }()
	if err := awaitUnlocked(ctx, f); err != nil {
		return disk{}, err
	}
	info, err := f.Stat()
	if err != nil {
		return disk{}, err
	}
	superblock := make([]byte, superblockSize)
	if _, err := f.ReadAt(superblock, superblockOffset); err != nil && !errors.Is(err, io.EOF) {
		return disk{}, fmt.Errorf("read the disk of the sandbox: %w", err)
	}
	if damage := checkSuperblock(superblock, info.Size()); damage != nil {
		if err := os.Remove(path); err != nil {
			return disk{}, err
		}
		d, err := newDisk(dir, size)
		if err != nil {
			return disk{}, discardedError(damage, err)
		}
		d.discarded = damage
		return d, nil
	}
	switch {
	case info.Size() > size:
		return disk{}, fmt.Errorf("the kept files of the sandbox, which stay for a later start, are on a disk of %s, and the disk of a sandbox on a Mac does not shrink to %s",
			sandbox.FormatSize(info.Size()), sandbox.FormatSize(size))
	case info.Size() < size:
		return growDisk(dir, path, size)
	}
	return disk{path: path, kept: true}, nil
}

// growDisk returns a clone of the disk at path in dir, size bytes large.
// The clone takes no space until the VM writes to it: APFS shares the
// blocks of both files until then.
func growDisk(dir, path string, size int64) (disk, error) {
	grown := filepath.Join(dir, grownDiskFile)
	if err := unix.Clonefile(path, grown, unix.CLONE_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOTSUP) {
			return disk{}, fmt.Errorf("the disk of the sandbox grows on a clone of it, which the volume of %s does not make, as APFS does: %w", dir, err)
		}
		return disk{}, fmt.Errorf("clone the disk of the sandbox to grow it: %w", err)
	}
	if err := os.Truncate(grown, size); err != nil {
		err = fmt.Errorf("give the disk of the sandbox %s: %w", sandbox.FormatSize(size), err)
		return disk{}, errors.Join(err, os.Remove(grown))
	}
	return disk{path: grown, kept: true}, nil
}

// newDisk makes a new disk of size bytes in dir, which stays sparse until
// init formats it.
func newDisk(dir string, size int64) (disk, error) {
	path := filepath.Join(dir, newDiskFile)
	// One that a start left, which the VM may not have formatted.
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return disk{}, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // in the folder of the sandbox
	if err != nil {
		return disk{}, err
	}
	err = f.Truncate(size)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return disk{}, fmt.Errorf("give the disk of the sandbox %s: %w", sandbox.FormatSize(size), err)
	}
	return disk{path: path}, nil
}

// discardedError adds to err, which failed the start of a sandbox with a new
// disk, why Dagu deleted the disk of an earlier start: no later start can
// tell of it.
func discardedError(discarded, err error) error {
	return fmt.Errorf("from its image, since Dagu deleted the kept files of the sandbox (%v): %w", discarded, err)
}

// awaitUnlocked waits until no VM has the disk f, until ctx is done: a VM
// holds a lock of its disk while it runs.
func awaitUnlocked(ctx context.Context, f *os.File) error {
	fd := int(f.Fd()) //nolint:gosec // a descriptor fits an int
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return unix.Flock(fd, unix.LOCK_UN)
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("lock the disk of the sandbox: %w", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("another VM still has the disk of the sandbox: %w", ctx.Err())
		case <-time.After(lockPoll):
		}
	}
}
