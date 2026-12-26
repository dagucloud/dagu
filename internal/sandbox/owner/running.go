// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// lastUses returns when a step last used each sandbox of boxes.
func lastUses(boxes []storage.Box) map[storage.Box]time.Time {
	used := make(map[storage.Box]time.Time, len(boxes))
	for _, box := range boxes {
		used[box] = box.LastUse()
	}
	return used
}

// stopIdlest asks the sandboxes of used to stop, the one used the longest
// ago first, until one agrees, and returns it, or a zero Box.
func stopIdlest(used map[storage.Box]time.Time) storage.Box {
	boxes := slices.SortedFunc(maps.Keys(used), func(a, b storage.Box) int { return used[a].Compare(used[b]) })
	for _, box := range boxes {
		if evict(box) == nil {
			return box
		}
	}
	return storage.Box{}
}

// evict asks the owner of the sandbox in box to stop it and end, for a
// step of another sandbox that needs its place, and returns nil once the
// owner agreed, or ended as it held no sandbox. The owner refuses while the
// sandbox is in use. evict gives up after ownerwire.RequestTimeout, and
// the owner then stops nothing.
func evict(box storage.Box) error {
	conn, err := box.Dial()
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

// placed reports whether the sandbox runs, or holds a place to start. If
// not, the owner waits for a place, and slotTaken follows.
func (o *owner) placed() bool {
	if o.running() || o.slot != nil {
		return true
	}
	if o.taking == nil {
		ctx, cancel := context.WithCancel(context.Background())
		o.taking = cancel
		host := storage.Host{Dir: o.cfg.Host}
		limit := func() int { return int(o.maxRunning.Load()) }
		stop := func(running []storage.Box) storage.Box { return stopIdlest(lastUses(running)) }
		go func() {
			slot, err := host.TakePlace(ctx, o.box, limit, func(limit int) {
				o.do(func() { o.waitSlot(limit) })
			}, stop)
			if !o.do(func() { o.slotTaken(slot, err) }) && slot != nil {
				_ = slot.Release()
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
func (o *owner) slotTaken(slot *storage.Place, err error) {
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
	if err := o.slot.Release(); err != nil {
		o.log.Printf("free the place of the sandbox among those that run: %v", err)
	}
	o.slot = nil
}
