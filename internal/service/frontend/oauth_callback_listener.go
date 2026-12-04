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
// localhost callbacks while a session waits there, at each loopback
// address the callback's host names (both 127.0.0.1 and ::1 for
// localhost):
//
//	Serve(uri, session)
//	   |-- main listener holds the address --> main serves uri's host
//	   |                                       and path, whatever its
//	   |                                       own base path
//	   `-- otherwise --> callback-only listener at the address, shared
//	                     by the sessions that wait there, serving only
//	                     GET of their hosts and paths
//
// An address is released when the last session that waits there is
// released or expires; a callback-only listener then closes.
type callbackListeners struct {
	handler http.Handler

	mu sync.Mutex
	// main is the main listener's address while it serves plain HTTP.
	main     *net.TCPAddr
	open     map[string]*callbackListener // by address
	sessions map[string]*callbackSession  // by session ID
	closed   bool
}

// callbackListener receives the redirects at one address, and counts the
// sessions that wait at each of its routes. Its listener and server are
// nil on the main listener's address.
type callbackListener struct {
	listener net.Listener
	server   *http.Server
	routes   map[string]int
}

// callbackSession is a session that waits at the addresses of a route.
type callbackSession struct {
	addrs  []string
	route  string
	expiry *time.Timer
}

// newCallbackListeners returns listeners that serve handler, the callback
// route with the main listener's middleware.
func newCallbackListeners(handler http.Handler) *callbackListeners {
	return &callbackListeners{
		handler:  handler,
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

// onMain serves, on the main listener, the callback for a request to a
// host and path at which a session waits there, and passes any other
// request to next.
func (l *callbackListeners) onMain(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && l.waitingOnMain(callbackRoute(r.Host, r.URL.Path)) {
			l.handler.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Serve receives the redirects to uri for session until Release or
// expires, at every loopback address of uri's host. It fails, and takes
// none of them, when it cannot listen at one.
func (l *callbackListeners) Serve(uri, session string, expires time.Time) error {
	u, err := url.Parse(uri)
	if err != nil {
		return fmt.Errorf("callback %q is not a URL", uri)
	}
	addrs, err := callbackAddrs(u)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return errCallbacksClosed
	}
	keys := make([]string, len(addrs))
	var opened []string
	for i, addr := range addrs {
		keys[i] = addr.String()
		if l.open[keys[i]] != nil {
			continue
		}
		cl, err := l.listen(addr)
		if err != nil {
			for _, key := range opened {
				l.open[key].close()
				delete(l.open, key)
			}
			return err
		}
		l.open[keys[i]] = cl
		opened = append(opened, keys[i])
	}
	route := callbackRoute(u.Host, u.Path)
	for _, key := range keys {
		l.open[key].routes[route]++
	}
	l.sessions[session] = &callbackSession{
		addrs:  keys,
		route:  route,
		expiry: time.AfterFunc(time.Until(expires), func() { l.Release(session) }),
	}
	return nil
}

// Release stops receiving the redirects for session, and closes each of
// its callback-only listeners at which no other session waits.
func (l *callbackListeners) Release(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.sessions[session]
	if !ok {
		return
	}
	delete(l.sessions, session)
	s.expiry.Stop()
	for _, key := range s.addrs {
		cl := l.open[key]
		cl.routes[s.route]--
		if cl.routes[s.route] > 0 {
			continue
		}
		delete(cl.routes, s.route)
		if len(cl.routes) == 0 {
			cl.close()
			delete(l.open, key)
		}
	}
}

// close closes every callback-only listener, and refuses new ones.
func (l *callbackListeners) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	for id, s := range l.sessions {
		s.expiry.Stop()
		delete(l.sessions, id)
	}
	for key, cl := range l.open {
		if cl.server != nil {
			_ = cl.server.Close()
		}
		delete(l.open, key)
	}
}

// listen returns what receives the redirects at addr: the main listener
// when it holds addr, else a new callback-only listener.
func (l *callbackListeners) listen(addr *net.TCPAddr) (*callbackListener, error) {
	cl := &callbackListener{routes: make(map[string]int)}
	if l.mainHolds(addr) {
		return cl, nil
	}
	ln, err := net.Listen("tcp", addr.String())
	if err != nil {
		return nil, err
	}
	cl.listener = ln
	cl.server = &http.Server{Handler: l.route(cl), ReadHeaderTimeout: callbackReadHeaderTimeout}
	go func() { _ = cl.server.Serve(ln) }()
	return cl, nil
}

// mainHolds reports whether the main listener takes connections at addr:
// at addr itself, or on every address of addr's family. An IPv6 wildcard
// takes IPv4 as well.
func (l *callbackListeners) mainHolds(addr *net.TCPAddr) bool {
	m := l.main
	switch {
	case m == nil || m.Port != addr.Port:
		return false
	case m.IP.IsUnspecified():
		return m.IP.To4() == nil || addr.IP.To4() != nil
	default:
		return m.IP.Equal(addr.IP)
	}
}

// waitingOnMain reports whether a session waits at route on the main
// listener.
func (l *callbackListeners) waitingOnMain(route string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, cl := range l.open {
		if cl.listener == nil && cl.routes[route] > 0 {
			return true
		}
	}
	return false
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

// close closes cl's socket at once, so its address is free for the next
// session, and its server once the page it is sending is sent. It does
// nothing on the main listener's address.
func (cl *callbackListener) close() {
	if cl.listener == nil {
		return
	}
	_ = cl.listener.Close()
	go shutdownCallbackServer(cl.server)
}

// callbackAddrs returns the loopback addresses to listen at for the
// redirects to u: 127.0.0.1, and ::1 when this host has it, for
// localhost, since a browser may pick either. A URI without a port is at
// port 80.
func callbackAddrs(u *url.URL) ([]*net.TCPAddr, error) {
	port := defaultHTTPPort
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return nil, fmt.Errorf("callback %s has no valid port", u)
		}
		port = int(n)
	}
	host := u.Hostname()
	if u.Scheme == "http" && strings.EqualFold(host, "localhost") {
		addrs := []*net.TCPAddr{{IP: net.IPv4(127, 0, 0, 1), Port: port}}
		if ipv6Loopback() {
			addrs = append(addrs, &net.TCPAddr{IP: net.IPv6loopback, Port: port})
		}
		return addrs, nil
	}
	ip := net.ParseIP(host)
	if u.Scheme != "http" || ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("callback %s is not plain HTTP to a loopback address", u)
	}
	return []*net.TCPAddr{{IP: ip, Port: port}}, nil
}

// ipv6Loopback reports whether this host has the IPv6 loopback address.
func ipv6Loopback() bool {
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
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
