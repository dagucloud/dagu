// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
)

// countingStore counts the reads of a store, which fail while err is set.
type countingStore struct {
	identitytest.KeyStore
	reads int
	err   error
}

func (s *countingStore) Keys(ctx context.Context) (identity.KeySet, error) {
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	return s.KeyStore.Keys(ctx)
}

func newPublisher(store identity.KeyStore) *identity.Publisher {
	return identity.NewPublisher(identity.NewMinter(store, identity.Server{
		ID: serverID, PublicURL: publicURL, Licensed: licensed(false),
	}))
}

func servedIDs(t *testing.T, publisher *identity.Publisher) []string {
	t.Helper()
	jwks, err := publisher.JWKS(t.Context())
	require.NoError(t, err)
	ids := make([]string, len(jwks.Keys))
	for i, key := range jwks.Keys {
		ids[i] = key.ID
	}
	return ids
}

// The server publishes a next key at once, activates it only after an hour,
// and publishes the key it retires for another 20 minutes (RFC 043, criterion
// 9).
func TestPublisherRotate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &identitytest.KeyStore{}
		publisher := newPublisher(store)
		rotate := func(step identity.RotationStep) error {
			_, err := publisher.Rotate(t.Context(), step)
			return err
		}
		require.ErrorIs(t, rotate(identity.AddNextKey), identity.ErrNoKeySet)
		_, err := publisher.JWKS(t.Context())
		require.ErrorIs(t, err, identity.ErrNoKeySet)

		// A run's process creates the key set with the first token.
		_, err = identity.EnsureKeys(t.Context(), store, time.Now())
		require.NoError(t, err)
		time.Sleep(time.Second)
		first := servedIDs(t, publisher)
		require.Len(t, first, 1)

		require.NoError(t, rotate(identity.AddNextKey))
		both := servedIDs(t, publisher)
		require.Len(t, both, 2)
		assert.Equal(t, first[0], both[0])

		time.Sleep(time.Hour - time.Second)
		require.ErrorIs(t, rotate(identity.ActivateNextKey), identity.ErrRotationRefused)
		time.Sleep(time.Second)
		require.NoError(t, rotate(identity.ActivateNextKey))
		assert.Equal(t, both, servedIDs(t, publisher))

		time.Sleep(20*time.Minute - time.Second)
		assert.Equal(t, both, servedIDs(t, publisher))
		time.Sleep(time.Second)
		assert.Equal(t, both[1:], servedIDs(t, publisher))

		require.NoError(t, rotate(identity.ReplaceKeys))
		replaced := servedIDs(t, publisher)
		require.Len(t, replaced, 1)
		assert.NotContains(t, both, replaced[0])
	})
}

// Requests read the store at most once a minute, and see what another process
// of the server changed by then.
func TestPublisherReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &countingStore{}
		_, err := identity.EnsureKeys(t.Context(), &store.KeyStore, time.Now())
		require.NoError(t, err)
		publisher := newPublisher(store)
		first := servedIDs(t, publisher)
		for range 5 {
			assert.Equal(t, first, servedIDs(t, publisher))
		}
		assert.Equal(t, 1, store.reads)

		_, err = newPublisher(&store.KeyStore).Rotate(t.Context(), identity.AddNextKey)
		require.NoError(t, err)
		time.Sleep(time.Minute)
		assert.Len(t, servedIDs(t, publisher), 2)
	})
}

// A store that fails takes no key away while tokens that it signed can be
// valid. After that no key is served, since another process may have replaced
// a leaked one. The log says so without a line per request.
func TestPublisherFailedReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		ctx := logger.WithLogger(t.Context(), logger.NewLogger(logger.WithWriter(&log), logger.WithQuiet()))
		lines := func() int { return strings.Count(log.String(), "\n") }
		store := &countingStore{}
		publisher := newPublisher(store)

		// A server without a key has not failed.
		_, err := publisher.JWKS(ctx)
		require.ErrorIs(t, err, identity.ErrNoKeySet)
		assert.Zero(t, lines())

		_, err = identity.EnsureKeys(ctx, &store.KeyStore, time.Now())
		require.NoError(t, err)
		time.Sleep(time.Second)
		_, err = publisher.JWKS(ctx)
		require.NoError(t, err)

		store.err = errors.New("the storage does not answer")
		time.Sleep(time.Minute)
		for range 30 {
			_, err = publisher.JWKS(ctx)
			require.NoError(t, err)
			time.Sleep(time.Second)
		}
		assert.Equal(t, 1, lines(), log.String())
		assert.Contains(t, log.String(), "the storage does not answer")

		time.Sleep(20*time.Minute - 91*time.Second)
		_, err = publisher.JWKS(ctx)
		require.NoError(t, err)
		time.Sleep(time.Second)
		for range 30 {
			_, err = publisher.JWKS(ctx)
			require.ErrorIs(t, err, store.err)
		}
		assert.Equal(t, 2, lines(), log.String())

		// The keys come back with the storage.
		store.err = nil
		time.Sleep(time.Second)
		_, err = publisher.JWKS(ctx)
		require.NoError(t, err)

		// Replaced keys may have leaked, so no failure publishes them again.
		_, err = publisher.Rotate(ctx, identity.ReplaceKeys)
		require.NoError(t, err)
		store.err = errors.New("the storage does not answer")
		_, err = publisher.JWKS(ctx)
		assert.ErrorIs(t, err, store.err)
	})
}

// Discovery names the pinned issuer, also when the server's own setting
// contradicts it, and follows the pin when a command moves it.
func TestPublisherDiscovery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &identitytest.KeyStore{}
		publisher := identity.NewPublisher(identity.NewMinter(store, identity.Server{
			ID: serverID, PublicURL: publicURL, IssuerSetting: identity.IssuerServer,
		}))
		assertIssuer := func(issuer string) {
			t.Helper()
			discovery, err := publisher.Discovery(t.Context())
			require.NoError(t, err)
			assert.Equal(t, identity.NewDiscovery(issuer), discovery)
		}
		assertIssuer(serverIssuer)
		for _, pinned := range []string{staticIssuer, "https://other.example.com"} {
			require.NoError(t, store.ReplaceIssuer(t.Context(), pinned))
			time.Sleep(time.Minute)
			assertIssuer(pinned)
		}
	})
}

func TestPublisherStatus(t *testing.T) {
	t.Parallel()
	ctx, store := t.Context(), &countingStore{}
	server := identity.Server{ID: serverID, PublicURL: publicURL, Licensed: licensed(false)}
	status := func() identity.Status {
		return identity.NewPublisher(identity.NewMinter(store, server)).Status(ctx)
	}

	assert.Equal(t, identity.Status{ServerID: serverID, Issuer: serverIssuer, IssuerSource: identity.IssuerServer}, status())

	keys, err := identity.EnsureKeys(ctx, store, time.Now())
	require.NoError(t, err)
	require.NoError(t, store.ReplaceIssuer(ctx, staticIssuer))
	assert.Equal(t, identity.Status{
		ServerID: serverID, Issuer: staticIssuer, IssuerSource: identity.IssuerStatic, IssuerPinned: true, Keys: keys,
	}, status())

	// A setting that contradicts the pin stops every token and moves nothing.
	server.IssuerSetting = identity.IssuerServer
	contradicted := status()
	assert.Equal(t, staticIssuer, contradicted.Issuer)
	assert.True(t, contradicted.IssuerPinned)
	assert.ErrorIs(t, contradicted.Err, identity.ErrIssuerMismatch)

	server.IssuerSetting = ""
	store.err = errors.New("the private key cannot be decrypted")
	unreadable := status()
	assert.Empty(t, unreadable.Keys)
	assert.ErrorIs(t, unreadable.Err, store.err)
}

func TestIssuerToPin(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		server identity.Server
		value  string
		want   string
		errMsg string
	}{
		"URL":                {value: staticIssuer + "/", want: staticIssuer},
		"Server":             {server: identity.Server{PublicURL: publicURL}, value: "server", want: serverIssuer},
		"NoPublicURL":        {value: "server", errMsg: "public_url is not set"},
		"Cloud":              {server: identity.Server{Licensed: licensed(true)}, value: "cloud", want: cloudIssuer},
		"Unlicensed":         {server: identity.Server{Licensed: licensed(false)}, value: "cloud", errMsg: "is not connected to Dagu Cloud"},
		"UnlicensedCloudURL": {server: identity.Server{Licensed: licensed(false)}, value: cloudIssuer, errMsg: "is not connected to Dagu Cloud"},
		"Configured":         {server: identity.Server{IssuerSetting: staticIssuer}, value: staticIssuer, want: staticIssuer},
		"Contradicted": {
			server: identity.Server{IssuerSetting: "server", PublicURL: publicURL}, value: staticIssuer,
			errMsg: "identity.issuer gives " + serverIssuer,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.server.ID = serverID
			issuer, err := tc.server.IssuerToPin(t.Context(), tc.value)
			if tc.errMsg != "" {
				require.ErrorContains(t, err, tc.errMsg)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, issuer)
		})
	}
}
