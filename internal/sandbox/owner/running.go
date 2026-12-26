// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// sandbox.max_memory and sandbox.max_cpus bound the sandboxes that run at
// once over every Dagu process of a host, by the sum of their memory and
// of their CPUs (Spec 117, "Configuration"):
//
//	running/<key>   one per sandbox that runs or starts, with its share;
//	                its owner holds its lock
//	waiting/<turn>  one per owner that waits for a share; the owner holds
//	                its lock, and the numbers of the names order the turns
//
// The host releases the lock of a file when its process ends, also when it
// is killed, and a file whose lock nobody holds counts no more. Both folders
// change only under running.lock. An owner holds a share while its sandbox
// starts or runs, or while a step uses or waits for it. An owner takes a
// share only when no turn comes before its own, so that small sandboxes do
// not starve a large one. The owner whose turn is first asks idle
// sandboxes to stop, the one that a step used the longest ago first, until
// the shares of those that agreed make room for its own.

// slotPoll is how often an owner that waits for a share looks again.
const slotPoll = 250 * time.Millisecond

// share is what a sandbox that runs or starts holds of the limits of its
// host.
type share struct {
	// Dir is the folder of the sandbox.
	Dir    string `json:"dir"`
	CPUs   int    `json:"cpus"`
	Memory int64  `json:"memory"`
}

// sum returns the CPUs and the memory of shares together.
func sum(shares []share) share {
	var s share
	for _, sh := range shares {
		s.CPUs += sh.CPUs
		s.Memory += sh.Memory
	}
	return s
}

// Admit returns nil when a sandbox with cpus and memory, in bytes, fits
// within l while no other sandbox runs, and otherwise an error that names
// the size, the limit, and its key: such a sandbox never runs. A size of
// 0, which a description of a sandbox leaves out, fits.
func (l Limits) Admit(cpus int, memory int64) error {
	switch {
	case memory > l.MaxMemory:
		return fmt.Errorf("the sandbox asks for %s of memory, over the %s of %s of this host",
			sandbox.FormatSize(memory), sandbox.FormatSize(l.MaxMemory), config.SandboxMaxMemoryKey)
	case l.MaxCPUs > 0 && cpus > l.MaxCPUs:
		return fmt.Errorf("the sandbox asks for %d CPUs, over the %d of %s of this host", cpus, l.MaxCPUs, config.SandboxMaxCPUsKey)
	}
	return nil
}

// fits reports whether need fits beside the shares that held sums.
func (l Limits) fits(held, need share) bool {
	return held.Memory+need.Memory <= l.MaxMemory && (l.MaxCPUs == 0 || held.CPUs+need.CPUs <= l.MaxCPUs)
}

// held is a file of running/ or waiting/ whose lock this process holds.
type held struct {
	lock *flock.Flock
	path string
	// share is what a file of running/ holds.
	share share
}

// release removes the file and releases its lock.
func (h *held) release() error {
	err := os.Remove(h.path)
	return errors.Join(err, h.lock.Close())
}

// slotLook is what a look for a share found while the share did not fit.
type slotLook struct {
	// running are the shares of the sandboxes that run or start.
	running []share
	// ahead counts the owners whose turns come before this one.
	ahead int
}

// waitText tells why need does not fit after look: what it needs, what
// the sandboxes that run hold, and the limit.
func (l slotLook) waitText(need share, lim Limits) string {
	used := sum(l.running)
	text := fmt.Sprintf("The sandbox needs %s of memory, and the sandboxes that run on this host hold %s of the %s of %s.",
		sandbox.FormatSize(need.Memory), sandbox.FormatSize(used.Memory), sandbox.FormatSize(lim.MaxMemory), config.SandboxMaxMemoryKey)
	if lim.MaxCPUs > 0 {
		text += fmt.Sprintf(" It needs %d CPUs, and they hold %d of the %d of %s.", need.CPUs, used.CPUs, lim.MaxCPUs, config.SandboxMaxCPUsKey)
	}
	switch {
	case l.ahead == 1:
		text += " Another sandbox waits for its share before it."
	case l.ahead > 1:
		text += " " + strconv.Itoa(l.ahead) + " other sandboxes wait for their shares before it."
	}
	return text
}

// takeSlot takes need, the share of the sandbox in need.Dir, among the
// sandboxes that run at once on host, within the limits that limits
// returns. It reads them at each look, so that a change applies to a wait
// that runs, and fails once need alone is over one. While need does not
// fit, it waits in turn with the other owners of the host, and calls wait
// once, with why. While its turn is first, it asks idle sandboxes to stop,
// the one that a step used the longest ago first, until the shares of
// those that agreed make room for need.
func takeSlot(ctx context.Context, host string, need share, limits func() (Limits, error), wait func(text string)) (_ *held, err error) {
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
	// stopping holds the sandboxes that agreed to stop, until they no
	// longer run.
	stopping := map[string]bool{}
	for {
		lim, err := limits()
		if err != nil {
			return nil, err
		}
		if err := lim.Admit(need.CPUs, need.Memory); err != nil {
			return nil, err
		}
		slot, look, err := tryTakeSlot(host, need, lim, &turn)
		switch {
		case err != nil:
			return nil, fmt.Errorf("take a share among the sandboxes that run on this host: %w", err)
		case slot != nil:
			return slot, nil
		}
		if wait != nil {
			wait(look.waitText(need, lim))
			wait = nil
		}
		if look.ahead == 0 {
			stopIdlest(look.running, need, lim, stopping)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(slotPoll):
		}
	}
}

// tryTakeSlot takes need if no turn comes before *turn and need fits
// within lim. Otherwise it takes the last turn into *turn if it is nil, and
// returns what it found.
func tryTakeSlot(host string, need share, lim Limits, turn **held) (*held, slotLook, error) {
	runningPath, waitingPath := filepath.Join(host, runningDir), filepath.Join(host, waitingDir)
	for _, path := range []string{runningPath, waitingPath} {
		if err := os.MkdirAll(path, dirMode); err != nil {
			return nil, slotLook{}, err
		}
	}
	unlock, err := lockRunning(context.Background(), host)
	if err != nil {
		return nil, slotLook{}, err
	}
	defer unlock()
	running, err := readShares(runningPath)
	if err != nil {
		return nil, slotLook{}, err
	}
	var look slotLook
	var last uint64
	err = eachHeld(waitingPath, func(name string) error {
		n, err := strconv.ParseUint(name, 10, 64)
		if err != nil {
			return fmt.Errorf("the turn %s: %w", name, err)
		}
		if *turn == nil || name < filepath.Base((*turn).path) {
			look.ahead++
		}
		last = max(last, n)
		return nil
	})
	if err != nil {
		return nil, slotLook{}, err
	}
	if look.ahead == 0 && lim.fits(sum(running), need) {
		data, err := json.Marshal(need)
		if err != nil {
			return nil, slotLook{}, err
		}
		slot, err := hold(filepath.Join(runningPath, key(need.Dir)), data)
		if err != nil {
			return nil, slotLook{}, err
		}
		slot.share = need
		return slot, slotLook{}, nil
	}
	if *turn == nil {
		if *turn, err = hold(filepath.Join(waitingPath, fmt.Sprintf("%020d", last+1)), nil); err != nil {
			return nil, slotLook{}, err
		}
	}
	look.running = running
	return nil, look, nil
}

// runningShares returns the shares of the sandboxes that run or start on
// host.
func runningShares(ctx context.Context, host string) ([]share, error) {
	runningPath := filepath.Join(host, runningDir)
	if _, err := os.Stat(runningPath); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	unlock, err := lockRunning(ctx, host)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return readShares(runningPath)
}

// lockRunning takes running.lock of host, and waits while another process
// holds it, until ctx is done.
func lockRunning(ctx context.Context, host string) (unlock func(), err error) {
	return lockWait(ctx, newLock(filepath.Join(host, runningLockFile)))
}

// readShares returns the shares of the files of dir, running/. Only a
// process that holds running.lock calls it.
func readShares(dir string) ([]share, error) {
	var shares []share
	err := eachHeld(dir, func(name string) error {
		data, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // a file of running/
		if err != nil {
			return err
		}
		var s share
		if err := json.Unmarshal(data, &s); err != nil {
			return fmt.Errorf("read the share %s: %w", name, err)
		}
		shares = append(shares, s)
		return nil
	})
	return shares, err
}

// hold makes the file at path with data, and holds its lock. Only a process
// that holds running.lock calls it.
func hold(path string, data []byte) (*held, error) {
	lock := newLock(path)
	ok, err := lock.TryLock()
	if err == nil && !ok {
		err = fmt.Errorf("another process holds %s", path)
	}
	if err == nil {
		err = os.WriteFile(path, data, fileMode) // #nosec G703 -- a file of running/ or waiting/ of the host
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

// stopIdlest asks the sandboxes of running to stop, the one that a step
// used the longest ago first, until need fits within lim beside the shares
// of those that do not stop. stopping holds those that agreed before, and
// gets those that agree now. A sandbox in use refuses.
func stopIdlest(running []share, need share, lim Limits, stopping map[string]bool) {
	for dir := range stopping {
		if !slices.ContainsFunc(running, func(s share) bool { return s.Dir == dir }) {
			delete(stopping, dir)
		}
	}
	stays := slices.DeleteFunc(slices.Clone(running), func(s share) bool { return stopping[s.Dir] })
	used := map[string]time.Time{}
	for _, s := range stays {
		used[s.Dir] = lastUse(s.Dir)
	}
	idlest := slices.SortedFunc(slices.Values(stays), func(a, b share) int {
		return cmp.Or(used[a.Dir].Compare(used[b.Dir]), strings.Compare(a.Dir, b.Dir))
	})
	for _, s := range idlest {
		if lim.fits(sum(stays), need) {
			return
		}
		if evict(s.Dir) == nil {
			stopping[s.Dir] = true
			stays = slices.DeleteFunc(stays, func(o share) bool { return o.Dir == s.Dir })
		}
	}
}

// evict asks the owner of the sandbox in dir to stop it and end, for a
// step of another sandbox that needs its share, and returns nil once the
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

// placed reports whether the sandbox, which does not run, holds the share
// to start with want. If not, the owner waits for that share, and slotTaken
// follows. A sandbox that restarts with other sizes gives back the share
// that it holds, and takes the new one in turn.
func (o *owner) placed(want settings) bool {
	need := share{Dir: o.cfg.Dir, CPUs: want.CPUs, Memory: want.Memory}
	if o.slot != nil && o.slot.share == need {
		return true
	}
	if o.slot != nil {
		o.releaseSlot()
	}
	switch {
	case o.taking != nil && o.takingFor != need:
		// The wait for another share ends, and slotTaken starts this one.
		o.taking()
	case o.taking == nil:
		ctx, cancel := context.WithCancel(context.Background())
		o.taking, o.takingFor = cancel, need
		host := o.cfg.Host
		go func() {
			slot, err := takeSlot(ctx, host, need, o.limits, func(text string) {
				o.do(func() { o.waitSlot(text) })
			})
			if !o.do(func() { o.slotTaken(slot, err) }) && slot != nil {
				_ = slot.release()
			}
		}()
	}
	return false
}

// waitSlot tells the steps and shells that wait why, once the wait for a
// share knows that it does not fit.
func (o *owner) waitSlot(text string) {
	o.slotWait = text
	o.tellSlotWait()
}

// tellSlotWait tells each step and shell that waits for a share why, once.
func (o *owner) tellSlotWait() {
	if o.slotWait == "" {
		return
	}
	for _, l := range o.queue {
		if !l.slotTold {
			l.slotTold = true
			o.note(l, fmt.Sprintf("%s The %s waits in turn until the sandbox fits, as Dagu stops idle sandboxes for it.", o.slotWait, user(l)))
		}
	}
}

// slotTaken ends the wait for a share, which took slot or failed with err,
// and starts the sandbox for the steps that wait. A wait that settleSlot
// or placed canceled starts anew if a step asks meanwhile.
func (o *owner) slotTaken(slot *held, err error) {
	o.taking, o.slotWait = nil, ""
	if slot != nil {
		o.slot = slot
	}
	switch {
	case err == nil, err == context.Canceled:
		// The cancel alone needs no word; one joined with an error does.
	case slot == nil && !errors.Is(err, context.Canceled) && len(o.queue) > 0:
		o.refuse(o.queue[0], err)
	default:
		// The wait took a share or was canceled but did not free its turn,
		// or no step waits to hear why it failed.
		o.log.Printf("take a share among the sandboxes that run on this host: %v", err)
	}
	o.advance()
}

// settleSlot cancels the wait for a share once no step waits for the
// sandbox, and gives back the share once the sandbox neither runs nor
// starts, and no step uses or waits for it.
func (o *owner) settleSlot() {
	if o.taking != nil && len(o.queue) == 0 {
		o.taking()
	}
	if o.slot != nil && o.machine == nil && o.task == nil && !o.inUse() {
		o.releaseSlot()
	}
}

// dropSlot cancels the wait for a share and gives back the share, as the
// owner ends. A share that the wait takes after the end is given back by
// the wait.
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
		o.log.Printf("give back the share of the sandbox among those that run: %v", err)
	}
	o.slot = nil
}
