// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/test/oauth2test"
)

const (
	oauth2ClientID     = "dagu-conformance"
	oauth2ClientSecret = "conformance-oauth2-secret"
)

// An oauth2 app connects any OAuth 2.0 server: here one on loopback HTTP,
// which an admin may enter. The connect runs in paste mode through the
// REST API with PKCE S256, and the server's ID token names the account.
// A step then exports the connection's token unchanged, and no output
// holds the client secret.
func TestOAuth2AuthorizationCode(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell snippets")
	}
	provider := oauth2test.New(t, oauth2test.Options{
		ClientID: oauth2ClientID, ClientSecret: oauth2ClientSecret, ExpiresIn: 3600,
		IDClaims: map[string]any{"sub": "sub-1", "email": "user@example.com", "email_verified": true},
	})
	s := startServer(t)
	dagu, env, store, api := s.dagu, s.env, s.store, s.api

	var app struct{ ID string }
	api.call(t, http.MethodPost, "/oauth-apps", map[string]any{
		"name": "example", "provider": "oauth2", "clientId": oauth2ClientID, "clientSecret": oauth2ClientSecret,
		"clientType": "desktop",
		"endpoints":  map[string]string{"authorizeUrl": provider.AuthorizeURL(), "tokenUrl": provider.TokenURL()},
	}, &app)
	api.call(t, http.MethodPost, "/connections", map[string]any{
		"name": "work-api", "app": app.ID, "services": []any{}, "scopes": []string{"openid", "read"},
		"boundHosts": []string{"api.example.com"}, "allowTokenExport": true,
	}, nil)
	var start struct {
		Session          string
		AuthorizationURL string `json:"authorizationUrl"`
	}
	api.call(t, http.MethodPost, "/connections/work-api/authorization", map[string]any{"mode": "paste"}, &start)
	authURL, err := url.Parse(start.AuthorizationURL)
	require.NoError(t, err)
	require.Equal(t, "S256", authURL.Query().Get("code_challenge_method"))

	landed := provider.Consent(t, start.AuthorizationURL)
	api.call(t, http.MethodPost, "/connections/work-api/authorization/complete", map[string]any{"redirectUrl": landed}, nil)
	var session struct{ Phase, Account string }
	api.call(t, http.MethodGet, "/connections/work-api/authorization?session="+start.Session, nil, &session)
	require.Equal(t, "confirm", session.Phase)
	require.Equal(t, "user@example.com", session.Account)
	var conn struct{ Status, Account string }
	api.call(t, http.MethodPost, "/connections/work-api/authorization/confirm", map[string]any{"session": start.Session}, &conn)
	require.Equal(t, "connected", conn.Status)
	exchange := provider.Requests()[0]
	require.Equal(t, "authorization_code", exchange.GrantType)
	require.NotEmpty(t, exchange.Verifier)

	result := dagu.RunWithEnv(env, "start", "oauth2_token_export.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectFileContent("token.hex", hex.EncodeToString([]byte(liveToken(t, store))))
	result.ExpectStdoutNotContains(oauth2ClientSecret)
	result.ExpectStderrNotContains(oauth2ClientSecret)
}

// A web client added from a request at localhost, on a server without a
// public URL, records the callback at that origin. After the server moves
// to another port, a connect still redirects there: the server listens at
// that address only while the session waits, and closes it once the
// callback arrives. While another program holds the address, the app's
// connect is refused with a message that names the callback.
func TestLocalhostCallback(t *testing.T) {
	t.Parallel()
	provider := oauth2test.New(t, oauth2test.Options{
		ClientID: oauth2ClientID, ClientSecret: oauth2ClientSecret, ExpiresIn: 3600,
		IDClaims: map[string]any{"sub": "sub-1", "email": "user@example.com", "email_verified": true},
	})
	_, home, store := newHome(t)
	first := serveHome(t, home, store)
	origin := strings.TrimSuffix(string(first.api), "/api/v1")
	var app struct {
		ID          string
		CallbackURI string `json:"callbackUri"`
	}
	first.api.call(t, http.MethodPost, "/oauth-apps", map[string]any{
		"name": "example", "provider": "oauth2", "clientId": oauth2ClientID, "clientSecret": oauth2ClientSecret,
		"clientType": "web",
		"endpoints":  map[string]string{"authorizeUrl": provider.AuthorizeURL(), "tokenUrl": provider.TokenURL()},
	}, &app)
	require.Equal(t, origin+"/oauth/callback", app.CallbackURI)
	first.api.call(t, http.MethodPost, "/connections", map[string]any{
		"name": "work-api", "app": app.ID, "services": []any{}, "scopes": []string{"openid"}, "boundHosts": []string{"api.example.com"},
	}, nil)
	first.server.Stop()

	second := serveHome(t, home, store)
	var start struct {
		Session          string
		AuthorizationURL string `json:"authorizationUrl"`
		Mode             string
		RedirectURI      string `json:"redirectUri"`
	}
	second.api.call(t, http.MethodPost, "/connections/work-api/authorization", map[string]any{}, &start)
	require.Equal(t, "server_callback", start.Mode)
	require.Equal(t, app.CallbackURI, start.RedirectURI)
	landed := provider.Consent(t, start.AuthorizationURL)
	require.True(t, strings.HasPrefix(landed, app.CallbackURI+"?"), landed)
	callback, err := http.NewRequestWithContext(t.Context(), http.MethodGet, landed, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(callback)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var session struct{ Phase string }
	second.api.call(t, http.MethodGet, "/connections/work-api/authorization?session="+start.Session, nil, &session)
	require.Equal(t, "confirm", session.Phase)

	address := strings.TrimPrefix(origin, "http://")
	var other net.Listener
	require.Eventually(t, func() bool {
		other, err = net.Listen("tcp", address)
		return err == nil
	}, harness.WaitTimeout(t), 50*time.Millisecond, "the callback's address stays held after the callback")
	t.Cleanup(func() { _ = other.Close() })
	status, body := second.api.send(t, http.MethodPost, "/connections/work-api/authorization", map[string]any{})
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Contains(t, body, app.CallbackURI)
}

// A client_credentials connection, added from the CLI with its app's
// secret on stdin, holds the client's own token at once. When the token
// expires, the step that exports it gets a new one from the server's
// client credentials grant, with no refresh token involved.
func TestOAuth2ClientCredentials(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell snippets")
	}
	provider := oauth2test.New(t, oauth2test.Options{ClientID: oauth2ClientID, ClientSecret: oauth2ClientSecret, ExpiresIn: 3600})
	s := startServer(t)
	dagu, env, store := s.dagu, s.env, s.store

	add := dagu.RunWithStdin(env, strings.NewReader(oauth2ClientSecret+"\n"), "connection", "add", "oauth2", "work-api",
		"--grant", "client_credentials", "--token-url", provider.TokenURL(), "--client-id", oauth2ClientID,
		"--client-secret-stdin", "--scopes", "reports.read", "--bound-host", "reports.example.com")
	add.ExpectExitCode(0)
	require.Contains(t, add.Stdout(), "Connection work-api is ready.")
	add.ExpectStdoutNotContains(oauth2ClientSecret)

	ctx := context.Background()
	key := connection.Key{Workspace: secret.GlobalWorkspace, Name: "work-api"}
	_, err := store.Update(ctx, key, func(c *connection.Connection) error {
		c.AllowTokenExport = true
		return nil
	})
	require.NoError(t, err)
	stored, err := store.Get(ctx, key)
	require.NoError(t, err)
	fetched := liveToken(t, store)
	_, err = store.UpdateTokenState(ctx, stored, func(st *connection.TokenState) error {
		require.Empty(t, st.RefreshToken)
		at := st.AccessTokens[""]
		at.ExpiresAt = time.Now().Add(-time.Minute)
		st.AccessTokens[""] = at
		return nil
	})
	require.NoError(t, err)

	result := dagu.RunWithEnv(env, "start", "oauth2_token_export.yaml")
	result.ExpectExitCode(0)
	renewed := liveToken(t, store)
	require.NotEqual(t, fetched, renewed)
	dagu.ExpectFileContent("token.hex", hex.EncodeToString([]byte(renewed)))
	want := oauth2test.Request{GrantType: "client_credentials", Basic: true, Scope: "reports.read"}
	require.Equal(t, []oauth2test.Request{want, want}, provider.Requests())
}

// An import from the CLI moves a refresh token into a connected
// connection with no consent, reading the account from the server's ID
// token, and says to replace each oauth block with the connection. A
// second import of the token is refused, also after the server rotated it
// at the first, and stores nothing. No output holds the token.
func TestOAuth2Import(t *testing.T) {
	t.Parallel()
	provider := oauth2test.New(t, oauth2test.Options{
		ClientID: oauth2ClientID, ClientSecret: oauth2ClientSecret, ExpiresIn: 3600,
		IDClaims: map[string]any{"sub": "sub-1", "email": "user@example.com"},
	})
	s := startServer(t)
	dagu, env, store, api := s.dagu, s.env, s.store, s.api
	api.call(t, http.MethodPost, "/oauth-apps", map[string]any{
		"name": "mail-client", "provider": "oauth2", "clientId": oauth2ClientID, "clientSecret": oauth2ClientSecret,
		"clientType": "desktop",
		"endpoints":  map[string]string{"authorizeUrl": provider.AuthorizeURL(), "tokenUrl": provider.TokenURL()},
	}, nil)
	refreshToken := provider.Grant()
	importAs := func(name string) *harness.Result {
		return dagu.RunWithStdin(env, strings.NewReader(refreshToken+"\n"), "connection", "import", name,
			"--app", "mail-client", "--scopes", "openid,read", "--bound-host", "api.example.com", "--refresh-token-stdin")
	}

	imported := importAs("work-api")
	imported.ExpectExitCode(0)
	require.Contains(t, imported.Stdout(), "Imported connection work-api, signed in as user@example.com.")
	require.Contains(t, imported.Stdout(), "connection: work-api")
	imported.ExpectStdoutNotContains(refreshToken)
	require.NotEmpty(t, liveToken(t, store))

	again := importAs("copy")
	again.ExpectNonZeroExitCode()
	again.ExpectStderrContains("another connection holds this refresh token")
	again.ExpectStderrNotContains(refreshToken)
	_, err := store.Get(context.Background(), connection.Key{Workspace: secret.GlobalWorkspace, Name: "copy"})
	require.ErrorIs(t, err, connection.ErrNotFound)
}

// serverHome is a dagu home with connections on, and its server.
type serverHome struct {
	dagu   *harness.Runner
	server *harness.Process
	env    []string
	store  connection.Store
	api    restAPI
}

// startServer starts a server without authentication in a new home whose
// environment turns connections on, with extra added to it.
func startServer(t *testing.T, extra ...string) serverHome {
	t.Helper()
	_, home, store := newHome(t)
	return serveHome(t, home, store, extra...)
}

// serveHome starts a server without authentication on a free port of
// 127.0.0.1, in the home that the environment home names, with extra
// added to it.
func serveHome(t *testing.T, home []string, store connection.Store, extra ...string) serverHome {
	t.Helper()
	dagu := harness.NewRunner(t)
	port := harness.FreePort(t)
	env := append(slices.Clone(home), "DAGU_AUTH_MODE=none", "DAGU_HOST=127.0.0.1", fmt.Sprintf("DAGU_PORT=%d", port))
	env = append(env, extra...)
	server := dagu.StartWithEnv(env, "server")
	t.Cleanup(server.Stop)
	waitForListener(t, server, fmt.Sprintf("127.0.0.1:%d", port))
	return serverHome{dagu: dagu, server: server, env: env, store: store, api: restAPI(fmt.Sprintf("http://127.0.0.1:%d/api/v1", port))}
}

// liveToken returns the access token that work-api holds.
func liveToken(t *testing.T, store connection.Store) string {
	t.Helper()
	conn, err := store.Get(context.Background(), connection.Key{Workspace: secret.GlobalWorkspace, Name: "work-api"})
	require.NoError(t, err)
	st, err := store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	return st.AccessTokens[""].Token
}

// restAPI is the base URL of a server's REST API.
type restAPI string

// call sends body as JSON to path and decodes the answer into out, failing
// the test on a status of 400 or above.
func (a restAPI) call(t *testing.T, method, path string, body, out any) {
	t.Helper()
	status, data := a.send(t, method, path, body)
	require.Less(t, status, http.StatusBadRequest, "%s %s: %s", method, path, data)
	require.NotContains(t, data, oauth2ClientSecret)
	if out != nil {
		require.NoError(t, json.Unmarshal([]byte(data), out))
	}
}

// send sends body as JSON to path and returns the status and the body of
// the answer.
func (a restAPI) send(t *testing.T, method, path string, body any) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, string(a)+path, reader)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(data)
}
