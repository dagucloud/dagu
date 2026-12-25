// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/secret"
)

// ErrDisabled refuses a connection that a run declares while the
// experimental_connections switch is off.
var ErrDisabled = errors.New("connections are not enabled; set experimental_connections: true to use them")

// Admit checks that a run of a DAG in workspace may use the connection
// named name from consumers, calling servers through it as MCP servers and
// sending its token to origins, each a URL or its scheme and host. It fails
// with an error that names the connection when the workspace has no such
// connection, or when Connection.Admit fails.
//
// An empty workspace is that of DAGs without a workspace label, whose
// connections are in secret.GlobalWorkspace. No other workspace falls back
// to it.
func Admit(ctx context.Context, store Store, workspace, name string, consumers []Consumer, servers, origins []string) error {
	key := Key{Workspace: secret.NormalizeWorkspace(workspace), Name: name}
	conn, err := store.Get(ctx, key)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: %q in %s", ErrNotFound, name, describeWorkspace(key.Workspace))
	}
	if err != nil {
		return fmt.Errorf("connection %q: %w", name, err)
	}
	return conn.Admit(ctx, store, consumers, servers, origins)
}

// Admit checks that a run may use c from consumers, calling servers through
// it as MCP servers and sending its token to origins, each a URL or its
// scheme and host. It fails with an error that names c when a server is not
// one of its services or its preset has no MCP server, when an mcp
// connection is given a server, when a Google MCP server on a connection
// that signs in a user needs an app with Agent set, or when an origin is
// not HTTPS on one of its bound hosts.
//
// A model connection takes only model consumers: it fails with
// ErrModelConnection for any other consumer, or none, and with
// ErrProtocolMismatch for a model consumer that it serves no protocol of.
// A connection of another provider fails with ErrNotModelConnection for a
// model consumer. A static mcp connection takes only mcp_servers: it fails
// with ErrStaticConnection for any other consumer, or none. mcp_servers
// takes only an mcp connection. An identity connection takes only the
// consumer identity: it fails with ErrIdentityConnection for any other
// consumer, or none, and a connection of another provider fails with
// ErrNotIdentityConnection for that consumer. A connection that Dagu Cloud
// holds serves git sync and no run.
//
// Admit reads c's app from store only for the agent check, and reads no
// token: a connection that is pending, needs reconnecting, or uses an
// invalid app passes, and fails when a step asks for its token.
func (c *Connection) Admit(ctx context.Context, store Store, consumers []Consumer, servers, origins []string) error {
	name := c.Name
	// Dagu Cloud hands out such a connection's tokens to git sync alone.
	if c.Provider.CloudHeld() {
		return fmt.Errorf("connection %q: a %s connection serves only git sync", name, c.Provider)
	}
	if err := c.admitIdentity(consumers); err != nil {
		return err
	}
	// The consumer identity names no server and sends to no URL.
	if c.Provider.WorkloadIdentity() {
		return nil
	}
	if c.Grant == GrantStatic {
		return c.admitStatic(consumers)
	}
	if err := c.admitConsumers(consumers); err != nil {
		return err
	}
	if c.Provider != ProviderMCP && slices.ContainsFunc(consumers, isMCPServers) {
		return fmt.Errorf("connection %q: mcp_servers takes only an %s connection, not one of the provider %s", name, ProviderMCP, c.Provider)
	}
	// Model consumers name no server and send to no URL of their own.
	if c.Provider.HoldsModelKey() {
		return nil
	}
	for _, raw := range origins {
		if err := c.admitURL(raw); err != nil {
			return fmt.Errorf("connection %q: %w", name, err)
		}
	}
	if c.Provider.ResourceBound() && len(servers) > 0 {
		return fmt.Errorf("connection %q: an %s connection calls its one MCP server and takes no server (%s)", name, c.Provider, strings.Join(servers, ", "))
	}
	var agentServer string
	for _, server := range servers {
		if !slices.ContainsFunc(c.Services, func(svc Service) bool { return svc.Name == server }) {
			return fmt.Errorf("connection %q: server %q is not one of its services (%s)", name, server, serviceNames(c.Services))
		}
		// A service of a provider with presets is called through mcp.call
		// only when its preset names an MCP server.
		if c.Provider.usesPresets() {
			if p, ok := LookupPreset(c.Provider, server); !ok || p.MCPURL == "" {
				return fmt.Errorf("connection %q: service %q has no MCP server", name, server)
			}
		}
		if agentServer == "" && c.needsAgent(server) {
			agentServer = server
		}
	}
	if agentServer == "" {
		return nil
	}
	app, err := store.GetApp(ctx, c.App)
	if err != nil {
		return fmt.Errorf("connection %q: %w", name, err)
	}
	if !app.Agent {
		return fmt.Errorf("connection %q: app %q lacks the agent flag, which Google MCP server %q needs on a connection that signs in a user", name, app.Name, agentServer)
	}
	return nil
}

// admitURL reports why c's token may not be sent to the URL raw. The error
// names the URL's scheme and host only, since its path or query may carry
// values the author did not mean to show.
func (c *Connection) admitURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	switch {
	case err != nil || u.Host == "":
		return errors.New("an http.request URL is not an absolute URL")
	case !strings.EqualFold(u.Scheme, "https"):
		return fmt.Errorf("http.request URL %s://%s is not HTTPS", u.Scheme, u.Host)
	case !c.BindsURL(u):
		return fmt.Errorf("http.request URL host %s is not one of its bound hosts (%s)", u.Host, cmp.Or(strings.Join(c.AllBoundHosts(), ", "), "none"))
	}
	return nil
}

// needsAgent reports whether calling service as an MCP server through c
// needs an app with Agent set: a preset with an MCP server, of a provider
// that needs the agent flag, on a connection that signs in a user.
func (c *Connection) needsAgent(service string) bool {
	if !c.Provider.needsAgentFlag() || !c.Grant.signsInUser() {
		return false
	}
	p, ok := LookupPreset(c.Provider, service)
	return ok && p.MCPURL != ""
}

func describeWorkspace(workspace string) string {
	if workspace == secret.GlobalWorkspace {
		return "the connections of DAGs without a workspace label"
	}
	return fmt.Sprintf("workspace %q", workspace)
}

func serviceNames(services []Service) string {
	if len(services) == 0 {
		return "none"
	}
	names := make([]string, len(services))
	for i, svc := range services {
		names[i] = svc.Name
	}
	return strings.Join(names, ", ")
}
