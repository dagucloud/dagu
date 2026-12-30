// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package desktop

// OpenViewer opens the X display the DISPLAY variable names for watching.
func OpenViewer() (Viewer, error) {
	d, err := openDisplay()
	if err != nil {
		return nil, err
	}
	// The computer step that is watched has its windows drawn to buffers.
	d.useComposite()
	return &x11Backend{x11Display: d}, nil
}
