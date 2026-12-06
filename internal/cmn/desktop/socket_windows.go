// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"context"
	"net"
)

// socketPathLimit is the size of the path in a Unix socket address.
const socketPathLimit = 108

// privateSocket returns l: the socket takes the protected access list of the
// runtime folder, which lets only the user create or connect to it.
func privateSocket(_ context.Context, l net.Listener, _ string) (net.Listener, error) {
	return l, nil
}

// checkServerAccount accepts the server of every connection: the protected
// access list of the runtime folder lets only the user create the socket.
func checkServerAccount(net.Conn, string) error {
	return nil
}
