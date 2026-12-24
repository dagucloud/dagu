// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !darwin

package sandbox

// unlockAll does nothing: only a sandbox VM on a Mac keeps folders from
// changes.
func unlockAll(string) error { return nil }
