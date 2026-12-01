// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package fileutil

func isWindowsTransientError(error) bool {
	return false
}

func isWindowsAccessDeniedError(error) bool {
	return false
}

func clearReadOnlyAttribute(string) bool {
	return false
}
