// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
)

// maxCatalogBytes bounds the catalog that a listing of a static mcp
// connection assembles across its pages: each tool's name, description,
// input schema, and annotations.
const maxCatalogBytes = 8 << 20

// The outcomes of a listing of a static mcp connection (Spec 095 Errors).
// Each is a fixed text that names no endpoint.
var (
	errConnectionChanged   = errors.New("connection_changed: the connection was rotated, removed, or replaced during the listing; read the tools again")
	errCatalogTooLarge     = errors.New("catalog_too_large: the server's tools are over a size or count limit of a listing")
	errCatalogUnsafe       = errors.New("catalog_unsafe: a stored value of the connection is in a tool name or in a part of a schema that removing it would change")
	errResultUnsafe        = errors.New("result_unsafe: a stored value of the connection is in a number of the result, or masking would merge two of its keys")
	errUpstreamUnavailable = errors.New("upstream_unavailable")
	errStaticRejected      = fmt.Errorf("%w: the server rejected the credential (401); rotate the credentials", broker.ErrReconnectRequired)
	errStaticNotMCP        = errors.New("the server did not answer as an MCP server")
	errListingTimedOut     = fmt.Errorf("%w: the listing did not finish in time", errUpstreamUnavailable)
	errStaticUnreadable    = fmt.Errorf("%w: the stored credential cannot be read; remove the connection and add it again", broker.ErrReconnectRequired)
)

// StaticLister lists the tools of a static mcp connection's server.
type StaticLister interface {
	// ListStatic lists the tools of conn's server with its stored
	// credential of generation, and returns them with the stored values
	// removed. It fails with connection_changed, sending nothing, when
	// another generation is stored. A failure is one of the outcomes of
	// Spec 095 Errors, as a fixed text.
	ListStatic(ctx context.Context, conn *connection.Connection, generation int64) ([]connection.Tool, error)
}

// StaticSource hands out the credential of a static mcp connection, and
// takes the report of its rejection. *broker.Broker implements it.
type StaticSource interface {
	StaticCredential(ctx context.Context, conn *connection.Connection) (broker.StaticKey, error)
	StaticRejected(ctx context.Context, conn *connection.Connection, generation int64) error
}

var _ StaticLister = (*StaticMCPLister)(nil)

// StaticMCPLister lists the tools of static mcp connections, and opens
// their tool calls, through mcpprobe: only to the stored resource, with a
// verified certificate, no redirect, and no proxy. A listing bounds each
// response before it is decoded.
type StaticMCPLister struct {
	source StaticSource
	client *mcpprobe.Client
}

// NewStaticMCPLister returns a lister that takes credentials from source
// and sends requests with client.
func NewStaticMCPLister(source StaticSource, client *mcpprobe.Client) *StaticMCPLister {
	return &StaticMCPLister{source: source, client: client}
}

// ListStatic lists the tools of conn's server with the credential of
// generation. It stops, with connection_changed, before a request once
// that credential is no longer the stored, connected one. A 401 reports the credential
// rejected. The catalog holds at most 1,000 tools and 8 MiB, names
// included, and each tool at most 64 KiB besides its name. The stored
// values are masked in free text, and a listing that holds one elsewhere
// fails with catalog_unsafe.
func (l *StaticMCPLister) ListStatic(ctx context.Context, conn *connection.Connection, generation int64) ([]connection.Tool, error) {
	key, err := l.source.StaticCredential(ctx, conn)
	if err != nil {
		return nil, err
	}
	if key.Generation != generation {
		return nil, errConnectionChanged
	}
	current := func(ctx context.Context) error {
		// The reader turns a failure that a rotation caused into
		// connection_changed.
		live, err := l.source.StaticCredential(ctx, conn)
		switch {
		case err != nil:
			return err
		case live.Generation != key.Generation:
			return errConnectionChanged
		}
		return nil
	}
	a := &assembly{scrub: newScrubber(key.Credential)}
	result, err := l.client.List(ctx, key.Credential, current, a.add)
	if err != nil {
		return nil, err
	}
	switch result.Outcome {
	case mcpprobe.OK:
		return a.tools, nil
	case mcpprobe.Rejected:
		err := l.source.StaticRejected(ctx, conn, key.Generation)
		if errors.Is(err, broker.ErrStaticReplaced) {
			return nil, errConnectionChanged
		}
		if err != nil {
			return nil, errors.Join(errStaticRejected, err)
		}
		return nil, errStaticRejected
	case mcpprobe.TooLarge:
		return nil, errCatalogTooLarge
	case mcpprobe.Unreachable, mcpprobe.TLSFailure, mcpprobe.Timeout:
		return nil, fmt.Errorf("%w: %s", errUpstreamUnavailable, result.Reason())
	case mcpprobe.HTTPStatus:
		if result.Status >= 500 {
			return nil, fmt.Errorf("%w: %s", errUpstreamUnavailable, result.Reason())
		}
	case mcpprobe.Redirect, mcpprobe.NotMCP:
	}
	return nil, errors.New(result.Reason())
}

// StaticCall is one tool call's access to the server of a static mcp
// connection, with the credential that was stored when it opened. Its
// transport sends the values only to the stored resource, and it removes
// them from what the server returns (Spec 095 Credentials).
type StaticCall struct {
	source    StaticSource
	conn      *connection.Connection
	key       broker.StaticKey
	scrub     *scrubber
	transport http.RoundTripper
}

// Call opens a tool call to conn's server with its stored credential. It
// fails with broker.ErrReconnectRequired, sending nothing, while conn is
// not connected.
func (l *StaticMCPLister) Call(ctx context.Context, conn *connection.Connection) (*StaticCall, error) {
	key, err := l.source.StaticCredential(ctx, conn)
	if err != nil {
		return nil, err
	}
	return &StaticCall{
		source:    l.source,
		conn:      conn,
		key:       key,
		scrub:     newScrubber(key.Credential),
		transport: l.client.Transport(key.Credential),
	}, nil
}

// Endpoint returns the server's URL, the only one that Transport sends to.
func (c *StaticCall) Endpoint() string { return c.key.Credential.Resource }

// Transport returns the transport that adds the values to each request.
func (c *StaticCall) Transport() http.RoundTripper { return c.transport }

// Mask returns text with the stored values masked.
func (c *StaticCall) Mask(text string) string { return c.scrub.mask(text) }

// Schema returns schema, a JSON schema, with the stored values masked in
// its free text. It fails with catalog_unsafe when a value is anywhere
// else, where masking it would change what the schema asks for.
func (c *StaticCall) Schema(schema json.RawMessage) (json.RawMessage, error) {
	return c.scrub.scrubJSON(schema)
}

// Result returns raw, JSON that the tool returned, with the stored values
// masked in every string, keys included. It fails when a number holds a
// value, or when masking makes two keys of one object equal.
func (c *StaticCall) Result(raw json.RawMessage) (json.RawMessage, error) {
	return c.scrub.scrubResult(raw, false)
}

// Structured returns v, a result decoded from JSON, scrubbed as Result
// does. Decoding can rewrite a number, so any number fails when a value
// could be written as one.
func (c *StaticCall) Structured(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, errResultUnsafe
	}
	return c.scrub.scrubResult(raw, true)
}

// Rejected reports that the server answered 401 to the values, which makes
// the connection needs_reconnect. It fails with broker.ErrStaticReplaced,
// changing nothing, once a rotation or a replacement of the connection has
// replaced them.
func (c *StaticCall) Rejected(ctx context.Context) error {
	return c.source.StaticRejected(ctx, c.conn, c.key.Generation)
}

// assembly collects the tools of a listing's pages, removing the stored
// values and bounding the catalog.
type assembly struct {
	scrub *scrubber
	tools []connection.Tool
	bytes int
}

// wireTool is the part of a listed tool that a catalog keeps. Every other
// field, _meta included, is dropped.
type wireTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations json.RawMessage `json:"annotations"`
}

func (a *assembly) add(page []json.RawMessage) error {
	for _, raw := range page {
		if len(a.tools) >= maxTools {
			return errCatalogTooLarge
		}
		var wire wireTool
		if json.Unmarshal(raw, &wire) != nil {
			return errStaticNotMCP
		}
		// A tool is bounded as the server describes it, before masking can
		// shrink it.
		if len(wire.Description)+len(wire.InputSchema)+len(wire.Annotations) > maxToolBytes {
			return errCatalogTooLarge
		}
		tool, err := a.scrub.tool(wire)
		if err != nil {
			return err
		}
		a.bytes += len(tool.Name) + len(tool.Description) + len(tool.InputSchema) + len(tool.Annotations)
		if a.bytes > maxCatalogBytes {
			return errCatalogTooLarge
		}
		a.tools = append(a.tools, tool)
	}
	return nil
}
