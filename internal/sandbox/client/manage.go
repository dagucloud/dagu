// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// ErrInUse is the error of a stop or a deletion of a sandbox that a step or
// a shell uses, or waits for.
var ErrInUse = errors.New("the sandbox is in use")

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
func Stop(ctx context.Context, host storage.Host, ns storage.Namespace, name string) (Ending, error) {
	box, err := host.Named(ns, name)
	if err != nil {
		return nil, err
	}
	for attempts := 0; attempts < maxAttempts; {
		conn, err := box.Dial()
		if err != nil {
			running, err := box.OwnerLives()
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
			if err := box.Exists(); err != nil {
				return nil, err
			}
			return endedWith(nil), nil
		}
		done, err := askStop(ctx, conn, ownerwire.StopRequest{})
		switch {
		case errors.Is(err, errGone):
			attempts++
		case err != nil:
			return nil, err
		case done == nil:
			return endingOf(func() error { return awaitStop(box, conn) }), nil
		case done.InUse != "":
			return nil, fmt.Errorf("%w: %s", ErrInUse, done.InUse)
		default:
			return nil, storage.ErrNotFound
		}
	}
	return nil, fmt.Errorf("the owner of the sandbox in %s ended %d times before it answered; see %s",
		box.Dir, maxAttempts, box.LogFile())
}

// Delete deletes the sandbox name of ns with its files. It returns once
// the owner of the sandbox agreed, or once it moved the folder of a
// sandbox without an owner out of its place, with the Ending of the
// deletion. It fails with ErrInUse when a step or a shell uses the
// sandbox, or waits for it, as its owner decides. A step that asks after
// the owner decided makes a new sandbox.
func Delete(ctx context.Context, host storage.Host, ns storage.Namespace, name string) (Ending, error) {
	box, err := host.Named(ns, name)
	if err != nil {
		return nil, err
	}
	for attempts := 0; attempts < maxAttempts; {
		conn, err := box.Dial()
		if err != nil {
			removal, err := removeIdle(ctx, host, box, false)
			switch {
			case err != nil:
				return nil, err
			case removal != nil:
				return removal, nil
			}
			continue
		}
		done, err := askStop(ctx, conn, ownerwire.StopRequest{Delete: true})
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
				if err := awaitStop(box, conn); err != nil {
					return err
				}
				for {
					// A step that asked after the deletion made a new sandbox.
					if conn, err := box.Dial(); err == nil {
						return conn.Close()
					}
					removal, err := removeIdle(ctx, host, box, true)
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
		box.Dir, maxAttempts, box.LogFile())
}

// removeIdle moves the folder of the sandbox in box to trash/ while no
// owner runs in it, and returns the Ending of the removal of its files
// from there, which holds disk.lock as the deletions for space do. It
// fails with storage.ErrNotFound when the folder held no sandbox, unless
// an owner deleted its files already. It waits a moment and returns nil
// while an owner starts or ends.
func removeIdle(ctx context.Context, host storage.Host, box storage.Box, deleted bool) (Ending, error) {
	trashed, found, err := host.Trash(ctx, box)
	switch {
	case errors.Is(err, storage.ErrFolderGone):
		return noFolder(deleted)
	case err != nil:
		return nil, err
	case trashed == nil:
		// An owner starts, or ends after a deletion.
		return nil, pause(ctx)
	case found || deleted:
		// The files of a sandbox in which steps installed tools can take
		// longer to remove than a caller waits.
		return endingOf(trashed.Remove), nil
	}
	// A folder without a sandbox holds only what an owner keeps beside one.
	if err := trashed.Remove(); err != nil {
		return nil, err
	}
	return nil, storage.ErrNotFound
}

// noFolder returns the Ending of a deletion that found no folder: one that
// ended once an owner deleted the files of the sandbox, and
// storage.ErrNotFound otherwise.
func noFolder(deleted bool) (Ending, error) {
	if !deleted {
		return nil, storage.ErrNotFound
	}
	return endedWith(nil), nil
}

// askStop sends req over conn, and returns nil once the owner agreed, or
// how it refused. Once it agreed, conn brings how the stop or the deletion
// went, which awaitStop reads. It returns errGone when the owner ended
// before it answered, and waits for the answer until ctx ends, and at most
// ownerwire.RequestTimeout: the owner answers at once.
func askStop(ctx context.Context, conn net.Conn, req ownerwire.StopRequest) (*ownerwire.Stopped, error) {
	if err := conn.SetDeadline(time.Now().Add(ownerwire.RequestTimeout)); err != nil {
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
	var rep ownerwire.Reply
	err := ownerwire.WriteFrame(conn, ownerwire.Request{Stop: &req})
	if err == nil {
		err = ownerwire.ReadFrame(conn, &rep)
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
		return nil, fmt.Errorf("the owner of the sandbox did not answer within %s", ownerwire.RequestTimeout)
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
// sandbox in box agreed to over conn went, which it tells once it ended.
// A stop fails with storage.ErrNotFound once a deletion took its place.
func awaitStop(box storage.Box, conn net.Conn) error {
	defer func() { _ = conn.Close() }()
	var rep ownerwire.Reply
	if err := ownerwire.ReadFrame(conn, &rep); err != nil {
		return fmt.Errorf("the owner of the sandbox ended before it told how the sandbox ended; see %s", box.LogFile())
	}
	switch {
	case rep.Stopped != nil && rep.Stopped.Missing:
		return storage.ErrNotFound
	case rep.Stopped != nil:
		return nil
	}
	return errors.New(rep.Error)
}

// pausePoll is how long a stop or a deletion waits for an owner that
// starts or ends before it looks again.
const pausePoll = 50 * time.Millisecond

// pause waits a moment, for an owner that starts or ends, until ctx is
// done.
func pause(ctx context.Context) error {
	select {
	case <-time.After(pausePoll):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
