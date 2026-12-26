// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// ErrNotFound is the error of a stop or a deletion of a sandbox, or of a
// sign-in, that does not exist.
var ErrNotFound = errors.New("the sandbox does not exist")

// Trashed is the folder of a deleted sandbox in trash/, whose removal holds
// disk.lock.
type Trashed struct {
	dir    string
	unlock func()
}

// Trash moves the folder of the sandbox in b to trash/ while no owner
// runs, starts, or ends in it, and returns it, and whether it held a
// sandbox. Trash takes disk.lock, which it holds until the Trashed is
// removed. It returns nil while an owner runs, starts, or ends in the
// folder, and ErrFolderGone when there is no folder.
func (h Host) Trash(ctx context.Context, b Box) (*Trashed, bool, error) {
	// Without the folder of the sandbox, nothing is left to delete, and
	// disk.lock would make the folder of the host.
	if _, err := os.Stat(b.Dir); errors.Is(err, fs.ErrNotExist) {
		return nil, false, ErrFolderGone
	} else if err != nil {
		return nil, false, err
	}
	unlock, err := lockWait(ctx, newLock(filepath.Join(h.Dir, diskLockFile)))
	if err != nil {
		return nil, false, err
	}
	trashed, found, err := trashFolder(h.Dir, b.Dir, false)
	if err != nil || trashed == "" {
		unlock()
		return nil, false, err
	}
	return &Trashed{dir: trashed, unlock: unlock}, found, nil
}

// Remove removes the files of the deleted sandbox, and releases disk.lock.
func (t *Trashed) Remove() error {
	defer t.unlock()
	return removeTrashed(t.dir)
}

// removeFolder removes the folder of the sandbox in dir as trashFolder
// moves it, and reports whether it held a sandbox. It returns nil when it
// removed nothing. The caller holds disk.lock.
func removeFolder(host, dir string, spareKept bool) (*bool, error) {
	trashed, found, err := trashFolder(host, dir, spareKept)
	if err != nil || trashed == "" {
		return nil, err
	}
	if err := removeTrashed(trashed); err != nil {
		return nil, err
	}
	return &found, nil
}

// trashFolder moves the folder of the sandbox in dir to trash/ of host
// while no owner runs, starts, or ends in it, and returns where it moved
// to, and whether it held a sandbox. With spareKept, it leaves a sandbox
// in which a person opened a shell. It returns "" when it moved nothing,
// and ErrFolderGone when there is no folder. It moves the folder while it
// holds the start lock and the lock of the owner: a process that waits for
// either lock then finds that the folder moved, and a removal that stops
// halfway leaves no part of a sandbox in its place. The caller holds
// disk.lock, under which a cleanup empties trash/.
func trashFolder(host, dir string, spareKept bool) (string, bool, error) {
	box := Box{Dir: dir}
	unlock, err := box.tryStart()
	if err != nil || unlock == nil {
		return "", false, err
	}
	defer unlock()
	if conn, err := box.Dial(); err == nil {
		return "", false, conn.Close()
	}
	lock := ownerLock(dir)
	free, err := lock.TryLock()
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return "", false, err
	case !free:
		return "", false, nil
	default:
		defer func() { _ = lock.Unlock() }()
	}
	if spareKept {
		if kept, err := present(filepath.Join(dir, keptFile)); err != nil || kept {
			return "", false, err
		}
	}
	err = box.Exists()
	if err != nil && !errors.Is(err, ErrNotFound) {
		return "", false, err
	}
	found := err == nil
	trash := filepath.Join(host, trashDir)
	if err := os.MkdirAll(trash, dirMode); err != nil {
		return "", false, err
	}
	trashed := filepath.Join(trash, rand.Text())
	if err := os.Rename(dir, trashed); err != nil {
		return "", false, err
	}
	return trashed, found, nil
}

// removeTrashed removes the folder of a deleted sandbox that trashFolder
// moved to trashed.
func removeTrashed(trashed string) error {
	if err := sandbox.RemoveAll(trashed); err != nil {
		return fmt.Errorf("remove the files of the deleted sandbox: %w", err)
	}
	return nil
}
