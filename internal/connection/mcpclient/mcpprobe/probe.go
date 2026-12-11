// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package mcpprobe checks whether an MCP server answers a static mcp
// connection's credential (Spec 095 Connection Status). A probe sends at
// most three requests of the streamable HTTP transport, each on its own
// HTTP/1.1 connection to the stored URL:
//
//	initialize -> notifications/initialized -> tools/list
//	     '-- any failure, a 401 included, ends the probe here
//
// It trusts nothing that the server returns. It follows no redirect,
// reads every response through a cap, takes from a response only the
// one JSON-RPC answer it waits for, and answers no server request. Its
// result is an Outcome and at most an HTTP status code: no server text
// leaves the package. It uses neither the MCP SDK nor net/http's
// Transport: each request is dialed, written, read, and closed in the
// caller's goroutine, so no connection of a probe, and no goroutine that
// watches one, outlives it. A name lookup that the system resolver runs
// for a dial may.
package mcpprobe

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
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
	// maxHeaderBytes caps the status lines and headers of one response,
	// interim responses included.
	maxHeaderBytes = 32 << 10
	// framingBytes allows for the chunk framing and trailers of a body.
	framingBytes = 16 << 10
	// requestTimeout bounds one request, from the dial to the close.
	requestTimeout = 10 * time.Second
	// probeTimeout bounds a whole probe.
	probeTimeout = 20 * time.Second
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

// proxyPorts are the default ports of the proxy schemes that a probe
// tunnels through.
var proxyPorts = map[string]string{"http": "80", "https": "443"}

// supportedVersions are the versions a server may answer initialize with.
var supportedVersions = []string{protocolVersion, "2025-06-18", "2025-03-26", "2024-11-05"}

// errTooLarge ends a read past a cap.
var errTooLarge = errors.New("response too large")

// Outcome is how a probe ended.
type Outcome int

const (
	// OK: the server listed its tools.
	OK Outcome = iota
	Unreachable
	TLSFailure
	Timeout
	Redirect
	// HTTPStatus: the server answered with a status other than 2xx, 3xx,
	// or 401. Result.Status holds it.
	HTTPStatus
	// Rejected: the server answered 401.
	Rejected
	// NotMCP: the server broke the protocol.
	NotMCP
	TooLarge
	// Superseded: the credential changed before a request, which was not
	// sent. It says nothing about the server.
	Superseded
)

// reasons are the texts of the outcomes but HTTPStatus.
var reasons = map[Outcome]string{
	Unreachable: "the server could not be reached",
	TLSFailure:  "the TLS handshake with the server failed",
	Timeout:     "the server did not answer in time",
	Redirect:    "the server answered with a redirect, which is not followed",
	Rejected:    "the server rejected the credential (401)",
	NotMCP:      "the server did not answer as an MCP server",
	TooLarge:    "the server's answer was too large",
	Superseded:  "the credential changed while the server was probed",
}

// Result is the result of a probe. It holds nothing the server chose but
// a status code.
type Result struct {
	Outcome Outcome
	// Status is the HTTP status of HTTPStatus, or 0.
	Status int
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
	proxy          func(*http.Request) (*url.URL, error)
	dial           func(ctx context.Context, network, addr string) (net.Conn, error)
	requestTimeout time.Duration
	probeTimeout   time.Duration
}

// New returns a client that verifies servers with roots, or with the
// system's roots when roots is nil. It reaches a server through the proxy
// that the environment names, as Dagu's other MCP requests do.
func New(roots *x509.CertPool) *Client {
	// A negative fallback delay dials the addresses one after another in
	// the caller's goroutine.
	dialer := &net.Dialer{FallbackDelay: -1}
	return &Client{
		roots:          roots,
		proxy:          http.ProxyFromEnvironment,
		dial:           dialer.DialContext,
		requestTimeout: requestTimeout,
		probeTimeout:   probeTimeout,
	}
}

// Probe asks the server at cred.Resource, with cred's values, to list its
// tools. Before writing each request, once its connection is open, it
// calls current, which reports whether cred is still the stored
// credential; when it is not, the probe ends with Superseded and sends
// nothing more. A nil current is always true.
func (c *Client) Probe(ctx context.Context, cred connection.StaticCredential, current func(context.Context) bool) Result {
	ctx, cancel := context.WithTimeout(ctx, c.probeTimeout)
	defer cancel()
	target, err := url.Parse(cred.Resource)
	if err != nil || target.Scheme != "https" || target.Hostname() == "" {
		return Result{Outcome: Unreachable}
	}
	s := &session{c: c, target: target, header: credentialHeader(cred), current: current}
	for _, step := range []func(context.Context) Result{s.initialize, s.initialized, s.listTools} {
		if ctx.Err() != nil {
			return Result{Outcome: Timeout}
		}
		if r := step(ctx); r.Outcome != OK {
			return r
		}
	}
	return Result{}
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

// session is one probe's requests to one server.
type session struct {
	c       *Client
	target  *url.URL
	header  http.Header
	current func(context.Context) bool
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
	result, _, r := s.send(ctx, []byte(toolsList), toolsListID)
	if r.Outcome != OK {
		return r
	}
	var res struct {
		Tools *[]struct {
			Name *string `json:"name"`
		} `json:"tools"`
	}
	if json.Unmarshal(result, &res) != nil || res.Tools == nil {
		return Result{Outcome: NotMCP}
	}
	for _, tool := range *res.Tools {
		if tool.Name == nil || *tool.Name == "" {
			return Result{Outcome: NotMCP}
		}
	}
	return Result{}
}

// send posts body on a new connection and closes it before returning.
// For a request, whose id is not empty, it returns the result of the
// answer with that id and the response's headers; a notification needs
// only a 2xx status.
func (s *session) send(ctx context.Context, body []byte, id string) (json.RawMessage, http.Header, Result) {
	ctx, cancel := context.WithTimeout(ctx, s.c.requestTimeout)
	defer cancel()
	conn, r := s.c.connect(ctx, s.target)
	if r.Outcome != OK {
		return nil, nil, r
	}
	defer func() { _ = conn.Close() }()
	metered := &meteredConn{Conn: conn, budget: maxHeaderBytes}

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
	// One request per connection. No Accept-Encoding is sent, so a body
	// arrives as the server wrote it and the cap counts its bytes.
	req.Close = true
	// Checked last before the values are written, so a rotation during the
	// dial and the handshake stops them.
	if s.current != nil && !s.current(ctx) {
		return nil, nil, Result{Outcome: Superseded}
	}
	w := bufio.NewWriter(conn)
	err = req.Write(w)
	if err == nil {
		err = w.Flush()
	}
	if err != nil {
		return nil, nil, failure(ctx, metered, err, Unreachable)
	}

	resp, r := readResponse(ctx, bufio.NewReader(metered), req, metered)
	if r.Outcome != OK {
		return nil, nil, r
	}
	switch code := resp.status; {
	case code == http.StatusUnauthorized:
		return nil, nil, Result{Outcome: Rejected}
	case 300 <= code && code < 400:
		return nil, nil, Result{Outcome: Redirect}
	case code < 200 || code >= 300:
		return nil, nil, Result{Outcome: HTTPStatus, Status: code}
	case id == "":
		return nil, nil, Result{}
	case code != http.StatusOK:
		return nil, nil, Result{Outcome: NotMCP}
	}
	metered.budget += maxBodyBytes + framingBytes
	capped := &capReader{r: resp.body, left: maxBodyBytes}
	mediaType, _, _ := mime.ParseMediaType(resp.header.Get("Content-Type"))
	var result json.RawMessage
	switch mediaType {
	case "application/json":
		result, r = readJSON(capped, id)
	case "text/event-stream":
		result, r = readEvents(capped, id)
	default:
		return nil, nil, Result{Outcome: NotMCP}
	}
	if r.Outcome == Unreachable {
		r = failure(ctx, metered, capped.err, Unreachable)
	}
	return result, resp.header, r
}

// connect dials the server, through the environment's proxy if it names
// one, and completes a TLS handshake that offers only HTTP/1.1. The
// connection's reads and writes end when ctx does.
func (c *Client) connect(ctx context.Context, target *url.URL) (net.Conn, Result) {
	addr := hostPort(target, "443")
	proxy, err := c.proxy(&http.Request{URL: target})
	if err != nil {
		return nil, Result{Outcome: Unreachable}
	}
	dialAddr := addr
	if proxy != nil {
		port, ok := proxyPorts[proxy.Scheme]
		if !ok {
			return nil, Result{Outcome: Unreachable}
		}
		dialAddr = hostPort(proxy, port)
	}
	raw, err := c.dial(ctx, "tcp", dialAddr)
	if err != nil {
		return nil, failure(ctx, nil, err, Unreachable)
	}
	conn := watch(ctx, raw)
	if proxy != nil {
		tunnel, r := c.tunnel(ctx, conn.Conn, proxy, addr)
		if r.Outcome != OK {
			_ = conn.Close()
			return nil, r
		}
		conn.Conn = tunnel
	}
	tlsConn := tls.Client(conn.Conn, &tls.Config{
		ServerName: target.Hostname(),
		RootCAs:    c.roots,
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, failure(ctx, nil, err, TLSFailure)
	}
	conn.Conn = tlsConn
	return conn, Result{}
}

// tunnel asks proxy, which conn reaches, to connect to addr, and returns
// the connection that carries the tunnel.
func (c *Client) tunnel(ctx context.Context, conn net.Conn, proxy *url.URL, addr string) (net.Conn, Result) {
	if proxy.Scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: proxy.Hostname(), RootCAs: c.roots, MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return nil, failure(ctx, nil, err, Unreachable)
		}
		conn = tlsConn
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr, Header: http.Header{"User-Agent": {userAgent}}}
	if u := proxy.User; u != nil {
		password, _ := u.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(u.Username()+":"+password)))
	}
	if err := req.Write(conn); err != nil {
		return nil, failure(ctx, nil, err, Unreachable)
	}
	metered := &meteredConn{Conn: conn, budget: maxHeaderBytes}
	resp, r := readResponse(ctx, bufio.NewReader(metered), req, metered)
	switch {
	case r.Outcome == NotMCP || (r.Outcome == OK && resp.status != http.StatusOK):
		// What the proxy answers says nothing about the server.
		return nil, Result{Outcome: Unreachable}
	case r.Outcome != OK:
		return nil, r
	}
	return conn, Result{}
}

// response is what the probe reads of a response.
type response struct {
	status int
	header http.Header
	body   io.Reader
}

// readResponse reads the final response to req, skipping interim ones as
// net/http does. A 101 is final, and its connection is never read again.
func readResponse(ctx context.Context, br *bufio.Reader, req *http.Request, metered *meteredConn) (response, Result) {
	for {
		// The body is never closed, since closing drains it; the caller
		// closes the connection instead.
		resp, err := http.ReadResponse(br, req) //nolint:bodyclose // see above
		if err != nil {
			var opErr *net.OpError
			otherwise := NotMCP
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &opErr) {
				otherwise = Unreachable
			}
			return response{}, failure(ctx, metered, err, otherwise)
		}
		if resp.StatusCode < 100 || resp.StatusCode > 199 || resp.StatusCode == http.StatusSwitchingProtocols {
			return response{status: resp.StatusCode, header: resp.Header, body: resp.Body}, Result{}
		}
	}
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
func readEvents(body *capReader, id string) (json.RawMessage, Result) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 4<<10), maxBodyBytes+1)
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

// failure returns the outcome of err: TooLarge past a cap, Timeout when
// the deadline passed, and otherwise.
func failure(ctx context.Context, metered *meteredConn, err error, otherwise Outcome) Result {
	switch {
	case errors.Is(err, errTooLarge) || (metered != nil && metered.over):
		return Result{Outcome: TooLarge}
	case ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded):
		return Result{Outcome: Timeout}
	}
	return Result{Outcome: otherwise}
}

func hostPort(u *url.URL, defaultPort string) string {
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	return net.JoinHostPort(u.Hostname(), port)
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

// watchedConn is a connection whose reads and writes fail once the
// context it watches ends. Close stops the watch, waits for it, and closes
// the dialed connection without a TLS close_notify, so nothing of the
// connection outlives Close.
type watchedConn struct {
	// Conn is the layer that carries the requests: the dialed connection,
	// a tunnel, or TLS over either.
	net.Conn
	raw  net.Conn
	stop func() bool
	done chan struct{}
}

func watch(ctx context.Context, raw net.Conn) *watchedConn {
	c := &watchedConn{Conn: raw, raw: raw, done: make(chan struct{})}
	c.stop = context.AfterFunc(ctx, func() {
		defer close(c.done)
		_ = raw.SetDeadline(time.Unix(1, 0))
	})
	return c
}

func (c *watchedConn) Close() error {
	if !c.stop() {
		<-c.done
	}
	return c.raw.Close()
}

// meteredConn fails a read past its budget of bytes read from the
// connection, headers, framing, and body alike.
type meteredConn struct {
	net.Conn
	budget int64
	over   bool
}

func (c *meteredConn) Read(p []byte) (int, error) {
	if c.budget <= 0 {
		c.over = true
		return 0, errTooLarge
	}
	if int64(len(p)) > c.budget {
		p = p[:c.budget]
	}
	n, err := c.Conn.Read(p)
	c.budget -= int64(n)
	return n, err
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
		// The bytes within the budget are still read, so an answer that
		// ends at the cap counts; the next read fails.
		n, c.left, c.err = int(c.left), 0, errTooLarge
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
