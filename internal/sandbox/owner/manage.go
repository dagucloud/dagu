// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

var (
	// ErrInUse is the error of a stop or a deletion of a sandbox that a step
	// or a shell uses, or waits for.
	ErrInUse = errors.New("the sandbox is in use")
	// ErrNotFound is the error of a stop or a deletion of a sandbox that
	// does not exist.
	ErrNotFound = errors.New("the sandbox does not exist")
)

// Stop stops the named sandbox and keeps its files. It fails with ErrInUse
// when a step or a shell uses the sandbox, or waits for it, as its owner
// decides, so that no step that asks at the same moment loses it.
func Stop(ctx context.Context, host Host, namespace, name string) error {
	dir, err := namedPath(host, namespace, name)
	if err != nil {
		return err
	}
	for attempts := 0; attempts < maxAttempts; {
		conn, err := dial(dir)
		if err != nil {
			running, err := ownerLives(dir)
			switch {
			case err != nil:
				return err
			case running:
				// The owner starts, or ends after a stop.
				if err := pause(ctx); err != nil {
					return err
				}
				continue
			}
			return exists(dir)
		}
		done, err := askStop(ctx, conn, stopRequest{})
		switch {
		case errors.Is(err, errGone):
			attempts++
		case err != nil:
			return err
		case done.InUse != "":
			return fmt.Errorf("%w by %s", ErrInUse, done.InUse)
		case done.Missing:
			return ErrNotFound
		default:
			return nil
		}
	}
	return fmt.Errorf("the owner of the sandbox in %s ended %d times before it answered; see %s",
		dir, maxAttempts, filepath.Join(dir, logFile))
}

// Delete deletes the named sandbox with its files. It fails with ErrInUse
// when a step or a shell uses the sandbox, or waits for it, as its owner
// decides. A step that asks after the owner decided makes a new sandbox.
func Delete(ctx context.Context, host Host, namespace, name string) error {
	dir, err := namedPath(host, namespace, name)
	if err != nil {
		return err
	}
	// deleted is set once an owner deleted the files of the sandbox, and
	// left the rest of its folder.
	deleted := false
	for attempts := 0; attempts < maxAttempts; {
		conn, err := dial(dir)
		switch {
		case err == nil && deleted:
			// A step that asked after the deletion made a new sandbox.
			return conn.Close()
		case err == nil:
			done, err := askStop(ctx, conn, stopRequest{Delete: true})
			switch {
			case errors.Is(err, errGone):
				attempts++
			case err != nil:
				return err
			case done.InUse != "":
				return fmt.Errorf("%w by %s", ErrInUse, done.InUse)
			default:
				deleted = !done.Missing
			}
			continue
		}
		found, err := removeFolder(ctx, host, dir)
		switch {
		case errors.Is(err, errFolderGone):
			return foundIf(deleted)
		case err != nil:
			return err
		case found != nil:
			return foundIf(deleted || *found)
		}
		// An owner starts, or ends after the deletion.
		if err := pause(ctx); err != nil {
			return err
		}
	}
	return fmt.Errorf("the owner of the sandbox in %s ended %d times before it answered; see %s",
		dir, maxAttempts, filepath.Join(dir, logFile))
}

// askStop sends a stop request over conn, and waits for the answer. It
// returns errGone when the owner ended before it answered.
func askStop(ctx context.Context, conn net.Conn, req stopRequest) (*stopped, error) {
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := writeFrame(conn, request{Stop: &req}); err != nil {
		return nil, ctxErr(ctx, errGone)
	}
	var rep reply
	if err := readFrame(conn, &rep); err != nil {
		return nil, ctxErr(ctx, errGone)
	}
	if rep.Stopped == nil {
		return nil, errors.New(rep.Error)
	}
	return rep.Stopped, nil
}

// removeFolder removes the folder of the sandbox in dir while no owner runs
// in it, and reports whether it held a sandbox. It returns nil when an
// owner runs, starts, or ends, and errFolderGone when there is no folder.
// While it holds the start lock and the lock of the owner, it moves the
// folder to trash/ of the host at once: a process that waits for either
// lock then finds that the folder moved, and a removal that stops halfway
// leaves no part of a sandbox in its place.
func removeFolder(ctx context.Context, host Host, dir string) (*bool, error) {
	unlock, err := takeStart(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if conn, err := dial(dir); err == nil {
		return nil, conn.Close()
	}
	lock := ownerLock(dir)
	free, err := lock.TryLock()
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case !free:
		return nil, nil
	default:
		defer func() { _ = lock.Unlock() }()
	}
	err = exists(dir)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	found := err == nil
	trash := filepath.Join(host.Dir, trashDir)
	if err := os.MkdirAll(trash, dirMode); err != nil {
		return nil, err
	}
	gone := filepath.Join(trash, rand.Text())
	if err := os.Rename(dir, gone); err != nil {
		return nil, err
	}
	if err := sandbox.RemoveAll(gone); err != nil {
		return nil, fmt.Errorf("remove the files of the deleted sandbox: %w", err)
	}
	return &found, nil
}

// exists returns nil when the folder dir holds a sandbox, and ErrNotFound
// otherwise.
func exists(dir string) error {
	_, err := os.Stat(filepath.Join(dir, settingsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// foundIf returns nil when found, and ErrNotFound otherwise.
func foundIf(found bool) error {
	if found {
		return nil
	}
	return ErrNotFound
}

// pause waits a moment, for an owner that starts or ends, until ctx is
// done.
func pause(ctx context.Context) error {
	select {
	case <-time.After(lockPoll):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
