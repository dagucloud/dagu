// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

// TestHoldsEncryptedValues shows that a record of a store that encrypts
// values with the store key counts, whether v2, a registered namespace, or
// every namespace keeps it, and that the records of other stores do not.
func TestHoldsEncryptedValues(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name         string
		namespacesOn bool
		namespace    string
	}{
		{name: "V2", namespace: namespace.DefaultName},
		{name: "Namespace", namespacesOn: true, namespace: "weather"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := namespaceStoresConfig(t, tc.namespacesOn)
			if tc.namespacesOn {
				_, err := namespaceregistry.New(cfg.Paths.DataDir).Create(ctx, namespace.CreateInput{Name: tc.namespace})
				require.NoError(t, err)
			}
			stores, err := persisfile.NewNamespaceStores(ctx, cfg, persisfile.NewServerStores(cfg), namespace.Namespace{Name: tc.namespace}, persisfile.NamespaceStoreOptions{})
			require.NoError(t, err)
			writeRunState(t, stores, "plain")
			assertEncryptedValues(t, cfg, false)

			writeSecret(t, stores, "hunter2")
			assertEncryptedValues(t, cfg, true)
			if tc.namespacesOn {
				// The namespace's records stay after namespaces are turned off.
				cfg.NamespacesEnabled = false
				assertEncryptedValues(t, cfg, true)
			}
		})
	}

	t.Run("Server", func(t *testing.T) {
		cfg := namespaceStoresConfig(t, true)
		assertEncryptedValues(t, cfg, false)

		apps := persisfile.NewBackend(cfg.Paths).Collection(persis.CollectionOAuthApps)
		require.NoError(t, apps.Put(ctx, &persis.Record{ID: "github", Data: []byte("{}")}))
		assertEncryptedValues(t, cfg, true)
	})

	t.Run("IdentityKeys", func(t *testing.T) {
		cfg := namespaceStoresConfig(t, false)
		store := persisfile.NewServerStores(cfg).IdentityKeyStore()
		// The issuer is not encrypted.
		_, err := store.PinIssuer(ctx, "https://dagu.example.com/oidc")
		require.NoError(t, err)
		assertEncryptedValues(t, cfg, false)

		_, err = identity.EnsureKeys(ctx, store, time.Now())
		require.NoError(t, err)
		assertEncryptedValues(t, cfg, true)
	})
}

func assertEncryptedValues(t *testing.T, cfg *config.Config, want bool) {
	t.Helper()
	got, err := persisfile.HoldsEncryptedValues(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}
