// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

func renameNoReplace(source, target string) error {
	return installFileNoReplace(source, target)
}
