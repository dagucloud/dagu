// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

// localSocketPeer is the peer address of a request on the local socket,
// which only processes of this host can reach.
const localSocketPeer = "127.0.0.1:0"

// WithLocalSocket makes the server also serve every route on the local
// socket that listen opens. The IP allowlist, host-name, CORS, and
// trusted-proxy checks do not apply there; a request on it comes from this
// host at the localhost origin of the server's TCP port.
func WithLocalSocket(listen func(context.Context) (net.Listener, error)) ServerOption {
	return func(s *Server) {
		s.listenLocalSocket = listen
	}
}

// fromLocalSocket reports whether r came on the local socket.
func fromLocalSocket(r *http.Request) bool {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	return ok && addr.Network() == "unix"
}

// tcpOnly applies mw to requests that did not come on the local socket.
func tcpOnly(mw func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		checked := mw(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if fromLocalSocket(r) {
				next.ServeHTTP(w, r)
				return
			}
			checked.ServeHTTP(w, r)
		})
	}
}

// asFromThisHost gives a request on the local socket the host
// localhost:<port> and a loopback peer, so that it reaches the server at
// http://localhost:<port> from this host, as a browser on this host does.
// The localhost OAuth callbacks and same-origin rules then treat it so.
func asFromThisHost(next http.Handler, port int) http.Handler {
	host := net.JoinHostPort("localhost", strconv.Itoa(port))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fromLocalSocket(r) {
			r = r.WithContext(r.Context())
			r.Host = host
			r.RemoteAddr = localSocketPeer
		}
		next.ServeHTTP(w, r)
	})
}

// startLocalSocket opens the local socket and serves it, when the server has
// one. When the socket cannot listen, or stops, the server goes on serving
// TCP.
func (srv *Server) startLocalSocket(ctx context.Context) {
	if srv.listenLocalSocket == nil {
		return
	}
	listener, err := srv.listenLocalSocket(ctx)
	if err != nil {
		logger.Warn(ctx, "Local socket unavailable: "+err.Error())
		return
	}
	port := srv.config.Server.Port
	if addr, ok := srv.listener.Addr().(*net.TCPAddr); ok {
		port = addr.Port
	}
	srv.httpServer.Handler = asFromThisHost(srv.httpServer.Handler, port)
	logger.Info(ctx, "Serving the local socket", tag.Path(listener.Addr().String()))
	go func() {
		if err := srv.httpServer.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			logger.Warn(ctx, "Local socket unavailable: "+err.Error())
		}
	}()
}
