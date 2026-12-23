// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcptest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/test"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const Timeout = 30 * time.Second

type Server struct {
	server test.Server
}

func NewServer(t *testing.T) *Server {
	t.Helper()

	return &Server{server: test.SetupServer(t)}
}

// NewAuthServer returns a server with built-in auth and an admin account.
// Each mutate changes its configuration first.
func NewAuthServer(t *testing.T, mutate ...func(*config.Config)) *Server {
	t.Helper()

	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Server.Auth.Mode = config.AuthModeBuiltin
		cfg.Server.Auth.Builtin.Token.Secret = "jwt-secret-key"
		cfg.Server.Auth.Builtin.Token.TTL = 24 * time.Hour
		for _, m := range mutate {
			m(cfg)
		}
	}))

	server.Client().Post("/api/v1/auth/setup", api.SetupRequest{
		Username: "admin",
		Password: "adminpass",
	}).ExpectStatus(http.StatusOK).Send(t)

	return &Server{server: server}
}

func Context(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	t.Cleanup(cancel)
	return ctx
}

func StructuredMap(t *testing.T, result *mcpsdk.CallToolResult) map[string]any {
	t.Helper()

	require.NotNil(t, result)
	require.NotNil(t, result.StructuredContent)

	switch content := result.StructuredContent.(type) {
	case map[string]any:
		return content
	case json.RawMessage:
		return decodeMap(t, content)
	case []byte:
		return decodeMap(t, content)
	default:
		data, err := json.Marshal(content)
		require.NoError(t, err)
		return decodeMap(t, data)
	}
}

func (s *Server) Connect(t *testing.T, token string) *mcpsdk.ClientSession {
	t.Helper()

	return s.ConnectWithProtocol(t, token, "")
}

// ConnectWithProtocol connects on MCP protocol revision version, or on the
// client's latest revision when version is empty.
func (s *Server) ConnectWithProtocol(t *testing.T, token, version string) *mcpsdk.ClientSession {
	t.Helper()

	session, err := s.tryConnect(t, token, version)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func decodeMap(t *testing.T, data []byte) map[string]any {
	t.Helper()

	var result map[string]any
	require.NoError(t, json.Unmarshal(data, &result))
	return result
}

func (s *Server) TryConnect(t *testing.T, token string) (*mcpsdk.ClientSession, error) {
	t.Helper()

	return s.tryConnect(t, token, "")
}

func (s *Server) tryConnect(t *testing.T, token, version string) (*mcpsdk.ClientSession, error) {
	t.Helper()

	ctx := Context(t)
	client := mcpsdk.NewClient(&mcpsdk.Implementation{
		Name:    "dagu-conformance",
		Version: "v0.0.0",
	}, nil)

	transport := &mcpsdk.StreamableClientTransport{
		Endpoint:             s.Endpoint(),
		DisableStandaloneSSE: true,
	}
	if token != "" {
		transport.HTTPClient = &http.Client{
			Transport: bearerTransport{
				token: token,
				base:  http.DefaultTransport,
			},
		}
	}

	return client.Connect(ctx, transport, &mcpsdk.ClientSessionOptions{ProtocolVersion: version})
}

func (s *Server) CreateAPIKey(t *testing.T, name string, surfaces ...api.CreateAPIKeyRequestAllowedSurfaces) string {
	t.Helper()

	token := s.adminToken(t)
	resp := s.server.Client().Post("/api/v1/api-keys", api.CreateAPIKeyRequest{
		Name:             name,
		Role:             api.UserRoleViewer,
		AllowedSurfaces:  surfaces,
		AttributionClass: api.CreateAPIKeyRequestAttributionClassServiceAccount,
	}).WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)

	var result api.CreateAPIKeyResponse
	resp.Unmarshal(t, &result)
	require.NotEmpty(t, result.Key)
	return result.Key
}

// ImportInventories imports inventories, in the form dagu nodes export
// prints, as the administrator of a server from NewAuthServer.
func (s *Server) ImportInventories(t *testing.T, inventories []map[string]any) {
	t.Helper()

	s.server.Client().Post("/api/v1/inventory-imports", inventories).
		WithBearerToken(s.adminToken(t)).ExpectStatus(http.StatusOK).Send(t)
}

// CreateConnection registers an OAuth app with clientSecret and creates the
// pending connection name on it, for DAGs without a workspace label, as
// the administrator of a server from NewAuthServer.
func (s *Server) CreateConnection(t *testing.T, name, clientSecret string) {
	t.Helper()

	token := s.adminToken(t)
	clientID, clientType, agent := "client-id", api.OAuthClientTypeDesktop, true
	resp := s.server.Client().Post("/api/v1/oauth-apps", api.CreateOAuthAppRequest{
		Name:         "Mail",
		Provider:     api.CreateOAuthAppRequestProviderGoogle,
		ClientId:     &clientID,
		ClientSecret: &clientSecret,
		ClientType:   &clientType,
		Agent:        &agent,
	}).WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
	var app api.OAuthApp
	resp.Unmarshal(t, &app)

	s.server.Client().Post("/api/v1/connections", api.CreateConnectionRequest{
		Name:     name,
		App:      &app.Id,
		Services: []api.ConnectionServiceRequest{{Name: "gmail", Access: api.ConnectionAccessRead}},
	}).WithBearerToken(token).ExpectStatus(http.StatusCreated).Send(t)
}

func (s *Server) CreateDAG(t *testing.T, name, spec string) {
	t.Helper()

	s.server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: api.DAGName(name),
		Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)

	t.Cleanup(func() {
		_ = s.server.Client().Delete("/api/v1/dags/" + name).Send(t)
	})
}

// UpdateDAG saves spec as the DAG called name through the REST API, as the
// web editor does.
func (s *Server) UpdateDAG(t *testing.T, name, spec string) {
	t.Helper()

	var body api.UpdateDAGSpec200JSONResponse
	s.server.Client().Put("/api/v1/dags/"+name+"/spec", api.UpdateDAGSpecJSONRequestBody{Spec: spec}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &body)
	require.Empty(t, body.Errors)
}

func (s *Server) StartDAG(t *testing.T, name string) string {
	t.Helper()

	resp := s.server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t)

	var result api.ExecuteDAG200JSONResponse
	resp.Unmarshal(t, &result)
	require.NotEmpty(t, result.DagRunId)
	return string(result.DagRunId)
}

func (s *Server) WaitForDAGRunStatus(t *testing.T, name, dagRunID string, status api.Status) {
	t.Helper()

	// A failure reports the last poll's HTTP or run status as its error.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		resp := s.server.Client().Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s", name, dagRunID)).Send(t)
		if !assert.Equal(c, http.StatusOK, resp.Response.StatusCode()) {
			return
		}

		var result api.GetDAGRunDetails200JSONResponse
		resp.Unmarshal(t, &result)
		assert.Equal(c, status, result.DagRunDetails.Status)
	}, Timeout, 250*time.Millisecond,
		"dag run %s/%s never reached status %v", name, dagRunID, status)
}

func (s *Server) CreateCompletedRun(t *testing.T, name string) string {
	t.Helper()

	spec := fmt.Sprintf(`steps:
  - name: main
    run: "echo %s"
`, name)
	s.CreateDAG(t, name, spec)
	dagRunID := s.StartDAG(t, name)
	s.WaitForDAGRunStatus(t, name, dagRunID, api.StatusSuccess)

	// The finish timestamp is persisted moments after the terminal status
	// becomes visible; wait for it so fixture runs are fully recorded.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		resp := s.server.Client().Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s", name, dagRunID)).Send(t)
		if !assert.Equal(c, http.StatusOK, resp.Response.StatusCode()) {
			return
		}
		var result api.GetDAGRunDetails200JSONResponse
		resp.Unmarshal(t, &result)
		assert.NotEmpty(c, result.DagRunDetails.FinishedAt)
		assert.NotEqual(c, "-", result.DagRunDetails.FinishedAt)
	}, Timeout, 250*time.Millisecond, "dag run %s/%s never recorded a finish timestamp", name, dagRunID)

	return dagRunID
}

// CreateWaitingDAG stores a DAG that parks on both kinds of manual action: an
// open human task declaring a typed form, and an approval gate.
func (s *Server) CreateWaitingDAG(t *testing.T, name string) {
	t.Helper()

	s.CreateDAG(t, name, `steps:
  - name: release_review
    id: release_review
    action: human.task
    with:
      prompt: Choose the release target
      form:
        type: object
        title: Release review
        properties:
          environment:
            type: string
            enum: [staging, production]
        required: [environment]

  - name: deploy_gate
    id: deploy_gate
    run: "true"
    approval:
      prompt: Approve the deployment
      input: [ticket]
      required: [ticket]

  - name: record_release
    id: record_release
    depends: [release_review, deploy_gate]
    run: "echo ${steps.release_review.outputs.environment}"
`)
}

// CreateWaitingRun starts a DAG that parks on manual action and returns its
// DAG-run ID once the root run has reached its waiting checkpoint. Reaching a
// checkpoint needs no scheduler; only resuming from one does.
func (s *Server) CreateWaitingRun(t *testing.T, name string) string {
	t.Helper()

	s.CreateWaitingDAG(t, name)
	dagRunID := s.StartDAG(t, name)
	s.WaitForDAGRunStatus(t, name, dagRunID, api.StatusWaiting)

	return dagRunID
}

func (s *Server) adminToken(t *testing.T) string {
	t.Helper()

	resp := s.server.Client().Post("/api/v1/auth/login", api.LoginRequest{
		Username: "admin",
		Password: "adminpass",
	}).ExpectStatus(http.StatusOK).Send(t)

	var result api.LoginResponse
	resp.Unmarshal(t, &result)
	require.NotEmpty(t, result.Token)
	return result.Token
}

// Endpoint returns the URL of the server's MCP endpoint.
func (s *Server) Endpoint() string {
	return fmt.Sprintf("http://%s:%d/mcp", s.server.Config.Server.Host, s.server.Config.Server.Port)
}

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}

	req = req.Clone(req.Context())
	req.Header = req.Header.Clone()
	req.Header.Set("Authorization", "Bearer "+t.token)
	return base.RoundTrip(req)
}
