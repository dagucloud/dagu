// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

var (
	connectionURLFlag = commandLineFlag{
		name:  "url",
		usage: "The MCP server's URL, such as https://mcp.example.com/mcp",
	}
	connectionClientFlag = commandLineFlag{
		name:  "client",
		usage: "cimd to use this server's Client ID Metadata Document, which the authorization server must reach at the public URL, or dcr to register a client (default: cimd when possible)",
	}
)

func connectionAddMCPCommand() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "mcp [name]",
		Short: "Add a connection to any remote MCP server",
		Long: `Add a connection to a remote MCP server that follows the MCP
authorization spec, and sign in its account.

The server finds the MCP server's authorization server and picks its
client: this server's Client ID Metadata Document when the authorization
server takes one and this server has a public HTTPS URL, else a client
it registers for this connection alone. --client picks one: use dcr when
the authorization server cannot reach the public URL. An authorization
server that
takes neither needs a client registered there: --app names the mcp app
an admin added for it. The URL must be HTTPS. On a terminal, the command
asks for what is missing.

mcp.call then calls the server with 'connection: <name>' and no server.`,
		Example: `  dagu connection add mcp linear --url https://mcp.linear.app/mcp
  dagu connection add mcp tracker --url https://mcp.example.com/mcp --app tracker-client --no-browser`,
		Args: cobra.MaximumNArgs(1),
	}, []commandLineFlag{
		connectionURLFlag, connectionAppFlag, connectionClientFlag, connectionScopesFlag, connectionNoBrowserFlag, connectionWorkspaceFlag,
	}, func(ctx *Context, c *connectionCLI, args []string) error {
		req := mcpAddRequest{}
		if len(args) > 0 {
			req.name = args[0]
		}
		for name, dst := range map[string]*string{
			connectionURLFlag.name: &req.url, connectionAppFlag.name: &req.appRef, connectionClientFlag.name: &req.client,
		} {
			v, err := ctx.StringParam(name)
			if err != nil {
				return err
			}
			*dst = strings.TrimSpace(v)
		}
		var err error
		if req.scopes, err = scopesOf(ctx.Command); err != nil {
			return err
		}
		if req.noBrowser, err = ctx.Command.Flags().GetBool(connectionNoBrowserFlag.name); err != nil {
			return err
		}
		return c.addMCP(ctx, req)
	})
}

// mcpAddRequest is what 'connection add mcp' was given.
type mcpAddRequest struct {
	name      string
	url       string
	appRef    string
	scopes    []string
	client    string
	noBrowser bool
}

// addMCP creates an mcp connection, on the client that the server picks or
// registers, or on the app --app names, and signs in its account.
func (c *connectionCLI) addMCP(ctx context.Context, req mcpAddRequest) error {
	if err := c.completeMCPRequest(ctx, &req); err != nil {
		return err
	}
	body := api.CreateConnectionRequest{Name: req.name, Resource: &req.url, Services: []api.ConnectionServiceRequest{}}
	if req.client != "" {
		client := api.CreateConnectionRequestClient(req.client)
		if !client.Valid() || req.appRef != "" {
			return fmt.Errorf("--%s must be cimd or dcr, and is not taken with --app", connectionClientFlag.name)
		}
		body.Client = &client
	}
	if req.appRef != "" {
		app, err := c.findApp(ctx, req.appRef)
		if err != nil {
			return err
		}
		if app.Provider != api.ConnectionProviderNameMcp {
			return fmt.Errorf("OAuth app %s is a %s app, not an mcp one", app.Name, app.Provider)
		}
		body.App = &app.Id
	}
	if len(req.scopes) > 0 {
		body.Scopes = &req.scopes
	}
	conn, err := c.client.createConnection(ctx, c.workspace, body)
	if err != nil {
		return err
	}
	app, err := c.client.oauthApp(ctx, conn.App)
	if err != nil {
		return c.notConnected(conn, fmt.Errorf("failed to read the OAuth app of connection %s: %w", conn.Name, err))
	}
	return c.connect(ctx, conn, app, connectOptions{noBrowser: req.noBrowser})
}

// completeMCPRequest asks on a terminal for the name and the URL when they
// are missing, and fails without a terminal.
func (c *connectionCLI) completeMCPRequest(ctx context.Context, req *mcpAddRequest) error {
	if req.name != "" && req.url != "" {
		return nil
	}
	if !c.term.interactive {
		return fmt.Errorf("pass a connection name and --%s, or run the command on a terminal to be asked for them", connectionURLFlag.name)
	}
	for _, q := range []struct {
		dst      *string
		question string
	}{{&req.name, "Connection name"}, {&req.url, "MCP server URL"}} {
		for *q.dst == "" {
			v, err := c.term.ask(ctx, q.question, "")
			if err != nil {
				return err
			}
			*q.dst = strings.TrimSpace(v)
		}
	}
	return nil
}
