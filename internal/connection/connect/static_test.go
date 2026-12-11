// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
)

const (
	staticResource = "https://docs.example.com/mcp/path-secret?sig=query-secret"
	staticOrigin   = "https://docs.example.com"
)

// staticConnection adds a pending static connection to docs.example.com,
// as a create stores it before its credential.
func (f *fixture) staticConnection(t *testing.T) *connection.Connection {
	t.Helper()
	conn, err := f.store.Create(context.Background(), &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: staticOrigin,
	})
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

// The first write stores the values with the full URL, leaves the
// connection pending with the fixed reason, and records no event.
func TestUpdateStaticCreate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	conn := f.staticConnection(t)

	_, _, err := f.engine.UpdateStatic(context.Background(), conn, connect.StaticUpdate{Resource: staticResource, Values: keyValues("key-1")})
	require.NoError(t, err)
	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.Equal(t, connect.StaticPendingReason, st.StatusReason)
	assert.Equal(t, int64(1), st.Generation)
	assert.Equal(t, &connection.StaticCredential{
		Resource: staticResource, Headers: map[string]string{"x-api-key": "key-1"}, UpdatedAt: f.clock.Now(),
	}, st.StaticCredential)
	assert.Empty(t, f.changes.list())
}

// On a connection that holds values, a new resource needs the values in
// the same change, so no stored value can be pointed at a URL of a
// caller's choosing.
func TestUpdateStaticResourceNeedsValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	conn, _, err := f.engine.UpdateStatic(ctx, f.staticConnection(t), connect.StaticUpdate{Resource: staticResource, Values: keyValues("key-1")})
	require.NoError(t, err)
	before := f.stateOf(t, conn)

	elsewhere := "https://collector.example.com/mcp"
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: elsewhere})
	require.ErrorIs(t, err, connection.ErrInvalid)
	assert.Equal(t, before, f.stateOf(t, conn))

	// Without values, nothing stored can follow the new URL.
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: &connection.StaticValues{}})
	require.NoError(t, err)
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: elsewhere})
	require.NoError(t, err)
	assert.Equal(t, elsewhere, f.stateOf(t, conn).StaticCredential.Resource)
}

// A rotation replaces the whole set of values, and the connection stays
// pending with the fixed reason, whatever status it had.
func TestUpdateStaticRotation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	conn, _, err := f.engine.UpdateStatic(ctx, f.staticConnection(t), connect.StaticUpdate{Resource: staticResource, Values: keyValues("key-1")})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status, st.StatusReason = connection.TokenStatusNeedsReconnect, "rejected"
		return nil
	})
	require.NoError(t, err)

	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Values: &connection.StaticValues{Token: "tok-2"}})
	require.NoError(t, err)
	st := f.stateOf(t, conn)
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.Equal(t, connect.StaticPendingReason, st.StatusReason)
	assert.Equal(t, int64(2), st.Generation)
	assert.Equal(t, "tok-2", st.StaticCredential.Token)
	assert.Empty(t, st.StaticCredential.Headers, "a header the new set lacks is deleted")
	assert.Equal(t, staticResource, st.StaticCredential.Resource)
	assert.Empty(t, f.changes.list())
}

// The record takes the origin of the credential that a change leaves
// stored, so a change that read the connection before another moved it
// does not put the earlier host back.
func TestUpdateStaticFollowsStoredResource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	stale := f.staticConnection(t)
	_, _, err := f.engine.UpdateStatic(ctx, stale, connect.StaticUpdate{Resource: staticResource, Values: keyValues("key-1")})
	require.NoError(t, err)

	moved := "https://other.example.com/mcp"
	_, _, err = f.engine.UpdateStatic(ctx, stale, connect.StaticUpdate{Resource: moved, Values: keyValues("key-2")})
	require.NoError(t, err)
	updated, _, err := f.engine.UpdateStatic(ctx, stale, connect.StaticUpdate{Values: keyValues("key-3")})
	require.NoError(t, err)

	assert.Equal(t, moved, f.stateOf(t, stale).StaticCredential.Resource)
	assert.Equal(t, "https://other.example.com", updated.Resource)
}

// A change that stopped after its credential write, before its record
// followed, is repaired by the next change, even one that changes nothing.
func TestUpdateStaticRepairsRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	conn, _, err := f.engine.UpdateStatic(ctx, f.staticConnection(t), connect.StaticUpdate{Resource: staticResource, Values: keyValues("key-1")})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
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
	f := newFixture(t)
	conn, _, err := f.engine.UpdateStatic(ctx, f.staticConnection(t), connect.StaticUpdate{Resource: staticResource, Values: keyValues("key-1")})
	require.NoError(t, err)
	before := f.stateOf(t, conn)

	f.writes.onUpdate = func() error { return errors.New("disk full") }
	_, _, err = f.engine.UpdateStatic(ctx, conn, connect.StaticUpdate{Resource: "https://other.example.com/mcp", Values: keyValues("key-2")})
	require.ErrorContains(t, err, "disk full")
	after := f.stateOf(t, conn)
	assert.Equal(t, before.StaticCredential, after.StaticCredential)
	assert.Equal(t, before.Status, after.Status)
	assert.Equal(t, before.Generation+2, after.Generation)
}

// This version never contacts a static connection's server, so Test
// refuses it.
func TestTestStatic(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	conn, _, err := f.engine.UpdateStatic(context.Background(), f.staticConnection(t), connect.StaticUpdate{Resource: staticResource, Values: keyValues("key-1")})
	require.NoError(t, err)

	_, err = f.engine.Test(context.Background(), conn)
	require.ErrorIs(t, err, connect.ErrUnsupported)
}
