// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/mcp"
)

// inlineAttempt is the gateway of an attempt that serves the inline entries
// of the step's mcp_servers in the step's process, local or on a worker
// (Spec 090 "MCP servers"), and passes every connection to the gateway of
// the run. An inline entry has no connection record, so no status,
// rotation, or account applies to it.
type inlineAttempt struct {
	runctx.MCPAttempt
	// servers maps the connection that stands for each inline entry to
	// its server.
	servers map[*connection.Connection]*toolcatalog.InlineServer
	// client is the MCP client of the inline servers.
	client *mcpprobe.Client
	// cli marks a step whose CLI reaches the gateway, which an inline entry
	// may hand no secret.
	cli bool
}

var _ runctx.MCPAttendedTools = (*inlineAttempt)(nil)

func newInlineAttempt(base runctx.MCPAttempt, cli bool) *inlineAttempt {
	return &inlineAttempt{
		MCPAttempt: base,
		servers:    make(map[*connection.Connection]*toolcatalog.InlineServer),
		client:     mcpprobe.New(nil).WithPlainHTTP(),
		cli:        cli,
	}
}

// errCLIInlineSecret refuses a secret in an inline entry of a CLI step.
var errCLIInlineSecret = errors.New("an inline entry of mcp_servers on a CLI step cannot use a secret, because the CLI of the step would hold it; add an mcp connection for a server that needs a key")

// open resolves the url and the header values of server, an inline entry,
// and returns the connection that stands for it in the attempt. An error
// names a reference that has no value, and never the url or a header value.
func (a *inlineAttempt) open(ctx context.Context, server ir.MCPServer) (*connection.Connection, error) {
	fail := func(err error) error { return fmt.Errorf("mcp_servers: inline entry %q: %w", server.Name, err) }
	var secrets []string
	resolve := func(path, raw string) (string, error) {
		text, inserted, err := runtime.Interpolate(ctx, raw)
		if err != nil {
			return "", fmt.Errorf("%s: %w", path, err)
		}
		for _, in := range inserted {
			if in.Secret {
				secrets = append(secrets, in.Value)
			}
		}
		return text, nil
	}
	url, err := resolve("url", server.URL)
	if err != nil {
		return nil, fail(err)
	}
	resolved := make(map[string]string, len(server.Headers))
	for name, value := range server.Headers {
		if resolved[name], err = resolve("headers."+name, value); err != nil {
			return nil, fail(err)
		}
	}
	// A value derived from a secret, such as a variable of the step set to
	// ${API_KEY}, reaches the text without a secret lookup.
	secrets = append(secrets, heldSecrets(ctx, url, resolved)...)
	if a.cli && len(secrets) > 0 {
		return nil, fail(errCLIInlineSecret)
	}
	if err := connection.ValidateInlineURL(url); err != nil {
		return nil, fail(err)
	}
	headers, err := connection.ValidateInlineHeaders(resolved)
	if err != nil {
		return nil, fail(err)
	}
	conn := &connection.Connection{
		Name:     server.Name,
		Provider: connection.ProviderMCP,
		Grant:    connection.GrantStatic,
		Resource: connection.ResourceOrigin(url),
	}
	a.servers[conn] = toolcatalog.NewInlineServer(a.client, url, headers, secrets)
	return conn, nil
}

// heldSecrets returns each value of the step's secrets, the set that the
// step's output masker uses, that url or a header value holds.
func heldSecrets(ctx context.Context, url string, headers map[string]string) []string {
	texts := append([]string{url}, slices.Collect(maps.Values(headers))...)
	var held []string
	for _, secret := range runtime.GetEnv(ctx).Scope.AllSecrets() {
		if secret != "" && slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, secret) }) {
			held = append(held, secret)
		}
	}
	return held
}

// Tools lists the tools of an inline entry's server.
func (a *inlineAttempt) Tools(ctx context.Context, conn *connection.Connection) (*connection.Catalog, error) {
	server, ok := a.servers[conn]
	if !ok {
		return a.MCPAttempt.Tools(ctx, conn)
	}
	listedAt := time.Now()
	tools, err := server.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("inline entry %q: %w", conn.Name, err)
	}
	return &connection.Catalog{ListedAt: listedAt, Tools: tools}, nil
}

// Account returns no account for an inline entry, which has none.
func (a *inlineAttempt) Account(ctx context.Context, conn *connection.Connection, generation int64) (string, error) {
	if _, ok := a.servers[conn]; ok {
		return "", nil
	}
	return a.MCPAttempt.Account(ctx, conn, generation)
}

// Check lets every call of an inline entry through: no stored state can
// change under it.
func (a *inlineAttempt) Check(ctx context.Context, conn *connection.Connection, generation int64) error {
	if _, ok := a.servers[conn]; ok {
		return nil
	}
	return a.MCPAttempt.Check(ctx, conn, generation)
}

// Call sends one tools/call to an inline entry's server, which a 401 fails
// with auth_rejected, sending nothing again.
func (a *inlineAttempt) Call(ctx context.Context, conn *connection.Connection, generation int64, tool string, args json.RawMessage) (*runctx.MCPResult, error) {
	server, ok := a.servers[conn]
	if !ok {
		return a.MCPAttempt.Call(ctx, conn, generation, tool, args)
	}
	call := mcp.GatewayCall{
		Access:     inlineAccess{InlineCall: server.Call(), name: conn.Name},
		Connection: conn.Name,
		Tool:       tool,
		Arguments:  args,
	}
	return call.Run(ctx)
}

// Attended reports what the run's gateway reports of a connection, and
// nothing of an inline entry, whose unattended the step alone decides.
func (a *inlineAttempt) Attended(conn *connection.Connection, tool string) bool {
	if _, ok := a.servers[conn]; ok {
		return false
	}
	attended, ok := a.MCPAttempt.(runctx.MCPAttendedTools)
	return ok && attended.Attended(conn, tool)
}

// inlineAccess is a call's access to an inline entry's server.
type inlineAccess struct {
	*toolcatalog.InlineCall
	name string
}

// Rejected gives a 401 the outcome auth_rejected: an inline entry has no
// status to change, and its headers stay as the step resolved them.
func (a inlineAccess) Rejected(context.Context) error {
	return &runctx.MCPCallError{Outcome: runctx.MCPAuthRejected,
		Text: fmt.Sprintf("the server rejected the headers of the inline entry %q", a.name)}
}
