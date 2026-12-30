// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin

package desktop

// OpenViewer opens the desktop of the current session for watching.
func OpenViewer() (Viewer, error) {
	d, err := Open()
	if err != nil {
		return nil, err
	}
	return d.backend, nil
}
