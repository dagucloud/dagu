// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
)

// failHandler returns 401 Unauthorized — simulates a failed login attempt.
var failHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusUnauthorized)
})

// okHandler returns 200 OK — simulates a successful login attempt.
var okHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
})

func newTestLimiter(maxAttempts int, window time.Duration) *loginRateLimiter {
	return newLoginRateLimiter(LoginLimit{Attempts: maxAttempts, Window: window})
}

func TestLoginRateLimiter(t *testing.T) {
	t.Parallel()

	t.Run("not blocked before reaching max failures", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter(3, 15*time.Minute)
		for range 2 {
			ok, _ := l.reserve("1.2.3.4")
			require.True(t, ok)
			l.confirmFailure("1.2.3.4")
		}
		blocked, _ := l.reserve("1.2.3.4")
		assert.True(t, blocked, "should be allowed at attempt 3 (not yet blocked)")
		l.confirmFailure("1.2.3.4")
	})

	t.Run("blocked after max failures", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter(3, 15*time.Minute)
		for range 3 {
			ok, _ := l.reserve("1.2.3.4")
			require.True(t, ok)
			l.confirmFailure("1.2.3.4")
		}
		blocked, retryAfter := l.reserve("1.2.3.4")
		assert.False(t, blocked)
		assert.Positive(t, retryAfter)
	})

	t.Run("successful login releases slot without counting failure", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter(3, 15*time.Minute)
		for range 10 {
			ok, _ := l.reserve("1.2.3.4")
			require.True(t, ok, "should never be blocked on successful logins")
			l.releaseSlot("1.2.3.4") // simulate successful login
		}
		blocked, _ := l.reserve("1.2.3.4")
		assert.True(t, blocked, "successful logins must not consume failure budget")
	})

	t.Run("pending slots count toward limit to prevent burst bypass", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter(3, 15*time.Minute)
		// Reserve 3 slots without confirming — simulates concurrent in-flight requests.
		for range 3 {
			ok, _ := l.reserve("1.2.3.4")
			require.True(t, ok)
		}
		// A 4th concurrent request must be blocked even though no failure is confirmed.
		blocked, _ := l.reserve("1.2.3.4")
		assert.False(t, blocked, "pending slots must count toward limit")
	})

	t.Run("different IPs have independent limits", func(t *testing.T) {
		t.Parallel()
		l := newTestLimiter(2, 15*time.Minute)
		for range 2 {
			ok, _ := l.reserve("1.1.1.1")
			require.True(t, ok)
			l.confirmFailure("1.1.1.1")
		}
		blocked1, _ := l.reserve("1.1.1.1")
		blocked2, _ := l.reserve("2.2.2.2")
		assert.False(t, blocked1, "1.1.1.1 should be blocked")
		assert.True(t, blocked2, "2.2.2.2 should not be blocked")
		l.releaseSlot("2.2.2.2")
	})

	t.Run("old failures outside window are pruned", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			l := newTestLimiter(2, time.Second)
			for range 2 {
				ok, _ := l.reserve("1.2.3.4")
				require.True(t, ok)
				l.confirmFailure("1.2.3.4")
			}
			blocked, _ := l.reserve("1.2.3.4")
			require.False(t, blocked, "should be blocked before window expires")
			// 4th reserve was blocked, nothing to confirm/release.

			time.Sleep(1100 * time.Millisecond)

			ok, _ := l.reserve("1.2.3.4")
			assert.True(t, ok, "should be allowed after window expires")
			l.releaseSlot("1.2.3.4")
		})
	})

	t.Run("retry-after points to when oldest failure expires", func(t *testing.T) {
		t.Parallel()
		window := 10 * time.Second
		l := newTestLimiter(1, window)
		ok, _ := l.reserve("1.2.3.4")
		require.True(t, ok)
		l.confirmFailure("1.2.3.4")

		blocked, retryAfter := l.reserve("1.2.3.4")
		assert.False(t, blocked)
		assert.InDelta(t, window.Seconds(), retryAfter.Seconds(), 1.0)
	})

	// A block holds the client for its whole length after the failure that
	// reached the limit, past the window, and lets it in once it ends.
	t.Run("block outlasts the window", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			l := newLoginRateLimiter(LoginLimit{Attempts: 2, Window: time.Second, Block: 10 * time.Second})
			for range 2 {
				ok, _ := l.reserve("1.2.3.4")
				require.True(t, ok)
				l.confirmFailure("1.2.3.4")
			}

			time.Sleep(5 * time.Second)
			ok, retryAfter := l.reserve("1.2.3.4")
			require.False(t, ok, "should be blocked after the window")
			assert.Equal(t, 5*time.Second, retryAfter)

			time.Sleep(retryAfter)
			ok, _ = l.reserve("1.2.3.4")
			assert.True(t, ok, "should be allowed once the block ends")
		})
	})

	// A block shorter than the window does not shorten it: the client gets
	// no more than the attempts within any window.
	t.Run("window outlasts a short block", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			l := newLoginRateLimiter(LoginLimit{Attempts: 2, Window: 10 * time.Second, Block: time.Second})
			for range 2 {
				ok, _ := l.reserve("1.2.3.4")
				require.True(t, ok)
				l.confirmFailure("1.2.3.4")
			}

			time.Sleep(2 * time.Second)
			ok, retryAfter := l.reserve("1.2.3.4")
			require.False(t, ok, "should be blocked until the window passes")
			assert.Equal(t, 8*time.Second, retryAfter)
		})
	})

	t.Run("failure map capped at maxTrackedIPs", func(t *testing.T) {
		t.Parallel()
		const cap = 5
		l := newTestLimiter(10, 15*time.Minute)
		l.maxTrackedIPs = cap
		// Insert cap+10 distinct IPs; each gets one confirmed failure.
		for i := range cap + 10 {
			ip := fmt.Sprintf("10.0.0.%d", i+1)
			ok, _ := l.reserve(ip)
			require.True(t, ok)
			l.confirmFailure(ip)
		}
		assert.LessOrEqual(t, len(l.clients), cap, "failure map must not exceed maxTrackedIPs")
	})
}

func TestLoginRateLimitMiddleware(t *testing.T) {
	t.Parallel()

	loginPath := "/api/v1/auth/login"

	t.Run("passes through non-login paths", func(t *testing.T) {
		t.Parallel()
		mw := LoginRateLimitMiddleware(loginPath, nil)
		handler := mw(failHandler)

		for range 20 {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/dags", nil)
			r.RemoteAddr = "1.2.3.4:1234"
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			assert.Equal(t, http.StatusUnauthorized, w.Code, "non-login path must pass through")
		}
	})

	t.Run("passes through GET to login path", func(t *testing.T) {
		t.Parallel()
		mw := LoginRateLimitMiddleware(loginPath, nil)
		handler := mw(failHandler)

		for range 20 {
			r := httptest.NewRequest(http.MethodGet, loginPath, nil)
			r.RemoteAddr = "1.2.3.4:1234"
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			assert.Equal(t, http.StatusUnauthorized, w.Code, "GET must pass through")
		}
	})

	t.Run("failed logins up to limit are passed through", func(t *testing.T) {
		t.Parallel()
		mw := LoginRateLimitMiddleware(loginPath, nil)
		handler := mw(failHandler)

		for i := range loginMaxAttempts {
			r := httptest.NewRequest(http.MethodPost, loginPath, nil)
			r.RemoteAddr = "5.5.5.5:1234"
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			assert.Equal(t, http.StatusUnauthorized, w.Code, "attempt %d should reach handler", i+1)
		}
	})

	t.Run("returns 429 after max failed attempts", func(t *testing.T) {
		t.Parallel()
		mw := LoginRateLimitMiddleware(loginPath, nil)
		handler := mw(failHandler)

		for range loginMaxAttempts {
			r := httptest.NewRequest(http.MethodPost, loginPath, nil)
			r.RemoteAddr = "6.6.6.6:1234"
			handler.ServeHTTP(httptest.NewRecorder(), r)
		}

		r := httptest.NewRequest(http.MethodPost, loginPath, nil)
		r.RemoteAddr = "6.6.6.6:1234"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)

		assert.Equal(t, http.StatusTooManyRequests, w.Code)
		assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
		assert.NotEmpty(t, w.Header().Get("Retry-After"))
		assert.Contains(t, w.Body.String(), "rate_limited")
	})

	t.Run("successful logins do not consume failure budget", func(t *testing.T) {
		t.Parallel()
		mw := LoginRateLimitMiddleware(loginPath, nil)
		handler := mw(okHandler)

		for range loginMaxAttempts * 3 {
			r := httptest.NewRequest(http.MethodPost, loginPath, nil)
			r.RemoteAddr = "7.7.7.7:1234"
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			assert.Equal(t, http.StatusOK, w.Code, "successful logins must not trigger rate limit")
		}
	})

	t.Run("concurrent burst requests blocked atomically", func(t *testing.T) {
		t.Parallel()
		mw := LoginRateLimitMiddleware(loginPath, nil)

		// Slow handler that gives concurrent requests time to pile up.
		var started sync.WaitGroup
		started.Add(loginMaxAttempts)
		slow := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			started.Done()
			started.Wait() // hold until all are in-flight
			w.WriteHeader(http.StatusUnauthorized)
		})
		handler := mw(slow)

		results := make([]int, loginMaxAttempts+2)
		var wg sync.WaitGroup
		for i := range loginMaxAttempts + 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				r := httptest.NewRequest(http.MethodPost, loginPath, nil)
				r.RemoteAddr = "9.9.9.9:1234"
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				results[idx] = w.Code
			}(i)
		}
		wg.Wait()

		tooMany := 0
		for _, code := range results {
			if code == http.StatusTooManyRequests {
				tooMany++
			}
		}
		// At least the overflow requests must be blocked.
		assert.GreaterOrEqual(t, tooMany, 2, "concurrent burst beyond limit must be blocked")
	})

	t.Run("loopback never rate-limited", func(t *testing.T) {
		t.Parallel()
		mw := LoginRateLimitMiddleware(loginPath, nil)
		handler := mw(failHandler)

		for range loginMaxAttempts * 3 {
			assert.Equal(t, http.StatusUnauthorized, sendLogin(handler, loginPath, "127.0.0.1"), "loopback must never be rate-limited")
		}
	})

	// A forwarding header never grants the exemption: a client that a
	// header names as loopback, whether a listed proxy wrote it or a proxy
	// on the same host passed on what the client sent, is limited.
	t.Run("loopback client named by a header is limited", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name   string
			peer   string
			header string
		}{
			{name: "ListedProxy", peer: "10.42.0.5:1234", header: "X-Forwarded-For"},
			{name: "LoopbackForwardedFor", peer: "127.0.0.1:1234", header: "X-Forwarded-For"},
			{name: "LoopbackRealIP", peer: "127.0.0.1:1234", header: "X-Real-Ip"},
		}
		for _, tt := range tests {
			handler := LoginRateLimitMiddleware(loginPath, nil)(failHandler)
			send := func() int {
				r := httptest.NewRequest(http.MethodPost, loginPath, nil)
				r.RemoteAddr = tt.peer
				r.Header.Set(tt.header, "127.0.0.1")
				r = r.WithContext(auth.WithClientIP(r.Context(), "127.0.0.1"))
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w.Code
			}
			for range loginMaxAttempts {
				require.Equal(t, http.StatusUnauthorized, send(), tt.name)
			}
			assert.Equal(t, http.StatusTooManyRequests, send(), tt.name)
		}
	})

	// Behind a proxy, each client that the server told has a bucket of its
	// own, whatever the address of the proxy.
	t.Run("keyed by the client that the server told", func(t *testing.T) {
		t.Parallel()
		mw := LoginRateLimitMiddleware(loginPath, nil)
		handler := mw(failHandler)

		for range loginMaxAttempts {
			require.Equal(t, http.StatusUnauthorized, sendLogin(handler, loginPath, "203.0.113.7"))
		}
		assert.Equal(t, http.StatusTooManyRequests, sendLogin(handler, loginPath, "203.0.113.7"))
		assert.Equal(t, http.StatusUnauthorized, sendLogin(handler, loginPath, "203.0.113.8"), "another client must keep its own bucket")
	})

	// A request whose client the server could not tell, such as one whose
	// forwarding header does not parse, counts against its peer and is never
	// exempt, even from a loopback peer. It does not block the clients that
	// the server told behind that peer.
	t.Run("client the server could not tell counts against its peer", func(t *testing.T) {
		t.Parallel()
		mw := LoginRateLimitMiddleware(loginPath, nil)
		handler := mw(failHandler)

		for range loginMaxAttempts {
			require.Equal(t, http.StatusUnauthorized, sendLogin(handler, loginPath, ""))
		}
		assert.Equal(t, http.StatusTooManyRequests, sendLogin(handler, loginPath, ""))
		assert.Equal(t, http.StatusUnauthorized, sendLogin(handler, loginPath, "203.0.113.7"), "a client that the server told keeps its own bucket")
		assert.Equal(t, http.StatusUnauthorized, sendLogin(handler, loginPath, "127.0.0.1"), "a loopback client stays exempt")
	})

	t.Run("panic in handler releases pending slot", func(t *testing.T) {
		t.Parallel()
		mw := LoginRateLimitMiddleware(loginPath, nil)
		panicHandler := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
			panic("simulated handler panic")
		})
		// Outer recoverer — mirrors chi's middleware.Recoverer position.
		recoverer := func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() {
					if rec := recover(); rec != nil {
						w.WriteHeader(http.StatusInternalServerError)
					}
				}()
				next.ServeHTTP(w, r)
			})
		}
		handler := recoverer(mw(panicHandler))

		// Send more than maxAttempts panicking requests; each slot must be
		// released by the defer so pending[ip] never accumulates.
		for i := range loginMaxAttempts + 2 {
			r := httptest.NewRequest(http.MethodPost, loginPath, nil)
			r.RemoteAddr = "11.11.11.11:1234"
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			assert.Equal(t, http.StatusInternalServerError, w.Code, "panic must yield 500 not 429, attempt %d", i+1)
		}
	})
}

// sendLogin sends a sign-in to handler from a loopback peer, as a proxy on
// the same host does, whose client the server told to be client, or could
// not tell when client is empty, and returns the status of the answer.
func sendLogin(handler http.Handler, loginPath, client string) int {
	r := httptest.NewRequest(http.MethodPost, loginPath, nil)
	r.RemoteAddr = "127.0.0.1:1234"
	if client != "" {
		r = r.WithContext(auth.WithClientIP(r.Context(), client))
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w.Code
}
