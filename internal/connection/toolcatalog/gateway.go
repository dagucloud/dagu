// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog

import (
	"context"
	"errors"
	"fmt"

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
)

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
}

// NewGatewayMCPLister returns a lister that takes tokens from source and
// sends requests with client.
func NewGatewayMCPLister(source broker.Source, client *mcpprobe.Client) *GatewayMCPLister {
	return &GatewayMCPLister{source: source, client: client}
}

// ListGateway lists the tools of conn's server with a token that stays
// valid for broker.StepMinTTL. A 401 reports the token to the source once
// and lists again with the token that the source returns, as Spec 107
// Rejected Tokens states. The catalog holds at most 1,000 tools and 8 MiB,
// names included, and each tool at most 64 KiB besides its name. Each token
// is masked in free text, and a listing that holds one elsewhere fails with
// catalog_unsafe.
func (l *GatewayMCPLister) ListGateway(ctx context.Context, conn *connection.Connection, current func(context.Context) error) ([]connection.Tool, error) {
	token, _, err := l.source.Token(ctx, conn, "", broker.StepMinTTL)
	if err != nil {
		return nil, err
	}
	var sent []string
	for {
		sent = append(sent, token)
		cred := connection.StaticCredential{Resource: conn.Resource, Token: token}
		a := &assembly{scrub: newTokenScrubber(cred, sent)}
		result, err := l.client.List(ctx, cred, current, a.add)
		if err != nil {
			return nil, err
		}
		if result.Outcome != mcpprobe.Rejected {
			return a.tools, listingFailure(result)
		}
		if len(sent) > 1 {
			return nil, errAuthRejected
		}
		if token, _, err = l.source.Rejected(ctx, conn, "", token, broker.StepMinTTL); err != nil {
			return nil, err
		}
	}
}

// newTokenScrubber returns a scrubber of cred's resource and of each token
// in tokens.
func newTokenScrubber(cred connection.StaticCredential, tokens []string) *scrubber {
	s := newScrubber(cred)
	if extra := tokens[:len(tokens)-1]; len(extra) > 0 {
		s.parts = append(s.parts, escapedForms(extra)...)
	}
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
	case mcpprobe.Rejected, mcpprobe.Redirect, mcpprobe.NotMCP:
	}
	return errors.New(result.Reason())
}
