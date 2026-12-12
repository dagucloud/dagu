// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
)

const (
	// generationHeader carries the generation of the socket user, in each
	// answer to a request that acts as it and in a request that pins one.
	generationHeader = "Dagu-Desktop-Generation"
	// sessionChangedCode and sessionChangedMessage answer a request pinned
	// to a generation other than the current one.
	sessionChangedCode    = "auth.desktop_session_changed"
	sessionChangedMessage = "Dagu restarted. Reload to continue."
)

// recheckInterval is how often a request that acts as the socket user
// checks the user again while it stays open. Tests shorten it.
var recheckInterval = 30 * time.Second

// SocketUser returns the user that a request on the local socket without a
// credential acts as, with the generation of its binding. pinned is the
// generation that the request carries, or empty. It fails with
// authservice.ErrGenerationChanged when pinned is another generation, and
// otherwise when no user can act for the request, such as when the bound
// user is gone or disabled.
type SocketUser func(ctx context.Context, pinned string) (*auth.User, string, error)

// FromLocalSocket reports whether r came on the local socket of the server
// (Spec 110).
func FromLocalSocket(r *http.Request) bool {
	return OnLocalSocket(r.Context())
}

// OnLocalSocket reports whether ctx is the context of a request that came on
// the local socket of the server (Spec 110).
func OnLocalSocket(ctx context.Context) bool {
	addr, ok := ctx.Value(http.LocalAddrContextKey).(net.Addr)
	return ok && addr.Network() == "unix"
}

// ActsAsSocketUser reports whether r acts as the user that socketUser gives:
// it came on the local socket and carries no credential, neither an
// Authorization header nor the token query parameter, even an empty one. A
// nil socketUser binds no request.
func ActsAsSocketUser(r *http.Request, socketUser SocketUser) bool {
	return socketUser != nil && FromLocalSocket(r) && !carriesCredential(r)
}

// SocketUserMiddleware serves a request that acts as the user that
// socketUser gives as that user, and answers 401 when no user can act for
// it. Other requests pass as they came.
func SocketUserMiddleware(socketUser SocketUser) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !ActsAsSocketUser(r, socketUser) {
				next.ServeHTTP(w, r)
				return
			}
			serveSocketUser(w, r, socketUser, next, func() {
				writeAuthError(w, http.StatusUnauthorized, "auth.unauthorized", "Authentication required")
			})
		})
	}
}

// carriesCredential reports whether r has an Authorization header or the
// token query parameter. A query that does not parse may hide the parameter,
// so it counts as one.
func carriesCredential(r *http.Request) bool {
	if len(r.Header.Values("Authorization")) > 0 {
		return true
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	return err != nil || query.Has("token")
}

// serveSocketUser serves r, which acts as the socket user, with next as the
// user that socketUser gives, with its generation in the answer. A request
// pinned to another generation gets 401 auth.desktop_session_changed, and
// deny answers one for which no user can act. While r stays open, its
// context ends once the user is gone or disabled, its access changes, or
// the generation changes.
func serveSocketUser(w http.ResponseWriter, r *http.Request, socketUser SocketUser, next http.Handler, deny func()) {
	user, generation, err := socketUser(r.Context(), r.Header.Get(generationHeader))
	switch {
	case errors.Is(err, authservice.ErrGenerationChanged):
		writeAuthError(w, http.StatusUnauthorized, sessionChangedCode, sessionChangedMessage)
		return
	case err != nil:
		deny()
		return
	}
	w.Header().Set(generationHeader, generation)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	interval := recheckInterval
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				current, _, err := socketUser(ctx, generation)
				if err != nil || !sameAccess(current, user) {
					cancel()
					return
				}
			}
		}
	}()
	next.ServeHTTP(w, r.WithContext(auth.WithUser(ctx, user)))
}

// sameAccess reports whether a and b are one user with the same role and
// grants.
func sameAccess(a, b *auth.User) bool {
	return a.ID == b.ID && a.Role == b.Role &&
		auth.WorkspaceAccessEqual(a.WorkspaceAccess, b.WorkspaceAccess) &&
		slices.Equal(a.ProjectGrants, b.ProjectGrants)
}
