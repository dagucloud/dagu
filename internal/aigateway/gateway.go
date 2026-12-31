// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
)

// KeySource gives the gateway the key of a model connection, with the base
// URLs and auth forms saved with it. *broker.Broker implements it.
type KeySource interface {
	ModelKey(ctx context.Context, conn *connection.Connection) (broker.ModelKey, error)
	// ModelKeyRejected reports that the provider rejected the key of
	// generation.
	ModelKeyRejected(ctx context.Context, conn *connection.Connection, generation int64) error
}

var _ KeySource = (*broker.Broker)(nil)

// Subject is the run and the step that make a request. The local mode takes
// them from the step that runs in the process.
type Subject struct {
	RunID      string
	DAGName    string
	StepName   string
	WorkerID   string
	AttemptKey string
}

// Request is one HTTP request of a client, after the identity checks.
type Request struct {
	Subject
	// Connection is the model connection that the step names.
	Connection *connection.Connection
	// Protocol is the protocol that the step chose for the connection.
	Protocol connection.Protocol
	Method   string
	// Path and RawQuery are the path and the query that the client sent.
	Path          string
	RawQuery      string
	Header        http.Header
	ContentLength int64 // -1 when unknown
	Body          io.Reader
	// CancelReason, when set, gives the reason that the audit line of a
	// canceled call records, or "" for a client that went away.
	CancelReason func() Reason
	// Admit, when set, takes the whole body once the gateway has accepted
	// it, before the call to the provider. A failure refuses the request.
	Admit func(body []byte) *Failure
}

// ResponseSink receives the response. The gateway calls Head once, then Write for
// each chunk. A call returns when the context ends. An error of a call means
// that the client is gone.
type ResponseSink interface {
	Head(ctx context.Context, status int, header http.Header) error
	Write(ctx context.Context, chunk []byte) error
}

// auditRecord is the content of the audit line of one request. It never holds a
// key, a header value, a body or a model name.
type auditRecord struct {
	RunID         string
	DAGName       string
	StepName      string
	WorkerID      string
	Connection    string
	Namespace     string
	Method        string
	Route         string
	Status        int
	Reason        Reason
	RequestBytes  int64
	ResponseBytes int64
	DurationMs    int64
	// FirstByteMs is the time from the start of the request to the first byte of the
	// response that the sink took. It is 0 when no byte went to the sink. Next to
	// DurationMs it shows if the response streams: a stream has a first byte long
	// before its end.
	FirstByteMs int64
	// started is the time of the start of the request.
	started time.Time
}

// auditFunc receives each audit record. The log line of the gateway is always
// written, whatever the function does.
type auditFunc func(ctx context.Context, record auditRecord)

// Config configures a Gateway.
type Config struct {
	Keys KeySource
	// Limits are the limits of the gateway. The zero value takes the defaults
	// of Spec 094.
	Limits Limits
	// Streams counts the open streams that Limits bound. Gateways that share
	// one share its limits; nil gives the gateway a count of its own.
	Streams *Streams
}

// Gateway checks a request, adds the key, calls the provider and streams the
// response.
type Gateway struct {
	keys    KeySource
	limits  Limits
	client  *http.Client
	audit   auditFunc
	streams *streamCounter
}

// New creates a Gateway.
func New(cfg Config) (*Gateway, error) {
	if cfg.Keys == nil {
		return nil, errors.New("model gateway: the key source cannot be nil")
	}
	limits := cfg.Limits
	if limits == (Limits{}) {
		limits = defaultLimits()
	}
	streams := cfg.Streams
	if streams == nil {
		streams = NewStreams(limits)
	}
	return &Gateway{
		keys:    cfg.Keys,
		limits:  limits,
		client:  newUpstreamClient(newTransport(limits)),
		streams: streams.counter,
	}, nil
}

// Limits returns the limits of the gateway.
func (g *Gateway) Limits() Limits {
	return g.limits
}

// AuditRefusal writes the audit line of a request that a check before Do
// refused, such as an identity check of the relay. Only the fields of
// subject and namespace that the check read are set.
func (g *Gateway) AuditRefusal(ctx context.Context, subject Subject, conn, namespace, method string, failure *Failure) {
	g.writeAudit(ctx, auditRecord{
		RunID: subject.RunID, DAGName: subject.DAGName, StepName: subject.StepName, WorkerID: subject.WorkerID,
		Connection: conn, Namespace: namespace, Method: method,
		Status: failure.Reason.Status(), Reason: failure.Reason,
	})
}

// newUpstreamClient wraps a transport in the client of the calls to the provider.
// A redirect never leaves the host of the base URL: the client does not follow
// it, and the caller reports an error.
func newUpstreamClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// newTransport builds the transport of the calls to the provider: TLS
// verification on, no compression, and no proxy.
func newTransport(limits Limits) *http.Transport {
	dialer := &net.Dialer{Timeout: limits.ConnectTimeout, KeepAlive: 30 * time.Second}
	return &http.Transport{
		// An explicit nil: the transport never reads HTTP_PROXY or NO_PROXY.
		Proxy:               nil,
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: limits.ConnectTimeout,
		DisableCompression:  true,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
		// A model can think for many minutes before it sends a byte, so
		// silence does not end a call. A ping on a silent HTTP/2
		// connection finds one that is dead.
		HTTP2: &http.HTTP2Config{SendPingTimeout: 30 * time.Second},
	}
}

// Do carries one request to the provider. The caller made the identity checks.
// Do reads the key again for each request, so a new key applies to the next
// request. It returns the reason that the provider's answer gives the attempt,
// or "" for an answer that gives none, and nil when the whole answer went to
// the sink. It returns a failure otherwise. A failure after the call of Head
// means that the answer is cut.
func (g *Gateway) Do(ctx context.Context, req Request, sink ResponseSink) (answer Reason, failure *Failure) {
	start := time.Now()
	record := auditRecord{
		RunID: req.RunID, DAGName: req.DAGName, StepName: req.StepName, WorkerID: req.WorkerID,
		Connection: req.Connection.Name, Namespace: req.Connection.Workspace, Method: req.Method, started: start,
	}
	defer func() {
		record.DurationMs = time.Since(start).Milliseconds()
		if failure != nil {
			record.Reason = failure.Reason
			if failure.Reason == ReasonCanceled && req.CancelReason != nil {
				if reason := req.CancelReason(); reason != "" {
					record.Reason = reason
				}
			}
			if record.Status == 0 {
				record.Status = record.Reason.Status()
			}
		}
		g.writeAudit(ctx, record)
	}()

	route, failure := allow(req.Protocol, req.Method, req.Path, req.RawQuery)
	if failure != nil {
		return "", failure
	}
	record.Route = route.Name
	header, headerBytes, failure := filterRequestHeaders(req.Header)
	if failure != nil {
		return "", failure
	}
	if headerBytes > int(g.limits.MaxHeaderBytes) {
		return "", Fail(ReasonRequestTooLarge, "the request headers have more than %d bytes", g.limits.MaxHeaderBytes)
	}
	if req.ContentLength > g.limits.MaxRequestBytes {
		return "", Fail(ReasonRequestTooLarge, "the request body has more than %d bytes", g.limits.MaxRequestBytes)
	}

	release, failure := g.streams.acquire(req.AttemptKey)
	if failure != nil {
		return "", failure
	}
	defer release()

	// The total timeout includes the read of the body.
	callCtx, cancel := context.WithTimeout(ctx, g.limits.TotalTimeout)
	defer cancel()

	// The whole body is read before the call, so the call has a content-length.
	body, failure := g.readBody(ctx, callCtx, req.Body, req.ContentLength)
	if failure != nil {
		return "", failure
	}
	record.RequestBytes = int64(len(body))
	if route.Name == routeResponses {
		if failure := checkBackground(body); failure != nil {
			return "", failure
		}
	}
	if req.Method == http.MethodPost && req.Connection.Model != nil {
		if failure := checkModels(req.Connection.Name, req.Connection.Model.AllowedModels, route, body); failure != nil {
			return "", failure
		}
	}
	if req.Admit != nil {
		if failure := req.Admit(body); failure != nil {
			return "", failure
		}
	}

	key, err := g.keys.ModelKey(callCtx, req.Connection)
	if err != nil {
		return "", failureOf(err)
	}
	endpoint, ok := key.Credential.Endpoints[req.Protocol]
	if !ok {
		return "", Fail(ReasonProtocolMismatch, "connection %q does not serve %s", req.Connection.Name, req.Protocol)
	}
	httpReq, failure := buildUpstreamRequest(callCtx, endpoint, route, req.Method, header, body, key.Credential.Key)
	if failure != nil {
		return "", failure
	}

	// Gemini rejects a key with a 400 whose body names the cause.
	var errorAnswer *prefixWriter
	if req.Protocol == connection.ProtocolGeminiGenerateContent {
		errorAnswer = &prefixWriter{limit: maxGeminiErrorBytes}
	}
	failure = g.roundTrip(ctx, callCtx, httpReq, newMasker(maskedSecrets(key.Credential)), sink, &record, errorAnswer)
	switch {
	case record.Status == http.StatusUnauthorized, errorAnswer != nil && geminiKeyInvalid(errorAnswer.buf):
		// A late 401 to a rotated key changes nothing: the broker compares the
		// generation that the request read.
		if err := g.keys.ModelKeyRejected(context.WithoutCancel(ctx), req.Connection, key.Generation); err != nil {
			logger.Warn(ctx, "Model gateway: the rejected key was not recorded", tag.Error(err))
		}
		answer = ReasonKeyRejected
	case record.Status == http.StatusNotFound && namesModel(route, body):
		answer = ReasonModelUnknown
	case record.Status == http.StatusTooManyRequests:
		answer = ReasonRateLimited
	case record.Status >= http.StatusBadRequest:
		answer = ReasonProviderError
	}
	return answer, failure
}

// maskedSecrets returns what masking hides in an answer: the key, and the
// path of each base URL and of the models URL past its origin, which can hold
// a secret (Spec 093, "Binding"), as stored and decoded. A path that a preset
// publishes as its default is public, so it stays. A path is masked with its
// leading slash, and also without it when it has more than one segment: a
// single segment alone can be a common word of an answer.
func maskedSecrets(cred connection.ModelCredential) []string {
	secrets := []string{cred.Key}
	for _, escaped := range privatePaths(cred) {
		spellings := []string{escaped}
		// Paths compare without their outer slashes, which can be escaped.
		if decoded, err := url.PathUnescape(escaped); err == nil {
			if decoded = strings.Trim(decoded, "/"); decoded != escaped {
				spellings = append(spellings, decoded)
			}
		}
		for _, path := range spellings {
			secrets = append(secrets, "/"+path)
			if strings.Contains(escaped, "/") {
				secrets = append(secrets, path)
			}
		}
	}
	return secrets
}

// roundTrip sends the call to the upstream and streams its response to the
// sink, with each secret of masker masked in its headers and body. It does not
// follow a redirect, and it takes no encoded answer, since masking reads the
// bytes as sent: either is an upstream_error. It sets the status and the
// number of response bytes in the audit record. With errorAnswer, it also
// writes there the masked body of an answer with an error status.
func (g *Gateway) roundTrip(ctx, callCtx context.Context, httpReq *http.Request, masker *masker, sink ResponseSink, record *auditRecord, errorAnswer *prefixWriter) *Failure {
	origin := httpReq.URL.Scheme + "://" + httpReq.URL.Host
	resp, err := g.client.Do(httpReq)
	if err != nil {
		return g.classify(ctx, callCtx, origin, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return Fail(ReasonUpstreamError, "the provider answered with the redirect status %d, which the gateway does not follow", resp.StatusCode)
	}
	// A refused body still gives the attempt the reason of its status, such
	// as the key_rejected of a compressed 401.
	record.Status = resp.StatusCode
	if encoded(resp.Header) {
		return Fail(ReasonUpstreamError, "the provider answered with a content encoding other than identity, which the gateway does not take")
	}
	header := masker.maskHeader(filterResponseHeaders(resp.Header))
	if err := sink.Head(callCtx, resp.StatusCode, header); err != nil {
		return g.classify(ctx, callCtx, origin, err)
	}

	body := maskBody(resp.Body, masker)
	if errorAnswer != nil && resp.StatusCode >= http.StatusBadRequest {
		body = io.TeeReader(body, errorAnswer)
	}
	total, failure := g.copyResponse(ctx, callCtx, origin, body, &firstByteSink{ResponseSink: sink, record: record})
	record.ResponseBytes = total
	return failure
}

// encoded reports whether any content-encoding of header, on any of its
// lines, is not identity.
func encoded(header http.Header) bool {
	for _, value := range header.Values("Content-Encoding") {
		for coding := range strings.SplitSeq(value, ",") {
			if coding = strings.TrimSpace(coding); coding != "" && !strings.EqualFold(coding, "identity") {
				return true
			}
		}
	}
	return false
}

// firstByteSink notes in the audit record the time of the first chunk that the
// wrapped sink took.
type firstByteSink struct {
	ResponseSink
	record *auditRecord
	seen   bool
}

func (s *firstByteSink) Write(ctx context.Context, chunk []byte) error {
	err := s.ResponseSink.Write(ctx, chunk)
	if err == nil && !s.seen && len(chunk) > 0 {
		s.seen = true
		s.record.FirstByteMs = time.Since(s.record.started).Milliseconds()
	}
	return err
}

// errSinkIdle ends a write of copyResponse that the sink does not take within
// the idle timeout.
var errSinkIdle = errors.New("the client took no byte of the answer")

// copyResponse reads the body of the provider in chunks and gives each chunk to
// the sink at once. A chunk that the sink does not take within the idle timeout
// ends the call; a provider that is silent does not. It returns the number of
// bytes that the sink took.
func (g *Gateway) copyResponse(ctx, callCtx context.Context, origin string, body io.Reader, sink ResponseSink) (int64, *Failure) {
	buf := make([]byte, chunkBytes)
	var total int64
	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			if total+int64(n) > g.limits.MaxResponseBytes {
				return total, Fail(ReasonResponseTooLarge, "the response has more than %d bytes", g.limits.MaxResponseBytes)
			}
			writeCtx, cancel := context.WithTimeoutCause(callCtx, g.limits.IdleTimeout, errSinkIdle)
			err := sink.Write(writeCtx, buf[:n])
			cancel()
			if err != nil {
				if errors.Is(context.Cause(writeCtx), errSinkIdle) {
					return total, Fail(ReasonUpstreamTimeout, "%s for %s", errSinkIdle, g.limits.IdleTimeout)
				}
				return total, g.classify(ctx, callCtx, origin, err)
			}
			total += int64(n)
		}
		if readErr == io.EOF {
			return total, nil
		}
		if readErr != nil {
			return total, g.classify(ctx, callCtx, origin, readErr)
		}
	}
}

// classify maps an error of the call to origin to a failure. A parent context
// that ended means that the client or the attempt ended the call.
func (g *Gateway) classify(parent, call context.Context, origin string, err error) *Failure {
	switch {
	case parent.Err() != nil:
		return Fail(ReasonCanceled, "the request was canceled")
	case errors.Is(call.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return Fail(ReasonUpstreamTimeout, "the request took more than %s", g.limits.TotalTimeout)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return Fail(ReasonUpstreamTimeout, "the call to the provider timed out")
	}
	// The error names the request URL, whose path can hold a secret, so the
	// log and the client get only the origin and a fixed cause.
	cause := upstreamCause(err)
	logger.Warn(parent, "Model gateway: the call to the upstream failed",
		slog.String("reason", string(ReasonUpstreamError)), slog.String("origin", origin), slog.String("cause", cause))
	return Fail(ReasonUpstreamError, "%s", cause)
}

// upstreamCause returns the fixed text of an error of the call to the upstream.
func upstreamCause(err error) string {
	switch {
	case errors.Is(err, errConnRefused):
		return "the upstream refused the connection"
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return "the host name of the upstream does not resolve"
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return "the TLS certificate of the upstream is not valid"
	}
	return "the call to the upstream failed"
}

// readBody reads the whole request body within the total timeout of the call.
// A body that moves no byte for the idle timeout gives upstream_timeout, and a
// body of more than max_request_bytes gives request_too_large. When it returns
// early, the read goes on in the background until the body source ends; it
// writes to no shared state. A declared length sizes the buffer once, so the
// body is held once, and a body with more bytes than it declared is refused.
func (g *Gateway) readBody(parent, call context.Context, r io.Reader, declared int64) ([]byte, *Failure) {
	if r == nil {
		return nil, nil
	}
	limit := g.limits.MaxRequestBytes
	if declared >= 0 && declared < limit {
		limit = declared
	}
	type result struct {
		data []byte
		err  error
	}
	// lastMove is when the body last moved a byte, in Unix nanoseconds.
	var lastMove atomic.Int64
	lastMove.Store(time.Now().UnixNano())
	done := make(chan result, 1)
	go func() {
		var buf bytes.Buffer
		if declared >= 0 {
			buf.Grow(int(limit) + 1) //nolint:gosec // at most max_request_bytes
		}
		limited := io.LimitReader(r, limit+1)
		chunk := make([]byte, chunkBytes)
		for {
			n, err := limited.Read(chunk)
			if n > 0 {
				buf.Write(chunk[:n])
				lastMove.Store(time.Now().UnixNano())
			}
			if errors.Is(err, io.EOF) {
				done <- result{data: buf.Bytes()}
				return
			}
			if err != nil {
				done <- result{err: err}
				return
			}
		}
	}()
	idle := time.NewTimer(g.limits.IdleTimeout)
	defer idle.Stop()
	for {
		select {
		case res := <-done:
			if res.err != nil {
				if call.Err() != nil {
					return nil, g.classify(parent, call, "", call.Err())
				}
				return nil, Fail(ReasonRelayUnavailable, "the request body could not be read: %s", res.err.Error())
			}
			if int64(len(res.data)) > limit {
				if limit < g.limits.MaxRequestBytes {
					return nil, Fail(ReasonRequestTooLarge, "the request body has more than the %d bytes that it declared", limit)
				}
				return nil, Fail(ReasonRequestTooLarge, "the request body has more than %d bytes", limit)
			}
			return res.data, nil
		case <-idle.C:
			// The timer measures from the last byte that moved, so a byte just
			// before the deadline extends it.
			if left := g.limits.IdleTimeout - time.Since(time.Unix(0, lastMove.Load())); left > 0 {
				idle.Reset(left)
				continue
			}
			return nil, Fail(ReasonUpstreamTimeout, "no byte of the request body came for %s", g.limits.IdleTimeout)
		case <-call.Done():
			return nil, g.classify(parent, call, "", call.Err())
		}
	}
}

// buildUpstreamRequest builds the call from the base URL of the protocol, the
// route and the headers of the allowed list. It sets the credential in the
// form of the protocol's auth, and removes each credential of the client.
func buildUpstreamRequest(ctx context.Context, endpoint connection.ModelEndpoint, route allowedRoute, method string, header http.Header, body []byte, key string) (*http.Request, *Failure) {
	target, err := url.Parse(endpoint.BaseURL)
	if err != nil || target.Host == "" {
		return nil, Fail(ReasonConnectionUnavailable, "the base URL of the connection is not valid")
	}
	// The escaped path keeps an escaped separator, such as %2F, as stored.
	target.RawPath = upstreamPath(target.EscapedPath(), route.Path)
	target.Path = upstreamPath(target.Path, route.Path)
	target.RawQuery = route.Query
	var reader io.Reader
	if method != http.MethodGet && method != http.MethodHead {
		reader = bytes.NewReader(body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return nil, Fail(ReasonUpstreamError, "the call to the provider cannot be built")
	}
	httpReq.Header = header.Clone()
	httpReq.Header.Set("Accept-Encoding", "identity")
	setCredential(httpReq.Header, endpoint.Auth, key)
	return httpReq, nil
}

// setCredential sets key in the header of auth. A connection with no key
// sends no credential.
func setCredential(header http.Header, auth connection.Auth, key string) {
	if key == "" {
		return
	}
	switch auth {
	case connection.AuthXAPIKey:
		header.Set("X-Api-Key", key)
	case connection.AuthXGoogAPIKey:
		header.Set("X-Goog-Api-Key", key)
	case connection.AuthBearer:
		header.Set("Authorization", "Bearer "+key)
	}
}

// auditMethods are the methods that an audit line names. A client of the
// relay sends any token as its method, so another one is "other".
var auditMethods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
	http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace,
}

// writeAudit writes the audit line of a request. The line has the fields of Spec
// 094, "Audit", and never a key.
func (g *Gateway) writeAudit(ctx context.Context, r auditRecord) {
	if r.Method != "" && !slices.Contains(auditMethods, r.Method) {
		r.Method = "other"
	}
	attrs := []slog.Attr{slog.String("action", "model_relay_request")}
	// Spec 094, "Audit": a text field with no value is absent. The numbers
	// are always present.
	for _, field := range [...]struct{ key, value string }{
		{"run_id", r.RunID},
		{"dag", r.DAGName},
		{"step", r.StepName},
		{"worker_id", r.WorkerID},
		{"connection", r.Connection},
		// The key keeps the name that Spec 094 and earlier releases log, which
		// names a workspace while namespaces are off.
		{"project", r.Namespace},
		{"method", r.Method},
		{"route", r.Route},
		{"reason", string(r.Reason)},
	} {
		if field.value != "" {
			attrs = append(attrs, slog.String(field.key, field.value))
		}
	}
	attrs = append(attrs,
		slog.Int("status", r.Status),
		slog.Int64("request_bytes", r.RequestBytes),
		slog.Int64("response_bytes", r.ResponseBytes),
		slog.Int64("first_byte_ms", r.FirstByteMs),
		slog.Int64("duration_ms", r.DurationMs),
	)
	logger.Info(ctx, "model relay request", attrs...)
	if g.audit != nil {
		g.audit(ctx, r)
	}
}
