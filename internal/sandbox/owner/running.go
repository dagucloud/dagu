// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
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
// runs, or while a step uses or waits for it. The owner whose turn is first
// asks the idle sandbox that a step used the longest ago to stop, and the
// owners take the places that come free in the order of their turns, so that
// no step starves.

// slotPoll is how often an owner that waits for a place looks again.
const slotPoll = 250 * time.Millisecond

// errInUse is the answer of an owner to a stop while a step uses or waits
// for its sandbox.
var errInUse = errors.New("the sandbox is in use")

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

// takeSlot takes a place for the sandbox in dir among the limit sandboxes
// that run at once on the host. While none is free, it waits in turn with
// the other owners of the host, and calls wait once with the count of the
// sandboxes that run. While its turn is first, it asks the sandboxes that
// run to stop, the one that a step used the longest ago first, until one
// that is idle agrees, and asks again at each look until that one stopped.
func takeSlot(ctx context.Context, host, dir string, limit int, wait func(running int)) (_ *held, err error) {
	var turn *held
	defer func() {
		if turn != nil {
			err = errors.Join(err, turn.release())
		}
	}()
	var stopping string
	for {
		slot, running, ahead, err := tryTakeSlot(host, dir, limit, &turn)
		if err != nil || slot != nil {
			return slot, err
		}
		if wait != nil {
			wait(len(running))
			wait = nil
		}
		if ahead == 0 && !slices.Contains(running, stopping) {
			stopping = stopIdlest(lastUses(running))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(slotPoll):
		}
	}
}

// tryTakeSlot takes a place for the sandbox in dir if fewer than limit
// sandboxes run and wait in a turn before *turn. Otherwise it returns the
// folders of the sandboxes that run and the count of the turns before
// *turn, which it takes, the last, if it is nil.
func tryTakeSlot(host, dir string, limit int, turn **held) (_ *held, running []string, ahead int, err error) {
	runningPath, waitingPath := filepath.Join(host, runningDir), filepath.Join(host, waitingDir)
	for _, path := range []string{runningPath, waitingPath} {
		if err := os.MkdirAll(path, dirMode); err != nil {
			return nil, nil, 0, err
		}
	}
	lock := newLock(filepath.Join(host, runningLockFile))
	if err := lock.Lock(); err != nil {
		return nil, nil, 0, err
	}
	defer func() { _ = lock.Unlock() }()
	err = eachHeld(runningPath, func(name string) error {
		data, err := os.ReadFile(filepath.Join(runningPath, name)) //nolint:gosec // a file of running/
		running = append(running, string(data))
		return err
	})
	if err != nil {
		return nil, nil, 0, err
	}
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
		return nil, nil, 0, err
	}
	if len(running)+ahead < limit {
		slot, err := hold(filepath.Join(runningPath, key(dir)), dir)
		return slot, nil, 0, err
	}
	if *turn == nil {
		if *turn, err = hold(filepath.Join(waitingPath, fmt.Sprintf("%020d", last+1)), ""); err != nil {
			return nil, nil, 0, err
		}
	}
	return nil, running, ahead, nil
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
		err = os.WriteFile(path, []byte(text), fileMode)
	}
	if err != nil {
		return nil, errors.Join(err, os.Remove(path), lock.Close())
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
		if askStop(dir) == nil {
			return dir
		}
	}
	return ""
}

// askStop asks the owner of the sandbox in dir to stop it and end, which it
// does unless the sandbox is in use.
func askStop(dir string) error {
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
	if !rep.Stopping {
		return errors.New(rep.Error)
	}
	return nil
}

// stopIdle stops the sandbox and ends the owner for the stop of conn, unless
// a step uses or waits for the sandbox.
func (o *owner) stopIdle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetWriteDeadline(time.Now().Add(requestTimeout))
	if o.inUse() {
		_ = writeFrame(conn, reply{Error: errInUse.Error()})
		return
	}
	_ = writeFrame(conn, reply{Stopping: true})
	o.stop()
	o.end(nil)
}

// inUse reports whether a step uses or waits for the sandbox.
func (o *owner) inUse() bool {
	return len(o.leases) > 0 || len(o.queue) > 0 || len(o.slotSessions) > 0
}

// taking is a wait for a place, which cancel ends.
type taking struct {
	cancel context.CancelFunc
}

// slotSession is a command whose sandbox waits for a place to start again:
// it ended since the step began to use it.
type slotSession struct {
	conn net.Conn
	req  *sessionRequest
	told bool
}

// placed reports whether the sandbox runs, or holds a place to start. If
// not, the owner waits for a place, and slotTaken follows.
func (o *owner) placed() bool {
	if o.running() || o.slot != nil {
		return true
	}
	if o.taking == nil {
		ctx, cancel := context.WithCancel(context.Background())
		t := &taking{cancel: cancel}
		o.taking = t
		host, dir, limit := o.cfg.Host, o.cfg.Dir, o.limits.MaxRunning
		go func() {
			slot, err := takeSlot(ctx, host, dir, limit, func(running int) {
				o.do(func() { o.waitSlot(t, running) })
			})
			if !o.do(func() { o.slotTaken(t, slot, err) }) && slot != nil {
				_ = slot.release()
			}
		}()
	}
	return false
}

// waitSlot tells the steps that wait why, once the wait t knows how many
// sandboxes run.
func (o *owner) waitSlot(t *taking, running int) {
	if o.taking != t {
		return
	}
	o.slotWait = fmt.Sprintf("%d sandboxes run on this host, as many as sandbox.max_running allows. The step waits until one of them is idle, and Dagu stops that one.", running)
	o.tellSlotWait()
}

// tellSlotWait tells each step that waits for a place why, once.
func (o *owner) tellSlotWait() {
	if o.slotWait == "" {
		return
	}
	for _, l := range o.queue {
		if !l.slotTold {
			l.slotTold = true
			o.note(l, o.slotWait)
		}
	}
	for i := range o.slotSessions {
		s := &o.slotSessions[i]
		if !s.told {
			s.told = true
			_ = s.conn.SetWriteDeadline(time.Now().Add(requestTimeout))
			_ = writeFrame(s.conn, reply{Note: o.slotWait})
		}
	}
}

// slotTaken ends the wait t, which took slot or failed with err, and starts
// the sandbox for the steps that wait.
func (o *owner) slotTaken(t *taking, slot *held, err error) {
	if o.taking != t {
		// settleSlot ended the wait, which took a place meanwhile.
		if slot != nil {
			o.releaseSlot(slot)
		}
		return
	}
	o.taking, o.slotWait = nil, ""
	for _, l := range o.queue {
		l.slotTold = false
	}
	sessions := o.slotSessions
	o.slotSessions = nil
	if err != nil {
		err = fmt.Errorf("take a place among the sandboxes that run on this host: %w", err)
		if len(o.queue) > 0 {
			o.refuse(o.queue[0], err)
		}
		for _, s := range sessions {
			_ = s.conn.SetWriteDeadline(time.Now().Add(requestTimeout))
			_ = writeFrame(s.conn, reply{Error: err.Error()})
			_ = s.conn.Close()
		}
		o.advance()
		return
	}
	o.slot = slot
	o.advance()
	for _, s := range sessions {
		o.startSession(s.conn, s.req)
	}
}

// settleSlot ends the wait for a place once no step waits for the sandbox
// to start, and frees the place once the sandbox does not run and no step
// uses or waits for it.
func (o *owner) settleSlot() {
	if o.taking != nil && len(o.queue) == 0 && len(o.slotSessions) == 0 {
		o.taking.cancel()
		o.taking, o.slotWait = nil, ""
	}
	if o.slot != nil && o.machine == nil && !o.inUse() {
		o.releaseSlot(o.slot)
		o.slot = nil
	}
}

// dropSlot ends the wait for a place and frees the place, as the owner
// ends.
func (o *owner) dropSlot() {
	if o.taking != nil {
		o.taking.cancel()
		o.taking = nil
	}
	if o.slot != nil {
		o.releaseSlot(o.slot)
		o.slot = nil
	}
	for _, s := range o.slotSessions {
		_ = s.conn.Close()
	}
	o.slotSessions = nil
}

func (o *owner) releaseSlot(slot *held) {
	if err := slot.release(); err != nil {
		o.log.Printf("free the place of the sandbox among those that run: %v", err)
	}
}
