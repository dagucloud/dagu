// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
)

var (
	// errGatewayUnavailable reports an OAuth mcp connection to a reader that
	// was given no gateway lister.
	errGatewayUnavailable = errors.New("this process does not list the tools of an OAuth mcp connection for the MCP gateway")
	// errAuthRejected reports a server that rejected a token again after the
	// broker settled the first rejection.
	errAuthRejected = errors.New("auth_rejected: the server rejected the connection's token again after a refresh")
	// errInsufficientScope reports a server that answered a listing with a
	// 403 Bearer challenge of insufficient_scope.
	errInsufficientScope = errors.New("insufficient_scope")
)

// maxScopeBytes bounds the scope that an insufficient_scope error names.
const maxScopeBytes = 1 << 10

// maxSentTokens bounds the tokens of one connection that a lister keeps
// masking, the newest kept.
const maxSentTokens = 32

// GatewayLister lists the tools of an OAuth mcp connection's server for the
// MCP gateway.
type GatewayLister interface {
	// ListGateway lists the tools of conn's server and returns them with
	// each token it sent, and the server's URL past its host, removed.
	// Before each request it calls current, and stops with its error. A
	// failure is one of the outcomes of Spec 095 Errors, as a fixed text.
	ListGateway(ctx context.Context, conn *connection.Connection, current func(context.Context) error) ([]connection.Tool, error)
}

var _ GatewayLister = (*GatewayMCPLister)(nil)

// GatewayMCPLister lists the tools of OAuth mcp connections for the MCP
// gateway through mcpprobe: only to the connection's resource itself, with
// a verified certificate, no redirect, and no proxy, with a token of the
// broker. A listing bounds each response before it is decoded.
type GatewayMCPLister struct {
	source broker.Source
	client *mcpprobe.Client

	mu sync.Mutex
	// sent lists, by connection ID, the tokens that the lister's listings
	// and calls sent, so that each masks the earlier ones too.
	sent map[string][]string
}

// NewGatewayMCPLister returns a lister that takes tokens from source and
// sends requests with client.
func NewGatewayMCPLister(source broker.Source, client *mcpprobe.Client) *GatewayMCPLister {
	return &GatewayMCPLister{source: source, client: client, sent: make(map[string][]string)}
}

// record records token as sent to conn.
func (l *GatewayMCPLister) record(conn *connection.Connection, token string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sent := l.sent[conn.ID]
	if slices.Contains(sent, token) {
		return
	}
	sent = append(sent, token)
	if len(sent) > maxSentTokens {
		sent = slices.Delete(sent, 0, len(sent)-maxSentTokens)
	}
	l.sent[conn.ID] = sent
}

// scrubberOf returns a scrubber of conn's resource and of token, which is
// recorded as sent, and of every other token sent to conn.
func (l *GatewayMCPLister) scrubberOf(conn *connection.Connection, token string) *scrubber {
	l.record(conn, token)
	l.mu.Lock()
	tokens := append(slices.Clone(l.sent[conn.ID]), token)
	l.mu.Unlock()
	return newTokenScrubber(connection.StaticCredential{Resource: conn.Resource, Token: token}, tokens)
}

// ListGateway lists the tools of conn's server with a token that stays
// valid for broker.StepMinTTL. A 401 reports the token to the source once
// and lists again with the token that the source returns, and a 403 of
// insufficient_scope fails naming the scope, as Spec 107 Rejected Tokens
// states. The catalog holds at most 1,000 tools and 8 MiB, names included,
// and each tool at most 64 KiB besides its name. Each token is masked in
// free text, and a listing that holds one elsewhere fails with
// catalog_unsafe.
//
// The source must read the stored token state on each call, not a token
// it keeps: current then binds the token to the generation that the
// listing is for, since a reconnect after the read fails current.
func (l *GatewayMCPLister) ListGateway(ctx context.Context, conn *connection.Connection, current func(context.Context) error) ([]connection.Tool, error) {
	token, _, err := l.source.Token(ctx, conn, "", broker.StepMinTTL)
	if err != nil {
		return nil, CredentialFailure(conn, err)
	}
	for retried := false; ; retried = true {
		cred := connection.StaticCredential{Resource: conn.Resource, Token: token}
		a := &assembly{scrub: l.scrubberOf(conn, token)}
		result, err := l.client.List(ctx, cred, current, a.add)
		if err != nil {
			return nil, err
		}
		if result.Outcome == mcpprobe.InsufficientScope {
			return nil, scopeFailure(a.scrub, result.Scope)
		}
		if result.Outcome != mcpprobe.Rejected {
			return a.tools, listingFailure(result)
		}
		if retried {
			return nil, errAuthRejected
		}
		if token, _, err = l.source.Rejected(ctx, conn, "", token, broker.StepMinTTL); err != nil {
			return nil, CredentialFailure(conn, err)
		}
	}
}

// TokenCall is one tool call's access, for the MCP gateway, to the server
// of an OAuth mcp connection, with a token of the broker. Its transport
// sends the token only to the connection's resource itself, with a
// verified certificate, no redirect, and no proxy, and it removes from
// what the server returns each token of the connection that its lister
// sent (Spec 095 Credentials).
type TokenCall struct {
	lister *GatewayMCPLister
	conn   *connection.Connection
	base   http.RoundTripper

	mu    sync.Mutex
	token string
}

// Call opens a tool call to conn's server with a token that stays valid
// for broker.StepMinTTL. It fails, sending nothing, with the outcome of
// CredentialFailure while no such token can be had.
func (l *GatewayMCPLister) Call(ctx context.Context, conn *connection.Connection) (*TokenCall, error) {
	token, _, err := l.source.Token(ctx, conn, "", broker.StepMinTTL)
	if err != nil {
		return nil, CredentialFailure(conn, err)
	}
	return &TokenCall{
		lister: l,
		conn:   conn,
		base:   l.client.Transport(connection.StaticCredential{Resource: conn.Resource}),
		token:  token,
	}, nil
}

func (c *TokenCall) current() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

// scrubber returns the scrubber of the current token and every other
// token sent to the connection.
func (c *TokenCall) scrubber() *scrubber { return c.lister.scrubberOf(c.conn, c.current()) }

// Endpoint returns the server's URL, the only one that Transport sends to.
func (c *TokenCall) Endpoint() string { return c.conn.Resource }

// Transport returns the transport that adds the current token to each
// request.
func (c *TokenCall) Transport() http.RoundTripper { return c }

func (c *TokenCall) RoundTrip(req *http.Request) (*http.Response, error) {
	token := c.current()
	c.lister.record(c.conn, token)
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	return c.base.RoundTrip(req)
}

// Mask returns text with each token sent and the resource masked.
func (c *TokenCall) Mask(text string) string { return c.scrubber().mask(text) }

// Schema returns schema with the tokens masked in its free text, as
// StaticCall.Schema does.
func (c *TokenCall) Schema(schema json.RawMessage) (json.RawMessage, error) {
	return c.scrubber().scrubJSON(schema)
}

// Result returns raw with the tokens masked, as StaticCall.Result does.
func (c *TokenCall) Result(raw json.RawMessage) (json.RawMessage, error) {
	return c.scrubber().scrubResult(raw, false)
}

// Structured returns v scrubbed, as StaticCall.Structured does.
func (c *TokenCall) Structured(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, errResultUnsafe
	}
	return c.scrubber().scrubResult(raw, true)
}

// Rejected reports the current token, which the server answered with 401,
// to the broker, as Spec 107 Rejected Tokens states, and makes the token
// that the broker returns the current one. It fails with the outcome of
// CredentialFailure when the broker has no token to return.
func (c *TokenCall) Rejected(ctx context.Context) error {
	next, _, err := c.lister.source.Rejected(ctx, c.conn, "", c.current(), broker.StepMinTTL)
	if err != nil {
		return CredentialFailure(c.conn, err)
	}
	c.mu.Lock()
	c.token = next
	c.mu.Unlock()
	return nil
}

// newTokenScrubber returns a scrubber of cred's resource and of each token
// in tokens.
func newTokenScrubber(cred connection.StaticCredential, tokens []string) *scrubber {
	s := newScrubber(cred)
	var extra []string
	// HTTP sends a token without its outer spaces and tabs, so a server
	// can echo that form.
	for _, token := range tokens[:len(tokens)-1] {
		extra = append(extra, token, textproto.TrimString(token))
	}
	s.parts = append(s.parts, escapedForms(extra)...)
	return s
}

// listingFailure returns the fixed error of a listing that ended with
// result, or nil for one that listed every page. A 401 has an outcome that
// depends on the grant, so its caller handles it.
func listingFailure(result mcpprobe.Result) error {
	switch result.Outcome {
	case mcpprobe.OK:
		return nil
	case mcpprobe.TooLarge:
		return errCatalogTooLarge
	case mcpprobe.Unreachable, mcpprobe.TLSFailure, mcpprobe.Timeout:
		return fmt.Errorf("%w: %s", errUpstreamUnavailable, result.Reason())
	case mcpprobe.HTTPStatus:
		if result.Status >= 500 {
			return fmt.Errorf("%w: %s", errUpstreamUnavailable, result.Reason())
		}
	case mcpprobe.Rejected, mcpprobe.Redirect, mcpprobe.NotMCP, mcpprobe.InsufficientScope:
	}
	return errors.New(result.Reason())
}

// scopeFailure returns the insufficient_scope error of a listing, naming
// scope with every stored value that s removes masked.
func scopeFailure(s *scrubber, scope string) error {
	masked := s.mask(scope)
	if len(masked) > maxScopeBytes {
		masked = strings.ToValidUTF8(masked[:maxScopeBytes], "")
	}
	return fmt.Errorf("%w: the server needs the scope %q", errInsufficientScope, masked)
}

// CredentialFailure returns the outcome of Spec 095 Errors for err, a
// failure of a token source for conn: reconnect_required for a connection
// that is pending or needs a reconnect, or whose app is invalid, and
// upstream_unavailable for a refresh that failed for a reason that may
// pass, and the fixed reconnect_required of a token state that cannot be
// read. The outcome holds no text of the provider. Any other error is
// returned as it is.
func CredentialFailure(conn *connection.Connection, err error) error {
	switch {
	case errors.Is(err, connection.ErrCorrupt):
		return fmt.Errorf("connection %q: %w", conn.Name, errStaticUnreadable)
	case errors.Is(err, broker.ErrNeedsAttention):
		return fmt.Errorf("%w: connection %q needs a reconnect, or its OAuth app is invalid", broker.ErrReconnectRequired, conn.Name)
	case errors.Is(err, broker.ErrReconnectRequired):
		return fmt.Errorf("%w: connection %q is not connected", broker.ErrReconnectRequired, conn.Name)
	case errors.Is(err, broker.ErrRefreshFailed):
		return fmt.Errorf("%w: connection %q could not refresh its token; try again later", errUpstreamUnavailable, conn.Name)
	}
	return err
}
