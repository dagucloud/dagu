// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package llm

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/netutil"
)

const (
	// statusOverloaded indicates provider overload.
	statusOverloaded  = 529
	maxErrorBodyBytes = 64 * 1024
)

// HTTPClient sends model requests over HTTP. Each Do sends once; Retry
// decides whether a request is sent again.
// Uses plain net/http instead of resty to ensure response bodies are
// properly closed (resty + SetDoNotParseResponse leaks FDs).
type HTTPClient struct {
	client      *http.Client
	missingKey  error
	keyOptional bool
}

// NewHTTPClient creates a new HTTP client with the given configuration.
// Each client gets its own http.Transport to avoid sharing connection state
// across unrelated providers.
func NewHTTPClient(cfg Config) *HTTPClient {
	transport := cfg.Transport
	if transport == nil {
		transport = newTransport()
	}

	if !cfg.DisableTimeouts {
		transport = timeoutTransport{base: transport}
	}

	return &HTTPClient{
		client:      &http.Client{Transport: transport},
		missingKey:  cfg.MissingKey,
		keyOptional: cfg.KeyOptional,
	}
}

// newTransport returns the connection pool of one client.
func newTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		MaxConnsPerHost:       50,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
}

// The timeouts of each request, unless Config.DisableTimeouts (Spec 059).
const (
	// answerTimeout bounds the wait for the start of the answer.
	answerTimeout = 10 * time.Minute
	// idleTimeout bounds a pause in which no data of the answer comes.
	idleTimeout = 5 * time.Minute
	// totalTimeout bounds the whole request, with the read of its answer.
	totalTimeout = time.Hour
)

// The errors of a request that ran into one of the timeouts.
var (
	errAnswerTimeout = &timeoutError{limit: "the answer did not start within 10 minutes"}
	errIdleTimeout   = &timeoutError{limit: "no data came for 5 minutes"}
	errTotalTimeout  = &timeoutError{limit: "the request took more than 1 hour"}
)

// timeoutError ends a request that ran into a timeout of the client. It wraps
// ErrTimeout: the provider may have processed the request, so Retry sends it
// at most once more.
type timeoutError struct{ limit string }

func (e *timeoutError) Error() string { return ErrTimeout.Error() + ": " + e.limit }
func (e *timeoutError) Unwrap() error { return ErrTimeout }

// timeoutTransport ends a round trip of base that runs into a timeout, with
// the timeoutError that names it.
type timeoutTransport struct{ base http.RoundTripper }

func (t timeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(req.Context())
	total := time.AfterFunc(totalTimeout, func() { cancel(errTotalTimeout) })
	answer := time.AfterFunc(answerTimeout, func() { cancel(errAnswerTimeout) })
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	answer.Stop()
	if err != nil {
		err = timedOut(ctx, err)
		total.Stop()
		cancel(nil)
		return nil, err
	}
	idle := time.AfterFunc(idleTimeout, func() { cancel(errIdleTimeout) })
	idle.Stop()
	resp.Body = &timeoutBody{ReadCloser: resp.Body, ctx: ctx, cancel: cancel, idle: idle, total: total}
	return resp, nil
}

// timeoutBody is the body of an answer under the timeouts. The idle timer
// runs only while a read waits for the provider, so the time that the reader
// spends between reads is no pause. Close ends the round trip.
type timeoutBody struct {
	io.ReadCloser
	ctx         context.Context
	cancel      context.CancelCauseFunc
	idle, total *time.Timer
}

func (b *timeoutBody) Read(p []byte) (int, error) {
	b.idle.Reset(idleTimeout)
	n, err := b.ReadCloser.Read(p)
	b.idle.Stop()
	if err != nil && !errors.Is(err, io.EOF) {
		err = timedOut(b.ctx, err)
	}
	return n, err
}

// Close ends the round trip after the body is closed: the close of an HTTP/2
// stream can wait for its end, which the timeouts still bound, and HTTP/1 can
// drain the rest of the body to keep the connection.
func (b *timeoutBody) Close() error {
	err := b.ReadCloser.Close()
	b.idle.Stop()
	b.total.Stop()
	b.cancel(nil)
	return err
}

// timedOut returns the timeoutError that ended ctx, or else err.
func timedOut(ctx context.Context, err error) error {
	if cause, ok := errors.AsType[*timeoutError](context.Cause(ctx)); ok {
		return cause
	}
	return err
}

// Do sends an HTTP POST request once and returns the body of a successful
// answer for streaming. A failure records for Retry whether the provider
// can have processed the request and how long it asked to wait.
func (c *HTTPClient) Do(ctx context.Context, url string, body []byte, headers map[string]string) (io.ReadCloser, error) {
	if c.missingKey != nil && !c.keyOptional {
		return nil, c.missingKey
	}
	// A request whose connection was never made cannot have reached the
	// provider. A transport that reports no connection gives no such fact.
	var dialed, connected atomic.Bool
	trace := &httptrace.ClientTrace{
		GetConn: func(string) { dialed.Store(true) },
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, &sendError{err: err, failure: connectionFailure(err, dialed.Load() && !connected.Load())}
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return answerBody{resp.Body}, nil
	}

	errBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	_ = resp.Body.Close()

	apiErr := NewAPIError("llm", resp.StatusCode, string(errBody))
	failure := answerFailure(resp, apiErr, time.Now())
	if resp.StatusCode == http.StatusUnauthorized && c.missingKey != nil {
		return nil, &sendError{err: fmt.Errorf("%w; %w", apiErr, c.missingKey), failure: failure}
	}
	return nil, &sendError{err: apiErr, failure: failure}
}

// answerBody is the body of an answer that the provider sent once it took
// the request. A read that fails tells Retry that the provider may have
// processed the request, unless its error is ErrNoRetry.
type answerBody struct{ io.ReadCloser }

func (b answerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = &sendError{err: err, failure: connectionFailure(err, false)}
	}
	return n, err
}

// connectionFailure returns what err, a failure of the connection, says
// about sending the request again. unsent reports that the connection was
// never made.
func connectionFailure(err error, unsent bool) failure {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok || errors.Is(err, ErrNoRetry) {
		return failure{kind: failFinal}
	}
	if unsent {
		return failure{kind: failRefused, cause: "no connection"}
	}
	if isTimeout(err) {
		return failure{kind: failProcessed, cause: "timeout"}
	}
	return failure{kind: failProcessed, cause: "connection lost"}
}

// answerFailure returns what resp, an error answer with the body of apiErr,
// says about sending the request again. The x-should-retry header of the
// answer overrides its status, but a spent quota never passes.
func answerFailure(resp *http.Response, apiErr *APIError, now time.Time) failure {
	codes, _, _ := apiErrorDetails(apiErr.Message)
	f := failure{cause: strconv.Itoa(resp.StatusCode)}
	switch {
	case resp.StatusCode == http.StatusGatewayTimeout,
		slices.Contains(codes, timeoutErrorType),
		resp.StatusCode == http.StatusBadGateway && slices.Contains(codes, gatewayErrorType):
		f.kind = failProcessed
	case isRetryableStatusCode(resp.StatusCode):
		f.kind = failRefused
	}
	switch strings.TrimSpace(resp.Header.Get("X-Should-Retry")) {
	case "false":
		f.kind = failFinal
	case "true":
		if f.kind == failFinal {
			f.kind = failRefused
		}
	}
	if slices.ContainsFunc(codes, isQuotaCode) {
		f.kind = failFinal
	}
	if at, ok := netutil.RetryAt(resp.Header.Get("Retry-After"), now); ok {
		f.after, f.asked = max(at.Sub(now), 0), true
	}
	return f
}
