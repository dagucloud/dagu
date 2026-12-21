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
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/google/uuid"
)

const (
	// configCreator is the creator recorded on the accounts and keys that the
	// configuration declares.
	configCreator = "config"
	// minConfiguredKeySecretLength is the fewest characters a configured key
	// has after its prefix: 128 bits even in hexadecimal.
	minConfiguredKeySecretLength = 32
	// maxConfiguredKeyLength is the most characters a configured key has,
	// since bcrypt hashes at most 72 bytes.
	maxConfiguredKeyLength = 72
)

// ConfiguredServiceAccount is a service account that the server
// configuration declares, with Key as its only API key. The key has the
// account's name.
type ConfiguredServiceAccount struct {
	Name        string
	Description string
	// Role applies to every workspace and namespace.
	Role            auth.Role
	AllowedSurfaces []auth.APIKeySurface
	// Key is the complete API key that clients send.
	Key string
}

// ApplyConfiguredServiceAccounts makes the service accounts that the
// configuration manages match entries, holding lock:
//
//   - a managed account that no entry names is deleted with its keys;
//   - an entry that names no account gets a managed account, with Key as its
//     only key;
//   - a managed account takes its entry's name, description, and role, with
//     access to every workspace, and keeps Key as its only key, so a new Key
//     replaces the keys it held.
//
// Names compare ignoring case. Whether an account is disabled stays as it
// is. Nothing is written unless every entry is valid. An entry whose name an
// account that is not managed has, or whose Key or key name another key has,
// is an error. Entries apply in order: the one that fails is returned, and
// those before it stay applied. Errors never hold a key.
func (s *Service) ApplyConfiguredServiceAccounts(
	ctx context.Context, lock persis.Lock, entries []ConfiguredServiceAccount,
) error {
	if s.apiKeyStore == nil {
		return ErrAPIKeyNotConfigured
	}
	entries, err := validateConfiguredServiceAccounts(entries)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		// Without entries there is work only while managed accounts remain,
		// so a server that has none does not wait for the lock.
		accounts, err := s.serviceAccountStore.List(ctx)
		if err != nil {
			return fmt.Errorf("read the service accounts: %w", err)
		}
		if !slices.ContainsFunc(accounts, isManagedByConfig) {
			return nil
		}
	}
	return lock.Do(ctx, func(held func() error) error {
		if err := s.deleteUnconfiguredServiceAccounts(ctx, entries, held); err != nil {
			return err
		}
		for _, entry := range entries {
			if err := s.applyConfiguredServiceAccount(ctx, entry, held); err != nil {
				return fmt.Errorf("service account %q: %w", entry.Name, err)
			}
		}
		return nil
	})
}

// validateConfiguredServiceAccounts returns entries with their names trimmed,
// as stored names are, and their surfaces normalized, or an error for the
// first entry that is not valid.
func validateConfiguredServiceAccounts(entries []ConfiguredServiceAccount) ([]ConfiguredServiceAccount, error) {
	valid := make([]ConfiguredServiceAccount, 0, len(entries))
	for _, entry := range entries {
		entry.Name = strings.TrimSpace(entry.Name)
		if err := validateConfiguredServiceAccount(entry); err != nil {
			return nil, fmt.Errorf("service account %q: %w", entry.Name, err)
		}
		for _, earlier := range valid {
			if strings.EqualFold(earlier.Name, entry.Name) {
				return nil, fmt.Errorf("service account %q is configured more than once, ignoring case", entry.Name)
			}
			if earlier.Key == entry.Key {
				return nil, fmt.Errorf("service accounts %q and %q have the same API key", earlier.Name, entry.Name)
			}
		}
		entry.AllowedSurfaces = auth.CloneAPIKeySurfaces(entry.AllowedSurfaces)
		valid = append(valid, entry)
	}
	return valid, nil
}

func validateConfiguredServiceAccount(entry ConfiguredServiceAccount) error {
	if n := utf8.RuneCountInString(entry.Name); n == 0 || n > auth.MaxServiceAccountNameLength {
		return fmt.Errorf("%w: it must have 1 to %d characters", auth.ErrInvalidServiceAccountName, auth.MaxServiceAccountNameLength)
	}
	if utf8.RuneCountInString(entry.Description) > auth.MaxServiceAccountDescriptionLength {
		return fmt.Errorf("%w: it must have at most %d characters",
			auth.ErrInvalidServiceAccountDescription, auth.MaxServiceAccountDescriptionLength)
	}
	if !entry.Role.Valid() {
		return fmt.Errorf("%w %q", auth.ErrInvalidRole, entry.Role)
	}
	if len(entry.AllowedSurfaces) == 0 {
		return errors.New("allowed surfaces are required")
	}
	if err := validateAPIKeySurfaces(entry.AllowedSurfaces); err != nil {
		return err
	}
	secret, ok := strings.CutPrefix(entry.Key, apiKeyPrefix)
	if !ok || len(secret) < minConfiguredKeySecretLength || len(entry.Key) > maxConfiguredKeyLength ||
		strings.ContainsFunc(secret, func(r rune) bool { return !isConfiguredKeyChar(r) }) {
		return fmt.Errorf("the API key must be %q followed by %d or more of A-Z, a-z, 0-9, '-', and '_', "+
			"with at most %d characters in all", apiKeyPrefix, minConfiguredKeySecretLength, maxConfiguredKeyLength)
	}
	return nil
}

// isConfiguredKeyChar reports whether r may follow the prefix of a configured
// key: the characters of hexadecimal, base58, and URL-safe base64 without
// padding.
func isConfiguredKeyChar(r rune) bool {
	return 'A' <= r && r <= 'Z' || 'a' <= r && r <= 'z' || '0' <= r && r <= '9' || r == '-' || r == '_'
}

func isManagedByConfig(account *auth.ServiceAccount) bool {
	return account.ManagedBy == auth.ServiceAccountManagedByConfig
}

// deleteUnconfiguredServiceAccounts deletes, with its keys, each managed
// account that no entry names. It runs before the entries apply, so a name or
// key that moved to another entry is free again.
func (s *Service) deleteUnconfiguredServiceAccounts(
	ctx context.Context, entries []ConfiguredServiceAccount, held func() error,
) error {
	accounts, err := s.serviceAccountStore.List(ctx)
	if err != nil {
		return fmt.Errorf("read the service accounts: %w", err)
	}
	for _, account := range accounts {
		if !isManagedByConfig(account) || slices.ContainsFunc(entries, func(entry ConfiguredServiceAccount) bool {
			return strings.EqualFold(entry.Name, account.Name)
		}) {
			continue
		}
		if err := held(); err != nil {
			return err
		}
		if err := s.serviceAccountStore.Delete(ctx, account.ID, s.deleteServiceAccountKeys); err != nil &&
			!errors.Is(err, auth.ErrServiceAccountNotFound) {
			return fmt.Errorf("delete service account %q, which the configuration no longer declares: %w", account.Name, err)
		}
		slog.Info("Deleted the service account that the configuration no longer declares", "serviceAccount", account.Name)
	}
	return nil
}

// applyConfiguredServiceAccount creates or changes the managed account of
// entry. The caller holds the lock whose lease held checks.
func (s *Service) applyConfiguredServiceAccount(
	ctx context.Context, entry ConfiguredServiceAccount, held func() error,
) error {
	// Each entry reads anew, since the entries before it changed accounts
	// and keys.
	accounts, err := s.serviceAccountStore.List(ctx)
	if err != nil {
		return fmt.Errorf("read the service accounts: %w", err)
	}
	keys, err := s.apiKeyStore.List(ctx)
	if err != nil {
		return fmt.Errorf("read the API keys: %w", err)
	}
	var account *auth.ServiceAccount
	if i := slices.IndexFunc(accounts, func(account *auth.ServiceAccount) bool {
		return strings.EqualFold(account.Name, entry.Name)
	}); i >= 0 {
		if account = accounts[i]; !isManagedByConfig(account) {
			return errors.New("a service account with this name exists that the configuration does not manage; " +
				"rename or delete it, or rename the entry")
		}
	}

	// current is the account's key that is entry.Key; others are its other
	// keys, which go.
	digest := apiKeyDigest(entry.Key)
	var current *auth.APIKey
	var others []*auth.APIKey
	for _, key := range keys {
		normalized := auth.NormalizeAPIKeyMetadata(key)
		own := account != nil && normalized.AttributionClass == auth.APIKeyAttributionServiceAccount &&
			normalized.ServiceAccountID == account.ID
		isEntryKey := key.KeyDigest == digest || matchesLegacyAPIKey(key, entry.Key)
		switch {
		case own && isEntryKey:
			current = key
		case own:
			others = append(others, key)
		case isEntryKey:
			return fmt.Errorf("the API key is already stored as API key %q; use a new key", key.Name)
		case key.Name == entry.Name:
			return fmt.Errorf("an API key named %q already exists; rename that key or the entry", key.Name)
		}
	}

	if account == nil {
		return s.createConfiguredServiceAccount(ctx, entry, held)
	}
	if account, err = s.updateConfiguredServiceAccount(ctx, account, entry, held); err != nil {
		return err
	}
	for _, key := range others {
		if err := held(); err != nil {
			return err
		}
		if err := s.apiKeyStore.Delete(ctx, key.ID); err != nil && !errors.Is(err, auth.ErrAPIKeyNotFound) {
			return fmt.Errorf("delete API key %q: %w", key.Name, err)
		}
		slog.Info("Deleted an API key that the configuration does not declare",
			"serviceAccount", account.Name, "key", key.Name)
	}
	if current == nil {
		if err := s.addConfiguredKey(ctx, account, entry, held); err != nil {
			return err
		}
		slog.Info("Stored the configured API key of the service account", "serviceAccount", account.Name)
		return nil
	}
	return s.updateConfiguredKey(ctx, account, current, entry, held)
}

// createConfiguredServiceAccount creates the managed account of entry with
// entry.Key as its key. A failed key removes the account.
func (s *Service) createConfiguredServiceAccount(
	ctx context.Context, entry ConfiguredServiceAccount, held func() error,
) error {
	if err := held(); err != nil {
		return err
	}
	now := time.Now().UTC()
	account := &auth.ServiceAccount{
		ID:              uuid.NewString(),
		Name:            entry.Name,
		Description:     entry.Description,
		Role:            entry.Role,
		WorkspaceAccess: auth.AllWorkspaceAccess(),
		ManagedBy:       auth.ServiceAccountManagedByConfig,
		CreatedAt:       now,
		CreatedBy:       configCreator,
		UpdatedAt:       now,
	}
	if err := s.serviceAccountStore.Create(ctx, account); err != nil {
		return err
	}
	if err := s.addConfiguredKey(ctx, account, entry, held); err != nil {
		return s.undoCreate(ctx, err, nil, account)
	}
	slog.Info("Created the service account that the configuration declares", "serviceAccount", account.Name)
	return nil
}

// updateConfiguredServiceAccount gives account the name, description, and
// access of entry, and copies them to its keys. It returns the account as
// stored.
func (s *Service) updateConfiguredServiceAccount(
	ctx context.Context, account *auth.ServiceAccount, entry ConfiguredServiceAccount, held func() error,
) (*auth.ServiceAccount, error) {
	configure := func(account *auth.ServiceAccount) {
		account.Name = entry.Name
		account.Description = entry.Description
		account.Role = entry.Role
		account.WorkspaceAccess = auth.AllWorkspaceAccess()
		account.NamespaceGrants = nil
	}
	configured := cloneServiceAccount(account)
	configure(&configured)
	if sameServiceAccount(account, &configured) {
		return account, nil
	}
	if err := held(); err != nil {
		return nil, err
	}
	updated, err := s.serviceAccountStore.Modify(ctx, account.ID, func(stored *auth.ServiceAccount) error {
		configure(stored)
		stored.UpdatedAt = time.Now().UTC()
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.copyServiceAccount(ctx, updated)
	slog.Info("Changed the service account to match the configuration", "serviceAccount", updated.Name)
	return updated, nil
}

// addConfiguredKey stores entry.Key as a key of account.
func (s *Service) addConfiguredKey(
	ctx context.Context, account *auth.ServiceAccount, entry ConfiguredServiceAccount, held func() error,
) error {
	_, err := s.createServiceAccountKey(ctx, account.ID, CreateServiceAccountKeyInput{
		Name:            entry.Name,
		AllowedSurfaces: entry.AllowedSurfaces,
		// The key is written under the account's own lock, so the lease is
		// checked again there.
		Check: func(context.Context, *auth.ServiceAccount) error { return held() },
	}, configCreator, func(bcryptCost int) (*apiKeyParts, error) {
		return hashAPIKey(entry.Key, bcryptCost)
	})
	return err
}

// updateConfiguredKey gives key, which is entry.Key, the name and surfaces of
// entry, and no expiry.
func (s *Service) updateConfiguredKey(
	ctx context.Context, account *auth.ServiceAccount, key *auth.APIKey, entry ConfiguredServiceAccount, held func() error,
) error {
	if key.Name == entry.Name && sameSurfaces(key.AllowedSurfaces, entry.AllowedSurfaces) && key.ExpiresAt == nil {
		return nil
	}
	if err := held(); err != nil {
		return err
	}
	key.Name = entry.Name
	key.AllowedSurfaces = auth.CloneAPIKeySurfaces(entry.AllowedSurfaces)
	key.ExpiresAt = nil
	key.UpdatedAt = time.Now().UTC()
	applyServiceAccount(key, account)
	if err := s.apiKeyStore.Update(ctx, key); err != nil {
		return fmt.Errorf("update API key %q: %w", key.Name, err)
	}
	slog.Info("Changed the API key to match the configuration", "serviceAccount", account.Name)
	return nil
}

// sameSurfaces reports whether a and b allow the same surfaces, in any order.
func sameSurfaces(a, b []auth.APIKeySurface) bool {
	a, b = auth.CloneAPIKeySurfaces(a), auth.CloneAPIKeySurfaces(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
