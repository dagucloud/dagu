// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package skill

import "golang.org/x/sys/unix"

func exchangeSkillDirs(a, b string) error {
	return unix.RenamexNp(a, b, unix.RENAME_SWAP)
}
