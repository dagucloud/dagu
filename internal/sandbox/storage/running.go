// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/gofrs/flock"
)

// sandbox.max_running bounds the sandboxes that run at once over every Dagu
// process of a host (Spec 117, "Configuration"):
//
//	running/<key>   one per place; its owner holds its lock
//	waiting/<turn>  one per owner that waits for a place; the owner holds
//	                its lock, and the numbers of the names order the turns
//
// The host releases the lock of a file when its process ends, also when it
// is killed, and a file whose lock nobody holds counts no more. Both folders
// change only under running.lock. An owner holds a place while its sandbox
// starts or runs, or while a step uses or waits for it. The owner whose
// turn is first asks the idle sandbox that a step used the longest ago to
// stop, and the owners take the places that come free in the order of
// their turns, so that no step starves.

// slotPoll is how often an owner that waits for a place looks again.
const slotPoll = 250 * time.Millisecond

// Place is a file of running/ or waiting/ whose lock this process holds:
// a place among the sandboxes that run at once on a host, or a turn to wait
// for one.
type Place struct {
	lock *flock.Flock
	path string
}

// Release removes the file and releases its lock.
func (p *Place) Release() error {
	err := os.Remove(p.path)
	return errors.Join(err, p.lock.Close())
}

// TakePlace takes a place for the sandbox in b among the sandboxes that run
// at once on the host, at most limit() of them. It reads limit at each
// look, so that a change of sandbox.max_running applies to a wait that
// runs. While no place is free, it waits in turn with the other owners of
// the host, and calls wait once, with the limit. While its turn is first,
// it gives the sandboxes that run to stop, which asks them to stop until
// one that is idle agrees, and returns that one, or a zero Box when none
// agreed. It calls stop again at each look once that one no longer runs.
func (h Host) TakePlace(ctx context.Context, b Box, limit func() int, wait func(limit int), stop func(running []Box) Box) (_ *Place, err error) {
	var turn *Place
	defer func() {
		if turn == nil {
			return
		}
		// Joined only on failure, so that a cancel alone stays ctx.Err().
		if failed := turn.Release(); failed != nil {
			err = errors.Join(err, failed)
		}
	}()
	var stopping Box
	for {
		n := limit()
		slot, stoppable, err := tryTakeSlot(h.Dir, b.Dir, n, &turn)
		if err != nil || slot != nil {
			return slot, err
		}
		if wait != nil {
			wait(n)
			wait = nil
		}
		if len(stoppable) > 0 && !slices.Contains(stoppable, stopping) {
			stopping = stop(stoppable)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(slotPoll):
		}
	}
}

// tryTakeSlot takes a place for the sandbox in dir if fewer than limit
// sandboxes run and wait in a turn before *turn. Otherwise it takes the
// last turn into *turn if it is nil, and returns the sandboxes that run,
// which the owner asks to stop, while no turn comes before *turn.
func tryTakeSlot(host, dir string, limit int, turn **Place) (_ *Place, stoppable []Box, err error) {
	runningPath, waitingPath := filepath.Join(host, runningDir), filepath.Join(host, waitingDir)
	for _, path := range []string{runningPath, waitingPath} {
		if err := os.MkdirAll(path, dirMode); err != nil {
			return nil, nil, err
		}
	}
	lock := newLock(filepath.Join(host, runningLockFile))
	if err := lock.Lock(); err != nil {
		return nil, nil, err
	}
	defer func() { _ = lock.Unlock() }()
	var running []Box
	err = eachHeld(runningPath, func(name string) error {
		data, err := os.ReadFile(filepath.Join(runningPath, name)) //nolint:gosec // a file of running/
		running = append(running, Box{Dir: string(data)})
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	var ahead int
	var last uint64
	err = eachHeld(waitingPath, func(name string) error {
		n, err := strconv.ParseUint(name, 10, 64)
		if err != nil {
			return fmt.Errorf("the turn %s: %w", name, err)
		}
		if *turn == nil || name < filepath.Base((*turn).path) {
			ahead++
		}
		last = max(last, n)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if len(running)+ahead < limit {
		slot, err := hold(filepath.Join(runningPath, key(dir)), dir)
		return slot, nil, err
	}
	if *turn == nil {
		if *turn, err = hold(filepath.Join(waitingPath, fmt.Sprintf("%020d", last+1)), ""); err != nil {
			return nil, nil, err
		}
	}
	if ahead > 0 {
		return nil, nil, nil
	}
	return nil, running, nil
}

// hold makes the file at path with text, and holds its lock. Only a process
// that holds running.lock calls it.
func hold(path, text string) (*Place, error) {
	lock := newLock(path)
	ok, err := lock.TryLock()
	if err == nil && !ok {
		err = fmt.Errorf("another process holds %s", path)
	}
	if err == nil {
		err = os.WriteFile(path, []byte(text), fileMode) // #nosec G703 -- a file of running/ or waiting/ of the host
	}
	if err != nil {
		return nil, errors.Join(err, os.Remove(path), lock.Close()) // #nosec G703 -- a file of running/ or waiting/ of the host
	}
	return &Place{lock: lock, path: path}, nil
}

// eachHeld calls fn with the name of each file in dir whose lock a process
// holds, and removes the others, whose processes ended. Only a process that
// holds running.lock calls it.
func eachHeld(dir string, fn func(name string) error) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		lock := flock.New(path, flock.SetFlag(os.O_RDWR))
		free, err := lock.TryLock()
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// Its owner released it meanwhile.
			continue
		case err != nil:
			return err
		case free:
			err = errors.Join(os.Remove(path), lock.Close())
		default:
			err = fn(e.Name())
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
