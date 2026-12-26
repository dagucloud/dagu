// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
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

// held is a file of running/ or waiting/ whose lock this process holds.
type held struct {
	lock *flock.Flock
	path string
}

// release removes the file and releases its lock.
func (h *held) release() error {
	err := os.Remove(h.path)
	return errors.Join(err, h.lock.Close())
}

// takeSlot takes a place for the sandbox in dir among the sandboxes that
// run at once on the host, at most limit() of them. It reads limit at each
// look, so that a change of sandbox.max_running applies to a wait that
// runs. While no place is free, it waits in turn with the other owners of
// the host, and calls wait once, with the limit. While its turn is first,
// it asks the sandboxes that run to stop, the one that a step used the
// longest ago first, until one that is idle agrees, and asks again at each
// look until that one stopped.
func takeSlot(ctx context.Context, host, dir string, limit func() int, wait func(limit int)) (_ *held, err error) {
	var turn *held
	defer func() {
		if turn == nil {
			return
		}
		// Joined only on failure, so that a cancel alone stays ctx.Err().
		if failed := turn.release(); failed != nil {
			err = errors.Join(err, failed)
		}
	}()
	var stopping string
	for {
		n := limit()
		slot, stoppable, err := tryTakeSlot(host, dir, n, &turn)
		if err != nil || slot != nil {
			return slot, err
		}
		if wait != nil {
			wait(n)
			wait = nil
		}
		if len(stoppable) > 0 && !slices.Contains(stoppable, stopping) {
			stopping = stopIdlest(lastUses(stoppable))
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
// last turn into *turn if it is nil, and returns the folders of the
// sandboxes that run, which the owner asks to stop, while no turn comes
// before *turn.
func tryTakeSlot(host, dir string, limit int, turn **held) (_ *held, stoppable []string, err error) {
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
	var running []string
	err = eachHeld(runningPath, func(name string) error {
		data, err := os.ReadFile(filepath.Join(runningPath, name)) //nolint:gosec // a file of running/
		running = append(running, string(data))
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
func hold(path, text string) (*held, error) {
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
	return &held{lock: lock, path: path}, nil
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

// lastUses returns when a step last used each sandbox of dirs.
func lastUses(dirs []string) map[string]time.Time {
	used := make(map[string]time.Time, len(dirs))
	for _, dir := range dirs {
		used[dir] = lastUse(dir)
	}
	return used
}

// stopIdlest asks the sandboxes of used to stop, the one used the longest
// ago first, until one agrees, and returns its folder, or "".
func stopIdlest(used map[string]time.Time) string {
	dirs := slices.SortedFunc(maps.Keys(used), func(a, b string) int { return used[a].Compare(used[b]) })
	for _, dir := range dirs {
		if evict(dir) == nil {
			return dir
		}
	}
	return ""
}

// evict asks the owner of the sandbox in dir to stop it and end, for a
// step of another sandbox that needs its place, and returns nil once the
// owner agreed, or ended as it held no sandbox. The owner refuses while the
// sandbox is in use. evict gives up after requestTimeout, and the owner
// then stops nothing.
func evict(dir string) error {
	conn, err := dial(dir)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(requestTimeout)); err != nil {
		return err
	}
	if err := writeFrame(conn, request{Stop: &stopRequest{}}); err != nil {
		return err
	}
	var rep reply
	if err := readFrame(conn, &rep); err != nil {
		return err
	}
	switch {
	case rep.Stopping, rep.Stopped != nil && rep.Stopped.Missing:
		return nil
	case rep.Stopped != nil:
		return fmt.Errorf("%w: %s", ErrInUse, rep.Stopped.InUse)
	default:
		return errors.New(rep.Error)
	}
}

// inUse reports whether a step uses or waits for the sandbox.
func (o *owner) inUse() bool {
	return len(o.leases) > 0 || len(o.queue) > 0
}

// placed reports whether the sandbox runs, or holds a place to start. If
// not, the owner waits for a place, and slotTaken follows.
func (o *owner) placed() bool {
	if o.running() || o.slot != nil {
		return true
	}
	if o.taking == nil {
		ctx, cancel := context.WithCancel(context.Background())
		o.taking = cancel
		host, dir := o.cfg.Host, o.cfg.Dir
		limit := func() int { return int(o.maxRunning.Load()) }
		go func() {
			slot, err := takeSlot(ctx, host, dir, limit, func(limit int) {
				o.do(func() { o.waitSlot(limit) })
			})
			if !o.do(func() { o.slotTaken(slot, err) }) && slot != nil {
				_ = slot.release()
			}
		}()
	}
	return false
}

// waitSlot tells the steps and shells that wait why, once the wait for a
// place among the limit sandboxes that run at once knows that none is free.
func (o *owner) waitSlot(limit int) {
	o.slotWait = fmt.Sprintf("sandbox.max_running is %d, and no place among the sandboxes that run on this host is free.", limit)
	o.tellSlotWait()
}

// tellSlotWait tells each step and shell that waits for a place why, once.
func (o *owner) tellSlotWait() {
	if o.slotWait == "" {
		return
	}
	for _, l := range o.queue {
		if !l.slotTold {
			l.slotTold = true
			o.note(l, fmt.Sprintf("%s The %s waits in turn until one of them is idle, and Dagu stops that one.", o.slotWait, user(l)))
		}
	}
}

// slotTaken ends the wait for a place, which took slot or failed with err,
// and starts the sandbox for the steps that wait. A wait that settleSlot
// canceled starts anew if a step asked meanwhile.
func (o *owner) slotTaken(slot *held, err error) {
	o.taking, o.slotWait = nil, ""
	if slot != nil {
		o.slot = slot
	}
	switch {
	case err == nil, err == context.Canceled:
		// The cancel alone needs no word; one joined with an error does.
	case slot == nil && !errors.Is(err, context.Canceled) && len(o.queue) > 0:
		o.refuse(o.queue[0], fmt.Errorf("take a place among the sandboxes that run on this host: %w", err))
	default:
		// The wait took a place or was canceled but did not free its turn,
		// or no step waits to hear why it failed.
		o.log.Printf("take a place among the sandboxes that run on this host: %v", err)
	}
	o.advance()
}

// settleSlot cancels the wait for a place once no step waits for the
// sandbox, and frees the place once the sandbox neither runs nor starts,
// and no step uses or waits for it.
func (o *owner) settleSlot() {
	if o.taking != nil && len(o.queue) == 0 {
		o.taking()
	}
	if o.slot != nil && o.machine == nil && o.task == nil && !o.inUse() {
		o.releaseSlot()
	}
}

// dropSlot cancels the wait for a place and frees the place, as the owner
// ends. A place that the wait takes after the end is freed by the wait.
func (o *owner) dropSlot() {
	if o.taking != nil {
		o.taking()
	}
	if o.slot != nil {
		o.releaseSlot()
	}
}

func (o *owner) releaseSlot() {
	if err := o.slot.release(); err != nil {
		o.log.Printf("free the place of the sandbox among those that run: %v", err)
	}
	o.slot = nil
}
