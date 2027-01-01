// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package output

import (
	"testing"

	"golang.org/x/sys/windows"
)

// StubConsoleForTest simulates a console on one output handle.
func StubConsoleForTest(t *testing.T, handle windows.Handle, mode uint32, setErr error) {
	t.Helper()
	get, set := getConsoleMode, setConsoleMode
	called := false
	t.Cleanup(func() {
		getConsoleMode, setConsoleMode = get, set
		if called != (mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING == 0) {
			t.Errorf("unexpected SetConsoleMode call status: %t", called)
		}
	})
	getConsoleMode = func(h windows.Handle, m *uint32) error {
		if h != handle {
			t.Fatalf("GetConsoleMode on %d, want %d", h, handle)
		}
		*m = mode
		return nil
	}
	setConsoleMode = func(h windows.Handle, m uint32) error {
		called = true
		want := mode | windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING
		if h != handle || m != want {
			t.Fatalf("SetConsoleMode(%d, %#x), want (%d, %#x)", h, m, handle, want)
		}
		return setErr
	}
}
