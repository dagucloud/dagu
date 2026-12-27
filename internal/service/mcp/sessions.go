// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"net/http"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
)

const (
	// sessionIdleTimeout is how long a session may go without a request in
	// flight before the server ends it.
	sessionIdleTimeout = time.Hour

	sessionIDHeader  = "Mcp-Session-Id"
	methodInitialize = "initialize"
)

// withSessions keeps a session to the caller that initialized it, and ends it
// once none of its requests has been in flight for timeout.
//
// The SDK runs every call of a session with the context of the request that
// initialized it, and so with that request's user and access. A request of
// another caller, or of the same one after its access changed, is answered as
// if the session had ended, so its client initializes one of its own.
//
// An open event stream is a request in flight, so a client listening for
// notifications keeps its session however long it sends nothing. A client
// that disappears without ending its session releases it, and with it its
// resource subscriptions. The SDK's own idle timeout counts only POST
// requests, so it would end sessions that are still listening.
func withSessions(next http.Handler, server *mcpsdk.Server, timeout time.Duration) http.Handler {
	tracker := &sessionTracker{server: server, timeout: timeout, sessions: make(map[string]*trackedSession)}
	server.AddReceivingMiddleware(tracker.trackInitialized)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := r.Header.Get(sessionIDHeader); id != "" {
			if !tracker.begin(id, sessionCallerOf(r.Context())) {
				// Answer as the SDK does for a session that has ended, so the
				// request does not start on this one.
				http.Error(w, "session not found", http.StatusNotFound)
				return
			}
			defer tracker.end(id)
		}
		next.ServeHTTP(w, r)
	})
}

// sessionTracker tracks the caller and the requests in flight of each
// session, keyed by session ID.
type sessionTracker struct {
	server  *mcpsdk.Server
	timeout time.Duration

	mu       sync.Mutex
	sessions map[string]*trackedSession
}

type trackedSession struct {
	caller   sessionCaller
	inFlight int
	timer    *time.Timer
	// gen identifies the current idle period, so a timer that fires after a
	// request began does not end the session.
	gen uint64
	// ending is set while the session is being closed.
	ending bool
}

// sessionCaller is who sends a request, with which credential, and what they
// may do.
type sessionCaller struct {
	user     *auth.User
	apiKeyID string
	subject  extauthz.Subject
}

func sessionCallerOf(ctx context.Context) sessionCaller {
	var caller sessionCaller
	caller.user, _ = auth.UserFromContext(ctx)
	if key, ok := auth.APIKeyFromContext(ctx); ok {
		caller.apiKeyID = key.ID
	}
	caller.subject, _ = extauthz.SubjectFromContext(ctx)
	return caller
}

func (c sessionCaller) equal(other sessionCaller) bool {
	return c.apiKeyID == other.apiKeyID && c.subject == other.subject && auth.SameAccess(c.user, other.user)
}

// trackInitialized starts to track each session that next initializes. Its
// response, which tells the session's ID, is sent only after that.
func (s *sessionTracker) trackInitialized(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		result, err := next(ctx, method, req)
		if method == methodInitialize && err == nil {
			s.track(req.GetSession().ID(), sessionCallerOf(ctx))
		}
		return result, err
	}
}

// track records session id as one of caller, whose idle time starts.
func (s *sessionTracker) track(id string, caller sessionCaller) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := &trackedSession{caller: caller}
	s.sessions[id] = session
	s.startIdle(id, session)
}

// begin records a request of caller to session id and reports whether it
// did. It refuses a request to a session that does not exist, is closing, or
// is another caller's.
func (s *sessionTracker) begin(id string, caller sessionCaller) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[id]
	if !ok || session.ending || !session.caller.equal(caller) {
		return false
	}
	if session.timer != nil {
		session.timer.Stop()
		session.timer = nil
	}
	session.gen++
	session.inFlight++
	return true
}

// end records that a request of session id finished, and starts its idle time
// when no other request is in flight.
func (s *sessionTracker) end(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[id]
	if !ok {
		return
	}
	session.inFlight--
	if session.inFlight == 0 {
		s.startIdle(id, session)
	}
}

// startIdle ends session id after the timeout, unless a request begins before.
// Call it holding mu.
func (s *sessionTracker) startIdle(id string, session *trackedSession) {
	gen := session.gen
	session.timer = time.AfterFunc(s.timeout, func() { s.expire(id, session, gen) })
}

// expire ends session id if it has stayed idle since idle period gen began.
func (s *sessionTracker) expire(id string, session *trackedSession, gen uint64) {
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

func (s *sessionTracker) find(id string) *mcpsdk.ServerSession {
	for session := range s.server.Sessions() {
		if session.ID() == id {
			return session
		}
	}
	return nil
}
