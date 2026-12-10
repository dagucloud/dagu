// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
)

// StaticSource lends the stored values of a static mcp connection to a
// listing. *broker.Broker is one.
type StaticSource interface {
	// WithStaticCredential runs fn with conn's stored values while it holds
	// the connection's lock, which every credential write takes, so no
	// write runs while fn sends them. held fails once the lock may have
	// passed to another holder.
	WithStaticCredential(ctx context.Context, conn *connection.Connection, fn func(cred connection.StaticCredential, held func() error) error) error
}

// ErrCredentialRejected reports that the server answered 401 to a request
// that carried a static mcp connection's values.
var ErrCredentialRejected = errors.New("the server rejected the connection's credential (401)")

var _ Lister = StaticLister{}

// StaticLister lists the tools of a static mcp connection with one
// credential, whatever is stored, as a create, a rotation, or a Test does.
// It sends the values only to the credential's resource itself, over
// HTTP/1.1, follows no redirect, sends nothing after a 401, and removes
// the values and the resource past its host from every tool and error
// before returning them.
type StaticLister struct {
	Credential connection.StaticCredential
	// Base sends the requests, or http.DefaultTransport when nil. It must
	// be an *http.Transport.
	Base http.RoundTripper
	// Current, when set, reports whether Credential may still be sent. It
	// runs before each request and after the listing, and its error ends
	// the listing, so nothing is sent with a credential that a later change
	// replaced, and a reader saves no tools of one.
	Current func(context.Context) error
}

// ListTools lists the tools at the credential's resource; endpoint, which
// shows only the resource's origin, is not dialed. A 401 fails with
// ErrCredentialRejected.
func (l StaticLister) ListTools(ctx context.Context, _ *connection.Connection, _ string) ([]connection.Tool, error) {
	return listStatic(ctx, l.Credential, l.Base, l.Current)
}

// listStatic lists with conn's stored values, which the source lends only
// while conn is connected and no credential write runs.
func (l *MCPLister) listStatic(ctx context.Context, conn *connection.Connection) ([]connection.Tool, error) {
	static, ok := l.source.(StaticSource)
	if !ok {
		return nil, fmt.Errorf("connection %q: this process cannot list a static mcp connection", conn.Name)
	}
	var tools []connection.Tool
	err := static.WithStaticCredential(ctx, conn, func(cred connection.StaticCredential, held func() error) error {
		var err error
		tools, err = listStatic(ctx, cred, l.base, func(context.Context) error { return held() })
		return err
	})
	return tools, err
}

func listStatic(ctx context.Context, cred connection.StaticCredential, base http.RoundTripper, current func(context.Context) error) ([]connection.Tool, error) {
	h1, err := http1Only(base)
	if err != nil {
		return nil, err
	}
	defer h1.CloseIdleConnections()
	redact := cred.Redactor()
	t := &staticTransport{cred: &cred, base: h1, redact: redact, current: current}
	transport := &sdk.StreamableClientTransport{
		Endpoint: cred.Resource,
		HTTPClient: &http.Client{
			Transport: t,
			// The redirect response reaches the session, which fails on it.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       requestTimeout,
		},
		DisableStandaloneSSE: true,
	}
	session, err := mcpclient.NewClient(nil).Connect(ctx, transport, nil)
	if err != nil {
		return nil, t.explain(err)
	}
	defer func() { _ = session.Close() }()
	tools, err := listSession(ctx, session, func(tool *connection.Tool) { redactTool(tool, redact) })
	if err == nil && current != nil {
		err = current(ctx)
	}
	if err != nil {
		return nil, t.explain(err)
	}
	return tools, nil
}

// http1Only returns a copy of base, or of http.DefaultTransport when base
// is nil, that speaks HTTP/1.1 alone and closes each connection after its
// response. With verbose HTTP/2 logging on, Go's HTTP/2 client logs each
// header value and the path and query of every request, and its HTTP/1.1
// client logs the bytes a server sends on an idle connection; either
// could print an echoed credential before redaction. Without HTTP/2 and
// without idle connections, the client logs none.
func http1Only(base http.RoundTripper) (*http.Transport, error) {
	if base == nil {
		base = http.DefaultTransport
	}
	t, ok := base.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("a static mcp listing needs an *http.Transport, not %T", base)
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

// staticTransport adds a static connection's values to the requests of one
// listing, each of which goes to the connection's resource.
type staticTransport struct {
	cred    *connection.StaticCredential
	base    http.RoundTripper
	redact  *connection.StaticRedactor
	current func(context.Context) error
	// rejected is set by a 401, after which nothing more is sent.
	rejected atomic.Bool
}

func (t *staticTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.mayDispatch(req); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	req = req.Clone(req.Context())
	t.cred.SetHeaders(req.Header)
	resp, err := t.base.RoundTrip(req)
	// The DELETE that closes a session answers for no operation of the
	// listing, so its refusal never stands for the listing's failure.
	if err == nil && req.Method != http.MethodDelete && resp.StatusCode == http.StatusUnauthorized {
		t.rejected.Store(true)
	}
	return resp, err
}

// mayDispatch reports why req may not carry the values: it goes to another
// URL than the resource, which the session never does, whatever a server
// answers; a request of the listing already got a 401; or the credential
// is no longer current.
func (t *staticTransport) mayDispatch(req *http.Request) error {
	switch {
	case req.URL.String() != t.cred.Resource:
		return errors.New("refused to send the connection's credential to a URL other than its MCP server's")
	case t.rejected.Load():
		return errors.New("the server rejected the credential, so nothing more is sent with it")
	case t.current != nil:
		return t.current(req.Context())
	}
	return nil
}

// explain returns err without the credential's secrets, as an
// ErrCredentialRejected when a request of the listing got a 401.
func (t *staticTransport) explain(err error) error {
	text := t.redact.Text(err.Error())
	if t.rejected.Load() {
		return fmt.Errorf("%w: %s", ErrCredentialRejected, text)
	}
	return errors.New(text)
}

// redactTool removes the secrets that redact finds from every text of
// tool, including each key and value of its schema and annotations. Each
// of these is a value the session decoded from the server's JSON.
func redactTool(tool *connection.Tool, redact *connection.StaticRedactor) {
	tool.Name = redact.Value(tool.Name)
	tool.Description = redact.Value(tool.Description)
	tool.InputSchema = redactJSON(tool.InputSchema, redact)
	tool.Annotations = redactJSON(tool.Annotations, redact)
}

// redactJSON removes the secrets that redact finds from each key and
// value of raw, decoded, so an escape in the JSON text cannot hide one.
// Raw that does not decode is redacted as text.
func redactJSON(raw json.RawMessage, redact *connection.StaticRedactor) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return json.RawMessage(redact.Text(string(raw)))
	}
	out, err := json.Marshal(redactValue(v, redact))
	if err != nil {
		return json.RawMessage(redact.Text(string(raw)))
	}
	return out
}

func redactValue(v any, redact *connection.StaticRedactor) any {
	switch v := v.(type) {
	case string:
		return redact.Value(v)
	case json.Number:
		return redactLiteral(v.String(), v, redact)
	case bool:
		return redactLiteral(strconv.FormatBool(v), v, redact)
	case nil:
		return redactLiteral("null", v, redact)
	case []any:
		for i := range v {
			v[i] = redactValue(v[i], redact)
		}
		return v
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, value := range v {
			out[redact.Value(key)] = redactValue(value, redact)
		}
		return out
	default:
		return v
	}
}

// redactLiteral returns v, a number, boolean, or null whose JSON text is
// text, or the redacted text in its place when text is a secret.
func redactLiteral(text string, v any, redact *connection.StaticRedactor) any {
	if redacted := redact.Value(text); redacted != text {
		return redacted
	}
	return v
}
