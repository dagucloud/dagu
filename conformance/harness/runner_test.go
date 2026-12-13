// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import "testing"

// A port from FreePort stays out of reach of every other FreePort call
// until its test ends, so tests that run side by side never share a
// service port. Without that, random picks from the port range repeat at
// this count all but surely.
func TestFreePortHeldUntilTestEnds(t *testing.T) {
	const calls = 500
	seen := make(map[int]bool, calls)
	for range calls {
		port := FreePort(t)
		if seen[port] {
			t.Fatalf("FreePort returned port %d again while the test held it", port)
		}
		seen[port] = true
	}
}
