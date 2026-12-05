// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package crypto

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
