// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect_test

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
)

const (
	staticPath = "/mcp/path-secret?sig=query-secret"
	// uncheckedReason is the reason of a credential whose probe has not
	// ended.
	uncheckedReason = "the server has not been probed with this credential yet"
	rejectedReason  = "the server rejected the credential (401)"
)

// mcpServer is a TLS MCP server that lists one tool. answer, when set,
// picks the status of a request from the key it carries and its method;
// 0 answers it as usual. It may block.
type mcpServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	answer func(key, method string) int
	seen   []string
}

func newMCPServer(t *testing.T) *mcpServer {
	t.Helper()
	s := &mcpServer{}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&msg)
		key := cmp.Or(r.Header.Get("X-Api-Key"), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		s.mu.Lock()
		s.seen = append(s.seen, key+" "+msg.Method)
		answer := s.answer
		s.mu.Unlock()
		if answer != nil {
			if status := answer(key, msg.Method); status != 0 {
				w.WriteHeader(status)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch msg.Method {
		case "initialize":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"t","version":"1"}}}`)
		case "tools/list":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"search"}]}}`)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *mcpServer) resource() string { return s.srv.URL + staticPath }

func (s *mcpServer) setAnswer(fn func(key, method string) int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = fn
}

func (s *mcpServer) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

// failList answers tools/list with status.
func failList(status int) func(key, method string) int {
	return func(_, method string) int {
		if method == "tools/list" {
			return status
		}
		return 0
	}
}

// newStaticFixture returns a fixture whose engine probes srv, and srv.
func newStaticFixture(t *testing.T) (*fixture, *mcpServer) {
	t.Helper()
	srv := newMCPServer(t)
	roots := x509.NewCertPool()
	// Every httptest TLS server presents this certificate.
	roots.AddCert(srv.srv.Certificate())
	return newFixture(t, func(cfg *connect.Config) { cfg.StaticProbe = mcpprobe.New(roots) }), srv
}

// staticConnection adds a static connection to srv, as a create stores it
// before its credential.
func (f *fixture) staticConnection(t *testing.T, srv *mcpServer) *connection.Connection {
	t.Helper()
	conn, err := f.store.Create(context.Background(), &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: srv.srv.URL,
	})
	require.NoError(t, err)
	return conn
}

// createStatic creates a static connection to srv that sends key.
func (f *fixture) createStatic(t *testing.T, srv *mcpServer, key string) *connection.Connection {
	t.Helper()
	conn, _, err := f.engine.UpdateStatic(context.Background(), f.staticConnection(t, srv), connect.StaticUpdate{Resource: srv.resource(), Values: keyValues(key)})
	require.NoError(t, err)
	return conn
}

func (f *fixture) stateOf(t *testing.T, conn *connection.Connection) *connection.TokenState {
	t.Helper()
	st, err := f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	return st
}

func keyValues(value string) *connection.StaticValues {
	return &connection.StaticValues{Headers: map[string]string{"X-Api-Key": value}}
}

// hold blocks a server handler until the test releases it. The test's
// end releases it too, so a failed test leaves no handler blocked.
type hold struct {
	arrived, released chan struct{}
	release           func()
}

func newHold(t *testing.T) *hold {
	t.Helper()
	h := &hold{arrived: make(chan struct{}), released: make(chan struct{})}
	h.release = sync.OnceFunc(func() { close(h.released) })
	t.Cleanup(h.release)
	return h
}

// block marks the handler arrived and waits for the release.
func (h *hold) block() {
	close(h.arrived)
	<-h.released
}

// wait waits for the handler, and fails the test after a bound.
func (h *hold) wait(t *testing.T) {
	t.Helper()
	select {
	case <-h.arrived:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the request never arrived")
	}
}

// change is the status change of conn from from to to.
func change(conn *connection.Connection, from, to connection.TokenStatus, reason string) broker.StatusChange {
	return broker.StatusChange{
		Connection: conn.Key(), ConnectionID: conn.ID, ConnectionFrom: from, ConnectionTo: to,
		Reason: reason, CredentialRejected: to == connection.TokenStatusNeedsReconnect,
	}
}

// restored is the change of conn's connect that ends a rejection.
func restored(conn *connection.Connection) broker.StatusChange {
	c := change(conn, connection.TokenStatusPending, connection.TokenStatusConnected, "")
	c.Restored = true
	return c
}

func listed(key string) []string {
	return []string{key + " initialize", key + " notifications/initialized", key + " tools/list"}
}

// A create stores the values with the full URL and lists the tools with
// them, which connects the connection and records the change, which the
// recorder only audits. A listing that fails, a 401 included, leaves it
// pending with the failure as reason.
func TestUpdateStaticCreate(t *testing.T) {
	t.Parallel()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")

	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusConnected, st.Status)
	assert.Empty(t, st.StatusReason)
	assert.Equal(t, int64(1), st.Generation)
	assert.Equal(t, &connection.StaticCredential{
		Resource: srv.resource(), Headers: map[string]string{"x-api-key": "key-1"}, UpdatedAt: f.clock.Now(),
	}, st.StaticCredential)
	assert.Equal(t, listed("key-1"), srv.requests())
	assert.Equal(t, []broker.StatusChange{change(conn, connection.TokenStatusPending, connection.TokenStatusConnected, "")}, f.changes.list())

	for status, reason := range map[int]string{http.StatusServiceUnavailable: "the server answered HTTP 503", http.StatusUnauthorized: rejectedReason} {
		f, srv := newStaticFixture(t)
		srv.setAnswer(failList(status))
		st := f.stateOf(t, f.createStatic(t, srv, "key-1"))
		assert.Equal(t, connection.TokenStatusPending, st.Status)
		assert.Equal(t, reason, st.StatusReason)
		assert.Empty(t, f.changes.list())
	}
}

// A status that cannot be written fails the change, which still returns
// its record, and leaves the connection pending although its server
// listed the tools.
func TestUpdateStaticStatusWriteFails(t *testing.T) {
	t.Parallel()
	f, srv := newStaticFixture(t)
	srv.setAnswer(func(_, method string) int {
		if method == "tools/list" {
			f.writes.fail(errors.New("disk full"))
		}
		return 0
	})
	conn := f.staticConnection(t, srv)
	updated, _, err := f.engine.UpdateStatic(context.Background(), conn, connect.StaticUpdate{Resource: srv.resource(), Values: keyValues("key-1")})
	require.ErrorContains(t, err, "disk full")
	assert.NotNil(t, updated, "the committed change is returned")
	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.Equal(t, uncheckedReason, st.StatusReason)
}

// On a connection that holds values, a new resource needs the values in
// the same change, so no stored value can be pointed at a URL of a
// caller's choosing.
func TestUpdateStaticResourceNeedsValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")
	before := f.stateOf(t, conn)

	elsewhere := srv.srv.URL + "/elsewhere"
	_, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: elsewhere})
	require.ErrorIs(t, err, connection.ErrInvalid)
	assert.Equal(t, before, f.stateOf(t, conn))

	// Without values, nothing stored can follow the new URL.
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: &connection.StaticValues{}})
	require.NoError(t, err)
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: elsewhere})
	require.NoError(t, err)
	assert.Equal(t, elsewhere, f.stateOf(t, conn).StaticCredential.Resource)
}

// A rotation replaces the whole set of values and lists the tools with
// them. One that restores a rejected connection records that it is
// connected again.
func TestUpdateStaticRotation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")
	_, err := f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status, st.StatusReason = connection.TokenStatusNeedsReconnect, rejectedReason
		return nil
	})
	require.NoError(t, err)

	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: &connection.StaticValues{Token: "tok-2"}})
	require.NoError(t, err)
	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusConnected, st.Status)
	assert.Equal(t, int64(2), st.Generation)
	assert.Equal(t, "tok-2", st.StaticCredential.Token)
	assert.Empty(t, st.StaticCredential.Headers, "a header the new set lacks is deleted")
	assert.Equal(t, srv.resource(), st.StaticCredential.Resource)
	assert.Equal(t, listed("tok-2"), srv.requests()[3:])
	assert.False(t, st.StaticCredential.ReplacesRejected)
	assert.Equal(t, []broker.StatusChange{
		change(conn, connection.TokenStatusNeedsReconnect, connection.TokenStatusPending, uncheckedReason),
		restored(conn),
	}, f.changes.list()[1:])
}

// The record takes the origin of the credential that a change leaves
// stored, so a change that read the connection before another moved it
// does not put the earlier host back.
func TestUpdateStaticFollowsStoredResource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	other := newMCPServer(t)
	stale := f.staticConnection(t, srv)
	_, _, err := f.engine.UpdateStatic(ctx, stale, connect.StaticUpdate{Resource: srv.resource(), Values: keyValues("key-1")})
	require.NoError(t, err)

	_, _, err = f.engine.UpdateStatic(ctx, stale, connect.StaticUpdate{Resource: other.resource(), Values: keyValues("key-2")})
	require.NoError(t, err)
	updated, _, err := f.engine.UpdateStatic(ctx, stale, connect.StaticUpdate{Values: keyValues("key-3")})
	require.NoError(t, err)

	assert.Equal(t, other.resource(), f.stateOf(t, stale).StaticCredential.Resource)
	assert.Equal(t, other.srv.URL, updated.Resource)
	assert.Equal(t, append(listed("key-2"), listed("key-3")...), other.requests())
}

// A change that stopped after its credential write, before its record
// followed, is repaired by the next change, even one that changes nothing.
func TestUpdateStaticRepairsRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")
	_, err := f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.StaticCredential.Resource = "https://other.example.com/mcp"
		st.Generation++
		return nil
	})
	require.NoError(t, err)

	updated, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{})
	require.NoError(t, err)
	assert.Equal(t, "https://other.example.com", updated.Resource)
	got, err := f.store.Get(ctx, conn.Key())
	require.NoError(t, err)
	assert.Equal(t, "https://other.example.com", got.Resource)
}

// A record write that fails puts back the credential and status it
// followed, so the values and the resource stay in step.
func TestUpdateStaticRestoresCredential(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")
	before := f.stateOf(t, conn)

	f.writes.onUpdate = func() error { return errors.New("disk full") }
	_, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: "https://other.example.com/mcp", Values: keyValues("key-2")})
	require.ErrorContains(t, err, "disk full")
	after := f.stateOf(t, conn)
	assert.Equal(t, before.StaticCredential, after.StaticCredential)
	assert.Equal(t, before.Status, after.Status)
	assert.Equal(t, before.Generation+2, after.Generation)
}

// Test lists the tools with the stored values (Spec 095 Connection
// Status): a pending connection that lists them is connected, another
// failure leaves a connected one connected, and a 401 makes it
// needs_reconnect with one event that points to a rotation. A rejected
// connection's Test sends nothing.
func TestTestStatic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	srv.setAnswer(failList(http.StatusBadGateway))
	conn := f.createStatic(t, srv, "key-1")
	require.Equal(t, connection.TokenStatusPending, f.stateOf(t, conn).Status)

	srv.setAnswer(nil)
	probes, err := f.engine.Test(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, []connection.Probe{{}}, probes)
	assert.Equal(t, connection.TokenStatusConnected, f.stateOf(t, conn).Status)
	connected := change(conn, connection.TokenStatusPending, connection.TokenStatusConnected, "")
	assert.Equal(t, []broker.StatusChange{connected}, f.changes.list(), "a Test that connects is audited")

	srv.setAnswer(failList(http.StatusServiceUnavailable))
	probes, err = f.engine.Test(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, []connection.Probe{{Error: "the server answered HTTP 503"}}, probes)
	assert.Equal(t, connection.TokenStatusConnected, f.stateOf(t, conn).Status)

	srv.setAnswer(func(string, string) int { return http.StatusUnauthorized })
	probes, err = f.engine.Test(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, []connection.Probe{{Error: rejectedReason}}, probes)
	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, st.Status)
	assert.Equal(t, rejectedReason, st.StatusReason)
	rejected := change(conn, connection.TokenStatusConnected, connection.TokenStatusNeedsReconnect, rejectedReason)
	assert.Equal(t, []broker.StatusChange{connected, rejected}, f.changes.list())

	sent := len(srv.requests())
	_, err = f.engine.Test(ctx, conn)
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	assert.Len(t, srv.requests(), sent)
	assert.Len(t, f.changes.list(), 2)
}

// A 401 to values that a rotation replaced while they were in flight
// changes nothing: the rotation's own listing decides the status, and
// the Test answers that the credential changed.
func TestTestStaticRejectedAfterRotation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")
	h := newHold(t)
	srv.setAnswer(func(key, method string) int {
		if key != "key-1" || method != "tools/list" {
			return 0
		}
		h.block()
		return http.StatusUnauthorized
	})
	done := make(chan error, 1)
	go func() {
		_, err := f.engine.Test(ctx, conn)
		done <- err
	}()

	h.wait(t)
	_, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: keyValues("key-2")})
	require.NoError(t, err)
	h.release()
	require.ErrorIs(t, <-done, connect.ErrStaticChanged)
	assert.Equal(t, connection.TokenStatusConnected, f.stateOf(t, conn).Status)
	for _, c := range f.changes.list() {
		assert.NotEqual(t, connection.TokenStatusNeedsReconnect, c.ConnectionTo)
	}
}

// A Test whose values a rotation replaced between two of its requests
// sends no further request with them.
func TestTestStaticSuperseded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")
	h := newHold(t)
	srv.setAnswer(func(key, method string) int {
		if key == "key-1" && method == "initialize" {
			h.block()
		}
		return 0
	})
	done := make(chan error, 1)
	go func() {
		_, err := f.engine.Test(ctx, conn)
		done <- err
	}()

	h.wait(t)
	_, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: keyValues("key-2")})
	require.NoError(t, err)
	h.release()
	require.ErrorIs(t, <-done, connect.ErrStaticChanged)
	assert.Equal(t, append(append(listed("key-1"), "key-1 initialize"), listed("key-2")...), srv.requests())
	assert.Equal(t, connection.TokenStatusConnected, f.stateOf(t, conn).Status)
}

// A rotation that restores a rejected connection reports it, also when a
// concurrent Test connected the rotation's values first.
func TestUpdateStaticRestoredByTest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")
	_, err := f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status, st.StatusReason = connection.TokenStatusNeedsReconnect, rejectedReason
		return nil
	})
	require.NoError(t, err)
	h := newHold(t)
	// The rotation's listing waits; the Test's, which comes second, does not.
	var lists atomic.Int64
	srv.setAnswer(func(key, method string) int {
		if key == "key-2" && method == "tools/list" && lists.Add(1) == 1 {
			h.block()
		}
		return 0
	})
	done := make(chan error, 1)
	go func() {
		_, _, err := f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: keyValues("key-2")})
		done <- err
	}()

	h.wait(t)
	_, err = f.engine.Test(ctx, conn)
	require.NoError(t, err)
	h.release()
	require.NoError(t, <-done)
	assert.Equal(t, connection.TokenStatusConnected, f.stateOf(t, conn).Status)
	// The create's connect, the rotation's pending, then one restore, from
	// the Test that won.
	assert.Equal(t, []broker.StatusChange{
		change(conn, connection.TokenStatusPending, connection.TokenStatusConnected, ""),
		change(conn, connection.TokenStatusNeedsReconnect, connection.TokenStatusPending, uncheckedReason),
		restored(conn),
	}, f.changes.list())
}

// A restore is recorded by the write that connects the rotated values,
// also after a rejection of them by a concurrent Test came between, and
// changes are recorded in the order they were written.
func TestUpdateStaticRestoredAfterRejection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")
	_, err := f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status, st.StatusReason = connection.TokenStatusNeedsReconnect, rejectedReason
		return nil
	})
	require.NoError(t, err)
	// The rotation's listing is rejected; a later Test's lists the tools.
	srv.setAnswer(failList(http.StatusUnauthorized))
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: keyValues("key-2")})
	require.NoError(t, err)
	st := f.stateOf(t, conn)
	require.Equal(t, connection.TokenStatusPending, st.Status)
	assert.True(t, st.StaticCredential.ReplacesRejected)

	srv.setAnswer(nil)
	_, err = f.engine.Test(ctx, conn)
	require.NoError(t, err)
	assert.Equal(t, []broker.StatusChange{
		change(conn, connection.TokenStatusPending, connection.TokenStatusConnected, ""),
		change(conn, connection.TokenStatusNeedsReconnect, connection.TokenStatusPending, uncheckedReason),
		restored(conn),
	}, f.changes.list())
}

// A rotation of a connected connection whose listing fails records the
// change to pending, and leaves the failure as the reason.
func TestUpdateStaticRotationFails(t *testing.T) {
	t.Parallel()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")
	srv.setAnswer(failList(http.StatusServiceUnavailable))
	_, _, err := f.engine.UpdateStatic(context.Background(), conn, connect.StaticUpdate{Values: keyValues("key-2")})
	require.NoError(t, err)
	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.Equal(t, "the server answered HTTP 503", st.StatusReason)
	assert.Equal(t, []broker.StatusChange{
		change(conn, connection.TokenStatusPending, connection.TokenStatusConnected, ""),
		change(conn, connection.TokenStatusConnected, connection.TokenStatusPending, uncheckedReason),
	}, f.changes.list())
}

// The cleanup of a failed create removes a connection only while it holds
// no credential, so one that a concurrent change gave values stays.
func TestRemoveIncompleteStatic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, srv := newStaticFixture(t)
	incomplete := f.staticConnection(t, srv)
	removed, err := f.engine.RemoveIncompleteStatic(ctx, incomplete)
	require.NoError(t, err)
	assert.True(t, removed)
	_, err = f.store.Get(ctx, incomplete.Key())
	require.ErrorIs(t, err, connection.ErrNotFound)

	rotated := f.createStatic(t, srv, "key-1")
	removed, err = f.engine.RemoveIncompleteStatic(ctx, rotated)
	require.NoError(t, err)
	assert.False(t, removed)
	assert.NotNil(t, f.stateOf(t, rotated).StaticCredential)
}

// A failed read of the stored credential during a Test is returned as
// such, not as a change of the credential, and sends nothing more, also
// when the read after it succeeds.
func TestTestStaticReadFails(t *testing.T) {
	t.Parallel()
	f, srv := newStaticFixture(t)
	conn := f.createStatic(t, srv, "key-1")
	srv.setAnswer(func(_, method string) int {
		if method == "initialize" {
			f.writes.failReads(errors.New("disk unreadable"))
		}
		return 0
	})
	_, err := f.engine.Test(context.Background(), conn)
	require.ErrorContains(t, err, "disk unreadable")
	require.NotErrorIs(t, err, connect.ErrStaticChanged)
	assert.Equal(t, append(listed("key-1"), "key-1 initialize"), srv.requests())
}
