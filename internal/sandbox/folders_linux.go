// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import "golang.org/x/sys/unix"

const (
	// dirFlags opens a folder only to walk below it, which needs no right
	// to read it.
	dirFlags = unix.O_PATH
	// shareFlags opens a file or a folder for a bind mount.
	shareFlags = unix.O_PATH
)

func devOf(st *unix.Stat_t) uint64 { return st.Dev }
