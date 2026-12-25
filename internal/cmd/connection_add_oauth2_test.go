// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

const testClientSecret = "oauth2-client-secret"

func testOAuth2App() api.OAuthApp {
	return api.OAuthApp{
		Id: "app-2", Name: "reports", Provider: api.ConnectionProviderNameOauth2,
		ClientId: new("dagu"), ClientType: new(api.OAuthClientTypeWeb), Pkce: true, Status: api.OAuthAppStatusOk,
	}
}

func testOAuth2Connection(name string, grant api.ConnectionGrant, status api.ConnectionStatus) api.Connection {
	return api.Connection{
		Name: name, Namespace: "ops", Provider: api.ConnectionProviderNameOauth2, App: "app-2", Grant: grant,
		Services: []api.ConnectionService{}, Scopes: []string{"reports.read"}, BoundHosts: []string{"reports.example.com"},
		Status: status,
	}
}

// A client_credentials connection registers its app from the endpoint and
// client flags, with the secret from stdin, and reports the token fetch
// that its create ran. Reconnecting fetches again. The secret is never
// printed.
func TestConnectionAddOAuth2ClientCredentials(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"POST /oauth-apps":                testOAuth2App(),
		"POST /connections":               testOAuth2Connection("reports", api.ConnectionGrantClientCredentials, api.ConnectionStatusConnected),
		"GET /connections/reports":        testOAuth2Connection("reports", api.ConnectionGrantClientCredentials, api.ConnectionStatusConnected),
		"POST /connections/reports/token": testOAuth2Connection("reports", api.ConnectionGrantClientCredentials, api.ConnectionStatusConnected),
	})
	c, out := testConnectionCLI(client, strings.NewReader(testClientSecret+"\n"), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{
		name: "reports", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
		grant:     api.CreateConnectionRequestGrantClientCredentials,
		endpoints: api.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token")},
		clientID:  "dagu", secretStdin: true, tokenAuth: api.OAuthTokenAuthClientSecretPost,
	})
	require.NoError(t, err, out.String())
	var app api.CreateOAuthAppRequest
	fake.body(t, "POST /oauth-apps", &app)
	assert.Equal(t, api.CreateOAuthAppRequestProviderOauth2, app.Provider)
	assert.Equal(t, "https://auth.example.com/token", *app.Endpoints.TokenUrl)
	assert.Equal(t, testClientSecret, *app.ClientSecret)
	assert.Equal(t, api.OAuthClientTypeWeb, *app.ClientType)
	assert.True(t, *app.Pkce)
	assert.Equal(t, api.OAuthTokenAuthClientSecretPost, *app.TokenAuth)
	var conn api.CreateConnectionRequest
	fake.body(t, "POST /connections", &conn)
	assert.Equal(t, api.CreateConnectionRequestGrantClientCredentials, *conn.Grant)
	assert.Equal(t, []string{"reports.read"}, *conn.Scopes)
	assert.Equal(t, []string{"reports.example.com"}, *conn.BoundHosts)
	assert.Empty(t, conn.Services)
	assert.Contains(t, out.String(), "Fetched the client's token. Connection reports is ready.")

	require.NoError(t, c.reconnect(context.Background(), "reports", true))
	assert.Contains(t, fake.sent(), "POST /connections/reports/token?namespace=ops&project=ops")
	assert.NotContains(t, out.String(), testClientSecret)
}

// With --device-code, the command registers a public client with the
// device URL and no secret, starts the sign-in in device_code mode, prints
// where to enter the code and the code itself, and confirms the account
// once the server's poll receives it. No redirect URI is shown.
func TestConnectionAddOAuth2DeviceCode(t *testing.T) {
	t.Parallel()
	app := testOAuth2App()
	app.ClientType = new(api.OAuthClientTypePublic)
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"POST /oauth-apps":  app,
		"POST /connections": testOAuth2Connection("lab", api.ConnectionGrantDeviceCode, api.ConnectionStatusPending),
		"POST /connections/lab/authorization": api.ConnectionAuthorizationStart{
			Session: "session-1", Mode: api.ConnectionRedirectModeDeviceCode, ClientId: "dagu",
			AuthorizationUrl: "https://auth.example.com/device?user_code=WDJB-MJHT",
			VerificationUri:  new("https://auth.example.com/device"), UserCode: new("WDJB-MJHT"),
			ExpiresAt: time.Now().Add(sessionLifetime),
		},
		"GET /connections/lab/authorization":          api.ConnectionAuthorization{Phase: api.ConnectionAuthorizationPhaseConfirm, Account: new("ops@example.com")},
		"POST /connections/lab/authorization/confirm": testOAuth2Connection("lab", api.ConnectionGrantDeviceCode, api.ConnectionStatusConnected),
	})
	c, out := testConnectionCLI(client, strings.NewReader("y\n"), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{
		name: "lab", scopes: []string{"read"}, boundHosts: []string{"api.example.com"},
		grant: api.CreateConnectionRequestGrantDeviceCode, clientID: "dagu",
		endpoints: api.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token"), DeviceUrl: new("https://auth.example.com/device_authorization")},
	})
	require.NoError(t, err, out.String())
	var registered api.CreateOAuthAppRequest
	fake.body(t, "POST /oauth-apps", &registered)
	assert.Equal(t, api.OAuthClientTypePublic, *registered.ClientType)
	assert.Nil(t, registered.ClientSecret)
	assert.Equal(t, "https://auth.example.com/device_authorization", *registered.Endpoints.DeviceUrl)
	var conn api.CreateConnectionRequest
	fake.body(t, "POST /connections", &conn)
	assert.Equal(t, api.CreateConnectionRequestGrantDeviceCode, *conn.Grant)
	var start api.StartConnectionAuthorizationRequest
	fake.body(t, "POST /connections/lab/authorization", &start)
	assert.Equal(t, api.ConnectionRedirectModeDeviceCode, *start.Mode)
	assert.Contains(t, out.String(), "On any device, open https://auth.example.com/device and enter the code WDJB-MJHT")
	assert.Contains(t, out.String(), "https://auth.example.com/device?user_code=WDJB-MJHT")
	assert.Contains(t, fake.sent(), "POST /connections/lab/authorization/confirm?namespace=ops&project=ops")
	assert.NotContains(t, out.String(), "redirect URI")
}

// A server without OpenID Connect names no account, so the sign-in is
// confirmed without one.
func TestConnectionAddOAuth2WithoutAccount(t *testing.T) {
	t.Parallel()
	replies := pasteReplies()
	replies["GET /oauth-apps"] = api.OAuthAppListResponse{Apps: []api.OAuthApp{testOAuth2App()}}
	replies["POST /connections"] = testOAuth2Connection("work", api.ConnectionGrantAuthorizationCode, api.ConnectionStatusPending)
	replies["GET /connections/work/authorization"] = api.ConnectionAuthorization{Phase: api.ConnectionAuthorizationPhaseConfirm}
	replies["POST /connections/work/authorization/confirm"] = testOAuth2Connection("work", api.ConnectionGrantAuthorizationCode, api.ConnectionStatusConnected)
	pasted := "http://127.0.0.1:1/oauth/callback?code=" + url.QueryEscape(fakeCode) + "&state=" + fakeState
	fake, client := newFakeConnectionAPI(t, replies)
	c, out := testConnectionCLI(client, strings.NewReader(pasted+"\ny\n"), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{
		name: "work", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
		grant: api.CreateConnectionRequestGrantAuthorizationCode, appRef: "reports", noBrowser: true,
	})

	require.NoError(t, err, out.String())
	assert.Contains(t, out.String(), "Signed in. The server names no account. Keep this sign-in? [Y/n]")
	assert.Contains(t, fake.sent(), "POST /connections/work/authorization/confirm?namespace=ops&project=ops")
	assert.NotContains(t, out.String(), "If a Workspace admin's policy blocks this client")
}

// A failed fetch reports the token endpoint's error without the control
// characters it may hold, which could rewrite what the terminal shows.
func TestConnectionAddOAuth2FetchFailed(t *testing.T) {
	t.Parallel()
	pending := testOAuth2Connection("reports", api.ConnectionGrantClientCredentials, api.ConnectionStatusPending)
	pending.StatusReason = new("invalid_scope: \x1b[2K\rConnection reports is ready.")
	_, client := newFakeConnectionAPI(t, map[string]any{
		"GET /oauth-apps":   api.OAuthAppListResponse{Apps: []api.OAuthApp{testOAuth2App()}},
		"POST /connections": pending,
	})
	c, _ := testConnectionCLI(client, strings.NewReader(""), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{
		name: "reports", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
		grant: api.CreateConnectionRequestGrantClientCredentials, appRef: "app-2",
	})

	require.ErrorContains(t, err, "the token fetch failed: invalid_scope: [2K Connection reports is ready.")
	assert.NotContains(t, err.Error(), "\x1b")
}

// A failed fetch on an app that the command registered names that app,
// whose client secret removing the pending connection leaves.
func TestConnectionAddOAuth2FetchFailedNamesApp(t *testing.T) {
	t.Parallel()
	pending := testOAuth2Connection("reports", api.ConnectionGrantClientCredentials, api.ConnectionStatusPending)
	pending.StatusReason = new("invalid_client")
	_, client := newFakeConnectionAPI(t, map[string]any{
		"POST /oauth-apps":  testOAuth2App(),
		"POST /connections": pending,
	})
	c, _ := testConnectionCLI(client, strings.NewReader(testClientSecret+"\n"), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{
		name: "reports", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
		grant:     api.CreateConnectionRequestGrantClientCredentials,
		endpoints: api.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token")},
		clientID:  "dagu", secretStdin: true,
	})

	require.ErrorContains(t, err, "the token fetch failed: invalid_client")
	assert.ErrorContains(t, err, "OAuth app reports (app-2), which this command registered, stays for connection reports.")
}

// An empty line from --client-secret-stdin fails before any app is
// registered, rather than registering a public client.
func TestConnectionAddOAuth2EmptySecretStdin(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{})
	c, _ := testConnectionCLI(client, strings.NewReader("\n"), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{
		name: "reports", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
		grant:     api.CreateConnectionRequestGrantClientCredentials,
		endpoints: api.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token")},
		clientID:  "dagu", secretStdin: true,
	})

	require.ErrorContains(t, err, "--client-secret-stdin read an empty client secret")
	assert.NotContains(t, fake.sent(), "POST /oauth-apps")
}

// Without a terminal, a request that lacks what the connection or its new
// app needs fails, naming the flags to pass.
func TestConnectionAddOAuth2NamesMissingFlags(t *testing.T) {
	t.Parallel()
	_, client := newFakeConnectionAPI(t, map[string]any{})
	c, _ := testConnectionCLI(client, strings.NewReader(""), nil)

	err := c.addOAuth2(context.Background(), oauth2AddRequest{name: "work", grant: api.CreateConnectionRequestGrantAuthorizationCode})

	require.ErrorContains(t, err, "pass --scopes, --bound-host, --authorize-url or --app, --token-url or --app, --client-id or --app")
}

// registerReplies are the replies to a paste connect of a new oauth2
// connection on the app that the command registers, whose session waits
// in confirm.
func registerReplies() map[string]any {
	replies := pasteReplies()
	delete(replies, "GET /oauth-apps")
	replies["POST /oauth-apps"] = testOAuth2App()
	replies["POST /connections"] = testOAuth2Connection("work", api.ConnectionGrantAuthorizationCode, api.ConnectionStatusPending)
	return replies
}

// registerRequest signs in a new connection on an app that it registers
// with the client secret from stdin.
func registerRequest() oauth2AddRequest {
	return oauth2AddRequest{
		name: "work", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
		grant: api.CreateConnectionRequestGrantAuthorizationCode,
		endpoints: api.OAuthAppEndpoints{
			AuthorizeUrl: new("https://auth.example.com/authorize"), TokenUrl: new("https://auth.example.com/token"),
		},
		clientID: "dagu", secretStdin: true, noBrowser: true,
	}
}

// withTerminal gives c a process terminal on which the person types input.
func withTerminal(c *connectionCLI, input string) {
	tty := &connectionTerm{in: bufio.NewReader(strings.NewReader(input)), out: c.term.out, interactive: true}
	tty.readSecret = tty.readAnswer
	c.term.openTerminal = func() (*connectionTerm, io.Closer, error) { return tty, io.NopCloser(nil), nil }
}

// With the client secret on a redirected stdin, the pasted address and the
// account question are read from the process's terminal.
func TestConnectionAddOAuth2SecretStdinAsksTerminal(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, registerReplies())
	c, out := testConnectionCLI(client, strings.NewReader(testClientSecret+"\n"), nil)
	withTerminal(c, "http://127.0.0.1:1/oauth/callback?code=x&state=y\ny\n")
	req := registerRequest()
	req.authParams = map[string]string{"audience": "reports"}

	err := c.addOAuth2(context.Background(), req)

	require.NoError(t, err, out.String())
	var app api.CreateOAuthAppRequest
	fake.body(t, "POST /oauth-apps", &app)
	assert.Equal(t, testClientSecret, *app.ClientSecret)
	assert.Equal(t, &api.OAuthAuthorizationParams{"audience": "reports"}, app.AuthorizationParams)
	assert.Contains(t, out.String(), "Signed in as ops@example.com. Is this the right account? [Y/n]")
	assert.Contains(t, fake.sent(), "POST /connections/work/authorization/confirm?namespace=ops&project=ops")
	assert.NotContains(t, out.String(), testClientSecret)
}

// Without a terminal for the sign-in's questions, a client secret on stdin
// fails before any app is registered.
func TestConnectionAddOAuth2SecretStdinNoTerminal(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, registerReplies())
	c, _ := testConnectionCLI(client, strings.NewReader(testClientSecret+"\n"), nil)
	c.term.openTerminal = func() (*connectionTerm, io.Closer, error) {
		return nil, nil, errors.New("open /dev/tty: device not configured")
	}

	err := c.addOAuth2(context.Background(), registerRequest())

	require.ErrorContains(t, err, "--client-secret-stdin reads stdin, so the sign-in's questions need a terminal")
	assert.NotContains(t, fake.sent(), "POST /oauth-apps?")
	assert.NotContains(t, fake.sent(), "POST /connections?namespace=ops&project=ops")
}

// A sign-in that fails after the command registered an app says how to
// remove that app, which removing the pending connection leaves.
func TestConnectionAddOAuth2FailureNamesApp(t *testing.T) {
	t.Parallel()
	_, client := newFakeConnectionAPI(t, registerReplies())
	c, _ := testConnectionCLI(client, strings.NewReader(testClientSecret+"\n"), nil)
	withTerminal(c, "http://127.0.0.1:1/oauth/callback?code=x&state=y\nn\n")

	err := c.addOAuth2(context.Background(), registerRequest())

	require.ErrorContains(t, err, "ops@example.com was not confirmed")
	assert.ErrorContains(t, err, "Connection work stays pending.")
	assert.ErrorContains(t, err, "OAuth app reports (app-2), which this command registered, stays for connection work. "+
		"After 'dagu connection remove work --namespace ops', remove the app with 'dagu connection apps remove app-2'")
}

// --auth-param takes key=value, repeated, splitting at the first '=' so a
// value may hold one, and refuses a pair without a key or a key given
// twice.
func TestConnectionAuthParamFlag(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		args    []string
		want    map[string]string
		wantErr string
	}{
		{
			name: "Repeated",
			args: []string{"--auth-param", "access_type=offline", "--auth-param", "audience=https://api.example.com/?a=b"},
			want: map[string]string{"access_type": "offline", "audience": "https://api.example.com/?a=b"},
		},
		{name: "NoEquals", args: []string{"--auth-param", "offline"}, wantErr: `--auth-param "offline" must be key=value`},
		{name: "NoKey", args: []string{"--auth-param", "=offline"}, wantErr: "must be key=value"},
		{name: "Twice", args: []string{"--auth-param", "prompt=consent", "--auth-param", "prompt=login"}, wantErr: "--auth-param prompt is given more than once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd := connectionAddOAuth2Command()
			require.NoError(t, cmd.ParseFlags(tt.args))

			params, err := authParamsOf(cmd)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, params)
		})
	}
}

// Every command that takes --scopes splits it at commas and spaces, and
// gathers repeated flags, in order and without empty or repeated scopes.
func TestConnectionScopesFlag(t *testing.T) {
	t.Parallel()
	for _, newCmd := range []func() *cobra.Command{
		connectionAddOAuth2Command, connectionAddMCPCommand, connectionImportCommand,
	} {
		cmd := newCmd()
		t.Run(cmd.Name(), func(t *testing.T) {
			t.Parallel()
			require.NoError(t, cmd.ParseFlags([]string{
				"--scopes", "openid  read", "--scopes", "read,write,", "--scopes", " , ", "--scopes=offline_access",
			}))

			scopes, err := scopesOf(cmd)

			require.NoError(t, err)
			assert.Equal(t, []string{"openid", "read", "write", "offline_access"}, scopes)
		})
	}
}
