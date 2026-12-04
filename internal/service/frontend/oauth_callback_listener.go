// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// callbackReadHeaderTimeout matches the main listener's.
	callbackReadHeaderTimeout = 10 * time.Second
	// callbackShutdownTimeout bounds how long a closing callback listener
	// waits for the page it is sending.
	callbackShutdownTimeout = 5 * time.Second
	defaultHTTPPort         = 80
)

// errCallbacksClosed refuses a callback listener once the server stops.
var errCallbacksClosed = errors.New("the server is shutting down")

// callbackListeners receives the redirects to OAuth apps' recorded
// localhost callbacks that the main listener does not take, by listening
// at the callback's loopback address while a session waits there:
//
//	Serve(uri, session) -- main listener serves plain HTTP at uri's
//	       |               address and path --> nothing to open
//	       v
//	listener at uri's loopback address, shared by the sessions that wait
//	there, serving only GET of their hosts and paths
//	       |
//	       v
//	closed when the last of them is released or expires
type callbackListeners struct {
	handler http.Handler
	// path is the main listener's callback path.
	path string

	mu sync.Mutex
	// main is the main listener's address while it serves plain HTTP.
	main     *net.TCPAddr
	open     map[string]*callbackListener // by listen address
	sessions map[string]*callbackSession  // by session ID
	closed   bool
}

// callbackListener is one callback-only listener and the number of
// sessions that wait at each of its routes.
type callbackListener struct {
	listener net.Listener
	server   *http.Server
	routes   map[string]int
}

// callbackSession is a session that waits at a callback listener.
type callbackSession struct {
	addr   string
	route  string
	expiry *time.Timer
}

// newCallbackListeners returns listeners that serve handler, the callback
// route that the main listener serves at path.
func newCallbackListeners(handler http.Handler, path string) *callbackListeners {
	return &callbackListeners{
		handler:  securityHeadersMiddleware(false)(handler),
		path:     path,
		open:     make(map[string]*callbackListener),
		sessions: make(map[string]*callbackSession),
	}
}

// useMain records the main listener's address. A listener that serves TLS
// takes no plain HTTP callback.
func (l *callbackListeners) useMain(addr net.Addr, tls bool) {
	tcp, ok := addr.(*net.TCPAddr)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.main = nil
	if ok && !tls {
		l.main = tcp
	}
}

// Serve receives the redirects to uri for session until Release or
// expires: on the main listener when it serves uri's address and path,
// else on a listener at uri's loopback address.
func (l *callbackListeners) Serve(uri, session string, expires time.Time) error {
	u, err := url.Parse(uri)
	if err != nil {
		return fmt.Errorf("callback %q is not a URL", uri)
	}
	addr, err := callbackAddr(u)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return errCallbacksClosed
	}
	if l.mainServes(u, addr) {
		return nil
	}
	cl := l.open[addr.String()]
	if cl == nil {
		ln, err := net.Listen("tcp", addr.String())
		if err != nil {
			return err
		}
		cl = &callbackListener{listener: ln, routes: make(map[string]int)}
		cl.server = &http.Server{Handler: l.route(cl), ReadHeaderTimeout: callbackReadHeaderTimeout}
		go func() { _ = cl.server.Serve(ln) }()
		l.open[addr.String()] = cl
	}
	route := callbackRoute(u.Host, u.Path)
	cl.routes[route]++
	l.sessions[session] = &callbackSession{
		addr:   addr.String(),
		route:  route,
		expiry: time.AfterFunc(time.Until(expires), func() { l.Release(session) }),
	}
	return nil
}

// Release stops receiving the redirects for session, and closes its
// listener when no other session waits there.
func (l *callbackListeners) Release(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.sessions[session]
	if !ok {
		return
	}
	delete(l.sessions, session)
	s.expiry.Stop()
	cl := l.open[s.addr]
	cl.routes[s.route]--
	if cl.routes[s.route] > 0 {
		return
	}
	delete(cl.routes, s.route)
	if len(cl.routes) > 0 {
		return
	}
	// The address is free for the next Serve once its entry is gone, so
	// the socket closes now and only the page being sent drains later.
	_ = cl.listener.Close()
	delete(l.open, s.addr)
	go shutdownCallbackServer(cl.server)
}

// close closes every callback listener, and refuses new ones.
func (l *callbackListeners) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	for id, s := range l.sessions {
		s.expiry.Stop()
		delete(l.sessions, id)
	}
	for addr, cl := range l.open {
		_ = cl.server.Close()
		delete(l.open, addr)
	}
}

// mainServes reports whether the main listener takes the redirects to u
// at addr: it serves plain HTTP at addr's port, on every address or on
// addr's, and its callback path is u's.
func (l *callbackListeners) mainServes(u *url.URL, addr *net.TCPAddr) bool {
	m := l.main
	return m != nil && u.Path == l.path && m.Port == addr.Port && (m.IP.IsUnspecified() || m.IP.Equal(addr.IP))
}

// route serves the callback for a request to a host and path at which a
// session waits on cl, and nothing else.
func (l *callbackListeners) route(cl *callbackListener) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		waiting := cl.routes[callbackRoute(r.Host, r.URL.Path)] > 0
		l.mu.Unlock()
		if r.Method != http.MethodGet || !waiting {
			http.NotFound(w, r)
			return
		}
		l.handler.ServeHTTP(w, r)
	})
}

// callbackAddr returns the loopback address to listen at for the
// redirects to u. localhost is 127.0.0.1, and a URI without a port is at
// port 80.
func callbackAddr(u *url.URL) (*net.TCPAddr, error) {
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	if u.Scheme != "http" || ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("callback %s is not plain HTTP to a loopback address", u)
	}
	port := defaultHTTPPort
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return nil, fmt.Errorf("callback %s has no valid port", u)
		}
		port = int(n)
	}
	return &net.TCPAddr{IP: ip, Port: port}, nil
}

// callbackRoute keys the host and path that a redirect reaches. A browser
// leaves the default port out of the host it sends.
func callbackRoute(host, path string) string {
	return strings.TrimSuffix(strings.ToLower(host), ":80") + path
}

// shutdownCallbackServer closes server once the page it is sending, such
// as the one for the callback that released it, is sent.
func shutdownCallbackServer(server *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), callbackShutdownTimeout)
	defer cancel()
	// The listener is already closed, so only a timeout matters here.
	if err := server.Shutdown(ctx); errors.Is(err, context.DeadlineExceeded) {
		_ = server.Close()
	}
}
