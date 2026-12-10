// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package desktop

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An Accessibility window is told from its application's others by its
// window server number where the system gives one, so two documents with
// one frame and one title are not taken for each other; without numbers it
// is told by frame and title as before.
func TestSameWindow(t *testing.T) {
	t.Parallel()

	w := WindowID{Handle: 42, Title: "Invoice"}
	for _, tc := range []struct {
		name       string
		candidates []axCandidate
		window     WindowID
		want       int
	}{
		{"its number among twins", []axCandidate{{number: 41, framed: true, titled: true}, {number: 42, framed: true, titled: true}}, w, 1},
		{"its number though it moved and was renamed", []axCandidate{{number: 41, framed: true, titled: true}, {number: 42}}, w, 1},
		{"another number is never it", []axCandidate{{number: 41, framed: true, titled: true}}, w, -1},
		{"no numbers: frame and title", []axCandidate{{framed: true}, {framed: true, titled: true}}, w, 1},
		{"no numbers: frame alone", []axCandidate{{titled: true}, {framed: true}}, w, 1},
		{"no numbers: title alone", []axCandidate{{}, {titled: true}}, w, 1},
		{"no numbers: an untitled window by its frame", []axCandidate{{}, {framed: true}}, WindowID{Handle: 42}, 1},
		{"one without a number beside another's number", []axCandidate{{number: 41, framed: true, titled: true}, {framed: true, titled: true}}, w, 1},
		{"nothing alike", []axCandidate{{}, {number: 7}}, w, -1},
		{"no windows", nil, w, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, sameWindow(tc.candidates, tc.window))
		})
	}
}

// On a real desktop, every window on the screen whose application lists an
// Accessibility window with its number is found, and by that number. The
// test only reads: it moves no window and sends no input.
func TestAXWindowIsFoundByItsNumber(t *testing.T) {
	if os.Getenv("DAGU_DESKTOP_E2E") != "1" {
		t.Skip("set DAGU_DESKTOP_E2E=1 to run on an interactive desktop")
	}
	require.NoError(t, Check().Err())
	backend, err := newDarwinBackend()
	require.NoError(t, err)
	t.Cleanup(func() { _ = backend.Close() })
	require.NotNil(t, axUIElementGetWindow, "this macOS gives no window numbers")

	// numbered lists the numbers an application's Accessibility windows
	// give, read apart from the lookup under test.
	numbered := func(app uintptr) map[uint64]bool {
		windows := axCopy(app, "AXWindows")
		if windows == 0 {
			return nil
		}
		defer cfRelease(windows)
		numbers := map[uint64]bool{}
		for _, window := range cfArray(windows) {
			if number := axWindowNumber(window); number != 0 {
				numbers[uint64(number)] = true
			}
		}
		return numbers
	}
	checked := 0
	for _, info := range backend.listWindows() {
		if info.layer != 0 {
			continue
		}
		app := axUIElementCreateApplication(int32(info.id.PID)) //nolint:gosec // process ids fit 32 bits
		if app == 0 {
			continue
		}
		if numbered(app)[info.id.Handle] {
			window := backend.axWindow(app, info.id)
			if assert.NotZero(t, window, "window %q of %s is not found", info.id.Title, info.id.App) {
				assert.Equal(t, info.id.Handle, uint64(axWindowNumber(window)), "window %q of %s", info.id.Title, info.id.App)
				cfRelease(window)
			}
			checked++
		}
		cfRelease(app)
	}
	assert.Positive(t, checked, "no window on the screen gave its number")
}
