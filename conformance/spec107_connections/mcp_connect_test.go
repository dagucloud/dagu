// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"context"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/test/oauth2test"
)

const trackerGreeting = "hello from tracker"

// An mcp connection is added from its MCP server's URL alone. The server
// finds the authorization server through the MCP server's challenge,
// accepts its metadata for its issuer, registers a client for the
// connection (RFC 7591), and signs in with PKCE and the MCP server's URL as
// the resource (RFC 8707). An mcp.call step then calls the MCP server
// through the connection, naming neither a server nor a URL.
func TestMCPConnect(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("trusting the test certificates needs SSL_CERT_FILE, which only Linux honors")
	}
	as := oauth2test.New(t, oauth2test.Options{ClientID: "dagu-mcp", TLS: true, Registration: true, ExpiresIn: 3600})
	mcp := newProtectedMCPServer(t, as.URL)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	var certs []byte
	for _, der := range [][]byte{as.Certificate().Raw, mcp.Certificate().Raw} {
		certs = append(certs, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	require.NoError(t, os.WriteFile(ca, certs, 0o600))
	s := startServer(t, "SSL_CERT_FILE="+ca)
	resource := mcp.URL + "/mcp"

	var conn struct{ Provider, Resource string }
	s.api.call(t, http.MethodPost, "/connections", map[string]any{"name": "tracker", "resource": resource, "services": []any{}}, &conn)
	require.Equal(t, "mcp", conn.Provider)
	require.Equal(t, resource, conn.Resource)
	require.Len(t, as.Registrations(), 1)
	// The registered client records the localhost callback it was
	// registered with, since the server has no public URL.
	var apps struct {
		Apps []struct {
			CallbackURI string `json:"callbackUri"`
		}
	}
	s.api.call(t, http.MethodGet, "/oauth-apps", nil, &apps)
	require.Len(t, apps.Apps, 1)
	require.Equal(t, strings.TrimSuffix(string(s.api), "/api/v1")+"/oauth/callback", apps.Apps[0].CallbackURI)

	var start struct {
		Session          string
		AuthorizationURL string `json:"authorizationUrl"`
	}
	s.api.call(t, http.MethodPost, "/connections/tracker/authorization", map[string]any{}, &start)
	authURL, err := url.Parse(start.AuthorizationURL)
	require.NoError(t, err)
	require.Equal(t, resource, authURL.Query().Get("resource"))
	require.Equal(t, "S256", authURL.Query().Get("code_challenge_method"))
	// The browser follows the authorization server's redirect to the
	// server's callback.
	callback, err := http.NewRequestWithContext(t.Context(), http.MethodGet, as.Consent(t, start.AuthorizationURL), nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(callback)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var connected struct{ Status string }
	s.api.call(t, http.MethodPost, "/connections/tracker/authorization/confirm", map[string]any{"session": start.Session}, &connected)
	require.Equal(t, "connected", connected.Status)
	require.Equal(t, resource, as.Requests()[0].Resource)

	result := s.dagu.RunWithEnv(s.env, "start", "mcp_connection.yaml")
	result.ExpectExitCode(0)
	s.dagu.ExpectFileContains("whoami.out", trackerGreeting)
}

// newProtectedMCPServer serves an MCP server at /mcp over TLS that takes
// the access tokens of oauth2test. A request without one gets 401, whose
// challenge names the protected resource metadata, which names issuer.
func newProtectedMCPServer(t *testing.T, issuer string) *httptest.Server {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "tracker", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "whoami", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: trackerGreeting}}}, nil
		})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/metadata":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"resource":%q,"authorization_servers":[%q]}`, srv.URL+"/mcp", issuer)
		case strings.HasPrefix(r.Header.Get("Authorization"), "Bearer at-"):
			handler.ServeHTTP(w, r)
		default:
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/metadata"`, srv.URL))
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}
