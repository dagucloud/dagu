// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

func renameDirNoReplace(source, target string) error {
	return installFileNoReplace(source, target)
}
