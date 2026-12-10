// Copyright (C) 2026 Yota Hamada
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

// StaticCredential hands out the stored values only while the connection
// is connected, and only for the host of its record.
func TestStaticCredential(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	conn := f.staticConnection(t, connection.TokenStatusConnected)
	b := f.process(t)

	got, err := b.StaticCredential(f.ctx(t), conn)
	require.NoError(t, err)
	assert.Equal(t, docsCredential, got)

	moved := *conn
	moved.Resource = "https://other.example.com"
	_, err = b.StaticCredential(f.ctx(t), &moved)
	require.ErrorContains(t, err, "another host")

	for status, want := range map[connection.TokenStatus]error{
		connection.TokenStatusPending:        broker.ErrReconnectRequired,
		connection.TokenStatusNeedsReconnect: broker.ErrNeedsAttention,
	} {
		_, err := f.store.UpdateTokenState(context.Background(), conn, func(st *connection.TokenState) error {
			st.Status = status
			return nil
		})
		require.NoError(t, err)
		_, err = b.StaticCredential(f.ctx(t), conn)
		assert.ErrorIs(t, err, want, status)
	}
}
