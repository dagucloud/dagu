// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !darwin && !linux && !(windows && (amd64 || arm64))

package desktop

// OpenElements fails: elements are read through Accessibility on macOS,
// UI Automation on 64-bit Windows, and AT-SPI on Linux.
func OpenElements() (Elements, error) {
	return nil, ErrElementsUnsupported
}
