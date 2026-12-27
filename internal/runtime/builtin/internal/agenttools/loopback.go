// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"golang.org/x/net/netutil"
)

// The HTTP server of an MCP endpoint of one attempt: the tool bridge of Spec
// 091 and the listener of the MCP gateway of Spec 095.

const (
	// loopbackPath is the path of the MCP endpoint.
	loopbackPath = "/mcp"
	// loopbackSecretBytes is the size of the secret of one attempt.
	loopbackSecretBytes = 32
	// maxLoopbackConnections bounds the open connections of one attempt. The
	// CLI needs one.
	maxLoopbackConnections = 8
	// loopbackBodyTimeout bounds the read of a request body, and
	// loopbackIdleTimeout the wait for the next request on a connection.
	loopbackBodyTimeout = 30 * time.Second
	loopbackIdleTimeout = time.Minute
	// loopbackDrainTimeout bounds the wait of a close for the open
	// responses.
	loopbackDrainTimeout = 5 * time.Second
)

// loopbackServer serves an MCP endpoint on a random free port of 127.0.0.1.
// It answers 401 to a request that does not carry the bearer secret of the
// attempt, to every request once it closed, and in place of a response that
// starts after it closed.
type loopbackServer struct {
	secret    string
	secretSum [sha256.Size]byte
	url       string
	port      int
	http      *http.Server
	served    chan struct{}

	// connMu guards conns and the read deadlines that the close sets, and
	// orders the close with each check of closed made under it.
	connMu sync.Mutex
	// conns holds the state of each open connection.
	conns map[net.Conn]http.ConnState

	// reached is set by the first MCP request that the server dispatches.
	reached atomic.Bool
	closed  atomic.Bool
}

// listenLoopback makes a new secret and listens on a random free port of
// 127.0.0.1. what names the server in an error.
func listenLoopback(what string) (*loopbackServer, net.Listener, error) {
	raw := make([]byte, loopbackSecretBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, nil, fmt.Errorf("%s cannot make its secret: %w", what, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, fmt.Errorf("%s cannot listen on 127.0.0.1: %w", what, err)
	}
	secret := base64.RawURLEncoding.EncodeToString(raw)
	return &loopbackServer{
		secret:    secret,
		secretSum: sha256.Sum256([]byte(secret)),
		url:       "http://" + listener.Addr().String() + loopbackPath,
		port:      listener.Addr().(*net.TCPAddr).Port,
		served:    make(chan struct{}),
		conns:     make(map[net.Conn]http.ConnState),
	}, listener, nil
}

// serve serves handler on listener until shutdown, with a bound on the read
// of each request body that holds before handler answers. ctx is the base
// context of each request.
func (s *loopbackServer) serve(ctx context.Context, listener net.Listener, handler http.Handler, what string) {
	s.http = &http.Server{
		Handler:           s.limitBody(handler),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       loopbackIdleTimeout,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ConnState:         s.trackConn,
	}
	go func() {
		defer close(s.served)
		if err := s.http.Serve(netutil.LimitListener(listener, maxLoopbackConnections)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn(ctx, what+" stopped serving", slog.String("error", err.Error()))
		}
	}()
}

// URL returns the address of the MCP endpoint. It holds no secret.
func (s *loopbackServer) URL() string { return s.url }

// Port returns the port of 127.0.0.1 at which the server listens.
func (s *loopbackServer) Port() int { return s.port }

// Secret returns the secret of the attempt. The caller gives it to the CLI
// and to nothing else: it must not enter a log, a record or an error.
func (s *loopbackServer) Secret() string { return s.secret }

// Reached reports whether the server has dispatched an MCP request with the
// secret of the attempt, so a caller can tell a CLI that never reached the
// server. A refused request does not count.
func (s *loopbackServer) Reached() bool { return s.reached.Load() }

// markReached records an MCP request that the server dispatches.
func (s *loopbackServer) markReached() { s.reached.Store(true) }

// markClosed refuses each later request, and makes a request that still
// reads its body fail the read and get 401.
func (s *loopbackServer) markClosed() {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	s.closed.Store(true)
	for conn := range s.conns {
		_ = conn.SetReadDeadline(time.Now())
	}
}

// shutdown waits for the open responses within loopbackDrainTimeout, closes
// the connections that remain, and returns once no listener remains.
func (s *loopbackServer) shutdown() error {
	drain, cancel := context.WithTimeout(context.Background(), loopbackDrainTimeout)
	defer cancel()
	var closeErr error
	if err := s.http.Shutdown(drain); err != nil {
		closeErr = s.http.Close()
	}
	<-s.served
	return closeErr
}

// trackConn keeps the open connections for markClosed.
func (s *loopbackServer) trackConn(conn net.Conn, state http.ConnState) {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	switch state {
	case http.StateClosed, http.StateHijacked:
		delete(s.conns, conn)
	case http.StateNew, http.StateActive, http.StateIdle:
		s.conns[conn] = state
	}
}

// limitBody bounds the read of the body of each request.
func (s *loopbackServer) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			// Set before any answer, which can read the rest of the body.
			rc := http.NewResponseController(w)
			s.setBodyDeadline(rc, time.Now().Add(loopbackBodyTimeout))
			// An open stream must not hit the deadline once its body is read.
			r.Body = &deadlineBody{ReadCloser: r.Body, clear: func() { s.setBodyDeadline(rc, time.Time{}) }}
		}
		next.ServeHTTP(w, r)
	})
}

// authenticate refuses a request that does not carry the secret of the
// attempt, answers 404 for another path, and answers 401 when the server
// closes before the response starts.
func (s *loopbackServer) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r.Header.Get("Authorization")) {
			unauthorized(w)
			return
		}
		if r.URL.Path != loopbackPath {
			refuse(w, http.StatusNotFound, "404 page not found")
			return
		}
		next.ServeHTTP(&closingWriter{ResponseWriter: w, closed: &s.closed}, r)
	})
}

// setBodyDeadline sets the read deadline of a request to deadline, or to now
// once the server closes, under the lock of markClosed.
func (s *loopbackServer) setBodyDeadline(rc *http.ResponseController, deadline time.Time) {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.closed.Load() {
		deadline = time.Now()
	}
	_ = rc.SetReadDeadline(deadline)
}

// authorized compares the bearer token with the secret in constant time. The
// digests have one length, so the time does not depend on the token either.
func (s *loopbackServer) authorized(header string) bool {
	if s.closed.Load() {
		return false
	}
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(sum[:], s.secretSum[:]) == 1
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="dagu"`)
	refuse(w, http.StatusUnauthorized, "unauthorized")
}

// refuse answers status with text and closes the connection without waiting
// for the rest of the request body, so a refused request frees its
// connection at once.
func refuse(w http.ResponseWriter, status int, text string) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now())
	w.Header().Set("Connection", "close")
	http.Error(w, text, status)
}

// deadlineBody clears the read deadline of its connection when the body ends.
type deadlineBody struct {
	io.ReadCloser
	once  sync.Once
	clear func()
}

func (d *deadlineBody) Read(p []byte) (int, error) {
	n, err := d.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		d.once.Do(d.clear)
	}
	return n, err
}

// closingWriter answers 401 in place of a response that starts after the
// server closed, and drops what the handler writes then.
type closingWriter struct {
	http.ResponseWriter
	closed  *atomic.Bool
	mu      sync.Mutex
	started bool
	dropped bool
}

func (c *closingWriter) WriteHeader(code int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.start(code)
}

// start writes the status once. The caller holds mu.
func (c *closingWriter) start(code int) {
	if c.started {
		return
	}
	c.started = true
	if c.closed.Load() {
		c.dropped = true
		unauthorized(c.ResponseWriter)
		return
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *closingWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.start(http.StatusOK)
	if c.dropped {
		return len(p), nil
	}
	return c.ResponseWriter.Write(p)
}

func (c *closingWriter) Flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if flusher, ok := c.ResponseWriter.(http.Flusher); ok && !c.dropped {
		flusher.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (c *closingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// withoutInputs returns the arguments of a call with no input named in
// names. Arguments that are not a JSON object come back as they are.
func withoutInputs(arguments json.RawMessage, names []string) json.RawMessage {
	var args map[string]json.RawMessage
	if len(names) == 0 || json.Unmarshal(arguments, &args) != nil {
		return arguments
	}
	count := len(args)
	for _, name := range names {
		delete(args, name)
	}
	if len(args) == count {
		return arguments
	}
	out, err := json.Marshal(args)
	if err != nil {
		return arguments
	}
	return out
}
