// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package crypto

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// TestFingerprint shows that a fingerprint identifies its key and holds
// neither the key nor the cipher key that NewEncryptor derives from it.
func TestFingerprint(t *testing.T) {
	const key = "store-key"
	cipherKey := sha256.Sum256([]byte(key))

	fingerprint := Fingerprint(key)

	assert.Equal(t, fingerprint, Fingerprint(key))
	assert.NotEqual(t, fingerprint, Fingerprint("other-store-key"))
	// Keys that differ only in trailing NUL bytes give different cipher
	// keys, so they must give different fingerprints.
	assert.NotEqual(t, fingerprint, Fingerprint(key+"\x00"))
	for _, secret := range []string{key, hex.EncodeToString(cipherKey[:]), base64.StdEncoding.EncodeToString(cipherKey[:])} {
		assert.NotContains(t, fingerprint, secret)
	}
}

func TestLookupKey(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv(keyEnvVariable, "")

	key, err := LookupKey(dataDir)
	require.NoError(t, err)
	assert.Empty(t, key)
	assert.NoFileExists(t, KeyFile(dataDir))

	require.NoError(t, os.MkdirAll(filepath.Dir(KeyFile(dataDir)), 0o700))
	require.NoError(t, os.WriteFile(KeyFile(dataDir), []byte("file-key"), 0o600))
	key, err = LookupKey(dataDir)
	require.NoError(t, err)
	assert.Equal(t, "file-key", key)

	t.Setenv(keyEnvVariable, "env-key")
	key, err = LookupKey(dataDir)
	require.NoError(t, err)
	assert.Equal(t, "env-key", key)
}

// Processes that share a new data directory and generate its key at once
// agree on one key. Otherwise what one of them encrypts could never be read
// again.
func TestResolveKeyConcurrent(t *testing.T) {
	t.Setenv(keyEnvVariable, "")
	for range 20 {
		dataDir := t.TempDir()
		keys, errs := make([]string, 4), make([]error, 4)
		var wg sync.WaitGroup
		for i := range keys {
			wg.Go(func() { keys[i], errs[i] = ResolveKey(dataDir) })
		}
		wg.Wait()
		require.NoError(t, errors.Join(errs...))

		stored, err := LookupKey(dataDir)
		require.NoError(t, err)
		require.NotEmpty(t, stored)
		for _, key := range keys {
			require.Equal(t, stored, key)
		}
	}
}

// A new key survives a power loss, and so does the directory made for it.
// Otherwise what the key encrypted could outlive it.
func TestResolveKeyDurable(t *testing.T) {
	t.Setenv(keyEnvVariable, "")
	dataDir := t.TempDir()
	var synced []string
	fileutil.OnSyncDirForTest(t, func(path string) error {
		synced = append(synced, path)
		return nil
	})

	_, err := ResolveKey(dataDir)
	require.NoError(t, err)
	assert.Contains(t, synced, dataDir)
	assert.Contains(t, synced, filepath.Dir(KeyFile(dataDir)))
}

// An empty key file holds no key, so ResolveKey generates one.
func TestResolveKeyEmptyFile(t *testing.T) {
	t.Setenv(keyEnvVariable, "")
	dataDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Dir(KeyFile(dataDir)), 0o700))
	require.NoError(t, os.WriteFile(KeyFile(dataDir), nil, 0o600))

	key, err := ResolveKey(dataDir)
	require.NoError(t, err)
	require.NotEmpty(t, key)
	stored, err := LookupKey(dataDir)
	require.NoError(t, err)
	assert.Equal(t, stored, key)
}

// TestDisableKeyGeneration shows ResolveKey returning an existing key, and
// failing without writing one when none exists, once generation is off.
func TestDisableKeyGeneration(t *testing.T) {
	t.Setenv(keyEnvVariable, "")
	t.Cleanup(func() { keyGenerationOff.Store(false) })
	generated, err := ResolveKey(t.TempDir())
	require.NoError(t, err)
	require.NotEmpty(t, generated)

	DisableKeyGeneration()

	t.Setenv(keyEnvVariable, "env-key")
	key, err := ResolveKey(t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, "env-key", key)

	t.Setenv(keyEnvVariable, "")
	dataDir := t.TempDir()
	_, err = ResolveKey(dataDir)
	require.Error(t, err)
	assert.NoFileExists(t, KeyFile(dataDir))
}

// TestResolveKeyReadError shows ResolveKey failing on a key file it cannot
// read, instead of replacing the file with a generated key.
func TestResolveKeyReadError(t *testing.T) {
	t.Setenv(keyEnvVariable, "")

	t.Run("DirectoryAtKeyPath", func(t *testing.T) {
		dataDir := t.TempDir()
		require.NoError(t, os.MkdirAll(KeyFile(dataDir), 0o700))

		_, err := ResolveKey(dataDir)
		require.ErrorContains(t, err, "read the encryption key file")

		t.Cleanup(func() { keyGenerationOff.Store(false) })
		DisableKeyGeneration()
		_, err = ResolveKey(dataDir)
		require.ErrorContains(t, err, "read the encryption key file")
	})

	t.Run("UnreadableKeyNotOverwritten", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("requires non-root Unix file permissions")
		}
		dataDir := t.TempDir()
		keyPath := KeyFile(dataDir)
		require.NoError(t, os.MkdirAll(filepath.Dir(keyPath), 0o700))
		require.NoError(t, os.WriteFile(keyPath, []byte("existing-key"), 0o600))
		require.NoError(t, os.Chmod(keyPath, 0o000))

		_, err := ResolveKey(dataDir)
		require.ErrorIs(t, err, fs.ErrPermission)

		require.NoError(t, os.Chmod(keyPath, 0o600))
		got, err := os.ReadFile(keyPath)
		require.NoError(t, err)
		assert.Equal(t, "existing-key", string(got))
	})
}
