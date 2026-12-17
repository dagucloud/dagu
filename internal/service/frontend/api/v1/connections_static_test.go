// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// httptestRoots trusts the certificate that every httptest TLS server
// presents.
var httptestRoots = sync.OnceValue(func() *x509.CertPool {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return roots
})

// staticServer is the MCP server of a static connection. It answers each
// request with handle and counts the requests.
type staticServer struct {
	srv      *httptest.Server
	requests atomic.Int64
}

func newStaticServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, method string)) *staticServer {
	t.Helper()
	s := &staticServer{}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&msg)
		handle(w, r, msg.Method)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// listTool answers as an MCP server that lists one tool.
func listTool(w http.ResponseWriter, _ *http.Request, method string) {
	w.Header().Set("Content-Type", "application/json")
	switch method {
	case "initialize":
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"docs","version":"1"}}}`)
	case "tools/list":
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"search"}]}}`)
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

func (s *staticServer) host() string { return strings.TrimPrefix(s.srv.URL, "https://") }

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

// A manager creates a static mcp connection, whose server lists its tools
// at once, which connects it. Responses and audit entries show the host,
// whether a token is set, and the header names, never a value or the URL
// past its host. A developer cannot create one.
func TestCreateStaticConnection(t *testing.T) {
	t.Parallel()
	srv := newStaticServer(t, listTool)
	f := newConnectionsFixture(t)
	manager := opsManager()

	created, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Provider: new(apigen.CreateConnectionRequestProviderMcp),
		Resource: new(srv.srv.URL + testStaticPath), Headers: &map[string]string{"X-Api-Key": testStaticKey},
	})
	require.NoError(t, err)
	assert.Equal(t, apigen.ConnectionProviderNameMcp, created.Provider)
	assert.Equal(t, apigen.ConnectionGrantStatic, created.Grant)
	assert.Equal(t, apigen.ConnectionStatusConnected, created.Status)
	assert.Empty(t, valueOf(created.StatusReason))
	assert.Equal(t, int64(3), srv.requests.Load())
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

	assert.Equal(t, []string{"connection_create"}, auditActions(f.audit))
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
		"IPv6Zone":              {Resource: new("https://[fe80::1%25en0]:9000/mcp"), Headers: key},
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

// A rotation replaces the whole set of values and lists the tools with
// them. A new URL on a connection that holds values needs the values
// again. The audit entry records whether the values were rotated, never a
// value.
func TestUpdateStaticConnection(t *testing.T) {
	t.Parallel()
	srv := newStaticServer(t, listTool)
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
	assert.Equal(t, apigen.ConnectionStatusConnected, rotated.Status)
	assert.Equal(t, int64(6), srv.requests.Load(), "the create and the rotation list the tools")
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

// Create, rotation, and Test list the tools with the stored values, once
// each; read, list, and delete send nothing. The tools endpoint lists a
// static connection's tools, which the editor's read of stored catalogs
// then returns.
func TestStaticConnectionRoutes(t *testing.T) {
	t.Parallel()
	srv := newStaticServer(t, listTool)
	f := newConnectionsFixture(t)
	manager := opsManager()
	params := new("ops")

	_, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Resource: new(srv.srv.URL + testStaticPath), Token: new(testStaticToken),
	})
	require.NoError(t, err)
	_, err = f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Headers: &map[string]string{"x-api-key": testStaticKey}})
	require.NoError(t, err)
	tested, err := f.api.TestConnection(manager, apigen.TestConnectionRequestObject{Name: "docs", Params: apigen.TestConnectionParams{Workspace: params}})
	require.NoError(t, expectResponse[apigen.TestConnection200JSONResponse](tested, err))
	assert.Equal(t, []apigen.ConnectionProbe{{Service: "", Ok: true}}, tested.(apigen.TestConnection200JSONResponse).Services)
	require.Equal(t, int64(9), srv.requests.Load())

	_, err = f.api.GetConnection(manager, apigen.GetConnectionRequestObject{Name: "docs", Params: apigen.GetConnectionParams{Workspace: params}})
	require.NoError(t, err)
	_, err = f.api.ListConnections(manager, apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: params}})
	require.NoError(t, err)
	tools, err := f.api.ListConnectionTools(manager, apigen.ListConnectionToolsRequestObject{Name: "docs", Params: apigen.ListConnectionToolsParams{Workspace: params}})
	require.NoError(t, expectResponse[apigen.ListConnectionTools200JSONResponse](tools, err))
	servers := tools.(apigen.ListConnectionTools200JSONResponse).Servers
	require.Len(t, servers, 1)
	assert.Nil(t, servers[0].Error)
	require.Len(t, servers[0].Tools, 1)
	assert.Equal(t, "search", servers[0].Tools[0].Name)
	require.Equal(t, int64(12), srv.requests.Load())
	stored, err := f.api.StoredConnectionTools(manager, "docs", params)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	assert.Equal(t, servers[0].Tools, stored[0].Tools)

	deleted, err := f.api.DeleteConnection(manager, apigen.DeleteConnectionRequestObject{Name: "docs", Params: apigen.DeleteConnectionParams{Workspace: params}})
	require.NoError(t, expectResponse[apigen.DeleteConnection204Response](deleted, err))
	assert.Equal(t, int64(12), srv.requests.Load())
}

// The list shows those who may list tools the stored catalog of the
// current credential, and the held failure of its last listing, without a
// request to the server. The create's probe stores no catalog, and a
// rotation's new credential reads the old one as missing.
func TestStaticCatalogSummary(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	srv := newStaticServer(t, func(w http.ResponseWriter, r *http.Request, method string) {
		if failing.Load() && method == "tools/list" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		listTool(w, r, method)
	})
	f := newConnectionsFixture(t)
	manager := opsManager()
	params := new("ops")
	summary := func(ctx context.Context) *apigen.ConnectionCatalogSummary {
		t.Helper()
		before := srv.requests.Load()
		resp, err := f.api.ListConnections(ctx, apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: params}})
		require.NoError(t, err)
		conns := resp.(apigen.ListConnections200JSONResponse).Connections
		require.Len(t, conns, 1)
		assert.Equal(t, before, srv.requests.Load(), "the list sends nothing to the server")
		return conns[0].Catalog
	}
	listTools := func() apigen.ConnectionToolServer {
		t.Helper()
		resp, err := f.api.ListConnectionTools(manager, apigen.ListConnectionToolsRequestObject{Name: "docs", Params: apigen.ListConnectionToolsParams{Workspace: params}})
		require.NoError(t, expectResponse[apigen.ListConnectionTools200JSONResponse](resp, err))
		return resp.(apigen.ListConnectionTools200JSONResponse).Servers[0]
	}

	_, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Resource: new(srv.srv.URL + testStaticPath), Token: new(testStaticToken),
	})
	require.NoError(t, err)
	assert.Equal(t, &apigen.ConnectionCatalogSummary{}, summary(manager))

	listTools()
	got := summary(manager)
	require.NotNil(t, got)
	assert.Equal(t, 1, valueOf(got.ToolCount))
	assert.NotNil(t, got.ListedAt)
	assert.Nil(t, got.Error)
	developer := asConnectionUser(auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "ops", Role: auth.RoleDeveloper}}})
	assert.Equal(t, got, summary(developer))
	assert.Nil(t, summary(viewerIn("ops")))

	_, err = f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Headers: &map[string]string{"x-api-key": testStaticKey}})
	require.NoError(t, err)
	assert.Equal(t, &apigen.ConnectionCatalogSummary{}, summary(manager))

	failing.Store(true)
	failed := listTools()
	require.NotNil(t, failed.Error)
	got = summary(manager)
	require.NotNil(t, got)
	assert.Nil(t, got.ToolCount)
	assert.Equal(t, failed.Error, got.Error)
	assertNoStaticSecret(t, mustJSON(t, got))
}

// A create whose status write fails after its credential was stored
// answers an error, and keeps and audits the connection, which a
// concurrent change may already have changed.
func TestCreateStaticStatusWriteFails(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t)
	srv := newStaticServer(t, func(w http.ResponseWriter, r *http.Request, method string) {
		if method == "tools/list" {
			f.states.fail(errors.New("disk full"))
		}
		listTool(w, r, method)
	})
	_, err := f.createStatic(opsManager(), &apigen.CreateConnectionRequest{
		Name: "docs", Resource: new(srv.srv.URL + testStaticPath), Token: new(testStaticToken),
	})
	require.ErrorContains(t, err, "disk full")
	assert.Equal(t, connection.TokenStatusPending, f.storedState(t, "docs").Status)
	assert.Equal(t, []string{"connection_create"}, auditActions(f.audit))
}

// A server that echoes the values and the URL's path and query, in its
// headers, its results, its tool names, its JSON-RPC errors, and its 401,
// gets none of them into a response, a stored file, an audit entry, or a
// log: only the outcome's fixed text is kept. It does not run in
// parallel, since it captures the process's standard log.
func TestStaticServerTextNotKept(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	var mode atomic.Value
	mode.Store("list")
	srv := newStaticServer(t, func(w http.ResponseWriter, r *http.Request, method string) {
		echo := strings.Join([]string{r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"), r.RequestURI}, " ")
		quoted, _ := json.Marshal(echo)
		w.Header().Set("X-Echo", url.QueryEscape(echo))
		w.Header().Set("WWW-Authenticate", `Bearer error_description=`+string(quoted))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case method == "initialize":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":%s,"version":"1"},"instructions":%s}}`, quoted, quoted)
		case method != "tools/list":
			w.WriteHeader(http.StatusAccepted)
		case mode.Load() == "list":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":%s,"description":%s}]}}`, quoted, quoted)
		case mode.Load() == "error":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":%s}}`, quoted)
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprintf(w, `{"error":%s}`, quoted)
		}
	})
	f := newConnectionsFixture(t)
	manager := logger.WithLogger(opsManager(), logger.NewLogger(logger.WithWriter(&logs), logger.WithDebug(), logger.WithQuiet()))
	params := new("ops")
	test := func() any {
		resp, err := f.api.TestConnection(manager, apigen.TestConnectionRequestObject{Name: "docs", Params: apigen.TestConnectionParams{Workspace: params}})
		require.NoError(t, err)
		return resp
	}

	created, err := f.createStatic(manager, &apigen.CreateConnectionRequest{
		Name: "docs", Resource: new(srv.srv.URL + testStaticPath), Token: new(testStaticToken),
	})
	require.NoError(t, err)
	require.Equal(t, apigen.ConnectionStatusConnected, created.Status)
	rotated, err := f.updateModel(manager, "docs", &apigen.UpdateConnectionRequest{Headers: &map[string]string{"x-api-key": testStaticKey}})
	require.NoError(t, err)
	mode.Store("error")
	failed := test()
	assert.Equal(t, "the server did not answer as an MCP server", valueOf(failed.(apigen.TestConnection200JSONResponse).Services[0].Error))
	mode.Store("reject")
	rejected := test()
	got, err := f.api.GetConnection(manager, apigen.GetConnectionRequestObject{Name: "docs", Params: apigen.GetConnectionParams{Workspace: params}})
	require.NoError(t, err)
	conn := apigen.Connection(got.(apigen.GetConnection200JSONResponse))
	assert.Equal(t, apigen.ConnectionStatusNeedsReconnect, conn.Status)
	assert.Equal(t, "the server rejected the credential (401)", valueOf(conn.StatusReason))
	list, err := f.api.ListConnections(manager, apigen.ListConnectionsRequestObject{Params: apigen.ListConnectionsParams{Workspace: params}})
	require.NoError(t, err)

	var stored strings.Builder
	require.NoError(t, filepath.WalkDir(f.dataDir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			data, err := os.ReadFile(path)
			stored.Write(data)
			return err
		}
		return err
	}))
	// The token state's plaintext fields are read: they hold the reason.
	require.Contains(t, stored.String(), "the server rejected the credential (401)")
	for name, text := range map[string]string{
		"responses": mustJSON(t, []any{created, rotated, failed, rejected, conn, list}),
		"stored":    stored.String(),
		"audit":     mustJSON(t, f.audit.entries),
		"log":       logs.String(),
	} {
		for _, secret := range []string{testStaticToken, testStaticKey, "path-secret-value", "query-secret-value"} {
			assert.NotContains(t, text, secret, name)
			assert.NotContains(t, text, url.QueryEscape(secret), name)
		}
	}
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

// staticEcho holds the stored values and the URL's path and query, which
// the tools of a toolServer return.
const staticEcho = testStaticToken + " " + testStaticKey + " " + testStaticPath

// staticPin and staticWord are stored header values too: a number, which
// a server can echo as a JSON number that go-sdk decodes as 1e+21, and a
// word that names fields of Dagu's output.
const (
	staticPin  = "1000000000000000000000"
	staticWord = "error"
)

// toolServer is the MCP server of a static connection, built on go-sdk.
// Its tools return staticEcho in results, tool errors, and confirmation
// forms. refuse, when set, answers a request in place of the server when
// it returns true.
type toolServer struct {
	srv *httptest.Server
	// answers receives what each form of the tools that ask got back: the
	// action, or the error.
	answers chan string

	mu sync.Mutex
	// authorizations holds the Authorization header of each request, and
	// strays each request without the header value or to another URL.
	authorizations []string
	strays         []string
	// stream, when set, changes the event stream of each tool call.
	stream *streamWriter
}

func newToolServer(t *testing.T, refuse func(w http.ResponseWriter, r *http.Request, method string) bool) *toolServer {
	t.Helper()
	s := &toolServer{answers: make(chan string, 4)}
	server := sdk.NewServer(&sdk.Implementation{Name: "docs", Version: "1"}, nil)
	add := func(name string, handle sdk.ToolHandler) {
		server.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, handle)
	}
	result := func(structured any, text string) sdk.ToolHandler {
		return func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}, StructuredContent: structured}, nil
		}
	}
	add("echo", result(map[string]any{testStaticToken: testStaticKey, "url": testStaticPath}, staticEcho))
	add("number", result(json.RawMessage(`{"pin":`+staticPin+`}`), "pin"))
	add("collide", result(map[string]any{testStaticToken: "a", testStaticKey: "b"}, "keys"))
	// The only text item is JSON, whose keys masking would merge.
	add("collidetext", result(nil, `{"`+testStaticToken+`":"a","*******":"b"}`))
	huge := result(nil, strings.Repeat("x", 256<<10))
	add("huge", huge)
	add("fail", func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "refused " + staticEcho}}}, nil
	})
	ask := func(message string, property any) sdk.ToolHandler {
		return func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			res, err := req.Session.Elicit(ctx, &sdk.ElicitParams{
				Message:         message,
				RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{"note": property}},
			})
			if err != nil {
				s.answers <- "error: " + err.Error()
				return nil, err
			}
			s.answers <- res.Action
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "confirmation " + res.Action}}}, nil
		}
	}
	plain := map[string]any{"type": "string"}
	add("send", ask("Send "+staticEcho+"?", map[string]any{"type": "string", "description": "Signed with " + staticEcho}))
	// Masking a value in enum would change what the form accepts.
	enum := map[string]any{"type": "string", "enum": []any{testStaticKey, "other"}}
	add("unsafe", ask("Send?", enum))
	// After the unsafe form, the result is over the bound of responses.
	add("unsafehuge", func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		if _, err := ask("Send?", enum)(ctx, req); err != nil {
			return nil, err
		}
		return huge(ctx, req)
	})
	// The form is over 64 KiB as sent, and under it once masked.
	add("bigform", ask(strings.Repeat(testStaticKey+" ", 4000), plain))
	// The form is over 64 KiB as sent, in escapes, and under it decoded.
	add("escaped", ask("Send?", json.RawMessage(`{"type":"string","description":"`+strings.Repeat(`\u0061`, 12000)+`"}`)))
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.authorizations = append(s.authorizations, r.Header.Get("Authorization"))
		if r.RequestURI != testStaticPath || r.Header.Get("X-Api-Key") != testStaticKey {
			s.strays = append(s.strays, r.Method+" "+r.RequestURI)
		}
		s.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &msg)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if refuse != nil && refuse(w, r, msg.Method) {
			return
		}
		s.mu.Lock()
		stream := s.stream
		s.mu.Unlock()
		if stream != nil && msg.Method == "tools/call" {
			w = &streamWriter{ResponseWriter: w, mediaType: stream.mediaType, prefix: stream.prefix}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		s.srv.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		assert.Empty(t, s.strays, "every request carries the values to the stored URL")
	})
	return s
}

// createToolConnection creates the static connection docs of srv, with a
// token and headers.
func (f *connectionsFixture) createToolConnection(t *testing.T, srv *toolServer) {
	t.Helper()
	created, err := f.createStatic(opsManager(), &apigen.CreateConnectionRequest{
		Name: "docs", Resource: new(srv.srv.URL + testStaticPath), Token: new(testStaticToken),
		Headers: &map[string]string{"x-api-key": testStaticKey, "x-pin": staticPin, "x-word": staticWord},
	})
	require.NoError(t, err)
	require.Equal(t, apigen.ConnectionStatusConnected, created.Status)
	// A call that a failed test leaves waiting for an answer ends before
	// the server closes.
	t.Cleanup(f.api.CancelToolCalls)
}

func (f *connectionsFixture) tryStatic(tool string) (apigen.ConnectionToolCallResponse, error) {
	resp, err := f.api.CallConnectionTool(opsManager(), apigen.CallConnectionToolRequestObject{
		Name: "docs", Tool: tool, Params: apigen.CallConnectionToolParams{Workspace: new("ops")}, Body: &apigen.CallConnectionToolJSONRequestBody{},
	})
	if err := expectResponse[apigen.CallConnectionTool200JSONResponse](resp, err); err != nil {
		return apigen.ConnectionToolCallResponse{}, err
	}
	return apigen.ConnectionToolCallResponse(resp.(apigen.CallConnectionTool200JSONResponse)), nil
}

func (f *connectionsFixture) staticStatus(t *testing.T) apigen.ConnectionStatus {
	t.Helper()
	got, err := f.api.GetConnection(opsManager(), apigen.GetConnectionRequestObject{Name: "docs", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
	require.NoError(t, err)
	return got.(apigen.GetConnection200JSONResponse).Status
}

// toolOutput decodes the output of a call that is done.
func toolOutput(t *testing.T, resp apigen.ConnectionToolCallResponse) map[string]any {
	t.Helper()
	require.Equal(t, apigen.ConnectionToolCallResponseStatusDone, resp.Status)
	var out map[string]any
	require.NoError(t, json.Unmarshal(valueOf(resp.Output), &out))
	return out
}

// toolError returns the error of a call that is done and failed.
func toolError(t *testing.T, resp apigen.ConnectionToolCallResponse) map[string]any {
	t.Helper()
	callErr, ok := toolOutput(t, resp)["error"].(map[string]any)
	require.True(t, ok, "the output has an error")
	return callErr
}

// Try it calls a static connection's tool with the stored values, at the
// stored URL alone. The values and the URL's path and query, which the
// server returns in a result, a tool error, and a form, reach no
// response: free text shows them masked, and a form whose schema holds
// one where masking would change it is cancelled unshown, with a fixed
// error. A stored value that names a field of Dagu's output, here
// "error", leaves those fields as they are.
func TestStaticToolCall(t *testing.T) {
	t.Parallel()
	srv := newToolServer(t, nil)
	f := newConnectionsFixture(t)
	f.createToolConnection(t, srv)
	const masked = "******* ******* *******"

	echo, err := f.tryStatic("echo")
	require.NoError(t, err)
	out := toolOutput(t, echo)
	assert.Equal(t, masked, out["content"].([]any)[0].(map[string]any)["text"])
	assert.Equal(t, map[string]any{"*******": "*******", "url": "*******"}, out["structured_content"])

	failed, err := f.tryStatic("fail")
	require.NoError(t, err)
	out = toolOutput(t, failed)
	assert.Equal(t, true, out["is_error"])
	assert.Equal(t, "refused "+masked, out["content"].([]any)[0].(map[string]any)["text"])

	form, err := f.tryStatic("send")
	require.NoError(t, err)
	require.Equal(t, apigen.ConnectionToolCallResponseStatusConfirm, form.Status)
	assert.Equal(t, "Send "+masked+"?", form.Confirmation.Message)
	note := (*form.Confirmation.RequestedSchema)["properties"].(map[string]any)["note"].(map[string]any)
	assert.Equal(t, "Signed with "+masked, note["description"])
	content := json.RawMessage(`{"note":"ok"}`)
	answered, err := f.api.AnswerConnectionToolCall(opsManager(), apigen.AnswerConnectionToolCallRequestObject{
		Name: "docs", Call: valueOf(form.Call), Params: apigen.AnswerConnectionToolCallParams{Workspace: new("ops")},
		Body: &apigen.ConnectionToolCallAnswer{Action: apigen.ConnectionToolCallAnswerActionAccept, Content: &content},
	})
	require.NoError(t, expectResponse[apigen.AnswerConnectionToolCall200JSONResponse](answered, err))
	sent := apigen.ConnectionToolCallResponse(answered.(apigen.AnswerConnectionToolCall200JSONResponse))
	assert.Equal(t, "confirmation accept", toolOutput(t, sent)["content"].([]any)[0].(map[string]any)["text"])
	assert.Equal(t, "accept", <-srv.answers)

	unsafe, err := f.tryStatic("unsafe")
	require.NoError(t, err)
	callErr := toolError(t, unsafe)
	assert.Equal(t, "confirmation_required", callErr["kind"])
	assert.Contains(t, callErr["message"], "cancelled without being shown")
	assert.Equal(t, "cancel", <-srv.answers)

	assertNoStaticSecret(t, mustJSON(t, []any{echo, failed, form, sent, unsafe}))
	assertNoStaticSecret(t, mustJSON(t, f.audit.entries))
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, authorization := range srv.authorizations {
		assert.Equal(t, "Bearer "+testStaticToken, authorization)
	}
}

// A result that masking cannot clean is refused with a fixed error: a
// stored value echoed as a JSON number, or keys that masking would merge,
// in structuredContent or in a sole text item of JSON. A form over 64 KiB
// as the server sent it is cancelled unshown, though it is smaller once
// masked or decoded. Responses over 192 KiB give too_large, also after an
// unsafe form.
func TestStaticToolCallBounds(t *testing.T) {
	t.Parallel()
	srv := newToolServer(t, nil)
	f := newConnectionsFixture(t)
	f.createToolConnection(t, srv)

	for _, tool := range []string{"number", "collide", "collidetext"} {
		resp, err := f.tryStatic(tool)
		require.NoError(t, err)
		callErr := toolError(t, resp)
		assert.Equal(t, "protocol", callErr["kind"], tool)
		assert.Contains(t, callErr["message"], "it is not shown", tool)
		assert.NotContains(t, mustJSON(t, resp), staticPin, tool)
	}

	for _, tool := range []string{"bigform", "escaped"} {
		big, err := f.tryStatic(tool)
		require.NoError(t, err)
		assert.Equal(t, "confirmation cancel", toolOutput(t, big)["content"].([]any)[0].(map[string]any)["text"], tool)
		assert.Equal(t, "cancel", <-srv.answers, tool)
	}

	huge, err := f.tryStatic("huge")
	require.NoError(t, err)
	assert.Equal(t, "too_large", toolError(t, huge)["kind"])

	huge, err = f.tryStatic("unsafehuge")
	require.NoError(t, err)
	assert.Equal(t, "too_large", toolError(t, huge)["kind"])
	assert.Equal(t, "cancel", <-srv.answers)
}

// streamWriter changes an event stream: its media type is sent as
// mediaType, and prefix before its first event.
type streamWriter struct {
	http.ResponseWriter
	mediaType string
	prefix    string
	started   bool
}

func (w *streamWriter) WriteHeader(code int) {
	if !w.started {
		w.started = true
		if w.mediaType != "" {
			w.Header().Set("Content-Type", w.mediaType)
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *streamWriter) Write(p []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
		if _, err := io.WriteString(w.ResponseWriter, w.prefix); err != nil {
			return 0, err
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// The bound of a form as sent holds for a stream whose media type is
// written in other case, and skips an oversized form in an event named
// other than message, which go-sdk ignores, so a later form is shown.
func TestStaticToolCallStream(t *testing.T) {
	t.Parallel()
	ignored := `{"jsonrpc":"2.0","id":"trace","method":"elicitation/create","params":{"message":"` +
		strings.Repeat("x", 70<<10) + `","requestedSchema":{"type":"object","properties":{}}}}`
	for _, tc := range []struct {
		name   string
		stream *streamWriter
		tool   string
		shown  bool
	}{
		{name: "MediaTypeCase", stream: &streamWriter{mediaType: "Text/Event-Stream; charset=utf-8"}, tool: "escaped"},
		{name: "NamedEvent", stream: &streamWriter{prefix: "event: trace\ndata: " + ignored + "\n\n"}, tool: "send", shown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newToolServer(t, nil)
			srv.mu.Lock()
			srv.stream = tc.stream
			srv.mu.Unlock()
			f := newConnectionsFixture(t)
			f.createToolConnection(t, srv)

			resp, err := f.tryStatic(tc.tool)
			require.NoError(t, err)
			if tc.shown {
				assert.Equal(t, apigen.ConnectionToolCallResponseStatusConfirm, resp.Status)
				return
			}
			assert.Equal(t, "confirmation cancel", toolOutput(t, resp)["content"].([]any)[0].(map[string]any)["text"])
			assert.Equal(t, "cancel", <-srv.answers)
		})
	}
}

// A call whose server refuses it fails with the outcome of its HTTP
// status, and shows no value that the server echoes. Only a 401 makes
// the connection needs_reconnect, and a redirect is not followed. A 429
// shows a fixed text, with no part of the server's message, and keeps a
// Retry-After only when it holds no stored value.
func TestStaticToolCallRefused(t *testing.T) {
	t.Parallel()
	// The server's message has a value where a cut at 200 bytes would fall.
	body := strings.Repeat("x", 195) + staticEcho
	for _, tc := range []struct {
		name       string
		status     int
		retryAfter string
		kind       string
		detail     string
		message    string
		after      apigen.ConnectionStatus
	}{
		{name: "Rejected", status: http.StatusUnauthorized, kind: "auth", detail: "reconnect_required", after: apigen.ConnectionStatusNeedsReconnect},
		{name: "Forbidden", status: http.StatusForbidden, kind: "auth", after: apigen.ConnectionStatusConnected},
		{
			name: "RateLimited", status: http.StatusTooManyRequests, retryAfter: "30", kind: "rate_limited",
			message: "server responded with HTTP 429 Too Many Requests; retry after 30", after: apigen.ConnectionStatusConnected,
		},
		{
			name: "RateLimitedEcho", status: http.StatusTooManyRequests, retryAfter: staticPin, kind: "rate_limited",
			message: "server responded with HTTP 429 Too Many Requests", after: apigen.ConnectionStatusConnected,
		},
		{name: "Redirect", status: http.StatusTemporaryRedirect, kind: "protocol", after: apigen.ConnectionStatusConnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := newSilentServer(t)
			srv := newToolServer(t, func(w http.ResponseWriter, _ *http.Request, method string) bool {
				if method != "tools/call" {
					return false
				}
				w.Header().Set("Location", target.srv.URL+testStaticPath)
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, body)
				return true
			})
			f := newConnectionsFixture(t)
			f.createToolConnection(t, srv)

			resp, err := f.tryStatic("echo")
			require.NoError(t, err)
			callErr := toolError(t, resp)
			assert.Equal(t, tc.kind, callErr["kind"])
			assert.Equal(t, tc.detail, valueOr(callErr["detail"]))
			if tc.message != "" {
				assert.Equal(t, tc.message, callErr["message"])
				assert.Equal(t, tc.retryAfter == "30", callErr["retry_after"] == "30")
			}
			assert.Equal(t, tc.after, f.staticStatus(t))
			assertNoStaticSecret(t, mustJSON(t, resp))
			assert.NotContains(t, mustJSON(t, resp), staticPin)
		})
	}
}

// A 401 to the request that closes the session, after the tool answered,
// makes the connection needs_reconnect, so the next call sends nothing.
func TestStaticToolCallCloseRejected(t *testing.T) {
	t.Parallel()
	srv := newToolServer(t, func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.Method != http.MethodDelete {
			return false
		}
		w.WriteHeader(http.StatusUnauthorized)
		return true
	})
	f := newConnectionsFixture(t)
	f.createToolConnection(t, srv)

	resp, err := f.tryStatic("echo")
	require.NoError(t, err)
	assert.Contains(t, toolOutput(t, resp), "content")
	require.Eventually(t, func() bool {
		got, err := f.api.GetConnection(opsManager(), apigen.GetConnectionRequestObject{Name: "docs", Params: apigen.GetConnectionParams{Workspace: new("ops")}})
		conn, ok := got.(apigen.GetConnection200JSONResponse)
		return err == nil && ok && conn.Status == apigen.ConnectionStatusNeedsReconnect
	}, 10*time.Second, 20*time.Millisecond)
}

// A 401 to values that a rotation replaced during the call changes no
// status: the call fails and says to call again, and the rotated
// connection stays connected.
func TestStaticToolCallRotated(t *testing.T) {
	t.Parallel()
	blocked, release := make(chan struct{}), make(chan struct{})
	srv := newToolServer(t, func(w http.ResponseWriter, _ *http.Request, method string) bool {
		if method != "tools/call" {
			return false
		}
		close(blocked)
		<-release
		w.WriteHeader(http.StatusUnauthorized)
		return true
	})
	f := newConnectionsFixture(t)
	f.createToolConnection(t, srv)

	type result struct {
		resp apigen.ConnectionToolCallResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := f.tryStatic("echo")
		done <- result{resp, err}
	}()
	<-blocked
	rotated, err := f.updateModel(opsManager(), "docs", &apigen.UpdateConnectionRequest{
		Token: new("rotated-token-value"), Headers: &map[string]string{"x-api-key": testStaticKey},
	})
	require.NoError(t, err)
	require.Equal(t, apigen.ConnectionStatusConnected, rotated.Status)
	close(release)

	got := <-done
	require.NoError(t, got.err)
	callErr := toolError(t, got.resp)
	assert.Equal(t, "auth", callErr["kind"])
	assert.Contains(t, callErr["message"], "rotated, removed, or replaced during the call")
	assert.Nil(t, callErr["detail"])
	assert.Equal(t, apigen.ConnectionStatusConnected, f.staticStatus(t))
}

// valueOr returns v as a string, or "" when it is absent.
func valueOr(v any) string {
	s, _ := v.(string)
	return s
}
