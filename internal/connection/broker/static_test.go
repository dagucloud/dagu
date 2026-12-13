// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package broker_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
)

var docsCredential = connection.StaticCredential{
	Resource: "https://docs.example.com/mcp?sig=path-secret",
	Token:    "static-token",
	Headers:  map[string]string{"x-api-key": "static-key"},
}

// staticConnection adds a static mcp connection in status, holding
// docsCredential at generation 1.
func (f *fixture) staticConnection(t *testing.T, status connection.TokenStatus) *connection.Connection {
	t.Helper()
	ctx := context.Background()
	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: "https://docs.example.com",
	})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = status
		st.Generation = 1
		cred := docsCredential
		st.StaticCredential = &cred
		return nil
	})
	require.NoError(t, err)
	return conn
}

// No token request, local or from a worker, hands out a static
// connection's values.
func TestStaticConnectionHasNoToken(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	conn := f.staticConnection(t, connection.TokenStatusConnected)
	b := f.process(t, func(cfg *broker.Config) { cfg.CacheTokens = true })

	token, _, err := b.Token(f.ctx(t), conn, "", minTTL)
	require.ErrorIs(t, err, connection.ErrStaticConnection)
	assert.Empty(t, token)
	token, _, err = b.Rejected(f.ctx(t), conn, "", "static-token", minTTL)
	require.ErrorIs(t, err, connection.ErrStaticConnection)
	assert.Empty(t, token)
}

// StaticCredential hands out the stored values and their generation only
// while the connection is connected.
func TestStaticCredential(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	conn := f.staticConnection(t, connection.TokenStatusConnected)
	b := f.process(t)

	key, err := b.StaticCredential(f.ctx(t), conn)
	require.NoError(t, err)
	assert.Equal(t, int64(1), key.Generation)
	assert.Equal(t, docsCredential.Resource, key.Credential.Resource)
	assert.Equal(t, docsCredential.Token, key.Credential.Token)
	assert.Equal(t, docsCredential.Headers, key.Credential.Headers)

	for _, status := range []connection.TokenStatus{connection.TokenStatusPending, connection.TokenStatusNeedsReconnect} {
		_, err := f.store.UpdateTokenState(context.Background(), conn, func(st *connection.TokenState) error {
			st.Status = status
			return nil
		})
		require.NoError(t, err)
		_, err = b.StaticCredential(f.ctx(t), conn)
		require.ErrorIs(t, err, broker.ErrReconnectRequired, status)
	}
	_, err = f.store.UpdateTokenState(context.Background(), conn, func(st *connection.TokenState) error {
		st.Status, st.StaticCredential = connection.TokenStatusConnected, nil
		return nil
	})
	require.NoError(t, err)
	_, err = b.StaticCredential(f.ctx(t), conn)
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	_, err = b.StaticCredential(f.ctx(t), f.conn)
	require.Error(t, err)
}

// A 401 to the stored credential makes the connection needs_reconnect
// once, reported under the connection's lock; one to a credential that a
// rotation replaced changes nothing and says so.
func TestStaticRejected(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	conn := f.staticConnection(t, connection.TokenStatusConnected)
	changes := newStatusChanges(f)

	_, err := f.store.UpdateTokenState(context.Background(), conn, func(st *connection.TokenState) error {
		st.Generation++
		return nil
	})
	require.NoError(t, err)
	require.ErrorIs(t, f.process(t, changes.record).StaticRejected(f.ctx(t), conn, 1), broker.ErrStaticReplaced)
	assert.Empty(t, changes.all())

	for range 2 {
		require.NoError(t, f.process(t, changes.record).StaticRejected(f.ctx(t), conn, 2))
	}
	state, err := f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, state.Status)
	assert.Equal(t, "the server rejected the credential (401)", state.StatusReason)
	assert.Equal(t, []broker.StatusChange{{
		Connection: conn.Key(), ConnectionID: conn.ID,
		ConnectionFrom: connection.TokenStatusConnected, ConnectionTo: connection.TokenStatusNeedsReconnect,
		Reason: "the server rejected the credential (401)", CredentialRejected: true,
	}}, changes.all())
	assert.True(t, changes.lockHeld())
}
