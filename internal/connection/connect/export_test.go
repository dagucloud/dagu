// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect

import (
	"context"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// SetClock makes an engine built from cfg read the time from now.
func SetClock(cfg *Config, now func() time.Time) {
	cfg.now = now
}

// SetCallContext makes an engine built from cfg run the provider calls of
// a callback on the context that fn derives.
func SetCallContext(cfg *Config, fn func(context.Context) (context.Context, context.CancelFunc)) {
	cfg.callContext = fn
}

// SameClient reports whether apps a and b hold one client, as the
// duplicates check and Remove compare them.
func SameClient(a, b *connection.App) bool {
	return sameClient(a, b)
}

// SetPollWait makes an engine built from cfg wait between the polls of a
// device code session on the channel that fn returns for each interval.
func SetPollWait(cfg *Config, fn func(time.Duration) <-chan time.Time) {
	cfg.after = fn
}

// AwaitPolls waits until no device code poll of e runs.
func AwaitPolls(e *Engine) {
	for range cap(e.devicePolls) {
		e.devicePolls <- struct{}{}
	}
	for range cap(e.devicePolls) {
		<-e.devicePolls
	}
}
