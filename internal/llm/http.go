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
	untimed     bool
}

// NewHTTPClient creates a new HTTP client with the given configuration.
// Each client gets its own http.Transport to avoid sharing connection state
// across unrelated providers.
func NewHTTPClient(cfg Config) *HTTPClient {
	transport := cfg.Transport
	if transport == nil {
		transport = newTransport()
	}

	return &HTTPClient{
		client:      &http.Client{Transport: transport},
		missingKey:  cfg.MissingKey,
		keyOptional: cfg.KeyOptional,
		untimed:     cfg.DisableTimeouts,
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
		// A model can think for many minutes before it sends a byte, so
		// silence does not end a request. A ping on a silent HTTP/2
		// connection finds one that is dead.
		HTTP2: &http.HTTP2Config{SendPingTimeout: 30 * time.Second},
	}
}

// totalTimeout bounds each request, with the read of its answer, unless
// Config.DisableTimeouts (Spec 059).
const totalTimeout = time.Hour

// errTotalTimeout ends a request that runs into totalTimeout. It wraps
// ErrTimeout: the provider may have processed the request, so Retry sends it
// at most once more.
var errTotalTimeout = fmt.Errorf("%w: the request took more than 1 hour", ErrTimeout)

// timedOut returns errTotalTimeout when it ended ctx, or else err.
func timedOut(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), errTotalTimeout) {
		return errTotalTimeout
	}
	return err
}

// Do sends an HTTP POST request once and returns the body of a successful
// answer for streaming. A failure records for Retry whether the provider
// can have processed the request and how long it asked to wait.
func (c *HTTPClient) Do(ctx context.Context, url string, body []byte, headers map[string]string) (_ io.ReadCloser, err error) {
	if c.missingKey != nil && !c.keyOptional {
		return nil, c.missingKey
	}
	// The deadline also bounds redirects and the read of the answer. The
	// body of a successful answer ends it; a failure here ends it at once.
	cancel := context.CancelFunc(func() {})
	if !c.untimed {
		ctx, cancel = context.WithTimeoutCause(ctx, totalTimeout, errTotalTimeout)
	}
	defer func() {
		if err != nil {
			cancel()
		}
	}()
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
		err = timedOut(ctx, err)
		return nil, &sendError{err: err, failure: connectionFailure(err, dialed.Load() && !connected.Load())}
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return answerBody{ReadCloser: resp.Body, ctx: ctx, cancel: cancel}, nil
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
type answerBody struct {
	io.ReadCloser
	ctx    context.Context
	cancel context.CancelFunc
}

func (b answerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = timedOut(b.ctx, err)
		err = &sendError{err: err, failure: connectionFailure(err, false)}
	}
	return n, err
}

// Close ends the request after the body is closed: the close of an HTTP/2
// stream can wait for its end, which the deadline still bounds, and HTTP/1
// can drain the rest of the body to keep the connection.
func (b answerBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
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
