// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package chrometest

// profileHolders reports nothing: profile removal has not failed on Unix.
func profileHolders(string) string {
	return ""
}
