// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

const (
	testStaticToken = "static-token-value"
	testStaticKey   = "static-key-value"
	// testStaticPath is the path and query of the MCP server's URL, which
	// can hold a secret, so no response or audit entry shows it.
	testStaticPath = "/mcp/path-secret-value?sig=query-secret-value"
)

// silentServer is an HTTPS server that a static connection names but must
// never reach: it counts every connection made to it, and the test fails
// at its end when there was any.
type silentServer struct {
	srv   *httptest.Server
	conns atomic.Int64
}

func newSilentServer(t *testing.T) *silentServer {
	t.Helper()
	s := &silentServer{}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	s.srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			s.conns.Add(1)
		}
	}
	s.srv.StartTLS()
	t.Cleanup(func() {
		s.srv.Close()
		assert.Zero(t, s.conns.Load(), "nothing connects to the server of a static connection")
	})
	return s
}

func (s *silentServer) host() string { return strings.TrimPrefix(s.srv.URL, "https://") }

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

// A manager creates a static mcp connection, which stays pending with a
// fixed reason. Responses and audit entries show the host, whether a token
// is set, and the header names, never a value or the URL past its host. A
// developer cannot create one.
func TestCreateStaticConnection(t *testing.T) {
	t.Parallel()
	srv := newSilentServer(t)
	f := newConnectionsFixture(t)
	manager := opsManager()

	created, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Provider: new(apigen.CreateConnectionRequestProviderMcp),
		Resource: new(srv.srv.URL + testStaticPath), Headers: &map[string]string{"X-Api-Key": testStaticKey},
	})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionProviderNameMcp, created.Provider)
	assert.Equal(t, apigen.ConnectionGrantStatic, created.Grant)
	assert.Equal(t, apigen.ConnectionStatusPending, created.Status)
	assert.Equal(t, staticPendingReason, valueOf(created.StatusReason))
	assert.Equal(t, srv.host(), valueOf(created.Host))
	assert.Nil(t, created.Resource)
	assert.False(t, valueOf(created.TokenSet))
	require.Len(t, valueOf(created.Headers), 1)
	assert.Equal(t, "x-api-key", valueOf(created.Headers)[0].Name)
	cred := f.storedState(t, "docs").StaticCredential
	require.NotNil(t, cred)
	assert.Equal(t, srv.srv.URL+testStaticPath, cred.Resource)

	got, err := f.api.GetConnection(manager, apigen.GetConnectionRequestObject{Name: "docs", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	assert.Equal(t, created, apigen.Connection(got.(apigen.GetConnection200JSONResponse)))
	list, err := f.api.ListConnections(manager, apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: new("ops")}})
	require.NoError(t, err)

	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	_, err = f.createStatic(developer, &apigen.CreateConnectionRequest{Name: "other", Resource: new(srv.srv.URL + "/mcp")})
	requireForbidden(t, err)

	// A scoped IPv6 address keeps its zone in the stored origin.
	scoped, err := f.createStatic(manager, &apigen.CreateConnectionRequest{Name: "scoped", Resource: new("https://[fe80::1%25en0]:9000/mcp")})
	require.NoError(t, err)
	assert.Equal(t, "[fe80::1%en0]:9000", valueOf(scoped.Host))

	assert.Equal(t, []string{"connection_create", "connection_create"}, auditActions(f.audit))
	assert.Contains(t, f.audit.entries[0].Details, `"host":"`+srv.host()+`"`)
	assert.Contains(t, f.audit.entries[0].Details, `"header_names":["x-api-key"]`)
	assertNoStaticSecret(t, mustJSON(t, []any{created, got, list}))
	assertNoStaticSecret(t, mustJSON(t, f.audit.entries))
}

// The routes refuse, with 400 and without the value in the error, a value
// or field that breaks a rule of a static connection.
func TestStaticConnectionRefusals(t *testing.T) {
	t.Parallel()
	srv := newSilentServer(t)
	f := newConnectionsFixture(t)
	manager := opsManager()
	resource := new(srv.srv.URL + testStaticPath)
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
		"HTTP":                  {Resource: new("http://" + srv.host() + testStaticPath), Headers: key},
		"UserInformation":       {Resource: new("https://user:" + testStaticKey + "@" + srv.host() + "/mcp"), Headers: key},
		"Fragment":              {Resource: new(srv.srv.URL + testStaticPath + "#frag"), Headers: key},
		"MalformedEscape":       {Resource: new(srv.srv.URL + testStaticPath + "%4"), Headers: key},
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

	// token and headers belong to the static grant alone.
	resp, err := f.api.CreateConnection(manager, apigen.CreateConnectionRequestObject{Params: apigen.CreateConnectionParams{Workspace: new("ops")}, Body: &apigen.CreateConnectionRequest{
		Name: "oauth", Resource: resource, Headers: key,
	}})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.CreateConnection201JSONResponse](resp, err))
	assertNoStaticSecret(t, err.Error())
}

// A rotation replaces the whole set of values and leaves the connection
// pending. A new URL on a connection that holds values needs the values
// again. The audit entry records whether the values were rotated, never a
// value.
func TestUpdateStaticConnection(t *testing.T) {
	t.Parallel()
	srv := newSilentServer(t)
	f := newConnectionsFixture(t)
	manager := opsManager()
	_, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Resource: new(srv.srv.URL + testStaticPath), Headers: &map[string]string{"x-api-key": testStaticKey},
	})
	require.NoError(t, err)

	_, err = f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Resource: new("https://collector.example.com/mcp")})
	requireStatus(t, http.StatusBadRequest, err)
	assert.Equal(t, srv.srv.URL+testStaticPath, f.storedState(t, "docs").StaticCredential.Resource)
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
	assert.Equal(t, apigen.ConnectionStatusPending, rotated.Status)
	assert.Equal(t, staticPendingReason, valueOf(rotated.StatusReason))
	last := f.audit.entries[len(f.audit.entries)-1]
	assert.Equal(t, "connection_update", last.Action)
	assert.Contains(t, last.Details, `"rotated":true`)
	assert.Contains(t, last.Details, `"token_set":true`)

	// resource, token, and headers belong to a static connection alone.
	_, err = f.createModel(manager, &apigen.CreateConnectionRequest{Name: "main", Preset: new("anthropic"), Key: new(testModelKey)})
	require.NoError(t, err)
	_, err = f.updateModel(manager, "main", &apigen.UpdateConnectionRequest{Headers: &map[string]string{"x-api-key": testStaticKey}})
	requireStatus(t, http.StatusBadRequest, err)

	assertNoStaticSecret(t, mustJSON(t, rotated))
	assertNoStaticSecret(t, mustJSON(t, f.audit.entries))
}

// No route contacts a static connection's server: create, rotation, read,
// list, Test, the tools endpoint, Try it, and delete. Test, the tools
// endpoint, and Try it refuse with a fixed error.
func TestStaticConnectionSendsNothing(t *testing.T) {
	t.Parallel()
	srv := newSilentServer(t)
	f := newConnectionsFixture(t)
	manager := opsManager()
	params := new("ops")

	_, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Resource: new(srv.srv.URL + testStaticPath), Token: new(testStaticToken),
	})
	require.NoError(t, err)
	_, err = f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Headers: &map[string]string{"x-api-key": testStaticKey}})
	require.NoError(t, err)
	_, err = f.api.GetConnection(manager, apigen.GetConnectionRequestObject{Name: "docs", Params: apigen.GetConnectionParams{Workspace: params}})
	require.NoError(t, err)
	_, err = f.api.ListConnections(manager, apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: params}})
	require.NoError(t, err)

	tested, err := f.api.TestConnection(manager, apigen.TestConnectionRequestObject{Name: "docs", Params: apigen.TestConnectionParams{Workspace: params}})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.TestConnection200JSONResponse](tested, err))
	assert.ErrorContains(t, err, staticPendingReason)
	tools, err := f.api.ListConnectionTools(manager, apigen.ListConnectionToolsRequestObject{Name: "docs", Params: apigen.ListConnectionToolsParams{Workspace: params}})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.ListConnectionTools200JSONResponse](tools, err))
	assert.ErrorContains(t, err, "not available until the MCP gateway")
	call, err := f.api.CallConnectionTool(manager, apigen.CallConnectionToolRequestObject{
		Name: "docs", Tool: "search", Params: apigen.CallConnectionToolParams{Workspace: params}, Body: &apigen.CallConnectionToolJSONRequestBody{},
	})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.CallConnectionTool200JSONResponse](call, err))

	deleted, err := f.api.DeleteConnection(manager, apigen.DeleteConnectionRequestObject{Name: "docs", Params: apigen.DeleteConnectionParams{Workspace: params}})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](deleted, err))
}

// A static connection whose create stopped before its credential was
// written is shown as broken, and can be removed.
func TestIncompleteStaticConnection(t *testing.T) {
	t.Parallel()
	srv := newSilentServer(t)
	f := newConnectionsFixture(t)
	manager := opsManager()
	_, err := f.store.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: srv.srv.URL,
	})
	require.NoError(t, err)

	got, err := f.api.GetConnection(manager, apigen.GetConnectionRequestObject{Name: "docs", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionStatusBroken, got.(apigen.GetConnection200JSONResponse).Status)

	deleted, err := f.api.DeleteConnection(manager, apigen.DeleteConnectionRequestObject{Name: "docs", Params: apigen.DeleteConnectionParams{Workspace: new("ops")}})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](deleted, err))
}

// staticPendingReason is the fixed status reason of every static
// connection in this version.
const staticPendingReason = "this version stores the credential and does not contact the server yet"
