// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
)

// ErrInlineRejected is the failure of a listing that the server of an
// inline entry answered with 401. No status changes, and nothing is sent
// again.
var ErrInlineRejected = errors.New("auth_rejected: the server rejected the headers of the inline entry (401)")

// InlineServer is the server of an inline entry of mcp_servers (Spec 090
// "MCP servers"), with the url and the header values that the step
// resolved. It lists the tools and opens the tool calls as for a static
// connection: only to the url, with no redirect and no proxy, and with the
// header values and the url past its host removed from what the server
// returns.
type InlineServer struct {
	cred   connection.StaticCredential
	client *mcpprobe.Client
	scrub  *scrubber
}

// NewInlineServer returns the server at url, which gets headers, through
// client. Besides the header values and the url past its host, it removes
// each of secrets, the values that the step resolved into them, of at least
// 8 bytes, from what the server returns.
func NewInlineServer(client *mcpprobe.Client, url string, headers map[string]string, secrets []string) *InlineServer {
	cred := connection.StaticCredential{Resource: url, Headers: headers}
	scrub := newScrubber(cred)
	var extra []string
	// HTTP sends a value without its outer spaces and tabs, so a server
	// can echo that form.
	for _, secret := range secrets {
		extra = append(extra, secret, textproto.TrimString(secret))
	}
	scrub.parts = append(scrub.parts, escapedForms(longForms(extra))...)
	return &InlineServer{cred: cred, client: client, scrub: scrub}
}

// List lists the server's tools, each with its hash, under the bounds of
// a listing of a static connection, within ctx and 2 minutes. A failure is
// one of the outcomes of Spec 095 Errors, as a fixed text, or
// ErrInlineRejected.
func (s *InlineServer) List(ctx context.Context) ([]connection.Tool, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	a := &assembly{scrub: s.scrub}
	result, err := s.client.List(ctx, s.cred, nil, a.add)
	switch {
	case err != nil:
		return nil, err
	case result.Outcome == mcpprobe.Rejected:
		return nil, ErrInlineRejected
	case result.Outcome == mcpprobe.InsufficientScope:
		return nil, scopeFailure(s.scrub, result.Scope)
	}
	if err := listingFailure(result); err != nil {
		return nil, err
	}
	for i := range a.tools {
		a.tools[i].Hash = inlineToolHash(a.tools[i])
	}
	return a.tools, nil
}

// inlineToolHash covers the parts of tool that change what a caller of it
// agrees to, each length-prefixed, so that the gateway sees a tool change
// between two listings.
func inlineToolHash(tool connection.Tool) string {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(tool.Description), tool.InputSchema, tool.Annotations} {
		_, _ = fmt.Fprintf(h, "%d:", len(part))
		_, _ = h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Call returns one tool call's access to the server.
func (s *InlineServer) Call() *InlineCall {
	return &InlineCall{server: s, transport: s.client.Transport(s.cred)}
}

// InlineCall is one tool call's access to the server of an inline entry.
// Its transport sends the header values only to the url, and it removes
// them from what the server returns.
type InlineCall struct {
	server    *InlineServer
	transport http.RoundTripper
}

// Endpoint returns the server's URL, the only one that Transport sends to.
func (c *InlineCall) Endpoint() string { return c.server.cred.Resource }

// Transport returns the transport that adds the header values to each
// request.
func (c *InlineCall) Transport() http.RoundTripper { return c.transport }

// Mask returns text with the header values and the url past its host
// masked.
func (c *InlineCall) Mask(text string) string { return c.server.scrub.mask(text) }

// Schema returns schema with the values masked in its free text, or fails
// with catalog_unsafe when one is anywhere else.
func (c *InlineCall) Schema(schema json.RawMessage) (json.RawMessage, error) {
	return c.server.scrub.scrubJSON(schema)
}

// Result returns raw, JSON that the tool returned, with the values masked
// in every string, keys included.
func (c *InlineCall) Result(raw json.RawMessage) (json.RawMessage, error) {
	return c.server.scrub.scrubResult(raw, false)
}

// Structured returns v, a result decoded from JSON, scrubbed as Result
// does.
func (c *InlineCall) Structured(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, errResultUnsafe
	}
	return c.server.scrub.scrubResult(raw, true)
}
