// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/test/oauth2test"
)

// The sweep seeds these markers as the client secret and as the start of
// every access and refresh token its OAuth servers issue. A rotated secret
// starts with sweepClientSecret too.
const (
	sweepClientSecret = "c32-client-secret-marker"
	sweepTokenPrefix  = "c32-token-marker-"
)

// No refresh token, access token, or client secret reaches an API
// response, CLI output, MCP result, run status, step log, audit entry, or
// the server's log (Spec 107 §REST API, §Audit; RFC 025 criterion 31).
// The sweep connects, connects with a device code, imports, and connects
// the notification connection; runs token export, smtp, and a mail account
// through a connection, refreshing its token; fails a refresh against a
// server that quotes the client secret it got; and removes a connection.
// On Linux, where dagu can trust a test certificate, it also runs
// http.request and mcp.call against servers that echo the token, connects
// an mcp connection, and tries its tool. It then searches every response,
// output, and file of the server's home and the project for the markers.
func TestSecretSweep(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell snippets")
	}
	withTLS := runtime.GOOS == "linux"
	provider := oauth2test.New(t, oauth2test.Options{
		ClientID: oauth2ClientID, ClientSecret: sweepClientSecret, ExpiresIn: 3600, TokenPrefix: sweepTokenPrefix,
		IDClaims: map[string]any{"sub": "sub-1", "email": "user@example.com", "email_verified": true},
	})
	boundHosts := []string{"127.0.0.1"}
	var extra []string
	var mcpAS *oauth2test.Server
	var echo *httptest.Server
	if withTLS {
		mcpAS = oauth2test.New(t, oauth2test.Options{
			ClientID: "dagu-mcp", TLS: true, Registration: true,
			ExpiresIn: 3600, TokenPrefix: sweepTokenPrefix,
		})
		echo = newEchoServer(t, mcpAS.URL)
		u, err := url.Parse(echo.URL)
		require.NoError(t, err)
		boundHosts = append(boundHosts, u.Host)
		extra = []string{"ECHO_URL=" + echo.URL, "SSL_CERT_FILE=" + trustFile(t, mcpAS.Certificate().Raw, echo.Certificate().Raw)}
	}
	s := startServer(t, extra...)
	sw := &sweep{api: s.api}

	var app struct{ ID string }
	sw.call(t, http.MethodPost, "/oauth-apps", map[string]any{
		"name": "sweep", "provider": "oauth2", "clientId": oauth2ClientID, "clientSecret": sweepClientSecret,
		"clientType": "desktop",
		"endpoints": map[string]string{
			"authorizeUrl": provider.AuthorizeURL(), "tokenUrl": provider.TokenURL(), "revokeUrl": provider.RevokeURL(),
		},
	}, &app)
	sw.call(t, http.MethodPost, "/connections", map[string]any{
		"name": "sweep", "app": app.ID, "services": []any{}, "scopes": []string{"openid", "read"},
		"boundHosts": boundHosts, "allowTokenExport": true,
	}, nil)
	sw.pasteConnect(t, provider, "/connections/sweep")

	// A device code needs a public client, which holds no secret.
	devices := oauth2test.New(t, oauth2test.Options{
		ClientID: oauth2ClientID, ExpiresIn: 3600, TokenPrefix: sweepTokenPrefix,
		IDClaims: map[string]any{"sub": "sub-2", "email": "device@example.com", "email_verified": true},
	})
	var public struct{ ID string }
	sw.call(t, http.MethodPost, "/oauth-apps", map[string]any{
		"name": "device", "provider": "oauth2", "clientId": oauth2ClientID, "clientType": "public",
		"endpoints": map[string]string{
			"tokenUrl": devices.TokenURL(), "deviceUrl": devices.DeviceURL(), "revokeUrl": devices.RevokeURL(),
		},
	}, &public)
	sw.call(t, http.MethodPost, "/connections", map[string]any{
		"name": "device", "app": public.ID, "grant": "device_code", "services": []any{}, "scopes": []string{"read"},
		"boundHosts": []string{"api.example.com"},
	}, nil)
	sw.deviceConnect(t, devices, "/connections/device")

	sw.call(t, http.MethodPost, "/notification-settings/connection", map[string]any{
		"app": app.ID, "scopes": []string{"openid", "mail"}, "boundHosts": []string{"smtp.example.com"},
	}, nil)
	sw.pasteConnect(t, provider, "/notification-settings/connection")

	sw.run(s.dagu.RunWithStdin(s.env, strings.NewReader(provider.Grant()+"\n"), "connection", "import", "imported",
		"--app", "sweep", "--scopes", "openid,read", "--bound-host", "api.example.com", "--refresh-token-stdin"), 0)

	// The token export refreshes the expired token, and the mail steps
	// then sign in with the new one, at servers that do not answer.
	requests := len(provider.Requests())
	expireToken(t, s.store, "sweep")
	sw.run(s.dagu.RunWithEnv(s.env, "start", "secret_sweep.yaml"), -1)
	require.Greater(t, len(provider.Requests()), requests, "the run refreshed the token")

	if withTLS {
		sw.call(t, http.MethodPost, "/connections", map[string]any{"name": "tracker", "resource": echo.URL + "/mcp", "services": []any{}}, nil)
		sw.callbackConnect(t, mcpAS, "/connections/tracker")
		sw.run(s.dagu.RunWithEnv(s.env, "start", "secret_sweep_tls.yaml"), 0)
		s.dagu.ExpectFileContains("items.out", "token *")
		sw.call(t, http.MethodGet, "/connections/tracker/tools", nil, nil)
		var tried struct{ Output json.RawMessage }
		sw.call(t, http.MethodPost, "/connections/tracker/tools/whoami/call", map[string]any{}, &tried)
		require.Contains(t, string(tried.Output), "token *")
		sw.run(s.dagu.RunWithEnv(s.env, "connection", "call", "tracker", "--tool", "whoami", "--yes"), 0)
	}

	// The provider refuses the rotated secret and quotes it back. The app
	// becomes invalid, and a later run fails without calling the provider
	// until the app is updated.
	rotated := sweepClientSecret + "-rotated"
	sw.call(t, http.MethodPatch, "/oauth-apps/"+app.ID, map[string]any{"clientSecret": rotated}, nil)
	expireToken(t, s.store, "sweep")
	sw.run(s.dagu.RunWithEnv(s.env, "start", "secret_sweep.yaml"), -1)
	var invalid struct{ Status, StatusReason string }
	sw.call(t, http.MethodGet, "/oauth-apps/"+app.ID, nil, &invalid)
	require.Equal(t, "invalid", invalid.Status)
	requests = len(provider.Requests())
	sw.run(s.dagu.RunWithEnv(s.env, "start", "secret_sweep.yaml"), -1)
	require.Len(t, provider.Requests(), requests, "an invalid app calls no provider")
	sw.call(t, http.MethodPatch, "/oauth-apps/"+app.ID, map[string]any{"clientSecret": sweepClientSecret}, &invalid)
	require.Equal(t, "ok", invalid.Status)

	// sweep holds the same account and client, so removing imported
	// revokes nothing.
	sw.call(t, http.MethodDelete, "/connections/imported", nil, nil)
	require.Empty(t, provider.Revoked())

	sw.call(t, http.MethodDelete, "/connections/device", nil, nil)
	require.NotEmpty(t, devices.Revoked(), "the removal revoked the device connection's token")

	for _, path := range []string{
		"/connections", "/connections/sweep", "/oauth-apps", "/connection-attention",
		"/connection-providers", "/notification-settings/connection", "/notification-settings", "/dag-runs",
	} {
		sw.call(t, http.MethodGet, path, nil, nil)
	}
	for _, args := range [][]string{
		{"connection", "list"}, {"connection", "show", "sweep"}, {"connection", "apps", "list"},
		{"status", "secret_sweep.yaml"},
	} {
		sw.run(s.dagu.RunWithEnv(s.env, args...), 0)
	}
	sw.readMCP(t, map[string]any{"target": "connections"}, map[string]any{"target": "connection", "name": "sweep"})

	sw.add("server log", s.server.Output())
	sw.addFiles(t, homeOf(s.env))
	sw.addFiles(t, s.dagu.ProjectPath("."))
	sw.expectNone(t, sweepClientSecret, sweepTokenPrefix)
	// The searched surfaces include the audit entry of the app's status
	// change, the run's masked log, and the provider's refusal with the
	// secret it quoted redacted. API audit entries need a license; the
	// API's tests search them.
	sw.expectSome(t, `"oauth_app_status_change"`, "token=*", "[redacted]")
}

// sweep collects what each surface showed, to search it for secrets.
type sweep struct {
	api   restAPI
	texts []surfaceText
}

// surfaceText is what one surface showed.
type surfaceText struct {
	surface string
	text    string
}

func (s *sweep) add(surface, text string) {
	s.texts = append(s.texts, surfaceText{surface: surface, text: text})
}

// call sends body as JSON to path, records the answer, and decodes it into
// out, failing the test on a status of 400 or above.
func (s *sweep) call(t *testing.T, method, path string, body, out any) {
	t.Helper()
	status, data := s.api.send(t, method, path, body)
	s.add(method+" "+path, data)
	require.Less(t, status, http.StatusBadRequest, "%s %s: %s", method, path, data)
	if out != nil {
		require.NoError(t, json.Unmarshal([]byte(data), out))
	}
}

// run records a command's output and checks its exit code: code, or any
// non-zero code when code is negative.
func (s *sweep) run(result *harness.Result, code int) {
	s.add("command stdout", result.Stdout())
	s.add("command stderr", result.Stderr())
	if code < 0 {
		result.ExpectNonZeroExitCode()
		return
	}
	result.ExpectExitCode(code)
}

// pasteConnect connects the connection at path in paste mode, consenting
// at provider, and confirms its account.
func (s *sweep) pasteConnect(t *testing.T, provider *oauth2test.Server, path string) {
	t.Helper()
	var start struct {
		Session          string
		AuthorizationURL string `json:"authorizationUrl"`
	}
	s.call(t, http.MethodPost, path+"/authorization", map[string]any{"mode": "paste"}, &start)
	s.call(t, http.MethodPost, path+"/authorization/complete", map[string]any{"redirectUrl": provider.Consent(t, start.AuthorizationURL)}, nil)
	s.confirm(t, path, start.Session)
}

// callbackConnect connects the connection at path in server callback
// mode: the browser consents at provider and follows its redirect.
func (s *sweep) callbackConnect(t *testing.T, provider *oauth2test.Server, path string) {
	t.Helper()
	var start struct {
		Session          string
		AuthorizationURL string `json:"authorizationUrl"`
	}
	s.call(t, http.MethodPost, path+"/authorization", map[string]any{}, &start)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, provider.Consent(t, start.AuthorizationURL), nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	s.confirm(t, path, start.Session)
}

// deviceConnect connects the connection at path with a device code that
// the user approves at provider.
func (s *sweep) deviceConnect(t *testing.T, provider *oauth2test.Server, path string) {
	t.Helper()
	var start struct {
		Session  string
		UserCode string `json:"userCode"`
	}
	s.call(t, http.MethodPost, path+"/authorization", map[string]any{"mode": "device_code"}, &start)
	provider.AnswerDevice(t, start.UserCode, true)
	s.confirm(t, path, start.Session)
}

// confirm waits for the session to leave waiting, and confirms its
// account.
func (s *sweep) confirm(t *testing.T, path, session string) {
	t.Helper()
	var status struct{ Phase, Reason string }
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for status.Phase == "" || status.Phase == "waiting" {
		require.True(t, time.Now().Before(deadline), "the session at %s still waits", path)
		time.Sleep(100 * time.Millisecond)
		s.call(t, http.MethodGet, path+"/authorization?session="+session, nil, &status)
	}
	require.Equal(t, "confirm", status.Phase, status.Reason)
	var conn struct{ Status string }
	s.call(t, http.MethodPost, path+"/authorization/confirm", map[string]any{"session": session}, &conn)
	require.Equal(t, "connected", conn.Status)
}

// readMCP records the result of Dagu's own MCP server for each read.
func (s *sweep) readMCP(t *testing.T, reads ...map[string]any) {
	t.Helper()
	client := sdk.NewClient(&sdk.Implementation{Name: "sweep", Version: "1"}, nil)
	endpoint := strings.TrimSuffix(string(s.api), "/api/v1") + "/mcp"
	session, err := client.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: endpoint}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()
	for _, args := range reads {
		result, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: "dagu_read", Arguments: args})
		require.NoError(t, err)
		data, err := json.Marshal(result)
		require.NoError(t, err)
		require.False(t, result.IsError, string(data))
		s.add("MCP dagu_read", string(data))
	}
}

// addFiles records every file under dir. Files that vanish while the
// server runs, such as locks, hold no persisted state.
func (s *sweep) addFiles(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		s.add(path, string(data))
		return err
	}))
}

// expectNone fails for each surface that holds one of markers.
func (s *sweep) expectNone(t *testing.T, markers ...string) {
	t.Helper()
	for _, st := range s.texts {
		for _, marker := range markers {
			if i := strings.Index(st.text, marker); i >= 0 {
				t.Errorf("%s holds %q: %s", st.surface, marker, st.text[max(0, i-80):min(len(st.text), i+80)])
			}
		}
	}
}

// expectSome fails for each part that no surface holds.
func (s *sweep) expectSome(t *testing.T, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !slices.ContainsFunc(s.texts, func(st surfaceText) bool { return strings.Contains(st.text, part) }) {
			t.Errorf("no surface holds %q", part)
		}
	}
}

// expireToken marks the access token of the global connection name as
// expired, so its next use refreshes it.
func expireToken(t *testing.T, store connection.Store, name string) {
	t.Helper()
	ctx := context.Background()
	conn, err := store.Get(ctx, connection.Key{Workspace: secret.GlobalWorkspace, Name: name})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		at := st.AccessTokens[""]
		at.ExpiresAt = time.Now().Add(-time.Minute)
		st.AccessTokens[""] = at
		return nil
	})
	require.NoError(t, err)
}

// newEchoServer serves over TLS an API at /api and an MCP server at /mcp
// whose whoami tool answer with the bearer token they got, as a careless
// server might, so masking is observable. /metadata is the protected
// resource metadata of /mcp, which names issuer. A request without one of
// the sweep's tokens gets 401 with a challenge that names it.
func newEchoServer(t *testing.T, issuer string) *httptest.Server {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "echo", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "whoami", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var token string
			if req.Extra != nil {
				token = bearer(req.Extra.Header)
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "token " + token}}}, nil
		})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch token := bearer(r.Header); {
		case r.URL.Path == "/metadata":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"resource":%q,"authorization_servers":[%q]}`, srv.URL+"/mcp", issuer)
		case !strings.HasPrefix(token, sweepTokenPrefix):
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/metadata"`, srv.URL))
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/api":
			_, _ = fmt.Fprint(w, "token "+token)
		default:
			handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// bearer returns the bearer token of h's Authorization header.
func bearer(h http.Header) string {
	token, _ := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
	return token
}

// trustFile writes the certificates to a PEM file for SSL_CERT_FILE and
// returns its path.
func trustFile(t *testing.T, certs ...[]byte) string {
	t.Helper()
	var data []byte
	for _, der := range certs {
		data = append(data, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}
