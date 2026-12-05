// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

const (
	// userStoreIDFile names the file of the users folder that holds the
	// identity of the user store.
	userStoreIDFile = "store-id"
	// userStoreIDBytes is the number of random bytes of an identity.
	userStoreIDBytes = 8
)

// UserStoreIdentity is the identity of the user store: a random ID in the
// file store-id of the users folder. A users folder that is replaced or
// recreated has another identity, or none.
type UserStoreIdentity struct {
	path string
}

// UserStoreIdentity returns the identity of the user store.
func (s *ServerStores) UserStoreIdentity() UserStoreIdentity {
	return UserStoreIdentity{path: filepath.Join(s.cfg.Paths.UsersDir, userStoreIDFile)}
}

// Read returns the identity, or empty when the users folder has none.
func (i UserStoreIdentity) Read() (string, error) {
	data, err := fileutil.ReadFile(i.path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the user store identity: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

// Ensure returns the identity, creating one when the users folder has none.
func (i UserStoreIdentity) Ensure() (string, error) {
	if id, err := i.Read(); err != nil || id != "" {
		return id, err
	}
	if err := fileutil.MkdirAll(filepath.Dir(i.path), 0o750); err != nil {
		return "", fmt.Errorf("create the users folder: %w", err)
	}
	random := make([]byte, userStoreIDBytes)
	_, _ = rand.Read(random)
	id := hex.EncodeToString(random)
	err := fileutil.WriteFileAtomicExclusive(i.path, []byte(id+"\n"), 0o600)
	if errors.Is(err, fs.ErrExist) {
		// Another process created it first.
		id, err = i.Read()
	}
	if err != nil {
		return "", fmt.Errorf("create the user store identity: %w", err)
	}
	if id == "" {
		return "", fmt.Errorf("the user store identity %s is empty", i.path)
	}
	return id, nil
}
