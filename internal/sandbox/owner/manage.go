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

// Ending is a stop or a deletion of a sandbox that its owner agreed to,
// which goes on whatever its caller does.
type Ending interface {
	// Wait waits until the sandbox stopped, or was deleted, and returns
	// how that went, or ctx.Err() once ctx is done first. It can be called
	// again.
	Wait(ctx context.Context) error
}

// ending is an Ending whose end a goroutine waits for.
type ending struct {
	done chan struct{}
	err  error
}

// endingOf returns the Ending that finish ends, which it runs at once in
// a goroutine of its own.
func endingOf(finish func() error) *ending {
	e := &ending{done: make(chan struct{})}
	go func() {
		defer close(e.done)
		e.err = finish()
	}()
	return e
}

// endedWith returns an Ending that ended with err.
func endedWith(err error) *ending {
	e := &ending{done: make(chan struct{}), err: err}
	close(e.done)
	return e
}

func (e *ending) Wait(ctx context.Context) error {
	select {
	case <-e.done:
		return e.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop stops the sandbox name of ns and keeps its files. It returns once
// the owner of the sandbox agreed, with the Ending of the stop, which
// saves the files first and can take minutes. It fails with ErrInUse when
// a step or a shell uses the sandbox, or waits for it, as its owner
// decides, so that no step that asks at the same moment loses it.
func Stop(ctx context.Context, host Host, ns Namespace, name string) (Ending, error) {
	dir, err := namedPath(host, ns, name)
	if err != nil {
		return nil, err
	}
	for attempts := 0; attempts < maxAttempts; {
		conn, err := dial(dir)
		if err != nil {
			running, err := ownerLives(dir)
			switch {
			case err != nil:
				return nil, err
			case running:
				// The owner starts, or ends after a stop.
				if err := pause(ctx); err != nil {
					return nil, err
				}
				continue
			}
			if err := exists(dir); err != nil {
				return nil, err
			}
			return endedWith(nil), nil
		}
		done, err := askStop(conn, stopRequest{})
		switch {
		case errors.Is(err, errGone):
			attempts++
		case err != nil:
			return nil, err
		case done == nil:
			return endingOf(func() error { return awaitStop(dir, conn) }), nil
		case done.InUse != "":
			return nil, fmt.Errorf("%w: %s", ErrInUse, done.InUse)
		default:
			return nil, ErrNotFound
		}
	}
	return nil, fmt.Errorf("the owner of the sandbox in %s ended %d times before it answered; see %s",
		dir, maxAttempts, filepath.Join(dir, logFile))
}

// Delete deletes the sandbox name of ns with its files. It returns once
// the owner of the sandbox agreed, or once it removed the folder of a
// sandbox without an owner, with the Ending of the deletion. It fails with
// ErrInUse when a step or a shell uses the sandbox, or waits for it, as its
// owner decides. A step that asks after the owner decided makes a new
// sandbox.
func Delete(ctx context.Context, host Host, ns Namespace, name string) (Ending, error) {
	dir, err := namedPath(host, ns, name)
	if err != nil {
		return nil, err
	}
	for attempts := 0; attempts < maxAttempts; {
		conn, err := dial(dir)
		if err != nil {
			removed, err := removeIdle(ctx, host, dir, false)
			switch {
			case err != nil:
				return nil, err
			case removed:
				return endedWith(nil), nil
			}
			continue
		}
		done, err := askStop(conn, stopRequest{Delete: true})
		switch {
		case errors.Is(err, errGone):
			attempts++
		case err != nil:
			return nil, err
		case done == nil:
			// The owner deleted the files of the sandbox once it ended, and
			// left the rest of its folder.
			ctx := context.WithoutCancel(ctx)
			return endingOf(func() error {
				if err := awaitStop(dir, conn); err != nil {
					return err
				}
				for {
					// A step that asked after the deletion made a new sandbox.
					if conn, err := dial(dir); err == nil {
						return conn.Close()
					}
					if removed, err := removeIdle(ctx, host, dir, true); err != nil || removed {
						return err
					}
				}
			}), nil
		case done.InUse != "":
			return nil, fmt.Errorf("%w: %s", ErrInUse, done.InUse)
		}
		// The owner held no sandbox, and ended.
	}
	return nil, fmt.Errorf("the owner of the sandbox in %s ended %d times before it answered; see %s",
		dir, maxAttempts, filepath.Join(dir, logFile))
}

// removeIdle removes the folder of the sandbox in dir while no owner runs
// in it, and reports whether it is gone. It fails with ErrNotFound when the
// folder held no sandbox, unless an owner deleted its files already. It
// waits a moment and reports false while an owner starts or ends.
func removeIdle(ctx context.Context, host Host, dir string, deleted bool) (bool, error) {
	// Without the folder of the sandbox, nothing is left to delete, and
	// disk.lock would make the folder of the host.
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return true, foundIf(deleted)
	} else if err != nil {
		return false, err
	}
	var found *bool
	err := withDiskLock(ctx, host.Dir, func() (err error) {
		found, err = removeFolder(host.Dir, dir, false)
		return err
	})
	switch {
	case errors.Is(err, errFolderGone):
		return true, foundIf(deleted)
	case err != nil:
		return false, err
	case found != nil:
		return true, foundIf(deleted || *found)
	}
	return false, pause(ctx)
}

// askStop sends req over conn, and returns nil once the owner agreed, or
// how it refused. Once it agreed, conn brings how the stop or the deletion
// went, which awaitStop reads. It returns errGone when the owner ended
// before it answered, and waits at most requestTimeout for the answer: the
// owner answers at once.
func askStop(conn net.Conn, req stopRequest) (*stopped, error) {
	if err := conn.SetDeadline(time.Now().Add(requestTimeout)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	var rep reply
	err := writeFrame(conn, request{Stop: &req})
	if err == nil {
		err = readFrame(conn, &rep)
	}
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		_ = conn.Close()
		return nil, fmt.Errorf("the owner of the sandbox did not answer within %s", requestTimeout)
	case err != nil:
		_ = conn.Close()
		return nil, errGone
	case rep.Stopping:
		return nil, conn.SetDeadline(time.Time{})
	}
	_ = conn.Close()
	if rep.Stopped != nil {
		return rep.Stopped, nil
	}
	return nil, errors.New(rep.Error)
}

// awaitStop reads how the stop or the deletion that the owner of the
// sandbox in dir agreed to over conn went, which it tells once it ended.
func awaitStop(dir string, conn net.Conn) error {
	defer func() { _ = conn.Close() }()
	var rep reply
	if err := readFrame(conn, &rep); err != nil {
		return fmt.Errorf("the owner of the sandbox ended before it told how the sandbox ended; see %s", filepath.Join(dir, logFile))
	}
	if rep.Stopped != nil {
		return nil
	}
	return errors.New(rep.Error)
}

// removeFolder removes the folder of the sandbox in dir while no owner
// runs, starts, or ends in it, and reports whether it held a sandbox. With
// spareKept, it leaves a sandbox in which a person opened a shell. It
// returns nil when it removed nothing, and errFolderGone when there is no
// folder. While it holds the start lock and the lock of the owner, it
// moves the folder to trash/ of host at once: a process that waits for
// either lock then finds that the folder moved, and a removal that stops
// halfway leaves no part of a sandbox in its place. The caller holds
// disk.lock, under which a cleanup empties trash/.
func removeFolder(host, dir string, spareKept bool) (*bool, error) {
	unlock, err := tryStart(dir)
	if err != nil || unlock == nil {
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
	if spareKept {
		if kept, err := present(filepath.Join(dir, keptFile)); err != nil || kept {
			return nil, err
		}
	}
	err = exists(dir)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	found := err == nil
	trash := filepath.Join(host, trashDir)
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
