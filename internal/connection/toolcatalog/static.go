// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/textproto"
	"net/url"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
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
	errUpstreamUnavailable = errors.New("upstream_unavailable")
	errStaticRejected      = fmt.Errorf("%w: the server rejected the credential (401); rotate the credentials", broker.ErrReconnectRequired)
	errStaticNotMCP        = errors.New("the server did not answer as an MCP server")
)

// StaticLister lists the tools of a static mcp connection's server.
type StaticLister interface {
	// ListStatic lists the tools of conn's server with its stored
	// credential, and returns them, with the stored values removed, and
	// the credential's generation. A failure is one of the outcomes of
	// Spec 095 Errors, as a fixed text.
	ListStatic(ctx context.Context, conn *connection.Connection) (tools []connection.Tool, generation int64, err error)
}

// StaticSource hands out the credential of a static mcp connection, and
// takes the report of its rejection. *broker.Broker implements it.
type StaticSource interface {
	StaticCredential(ctx context.Context, conn *connection.Connection) (broker.StaticKey, error)
	StaticRejected(ctx context.Context, conn *connection.Connection, generation int64) error
}

var _ StaticLister = (*StaticMCPLister)(nil)

// StaticMCPLister lists the tools of static mcp connections through
// mcpprobe: only to the stored resource, with a verified certificate, no
// redirect, no proxy, and each response bounded before it is decoded.
type StaticMCPLister struct {
	source StaticSource
	client *mcpprobe.Client
}

// NewStaticMCPLister returns a lister that takes credentials from source
// and sends requests with client.
func NewStaticMCPLister(source StaticSource, client *mcpprobe.Client) *StaticMCPLister {
	return &StaticMCPLister{source: source, client: client}
}

// ListStatic lists the tools of conn's server. It stops, with
// connection_changed, before a request once the credential it holds is no
// longer the stored, connected one. A 401 reports the credential
// rejected. The catalog holds at most 1,000 tools and 8 MiB, names
// included, and each tool at most 64 KiB besides its name. The stored
// values are masked in free text, and a listing that holds one elsewhere
// fails with catalog_unsafe.
func (l *StaticMCPLister) ListStatic(ctx context.Context, conn *connection.Connection) ([]connection.Tool, int64, error) {
	key, err := l.source.StaticCredential(ctx, conn)
	if err != nil {
		return nil, 0, err
	}
	current := func(ctx context.Context) error {
		live, err := l.source.StaticCredential(ctx, conn)
		switch {
		case errors.Is(err, broker.ErrReconnectRequired):
			return errConnectionChanged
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
		return nil, 0, err
	}
	switch result.Outcome {
	case mcpprobe.OK:
		return a.tools, key.Generation, nil
	case mcpprobe.Rejected:
		err := l.source.StaticRejected(ctx, conn, key.Generation)
		if errors.Is(err, broker.ErrStaticReplaced) {
			return nil, 0, errConnectionChanged
		}
		if err != nil {
			return nil, 0, errors.Join(errStaticRejected, err)
		}
		return nil, 0, errStaticRejected
	case mcpprobe.TooLarge:
		return nil, 0, errCatalogTooLarge
	case mcpprobe.Unreachable, mcpprobe.TLSFailure, mcpprobe.Timeout:
		return nil, 0, fmt.Errorf("%w: %s", errUpstreamUnavailable, result.Reason())
	case mcpprobe.HTTPStatus:
		if result.Status >= 500 {
			return nil, 0, fmt.Errorf("%w: %s", errUpstreamUnavailable, result.Reason())
		}
	case mcpprobe.Redirect, mcpprobe.NotMCP:
	}
	return nil, 0, errors.New(result.Reason())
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
		tool, err := a.scrub.tool(wire)
		if err != nil {
			return err
		}
		size := len(tool.Description) + len(tool.InputSchema) + len(tool.Annotations)
		a.bytes += len(tool.Name) + size
		if size > maxToolBytes || a.bytes > maxCatalogBytes {
			return errCatalogTooLarge
		}
		a.tools = append(a.tools, tool)
	}
	return nil
}

// freeText are the keys whose string values are prose, which masking
// leaves meaning the same. Every other string is refused when it holds a
// stored value, and so is every string under a key of literals.
var (
	freeText = map[string]bool{"description": true, "title": true}
	literals = map[string]bool{"enum": true, "const": true, "default": true, "examples": true}
	// namedSchemas are the keywords whose object maps names to schemas.
	namedSchemas = map[string]bool{"properties": true, "patternProperties": true, "$defs": true, "definitions": true, "dependentSchemas": true}
)

// minSecretPart is the shortest path segment or query value of a
// resource that counts as a secret on its own. A shorter one, such as
// mcp or 1, would mask or refuse every tool that holds it, and is too
// short to be a credential.
const minSecretPart = 8

// scrubber removes a static connection's stored values from what its
// server lists (Spec 095 Credentials).
type scrubber struct {
	// masker finds the parts, which match anywhere: the values, and each
	// path segment and query value of at least 8 bytes. It also finds each
	// as JSON escapes it.
	masker *masking.Masker
	// wholes are the resource's whole path past its host and its whole
	// query, as written and decoded; they match where they end at a token
	// boundary.
	wholes []string
}

// newScrubber returns a scrubber of cred's values and of its resource: the
// whole path past the host and the whole query, and each path segment and
// query value, as written and decoded, of at least 8 bytes.
func newScrubber(cred connection.StaticCredential) *scrubber {
	// HTTP sends a value without its outer spaces and tabs, so a server
	// can echo that form.
	parts := []string{cred.Token, textproto.TrimString(cred.Token)}
	for _, v := range cred.Headers {
		parts = append(parts, v, textproto.TrimString(v))
	}
	var wholes []string
	addPart := func(raw string, unescape func(string) (string, error)) {
		forms := []string{raw}
		if decoded, err := unescape(raw); err == nil {
			forms = append(forms, decoded)
		}
		for _, form := range forms {
			if len(form) >= minSecretPart {
				parts = append(parts, form)
			}
		}
	}
	addWhole := func(raw string, unescape func(string) (string, error)) {
		wholes = append(wholes, raw)
		if decoded, err := unescape(raw); err == nil && decoded != raw {
			wholes = append(wholes, decoded)
		}
	}
	if u, err := url.Parse(cred.Resource); err == nil {
		if path := u.EscapedPath(); strings.Trim(path, "/") != "" {
			addWhole(path, url.PathUnescape)
			for segment := range strings.SplitSeq(path, "/") {
				addPart(segment, url.PathUnescape)
			}
		}
		if u.RawQuery != "" {
			addWhole("?"+u.RawQuery, url.QueryUnescape)
			// Each value counts as it is written between "&" and as
			// decoded, also where url.ParseQuery would drop its pair, such
			// as one with a ";".
			for pair := range strings.SplitSeq(u.RawQuery, "&") {
				_, value, _ := strings.Cut(pair, "=")
				addPart(value, url.QueryUnescape)
			}
		}
	}
	return &scrubber{masker: masking.NewValueMasker(parts), wholes: wholes}
}

// mask returns text with every part and every whole that ends at a token
// boundary replaced: the end of text, or a byte other than a letter, a
// digit, or one of "-._~:". So the path /mcp masks a link to /mcp/docs
// but leaves the word mcp and the name mcp_search alone.
func (s *scrubber) mask(text string) string {
	for _, whole := range s.wholes {
		var out strings.Builder
		rest := text
		for {
			at := strings.Index(rest, whole)
			if at < 0 {
				break
			}
			end := at + len(whole)
			if end == len(rest) || !tokenByte(rest[end]) {
				out.WriteString(rest[:at])
				out.WriteString(masking.DefaultMaskString)
			} else {
				out.WriteString(rest[:end])
			}
			rest = rest[end:]
		}
		out.WriteString(rest)
		text = out.String()
	}
	return s.masker.MaskString(text)
}

func (s *scrubber) holds(text string) bool {
	return s.mask(text) != text
}

// tokenByte reports whether c continues a token: a letter, a digit, or one
// of "-._~:". Any other byte, such as "/", bounds one.
func tokenByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~:", c) >= 0
}

// tool returns wire with the stored values masked in its description and
// in the free text of its schema and annotations, or fails with
// catalog_unsafe when one is anywhere else.
func (s *scrubber) tool(wire wireTool) (connection.Tool, error) {
	if s.holds(wire.Name) {
		return connection.Tool{}, errCatalogUnsafe
	}
	schema, err := s.scrubJSON(wire.InputSchema)
	if err != nil {
		return connection.Tool{}, err
	}
	annotations, err := s.scrubJSON(wire.Annotations)
	if err != nil {
		return connection.Tool{}, err
	}
	return connection.Tool{
		Name:        wire.Name,
		Description: s.mask(wire.Description),
		InputSchema: schema,
		Annotations: annotations,
	}, nil
}

// scrubJSON returns raw with the stored values masked in its free text. Keys,
// and every other string, such as one under enum, const, pattern, $ref,
// $id, default, or examples, are refused when they hold a stored value.
func (s *scrubber) scrubJSON(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil, errStaticNotMCP
	}
	v, err := s.value(v, false, false)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, errStaticNotMCP
	}
	return out, nil
}

// value scrubs v, a string of free text when free is set. Under literal,
// nothing is free text. A number is never free text, so one that holds a
// stored value is refused.
func (s *scrubber) value(v any, free, literal bool) (any, error) {
	switch v := v.(type) {
	case json.Number:
		if s.holds(v.String()) {
			return nil, errCatalogUnsafe
		}
	case string:
		switch {
		case !s.holds(v):
			return v, nil
		case free && !literal:
			return s.mask(v), nil
		}
		return nil, errCatalogUnsafe
	case []any:
		for i, item := range v {
			scrubbed, err := s.value(item, false, literal)
			if err != nil {
				return nil, err
			}
			v[i] = scrubbed
		}
	case map[string]any:
		for key, item := range v {
			if s.holds(key) {
				return nil, errCatalogUnsafe
			}
			if schemas, ok := item.(map[string]any); ok && namedSchemas[key] && !literal {
				if err := s.names(schemas); err != nil {
					return nil, err
				}
				continue
			}
			scrubbed, err := s.value(item, freeText[key], literal || literals[key])
			if err != nil {
				return nil, err
			}
			v[key] = scrubbed
		}
	}
	return v, nil
}

// names scrubs schemas, a map from names to schemas, such as properties.
// Each name is refused when it holds a stored value, and is no keyword,
// so a property named default is a schema like any other.
func (s *scrubber) names(schemas map[string]any) error {
	for name, schema := range schemas {
		if s.holds(name) {
			return errCatalogUnsafe
		}
		scrubbed, err := s.value(schema, false, false)
		if err != nil {
			return err
		}
		schemas[name] = scrubbed
	}
	return nil
}
