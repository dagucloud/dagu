// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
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

// With another encryption key, every use of the key set fails, and its file
// stays byte for byte.
func TestIdentityKeyStoreWrongEncryptionKey(t *testing.T) {
	ctx, dataDir := t.Context(), t.TempDir()
	mint := func() error {
		server := identity.Server{
			ID:       identitytest.ServerID("01900000-0000-7000-8000-000000000042"),
			Licensed: func(context.Context) (bool, error) { return true, nil },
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
	require.Len(t, before, 1)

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

// Only the owner of the data directory reads the file, and it holds the
// private key only encrypted.
func TestIdentityKeyStoreFiles(t *testing.T) {
	t.Parallel()
	ctx, dataDir := t.Context(), t.TempDir()
	store := openIdentityKeys(dataDir)
	keys, err := identity.EnsureKeys(ctx, store, time.Now())
	require.NoError(t, err)

	files := identityFiles(t, dataDir)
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

// A dangling link takes the name of the file but gives nothing to read. The key
// set does not count as stored then.
func TestIdentityKeyStoreDanglingLink(t *testing.T) {
	t.Parallel()
	for _, link := range []string{"identity", "identity/keys.json"} {
		t.Run(link, func(t *testing.T) {
			t.Parallel()
			ctx, dataDir := t.Context(), t.TempDir()
			path := filepath.Join(dataDir, filepath.FromSlash(link))
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			if err := os.Symlink(filepath.Join(dataDir, "missing"), path); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			_, err := identity.EnsureKeys(ctx, openIdentityKeys(dataDir), time.Now())
			require.ErrorContains(t, err, "create the identity key set")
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
