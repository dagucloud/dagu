// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
)

const (
	// localSocketPeer is the peer address of a request on the local socket,
	// which only processes of this host can reach.
	localSocketPeer = "127.0.0.1:0"
	// localSocketHost is the host of a request on the local socket when no
	// browser on this host reaches the server at a localhost origin. No name
	// under .invalid resolves.
	localSocketHost = "local-socket.invalid"
)

// WithLocalSocket makes the server also serve every route on the local
// socket that listen opens. The IP allowlist, host-name, CORS, and
// trusted-proxy checks do not apply there. A request on the socket comes from
// this host, at the localhost origin of the server's TCP port when a browser
// on this host reaches the server there.
func WithLocalSocket(listen func(context.Context) (net.Listener, error)) ServerOption {
	return func(s *Server) {
		s.listenLocalSocket = listen
	}
}

// tcpOnly applies mw to requests that did not come on the local socket.
func tcpOnly(mw func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		checked := mw(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if auth.FromLocalSocket(r) {
				next.ServeHTTP(w, r)
				return
			}
			checked.ServeHTTP(w, r)
		})
	}
}

// asFromThisHost gives each request host and a loopback peer, so that a
// request on the local socket comes from this host. The localhost OAuth
// callbacks and same-origin rules then treat it as a browser on this host
// at that host.
func asFromThisHost(next http.Handler, host string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(r.Context())
		r.Host = host
		r.RemoteAddr = localSocketPeer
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
		srv.socketErr = err
		logger.Warn(ctx, "Local socket unavailable: "+err.Error())
		return
	}
	handler := asFromThisHost(srv.httpServer.Handler, srv.localSocketHost())
	// A server of its own: a Serve on another listener before ServeTLS
	// would leave HTTP/2 unset for TLS.
	socket := &http.Server{
		BaseContext:       srv.httpServer.BaseContext,
		Handler:           handler,
		ReadHeaderTimeout: srv.httpServer.ReadHeaderTimeout,
		IdleTimeout:       srv.httpServer.IdleTimeout,
		WriteTimeout:      srv.httpServer.WriteTimeout,
	}
	served := make(chan struct{})
	srv.socketServer, srv.socketServed = socket, served
	logger.Info(ctx, "Serving the local socket", tag.Path(listener.Addr().String()))
	go func() {
		defer close(served)
		if err := socket.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			logger.Warn(ctx, "Local socket unavailable: "+err.Error())
		}
	}()
}

// ServesLocalSocket reports whether the server serves the local socket: it
// opened the socket when it began to listen. It is valid from the call of
// the function that WithOnReady sets.
func (srv *Server) ServesLocalSocket() bool {
	return srv.socketServer != nil
}

// ListenErrors returns why the TCP listener and the local socket do not
// listen, each nil when it listens or is not served. They are valid from the
// call of the function that WithOnReady sets.
func (srv *Server) ListenErrors() (tcp, socket error) {
	return srv.tcpErr, srv.socketErr
}

// localSocketHost returns the host of the requests on the local socket:
// localhost at the TCP port when a browser on this host reaches the server
// there over plain HTTP, that is when TCP listens on an address localhost
// names or on every address, so that localhost OAuth callbacks work for
// socket clients; otherwise a host that gives them no localhost origin.
func (srv *Server) localSocketHost() string {
	var addr *net.TCPAddr
	ok := false
	if srv.listener != nil {
		addr, ok = srv.listener.Addr().(*net.TCPAddr)
	}
	reachable := ok && srv.config.Server.TLS == nil &&
		(addr.IP.Equal(net.IPv4(127, 0, 0, 1)) || addr.IP.Equal(net.IPv6loopback) || addr.IP.IsUnspecified())
	if !reachable {
		return localSocketHost
	}
	return net.JoinHostPort("localhost", strconv.Itoa(addr.Port))
}

// httpServers returns the server of the TCP listener and, while they serve,
// the servers of the local socket and of the tunnel.
func (srv *Server) httpServers() []*http.Server {
	servers := []*http.Server{srv.httpServer}
	if srv.socketServer != nil {
		servers = append(servers, srv.socketServer)
	}
	if srv.tunnelServer != nil {
		servers = append(servers, srv.tunnelServer)
	}
	return servers
}

// awaitLocalSocket waits until the local socket no longer serves, and so has
// closed its listener and removed the socket, or until ctx ends. A Serve
// that starts after the shutdown closes the listener itself.
func (srv *Server) awaitLocalSocket(ctx context.Context) {
	if srv.socketServed == nil {
		return
	}
	select {
	case <-srv.socketServed:
	case <-ctx.Done():
	}
}

// shutdownHTTPServers shuts servers down together, so that each stops
// taking requests at once, and returns their errors.
func shutdownHTTPServers(ctx context.Context, servers []*http.Server) error {
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, server := range servers {
		wg.Go(func() { errs[i] = server.Shutdown(ctx) })
	}
	wg.Wait()
	return errors.Join(errs...)
}
