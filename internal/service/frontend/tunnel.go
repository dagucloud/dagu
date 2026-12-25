// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"net"
	"net/http"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
	"github.com/dagucloud/dagu/v2/internal/tunnel"
)

// tunnelEndpoint is what the server uses of its tunnel.
type tunnelEndpoint interface {
	// PublicURL returns the URL of the tunnel while it is connected, or "".
	PublicURL() string
	// Listener returns the listener of the requests that come through the
	// tunnel while it is connected, or nil.
	Listener() net.Listener
}

// startTunnel serves every route to the requests that come through the
// tunnel, when it is connected. The context of each request carries the
// address of its client that the tunnel tells, by which the IP allowlist,
// the limit on failed sign-ins, the terminal and the pages know a request
// of the tunnel.
func (srv *Server) startTunnel(ctx context.Context) {
	if srv.tunnel == nil {
		return
	}
	listener := srv.tunnel.Listener()
	if listener == nil {
		return
	}
	// A server of its own, as for the local socket, so that each
	// connection carries the address of its client.
	server := &http.Server{
		BaseContext: srv.httpServer.BaseContext,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return auth.WithTunnelClient(ctx, tunnel.ClientAddr(c))
		},
		Handler:           fromTunnelClient(srv.httpServer.Handler),
		ReadHeaderTimeout: srv.httpServer.ReadHeaderTimeout,
		IdleTimeout:       srv.httpServer.IdleTimeout,
		WriteTimeout:      srv.httpServer.WriteTimeout,
	}
	srv.tunnelServer = server
	logger.Info(ctx, "Serving the tunnel", tag.Addr(listener.Addr().String()))
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			logger.Warn(ctx, "Tunnel unavailable", tag.Error(err))
		}
	}()
}

// fromTunnelClient gives each request through the tunnel the address of its
// client as its peer, so that what reads the peer, such as the access log,
// names the client rather than a relay of Funnel. It leaves the peer as it
// is when the tunnel cannot tell the address.
func fromTunnelClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if client, _ := auth.TunnelClient(r.Context()); client.IsValid() {
			r = r.WithContext(r.Context()) // a shallow copy
			r.RemoteAddr = client.String()
		}
		next.ServeHTTP(w, r)
	})
}
