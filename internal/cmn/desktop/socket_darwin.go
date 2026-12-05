// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import "golang.org/x/sys/unix"

// socketPathLimit is the size of the path in a Unix socket address.
const socketPathLimit = 104

// socketPeerUID returns the effective user ID of the peer of the socket fd.
func socketPeerUID(fd int) (int, error) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, err
	}
	return int(cred.Uid), nil
}
