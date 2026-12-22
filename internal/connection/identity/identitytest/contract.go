// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identitytest

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
)

// concurrentStores is how many handles race to create a key set or a pin.
const concurrentStores = 4

// RunKeyStoreContract checks what every identity.KeyStore promises. newServer
// returns, for a server without keys and pin, a function that opens another
// handle to its store, as another process of the server does.
func RunKeyStoreContract(t *testing.T, newServer func(t *testing.T) (open func() identity.KeyStore)) {
	t.Helper()
	now := time.Date(2026, time.December, 22, 9, 30, 0, 0, time.UTC)

	t.Run("KeysRoundTrip", func(t *testing.T) {
		t.Parallel()
		ctx, open := t.Context(), newServer(t)
		_, err := open().Keys(ctx)
		require.ErrorIs(t, err, identity.ErrNoKeySet)

		first, err := identity.NewKeySet(now)
		require.NoError(t, err)
		created, err := open().CreateKeys(ctx, first)
		require.NoError(t, err)
		assertSameKeys(t, first, created)

		second, err := identity.NewKeySet(now)
		require.NoError(t, err)
		kept, err := open().CreateKeys(ctx, second)
		require.NoError(t, err)
		assertSameKeys(t, first, kept)

		updated, err := open().UpdateKeys(ctx, func(set identity.KeySet) (identity.KeySet, error) {
			assertSameKeys(t, first, set)
			next, err := set.AddNext(now)
			if err != nil {
				return nil, err
			}
			return next.ActivateNext(now.Add(time.Hour), time.Hour)
		})
		require.NoError(t, err)
		require.Len(t, updated, 2)
		stored, err := open().Keys(ctx)
		require.NoError(t, err)
		assertSameKeys(t, updated, stored)
	})

	t.Run("UpdateRefused", func(t *testing.T) {
		t.Parallel()
		ctx, open := t.Context(), newServer(t)
		_, err := open().UpdateKeys(ctx, func(identity.KeySet) (identity.KeySet, error) {
			t.Error("the update of a missing key set ran")
			return nil, nil
		})
		require.ErrorIs(t, err, identity.ErrNoKeySet)

		created, err := identity.EnsureKeys(ctx, open(), now)
		require.NoError(t, err)
		refused := errors.New("refused")
		_, err = open().UpdateKeys(ctx, func(set identity.KeySet) (identity.KeySet, error) {
			set[0].State = identity.KeyRetired
			return set, refused
		})
		require.ErrorIs(t, err, refused)
		stored, err := open().Keys(ctx)
		require.NoError(t, err)
		assertSameKeys(t, created, stored)
	})

	t.Run("ConcurrentUpdates", func(t *testing.T) {
		t.Parallel()
		ctx, open := t.Context(), newServer(t)
		_, err := identity.EnsureKeys(ctx, open(), now)
		require.NoError(t, err)

		// Only one of the updates finds no next key.
		errs := race(func() error {
			_, err := open().UpdateKeys(ctx, func(set identity.KeySet) (identity.KeySet, error) {
				return set.AddNext(now)
			})
			return err
		})
		refused := slices.DeleteFunc(errs, func(err error) bool { return err == nil })
		require.Len(t, refused, concurrentStores-1)
		for _, err := range refused {
			require.ErrorIs(t, err, identity.ErrRotationRefused)
		}
		stored, err := open().Keys(ctx)
		require.NoError(t, err)
		assert.Len(t, stored, 2)
	})

	t.Run("ConcurrentCreation", func(t *testing.T) {
		t.Parallel()
		ctx, open := t.Context(), newServer(t)
		sets := race(func() identity.KeySet {
			set, err := identity.EnsureKeys(ctx, open(), now)
			assert.NoError(t, err)
			return set
		})
		stored, err := open().Keys(ctx)
		require.NoError(t, err)
		for _, set := range sets {
			assertSameKeys(t, stored, set)
		}
	})

	t.Run("Issuer", func(t *testing.T) {
		t.Parallel()
		ctx, open := t.Context(), newServer(t)
		issuer, err := open().Issuer(ctx)
		require.NoError(t, err)
		require.Empty(t, issuer)

		candidates := make(chan string, concurrentStores)
		for _, name := range []string{"a", "b", "c", "d"} {
			candidates <- "https://" + name + ".example.com/oidc"
		}
		pins := race(func() string {
			pinned, err := open().PinIssuer(ctx, <-candidates)
			assert.NoError(t, err)
			return pinned
		})
		issuer, err = open().Issuer(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, issuer)
		for _, pinned := range pins {
			assert.Equal(t, issuer, pinned)
		}

		require.NoError(t, open().ReplaceIssuer(ctx, "https://other.example.com"))
		issuer, err = open().PinIssuer(ctx, "https://late.example.com")
		require.NoError(t, err)
		assert.Equal(t, "https://other.example.com", issuer)
	})
}

// race returns the results of concurrentStores calls of fn that run at once.
func race[T any](fn func() T) []T {
	results := make([]T, concurrentStores)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i] = fn() })
	}
	wg.Wait()
	return results
}

// assertSameKeys checks that two sets hold the same keys in the same states.
func assertSameKeys(t *testing.T, want, got identity.KeySet) {
	t.Helper()
	if !assert.Len(t, got, len(want)) {
		return
	}
	for i := range want {
		assert.Equal(t, want[i].ID, got[i].ID)
		assert.Equal(t, want[i].State, got[i].State)
		assert.True(t, want[i].CreatedAt.Equal(got[i].CreatedAt), "created at %s, not %s", got[i].CreatedAt, want[i].CreatedAt)
		assert.True(t, want[i].RetiredAt.Equal(got[i].RetiredAt), "retired at %s, not %s", got[i].RetiredAt, want[i].RetiredAt)
		assert.True(t, want[i].Public.Equal(got[i].Public))
		assert.True(t, want[i].Public.Equal(got[i].Signer.Public()))
	}
}
