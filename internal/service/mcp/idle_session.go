// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"net/http"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// sessionIdleTimeout is how long a session may go without a request in
	// flight before the server ends it.
	sessionIdleTimeout = time.Hour

	sessionIDHeader = "Mcp-Session-Id"
)

// withSessionIdleTimeout ends a session once none of its requests has been in
// flight for timeout. An open event stream is a request in flight, so a client
// listening for notifications keeps its session however long it sends
// nothing. A client that disappears without ending its session releases it,
// and with it its resource subscriptions. The SDK's own idle timeout counts
// only POST requests, so it would end sessions that are still listening.
func withSessionIdleTimeout(next http.Handler, server *mcpsdk.Server, timeout time.Duration) http.Handler {
	idle := &idleSessions{server: server, timeout: timeout, sessions: make(map[string]*idleSession)}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(sessionIDHeader)
		if id == "" {
			// An initialize request: the session it starts is named in the
			// response, and its idle time starts once the response is sent.
			next.ServeHTTP(w, r)
			if id := w.Header().Get(sessionIDHeader); id != "" {
				if tracked, _ := idle.begin(id); tracked {
					idle.end(id)
				}
			}
			return
		}
		tracked, ending := idle.begin(id)
		if ending {
			// The session is closing; answer as the SDK does for one that has
			// ended, so the request does not start on it.
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		if !tracked {
			next.ServeHTTP(w, r)
			return
		}
		defer idle.end(id)
		next.ServeHTTP(w, r)
	})
}

// idleSessions tracks the requests in flight for each session, keyed by
// session ID.
type idleSessions struct {
	server  *mcpsdk.Server
	timeout time.Duration

	mu       sync.Mutex
	sessions map[string]*idleSession
}

type idleSession struct {
	inFlight int
	timer    *time.Timer
	// gen identifies the current idle period, so a timer that fires after a
	// request began does not end the session.
	gen uint64
	// ending is set while the session is being closed.
	ending bool
}

// begin records a request of session id and reports whether it did. It
// records nothing when the server has no such session, or when the session is
// closing, which it reports as ending.
func (s *idleSessions) begin(id string) (tracked, ending bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[id]
	if !ok {
		if s.find(id) == nil {
			return false, false
		}
		session = &idleSession{}
		s.sessions[id] = session
	}
	if session.ending {
		return false, true
	}
	if session.timer != nil {
		session.timer.Stop()
		session.timer = nil
	}
	session.gen++
	session.inFlight++
	return true, false
}

// end records that a request of session id finished, and starts its idle time
// when no other request is in flight.
func (s *idleSessions) end(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[id]
	if !ok {
		return
	}
	session.inFlight--
	if session.inFlight > 0 {
		return
	}
	gen := session.gen
	session.timer = time.AfterFunc(s.timeout, func() { s.expire(id, session, gen) })
}

// expire ends session id if it has stayed idle since idle period gen began.
func (s *idleSessions) expire(id string, session *idleSession, gen uint64) {
	s.mu.Lock()
	if s.sessions[id] != session || session.gen != gen || session.inFlight > 0 {
		s.mu.Unlock()
		return
	}
	session.ending = true
	s.mu.Unlock()
	if ended := s.find(id); ended != nil {
		_ = ended.Close()
	}
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
}

func (s *idleSessions) find(id string) *mcpsdk.ServerSession {
	for session := range s.server.Sessions() {
		if session.ID() == id {
			return session
		}
	}
	return nil
}
