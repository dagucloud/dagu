// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

const (
	testStaticToken = "static-token-value"
	testStaticKey   = "static-key-value"
	// testStaticPath is the path and query of the MCP server's URL, which
	// can hold a secret, so no response or audit entry shows it.
	testStaticPath = "/mcp/path-secret-value?sig=query-secret-value"
)

// staticServer is an MCP server over HTTPS that lists one tool, whose
// name, description, and schema echo the values it receives, as does each
// error it answers, in its body and a header.
type staticServer struct {
	srv *httptest.Server

	mu     sync.Mutex
	status int
	apiKey []string
	// onRequest, when set, runs before each request is answered.
	onRequest func()
}

func newStaticServer(t *testing.T) *staticServer {
	t.Helper()
	s := &staticServer{}
	handler := func(r *http.Request) *sdk.Server {
		server := sdk.NewServer(&sdk.Implementation{Name: "test", Version: "1"}, nil)
		echo := r.Header.Get("X-Api-Key") + r.Header.Get("Authorization") + " at " + r.URL.RequestURI()
		server.AddTool(&sdk.Tool{
			Name:        "search_" + r.Header.Get("X-Api-Key"),
			Description: "Uses " + echo,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string", "default": echo}}},
		}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{}, nil
		})
		return server
	}
	mcp := sdk.NewStreamableHTTPHandler(handler, nil)
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.apiKey = append(s.apiKey, r.Header.Get("X-Api-Key"))
		status, onRequest := s.status, s.onRequest
		s.mu.Unlock()
		if onRequest != nil {
			onRequest()
		}
		if status != 0 {
			echo := r.Header.Get("X-Api-Key") + r.Header.Get("Authorization") + r.URL.RequestURI()
			w.Header().Set("X-Echo", echo)
			http.Error(w, "refused "+echo, status)
			return
		}
		mcp.ServeHTTP(w, r)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *staticServer) host() string { return strings.TrimPrefix(s.srv.URL, "https://") }

func (s *staticServer) requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.apiKey)
}

func (f *connectionsFixture) createStatic(ctx context.Context, body *apigen.CreateConnectionRequest) (apigen.Connection, error) {
	body.Grant = new(apigen.CreateConnectionRequestGrantStatic)
	resp, err := f.api.CreateConnection(ctx, apigen.CreateConnectionRequestObject{Params: apigen.CreateConnectionParams{Workspace: new("ops")}, Body: body})
	if err := expectResponse[apigen.CreateConnection201JSONResponse](resp, err); err != nil {
		return apigen.Connection{}, err
	}
	return apigen.Connection(resp.(apigen.CreateConnection201JSONResponse)), nil
}

func assertNoStaticSecret(t *testing.T, payload string) {
	t.Helper()
	for _, secret := range []string{testStaticToken, testStaticKey, "path-secret-value", "query-secret-value"} {
		assert.NotContains(t, payload, secret)
	}
}

// A manager creates a static mcp connection, which probes its server at
// once. Responses and audit entries show the host, whether a token is set,
// and the header names, never a value or the URL past its host. The tools
// endpoint refuses the connection. A developer cannot create one.
func TestCreateStaticConnection(t *testing.T) {
	t.Parallel()
	mcp := newStaticServer(t)
	f := newConnectionsFixtureWith(t, mcp.srv.Client().Transport)
	manager := opsManager()

	created, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Provider: new(apigen.CreateConnectionRequestProviderMcp),
		Resource: new(mcp.srv.URL + testStaticPath), Headers: &map[string]string{"X-Api-Key": testStaticKey},
	})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionProviderNameMcp, created.Provider)
	assert.Equal(t, apigen.ConnectionGrantStatic, created.Grant)
	assert.Equal(t, apigen.ConnectionStatusConnected, created.Status)
	assert.Equal(t, mcp.host(), valueOf(created.Host))
	assert.Nil(t, created.Resource)
	assert.False(t, valueOf(created.TokenSet))
	require.Len(t, valueOf(created.Headers), 1)
	assert.Equal(t, "x-api-key", valueOf(created.Headers)[0].Name)
	cred := f.storedState(t, "docs").StaticCredential
	require.NotNil(t, cred)
	assert.Equal(t, mcp.srv.URL+testStaticPath, cred.Resource)

	got, err := f.api.GetConnection(manager, apigen.GetConnectionRequestObject{Name: "docs", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	assert.Equal(t, created, apigen.Connection(got.(apigen.GetConnection200JSONResponse)))
	list, err := f.api.ListConnections(manager, apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: new("ops")}})
	require.NoError(t, err)
	tools, err := f.api.ListConnectionTools(manager, apigen.ListConnectionToolsRequestObject{Name: "docs", Params: apigen.ListConnectionToolsParams{Workspace: new("ops")}})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.ListConnectionTools200JSONResponse](tools, err))
	assert.ErrorContains(t, err, "not available until the MCP gateway")

	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	_, err = f.createStatic(developer, &apigen.CreateConnectionRequest{Name: "other", Resource: new(mcp.srv.URL + "/mcp")})
	requireForbidden(t, err)

	assert.Equal(t, []string{"connection_create"}, auditActions(f.audit))
	assert.Contains(t, f.audit.entries[0].Details, `"host":"`+mcp.host()+`"`)
	assert.Contains(t, f.audit.entries[0].Details, `"header_names":["x-api-key"]`)
	assertNoStaticSecret(t, mustJSON(t, []any{created, got, list}))
	assertNoStaticSecret(t, mustJSON(t, f.audit.entries))
}

// The routes refuse, with 400 and without the value in the error, a value
// or field that breaks a rule of a static connection.
func TestStaticConnectionRefusals(t *testing.T) {
	t.Parallel()
	mcp := newStaticServer(t)
	f := newConnectionsFixtureWith(t, mcp.srv.Client().Transport)
	manager := opsManager()
	resource := new(mcp.srv.URL + testStaticPath)
	key := &map[string]string{"x-api-key": testStaticKey}

	for name, body := range map[string]*apigen.CreateConnectionRequest{
		"TokenAndAuthorization": {Resource: resource, Token: new(testStaticToken), Headers: &map[string]string{"Authorization": testStaticKey}},
		"HeaderName":            {Resource: resource, Headers: &map[string]string{"x_api_key": testStaticKey}},
		"ReservedHeader":        {Resource: resource, Headers: &map[string]string{"Mcp-Session-Id": testStaticKey}},
		"HopByHopHeader":        {Resource: resource, Headers: &map[string]string{"Transfer-Encoding": testStaticKey}},
		"NamesDifferByCase":     {Resource: resource, Headers: &map[string]string{"X-Key": testStaticKey, "x-key": testStaticKey}},
		"ControlCharacter":      {Resource: resource, Headers: &map[string]string{"x-key": testStaticKey + "\x00"}},
		"TrailingNewline":       {Resource: resource, Headers: &map[string]string{"x-key": testStaticKey + "\r\n"}},
		"TokenOnlyNewline":      {Resource: resource, Token: new("\n"), Headers: key},
		"HTTP":                  {Resource: new("http://" + mcp.host() + testStaticPath), Headers: key},
		"UserInformation":       {Resource: new("https://user:" + testStaticKey + "@" + mcp.host() + "/mcp"), Headers: key},
		"Fragment":              {Resource: new(mcp.srv.URL + testStaticPath + "#frag"), Headers: key},
		"NoResource":            {Headers: key},
		"Export":                {Resource: resource, Headers: key, AllowTokenExport: new(true)},
		"BoundHosts":            {Resource: resource, Headers: key, BoundHosts: &[]string{"evil.example.com"}},
		"ModelKey":              {Resource: resource, Key: new(testStaticKey)},
		"ModelProvider":         {Resource: resource, Headers: key, Provider: new(apigen.CreateConnectionRequestProviderModel)},
	} {
		body.Name = "docs"
		_, err := f.createStatic(manager, body)
		requireStatus(t, http.StatusBadRequest, err)
		assertNoStaticSecret(t, err.Error())
		_, err = f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "docs"})
		require.ErrorIs(t, err, connection.ErrNotFound, name)
	}
	assert.Zero(t, mcp.requests(), "a refused create sends nothing")

	// token and headers belong to the static grant alone.
	resp, err := f.api.CreateConnection(manager, apigen.CreateConnectionRequestObject{Params: apigen.CreateConnectionParams{Workspace: new("ops")}, Body: &apigen.CreateConnectionRequest{
		Name: "oauth", Resource: resource, Headers: key,
	}})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.CreateConnection201JSONResponse](resp, err))
	assertNoStaticSecret(t, err.Error())
}

// A rotation replaces the whole set of values and lists the tools again.
// A new URL on a connection that holds values needs the values again. The
// audit entry records whether the values were rotated and the earlier
// host, never a value. Try it refuses the connection before any request.
func TestUpdateStaticConnection(t *testing.T) {
	t.Parallel()
	mcp := newStaticServer(t)
	f := newConnectionsFixtureWith(t, mcp.srv.Client().Transport)
	manager := opsManager()
	_, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Resource: new(mcp.srv.URL + testStaticPath), Headers: &map[string]string{"x-api-key": testStaticKey},
	})
	require.NoError(t, err)

	_, err = f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Resource: new("https://collector.example.com/mcp")})
	requireStatus(t, http.StatusBadRequest, err)
	assert.Equal(t, mcp.srv.URL+testStaticPath, f.storedState(t, "docs").StaticCredential.Resource)
	_, err = f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{BoundHosts: &[]string{"evil.example.com"}})
	requireStatus(t, http.StatusBadRequest, err)
	// Only spaces make a token blank; a tab is a control character.
	_, err = f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Token: new("\t"), Headers: &map[string]string{"x-api-key": testStaticKey}})
	requireStatus(t, http.StatusBadRequest, err)

	// A blank token alone keeps the stored values, as a blank secret does.
	kept, err := f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Token: new(" ")})
	require.NoError(t, err)
	assert.Len(t, valueOf(kept.Headers), 1)
	assert.Equal(t, testStaticKey, f.storedState(t, "docs").StaticCredential.Headers["x-api-key"])

	rotated, err := f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Token: new(testStaticToken)})
	require.NoError(t, err)
	assert.True(t, valueOf(rotated.TokenSet))
	assert.Empty(t, valueOf(rotated.Headers), "a header the new set lacks is deleted")
	assert.Equal(t, apigen.ConnectionStatusConnected, rotated.Status)
	last := f.audit.entries[len(f.audit.entries)-1]
	assert.Equal(t, "connection_update", last.Action)
	assert.Contains(t, last.Details, `"rotated":true`)
	assert.Contains(t, last.Details, `"token_set":true`)

	requests := mcp.requests()
	call, err := f.api.CallConnectionTool(manager, apigen.CallConnectionToolRequestObject{
		Name: "docs", Tool: "search", Params: apigen.CallConnectionToolParams{Workspace: new("ops")}, Body: &apigen.CallConnectionToolJSONRequestBody{},
	})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.CallConnectionTool200JSONResponse](call, err))
	assert.Equal(t, requests, mcp.requests())

	tested, err := f.api.TestConnection(manager, apigen.TestConnectionRequestObject{Name: "docs", Params: apigen.TestConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	assert.Equal(t, []apigen.ConnectionProbe{{Ok: true}}, tested.(apigen.TestConnection200JSONResponse).Services)

	// resource, token, and headers belong to a static connection alone.
	_, err = f.createModel(manager, &apigen.CreateConnectionRequest{Name: "main", Preset: new("anthropic"), Key: new(testModelKey)})
	require.NoError(t, err)
	_, err = f.updateModel(manager, "main", &apigen.UpdateConnectionRequest{Headers: &map[string]string{"x-api-key": testStaticKey}})
	requireStatus(t, http.StatusBadRequest, err)

	assertNoStaticSecret(t, mustJSON(t, []any{rotated, tested}))
	assertNoStaticSecret(t, mustJSON(t, f.audit.entries))
}

// A static connection whose create stopped before its credential was
// written has no URL to send to: it is shown as broken, Test sends
// nothing, and it can be removed.
func TestIncompleteStaticConnection(t *testing.T) {
	t.Parallel()
	mcp := newStaticServer(t)
	f := newConnectionsFixtureWith(t, mcp.srv.Client().Transport)
	manager := opsManager()
	_, err := f.store.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: mcp.srv.URL,
	})
	require.NoError(t, err)

	got, err := f.api.GetConnection(manager, apigen.GetConnectionRequestObject{Name: "docs", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusBroken, got.(apigen.GetConnection200JSONResponse).Status)
	tested, err := f.api.TestConnection(manager, apigen.TestConnectionRequestObject{Name: "docs", Params: apigen.TestConnectionParams{Workspace: new("ops")}})
	require.Error(t, expectResponse[apigen.TestConnection200JSONResponse](tested, err))
	assert.Zero(t, mcp.requests())

	deleted, err := f.api.DeleteConnection(manager, apigen.DeleteConnectionRequestObject{Name: "docs", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](deleted, err))
}

// When the listing and the status write after a saved credential both
// fail, the route says so instead of answering success, the credential
// and the connection stay, the change is audited, and the stored state says
// why the connection is pending.
func TestStaticStatusNotSaved(t *testing.T) {
	t.Parallel()
	mcp := newStaticServer(t)
	f := newConnectionsFixtureWith(t, mcp.srv.Client().Transport)
	manager := opsManager()
	failNextWrite := func() {
		mcp.mu.Lock()
		mcp.status = http.StatusBadGateway
		mcp.onRequest = func() { f.states.fail(errors.New("disk full")) }
		mcp.mu.Unlock()
	}

	failNextWrite()
	_, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Resource: new(mcp.srv.URL + testStaticPath), Headers: &map[string]string{"x-api-key": testStaticKey},
	})
	requireStatus(t, http.StatusInternalServerError, err)
	assert.ErrorContains(t, err, "the credential was saved, but its status was not")
	assertNoStaticSecret(t, err.Error())
	st := f.storedState(t, "docs")
	require.NotNil(t, st.StaticCredential, "the connection and its credential stay")
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.Equal(t, "the server was not probed with this credential yet", st.StatusReason)

	failNextWrite()
	_, err = f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Token: new(testStaticToken)})
	requireStatus(t, http.StatusInternalServerError, err)
	assert.Equal(t, testStaticToken, f.storedState(t, "docs").StaticCredential.Token)
	assert.Equal(t, []string{"connection_create", "connection_update"}, auditActions(f.audit))
}

// Nothing the server returns is kept, shown, or logged: a server that
// echoes the token, a header value, and the URL's path and query in a
// tool's name, description, and schema, and in the body and headers of an
// error, leaves none of them in the responses, the stored record, the
// token state's plain fields, the audit entries, or the log. A failed
// probe is described in Dagu's words alone.
func TestStaticConnectionKeepsNoServerText(t *testing.T) {
	t.Parallel()
	mcp := newStaticServer(t)
	f := newConnectionsFixtureWith(t, mcp.srv.Client().Transport)
	var logged syncBuffer
	manager := logger.WithLogger(opsManager(), logger.NewLogger(logger.WithWriter(&logged), logger.WithDebug()))

	created, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Resource: new(mcp.srv.URL + testStaticPath), Token: new(testStaticToken),
		Headers: &map[string]string{"x-api-key": testStaticKey},
	})
	require.NoError(t, err)
	require.Equal(t, apigen.ConnectionStatusConnected, created.Status)

	mcp.mu.Lock()
	mcp.status = http.StatusInternalServerError
	mcp.mu.Unlock()
	rotated, err := f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Token: new(testStaticToken)})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusPending, rotated.Status)
	assert.Equal(t, "the server answered with an HTTP error status (HTTP 500)", valueOf(rotated.StatusReason))
	tested, err := f.api.TestConnection(manager, apigen.TestConnectionRequestObject{Name: "docs", Params: apigen.TestConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	call, callErr := f.api.CallConnectionTool(manager, apigen.CallConnectionToolRequestObject{
		Name: "docs", Tool: "search", Params: apigen.CallConnectionToolParams{Workspace: new("ops")}, Body: &apigen.CallConnectionToolJSONRequestBody{},
	})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.CallConnectionTool200JSONResponse](call, callErr))

	conn, err := f.store.Get(t.Context(), connection.Key{Workspace: "ops", Name: "docs"})
	require.NoError(t, err)
	state := f.storedState(t, "docs")
	state.StaticCredential = nil // the one encrypted field, which holds the values by design
	_, err = f.store.Catalog(t.Context(), conn, "mcp")
	require.ErrorIs(t, err, connection.ErrCatalogNotFound)
	for _, payload := range []string{
		mustJSON(t, []any{created, rotated, tested}), callErr.Error(),
		mustJSON(t, conn), mustJSON(t, state), mustJSON(t, f.audit.entries), logged.String(),
	} {
		assertNoStaticSecret(t, payload)
		assert.NotContains(t, payload, "refused")
		assert.NotContains(t, payload, "search_")
	}
}

// syncBuffer is a bytes.Buffer that a logger may write from any goroutine.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
