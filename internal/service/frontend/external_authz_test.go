// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/license"
)

func externalAuthzServerConfig(keysFile, pdpURL string) *config.Config {
	return &config.Config{
		DefaultExecMode: config.ExecutionModeLocal,
		Server: config.Server{
			APIBasePath: "/api/v1",
			Auth: config.Auth{
				Mode: config.AuthModeNone,
				External: config.AuthExternal{
					Enabled: true,
					Token: config.ExternalIdentityToken{
						Header: "X-Identity-Token", Issuer: "gw", Audience: "dagu",
						MaxAge: time.Minute, PublicKeysFile: keysFile,
					},
					AuthZEN: config.ExternalAuthZEN{BaseURL: pdpURL, Timeout: time.Second},
				},
			},
			AccessLog: config.AccessLogNone,
			Terminal:  config.TerminalConfig{MaxSessions: 5},
			SSE: config.SSEConfig{
				MaxTopicsPerConnection: 20,
				MaxClients:             100,
				HeartbeatInterval:      time.Hour,
			},
		},
		UI:       config.UI{MaxDashboardPageLimit: 100},
		Webhooks: config.WebhooksConfig{MaxPayloadSize: config.DefaultWebhookMaxPayloadSize},
	}
}

// externalAuthzServer is a server with the external authorization hook on,
// and the PDP it asks.
type externalAuthzServer struct {
	srv     *Server
	baseURL string
	client  *http.Client
	priv    ed25519.PrivateKey

	mu sync.Mutex
	// allowed holds the questions that the PDP allows, written as
	// "subject action type:id".
	allowed map[string]bool
}

// startExternalAuthzServer serves a server with the external authorization
// hook on until the test ends. Its PDP allows the questions in allowed.
// configure, when set, changes the setup before the server is built.
func startExternalAuthzServer(t *testing.T, configure func(*ServerConfig), allowed ...string) *externalAuthzServer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(pub)
	require.NoError(t, err)
	keysFile := filepath.Join(t.TempDir(), "keys.pem")
	require.NoError(t, os.WriteFile(keysFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600))

	s := &externalAuthzServer{priv: priv, allowed: make(map[string]bool)}
	for _, question := range allowed {
		s.allowed[question] = true
	}
	pdp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Subject  struct{ ID string }
			Action   struct{ Name string }
			Resource struct{ Type, ID string }
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		question := req.Subject.ID + " " + req.Action.Name + " " + req.Resource.Type + ":" + req.Resource.ID
		s.mu.Lock()
		decision := s.allowed[question]
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]bool{"decision": decision})
	}))
	t.Cleanup(pdp.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	setup := namespaceSetup(t, ctx, externalAuthzServerConfig(keysFile, pdp.URL), Stores{})
	if configure != nil {
		configure(&setup)
	}
	srv, err := NewServer(setup, WithListener(listener),
		WithLicenseManager(license.NewTestManager(license.FeatureSSO, license.FeatureRBAC)))
	require.NoError(t, err)
	parseSharedSpec(t, srv)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-serveDone:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Error("server did not shut down")
		}
	})

	s.srv = srv
	s.client = &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		Timeout:   5 * time.Second,
	}
	s.baseURL = "http://" + listener.Addr().String()
	require.Eventually(t, func() bool {
		resp, err := s.client.Get(s.baseURL + "/api/v1/health")
		if err != nil {
			return false
		}
		return resp.Body.Close() == nil
	}, 10*time.Second, 20*time.Millisecond, "server never started serving")
	return s
}

// token returns an identity token that names sub.
func (s *externalAuthzServer) token(t *testing.T, sub string) string {
	t.Helper()
	now := time.Now()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"iss": "gw", "aud": "dagu", "sub": sub,
		"iat": now.Add(-time.Second).Unix(), "exp": now.Add(time.Minute).Unix(),
	}).SignedString(s.priv)
	require.NoError(t, err)
	return signed
}

// send sends a request with body and the identity token tok, none when tok
// is empty.
func (s *externalAuthzServer) send(t *testing.T, method, path, tok string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.baseURL+path, body)
	require.NoError(t, err)
	if tok != "" {
		req.Header.Set("X-Identity-Token", tok)
	}
	resp, err := s.client.Do(req)
	require.NoError(t, err)
	return resp
}

// deny makes the PDP deny question from now on.
func (s *externalAuthzServer) deny(question string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.allowed, question)
}

func TestServerExternalAuthzGatesSurfaces(t *testing.T) {
	s := startExternalAuthzServer(t, func(setup *ServerConfig) {
		setup.Config.Server.SSE.HeartbeatInterval = 50 * time.Millisecond
	}, "alice server.read server:dagu", "carol stream.read namespace:default", "carol mcp.use server:dagu")
	ctx, baseURL := t.Context(), s.baseURL
	token := func(sub string) string { return s.token(t, sub) }
	send := func(method, path, tok string) *http.Response { return s.send(t, method, path, tok, nil) }
	status := func(method, path, tok string) int {
		resp := send(method, path, tok)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}
	// errorCode returns the code of the JSON error that a request gets.
	errorCode := func(method, path, tok string) string {
		resp := send(method, path, tok)
		defer func() { _ = resp.Body.Close() }()
		var body struct{ Code string }
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
		return body.Code
	}

	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/api/v1/health", ""))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodGet, "/api/v1/dags", ""))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodGet, "/api/v1/dags", token("alice")+"x"))
	assert.Equal(t, http.StatusForbidden, status(http.MethodGet, "/api/v1/dags", token("alice")))
	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/api/v1/openapi.json", token("alice")))
	assert.Equal(t, http.StatusForbidden, status(http.MethodGet, "/api/v1/openapi.json", token("bob")))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodGet, "/api/v1/events/stream", ""))
	assert.Equal(t, http.StatusForbidden, status(http.MethodGet, "/api/v1/events/stream", token("alice")))
	assert.Equal(t, "forbidden", errorCode(http.MethodGet, "/api/v1/events/stream", token("alice")))
	assert.Equal(t, http.StatusOK, status(http.MethodGet, "/api/v1/events/stream", token("carol")))
	assert.Equal(t, http.StatusUnauthorized, status(http.MethodPost, "/mcp", ""))
	assert.Equal(t, "unauthorized", errorCode(http.MethodPost, "/mcp", ""))
	assert.Equal(t, http.StatusForbidden, status(http.MethodPost, "/mcp", token("alice")))
	assert.NotContains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, status(http.MethodPost, "/mcp", token("carol")))

	// The right to use MCP does not include that to set up or test an identity.
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "v0.0.0"}, nil).Connect(ctx,
		&mcpsdk.StreamableClientTransport{
			Endpoint: baseURL + "/mcp", DisableStandaloneSSE: true,
			HTTPClient: &http.Client{Transport: identityTokenTransport(token("carol"))},
		}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	for _, action := range []string{"setup_identity", "test_identity"} {
		result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{
			Name: "dagu_execute", Arguments: map[string]any{"action": action, "name": "etl"},
		})
		require.NoError(t, err)
		output, _ := result.StructuredContent.(map[string]any)
		assert.Equal(t, "unauthorized", output["code"], "%s: %v", action, output)
	}

	// An open stream is asked again at each heartbeat and closes once the
	// policy no longer allows it.
	stream := send(http.MethodGet, "/api/v1/events/stream", token("carol"))
	defer func() { _ = stream.Body.Close() }()
	require.Equal(t, http.StatusOK, stream.StatusCode)
	s.deny("carol stream.read namespace:default")
	closed := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, stream.Body)
		closed <- err
	}()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("the stream stayed open after its grant was revoked")
	}
}

// identityTokenTransport sends its value as the identity token of each request.
type identityTokenTransport string

func (token identityTokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("X-Identity-Token", string(token))
	return http.DefaultTransport.RoundTrip(req)
}

func TestServerExternalAuthzFailsAtStart(t *testing.T) {
	cfg := externalAuthzServerConfig(filepath.Join(t.TempDir(), "missing.pem"), "http://127.0.0.1:1")
	_, err := NewServer(namespaceSetup(t, context.Background(), cfg, Stores{}))
	require.ErrorContains(t, err, "auth.external.token.public_keys_file")
}
