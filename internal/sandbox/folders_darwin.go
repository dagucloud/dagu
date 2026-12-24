// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import "golang.org/x/sys/unix"

const (
	// dirFlags opens a folder only to walk below it, which needs no right
	// to read it.
	dirFlags = unix.O_SEARCH
	// shareFlags opens a file or a folder to share it; a named pipe does
	// not block the open.
	shareFlags = unix.O_RDONLY | unix.O_NONBLOCK
)

func devOf(st *unix.Stat_t) uint64 { return uint64(uint32(st.Dev)) }
