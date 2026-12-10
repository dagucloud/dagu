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
	"sync/atomic"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
)

// StaticSource hands out the stored values of a static mcp connection.
// *broker.Broker is one.
type StaticSource interface {
	StaticCredential(ctx context.Context, conn *connection.Connection) (connection.StaticCredential, error)
}

// ErrCredentialRejected reports that the server answered 401 to a request
// that carried a static mcp connection's values.
var ErrCredentialRejected = errors.New("the server rejected the connection's credential (401)")

var _ Lister = StaticLister{}

// StaticLister lists the tools of a static mcp connection with one
// credential, whatever is stored, as a create, a rotation, or a Test does.
// It sends the values only to the credential's resource itself, follows no
// redirect, and removes the values and the resource past its host from
// every tool and error before returning them.
type StaticLister struct {
	Credential connection.StaticCredential
	// Base sends the requests, or http.DefaultTransport when nil.
	Base http.RoundTripper
	// Current, when set, reports after the listing whether Credential is
	// still the stored one. Its error fails the listing, so a reader that
	// saves what the listing returns never saves the tools of a credential
	// that a later change replaced.
	Current func(context.Context) error
}

// ListTools lists the tools at the credential's resource; endpoint, which
// shows only the resource's origin, is not dialed. A 401 fails with
// ErrCredentialRejected, and nothing retries it. A Probe of the reader
// holds the catalog's lock while it lists and saves, so Current runs
// under that lock too.
func (l StaticLister) ListTools(ctx context.Context, _ *connection.Connection, _ string) ([]connection.Tool, error) {
	tools, err := listStatic(ctx, l.Credential, l.Base)
	if err == nil && l.Current != nil {
		err = l.Current(ctx)
	}
	if err != nil {
		return nil, err
	}
	return tools, nil
}

// listStatic lists with conn's stored values, which the source hands out
// only while conn is connected.
func (l *MCPLister) listStatic(ctx context.Context, conn *connection.Connection) ([]connection.Tool, error) {
	static, ok := l.source.(StaticSource)
	if !ok {
		return nil, fmt.Errorf("connection %q: this process cannot list a static mcp connection", conn.Name)
	}
	cred, err := static.StaticCredential(ctx, conn)
	if err != nil {
		return nil, err
	}
	return listStatic(ctx, cred, l.base)
}

func listStatic(ctx context.Context, cred connection.StaticCredential, base http.RoundTripper) ([]connection.Tool, error) {
	if base == nil {
		base = http.DefaultTransport
	}
	redact := cred.Redactor()
	t := &staticTransport{cred: &cred, base: base, redact: redact}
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
	if err != nil {
		return nil, t.explain(err)
	}
	return tools, nil
}

// staticTransport adds a static connection's values to the requests of one
// listing, each of which goes to the connection's resource.
type staticTransport struct {
	cred     *connection.StaticCredential
	base     http.RoundTripper
	redact   func(string) string
	rejected atomic.Bool
}

func (t *staticTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The session sends every request to its endpoint, so no other URL
	// receives the values, whatever a server answers.
	if req.URL.String() != t.cred.Resource {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errors.New("refused to send the connection's credential to a URL other than its MCP server's")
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

// explain returns err without the credential's secrets, as an
// ErrCredentialRejected when a request of the listing got a 401.
func (t *staticTransport) explain(err error) error {
	text := t.redact(err.Error())
	if t.rejected.Load() {
		return fmt.Errorf("%w: %s", ErrCredentialRejected, text)
	}
	return errors.New(text)
}

// redactTool removes what redact replaces from every text of tool,
// including each string, number, and key of its schema and annotations.
func redactTool(tool *connection.Tool, redact func(string) string) {
	tool.Name = redact(tool.Name)
	tool.Description = redact(tool.Description)
	tool.InputSchema = redactJSON(tool.InputSchema, redact)
	tool.Annotations = redactJSON(tool.Annotations, redact)
}

// redactJSON applies redact to each string, number, and key of raw. A value is
// redacted decoded, so an escape in the JSON text cannot hide a secret.
func redactJSON(raw json.RawMessage, redact func(string) string) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return json.RawMessage(redact(string(raw)))
	}
	out, err := json.Marshal(redactValue(v, redact))
	if err != nil {
		return json.RawMessage(redact(string(raw)))
	}
	return out
}

func redactValue(v any, redact func(string) string) any {
	switch v := v.(type) {
	case string:
		return redact(v)
	case json.Number:
		// A numeric value can be a credential too; one that matches turns
		// into the redacted text.
		if redacted := redact(v.String()); redacted != v.String() {
			return redacted
		}
		return v
	case []any:
		for i := range v {
			v[i] = redactValue(v[i], redact)
		}
		return v
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, value := range v {
			out[redact(key)] = redactValue(value, redact)
		}
		return out
	default:
		return v
	}
}
