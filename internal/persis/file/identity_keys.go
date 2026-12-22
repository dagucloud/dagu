// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
)

const (
	// identityDirName is the directory in paths.data_dir that holds the
	// identity key set and the pinned issuer.
	identityDirName    = "identity"
	identityKeysFile   = "keys.json"
	identityIssuerFile = "issuer"

	identityDirMode  = 0o700
	identityFileMode = 0o600
)

var _ identity.KeyStore = (*identityKeyStore)(nil)

// identityKeyStore keeps the key set and the pinned issuer as one file each.
// The first of several processes to create a file wins, and the others read
// it.
type identityKeyStore struct {
	dir string
	// encryptor returns the encryptor of private keys. It may create the
	// encryption key, so it is called only for a key set.
	encryptor func() (*crypto.Encryptor, error)
	lock      dirLockOn
}

// identityKeysRecord is the key set as its file holds it.
type identityKeysRecord struct {
	Keys []identityKeyRecord `json:"keys"`
}

// identityKeyRecord is one key of an identityKeysRecord.
type identityKeyRecord struct {
	ID        string            `json:"kid"`
	State     identity.KeyState `json:"state"`
	CreatedAt time.Time         `json:"created_at"`
	RetiredAt time.Time         `json:"retired_at,omitzero"`
	// PrivateKeyEnc is the PKCS #8 form of the private key, encrypted.
	PrivateKeyEnc string `json:"private_key_enc"`
}

// IdentityKeyStore returns the store of the server's identity key set and
// pinned issuer, whose private keys it encrypts with the server's key. It
// does not access the filesystem.
func (s *ServerStores) IdentityKeyStore() identity.KeyStore {
	dir := filepath.Join(s.cfg.Paths.DataDir, identityDirName)
	return &identityKeyStore{
		dir:       dir,
		encryptor: s.Encryptor,
		lock:      dirLockOn{dir: dir, staleThreshold: lockStaleThreshold},
	}
}

func (s *identityKeyStore) Keys(context.Context) (identity.KeySet, error) {
	path := s.path(identityKeysFile)
	data, err := fileutil.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, identity.ErrNoKeySet
	}
	if err != nil {
		return nil, fmt.Errorf("read the identity key set: %w", err)
	}
	set, err := s.decode(data)
	if err != nil {
		return nil, fmt.Errorf("read the identity key set %s: %w", path, err)
	}
	return set, nil
}

func (s *identityKeyStore) CreateKeys(ctx context.Context, set identity.KeySet) (identity.KeySet, error) {
	data, err := s.encode(set)
	if err != nil {
		return nil, err
	}
	err = s.create(identityKeysFile, data)
	if errors.Is(err, fs.ErrExist) {
		if stored, readErr := s.Keys(ctx); !errors.Is(readErr, identity.ErrNoKeySet) {
			return stored, readErr
		}
	}
	if err != nil {
		return nil, fmt.Errorf("create the identity key set: %w", err)
	}
	return set, nil
}

func (s *identityKeyStore) UpdateKeys(ctx context.Context, fn func(identity.KeySet) (identity.KeySet, error)) (identity.KeySet, error) {
	// The lock creates its directory, so a server without a key set is
	// turned away first.
	if _, err := s.Keys(ctx); err != nil {
		return nil, err
	}
	var set identity.KeySet
	err := s.lock.Do(ctx, func(held func() error) error {
		var err error
		if set, err = s.Keys(ctx); err != nil {
			return err
		}
		if set, err = fn(set); err != nil {
			return err
		}
		data, err := s.encode(set)
		if err != nil {
			return err
		}
		if err := fileutil.WriteFileAtomicChecked(s.path(identityKeysFile), data, identityFileMode, false, held); err != nil {
			return fmt.Errorf("write the identity key set: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return set, nil
}

func (s *identityKeyStore) Issuer(context.Context) (string, error) {
	path := s.path(identityIssuerFile)
	data, err := fileutil.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the pinned identity issuer: %w", err)
	}
	issuer := strings.TrimSpace(string(data))
	if issuer == "" {
		return "", fmt.Errorf("the file of the pinned identity issuer %s is empty", path)
	}
	return issuer, nil
}

func (s *identityKeyStore) PinIssuer(ctx context.Context, issuer string) (string, error) {
	err := s.create(identityIssuerFile, []byte(issuer+"\n"))
	if errors.Is(err, fs.ErrExist) {
		if pinned, readErr := s.Issuer(ctx); pinned != "" || readErr != nil {
			return pinned, readErr
		}
	}
	if err != nil {
		return "", fmt.Errorf("pin the identity issuer: %w", err)
	}
	return issuer, nil
}

func (s *identityKeyStore) ReplaceIssuer(_ context.Context, issuer string) error {
	err := s.ensureDir()
	if err == nil {
		err = fileutil.WriteFileAtomic(s.path(identityIssuerFile), []byte(issuer+"\n"), identityFileMode)
	}
	if err != nil {
		return fmt.Errorf("replace the pinned identity issuer: %w", err)
	}
	return nil
}

func (s *identityKeyStore) path(name string) string {
	return filepath.Join(s.dir, name)
}

// create writes the file name with data, and fails with an error satisfying
// fs.ErrExist when it exists. So it does when the file or its directory is a
// link to nothing, and then there is no file to read.
func (s *identityKeyStore) create(name string, data []byte) error {
	if err := s.ensureDir(); err != nil {
		return err
	}
	return fileutil.WriteFileAtomicExclusive(s.path(name), data, identityFileMode)
}

// ensureDir creates the directory for its owner only. It survives a power
// loss as the files in it do: a lost key set breaks every trust policy.
func (s *identityKeyStore) ensureDir() error {
	if err := fileutil.MkdirAllDurable(s.dir, identityDirMode); err != nil {
		return err
	}
	return fileutil.RestrictToOwner(s.dir)
}

func (s *identityKeyStore) encode(set identity.KeySet) ([]byte, error) {
	enc, err := s.encryptor()
	if err != nil {
		return nil, err
	}
	record := identityKeysRecord{Keys: make([]identityKeyRecord, len(set))}
	for i, key := range set {
		der, err := x509.MarshalPKCS8PrivateKey(key.Signer)
		if err != nil {
			return nil, fmt.Errorf("encode the identity key %s: %w", key.ID, err)
		}
		private, err := enc.Encrypt(string(der))
		if err != nil {
			return nil, fmt.Errorf("encrypt the identity key %s: %w", key.ID, err)
		}
		record.Keys[i] = identityKeyRecord{
			ID:            key.ID,
			State:         key.State,
			CreatedAt:     key.CreatedAt.UTC(),
			RetiredAt:     key.RetiredAt.UTC(),
			PrivateKeyEnc: private,
		}
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode the identity key set: %w", err)
	}
	return data, nil
}

func (s *identityKeyStore) decode(data []byte) (identity.KeySet, error) {
	var record identityKeysRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, err
	}
	enc, err := s.encryptor()
	if err != nil {
		return nil, err
	}
	set := make(identity.KeySet, len(record.Keys))
	for i, rec := range record.Keys {
		key, err := decodeIdentityKey(enc, rec)
		if err != nil {
			return nil, fmt.Errorf("key %s: %w", rec.ID, err)
		}
		set[i] = key
	}
	return set, nil
}

func decodeIdentityKey(enc *crypto.Encryptor, rec identityKeyRecord) (identity.Key, error) {
	der, err := enc.Decrypt(rec.PrivateKeyEnc)
	if err != nil {
		return identity.Key{}, fmt.Errorf("the private key cannot be decrypted with the server's encryption key: %w", err)
	}
	parsed, err := x509.ParsePKCS8PrivateKey([]byte(der))
	if err != nil {
		return identity.Key{}, fmt.Errorf("parse the private key: %w", err)
	}
	private, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return identity.Key{}, errors.New("the private key is not an RSA key")
	}
	key, err := identity.NewKey(private)
	if err != nil {
		return identity.Key{}, err
	}
	if key.ID != rec.ID {
		return identity.Key{}, fmt.Errorf("the private key is that of the key %s", key.ID)
	}
	key.State, key.CreatedAt, key.RetiredAt = rec.State, rec.CreatedAt, rec.RetiredAt
	return key, nil
}
