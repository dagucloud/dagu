// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"net/netip"
)

// tunnelClientKey is the context key of the client of a request that came
// through the tunnel of the server.
type tunnelClientKey struct{}

// WithTunnelClient returns ctx for a connection that came through the tunnel
// of the server from client, the zero AddrPort when the tunnel cannot tell
// its address.
func WithTunnelClient(ctx context.Context, client netip.AddrPort) context.Context {
	return context.WithValue(ctx, tunnelClientKey{}, client)
}

// TunnelClient returns the address of the client of a request that came
// through the tunnel of the server, and whether it did. The address is the
// one that the tunnel tells, never one from a header of the request, and is
// invalid when the tunnel cannot tell it.
func TunnelClient(ctx context.Context) (netip.AddrPort, bool) {
	client, ok := ctx.Value(tunnelClientKey{}).(netip.AddrPort)
	return client, ok
}
