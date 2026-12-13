// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
)

// maxRateLimitBody bounds the part of an HTTP 429 body read for the
// provider's message.
const maxRateLimitBody = 4 << 10

// maxRateLimitMessage bounds the provider's message in a rate_limited
// error, which reaches the step's output, error, and status. A proxy's
// HTML error page then adds one short line.
const maxRateLimitMessage = 200

// observingTransport injects static headers and remembers the first
// authentication rejection, rate limit, unavailable status, or network
// failure, which the SDK does not expose as typed errors.
type observingTransport struct {
	base    http.RoundTripper
	headers map[string]string
	// limit bounds the bytes read from all response bodies; 0 sets no
	// bound.
	limit int64
	read  atomic.Int64
	// session ends every request of the session when it ends; nil leaves
	// each request to its own context.
	session context.Context
	// closeWait bounds the DELETE that closes the session.
	closeWait time.Duration
	// requestTimeout, when set, bounds each other request, its body read
	// included.
	requestTimeout time.Duration

	mu      sync.Mutex
	over    bool
	authz   int
	redir   int
	unavail int
	limited *rateLimit
	netFail error
	// scope is the scope of a 403 with insufficient_scope, and scoped
	// reports one.
	scope  string
	scoped bool
	// status is the first other status of 400 or more.
	status int
}

func (t *observingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	switch {
	case req.Method == http.MethodDelete:
		ctx, cancel = context.WithTimeout(req.Context(), t.closeWait)
	case t.requestTimeout > 0:
		ctx, cancel = context.WithTimeout(req.Context(), t.requestTimeout)
	default:
		ctx, cancel = context.WithCancel(req.Context())
	}
	if t.session != nil {
		stop := context.AfterFunc(t.session, cancel)
		release := cancel
		cancel = func() {
			stop()
			release()
		}
	}
	req = req.Clone(ctx)
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		cancel()
	} else {
		resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel, obs: t}
	}
	var limit *rateLimit
	if err == nil && resp.StatusCode == http.StatusTooManyRequests {
		limit = newRateLimit(resp)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case err == nil && t.redir == 0 && resp.StatusCode >= 300 && resp.StatusCode < 400:
		t.redir = resp.StatusCode
	case err != nil && t.netFail == nil:
		t.netFail = err
	case err == nil && t.authz == 0 &&
		(resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden):
		t.authz = resp.StatusCode
		if resp.StatusCode == http.StatusForbidden {
			t.scope, t.scoped = mcpprobe.ChallengeScope(resp.Header)
		}
	case limit != nil && t.limited == nil:
		t.limited = limit
	case err == nil && t.unavail == 0 && isUnavailableStatus(resp.StatusCode):
		t.unavail = resp.StatusCode
	case err == nil && t.status == 0 && resp.StatusCode >= http.StatusBadRequest:
		t.status = resp.StatusCode
	}
	return resp, err
}

// isUnavailableStatus reports the statuses the SDK treats as transient server
// failures, apart from rate limiting.
func isUnavailableStatus(code int) bool {
	switch code {
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	}
	return false
}

// rateLimit is an HTTP 429 answer: the provider's message and its
// Retry-After, as sent.
type rateLimit struct {
	message    string
	retryAfter string
}

// newRateLimit reads the start of resp's body for the provider's message,
// and leaves the whole body for the SDK to read.
func newRateLimit(resp *http.Response) *rateLimit {
	// A read error recurs when the SDK reads the rest of the body.
	head, _ := io.ReadAll(io.LimitReader(resp.Body, maxRateLimitBody))
	resp.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(head), resp.Body), Closer: resp.Body}
	return &rateLimit{message: providerMessage(head), retryAfter: resp.Header.Get("Retry-After")}
}

// providerMessage returns the message of a JSON error body, as JSON-RPC and
// Google APIs send one, or the body as text.
func providerMessage(body []byte) string {
	var payload struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.Error.Message != "" {
		return payload.Error.Message
	}
	return strings.TrimSpace(string(body))
}

func (l *rateLimit) callError(redact redactor) *callError {
	msg := "server responded with HTTP 429 " + http.StatusText(http.StatusTooManyRequests)
	// Secrets are redacted from the whole message before it is cut, so no
	// part of one is left at the cut.
	if message := excerpt(redact.apply(l.message)); message != "" {
		msg += ": " + message
	}
	retryAfter := redact.apply(l.retryAfter)
	if retryAfter != "" {
		msg += "; retry after " + retryAfter
	}
	return &callError{kind: kindRateLimited, message: msg, retryAfter: retryAfter}
}

// excerpt returns the first line of s, cut to maxRateLimitMessage bytes on
// a rune boundary, with "..." when anything was left out.
func excerpt(s string) string {
	line, rest, _ := strings.Cut(strings.TrimSpace(s), "\n")
	line = strings.TrimSpace(line)
	if len(line) > maxRateLimitMessage {
		return strings.ToValidUTF8(line[:maxRateLimitMessage], "") + "..."
	}
	if rest != "" {
		return line + " ..."
	}
	return line
}

type readCloser struct {
	io.Reader
	io.Closer
}

func (t *observingTransport) rateLimit() *rateLimit {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.limited
}

func (t *observingTransport) authStatus() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.authz
}

func (t *observingTransport) recordNetworkError(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.netFail == nil {
		t.netFail = err
	}
}

func (t *observingTransport) networkError() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.netFail
}

func (t *observingTransport) redirectStatus() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.redir
}

// insufficientScope returns the scope of a 403 with insufficient_scope.
func (t *observingTransport) insufficientScope() (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.scope, t.scoped
}

// otherStatus returns the first status of 400 or more that no other
// accessor reports.
func (t *observingTransport) otherStatus() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

func (t *observingTransport) unavailableStatus() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.unavail
}

// cancelBody releases the per-request context when the body is closed and
// reports a read failure after the response headers as a network error.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	obs    *observingTransport
}

func (b *cancelBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if limit := b.obs.limit; limit > 0 && b.obs.read.Add(int64(n)) > limit {
		b.obs.mu.Lock()
		b.obs.over = true
		b.obs.mu.Unlock()
		// The bytes of this read are dropped, so no reader decodes past
		// the limit.
		return 0, errResponseTooLarge
	}
	if err != nil && !errors.Is(err, io.EOF) {
		b.obs.recordNetworkError(err)
	}
	return n, err
}

// errResponseTooLarge stops the read of a session's responses past the
// transport's limit.
var errResponseTooLarge = errors.New("the server's responses passed the call's byte limit")

// restart forgets the bytes read and the statuses seen so far, so that the
// later requests of the session count alone.
func (t *observingTransport) restart() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.read.Store(0)
	t.over, t.authz, t.redir, t.unavail, t.limited, t.netFail = false, 0, 0, 0, nil, nil
	t.scope, t.scoped, t.status = "", false, 0
}

func (t *observingTransport) overLimit() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.over
}

func (b *cancelBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}
