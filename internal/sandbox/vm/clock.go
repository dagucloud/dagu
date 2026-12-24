// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"io"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

const (
	// clockCheck is how often the owner compares the clock of the Mac with
	// the time that has passed for it.
	clockCheck = time.Second
	// clockJump is how far the clock of the Mac may move apart from that
	// time before the VM gets the time again.
	clockJump = 100 * time.Millisecond
	// clockPeriod is how often the VM gets the time otherwise, against the
	// drift of its clock.
	clockPeriod = time.Minute
)

// keepClock writes the time to the console of init now, whenever the clock
// of the Mac jumped, and every clockPeriod, until done closes. The clock of
// the VM stands still while the Mac sleeps, as does the monotonic clock of
// this process, while the clock of the Mac goes on: after a sleep, they are
// apart by its length.
func keepClock(console io.Writer, done <-chan struct{}) {
	last := time.Now()
	sent := last
	_ = wire.WriteClock(console, last)
	ticker := time.NewTicker(clockCheck)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
		}
		now := time.Now()
		// Sub of two times with monotonic readings uses those; Round(0)
		// strips them, and Sub then uses the clock.
		jumped := (now.Round(0).Sub(last.Round(0)) - now.Sub(last)).Abs() > clockJump
		if jumped || now.Sub(sent) >= clockPeriod {
			_ = wire.WriteClock(console, now)
			sent = now
		}
		last = now
	}
}
