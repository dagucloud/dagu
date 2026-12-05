// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import "golang.org/x/sys/unix"

// socketPathLimit is the size of the path in a Unix socket address.
const socketPathLimit = 108

// socketPeerUID returns the effective user ID of the peer of the socket fd.
func socketPeerUID(fd int) (int, error) {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, err
	}
	return int(cred.Uid), nil
}
