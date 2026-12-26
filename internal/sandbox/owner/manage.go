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
		done, err := askStop(ctx, conn, stopRequest{})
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
// the owner of the sandbox agreed, or once it moved the folder of a
// sandbox without an owner out of its place, with the Ending of the
// deletion. It fails with ErrInUse when a step or a shell uses the
// sandbox, or waits for it, as its owner decides. A step that asks after
// the owner decided makes a new sandbox.
func Delete(ctx context.Context, host Host, ns Namespace, name string) (Ending, error) {
	dir, err := namedPath(host, ns, name)
	if err != nil {
		return nil, err
	}
	for attempts := 0; attempts < maxAttempts; {
		conn, err := dial(dir)
		if err != nil {
			removal, err := removeIdle(ctx, host, dir, false)
			switch {
			case err != nil:
				return nil, err
			case removal != nil:
				return removal, nil
			}
			continue
		}
		done, err := askStop(ctx, conn, stopRequest{Delete: true})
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
					removal, err := removeIdle(ctx, host, dir, true)
					switch {
					case err != nil:
						return err
					case removal != nil:
						return removal.Wait(ctx)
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

// removeIdle moves the folder of the sandbox in dir to trash/ while no
// owner runs in it, and returns the Ending of the removal of its files
// from there, which holds disk.lock as removeFolder does. It fails with
// ErrNotFound when the folder held no sandbox, unless an owner deleted its
// files already. It waits a moment and returns nil while an owner starts
// or ends.
func removeIdle(ctx context.Context, host Host, dir string, deleted bool) (Ending, error) {
	// Without the folder of the sandbox, nothing is left to delete, and
	// disk.lock would make the folder of the host.
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return noFolder(deleted)
	} else if err != nil {
		return nil, err
	}
	unlock, err := lockWait(ctx, newLock(filepath.Join(host.Dir, diskLockFile)))
	if err != nil {
		return nil, err
	}
	trashed, found, err := trashFolder(host.Dir, dir, false)
	if err == nil && trashed != "" && (found || deleted) {
		// The files of a sandbox in which steps installed tools can take
		// longer to remove than a caller waits.
		return endingOf(func() error {
			defer unlock()
			return removeTrashed(trashed)
		}), nil
	}
	if err == nil && trashed != "" {
		// A folder without a sandbox holds only what an owner keeps beside
		// one.
		if err = removeTrashed(trashed); err == nil {
			err = ErrNotFound
		}
	}
	unlock()
	switch {
	case errors.Is(err, errFolderGone):
		return noFolder(deleted)
	case err != nil:
		return nil, err
	}
	// An owner starts, or ends after a deletion.
	return nil, pause(ctx)
}

// noFolder returns the Ending of a deletion that found no folder: one that
// ended once an owner deleted the files of the sandbox, and ErrNotFound
// otherwise.
func noFolder(deleted bool) (Ending, error) {
	if !deleted {
		return nil, ErrNotFound
	}
	return endedWith(nil), nil
}

// askStop sends req over conn, and returns nil once the owner agreed, or
// how it refused. Once it agreed, conn brings how the stop or the deletion
// went, which awaitStop reads. It returns errGone when the owner ended
// before it answered, and waits for the answer until ctx ends, and at most
// requestTimeout: the owner answers at once.
func askStop(ctx context.Context, conn net.Conn, req stopRequest) (*stopped, error) {
	if err := conn.SetDeadline(time.Now().Add(requestTimeout)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	// An answer that came before ctx ended counts: once the owner agreed,
	// it ends the sandbox whatever the client does.
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(interrupted)
		_ = conn.SetDeadline(time.Now())
	})
	var rep reply
	err := writeFrame(conn, request{Stop: &req})
	if err == nil {
		err = readFrame(conn, &rep)
	}
	if !stop() {
		<-interrupted
		if err != nil {
			_ = conn.Close()
			return nil, ctx.Err()
		}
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
// A stop fails with ErrNotFound once a deletion took its place.
func awaitStop(dir string, conn net.Conn) error {
	defer func() { _ = conn.Close() }()
	var rep reply
	if err := readFrame(conn, &rep); err != nil {
		return fmt.Errorf("the owner of the sandbox ended before it told how the sandbox ended; see %s", filepath.Join(dir, logFile))
	}
	switch {
	case rep.Stopped != nil && rep.Stopped.Missing:
		return ErrNotFound
	case rep.Stopped != nil:
		return nil
	}
	return errors.New(rep.Error)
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
// and errFolderGone when there is no folder. It moves the folder while it
// holds the start lock and the lock of the owner: a process that waits for
// either lock then finds that the folder moved, and a removal that stops
// halfway leaves no part of a sandbox in its place. The caller holds
// disk.lock, under which a cleanup empties trash/.
func trashFolder(host, dir string, spareKept bool) (string, bool, error) {
	unlock, err := tryStart(dir)
	if err != nil || unlock == nil {
		return "", false, err
	}
	defer unlock()
	if conn, err := dial(dir); err == nil {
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
	err = exists(dir)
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
