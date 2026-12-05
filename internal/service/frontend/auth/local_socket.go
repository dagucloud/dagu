// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"net"
	"net/http"

	"github.com/dagucloud/dagu/v2/internal/auth"
)

// SocketUser returns the user that a request on the local socket without a
// credential acts as. It fails when no user can act for the request, such as
// when the bound user is gone or disabled.
type SocketUser func(ctx context.Context) (*auth.User, error)

// FromLocalSocket reports whether r came on the local socket of the server
// (Spec 110).
func FromLocalSocket(r *http.Request) bool {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	return ok && addr.Network() == "unix"
}

// ActsAsSocketUser reports whether r acts as the user that socketUser gives:
// it came on the local socket and carries no credential, neither an
// Authorization header nor the token query parameter, even an empty one. A
// nil socketUser binds no request.
func ActsAsSocketUser(r *http.Request, socketUser SocketUser) bool {
	return socketUser != nil && FromLocalSocket(r) &&
		len(r.Header.Values("Authorization")) == 0 && !r.URL.Query().Has("token")
}
