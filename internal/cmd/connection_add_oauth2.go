// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v3/api/v1"
)

var (
	connectionScopesFlag = commandLineFlag{
		name:          "scopes",
		usage:         "Scopes to ask for, separated by commas or spaces (e.g., \"openid offline_access\" or openid,offline_access); repeat for more",
		isStringArray: true,
	}
	connectionBoundHostFlag = commandLineFlag{
		name:          "bound-host",
		usage:         "Host that may receive the token, as hostname or host:port; repeat for each",
		isStringArray: true,
	}
	connectionGrantFlag = commandLineFlag{
		name:         "grant",
		defaultValue: string(api.CreateConnectionRequestGrantAuthorizationCode),
		usage:        "authorization_code, which signs in an account; device_code, which signs in with a code entered on another device, as --device-code does; or client_credentials, the client's own token (needs admin)",
	}
	connectionAuthorizeURLFlag = commandLineFlag{
		name:  "authorize-url",
		usage: "Register a new OAuth app (needs admin): the server's authorization endpoint",
	}
	connectionTokenURLFlag = commandLineFlag{
		name:  "token-url",
		usage: "Register a new OAuth app (needs admin): the server's token endpoint",
	}
	connectionRevokeURLFlag = commandLineFlag{
		name:  "revoke-url",
		usage: "For a new OAuth app: the server's revocation endpoint (RFC 7009), where a removed connection's refresh token is revoked",
	}
	connectionClientIDFlag = commandLineFlag{
		name:  "client-id",
		usage: "For a new OAuth app: the client ID",
	}
	connectionClientSecretStdinFlag = commandLineFlag{
		name:   "client-secret-stdin",
		usage:  "For a new OAuth app: read the client secret from the first line of stdin",
		isBool: true,
	}
	connectionClientTypeFlag = commandLineFlag{
		name:  "client-type",
		usage: "For a new OAuth app: web for the server's callback, or desktop for a listener on 127.0.0.1 (default: web when the server has a public URL)",
	}
	connectionNoPKCEFlag = commandLineFlag{
		name:   "no-pkce",
		usage:  "For a new OAuth app: turn PKCE off, for a server that rejects it",
		isBool: true,
	}
	connectionTokenAuthFlag = commandLineFlag{
		name:  "token-auth",
		usage: "For a new OAuth app: how the client sends its secret to the token endpoint, basic (HTTP Basic, the default) or post (in the form)",
	}
	connectionDeviceCodeFlag = commandLineFlag{
		name:   "device-code",
		usage:  "Sign in with a code entered on another device (RFC 8628), such as over SSH; needs a public client and a device authorization URL",
		isBool: true,
	}
	connectionDeviceURLFlag = commandLineFlag{
		name:  "device-url",
		usage: "For a new OAuth app: the server's device authorization endpoint, which --device-code needs",
	}
	connectionAuthParamFlag = commandLineFlag{
		name:          "auth-param",
		usage:         "For a new OAuth app: a parameter, as key=value, that its authorization URL carries, such as access_type=offline; repeat for more",
		isStringArray: true,
	}
)

// tokenAuthNames are the values --token-auth takes.
var tokenAuthNames = map[string]api.OAuthTokenAuth{
	"basic": api.OAuthTokenAuthClientSecretBasic,
	"post":  api.OAuthTokenAuthClientSecretPost,
}

func connectionAddOAuth2Command() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "oauth2 [name]",
		Short: "Add a connection to any OAuth 2.0 server",
		Long: `Add a connection to any OAuth 2.0 server: name the scopes to ask for and
the hosts that may receive the token.

The connection uses an oauth2 app: one an admin registered, named with
--app, or a new one that the endpoint and client flags register, which
needs admin. Every URL is HTTPS, or plain HTTP to a loopback address.
On a terminal, the command asks for what is missing, and reads the client
secret without echo. When --client-secret-stdin reads a redirected stdin,
the sign-in's questions are asked on the terminal, and without one the
command fails before it registers the app.

With the authorization_code grant, the command signs in an account as
'dagu connection add google' does. The server's ID token names the
account when the connection asks for the openid scope; otherwise the
connection has no account. With --device-code, a public client signs in
with a code that the person enters on any device, and the server waits
for that sign-in. With client_credentials, which needs admin, the server
returns the client's own token at once.

--auth-param adds a parameter that the new app's authorization URL
carries, such as access_type=offline. An app whose authorization URL is
on accounts.google.com sends access_type=offline and prompt=consent
unless --auth-param sets them.`,
		Example: `  dagu connection add oauth2 work-api --scopes read,offline_access \
      --bound-host api.example.com --authorize-url https://auth.example.com/authorize \
      --token-url https://auth.example.com/token --client-id dagu --client-secret-stdin
  dagu connection add oauth2 lab-api --device-code --scopes "read offline_access" \
      --bound-host api.example.com --device-url https://auth.example.com/device \
      --token-url https://auth.example.com/token --client-id dagu-cli
  dagu connection add oauth2 reports --grant client_credentials --app example \
      --scopes reports.read --bound-host reports.example.com`,
		Args: cobra.MaximumNArgs(1),
	}, []commandLineFlag{
		connectionScopesFlag, connectionBoundHostFlag, connectionGrantFlag, connectionDeviceCodeFlag, connectionAppFlag,
		connectionAuthorizeURLFlag, connectionTokenURLFlag, connectionRevokeURLFlag, connectionDeviceURLFlag, connectionClientIDFlag,
		connectionClientSecretStdinFlag, connectionClientTypeFlag, connectionNoPKCEFlag, connectionTokenAuthFlag,
		connectionAuthParamFlag, connectionNoBrowserFlag,
	}, func(ctx *Context, c *connectionCLI, args []string) error {
		req, err := oauth2AddRequestOf(ctx, args)
		if err != nil {
			return err
		}
		return c.addOAuth2(ctx, req)
	})
}

// oauth2AddRequest is what 'connection add oauth2' was given. The wizard
// asks for what is missing.
type oauth2AddRequest struct {
	name       string
	scopes     []string
	boundHosts []string
	grant      api.CreateConnectionRequestGrant
	appRef     string
	// The fields below register a new app when appRef is empty.
	endpoints   api.OAuthAppEndpoints
	clientID    string
	secretStdin bool
	clientType  api.OAuthClientType
	noPKCE      bool
	// tokenAuth is empty for the server's default.
	tokenAuth  api.OAuthTokenAuth
	authParams map[string]string
	noBrowser  bool
}

func oauth2AddRequestOf(ctx *Context, args []string) (oauth2AddRequest, error) {
	req := oauth2AddRequest{}
	if len(args) > 0 {
		req.name = args[0]
	}
	flags := ctx.Command.Flags()
	var grant, authorizeURL, tokenURL, revokeURL, deviceURL, clientType, tokenAuth string
	for name, dst := range map[string]*string{
		connectionGrantFlag.name: &grant, connectionAppFlag.name: &req.appRef,
		connectionAuthorizeURLFlag.name: &authorizeURL, connectionTokenURLFlag.name: &tokenURL,
		connectionRevokeURLFlag.name: &revokeURL, connectionDeviceURLFlag.name: &deviceURL,
		connectionClientIDFlag.name:   &req.clientID,
		connectionClientTypeFlag.name: &clientType, connectionTokenAuthFlag.name: &tokenAuth,
	} {
		v, err := ctx.StringParam(name)
		if err != nil {
			return req, err
		}
		*dst = strings.TrimSpace(v)
	}
	var err error
	var deviceCode bool
	for name, dst := range map[string]*bool{
		connectionClientSecretStdinFlag.name: &req.secretStdin,
		connectionNoPKCEFlag.name:            &req.noPKCE,
		connectionNoBrowserFlag.name:         &req.noBrowser,
		connectionDeviceCodeFlag.name:        &deviceCode,
	} {
		if *dst, err = flags.GetBool(name); err != nil {
			return req, err
		}
	}
	if req.boundHosts, err = flags.GetStringArray(connectionBoundHostFlag.name); err != nil {
		return req, err
	}
	req.boundHosts = splitList(strings.Join(req.boundHosts, ","))
	if req.scopes, err = scopesOf(ctx.Command); err != nil {
		return req, err
	}
	if req.authParams, err = authParamsOf(ctx.Command); err != nil {
		return req, err
	}

	req.grant = api.CreateConnectionRequestGrant(grant)
	if !req.grant.Valid() {
		return req, fmt.Errorf("--grant must be %s, %s, or %s", api.CreateConnectionRequestGrantAuthorizationCode,
			api.CreateConnectionRequestGrantDeviceCode, api.CreateConnectionRequestGrantClientCredentials)
	}
	if deviceCode {
		if flags.Changed(connectionGrantFlag.name) {
			return req, errors.New("pass --device-code or --grant, not both")
		}
		req.grant = api.CreateConnectionRequestGrantDeviceCode
	}
	req.clientType = api.OAuthClientType(clientType)
	switch {
	case req.grant == api.CreateConnectionRequestGrantDeviceCode && (clientType != "" || req.secretStdin):
		return req, errors.New("--device-code uses a public client, which takes no --client-type or client secret")
	case clientType != "" && req.clientType != api.OAuthClientTypeWeb && req.clientType != api.OAuthClientTypeDesktop:
		return req, errors.New("--client-type must be web or desktop")
	}
	if tokenAuth != "" {
		auth, ok := tokenAuthNames[tokenAuth]
		if !ok {
			return req, errors.New("--token-auth must be basic or post")
		}
		req.tokenAuth = auth
	}
	registers := authorizeURL != "" || tokenURL != "" || revokeURL != "" || deviceURL != "" || req.clientID != "" ||
		req.secretStdin || clientType != "" || req.noPKCE || tokenAuth != "" || len(req.authParams) > 0
	if req.appRef != "" && registers {
		return req, errors.New("pass --app, or the flags that register a new app, not both")
	}
	req.endpoints = api.OAuthAppEndpoints{
		AuthorizeUrl: nonEmpty(authorizeURL), TokenUrl: nonEmpty(tokenURL),
		RevokeUrl: nonEmpty(revokeURL), DeviceUrl: nonEmpty(deviceURL),
	}
	return req, nil
}

// addOAuth2 creates an oauth2 connection on an app, and signs in its
// account, or fetches the client's token for client_credentials.
func (c *connectionCLI) addOAuth2(ctx context.Context, req oauth2AddRequest) error {
	if err := c.completeOAuth2Request(ctx, &req); err != nil {
		return err
	}
	// The secret takes a redirected stdin, so the sign-in's questions are
	// asked on the process's terminal, which must open before an app is
	// registered.
	var prompts *connectionTerm
	if req.secretStdin && !c.term.interactive && req.grant == api.CreateConnectionRequestGrantAuthorizationCode {
		tty, closer, err := c.term.openTerminal()
		if err != nil {
			return fmt.Errorf("--client-secret-stdin reads stdin, so the sign-in's questions need a terminal, and none opened (%w). Run the command on a terminal, which asks for the client secret without echo", err)
		}
		defer func() { _ = closer.Close() }()
		prompts = tty
	}
	app, registered, err := c.oauth2App(ctx, &req)
	if err != nil {
		return err
	}
	if prompts != nil {
		c.term = prompts
	}
	conn, err := c.client.createConnection(ctx, api.CreateConnectionRequest{
		Name:       req.name,
		App:        &app.Id,
		Grant:      &req.grant,
		Services:   []api.ConnectionServiceRequest{},
		Scopes:     &req.scopes,
		BoundHosts: &req.boundHosts,
	})
	if isRemoteStatus(err, http.StatusForbidden) && req.grant == api.CreateConnectionRequestGrantClientCredentials {
		err = fmt.Errorf("%w\nA client_credentials connection acts as the OAuth app itself, so only an admin adds one. Ask an admin to add it", err)
	}
	if err != nil && registered {
		return c.unregister(app, err)
	}
	if err != nil {
		return err
	}
	opts := connectOptions{noBrowser: req.noBrowser}
	if registered {
		c.term.printf("Registered OAuth app %s (%s).\n", app.Name, app.Id)
		opts.registered = app
	}
	if req.grant == api.CreateConnectionRequestGrantClientCredentials {
		if err := c.reportFetched(conn); err != nil {
			return c.withRegistered(opts, conn, err)
		}
		return nil
	}
	return c.connect(ctx, conn, app, opts)
}

// reportFetched reports the token fetch of a client_credentials
// connection.
func (c *connectionCLI) reportFetched(conn *api.Connection) error {
	if conn.Status != api.ConnectionStatusConnected {
		// The reason is the token endpoint's text, which may hold control
		// characters.
		return fmt.Errorf("the token fetch failed: %s\nConnection %s stays pending. Fetch again with '%s', or remove it with '%s'",
			printable(derefString(conn.StatusReason)), conn.Name, c.command("reconnect", conn.Name), c.command("remove", conn.Name))
	}
	c.term.printf("Fetched the client's token. Connection %s is ready.\n", conn.Name)
	return nil
}

// completeOAuth2Request asks on a terminal for the name, scopes, and bound
// hosts, and for what a new app needs, when they are missing, and fails
// without a terminal.
func (c *connectionCLI) completeOAuth2Request(ctx context.Context, req *oauth2AddRequest) error {
	codeGrant := req.grant == api.CreateConnectionRequestGrantAuthorizationCode
	deviceGrant := req.grant == api.CreateConnectionRequestGrantDeviceCode
	questions := []struct {
		missing  bool
		flag     string
		question string
		answer   func(string)
	}{
		{req.name == "", "a connection name", "Connection name", func(v string) { req.name = v }},
		{len(req.scopes) == 0, "--scopes", "Scopes to ask for, separated by commas or spaces", func(v string) { req.scopes = splitScopes(v) }},
		{len(req.boundHosts) == 0, "--bound-host", "Hosts that may receive the token, comma-separated", func(v string) { req.boundHosts = splitList(v) }},
		{req.appRef == "" && codeGrant && req.endpoints.AuthorizeUrl == nil, "--authorize-url or --app", "Authorization endpoint URL", func(v string) { req.endpoints.AuthorizeUrl = nonEmpty(v) }},
		{req.appRef == "" && deviceGrant && req.endpoints.DeviceUrl == nil, "--device-url or --app", "Device authorization endpoint URL", func(v string) { req.endpoints.DeviceUrl = nonEmpty(v) }},
		{req.appRef == "" && req.endpoints.TokenUrl == nil, "--token-url or --app", "Token endpoint URL", func(v string) { req.endpoints.TokenUrl = nonEmpty(v) }},
		{req.appRef == "" && req.clientID == "", "--client-id or --app", "Client ID", func(v string) { req.clientID = v }},
	}
	var missing []string
	for _, q := range questions {
		if q.missing {
			missing = append(missing, q.flag)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if !c.term.interactive {
		return fmt.Errorf("pass %s, or run the command on a terminal to be asked for them", strings.Join(missing, ", "))
	}
	for _, q := range questions {
		for answered := !q.missing; !answered; {
			v, err := c.term.ask(ctx, q.question, "")
			if err != nil {
				return err
			}
			if v = strings.TrimSpace(v); v != "" {
				q.answer(v)
				answered = true
			}
		}
	}
	return nil
}

// oauth2App returns the app that --app names, or the one that the request
// registers, and whether it registered the app.
func (c *connectionCLI) oauth2App(ctx context.Context, req *oauth2AddRequest) (*api.OAuthApp, bool, error) {
	if req.appRef != "" {
		app, err := c.findApp(ctx, req.appRef)
		if err != nil {
			return nil, false, err
		}
		if app.Provider != api.ConnectionProviderNameOauth2 {
			return nil, false, fmt.Errorf("OAuth app %s is a %s app, not an oauth2 one", app.Name, app.Provider)
		}
		return app, false, nil
	}
	// The app belongs to the whole server, so its request names no
	// namespace, and the connection's namespace is checked before it.
	if err := c.client.checkNamespace(ctx); err != nil {
		return nil, false, err
	}
	secret, err := c.clientSecret(ctx, req)
	if err != nil {
		return nil, false, err
	}
	// The grant authenticates with the secret alone, so a public client
	// would be registered only to be refused.
	if secret == "" && req.grant == api.CreateConnectionRequestGrantClientCredentials {
		return nil, false, errors.New("a client_credentials connection needs a client secret")
	}
	clientType := req.clientType
	if clientType == "" {
		clientType = c.defaultClientType(ctx, req.grant)
	}
	pkce := !req.noPKCE
	var tokenAuth *api.OAuthTokenAuth
	if req.tokenAuth != "" {
		tokenAuth = &req.tokenAuth
	}
	var authParams *api.OAuthAuthorizationParams
	if len(req.authParams) > 0 {
		authParams = new(api.OAuthAuthorizationParams(req.authParams))
	}
	app, err := c.client.createOAuthApp(ctx, api.CreateOAuthAppRequest{
		Name:                req.name,
		Provider:            api.CreateOAuthAppRequestProviderOauth2,
		ClientId:            &req.clientID,
		ClientSecret:        nonEmpty(secret),
		ClientType:          &clientType,
		Endpoints:           &req.endpoints,
		Pkce:                &pkce,
		TokenAuth:           tokenAuth,
		AuthorizationParams: authParams,
	})
	if isRemoteStatus(err, http.StatusForbidden) {
		if req.grant == api.CreateConnectionRequestGrantClientCredentials {
			return nil, false, fmt.Errorf("%w\nA client_credentials connection, and its OAuth app, need admin. Ask an admin to add the connection", err)
		}
		return nil, false, fmt.Errorf("%w\nRegistering an OAuth app needs admin. Ask an admin to register it, then name it with --app", err)
	}
	if err != nil {
		return nil, false, err
	}
	return app, true, nil
}

// clientSecret reads the new app's client secret: from stdin with
// --client-secret-stdin, or without echo on a terminal, which asks for it
// either way. Without either, or for device code, the client is public and
// has none.
func (c *connectionCLI) clientSecret(ctx context.Context, req *oauth2AddRequest) (string, error) {
	switch {
	case req.grant == api.CreateConnectionRequestGrantDeviceCode:
		return "", nil
	case c.term.interactive:
		if req.grant == api.CreateConnectionRequestGrantClientCredentials {
			c.term.printf("Client secret, not shown: ")
		} else {
			c.term.printf("Client secret, not shown (leave empty for a public client): ")
		}
	case !req.secretStdin:
		return "", nil
	}
	secret, err := c.term.readSecret(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to read the client secret: %w", err)
	}
	secret = strings.TrimSpace(secret)
	// Off a terminal, the flag promises a secret, so an empty line is a
	// mistake, not a public client.
	if secret == "" && req.secretStdin && !c.term.interactive {
		return "", errors.New("--client-secret-stdin read an empty client secret")
	}
	return secret, nil
}

// defaultClientType returns public for device code, web when the server
// has a callback that a web client redirects to, or for
// client_credentials, which redirects nowhere, and desktop otherwise.
func (c *connectionCLI) defaultClientType(ctx context.Context, grant api.CreateConnectionRequestGrant) api.OAuthClientType {
	switch grant {
	case api.CreateConnectionRequestGrantDeviceCode:
		return api.OAuthClientTypePublic
	case api.CreateConnectionRequestGrantClientCredentials:
		return api.OAuthClientTypeWeb
	case api.CreateConnectionRequestGrantAuthorizationCode:
	case api.CreateConnectionRequestGrantApiKey, api.CreateConnectionRequestGrantNone, api.CreateConnectionRequestGrantStatic,
		api.CreateConnectionRequestGrantWorkloadIdentity:
		// The grants of a model, static mcp, or identity connection, which
		// add oauth2 never sends.
	}
	if resp, err := c.client.connectionProviders(ctx); err == nil {
		for _, r := range resp.Redirects {
			if r.Mode == api.ConnectionRedirectModeServerCallback {
				return api.OAuthClientTypeWeb
			}
		}
	}
	return api.OAuthClientTypeDesktop
}

// scopesOf returns the scopes that every --scopes of cmd names.
func scopesOf(cmd *cobra.Command) ([]string, error) {
	raw, err := cmd.Flags().GetStringArray(connectionScopesFlag.name)
	if err != nil {
		return nil, err
	}
	return splitScopes(strings.Join(raw, " ")), nil
}

// authParamsOf returns the parameters that every --auth-param of cmd
// names as key=value. The server checks the names and values.
func authParamsOf(cmd *cobra.Command) (map[string]string, error) {
	return flagPairs(cmd, connectionAuthParamFlag, "key=value")
}

// flagPairs returns the pairs that every value of the repeated flag of cmd
// names as key=value, split at the first '='. form shows the expected
// shape in errors. A pair without a key, or a key given twice, fails.
func flagPairs(cmd *cobra.Command, flag commandLineFlag, form string) (map[string]string, error) {
	raw, err := cmd.Flags().GetStringArray(flag.name)
	if err != nil {
		return nil, err
	}
	pairs := make(map[string]string, len(raw))
	for _, pair := range raw {
		key, value, ok := strings.Cut(pair, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, fmt.Errorf("--%s %q must be %s", flag.name, pair, form)
		}
		if _, dup := pairs[key]; dup {
			return nil, fmt.Errorf("--%s %s is given more than once", flag.name, key)
		}
		pairs[key] = value
	}
	return pairs, nil
}

// splitScopes returns the scopes in raw, separated by commas or
// whitespace, in order and without empty or repeated ones.
func splitScopes(raw string) []string {
	var out []string
	for _, scope := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if !slices.Contains(out, scope) {
			out = append(out, scope)
		}
	}
	return out
}

// splitList returns the comma-separated items of raw, trimmed, without
// empty ones.
func splitList(raw string) []string {
	var out []string
	for item := range strings.SplitSeq(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
