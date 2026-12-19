// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const (
	initialServiceAccountCreator = "initial_service_accounts"
	// maxInitialAPIKeyFileSize leaves room for line ends after a 48 character key.
	maxInitialAPIKeyFileSize = 256
)

// ProvisionInitialServiceAccounts creates the account and first key of each
// entry whose account does not exist, ignoring case in the name. An existing
// account is left as it is. Every entry and key file is checked before any
// write. The entries then run in order under lock, reading what is stored
// again, and an entry that fails is undone and returned as the error; earlier
// entries stay, and a retry skips them.
func (s *Service) ProvisionInitialServiceAccounts(
	ctx context.Context, lock persis.Lock, entries []auth.InitialServiceAccount,
) error {
	if len(entries) == 0 {
		return nil
	}
	if s.apiKeyStore == nil {
		return ErrAPIKeyNotConfigured
	}
	keys := make([]string, len(entries))
	for i, entry := range entries {
		if n := utf8.RuneCountInString(entry.Name); n == 0 || n > auth.MaxServiceAccountNameLength || entry.Name != strings.TrimSpace(entry.Name) ||
			entry.WorkspaceAccess == nil || len(entry.AllowedSurfaces) == 0 || entry.APIKeyFile == "" {
			return fmt.Errorf("initial service account %q: a name of 1 to %d characters without surrounding whitespace, workspace_access, allowed_surfaces and api_key_file are required",
				entry.Name, auth.MaxServiceAccountNameLength)
		}
		if slices.ContainsFunc(entries[:i], func(other auth.InitialServiceAccount) bool { return strings.EqualFold(other.Name, entry.Name) }) {
			return fmt.Errorf("initial service account %q is configured more than once, ignoring case", entry.Name)
		}
		if err := errors.Join(validateAPIKeySurfaces(entry.AllowedSurfaces), auth.ValidateAccess(entry.Role, entry.WorkspaceAccess, nil)); err != nil {
			return fmt.Errorf("initial service account %q: %w", entry.Name, err)
		}
		var err error
		if keys[i], err = readInitialAPIKey(entry.APIKeyFile); err != nil {
			return fmt.Errorf("initial service account %q: api_key_file %s: %w", entry.Name, entry.APIKeyFile, err)
		}
		if slices.Contains(keys[:i], keys[i]) {
			return fmt.Errorf("initial service account %q: api_key_file holds a key that another entry uses", entry.Name)
		}
	}
	err := lock.Do(ctx, func(held func() error) error {
		for i, entry := range entries {
			if err := s.provisionInitialServiceAccount(ctx, entry, keys[i], held); err != nil {
				return fmt.Errorf("initial service account %q: %w", entry.Name, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Keys another process stored while this one waited for the lock must
	// authenticate here at once.
	if store, ok := s.apiKeyStore.(interface{ Reindex(context.Context) error }); ok {
		return store.Reindex(ctx)
	}
	return nil
}

// readInitialAPIKey returns the key in a file: trailing CR and LF removed,
// then dagu_ and the canonical base58 of 32 bytes. Errors never hold the
// content.
func readInitialAPIKey(path string) (string, error) {
	file, err := fileutil.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, maxInitialAPIKeyFileSize+1))
	if err != nil {
		return "", err
	}
	if len(content) > maxInitialAPIKeyFileSize {
		return "", fmt.Errorf("the file is larger than %d bytes", maxInitialAPIKeyFileSize)
	}
	key := strings.TrimRight(string(content), "\r\n")
	encoded, ok := strings.CutPrefix(key, apiKeyPrefix)
	if !ok {
		return "", fmt.Errorf("the key must start with %q", apiKeyPrefix)
	}
	decoded, ok := stringutil.Base58Decode(encoded)
	if !ok || len(decoded) != apiKeyRandomBytes || stringutil.Base58Encode(decoded) != encoded {
		return "", fmt.Errorf("the key after %q must be the base58 of %d bytes, with no whitespace", apiKeyPrefix, apiKeyRandomBytes)
	}
	return key, nil
}

func (s *Service) provisionInitialServiceAccount(
	ctx context.Context, entry auth.InitialServiceAccount, key string, held func() error,
) error {
	accounts, err := s.serviceAccountStore.List(ctx)
	if err != nil {
		return fmt.Errorf("read the service accounts: %w", err)
	}
	stored, err := s.apiKeyStore.List(ctx)
	if err != nil {
		return fmt.Errorf("read the API keys: %w", err)
	}
	for _, account := range accounts {
		if strings.EqualFold(account.Name, entry.Name) {
			if !slices.ContainsFunc(stored, func(k *auth.APIKey) bool { return k.ServiceAccountID == account.ID }) {
				slog.Warn("Service account exists without API keys, so its initial key is not provisioned; create one through the UI or API if it needs one",
					"serviceAccount", account.Name)
			}
			return nil
		}
	}

	// Any stored key counts, whatever its expiry or account. One stored before
	// digests is compared by its hash.
	digest := apiKeyDigest(key)
	for _, existing := range stored {
		if existing.Name == entry.Name {
			return fmt.Errorf("an API key named %q already exists; remove the entry or rename that key", entry.Name)
		}
		if existing.KeyDigest == digest || (existing.KeyDigest == "" && existing.KeyPrefix == key[:apiKeyPrefixLength] &&
			bcrypt.CompareHashAndPassword([]byte(existing.KeyHash), []byte(key)) == nil) {
			return fmt.Errorf("the key in api_key_file is already stored as API key %q; use a new key", existing.Name)
		}
	}

	// The writes take their own locks, so the outer lease is checked first.
	if err := held(); err != nil {
		return err
	}
	account, err := s.CreateServiceAccount(ctx, CreateServiceAccountInput{
		Name: entry.Name, Role: entry.Role, WorkspaceAccess: entry.WorkspaceAccess,
	}, initialServiceAccountCreator)
	if err != nil {
		return err
	}
	if _, err := s.CreateServiceAccountKey(ctx, account.ID, CreateServiceAccountKeyInput{
		Name:            entry.Name,
		AllowedSurfaces: entry.AllowedSurfaces,
		fullKey:         key,
		Check:           func(context.Context, *auth.ServiceAccount) error { return held() },
	}, initialServiceAccountCreator); err != nil {
		return s.undoCreate(ctx, err, nil, account)
	}
	slog.Info("Created service account with its initial API key", "serviceAccount", account.Name)
	return nil
}
