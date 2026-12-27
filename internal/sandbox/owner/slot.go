// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// slotPoll is how often an owner that waits for a share looks again.
const slotPoll = 250 * time.Millisecond

// takeSlot takes need, the share of the sandbox in need.Dir, among the
// sandboxes that run at once on host, within the limits that limits
// returns. It reads them at each look, so that a change applies to a wait
// that runs, and fails once need alone is over one. While need does not
// fit, it waits in turn with the other owners of the host, and calls wait
// once, with why. While its turn is first, it asks idle sandboxes to stop,
// the one that a step used the longest ago first, until the shares of
// those that agreed make room for need.
func takeSlot(ctx context.Context, host string, need storage.Share, limits func() (storage.Limits, error), wait func(text string)) (_ *storage.Held, err error) {
	var turn storage.Turn
	defer func() {
		// Joined only on failure, so that a cancel alone stays ctx.Err().
		if failed := turn.Release(); failed != nil {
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
		slot, look, err := storage.TryTakeSlot(host, need, lim, &turn)
		switch {
		case err != nil:
			return nil, fmt.Errorf("take a share among the sandboxes that run on this host: %w", err)
		case slot != nil:
			return slot, nil
		}
		if wait != nil {
			wait(look.WaitText(need, lim))
			wait = nil
		}
		if look.Ahead == 0 {
			stopIdlest(look.Running, need, lim, stopping)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(slotPoll):
		}
	}
}

// stopIdlest asks the sandboxes of running to stop, the one that a step
// used the longest ago first, until need fits within lim beside the shares
// of those that do not stop. stopping holds those that agreed before, and
// gets those that agree now. A sandbox in use refuses.
func stopIdlest(running []storage.Share, need storage.Share, lim storage.Limits, stopping map[string]bool) {
	for dir := range stopping {
		if !slices.ContainsFunc(running, func(s storage.Share) bool { return s.Dir == dir }) {
			delete(stopping, dir)
		}
	}
	stays := slices.DeleteFunc(slices.Clone(running), func(s storage.Share) bool { return stopping[s.Dir] })
	used := map[string]time.Time{}
	for _, s := range stays {
		used[s.Dir] = storage.Box{Dir: s.Dir}.LastUse()
	}
	idlest := slices.SortedFunc(slices.Values(stays), func(a, b storage.Share) int {
		return cmp.Or(used[a.Dir].Compare(used[b.Dir]), strings.Compare(a.Dir, b.Dir))
	})
	for _, s := range idlest {
		if lim.Fits(stays, need) {
			return
		}
		if evict(s.Dir) == nil {
			stopping[s.Dir] = true
			stays = slices.DeleteFunc(stays, func(o storage.Share) bool { return o.Dir == s.Dir })
		}
	}
}

// evict asks the owner of the sandbox in dir to stop it and end, for a
// step of another sandbox that needs its share, and returns nil once the
// owner agreed, or ended as it held no sandbox. The owner refuses while the
// sandbox is in use. evict gives up after ownerwire.RequestTimeout, and the
// owner then stops nothing.
func evict(dir string) error {
	conn, err := storage.Box{Dir: dir}.Dial()
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(ownerwire.RequestTimeout)); err != nil {
		return err
	}
	if err := ownerwire.WriteFrame(conn, ownerwire.Request{Stop: &ownerwire.StopRequest{}}); err != nil {
		return err
	}
	var rep ownerwire.Reply
	if err := ownerwire.ReadFrame(conn, &rep); err != nil {
		return err
	}
	switch {
	case rep.Stopping, rep.Stopped != nil && rep.Stopped.Missing:
		return nil
	case rep.Stopped != nil:
		return fmt.Errorf("the sandbox is in use: %s", rep.Stopped.InUse)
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
func (o *owner) placed(want storage.Settings) bool {
	need := storage.Share{Dir: o.cfg.Dir, CPUs: want.CPUs, Memory: want.Memory}
	if o.slot != nil && o.slot.Share == need {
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
				_ = slot.Release()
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
func (o *owner) slotTaken(slot *storage.Held, err error) {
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
	if err := o.slot.Release(); err != nil {
		o.log.Printf("give back the share of the sandbox among those that run: %v", err)
	}
	o.slot = nil
}
