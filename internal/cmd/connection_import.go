// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

var (
	connectionRefreshTokenStdinFlag = commandLineFlag{
		name:   "refresh-token-stdin",
		usage:  "Read the refresh token from the first line of stdin",
		isBool: true,
	}
	connectionImportDeviceCodeFlag = commandLineFlag{
		name:   "device-code",
		usage:  "Reconnect later with a code entered on another device (RFC 8628); needs a public client and a device authorization URL",
		isBool: true,
	}
)

func connectionImportCommand() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "import <name>",
		Short: "Move an existing refresh token into a new connection",
		Long: `Move an existing refresh token, such as the one a mail account's oauth
block holds, into a new oauth2 connection, with no new consent.

The connection uses an oauth2 app that an admin registered for the client
the token was issued to, named with --app. The server fetches a token with
the refresh token once, and reads the account and granted scopes from the
answer. A token that the server refuses, or that another connection holds,
fails the import, and nothing is stored.

Replace every oauth block that holds the token with connection: and the
connection's name. A copy left behind refreshes on its own and stops
working when its token expires; with a provider that revokes reused
tokens, the two copies can break each other.`,
		Example: `  dagu connection import ops-mail --app mail-client --scopes openid,email,https://mail.google.com/ \
      --bound-host imap.gmail.com --bound-host smtp.gmail.com --refresh-token-stdin < token.txt`,
		Args: cobra.ExactArgs(1),
	}, []commandLineFlag{
		connectionAppFlag, connectionScopesFlag, connectionBoundHostFlag, connectionImportDeviceCodeFlag,
		connectionRefreshTokenStdinFlag, connectionWorkspaceFlag,
	}, func(ctx *Context, c *connectionCLI, args []string) error {
		req, err := importRequestOf(ctx, args[0])
		if err != nil {
			return err
		}
		return c.importConnection(ctx, req)
	})
}

// importRequest is what 'connection import' was given.
type importRequest struct {
	name       string
	appRef     string
	scopes     []string
	boundHosts []string
	grant      api.ImportConnectionRequestGrant
	tokenStdin bool
}

func importRequestOf(ctx *Context, name string) (importRequest, error) {
	req := importRequest{name: name, grant: api.ImportConnectionRequestGrantAuthorizationCode}
	flags := ctx.Command.Flags()
	appRef, err := ctx.StringParam(connectionAppFlag.name)
	if err != nil {
		return req, err
	}
	scopes, err := ctx.StringParam(connectionScopesFlag.name)
	if err != nil {
		return req, err
	}
	hosts, err := flags.GetStringArray(connectionBoundHostFlag.name)
	if err != nil {
		return req, err
	}
	deviceCode, err := flags.GetBool(connectionImportDeviceCodeFlag.name)
	if err != nil {
		return req, err
	}
	if req.tokenStdin, err = flags.GetBool(connectionRefreshTokenStdinFlag.name); err != nil {
		return req, err
	}
	req.appRef = strings.TrimSpace(appRef)
	req.scopes = splitList(scopes)
	req.boundHosts = splitList(strings.Join(hosts, ","))
	if deviceCode {
		req.grant = api.ImportConnectionRequestGrantDeviceCode
	}
	var missing []string
	for _, f := range []struct {
		name  string
		empty bool
	}{
		{connectionAppFlag.name, req.appRef == ""},
		{connectionScopesFlag.name, len(req.scopes) == 0},
		{connectionBoundHostFlag.name, len(req.boundHosts) == 0},
	} {
		if f.empty {
			missing = append(missing, "--"+f.name)
		}
	}
	if len(missing) > 0 {
		return req, fmt.Errorf("pass %s", strings.Join(missing, ", "))
	}
	return req, nil
}

// importConnection imports the refresh token that the request reads into
// a new connection, and says which oauth blocks to replace with it.
func (c *connectionCLI) importConnection(ctx context.Context, req importRequest) error {
	app, err := c.findApp(ctx, req.appRef)
	if err != nil {
		return err
	}
	if app.Provider != api.ConnectionProviderNameOauth2 {
		return fmt.Errorf("OAuth app %s is a %s app; an import takes an oauth2 app", app.Name, app.Provider)
	}
	token, err := c.refreshToken(ctx, req.tokenStdin)
	if err != nil {
		return err
	}
	imported, err := c.client.importConnection(ctx, c.workspace, req.name, api.ImportConnectionRequest{
		App:          app.Id,
		Grant:        &req.grant,
		Scopes:       req.scopes,
		BoundHosts:   req.boundHosts,
		RefreshToken: &token,
	})
	if isRemoteStatus(err, http.StatusBadGateway) {
		// The message holds the token endpoint's text.
		return errors.New(printable(err.Error()))
	}
	if err != nil {
		return err
	}
	conn := imported.Connection
	if account := derefString(conn.Account); account != "" {
		// The account comes from the provider's ID token, which may hold
		// control characters.
		c.term.printf("Imported connection %s, signed in as %s.\n", conn.Name, printable(account))
	} else {
		c.term.printf("Imported connection %s. The server names no account; ask for the openid scope to see it.\n", conn.Name)
	}
	if len(imported.Duplicates) > 0 {
		c.term.printf("Warning: %s in this workspace hold the same account through the same client.\n", strings.Join(imported.Duplicates, ", "))
	}
	c.term.printf(`Replace every oauth block that holds this refresh token with:
  connection: %s
A copy left behind refreshes on its own and stops working when its token expires.
With a provider that revokes reused tokens, the two copies can break each other.
`, conn.Name)
	return nil
}

// refreshToken reads the refresh token to import: from stdin with
// --refresh-token-stdin, or without echo on a terminal, which asks for it
// either way.
func (c *connectionCLI) refreshToken(ctx context.Context, fromStdin bool) (string, error) {
	switch {
	case c.term.interactive:
		c.term.printf("Refresh token, not shown: ")
	case !fromStdin:
		return "", fmt.Errorf("pass --%s with the token on stdin, or run the command on a terminal to be asked for it", connectionRefreshTokenStdinFlag.name)
	}
	token, err := c.term.readSecret(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to read the refresh token: %w", err)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", errors.New("the refresh token is empty")
	}
	return token, nil
}
