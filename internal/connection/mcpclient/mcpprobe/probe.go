// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package mcpprobe checks whether an MCP server answers a static mcp
// connection's credential (Spec 095 Connection Status), and lists its
// tools for the connection's catalog (Spec 107 Tool Catalog). A probe
// sends at most three requests of the streamable HTTP transport, and a
// listing one more tools/list per page, each on its own HTTP/1.1
// connection to the stored URL:
//
//	initialize -> notifications/initialized -> tools/list [-> tools/list ...]
//	     '-- any failure, a 401 included, ends the probe or listing here
//
// It trusts nothing that the server returns. It follows no redirect,
// reads every response through a cap, takes from a response only the one
// JSON-RPC answer it waits for, and answers no server request. Its result
// is an Outcome and at most an HTTP status code: no server text, and no
// error text of the standard library, which quotes the URL, leaves the
// package.
package mcpprobe

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

const (
	// protocolVersion is the newest MCP version that opens a session with
	// initialize; later versions discover the server without one.
	protocolVersion = "2025-11-25"
	// maxBodyBytes caps each response body.
	maxBodyBytes = 256 << 10
	// maxHeaderBytes caps the status line and headers of one response.
	maxHeaderBytes = 32 << 10
	// requestTimeout bounds one request, from the dial to the last byte
	// read.
	requestTimeout = 10 * time.Second
	// probeTimeout bounds a whole probe.
	probeTimeout = 20 * time.Second
	// listBodyBytes and listRequestTimeout bound each response of a
	// listing, server-sent events included, before it is decoded.
	listBodyBytes      = 8 << 20
	listRequestTimeout = 30 * time.Second
	// maxListPages bounds the pages of one listing, so a server that pages
	// without end cannot hold it.
	maxListPages = 1000
)

// Request bodies and JSON-RPC IDs. The IDs are compared as raw JSON.
const (
	initializeID = "1"
	toolsListID  = "2"
	initialized  = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	toolsList    = `{"jsonrpc":"2.0","id":` + toolsListID + `,"method":"tools/list"}`
)

// Header names of the transport.
const (
	headerSessionID       = "Mcp-Session-Id"
	headerProtocolVersion = "Mcp-Protocol-Version"
	userAgent             = "dagu"
)

// supportedVersions are the versions a server may answer initialize with.
var supportedVersions = []string{protocolVersion, "2025-06-18", "2025-03-26", "2024-11-05"}

// ErrAddressRefused is the error, or wraps it, that a dial of WithDial
// returns to refuse the address of a server. A probe or a listing then ends
// as AddressRefused, and a request of Transport fails with an error that
// wraps it.
var ErrAddressRefused = errors.New("the server's address is refused")

var (
	// errTooLarge ends a read past a cap.
	errTooLarge = errors.New("response too large")
	// errDial and errTLS mark the failures of a dial, without the
	// address, which the standard library's errors quote.
	errDial = errors.New("dial failed")
	errTLS  = errors.New("TLS handshake failed")
)

// Outcome is how a probe ended.
type Outcome int

const (
	// OK: the server listed its tools.
	OK Outcome = iota
	Unreachable
	TLSFailure
	Timeout
	Redirect
	// HTTPStatus: the server answered with a status other than the one
	// the transport allows, a 3xx, or a 401. Result.Status holds it.
	HTTPStatus
	// Rejected: the server answered 401.
	Rejected
	// NotMCP: the server broke the protocol.
	NotMCP
	// TooLarge: an answer was over its cap, or a listing over its pages.
	TooLarge
	// InsufficientScope: the server answered 403 with a Bearer challenge
	// whose error is insufficient_scope. Result.Scope holds its scope.
	InsufficientScope
	// AddressRefused: the dial of WithDial refused the server's address.
	AddressRefused
)

// reasons are the texts of the outcomes but HTTPStatus.
var reasons = map[Outcome]string{
	Unreachable:       "the server could not be reached",
	TLSFailure:        "the TLS handshake with the server failed",
	Timeout:           "the server did not answer in time",
	Redirect:          "the server answered with a redirect, which is not followed",
	Rejected:          "the server rejected the credential (401)",
	NotMCP:            "the server did not answer as an MCP server",
	TooLarge:          "the server's answer was too large",
	InsufficientScope: "the server answered HTTP 403 with insufficient_scope",
	AddressRefused:    "the server's address is one that this process does not dial",
}

// Result is the result of a probe. It holds nothing the server chose but
// a status code and the scope of an insufficient_scope challenge, which a
// caller removes its stored values from before showing it.
type Result struct {
	Outcome Outcome
	// Status is the HTTP status of HTTPStatus, or 0.
	Status int
	// Scope is the scope of InsufficientScope, or empty.
	Scope string
}

// Reason returns what the result says about the server, or "" for OK.
func (r Result) Reason() string {
	if r.Outcome == HTTPStatus {
		return "the server answered HTTP " + strconv.Itoa(r.Status)
	}
	return reasons[r.Outcome]
}

// Client probes MCP servers.
type Client struct {
	roots *x509.CertPool
	// The fields below replace the defaults in tests.
	dial               func(ctx context.Context, network, addr string) (net.Conn, error)
	requestTimeout     time.Duration
	probeTimeout       time.Duration
	listRequestTimeout time.Duration
	// plainHTTP lets the client send to an http URL too.
	plainHTTP bool
}

// New returns a client that verifies servers with roots, or with the
// system's roots when roots is nil, as Dagu's other MCP requests do. It
// connects directly, without a proxy: net/http does the TLS of a proxied
// request itself, below which the probe could not hold back bytes that a
// server sends before the request (see gatedConn).
func New(roots *x509.CertPool) *Client {
	return &Client{
		roots:              roots,
		dial:               (&net.Dialer{}).DialContext,
		requestTimeout:     requestTimeout,
		probeTimeout:       probeTimeout,
		listRequestTimeout: listRequestTimeout,
	}
}

// WithDial returns a copy of c that opens each connection to a server with
// dial, such as one that refuses some addresses.
func (c *Client) WithDial(dial func(ctx context.Context, network, addr string) (net.Conn, error)) *Client {
	out := *c
	out.dial = dial
	return &out
}

// WithPlainHTTP returns a copy of c that also sends to an http URL,
// unencrypted, as an inline entry of mcp_servers may name one (Spec 090
// "MCP servers"). A static connection's resource is always HTTPS.
func (c *Client) WithPlainHTTP() *Client {
	out := *c
	out.plainHTTP = true
	return &out
}

// takes reports whether c sends to target.
func (c *Client) takes(target *url.URL) bool {
	return target.Hostname() != "" && (target.Scheme == "https" || c.plainHTTP && target.Scheme == "http")
}

// Probe asks the server at cred.Resource, with cred's values, to list its
// tools. Before each request it calls current, which returns an error
// when the probe must stop; Probe then returns that error, with no
// further request. A nil current never stops it. Every other ending is
// a Result.
func (c *Client) Probe(ctx context.Context, cred connection.StaticCredential, current func(context.Context) error) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, c.probeTimeout)
	defer cancel()
	s, ok := c.open(cred, maxBodyBytes, c.requestTimeout)
	if !ok {
		return Result{Outcome: Unreachable}, nil
	}
	defer s.close()
	return s.run(ctx, current, s.initialize, s.initialized, s.listTools)
}

// List lists the tools of the server at cred.Resource with cred's values,
// as Probe does, and then asks for each further page. It passes the tools
// of each page, as the server wrote each one, to page. Each response is
// read up to 8 MiB and 30 seconds before it is decoded; a larger one, or a
// listing of more than 1,000 pages, ends as TooLarge. ctx bounds the whole
// listing. current is called as Probe calls it, and an error of current
// or page ends the listing and is returned. Every other ending is a
// Result.
func (c *Client) List(ctx context.Context, cred connection.StaticCredential, current func(context.Context) error, page func([]json.RawMessage) error) (Result, error) {
	s, ok := c.open(cred, listBodyBytes, c.listRequestTimeout)
	if !ok {
		return Result{Outcome: Unreachable}, nil
	}
	defer s.close()
	if r, err := s.run(ctx, current, s.initialize, s.initialized); r.Outcome != OK || err != nil {
		return r, err
	}
	cursor := ""
	for n := 1; ; n++ {
		if n > maxListPages {
			return Result{Outcome: TooLarge}, nil
		}
		var tools []json.RawMessage
		var next string
		r, err := s.run(ctx, current, func(ctx context.Context) Result {
			var r Result
			// ID 1 is initialize's.
			tools, next, r = s.listPage(ctx, strconv.Itoa(n+1), cursor)
			return r
		})
		if r.Outcome != OK || err != nil {
			return r, err
		}
		if err := page(tools); err != nil {
			return Result{}, err
		}
		if next == "" {
			return Result{}, nil
		}
		cursor = next
	}
}

// open returns the session of one probe or listing of cred, whose
// responses are read up to bodyLimit bytes and timeout each. It reports
// false for a URL that c does not send to.
func (c *Client) open(cred connection.StaticCredential, bodyLimit int64, timeout time.Duration) (*session, bool) {
	target, err := url.Parse(cred.Resource)
	if err != nil || !c.takes(target) {
		return nil, false
	}
	transport := c.transport(timeout)
	return &session{
		target: target, header: credentialHeader(cred),
		bodyLimit: bodyLimit, requestTimeout: timeout, transport: transport,
		client: &http.Client{
			Transport: transport,
			// A 3xx is answered as Redirect, never followed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, true
}

// run sends steps in order until one fails. Before each it calls current,
// whose error ends the run.
func (s *session) run(ctx context.Context, current func(context.Context) error, steps ...func(context.Context) Result) (Result, error) {
	for _, step := range steps {
		if ctx.Err() != nil {
			return Result{Outcome: Timeout}, nil
		}
		if current != nil {
			if err := current(ctx); err != nil {
				return Result{}, err
			}
		}
		if r := step(ctx); r.Outcome != OK {
			return r, nil
		}
	}
	return Result{}, nil
}

func (s *session) close() { s.transport.CloseIdleConnections() }

// transport returns the HTTP/1.1 transport of one probe or listing: one
// request per connection, no proxy, no compression, and no HTTP/2, also
// not through ALPN. timeout bounds each dial and response header.
func (c *Client) transport(timeout time.Duration) *http.Transport {
	t := &http.Transport{
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return c.dialTLS(ctx, network, addr, timeout)
		},
		DisableKeepAlives:      true,
		DisableCompression:     true,
		ForceAttemptHTTP2:      false,
		TLSNextProto:           map[string]func(string, *tls.Conn) http.RoundTripper{},
		MaxResponseHeaderBytes: maxHeaderBytes,
		ResponseHeaderTimeout:  timeout,
		// TLSHandshakeTimeout does not apply: dialTLS bounds its handshake.
	}
	if c.plainHTTP {
		t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return c.dialPlain(ctx, network, addr, timeout)
		}
	}
	return t
}

// dialPlain dials addr for an http URL. The connection it returns holds
// back reads until the first write, as one of dialTLS does.
func (c *Client) dialPlain(ctx context.Context, network, addr string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := c.dial(ctx, network, addr)
	switch {
	case err == nil:
		return newGatedConn(raw, raw), nil
	case errors.Is(err, ErrAddressRefused):
		return nil, ErrAddressRefused
	case ctx.Err() != nil:
		return nil, context.DeadlineExceeded
	}
	return nil, errDial
}

// dialTLS dials addr and completes a TLS handshake that verifies the
// server as the transport's default configuration does, offering only
// HTTP/1.1. The connection it returns holds back reads until the first
// write.
func (c *Client) dialTLS(ctx context.Context, network, addr string, timeout time.Duration) (net.Conn, error) {
	// The transport detaches a dial from the request's deadline.
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, errDial
	}
	raw, err := c.dial(ctx, network, addr)
	if err != nil {
		if errors.Is(err, ErrAddressRefused) {
			return nil, ErrAddressRefused
		}
		if ctx.Err() != nil {
			return nil, context.DeadlineExceeded
		}
		return nil, errDial
	}
	conn := tls.Client(raw, &tls.Config{
		ServerName: host,
		RootCAs:    c.roots,
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
	})
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		if ctx.Err() != nil {
			return nil, context.DeadlineExceeded
		}
		return nil, errTLS
	}
	return newGatedConn(conn, raw), nil
}

// credentialHeader returns the headers that carry cred's values.
func credentialHeader(cred connection.StaticCredential) http.Header {
	h := http.Header{}
	for name, value := range cred.Headers {
		h.Set(name, value)
	}
	if cred.Token != "" {
		h.Set("Authorization", "Bearer "+cred.Token)
	}
	return h
}

// session is one probe's or listing's requests to one server.
type session struct {
	client    *http.Client
	transport *http.Transport
	target    *url.URL
	header    http.Header
	// bodyLimit and requestTimeout bound each response.
	bodyLimit      int64
	requestTimeout time.Duration
}

func (s *session) initialize(ctx context.Context) Result {
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": json.RawMessage(initializeID), "method": "initialize",
		"params": map[string]any{
			"protocolVersion": protocolVersion,
			// No capability: the probe answers no server request.
			"capabilities": map[string]any{},
			"clientInfo":   map[string]string{"name": "dagu", "version": config.Version},
		},
	})
	if err != nil {
		return Result{Outcome: Unreachable}
	}
	result, header, r := s.send(ctx, body, initializeID)
	if r.Outcome != OK {
		return r
	}
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(result, &res) != nil || !slices.Contains(supportedVersions, res.ProtocolVersion) {
		return Result{Outcome: NotMCP}
	}
	s.header.Set(headerProtocolVersion, res.ProtocolVersion)
	if id := header.Get(headerSessionID); id != "" {
		if !visibleASCII(id) {
			return Result{Outcome: NotMCP}
		}
		s.header.Set(headerSessionID, id)
	}
	return Result{}
}

func (s *session) initialized(ctx context.Context) Result {
	_, _, r := s.send(ctx, []byte(initialized), "")
	return r
}

func (s *session) listTools(ctx context.Context) Result {
	_, _, r := s.listPage(ctx, toolsListID, "")
	return r
}

// listPage asks with id for the page of tools after cursor, or for the
// first page when cursor is empty, and returns its tools and the cursor
// of the next page, which is empty after the last. Each tool has a name.
func (s *session) listPage(ctx context.Context, id, cursor string) ([]json.RawMessage, string, Result) {
	body := []byte(toolsList)
	if id != toolsListID || cursor != "" {
		req := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "method": "tools/list"}
		if cursor != "" {
			req["params"] = map[string]string{"cursor": cursor}
		}
		var err error
		if body, err = json.Marshal(req); err != nil {
			return nil, "", Result{Outcome: Unreachable}
		}
	}
	result, _, r := s.send(ctx, body, id)
	if r.Outcome != OK {
		return nil, "", r
	}
	var res struct {
		Tools      *[]json.RawMessage `json:"tools"`
		NextCursor *string            `json:"nextCursor"`
	}
	if json.Unmarshal(result, &res) != nil || res.Tools == nil {
		return nil, "", Result{Outcome: NotMCP}
	}
	for _, raw := range *res.Tools {
		var tool struct {
			Name *string `json:"name"`
		}
		if json.Unmarshal(raw, &tool) != nil || tool.Name == nil || *tool.Name == "" {
			return nil, "", Result{Outcome: NotMCP}
		}
	}
	next := ""
	if res.NextCursor != nil {
		next = *res.NextCursor
	}
	return *res.Tools, next, Result{}
}

// send posts body. For a request, whose id is not empty, it returns the
// result of the answer with that id and the response's headers; a
// notification needs only a 202, as the transport requires.
func (s *session) send(ctx context.Context, body []byte, id string) (json.RawMessage, http.Header, Result) {
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, nil, Result{Outcome: Unreachable}
	}
	req.Header = s.header.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, nil, failure(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	want := http.StatusOK
	if id == "" {
		want = http.StatusAccepted
	}
	switch code := resp.StatusCode; {
	case code == http.StatusUnauthorized:
		return nil, nil, Result{Outcome: Rejected}
	case code == http.StatusForbidden:
		if scope, ok := ChallengeScope(resp.Header); ok {
			return nil, nil, Result{Outcome: InsufficientScope, Scope: scope}
		}
		return nil, nil, Result{Outcome: HTTPStatus, Status: code}
	case 300 <= code && code < 400:
		return nil, nil, Result{Outcome: Redirect}
	case code < 200 || code >= 300:
		return nil, nil, Result{Outcome: HTTPStatus, Status: code}
	case code != want:
		return nil, nil, Result{Outcome: NotMCP}
	case id == "":
		return nil, nil, Result{}
	}
	capped := &capReader{r: resp.Body, left: s.bodyLimit}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var result json.RawMessage
	var r Result
	switch mediaType {
	case "application/json":
		result, r = readJSON(capped, id)
	case "text/event-stream":
		result, r = readEvents(capped, id)
	default:
		return nil, nil, Result{Outcome: NotMCP}
	}
	if r.Outcome == Unreachable {
		r = failure(ctx, capped.err)
	}
	return result, resp.Header, r
}

// readJSON returns the result of the one JSON-RPC answer that body holds,
// which must answer id.
func readJSON(body *capReader, id string) (json.RawMessage, Result) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, Result{Outcome: Unreachable}
	}
	var msg message
	if json.Unmarshal(data, &msg) != nil || !msg.answers(id) {
		return nil, Result{Outcome: NotMCP}
	}
	return msg.result()
}

// readEvents reads server-sent events until one carries the answer to id,
// then stops. Every other event, a server request included, is ignored.
// An answer counts only while the body has read without an error other
// than its end: an error that came in the same read wins, an overrun of
// the cap included.
func readEvents(body *capReader, id string) (json.RawMessage, Result) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 4<<10), int(body.left)+1)
	scanner.Split(lineSplitter())
	var data bytes.Buffer
	event := ""
	for first := true; scanner.Scan(); first = false {
		line := scanner.Bytes()
		if first {
			line = bytes.TrimPrefix(line, []byte("\xef\xbb\xbf"))
		}
		if len(line) > 0 {
			field, value, _ := bytes.Cut(line, []byte(":"))
			value = bytes.TrimPrefix(value, []byte(" "))
			switch string(field) {
			case "event":
				event = string(value)
			case "data":
				data.Write(value)
				data.WriteByte('\n')
			}
			continue
		}
		// A blank line dispatches the event.
		var msg message
		if (event == "" || event == "message") && json.Unmarshal(data.Bytes(), &msg) == nil && msg.answers(id) {
			// The caller maps the reader's error to the outcome.
			if err := body.err; err != nil && err != io.EOF {
				return nil, Result{Outcome: Unreachable}
			}
			return msg.result()
		}
		data.Reset()
		event = ""
	}
	if scanner.Err() != nil {
		return nil, Result{Outcome: Unreachable}
	}
	// The stream ended without the answer.
	return nil, Result{Outcome: NotMCP}
}

// lineSplitter splits server-sent events at CRLF, LF, or CR. A CR ends
// its line at once, so an event ended by CRs is dispatched without
// waiting for another byte; an LF right after it is skipped with the next
// line, since a split that returns no line makes the scanner read again.
func lineSplitter() bufio.SplitFunc {
	afterCR := false
	return func(data []byte, atEOF bool) (int, []byte, error) {
		skip := 0
		if afterCR && len(data) > 0 && data[0] == '\n' {
			skip = 1
		}
		if i := bytes.IndexAny(data[skip:], "\r\n"); i >= 0 {
			i += skip
			afterCR = data[i] == '\r'
			return i + 1, data[skip:i], nil
		}
		if atEOF && len(data) > skip {
			afterCR = false
			return len(data), data[skip:], nil
		}
		return 0, nil, nil
	}
}

// message is a JSON-RPC message, as far as the probe reads one.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  json.RawMessage `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

// answers reports whether m is a response to the request id.
func (m *message) answers(id string) bool {
	return m.Method == nil && string(m.ID) == id
}

// result returns m's result, which must be an object, and no error.
func (m *message) result() (json.RawMessage, Result) {
	if m.JSONRPC != "2.0" || (m.Error != nil && string(m.Error) != "null") ||
		!bytes.HasPrefix(bytes.TrimSpace(m.Result), []byte("{")) {
		return nil, Result{Outcome: NotMCP}
	}
	return m.Result, Result{}
}

// failure maps an error of a request or of its body to an outcome by its
// type, never by quoting it.
func failure(ctx context.Context, err error) Result {
	var netErr net.Error
	var opErr *net.OpError
	switch {
	case errors.Is(err, errTooLarge),
		// net/http gives this limit no type of its own.
		err != nil && strings.Contains(err.Error(), "server response headers exceeded"):
		return Result{Outcome: TooLarge}
	case errors.Is(err, ErrAddressRefused):
		return Result{Outcome: AddressRefused}
	case errors.Is(err, errTLS):
		return Result{Outcome: TLSFailure}
	case ctx.Err() != nil, errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return Result{Outcome: Timeout}
	case errors.Is(err, errDial), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &opErr):
		return Result{Outcome: Unreachable}
	}
	// A response that net/http could not parse.
	return Result{Outcome: NotMCP}
}

// visibleASCII reports whether s holds only visible ASCII characters, as
// a session ID does.
func visibleASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// gatedConn holds back every read until the first write, or until it is
// closed. net/http's transport reads a new connection at once, and logs
// the bytes it finds there before its request ("Unsolicited response
// received on idle HTTP channel"). Behind the gate, a read starts only
// once the request is being written, after which the transport expects a
// response, so bytes that a server sends early are read as a malformed
// response, which is never logged.
//
// Close closes the dialed socket under the TLS layer, sending no
// close_notify: closing the TLS layer can wait on a peer that does not
// read, and net/http closes the connection to end a request at its
// deadline or cancellation.
type gatedConn struct {
	net.Conn
	raw                  net.Conn
	written, closed      chan struct{}
	writeOnce, closeOnce sync.Once
}

func newGatedConn(conn, raw net.Conn) *gatedConn {
	return &gatedConn{Conn: conn, raw: raw, written: make(chan struct{}), closed: make(chan struct{})}
}

func (c *gatedConn) Read(p []byte) (int, error) {
	select {
	case <-c.written:
	case <-c.closed:
		return 0, net.ErrClosed
	}
	return c.Conn.Read(p)
}

func (c *gatedConn) Write(p []byte) (int, error) {
	c.writeOnce.Do(func() { close(c.written) })
	return c.Conn.Write(p)
}

func (c *gatedConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.raw.Close()
}

// capReader fails a read past its budget of body bytes, and keeps the
// first error it returned.
type capReader struct {
	r    io.Reader
	left int64
	err  error
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	// One byte past the budget shows that the body is longer.
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	if int64(n) > c.left {
		// A read error that came with the overrun, such as a framing
		// error, is kept over errTooLarge.
		n, c.left, c.err = int(c.left), 0, errTooLarge
		if err != nil && err != io.EOF {
			c.err = err
		}
		if n == 0 {
			return 0, c.err
		}
		return n, nil
	}
	c.left -= int64(n)
	if err != nil {
		c.err = err
	}
	return n, err
}

// ChallengeScope returns the scope of a Bearer challenge in h whose
// error is insufficient_scope.
func ChallengeScope(h http.Header) (string, bool) {
	for _, value := range h.Values("WWW-Authenticate") {
		for _, c := range parseChallenges(value) {
			if strings.EqualFold(c.scheme, "Bearer") && c.params["error"] == "insufficient_scope" {
				return c.params["scope"], true
			}
		}
	}
	return "", false
}

// challenge is one challenge of a WWW-Authenticate header: its scheme and
// its auth-params, by lowercase name, with quoted values decoded.
type challenge struct {
	scheme string
	params map[string]string
}

// parseChallenges reads the challenges of one WWW-Authenticate value (RFC
// 7235): a scheme, then auth-params separated by commas, each a token, "=",
// and a token or quoted string, with optional whitespace around "=". A
// token that no "=" follows starts the next challenge.
func parseChallenges(v string) []challenge {
	var out []challenge
	i := 0
	skip := func(chars string) {
		for i < len(v) && strings.IndexByte(chars, v[i]) >= 0 {
			i++
		}
	}
	token := func() string {
		start := i
		for i < len(v) && strings.IndexByte(" \t,=\"", v[i]) < 0 {
			i++
		}
		return v[start:i]
	}
	for i < len(v) {
		skip(" \t,")
		name := token()
		if name == "" {
			if i < len(v) {
				i++
			}
			continue
		}
		skip(" \t")
		if i >= len(v) || v[i] != '=' {
			out = append(out, challenge{scheme: name, params: map[string]string{}})
			continue
		}
		i++
		skip(" \t")
		var value string
		if i < len(v) && v[i] == '"' {
			value = quoted(v, &i)
		} else {
			value = token()
		}
		if len(out) > 0 {
			out[len(out)-1].params[strings.ToLower(name)] = value
		}
	}
	return out
}

// quoted reads the quoted string that starts at v[*i], decoding each
// quoted-pair, and moves *i past its closing quote.
func quoted(v string, i *int) string {
	var b strings.Builder
	for *i++; *i < len(v); *i++ {
		switch c := v[*i]; {
		case c == '\\' && *i+1 < len(v):
			*i++
			b.WriteByte(v[*i])
		case c == '"':
			*i++
			return b.String()
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
