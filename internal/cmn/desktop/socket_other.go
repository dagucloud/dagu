// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows && !linux && !darwin

package desktop

import "errors"

// socketPathLimit is the size of the path in a Unix socket address.
const socketPathLimit = 104

// socketPeerUID fails on an OS whose peer credentials Dagu does not read, so
// the socket accepts no connection there.
func socketPeerUID(int) (int, error) {
	return 0, errors.ErrUnsupported
}
