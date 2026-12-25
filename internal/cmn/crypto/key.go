// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package crypto

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

const (
	keyFileName    = "encryption_key"
	keyDirName     = "auth"
	keyFilePerms   = os.FileMode(0600)
	keyDirPerms    = os.FileMode(0750)
	keyRandomBytes = 32
	keyEnvVariable = "DAGU_ENCRYPTION_KEY"
	// fingerprintLabel keys the MAC that Fingerprint takes of the key, so a
	// fingerprint differs from the cipher key that NewEncryptor derives,
	// the SHA-256 of the key. The key is the message, never the MAC key,
	// whose padding would give two keys one fingerprint.
	fingerprintLabel = "dagu store key fingerprint v1"
)

// keyGenerationOff is set once the process may no longer generate a key.
var keyGenerationOff atomic.Bool

// ResolveKey returns an encryption key using the following priority:
// 1. DAGU_ENCRYPTION_KEY environment variable
// 2. Key file at <dataDir>/auth/encryption_key
// 3. Auto-generates and persists a new random key, unless
// DisableKeyGeneration was called
//
// Processes that create the key file of one dataDir at once all get the key
// of the first. ResolveKey fails, without generating a key, when the key file
// exists but cannot be read.
func ResolveKey(dataDir string) (string, error) {
	key, err := LookupKey(dataDir)
	if err != nil {
		return "", err
	}
	if key != "" {
		return key, nil
	}
	keyPath := KeyFile(dataDir)
	if keyGenerationOff.Load() {
		return "", fmt.Errorf("crypto: no encryption key in %s or %s", keyEnvVariable, keyPath)
	}

	rawKey := make([]byte, keyRandomBytes)
	if _, err := rand.Read(rawKey); err != nil {
		return "", fmt.Errorf("crypto: failed to generate random key: %w", err)
	}
	key = base64.StdEncoding.EncodeToString(rawKey)

	if err := fileutil.MkdirAllDurable(filepath.Dir(keyPath), keyDirPerms); err != nil {
		return "", fmt.Errorf("crypto: failed to create key directory: %w", err)
	}

	err = fileutil.WriteFileAtomicExclusive(keyPath, []byte(key), keyFilePerms)
	if errors.Is(err, fs.ErrExist) {
		// Another process stored its key first, or the file is empty and
		// holds none.
		stored, lookupErr := LookupKey(dataDir)
		if lookupErr != nil || stored != "" {
			return stored, lookupErr
		}
		err = fileutil.WriteFileAtomic(keyPath, []byte(key), keyFilePerms)
	}
	if err != nil {
		return "", fmt.Errorf("crypto: failed to persist encryption key: %w", err)
	}

	return key, nil
}

// LookupKey returns the key that ResolveKey would return without generating
// one: DAGU_ENCRYPTION_KEY, else the key file of dataDir. It returns an empty
// key when neither holds one, and an error when the key file cannot be read.
func LookupKey(dataDir string) (string, error) {
	if key := os.Getenv(keyEnvVariable); key != "" {
		return key, nil
	}
	data, err := fileutil.ReadFile(KeyFile(dataDir))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("crypto: read the encryption key file: %w", err)
	}
	return string(data), nil
}

// KeyFile returns the file of dataDir that holds the key when
// DAGU_ENCRYPTION_KEY does not.
func KeyFile(dataDir string) string {
	return filepath.Join(dataDir, keyDirName, keyFileName)
}

// Fingerprint returns an identifier of key from which neither key nor the
// cipher key it gives can be recovered. One key always gives one
// fingerprint.
func Fingerprint(key string) string {
	mac := hmac.New(sha256.New, []byte(fingerprintLabel))
	_, _ = mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))
}

// DisableKeyGeneration makes every later ResolveKey of the process fail
// instead of generating a key when none exists.
func DisableKeyGeneration() {
	keyGenerationOff.Store(true)
}
