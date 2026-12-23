// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
)

// failingStore is a store whose reads fail while err is set.
type failingStore struct {
	identitytest.KeyStore
	err error
}

func (s *failingStore) Keys(ctx context.Context) (identity.KeySet, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.KeyStore.Keys(ctx)
}

// The server publishes a next key at once, activates it only after an hour,
// and publishes the key it retires for another 20 minutes (RFC 043, criterion
// 9).
func TestPublisherRotate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &identitytest.KeyStore{}
		publisher := identity.NewPublisher(identity.NewMinter(store, connectedServer()))
		published := func() []string { return publishedIDs(publisher.Status(t.Context()).Keys, time.Now()) }
		rotate := func(step identity.RotationStep) error {
			keys, err := publisher.Rotate(t.Context(), step)
			if err == nil {
				assert.Equal(t, published(), publishedIDs(keys, time.Now()))
			}
			return err
		}
		require.ErrorIs(t, rotate(identity.AddNextKey), identity.ErrNoKeySet)

		// A run's process creates the key set with the first token.
		_, err := identity.EnsureKeys(t.Context(), store, time.Now())
		require.NoError(t, err)
		first := published()
		require.Len(t, first, 1)

		require.NoError(t, rotate(identity.AddNextKey))
		both := published()
		require.Len(t, both, 2)
		assert.Equal(t, first[0], both[0])

		time.Sleep(time.Hour - time.Second)
		require.ErrorIs(t, rotate(identity.ActivateNextKey), identity.ErrRotationRefused)
		time.Sleep(time.Second)
		require.NoError(t, rotate(identity.ActivateNextKey))
		assert.Equal(t, both, published())

		time.Sleep(20*time.Minute - time.Second)
		assert.Equal(t, both, published())
		time.Sleep(time.Second)
		assert.Equal(t, both[1:], published())

		require.NoError(t, rotate(identity.ReplaceKeys))
		replaced := published()
		require.Len(t, replaced, 1)
		assert.NotContains(t, both, replaced[0])
	})
}

// No token can name a new key while the server ID cannot be opened, so the
// server keeps the keys that it has.
func TestPublisherRotateWithoutServerID(t *testing.T) {
	t.Parallel()
	store, server := &identitytest.KeyStore{}, connectedServer()
	before, err := identity.EnsureKeys(t.Context(), store, time.Now())
	require.NoError(t, err)
	unreadable := errors.New("the license directory cannot be read")
	server.ID = func() (string, error) { return "", unreadable }

	publisher := identity.NewPublisher(identity.NewMinter(store, server))
	for _, step := range []identity.RotationStep{identity.AddNextKey, identity.ActivateNextKey, identity.ReplaceKeys} {
		_, err := publisher.Rotate(t.Context(), step)
		require.ErrorIs(t, err, identity.ErrNoIssuer)
		require.ErrorIs(t, err, unreadable)
	}
	after, err := store.Keys(t.Context())
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestPublisherStatus(t *testing.T) {
	t.Parallel()
	ctx, store, server := t.Context(), &failingStore{}, connectedServer()
	status := func() identity.Status {
		return identity.NewPublisher(identity.NewMinter(store, server)).Status(ctx)
	}
	assert.Equal(t, identity.Status{ServerID: serverID, Issuer: issuer}, status())

	keys, err := identity.EnsureKeys(ctx, store, time.Now())
	require.NoError(t, err)
	assert.Equal(t, identity.Status{ServerID: serverID, Issuer: issuer, Keys: keys}, status())

	// The issuer that the tokens will name is known before the server is
	// connected.
	server.Licensed = licensed(false)
	unconnected := status()
	assert.Equal(t, issuer, unconnected.Issuer)
	assert.ErrorIs(t, unconnected.Err, identity.ErrNotConnected)

	server.Licensed = licensed(true)
	store.err = errors.New("the private key cannot be decrypted")
	unreadable := status()
	assert.Empty(t, unreadable.Keys)
	assert.ErrorIs(t, unreadable.Err, store.err)
}
