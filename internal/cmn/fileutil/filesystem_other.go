// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin && !windows

package fileutil

// onNetworkFileSystem reports every file system as local on the systems
// whose way to tell is not known here.
func onNetworkFileSystem(string) (bool, error) {
	return false, nil
}
