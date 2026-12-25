// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import "image"

// Viewer reads the primary display for someone to watch. It sends no input,
// and works beside a Driver of the same display.
type Viewer interface {
	// Capture returns the primary display in physical pixels.
	Capture() (*image.RGBA, error)
	// Position reports the pointer's physical pixel position.
	Position() (x, y int, err error)
	// Close releases the viewer.
	Close() error
}
