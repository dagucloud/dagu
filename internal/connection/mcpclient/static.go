// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// A static probe learns one thing from a static mcp connection's server:
// whether it initializes a session and lists its tools. Nothing the server
// returns leaves the probe; a failure is described by Dagu's own words and
// the HTTP status code alone, so no server text can carry a value out.

const (
	// maxProbeResponse bounds the bytes read from each response of a
	// probe. A longer response fails the probe.
	maxProbeResponse = 4 << 20
	// probeRequestTimeout bounds each request of a probe.
	probeRequestTimeout = 30 * time.Second
)

// ProbeCategory is why a static probe failed, in Dagu's own words.
type ProbeCategory string

// The categories of a failed static probe.
const (
	ProbeUnreachable ProbeCategory = "the server could not be reached"
	ProbeTLS         ProbeCategory = "the TLS connection to the server failed"
	ProbeTimeout     ProbeCategory = "the server did not answer in time"
	ProbeHTTPStatus  ProbeCategory = "the server answered with an HTTP error status"
	ProbeRejected    ProbeCategory = "the server rejected the credential"
	ProbeProtocol    ProbeCategory = "the server did not answer as an MCP server"
	ProbeTooLarge    ProbeCategory = "a response of the server was too large"
	ProbeChanged     ProbeCategory = "the connection changed during the probe"
)

// ProbeError is a failed static probe. Its text is its category and the
// HTTP status code, never anything the server or the transport wrote.
type ProbeError struct {
	Category ProbeCategory
	// Status is the HTTP status code that failed the probe, or 0.
	Status int
}

func (e *ProbeError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("%s (HTTP %d)", e.Category, e.Status)
	}
	return string(e.Category)
}

// errProbeStopped refuses a request of a probe that must send no more.
var errProbeStopped = errors.New("the probe sends no more requests")

// ProbeStatic initializes a session with the MCP server of cred and lists
// the first page of its tools, discarding them. It returns nil when both
// succeed, and otherwise a *ProbeError.
//
// It sends cred's values only to cred's resource itself, over HTTP/1.1 on
// a connection closed after each response, follows no redirect, sends
// nothing after a 401, and reads at most 4 MiB of each response. base,
// an *http.Transport, or http.DefaultTransport when nil, sends the
// requests. current, when set, runs before each request; its error stops
// the probe with ProbeChanged.
func ProbeStatic(ctx context.Context, cred connection.StaticCredential, base http.RoundTripper, current func() error) error {
	h1, err := http1Only(base)
	if err != nil {
		return err
	}
	defer h1.CloseIdleConnections()
	t := &probeTransport{cred: &cred, base: h1, current: current}
	transport := &sdk.StreamableClientTransport{
		Endpoint: cred.Resource,
		HTTPClient: &http.Client{
			Transport: t,
			// The redirect response reaches the session, which fails on it.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       probeRequestTimeout,
		},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}
	session, err := NewClient(nil).Connect(ctx, transport, nil)
	if err == nil {
		_, err = session.ListTools(ctx, &sdk.ListToolsParams{})
		_ = session.Close()
	}
	if err != nil {
		return t.failure(ctx)
	}
	return nil
}

// http1Only returns a copy of base, or of http.DefaultTransport when base
// is nil, that speaks HTTP/1.1 alone and closes each connection after its
// response. Go's HTTP/2 client logs header values, paths, and queries with
// verbose logging on, and its HTTP/1.1 client logs the bytes a server sends
// on an idle connection; without HTTP/2 and idle connections it logs none.
func http1Only(base http.RoundTripper) (*http.Transport, error) {
	if base == nil {
		base = http.DefaultTransport
	}
	t, ok := base.(*http.Transport)
	if !ok {
		return nil, errors.New("a static probe needs an *http.Transport")
	}
	t = t.Clone()
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	t.DisableKeepAlives = true
	// A TLS config that offers h2 itself would still agree on HTTP/2.
	if t.TLSClientConfig != nil {
		t.TLSClientConfig = t.TLSClientConfig.Clone()
		t.TLSClientConfig.NextProtos = []string{"http/1.1"}
	}
	return t, nil
}

// probeTransport adds a static connection's values to the requests of one
// probe and records why the probe failed, in Dagu's words.
type probeTransport struct {
	cred    *connection.StaticCredential
	base    http.RoundTripper
	current func() error

	mu sync.Mutex
	// failed is the first failure seen; a 401 among them stops all
	// further requests.
	failed   *ProbeError
	rejected bool
}

func (t *probeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.mayDispatch(req); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	req = req.Clone(req.Context())
	t.cred.SetHeaders(req.Header)
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		t.fail(&ProbeError{Category: classify(err)})
		return nil, err
	}
	// The DELETE that closes a session answers for no step of the probe.
	if req.Method != http.MethodDelete {
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			t.mu.Lock()
			t.rejected = true
			t.mu.Unlock()
			t.fail(&ProbeError{Category: ProbeRejected, Status: resp.StatusCode})
		case resp.StatusCode >= http.StatusMultipleChoices:
			t.fail(&ProbeError{Category: ProbeHTTPStatus, Status: resp.StatusCode})
		}
	}
	resp.Body = &cappedBody{body: resp.Body, left: maxProbeResponse, t: t}
	return resp, nil
}

// mayDispatch reports why req may not carry the values: it goes to another
// URL than the resource, which the session never does; a request already
// got a 401; or the connection changed.
func (t *probeTransport) mayDispatch(req *http.Request) error {
	t.mu.Lock()
	rejected := t.rejected
	t.mu.Unlock()
	switch {
	case req.URL.String() != t.cred.Resource:
		t.fail(&ProbeError{Category: ProbeProtocol})
		return errProbeStopped
	case rejected:
		return errProbeStopped
	case t.current != nil:
		if t.current() != nil {
			t.fail(&ProbeError{Category: ProbeChanged})
			return errProbeStopped
		}
	}
	return nil
}

// fail records e unless an earlier failure was recorded.
func (t *probeTransport) fail(e *ProbeError) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.failed == nil {
		t.failed = e
	}
}

// failure returns why the probe failed: the first failure the transport
// saw, else a timeout when ctx ended, else a protocol error. The session's
// error is not used, since it can quote what the server sent.
func (t *probeTransport) failure(ctx context.Context) error {
	t.mu.Lock()
	failed := t.failed
	t.mu.Unlock()
	switch {
	case failed != nil:
		return failed
	case ctx.Err() != nil:
		return &ProbeError{Category: ProbeTimeout}
	}
	return &ProbeError{Category: ProbeProtocol}
}

// classify returns the category of a transport error.
func classify(err error) ProbeCategory {
	var netErr net.Error
	var recordErr tls.RecordHeaderError
	var verifyErr *tls.CertificateVerificationError
	var alertErr tls.AlertError
	var authorityErr x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var invalidErr x509.CertificateInvalidError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.As(err, &netErr) && netErr.Timeout():
		return ProbeTimeout
	case errors.As(err, &recordErr), errors.As(err, &verifyErr), errors.As(err, &alertErr),
		errors.As(err, &authorityErr), errors.As(err, &hostnameErr), errors.As(err, &invalidErr):
		return ProbeTLS
	}
	return ProbeUnreachable
}

// cappedBody reads at most left bytes of a response body. Reading past
// them fails the probe with ProbeTooLarge.
type cappedBody struct {
	body io.ReadCloser
	left int64
	t    *probeTransport
}

func (b *cappedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		// One byte more tells a body of exactly the bound from a longer one.
		var one [1]byte
		if n, _ := b.body.Read(one[:]); n == 0 {
			return 0, io.EOF
		}
		b.t.fail(&ProbeError{Category: ProbeTooLarge})
		return 0, errProbeStopped
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.body.Read(p)
	b.left -= int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		b.t.fail(&ProbeError{Category: classify(err)})
	}
	return n, err
}

func (b *cappedBody) Close() error {
	return b.body.Close()
}
