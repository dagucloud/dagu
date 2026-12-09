// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package browserhost

import (
	"testing"
	"time"
)

// The fake browsers of these tests stop answering as soon as they are asked
// to close, so a hung one is given up on sooner than a real browser, which
// can take seconds to write its profile.
func init() {
	exitTimeout = 2 * time.Second
}

// SetConnIdleTimeout sets how long a browser-level DevTools connection stays
// open after its last call, until t ends. Every call shares the setting, so
// a test that changes it must not run in parallel.
func SetConnIdleTimeout(t testing.TB, d time.Duration) {
	browserCallConns.mu.Lock()
	previous := browserConnIdleTimeout
	browserConnIdleTimeout = d
	browserCallConns.mu.Unlock()
	t.Cleanup(func() {
		browserCallConns.mu.Lock()
		browserConnIdleTimeout = previous
		browserCallConns.mu.Unlock()
	})
}
