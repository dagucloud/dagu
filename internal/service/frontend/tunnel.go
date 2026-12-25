// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
	"github.com/dagucloud/dagu/v2/internal/tunnel"
)

// forwardingHeaders, and any header that starts with forwardingPrefix, pass
// on what a proxy knows of the client of a request. Keys are in canonical
// form.
var forwardingHeaders = []string{"Forwarded", "X-Real-Ip", "True-Client-Ip"}

const forwardingPrefix = "X-Forwarded-"

// tunnelEndpoint is what the server uses of its tunnel.
type tunnelEndpoint interface {
	// PublicURL returns the URL of the tunnel while it is connected, or "".
	PublicURL() string
	// Listener returns the listener of the requests that come through the
	// tunnel while it is connected, or nil.
	Listener() net.Listener
}

// startTunnel serves routes, every route of the server, to the requests that
// come through the tunnel, when it is connected. They skip the localhost
// OAuth callbacks, since a request through the tunnel never reaches the
// server at localhost. The context of each request carries the address of
// its client that the tunnel tells, by which the IP allowlist, the proxy
// sign-in, the limit on failed sign-ins, the terminal and the pages know a
// request of the tunnel.
func (srv *Server) startTunnel(ctx context.Context, routes http.Handler) {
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
		Handler:           asTunnelClient(routes),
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

// asTunnelClient makes each request through the tunnel come from its client.
// Its peer becomes the address that the tunnel tells, so that what reads the
// peer, such as the access and audit logs, names the client rather than a
// relay of Funnel; the peer stays as it is when the tunnel cannot tell the
// address. It also loses every forwarding header: nothing stands in front of
// the tunnel, so such a header is only the client's claim.
func asTunnelClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(r.Context()) // a shallow copy
		r.Header = r.Header.Clone()
		for key := range r.Header {
			if strings.HasPrefix(key, forwardingPrefix) || slices.Contains(forwardingHeaders, key) {
				delete(r.Header, key)
			}
		}
		if client, _ := auth.TunnelClient(r.Context()); client.IsValid() {
			r.RemoteAddr = client.String()
		}
		next.ServeHTTP(w, r)
	})
}
