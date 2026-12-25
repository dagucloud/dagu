// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net"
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
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/test/mailtest"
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
// response, CLI output, MCP result, run status, step output, step log,
// audit entry, temporary file, or the server's debug log, as written or
// base64-encoded (Spec 107 §REST API, §Masking, §Audit; RFC 025 criterion
// 31). The sweep connects, connects with a device code, imports, adds a
// client_credentials connection from the CLI, and connects the notification
// connection; runs token export, refreshing its token; fails a refresh and
// a token fetch against a server that quotes the client secret it got; and
// removes connections. On Linux, where dagu can trust a test certificate,
// it also runs http.request, mcp.call, and mail.send against servers that
// echo or take the token, connects an mcp connection with a registered
// client that has a secret, tries its tool, and sends a notification test
// email through the notification connection, which fails while the
// connection needs a reconnect. It then searches every response, output,
// and file of the server's home, the project, and the temporary directory.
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
	tmp := t.TempDir()
	boundHosts := []string{"127.0.0.1"}
	notificationHosts := []string{"smtp.example.com"}
	extra := []string{"TMPDIR=" + tmp, "DAGU_DEBUG=true"}
	var mcpAS *oauth2test.Server
	var echo *httptest.Server
	var smtp *mailtest.SMTP
	if withTLS {
		mcpAS = oauth2test.New(t, oauth2test.Options{
			ClientID: "dagu-mcp", ClientSecret: sweepClientSecret, TLS: true, Registration: true,
			ExpiresIn: 3600, TokenPrefix: sweepTokenPrefix,
		})
		echo = newEchoServer(t, mcpAS.URL)
		smtp = mailtest.StartSMTP(t, mailtest.WithSMTPSTARTTLS(), mailtest.WithXOAUTH2(sweepTokenPrefix))
		u, err := url.Parse(echo.URL)
		require.NoError(t, err)
		smtpHost := net.JoinHostPort(smtp.Host, smtp.Port)
		boundHosts = append(boundHosts, u.Host, smtpHost)
		notificationHosts = append(notificationHosts, smtpHost)
		// http.request writes the body that with.output names as received,
		// so that file lands outside the searched directories.
		extra = append(extra, "ECHO_URL="+echo.URL, "SMTP_HOST="+smtp.Host, "SMTP_PORT="+smtp.Port,
			"BODY_FILE="+filepath.Join(t.TempDir(), "body.txt"),
			"SSL_CERT_FILE="+trustFile(t, mcpAS.Certificate().Raw, echo.Certificate().Raw, smtp.Certificate()))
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
		"app": app.ID, "scopes": []string{"openid", "mail"}, "boundHosts": notificationHosts,
	}, nil)
	sw.pasteConnect(t, provider, "/notification-settings/connection")

	sw.run(s.dagu.RunWithStdin(s.env, strings.NewReader(provider.Grant()+"\n"), "connection", "import", "imported",
		"--app", "sweep", "--scopes", "openid,read", "--bound-host", "api.example.com", "--refresh-token-stdin"), 0)

	// The CLI takes the client's secret on stdin. A fetch with a rotated
	// secret fails, and the server quotes the secret back.
	sw.run(s.dagu.RunWithStdin(s.env, strings.NewReader(sweepClientSecret+"\n"), "connection", "add", "oauth2", "robot",
		"--grant", "client_credentials", "--token-url", provider.TokenURL(), "--client-id", oauth2ClientID,
		"--client-secret-stdin", "--scopes", "read", "--bound-host", "api.example.com"), 0)
	sw.call(t, http.MethodPost, "/connections/robot/token", nil, nil)
	var robot struct{ App string }
	sw.call(t, http.MethodGet, "/connections/robot", nil, &robot)
	sw.call(t, http.MethodPatch, "/oauth-apps/"+robot.App, map[string]any{"clientSecret": sweepClientSecret + "-rotated"}, nil)
	require.Equal(t, http.StatusBadGateway, sw.send(t, http.MethodPost, "/connections/robot/token", nil))

	// The token export refreshes the expired token. The mail steps fail at
	// servers that do not answer, before they sign in.
	requests := len(provider.Requests())
	expireToken(t, s.store, "sweep")
	sw.run(s.dagu.RunWithEnv(s.env, "start", "secret_sweep.yaml"), -1)
	require.Greater(t, len(provider.Requests()), requests, "the run refreshed the token")

	if withTLS {
		sw.call(t, http.MethodPost, "/connections", map[string]any{"name": "tracker", "resource": echo.URL + "/mcp", "services": []any{}}, nil)
		sw.callbackConnect(t, mcpAS, "/connections/tracker")
		sw.run(s.dagu.RunWithEnv(s.env, "start", "secret_sweep_tls.yaml"), 0)
		s.dagu.ExpectFileContains("items.out", "token *")
		require.Len(t, smtp.Deliveries(), 1, "the run sent mail through the connection")
		sw.call(t, http.MethodGet, "/connections/tracker/tools", nil, nil)
		var tried struct{ Output json.RawMessage }
		sw.call(t, http.MethodPost, "/connections/tracker/tools/whoami/call", map[string]any{}, &tried)
		require.Contains(t, string(tried.Output), "token *")
		sw.run(s.dagu.RunWithEnv(s.env, "connection", "call", "tracker", "--tool", "whoami", "--yes"), 0)
		sw.notifyThroughConnection(t, s, smtp)
	}

	// The provider refuses the rotated secret and quotes it back. The app
	// becomes invalid, and a later run fails without calling the provider
	// until the app is updated.
	sw.call(t, http.MethodPatch, "/oauth-apps/"+app.ID, map[string]any{"clientSecret": sweepClientSecret + "-rotated"}, nil)
	expireToken(t, s.store, "sweep")
	sw.run(s.dagu.RunWithEnv(s.env, "start", "secret_sweep.yaml"), -1)
	var invalid struct{ Status, StatusReason string }
	sw.call(t, http.MethodGet, "/oauth-apps/"+app.ID, nil, &invalid)
	require.Equal(t, "invalid", invalid.Status)
	calls := provider.TokenCalls()
	sw.run(s.dagu.RunWithEnv(s.env, "start", "secret_sweep.yaml"), -1)
	require.Equal(t, calls, provider.TokenCalls(), "an invalid app calls no provider")
	sw.call(t, http.MethodPatch, "/oauth-apps/"+app.ID, map[string]any{"clientSecret": sweepClientSecret}, &invalid)
	require.Equal(t, "ok", invalid.Status)

	// sweep holds the same account and client, so removing imported
	// revokes nothing.
	sw.call(t, http.MethodDelete, "/connections/imported", nil, nil)
	require.Empty(t, provider.Revoked())

	sw.call(t, http.MethodDelete, "/connections/device", nil, nil)
	require.NotEmpty(t, devices.Revoked(), "the removal revoked the device connection's token")

	for _, path := range []string{
		"/connections", "/connections/sweep", "/connections/robot", "/oauth-apps", "/connection-attention",
		"/connection-providers", "/notification-settings/connection", "/notification-settings", "/dag-runs",
	} {
		sw.call(t, http.MethodGet, path, nil, nil)
	}
	for _, args := range [][]string{
		{"connection", "list"}, {"connection", "show", "sweep"}, {"connection", "show", "robot"}, {"connection", "apps", "list"},
		{"status", "secret_sweep.yaml"},
	} {
		sw.run(s.dagu.RunWithEnv(s.env, args...), 0)
	}
	sw.readMCP(t, map[string]any{"target": "connections"}, map[string]any{"target": "connection", "name": "sweep"})

	sw.add("server log", s.server.Output())
	sw.addFiles(t, homeOf(s.env))
	sw.addFiles(t, s.dagu.ProjectPath("."))
	sw.addFiles(t, tmp)
	sw.expectNone(t, slices.Concat(encodedForms(sweepClientSecret), encodedForms(sweepTokenPrefix))...)
	// The searched surfaces include the audit entry of the app's status
	// change, the run's masked log, the export step's output, and the
	// provider's refusal with the secret it quoted redacted. API audit
	// entries need a license; the API's tests search them.
	sw.expectSome(t, `"oauth_app_status_change"`, "token=*", "EXPORTED=token=*", "[redacted]")
}

// notifyThroughConnection sends a notification test email through the
// notification connection to smtp: while the connection needs a reconnect,
// the send fails, naming it, and once it is connected, the mail goes out.
func (s *sweep) notifyThroughConnection(t *testing.T, home serverHome, smtp *mailtest.SMTP) {
	t.Helper()
	s.call(t, http.MethodPut, "/notification-settings", map[string]any{"smtp": map[string]any{
		"host": smtp.Host, "port": smtp.Port, "username": smtp.Username, "from": smtp.Username, "connection": true,
	}}, nil)
	var channel struct{ ID string }
	s.call(t, http.MethodPost, "/notification-channels", map[string]any{
		"name": "ops-mail", "type": "email", "enabled": true, "email": map[string]any{"to": []string{"team@example.com"}},
	}, &channel)
	setStatus := func(status connection.TokenStatus) {
		ctx := context.Background()
		conn, err := home.store.Get(ctx, connection.NotificationKey())
		require.NoError(t, err)
		_, err = home.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
			st.Status = status
			return nil
		})
		require.NoError(t, err)
	}
	var tested struct {
		Results []struct {
			Delivered bool
			Error     string
		}
	}
	sent := len(smtp.Deliveries())
	setStatus(connection.TokenStatusNeedsReconnect)
	s.call(t, http.MethodPost, "/notification-channels/"+channel.ID+"/test", nil, &tested)
	require.Len(t, tested.Results, 1)
	require.False(t, tested.Results[0].Delivered)
	require.Contains(t, tested.Results[0].Error, connection.NotificationName)
	require.Len(t, smtp.Deliveries(), sent)

	setStatus(connection.TokenStatusConnected)
	s.call(t, http.MethodPost, "/notification-channels/"+channel.ID+"/test", nil, &tested)
	require.True(t, tested.Results[0].Delivered, tested.Results[0].Error)
	require.Len(t, smtp.Deliveries(), sent+1)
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

// send sends body as JSON to path, records the answer, and returns its
// status.
func (s *sweep) send(t *testing.T, method, path string, body any) int {
	t.Helper()
	status, data := s.api.send(t, method, path, body)
	s.add(method+" "+path, data)
	return status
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

// encodedForms returns marker and the base64 text that holds it at each
// byte offset, in the standard and URL-safe alphabets, as HTTP Basic auth
// and XOAUTH2 carry a secret.
func encodedForms(marker string) []string {
	forms := []string{marker}
	for offset := range 3 {
		enc := base64.StdEncoding.EncodeToString(append(make([]byte, offset), marker...))
		// Keep the characters whose six bits all come from marker.
		std := enc[(8*offset+5)/6 : 8*(offset+len(marker))/6]
		forms = append(forms, std, strings.NewReplacer("+", "-", "/", "_").Replace(std))
	}
	return forms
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

// expireToken marks the access token of the default namespace's connection
// name as expired, so its next use refreshes it.
func expireToken(t *testing.T, store connection.Store, name string) {
	t.Helper()
	ctx := context.Background()
	conn, err := store.Get(ctx, connection.Key{Workspace: namespace.DefaultName, Name: name})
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
