// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
)

const staticSecretPath = "/mcp/path-secret-0123"

// staticMCP is an MCP server over HTTPS with one tool, which answers
// every request with status instead while status is set.
type staticMCP struct {
	srv *httptest.Server

	mu       sync.Mutex
	status   int
	requests int
	keys     []string
	// onRequest, when set, runs before each request is answered.
	onRequest func()
}

func newStaticMCP(t *testing.T) *staticMCP {
	t.Helper()
	m := &staticMCP{}
	server := sdk.NewServer(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "search", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{}, nil
		})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	m.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.requests++
		m.keys = append(m.keys, r.Header.Get("X-Api-Key"))
		status, onRequest := m.status, m.onRequest
		m.mu.Unlock()
		if onRequest != nil {
			onRequest()
		}
		if status != 0 {
			http.Error(w, "refused "+r.Header.Get("Authorization"), status)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *staticMCP) answer(status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status = status
}

func (m *staticMCP) requestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests
}

func (m *staticMCP) sentKeys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.keys)
}

func (m *staticMCP) setOnRequest(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onRequest = fn
}

func (m *staticMCP) resource() string { return m.srv.URL + staticSecretPath + "?sig=query-secret" }

// newStaticFixture returns a fixture whose engine lists static connections
// on mcp, and a pending static connection to it, as a create stores it
// before its credential.
func newStaticFixture(t *testing.T, mcp *staticMCP) (*fixture, *connection.Connection) {
	t.Helper()
	f := newFixture(t)
	catalog, err := toolcatalog.New(toolcatalog.Config{
		Store:  f.writes,
		Locks:  f.stores.ConnectionCatalogLocks(),
		Lister: toolcatalog.NewMCPLister(nil, nil),
	})
	require.NoError(t, err)
	enc, err := f.stores.Encryptor()
	require.NoError(t, err)
	cfg := connect.Config{
		Store:          f.writes,
		Locks:          f.locks,
		Encryptor:      enc,
		OnStatusChange: f.changes.add,
		Catalog:        catalog,
		Transport:      mcp.srv.Client().Transport,
	}
	connect.SetClock(&cfg, f.clock.Now)
	f.engine, err = connect.New(cfg)
	require.NoError(t, err)
	conn, err := f.store.Create(context.Background(), &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: connection.ResourceOrigin(mcp.resource()),
	})
	require.NoError(t, err)
	return f, conn
}

func (f *fixture) stateOf(t *testing.T, conn *connection.Connection) *connection.TokenState {
	t.Helper()
	st, err := f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	return st
}

func (f *fixture) setStatus(t *testing.T, conn *connection.Connection, status connection.TokenStatus) {
	t.Helper()
	_, err := f.store.UpdateTokenState(context.Background(), conn, func(st *connection.TokenState) error {
		st.Status = status
		return nil
	})
	require.NoError(t, err)
}

func keyValues(value string) *connection.StaticValues {
	return &connection.StaticValues{Headers: map[string]string{"X-Api-Key": value}}
}

// The first write lists the tools, saves them, and connects the
// connection, recording no event.
func TestUpdateStaticCreate(t *testing.T) {
	t.Parallel()
	mcp := newStaticMCP(t)
	f, conn := newStaticFixture(t, mcp)

	_, _, err := f.engine.UpdateStatic(context.Background(), conn, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)
	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusConnected, st.Status)
	assert.Equal(t, int64(1), st.Generation)
	assert.Equal(t, &connection.StaticCredential{
		Resource: mcp.resource(), Headers: map[string]string{"x-api-key": "key-1"}, UpdatedAt: f.clock.Now(),
	}, st.StaticCredential)
	catalog, err := f.store.Catalog(context.Background(), conn, "mcp")
	require.NoError(t, err)
	assert.Len(t, catalog.Tools, 1)
	assert.Empty(t, f.changes.list())
}

// A first listing that fails leaves the connection pending with the
// server's error, without its secrets.
func TestUpdateStaticCreateFails(t *testing.T) {
	t.Parallel()
	mcp := newStaticMCP(t)
	mcp.answer(http.StatusUnauthorized)
	f, conn := newStaticFixture(t, mcp)

	_, _, err := f.engine.UpdateStatic(context.Background(), conn, connect.StaticUpdate{Resource: mcp.resource(), Values: &connection.StaticValues{Token: "tok-1"}})
	require.NoError(t, err)
	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.Contains(t, st.StatusReason, "rejected the connection's credential")
	for _, secret := range []string{"tok-1", "path-secret", "query-secret"} {
		assert.NotContains(t, st.StatusReason, secret)
	}
	assert.Empty(t, f.changes.list())
}

// On a connection that holds values, a new resource needs the values in
// the same change, so no stored value goes to a URL of a caller's choosing.
func TestUpdateStaticResourceNeedsValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mcp := newStaticMCP(t)
	f, conn := newStaticFixture(t, mcp)
	conn, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)
	before := f.stateOf(t, conn)
	requests := mcp.requestCount()

	elsewhere := mcp.srv.URL + "/collect"
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: elsewhere})
	require.ErrorIs(t, err, connection.ErrInvalid)
	assert.Equal(t, before, f.stateOf(t, conn))
	assert.Equal(t, requests, mcp.requestCount())

	// Without values, nothing stored can follow the new URL.
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: mcp.resource(), Values: &connection.StaticValues{}})
	require.NoError(t, err)
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: elsewhere})
	require.NoError(t, err)
	assert.Equal(t, elsewhere, f.stateOf(t, conn).StaticCredential.Resource)
}

// A rotation replaces the whole set of values, and one that lists the tools
// returns a connection that needs a reconnect to connected, reporting it.
func TestUpdateStaticRotation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mcp := newStaticMCP(t)
	f, conn := newStaticFixture(t, mcp)
	conn, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)
	f.setStatus(t, conn, connection.TokenStatusNeedsReconnect)

	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: &connection.StaticValues{Token: "tok-2"}})
	require.NoError(t, err)
	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusConnected, st.Status)
	assert.Equal(t, int64(2), st.Generation)
	assert.Equal(t, "tok-2", st.StaticCredential.Token)
	assert.Empty(t, st.StaticCredential.Headers, "a header the new set lacks is deleted")
	assert.Equal(t, mcp.resource(), st.StaticCredential.Resource)
	assert.Equal(t, []broker.StatusChange{{
		Connection: conn.Key(), ConnectionID: conn.ID,
		ConnectionFrom: connection.TokenStatusNeedsReconnect, ConnectionTo: connection.TokenStatusConnected,
	}}, f.changes.list())
}

// A rotation whose listing fails leaves the connection pending with the
// server's error, without its secrets, and records no event.
func TestUpdateStaticRotationFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mcp := newStaticMCP(t)
	f, conn := newStaticFixture(t, mcp)
	conn, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)

	mcp.answer(http.StatusBadGateway)
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: keyValues("key-2")})
	require.NoError(t, err)
	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.NotEmpty(t, st.StatusReason)
	assert.NotContains(t, st.StatusReason, "key-2")
	assert.Equal(t, "key-2", st.StaticCredential.Headers["x-api-key"])
	assert.Empty(t, f.changes.list())
}

// The record takes the origin of the credential that a change leaves
// stored, so a change that read the connection before another moved it
// does not put the earlier host back.
func TestUpdateStaticFollowsStoredResource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mcp := newStaticMCP(t)
	f, stale := newStaticFixture(t, mcp)
	_, _, err := f.engine.UpdateStatic(ctx, stale, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)

	// A closed port on the loopback answers at once, without any network.
	moved := "https://[::1]:1/mcp"
	_, _, err = f.engine.UpdateStatic(ctx, stale, connect.StaticUpdate{Resource: moved, Values: keyValues("key-2")})
	require.NoError(t, err)
	updated, _, err := f.engine.UpdateStatic(ctx, stale, connect.StaticUpdate{Values: keyValues("key-3")})
	require.NoError(t, err)

	st := f.stateOf(t, stale)
	assert.Equal(t, moved, st.StaticCredential.Resource)
	assert.Equal(t, "https://[::1]:1", updated.Resource)
	got, err := f.store.Get(ctx, stale.Key())
	require.NoError(t, err)
	assert.Equal(t, st.StaticCredential.Origin(), got.Resource)
}

// A record write that fails puts back the credential it followed, so the
// values and the resource stay in step.
func TestUpdateStaticRestoresCredential(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mcp := newStaticMCP(t)
	f, conn := newStaticFixture(t, mcp)
	conn, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)
	before := f.stateOf(t, conn)

	f.writes.onUpdate = func() error { return errors.New("disk full") }
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: "https://other.example.com/mcp", Values: keyValues("key-2")})
	require.ErrorContains(t, err, "disk full")
	after := f.stateOf(t, conn)
	assert.Equal(t, before.StaticCredential, after.StaticCredential)
	assert.Equal(t, before.Status, after.Status)
	assert.Equal(t, before.Generation+2, after.Generation, "a rejection of the briefly stored values matches nothing")
}

// Test connects a pending connection that lists its tools, leaves a
// connected one whose listing fails connected, and sends nothing for one
// that needs a rotation.
func TestTestStatic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mcp := newStaticMCP(t)
	mcp.answer(http.StatusBadGateway)
	f, conn := newStaticFixture(t, mcp)
	conn, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)
	require.Equal(t, connection.TokenStatusPending, f.stateOf(t, conn).Status)

	// A listing whose status cannot be saved fails the Test, so it never
	// reports success for a connection that stays pending.
	mcp.answer(0)
	f.writes.fail(errors.New("disk full"))
	probes, err := f.engine.Test(ctx, conn)
	require.NoError(t, err)
	require.Len(t, probes, 1)
	assert.Contains(t, probes[0].Error, "its status was not")
	f.writes.fail(nil)
	assert.Equal(t, connection.TokenStatusPending, f.stateOf(t, conn).Status)

	probes, err = f.engine.Test(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, []connection.Probe{{}}, probes)
	assert.Equal(t, connection.TokenStatusConnected, f.stateOf(t, conn).Status)

	mcp.answer(http.StatusUnauthorized)
	probes, err = f.engine.Test(ctx, conn)
	require.NoError(t, err)
	require.Len(t, probes, 1)
	assert.Contains(t, probes[0].Error, "rejected")
	assert.NotContains(t, probes[0].Error, "key-1")
	assert.Equal(t, connection.TokenStatusConnected, f.stateOf(t, conn).Status)

	f.setStatus(t, conn, connection.TokenStatusNeedsReconnect)
	requests := mcp.requestCount()
	_, err = f.engine.Test(ctx, conn)
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	assert.Equal(t, requests, mcp.requestCount())
}

// A rotation's credential write marks the connection pending and says
// why, so a rotation whose listing fails, and whose status write then
// fails too, never leaves the new credential marked connected, and the
// caller learns that the status was not saved.
func TestUpdateStaticStatusWriteFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mcp := newStaticMCP(t)
	f, conn := newStaticFixture(t, mcp)
	conn, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)
	require.Equal(t, connection.TokenStatusConnected, f.stateOf(t, conn).Status)

	// The listing fails, and every token state write after it fails too.
	mcp.answer(http.StatusBadGateway)
	mcp.setOnRequest(func() { f.writes.fail(errors.New("disk full")) })
	updated, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: keyValues("key-2")})
	require.ErrorIs(t, err, connect.ErrStatusNotSaved)
	assert.ErrorContains(t, err, "disk full")
	require.NotNil(t, updated)
	f.writes.fail(nil)
	st := f.stateOf(t, conn)
	assert.Equal(t, "key-2", st.StaticCredential.Headers["x-api-key"])
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.Equal(t, "the tools were not listed with this credential yet", st.StatusReason)
}

// A change that stopped after its credential write, before its record
// followed, is repaired by a Test, which then lists at the stored URL.
func TestTestStaticRepairsRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mcp := newStaticMCP(t)
	f, conn := newStaticFixture(t, mcp)
	conn, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)

	// A closed port on the loopback answers at once, without any network.
	moved := "https://[::1]:1/mcp"
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.StaticCredential.Resource = moved
		st.Generation++
		return nil
	})
	require.NoError(t, err)

	probes, err := f.engine.Test(ctx, conn)
	require.NoError(t, err)
	require.Len(t, probes, 1)
	assert.NotEmpty(t, probes[0].Error, "the listing went to the stored URL, which is closed")
	got, err := f.store.Get(ctx, conn.Key())
	require.NoError(t, err)
	assert.Equal(t, "https://[::1]:1", got.Resource)
}

// A Test waits while a change holds the connection's lock, and then sends
// the values that the change stored, never the ones it replaced.
func TestTestStaticWaitsForChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mcp := newStaticMCP(t)
	f, conn := newStaticFixture(t, mcp)
	conn, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)
	before := len(mcp.sentKeys())

	lock, err := f.stores.ConnectionLocks().TryLock(ctx, conn.Key())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := f.engine.Test(ctx, conn)
		done <- err
	}()
	select {
	case <-f.locks.contended:
	case <-time.After(30 * time.Second):
		t.Fatal("the Test did not wait for the connection's lock")
	}
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.StaticCredential.Headers = map[string]string{"x-api-key": "key-2"}
		st.Generation++
		return nil
	})
	require.NoError(t, err)
	lock.Unlock()
	require.NoError(t, <-done)

	sent := mcp.sentKeys()[before:]
	require.NotEmpty(t, sent)
	for _, key := range sent {
		assert.Equal(t, "key-2", key)
	}
}

// A Test given a copy of the record from before a change reads the record
// again under the lock, so a move back that stopped before its record
// followed is repaired, not taken as already in place.
func TestTestStaticReadsCurrentRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mcp := newStaticMCP(t)
	f, conn := newStaticFixture(t, mcp)
	stale, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: mcp.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)

	// A move to another host completes, then a move back stops after its
	// credential write, leaving the record on the other host.
	_, _, err = f.engine.UpdateStatic(ctx, stale, connect.StaticUpdate{Resource: "https://[::1]:1/mcp", Values: keyValues("key-2")})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, stale, func(st *connection.TokenState) error {
		st.StaticCredential.Resource = mcp.resource()
		st.Generation++
		return nil
	})
	require.NoError(t, err)

	probes, err := f.engine.Test(ctx, stale)
	require.NoError(t, err)
	assert.Equal(t, []connection.Probe{{}}, probes)
	got, err := f.store.Get(ctx, stale.Key())
	require.NoError(t, err)
	assert.Equal(t, stale.Resource, got.Resource)
}
