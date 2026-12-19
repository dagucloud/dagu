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

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

// initialServiceAccountCreator is the creator of the accounts and keys that
// provisioning stores, by which a later start recognizes their keys.
const initialServiceAccountCreator = "initial_service_accounts"

// InitialServiceAccount is a service account to create at startup, with Key
// as its first API key. The key has the account's name.
type InitialServiceAccount struct {
	Name            string
	Role            auth.Role
	WorkspaceAccess *auth.WorkspaceAccess
	AllowedSurfaces []auth.APIKeySurface
	// Key is a complete API key: dagu_ and the base58 of 32 bytes.
	Key string
}

// ProvisionInitialServiceAccounts creates the account and key of each entry
// that is not provisioned yet. An entry is provisioned when an earlier start
// stored its key, whatever its account is named now, or when an account has
// its name, ignoring case; that account is left as it is. A key or key name
// used otherwise is an error. Nothing is written unless every entry is valid.
// The entries are provisioned in order under lock: an entry that fails is
// undone and returned as the error, the entries before it stay, and a retry
// skips them. Errors never hold a key.
func (s *Service) ProvisionInitialServiceAccounts(
	ctx context.Context, lock persis.Lock, entries []InitialServiceAccount,
) error {
	if s.apiKeyStore == nil {
		return ErrAPIKeyNotConfigured
	}
	entries, err := validateInitialServiceAccounts(entries)
	if err != nil {
		return err
	}
	return lock.Do(ctx, func(held func() error) error {
		for _, entry := range entries {
			if err := s.provisionInitialServiceAccount(ctx, entry, held); err != nil {
				return fmt.Errorf("initial service account %q: %w", entry.Name, err)
			}
		}
		return nil
	})
}

// validateInitialServiceAccounts returns entries with their names trimmed, as
// stored names are, or an error for the first entry that is not valid.
func validateInitialServiceAccounts(entries []InitialServiceAccount) ([]InitialServiceAccount, error) {
	valid := make([]InitialServiceAccount, 0, len(entries))
	for _, entry := range entries {
		entry.Name = strings.TrimSpace(entry.Name)
		if err := validateInitialServiceAccount(entry); err != nil {
			return nil, fmt.Errorf("initial service account %q: %w", entry.Name, err)
		}
		for _, earlier := range valid {
			if strings.EqualFold(earlier.Name, entry.Name) {
				return nil, fmt.Errorf("initial service account %q is configured more than once, ignoring case", entry.Name)
			}
			if earlier.Key == entry.Key {
				return nil, fmt.Errorf("initial service accounts %q and %q have the same API key", earlier.Name, entry.Name)
			}
		}
		valid = append(valid, entry)
	}
	return valid, nil
}

func validateInitialServiceAccount(entry InitialServiceAccount) error {
	if n := utf8.RuneCountInString(entry.Name); n == 0 || n > auth.MaxServiceAccountNameLength {
		return fmt.Errorf("%w: it must have 1 to %d characters", auth.ErrInvalidServiceAccountName, auth.MaxServiceAccountNameLength)
	}
	if entry.WorkspaceAccess == nil {
		return errors.New("workspace access is required")
	}
	if err := auth.ValidateAccess(entry.Role, entry.WorkspaceAccess, nil); err != nil {
		return err
	}
	if len(entry.AllowedSurfaces) == 0 {
		return errors.New("allowed surfaces are required")
	}
	if err := validateAPIKeySurfaces(entry.AllowedSurfaces); err != nil {
		return err
	}
	encoded, ok := strings.CutPrefix(entry.Key, apiKeyPrefix)
	if decoded, valid := stringutil.Base58Decode(encoded); !ok || !valid || len(decoded) != apiKeyRandomBytes {
		return fmt.Errorf("the API key must be %q followed by the base58 of %d bytes", apiKeyPrefix, apiKeyRandomBytes)
	}
	return nil
}

// provisionInitialServiceAccount creates the account and key of entry unless
// they are stored already. The caller holds the lock whose lease held checks.
func (s *Service) provisionInitialServiceAccount(
	ctx context.Context, entry InitialServiceAccount, held func() error,
) error {
	keys, err := s.apiKeyStore.List(ctx)
	if err != nil {
		return fmt.Errorf("read the API keys: %w", err)
	}
	digest := apiKeyDigest(entry.Key)
	for _, key := range keys {
		if key.KeyDigest != digest && !matchesLegacyAPIKey(key, entry.Key) {
			continue
		}
		// A key that provisioning stored belongs to this entry, even when
		// its account was renamed since. Any other key is never stored twice.
		if key.CreatedBy == initialServiceAccountCreator {
			return nil
		}
		return fmt.Errorf("the API key is already stored as API key %q; use a new key", key.Name)
	}

	accounts, err := s.serviceAccountStore.List(ctx)
	if err != nil {
		return fmt.Errorf("read the service accounts: %w", err)
	}
	for _, account := range accounts {
		if !strings.EqualFold(account.Name, entry.Name) {
			continue
		}
		if !slices.ContainsFunc(keys, func(key *auth.APIKey) bool { return key.ServiceAccountID == account.ID }) {
			slog.Warn("Service account exists without API keys, so its initial key is not provisioned; create one through the UI or API if it needs one",
				"serviceAccount", account.Name)
		}
		return nil
	}
	if slices.ContainsFunc(keys, func(key *auth.APIKey) bool { return key.Name == entry.Name }) {
		return fmt.Errorf("an API key named %q already exists; rename that key or the entry", entry.Name)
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
	if _, err := s.createServiceAccountKey(ctx, account.ID, CreateServiceAccountKeyInput{
		Name:            entry.Name,
		AllowedSurfaces: entry.AllowedSurfaces,
		Check:           func(context.Context, *auth.ServiceAccount) error { return held() },
	}, initialServiceAccountCreator, func(bcryptCost int) (*apiKeyParts, error) {
		return hashAPIKey(entry.Key, bcryptCost)
	}); err != nil {
		return s.undoCreate(ctx, err, nil, account)
	}
	slog.Info("Created service account with its initial API key", "serviceAccount", account.Name)
	return nil
}
