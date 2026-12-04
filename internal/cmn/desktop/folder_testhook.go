// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build dagu_desktop_test

package desktop

import "os"

// A binary built with the dagu_desktop_test tag, as the conformance suite
// builds it, takes its Desktop folder from DAGU_TEST_DESKTOP_FOLDER, so tests
// never touch the Desktop folder of the user who runs them. Release builds
// leave this file out.
func init() {
	folderOverride = os.Getenv("DAGU_TEST_DESKTOP_FOLDER")
}
