// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import "slices"

// OpenViewer opens the desktop of the current session for watching, which
// needs no Accessibility permission.
func OpenViewer() (Viewer, error) {
	diag := Check()
	diag.Problems = slices.DeleteFunc(diag.Problems, func(p Problem) bool { return p.Code == problemAccessibility })
	if err := diag.Err(); err != nil {
		return nil, err
	}
	return newDarwinBackend()
}
