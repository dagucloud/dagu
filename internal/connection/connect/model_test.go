// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connect_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
)

type modelEndpoints = map[connection.Protocol]connection.ModelEndpoint

const anthropicURL = "https://api.anthropic.com"

// modelConnection adds a pending model connection of grant on preset, as a
// create stores it before its credential.
func (f *fixture) modelConnection(t *testing.T, grant connection.Grant, preset string, endpoints modelEndpoints) *connection.Connection {
	t.Helper()
	conn, err := f.store.Create(context.Background(), &connection.Connection{
		Workspace: "ops", Name: "model", Provider: connection.ProviderModel, Grant: grant,
		Model: &connection.ModelSettings{Preset: preset, Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	return conn
}

// updateModel applies u to conn and returns the records that UpdateModel read.
func (f *fixture) updateModel(ctx context.Context, conn *connection.Connection, u connect.ModelUpdate) (updated, previous *connection.Connection, err error) {
	change, err := f.engine.UpdateModel(ctx, conn, u)
	return change.Updated, change.Previous, err
}

func (f *fixture) modelState(t *testing.T, conn *connection.Connection) *connection.TokenState {
	t.Helper()
	st, err := f.store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	return st
}

// The first write of a key connects a new connection, and a rotation
// returns one that needs a reconnect to connected, reporting it once.
func TestUpdateModelKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	endpoints := modelEndpoints{connection.ProtocolAnthropicMessages: {BaseURL: anthropicURL, Auth: connection.AuthXAPIKey}}
	conn := f.modelConnection(t, connection.GrantAPIKey, "anthropic", endpoints)

	_, _, err := f.updateModel(ctx, conn, connect.ModelUpdate{Key: "sk-1", Endpoints: endpoints})
	require.NoError(t, err)
	st := f.modelState(t, conn)
	assert.Equal(t, connection.TokenStatusConnected, st.Status)
	assert.Equal(t, int64(1), st.Generation)
	assert.Equal(t, &connection.ModelCredential{Key: "sk-1", Endpoints: endpoints, KeyUpdatedAt: f.clock.Now()}, st.ModelCredential)
	assert.Empty(t, f.changes.list(), "a first connect records no event")

	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status, st.StatusReason = connection.TokenStatusNeedsReconnect, "key rejected"
		return nil
	})
	require.NoError(t, err)
	f.clock.advance(time.Hour)
	_, _, err = f.updateModel(ctx, conn, connect.ModelUpdate{Key: "sk-2"})
	require.NoError(t, err)
	st = f.modelState(t, conn)
	assert.Equal(t, connection.TokenStatusConnected, st.Status)
	assert.Empty(t, st.StatusReason)
	assert.Equal(t, int64(2), st.Generation)
	assert.Equal(t, &connection.ModelCredential{Key: "sk-2", Endpoints: endpoints, KeyUpdatedAt: f.clock.Now()}, st.ModelCredential)
	assert.Equal(t, []broker.StatusChange{{
		Connection: conn.Key(), ConnectionID: conn.ID,
		ConnectionFrom: connection.TokenStatusNeedsReconnect, ConnectionTo: connection.TokenStatusConnected,
	}}, f.changes.list())
}

// A connection that holds a key sends it to a new or changed base URL only
// when the same change gives the key again. Removing a protocol or
// changing an auth form keeps the key.
func TestUpdateModelBaseURLNeedsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	both := modelEndpoints{
		connection.ProtocolOpenAIChat:        {BaseURL: "https://openrouter.ai/api/v1", Auth: connection.AuthBearer},
		connection.ProtocolAnthropicMessages: {BaseURL: "https://openrouter.ai/api", Auth: connection.AuthBearer},
	}
	conn := f.modelConnection(t, connection.GrantAPIKey, "openrouter", both)
	conn, _, err := f.updateModel(ctx, conn, connect.ModelUpdate{Key: "sk-1", Endpoints: both})
	require.NoError(t, err)
	keySetAt := f.clock.Now()
	f.clock.advance(time.Hour)

	moved := modelEndpoints{connection.ProtocolOpenAIChat: {BaseURL: "https://attacker.example.com/v1", Auth: connection.AuthBearer}}
	_, _, err = f.updateModel(ctx, conn, connect.ModelUpdate{Endpoints: moved})
	require.ErrorIs(t, err, connection.ErrInvalid)
	assert.ErrorContains(t, err, "needs the key again")
	assert.Equal(t, both, f.modelState(t, conn).ModelCredential.Endpoints, "a refused change writes nothing")
	stored, err := f.store.Get(ctx, conn.Key())
	require.NoError(t, err)
	assert.Equal(t, connection.ModelProtocols(both), stored.Model.Protocols)

	chatOnly := modelEndpoints{connection.ProtocolOpenAIChat: {BaseURL: "https://openrouter.ai/api/v1", Auth: connection.AuthXAPIKey}}
	updated, _, err := f.updateModel(ctx, conn, connect.ModelUpdate{Endpoints: chatOnly})
	require.NoError(t, err)
	assert.Equal(t, connection.ModelProtocols(chatOnly), updated.Model.Protocols)
	st := f.modelState(t, conn)
	assert.Equal(t, &connection.ModelCredential{Key: "sk-1", Endpoints: chatOnly, KeyUpdatedAt: keySetAt}, st.ModelCredential)
	assert.Equal(t, int64(2), st.Generation, "a late rejection of the old URLs no longer matches")

	updated, _, err = f.updateModel(ctx, conn, connect.ModelUpdate{Key: "sk-2", Endpoints: moved})
	require.NoError(t, err)
	assert.Equal(t, map[connection.Protocol]connection.ModelProtocol{
		connection.ProtocolOpenAIChat: {Origin: "https://attacker.example.com", Auth: connection.AuthBearer},
	}, updated.Model.Protocols)
	assert.Equal(t, "sk-2", f.modelState(t, conn).ModelCredential.Key)
}

// An api_key connection always holds a key, a none connection never does,
// and a change the record refuses writes no credential.
func TestUpdateModelRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	local := modelEndpoints{connection.ProtocolOpenAIChat: {BaseURL: "http://localhost:11434/v1", Auth: connection.AuthBearer}}
	none := f.modelConnection(t, connection.GrantNone, "ollama", local)
	_, _, err := f.updateModel(ctx, none, connect.ModelUpdate{Key: "sk-1"})
	require.ErrorIs(t, err, connection.ErrInvalid)
	_, _, err = f.updateModel(ctx, none, connect.ModelUpdate{Endpoints: local})
	require.NoError(t, err)
	st := f.modelState(t, none)
	assert.Equal(t, connection.TokenStatusConnected, st.Status)
	assert.Equal(t, &connection.ModelCredential{Endpoints: local}, st.ModelCredential)

	endpoints := modelEndpoints{connection.ProtocolAnthropicMessages: {BaseURL: anthropicURL, Auth: connection.AuthXAPIKey}}
	keyed, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "keyed", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "anthropic", Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	_, _, err = f.updateModel(ctx, keyed, connect.ModelUpdate{Endpoints: endpoints})
	require.ErrorIs(t, err, connection.ErrInvalid)
	duplicates := []string{"a", "a"}
	_, _, err = f.updateModel(ctx, keyed, connect.ModelUpdate{Key: "sk-1", Endpoints: endpoints, AllowedModels: &duplicates})
	require.ErrorIs(t, err, connection.ErrInvalid)
	st = f.modelState(t, keyed)
	assert.Equal(t, connection.TokenStatusPending, st.Status)
	assert.Nil(t, st.ModelCredential)

	_, _, err = f.updateModel(ctx, f.conn, connect.ModelUpdate{Key: "sk-1"})
	assert.ErrorIs(t, err, connect.ErrUnsupported)
}

// A change that leaves the key, the base URLs, and the auth forms as
// stored writes no credential, so the generation that a rejected key is
// matched against stays.
func TestUpdateModelKeepsGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	endpoints := modelEndpoints{connection.ProtocolAnthropicMessages: {BaseURL: anthropicURL, Auth: connection.AuthXAPIKey}}
	conn := f.modelConnection(t, connection.GrantAPIKey, "anthropic", endpoints)
	conn, _, err := f.updateModel(ctx, conn, connect.ModelUpdate{Key: "sk-1", Endpoints: endpoints})
	require.NoError(t, err)

	allowed := []string{"claude-sonnet-4-6"}
	updated, _, err := f.updateModel(ctx, conn, connect.ModelUpdate{Endpoints: endpoints, AllowedModels: &allowed})
	require.NoError(t, err)
	assert.Equal(t, allowed, updated.Model.AllowedModels)
	assert.Equal(t, int64(1), f.modelState(t, conn).Generation)
}

// A record write that fails after the credential write puts back the
// credential and status it replaced, so the record and the credential
// never disagree.
func TestUpdateModelRestoresCredential(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	endpoints := modelEndpoints{connection.ProtocolAnthropicMessages: {BaseURL: anthropicURL, Auth: connection.AuthXAPIKey}}
	conn := f.modelConnection(t, connection.GrantAPIKey, "anthropic", endpoints)
	conn, _, err := f.updateModel(ctx, conn, connect.ModelUpdate{Key: "sk-1", Endpoints: endpoints})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status, st.StatusReason = connection.TokenStatusNeedsReconnect, "key rejected"
		return nil
	})
	require.NoError(t, err)
	before := f.modelState(t, conn)

	f.writes.onUpdate = func() error { return errors.New("disk full") }
	moved := modelEndpoints{connection.ProtocolAnthropicMessages: {BaseURL: "https://proxy.example.com", Auth: connection.AuthXAPIKey}}
	_, _, err = f.updateModel(ctx, conn, connect.ModelUpdate{Key: "sk-2", Endpoints: moved})
	require.ErrorContains(t, err, "disk full")
	after := f.modelState(t, conn)
	assert.Equal(t, before.ModelCredential, after.ModelCredential)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, after.Status)
	assert.Equal(t, "key rejected", after.StatusReason)
	assert.Equal(t, before.Generation+2, after.Generation, "a rejection of the briefly stored key matches nothing")
	assert.Empty(t, f.changes.list())
}

// Two changes that read the connection before either holds the lock each
// return the record as stored after their own write, with the other's
// change in it, and the record they replaced.
func TestUpdateModelReturnsStoredRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	endpoints := modelEndpoints{connection.ProtocolAnthropicMessages: {BaseURL: anthropicURL, Auth: connection.AuthXAPIKey}}
	conn := f.modelConnection(t, connection.GrantAPIKey, "anthropic", endpoints)
	stale, _, err := f.updateModel(ctx, conn, connect.ModelUpdate{Key: "sk-1", Endpoints: endpoints})
	require.NoError(t, err)

	allowed := []string{"claude-sonnet-4-6"}
	_, _, err = f.updateModel(ctx, stale, connect.ModelUpdate{AllowedModels: &allowed})
	require.NoError(t, err)
	moved := modelEndpoints{connection.ProtocolAnthropicMessages: {BaseURL: "https://proxy.example.com", Auth: connection.AuthXAPIKey}}
	updated, previous, err := f.updateModel(ctx, stale, connect.ModelUpdate{Key: "sk-2", Endpoints: moved})
	require.NoError(t, err)
	assert.Equal(t, allowed, updated.Model.AllowedModels)
	assert.Equal(t, connection.ModelProtocols(moved), updated.Model.Protocols)
	assert.Equal(t, allowed, previous.Model.AllowedModels)
	assert.Equal(t, connection.ModelProtocols(endpoints), previous.Model.Protocols)

	rotated, _, err := f.updateModel(ctx, stale, connect.ModelUpdate{Key: "sk-3"})
	require.NoError(t, err)
	assert.Equal(t, updated.Model, rotated.Model, "a rotation that leaves the record returns it as stored")
}
