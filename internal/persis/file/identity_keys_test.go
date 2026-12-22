// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"crypto/x509"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/identitytest"
	"github.com/dagucloud/dagu/v2/internal/ir"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
)

// openIdentityKeys opens the key store of dataDir as a new process does,
// which reads the encryption key anew.
func openIdentityKeys(dataDir string) identity.KeyStore {
	return persisfile.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: dataDir}}).IdentityKeyStore()
}

func TestIdentityKeyStore(t *testing.T) {
	t.Parallel()
	identitytest.RunKeyStoreContract(t, func(t *testing.T) func() identity.KeyStore {
		dataDir := t.TempDir()
		return func() identity.KeyStore { return openIdentityKeys(dataDir) }
	})
}

// With another encryption key, every use of the key set fails, and the key
// set and the pin stay byte for byte.
func TestIdentityKeyStoreWrongEncryptionKey(t *testing.T) {
	ctx, dataDir := t.Context(), t.TempDir()
	mint := func() error {
		server := identity.Server{
			ID:            "01900000-0000-7000-8000-000000000042",
			IssuerSetting: identity.IssuerServer,
			PublicURL:     "https://dagu.example.com",
		}
		_, err := identity.NewMinter(openIdentityKeys(dataDir), server).Mint(ctx, identity.MintRequest{
			Target: ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example"},
			DAG:    identity.DAGRef{Source: identity.DAGSourceFile, Path: "daily"},
		})
		return err
	}
	t.Setenv("DAGU_ENCRYPTION_KEY", "first")
	require.NoError(t, mint())
	before := identityFiles(t, dataDir)
	require.Len(t, before, 2)

	t.Setenv("DAGU_ENCRYPTION_KEY", "second")
	require.ErrorContains(t, mint(), "cannot be decrypted")
	_, err := openIdentityKeys(dataDir).UpdateKeys(ctx, func(set identity.KeySet) (identity.KeySet, error) {
		return set.ReplaceCurrent(time.Now())
	})
	require.ErrorContains(t, err, "cannot be decrypted")
	assert.Equal(t, before, identityFiles(t, dataDir))

	t.Setenv("DAGU_ENCRYPTION_KEY", "first")
	require.NoError(t, mint())
}

// Only the owner of the data directory reads the files, and they hold the
// private key only encrypted.
func TestIdentityKeyStoreFiles(t *testing.T) {
	t.Parallel()
	ctx, dataDir := t.Context(), t.TempDir()
	store := openIdentityKeys(dataDir)
	keys, err := identity.EnsureKeys(ctx, store, time.Now())
	require.NoError(t, err)
	_, err = store.PinIssuer(ctx, "https://dagu.example.com/oidc")
	require.NoError(t, err)

	files := identityFiles(t, dataDir)
	assert.Equal(t, "https://dagu.example.com/oidc\n", files["issuer"])
	private, err := x509.MarshalPKCS8PrivateKey(keys[0].Signer)
	require.NoError(t, err)
	assert.Contains(t, files["keys.json"], keys[0].ID)
	assert.NotContains(t, files["keys.json"], base64.StdEncoding.EncodeToString(private)[:64])

	if testutil.SupportsPOSIXPermissionBits() {
		dir := filepath.Join(dataDir, "identity")
		info, err := os.Stat(dir)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
		for name := range files {
			info, err := os.Stat(filepath.Join(dir, name))
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), name)
		}
	}
}

// An empty pin file names no issuer, so it fails instead of a token with no
// issuer or a new pin.
func TestIdentityKeyStoreEmptyPin(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dataDir, "identity"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "identity", "issuer"), nil, 0o600))
	store := openIdentityKeys(dataDir)
	_, err := store.Issuer(t.Context())
	require.ErrorContains(t, err, "is empty")
	_, err = store.PinIssuer(t.Context(), "https://dagu.example.com/oidc")
	require.ErrorContains(t, err, "is empty")
}

// A dangling link takes the name of a file but gives nothing to read. Neither
// the pin nor the key set counts as stored then.
func TestIdentityKeyStoreDanglingLink(t *testing.T) {
	t.Parallel()
	for _, link := range []string{"identity", "identity/issuer", "identity/keys.json"} {
		t.Run(link, func(t *testing.T) {
			t.Parallel()
			ctx, dataDir := t.Context(), t.TempDir()
			path := filepath.Join(dataDir, filepath.FromSlash(link))
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			if err := os.Symlink(filepath.Join(dataDir, "missing"), path); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			store := openIdentityKeys(dataDir)
			if link != "identity/keys.json" {
				_, err := store.PinIssuer(ctx, "https://dagu.example.com/oidc")
				require.ErrorContains(t, err, "pin the identity issuer")
			}
			if link != "identity/issuer" {
				_, err := identity.EnsureKeys(ctx, store, time.Now())
				require.ErrorContains(t, err, "create the identity key set")
			}
		})
	}
}

// identityFiles returns the contents of the files in the identity directory
// of dataDir by name.
func identityFiles(t *testing.T, dataDir string) map[string]string {
	t.Helper()
	dir := filepath.Join(dataDir, "identity")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	files := make(map[string]string)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, err)
		files[entry.Name()] = string(data)
	}
	return files
}
