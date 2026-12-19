// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"errors"
	"fmt"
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

// initialServiceAccountCreator is the creator recorded on the accounts and
// keys that startup provisioning stores.
const initialServiceAccountCreator = "initial_service_accounts"

// InitialServiceAccount is a service account to create at startup when
// missing, with the API key in KeyFile as its first key, named like the
// account.
type InitialServiceAccount struct {
	Name            string
	Role            auth.Role
	WorkspaceAccess *auth.WorkspaceAccess
	AllowedSurfaces []auth.APIKeySurface
	KeyFile         string
}

// ParseInitialAPIKey returns the API key held by the content of a key file:
// trailing CR and LF removed, then dagu_ and the canonical base58 of exactly
// apiKeyRandomBytes bytes. The error never contains the content.
func ParseInitialAPIKey(content []byte) (string, error) {
	key := strings.TrimRight(string(content), "\r\n")
	if key == "" {
		return "", errors.New("the key file is empty")
	}
	encoded, ok := strings.CutPrefix(key, apiKeyPrefix)
	if !ok {
		return "", fmt.Errorf("the key must start with %q", apiKeyPrefix)
	}
	decoded, ok := stringutil.Base58Decode(encoded)
	if !ok {
		return "", errors.New("the key has a character outside the base58 alphabet, or whitespace")
	}
	if len(decoded) != apiKeyRandomBytes || stringutil.Base58Encode(decoded) != encoded {
		return "", fmt.Errorf("the key must be the canonical base58 of %d bytes after %q", apiKeyRandomBytes, apiKeyPrefix)
	}
	return key, nil
}

// ProvisionInitialServiceAccounts creates each entry's account with its key
// unless an account of that name exists, ignoring case; an existing account
// is left as it is. Every entry and key file is validated first, so a mistake
// changes nothing. Entries are then handled in order under lock, which
// every process provisioning on the same data shares: what is stored is read
// again under it. An entry that fails is undone and returned as the error;
// entries before it stay, and a retry skips them.
func (s *Service) ProvisionInitialServiceAccounts(
	ctx context.Context, lock persis.Lock, entries []InitialServiceAccount,
) error {
	if len(entries) == 0 {
		return nil
	}
	if s.apiKeyStore == nil {
		return ErrAPIKeyNotConfigured
	}
	keys, err := validateInitialServiceAccounts(entries)
	if err != nil {
		return err
	}
	return lock.Do(ctx, func(held func() error) error {
		for i, entry := range entries {
			if err := held(); err != nil {
				return fmt.Errorf("initial service account %q: %w", entry.Name, err)
			}
			if err := s.provisionInitialServiceAccount(ctx, entry, keys[i], held); err != nil {
				return fmt.Errorf("initial service account %q: %w", entry.Name, err)
			}
		}
		return nil
	})
}

// validateInitialServiceAccounts checks the entries and reads their key
// files, and returns the key of each entry.
func validateInitialServiceAccounts(entries []InitialServiceAccount) ([]string, error) {
	keys := make([]string, len(entries))
	var names []string
	digests := make(map[string]string, len(entries))
	for i, entry := range entries {
		if n := utf8.RuneCountInString(entry.Name); n == 0 || n > auth.MaxServiceAccountNameLength {
			return nil, fmt.Errorf("initial service account %d: the name must have 1 to %d characters", i, auth.MaxServiceAccountNameLength)
		}
		if entry.Name != strings.TrimSpace(entry.Name) {
			return nil, fmt.Errorf("initial service account %q: the name must not have leading or trailing whitespace", entry.Name)
		}
		if slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, entry.Name) }) {
			return nil, fmt.Errorf("initial service account %q is configured more than once, ignoring case", entry.Name)
		}
		names = append(names, entry.Name)
		if len(entry.AllowedSurfaces) == 0 {
			return nil, fmt.Errorf("initial service account %q: allowed_surfaces must not be empty", entry.Name)
		}
		if err := validateAPIKeySurfaces(entry.AllowedSurfaces); err != nil {
			return nil, fmt.Errorf("initial service account %q: %w", entry.Name, err)
		}
		if err := auth.ValidateAccess(entry.Role, entry.WorkspaceAccess, nil); err != nil {
			return nil, fmt.Errorf("initial service account %q: %w", entry.Name, err)
		}
		content, err := fileutil.ReadFile(entry.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("initial service account %q: read api_key_file: %w", entry.Name, err)
		}
		key, err := ParseInitialAPIKey(content)
		if err != nil {
			return nil, fmt.Errorf("initial service account %q: api_key_file %s: %w", entry.Name, entry.KeyFile, err)
		}
		digest := apiKeyDigest(key)
		if other, dup := digests[digest]; dup {
			return nil, fmt.Errorf("initial service accounts %q and %q use the same key", other, entry.Name)
		}
		digests[digest] = entry.Name
		keys[i] = key
	}
	return keys, nil
}

func (s *Service) provisionInitialServiceAccount(
	ctx context.Context, entry InitialServiceAccount, key string, held func() error,
) error {
	accounts, err := s.serviceAccountStore.List(ctx)
	if err != nil {
		return fmt.Errorf("read the service accounts: %w", err)
	}
	for _, account := range accounts {
		if !strings.EqualFold(account.Name, entry.Name) {
			continue
		}
		stored, err := s.keysByServiceAccount(ctx)
		if err != nil {
			return err
		}
		if len(stored[account.ID]) == 0 {
			slog.Warn("Service account exists without API keys, so its initial key is not provisioned; create a key through the UI or API if it needs one",
				"serviceAccount", account.Name)
			return nil
		}
		slog.Info("Service account exists, so its initial key is not provisioned", "serviceAccount", account.Name)
		return nil
	}
	if err := s.refuseStoredCredential(ctx, entry.Name, key); err != nil {
		return err
	}

	// The account and key writes take their own locks, so the outer lease is
	// checked before each.
	if err := held(); err != nil {
		return err
	}
	account, err := s.CreateServiceAccount(ctx, CreateServiceAccountInput{
		Name:            entry.Name,
		Description:     "Created from auth.builtin.initial_service_accounts",
		Role:            entry.Role,
		WorkspaceAccess: entry.WorkspaceAccess,
	}, initialServiceAccountCreator)
	if err != nil {
		return err
	}
	if _, err := s.CreateServiceAccountKey(ctx, account.ID, CreateServiceAccountKeyInput{
		Name:            entry.Name,
		Description:     "Created from auth.builtin.initial_service_accounts",
		AllowedSurfaces: entry.AllowedSurfaces,
		fullKey:         key,
		Check:           func(context.Context, *auth.ServiceAccount) error { return held() },
	}, initialServiceAccountCreator); err != nil {
		return s.undoCreate(ctx, err, nil, account)
	}
	slog.Info("Created service account with its initial API key", "serviceAccount", account.Name)
	return nil
}

// refuseStoredCredential returns an error when a stored key has name, or
// already holds key, whatever its expiry or account. A key stored before
// digests is compared by its hash.
func (s *Service) refuseStoredCredential(ctx context.Context, name, key string) error {
	stored, err := s.apiKeyStore.List(ctx)
	if err != nil {
		return fmt.Errorf("read the API keys: %w", err)
	}
	digest := apiKeyDigest(key)
	prefix := key[:apiKeyPrefixLength]
	for _, existing := range stored {
		if existing.Name == name {
			return fmt.Errorf("an API key named %q already exists; remove the entry or rename the key", name)
		}
		switch {
		case existing.KeyDigest == digest:
		case existing.KeyDigest == "" && existing.KeyPrefix == prefix &&
			bcrypt.CompareHashAndPassword([]byte(existing.KeyHash), []byte(key)) == nil:
		default:
			continue
		}
		return fmt.Errorf("the key in api_key_file is already stored as API key %q; use a new key", existing.Name)
	}
	return nil
}
