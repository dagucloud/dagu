// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package output

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestEnableVT(t *testing.T) {
	const handle windows.Handle = 42
	const mode = windows.ENABLE_PROCESSED_OUTPUT | windows.ENABLE_WRAP_AT_EOL_OUTPUT
	const enabled = mode | windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING

	for _, tc := range []struct {
		name string
		mode uint32
		err  error
		want bool
	}{
		{"already enabled", enabled, nil, true},
		{"enable", mode, nil, true},
		{"unsupported", mode, windows.ERROR_INVALID_PARAMETER, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			got := enableVT(handle, tc.mode, func(h windows.Handle, m uint32) error {
				called = true
				if h != handle || m != enabled {
					t.Fatalf("SetConsoleMode(%d, %#x), want (%d, %#x)", h, m, handle, enabled)
				}
				return tc.err
			})
			if got != tc.want || called != (tc.mode != enabled) {
				t.Errorf("enableVT = %t, SetConsoleMode called = %t", got, called)
			}
		})
	}
}
