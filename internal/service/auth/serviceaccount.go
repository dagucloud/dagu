// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/google/uuid"
)

// SyncServiceAccounts gives an account to each service-account key whose
// account does not exist, with the key's subject ID and access, oldest key
// first. A key whose access is invalid gets none, is logged, and fails as an
// unknown key. It then rewrites each key's copy of its account's access and
// name where the copy differs. It must run before the first key is checked,
// and returns an error when the accounts or the copies cannot be stored.
func (s *Service) SyncServiceAccounts(ctx context.Context) error {
	stored, err := s.apiKeyStore.List(ctx)
	if err != nil {
		return fmt.Errorf("read the API keys: %w", err)
	}
	// The oldest key keeps a name that several keys share.
	slices.SortFunc(stored, func(a, b *auth.APIKey) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	var keys []*auth.APIKey
	for _, key := range stored {
		if key = auth.NormalizeAPIKeyMetadata(key); key.AttributionClass == auth.APIKeyAttributionServiceAccount {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	accounts, err := s.serviceAccountsByID(ctx)
	if err != nil {
		return err
	}
	var missing []*auth.ServiceAccount
	for _, key := range keys {
		if _, ok := accounts[key.ServiceAccountID]; ok {
			continue
		}
		if err := auth.ValidateAccess(key.Role, key.WorkspaceAccess, key.NamespaceGrants); err != nil {
			slog.Error("API key has invalid access and gets no service account, so it fails as an unknown key",
				"key", key.Name, "keyID", key.ID, "error", err)
			continue
		}
		missing = append(missing, serviceAccountForKey(key, key.ServiceAccountID))
	}
	if len(missing) > 0 {
		if err := s.serviceAccountStore.CreateMissing(ctx, missing); err != nil {
			return fmt.Errorf("store the service accounts of API keys: %w", err)
		}
		// Another process may have stored some of them under other names.
		if accounts, err = s.serviceAccountsByID(ctx); err != nil {
			return err
		}
	}
	for _, key := range keys {
		account, ok := accounts[key.ServiceAccountID]
		if !ok || copiesServiceAccount(key, account) {
			continue
		}
		if err := s.apiKeyStore.CopyServiceAccount(ctx, key.ID, account); err != nil && !errors.Is(err, auth.ErrAPIKeyNotFound) {
			return fmt.Errorf("copy the service account of API key %s: %w", key.Name, err)
		}
	}
	return nil
}

// ServiceAccountWithKeys is a service account and its keys, oldest first.
// Each key has the account's access and name.
type ServiceAccountWithKeys struct {
	Account *auth.ServiceAccount
	Keys    []*auth.APIKey
}

// ListServiceAccounts returns every service account with its keys, by name
// ignoring case.
func (s *Service) ListServiceAccounts(ctx context.Context) ([]*ServiceAccountWithKeys, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}
	accounts, err := s.serviceAccountStore.List(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := s.keysByServiceAccount(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*ServiceAccountWithKeys, 0, len(accounts))
	for _, account := range accounts {
		out = append(out, withKeys(account, keys[account.ID]))
	}
	slices.SortFunc(out, func(a, b *ServiceAccountWithKeys) int {
		return cmp.Or(
			strings.Compare(strings.ToLower(a.Account.Name), strings.ToLower(b.Account.Name)),
			strings.Compare(a.Account.ID, b.Account.ID),
		)
	})
	return out, nil
}

// GetServiceAccount returns the service account with the given ID, without
// reading its keys. Returns auth.ErrServiceAccountNotFound if the account
// does not exist.
func (s *Service) GetServiceAccount(ctx context.Context, id string) (*auth.ServiceAccount, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}
	return s.serviceAccountStore.GetByID(ctx, id)
}

// ServiceAccountKeys returns account with its keys.
func (s *Service) ServiceAccountKeys(ctx context.Context, account *auth.ServiceAccount) (*ServiceAccountWithKeys, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}
	keys, err := s.keysByServiceAccount(ctx)
	if err != nil {
		return nil, err
	}
	return withKeys(account, keys[account.ID]), nil
}

// CreateServiceAccountInput contains the input for creating a service account.
type CreateServiceAccountInput struct {
	Name            string
	Description     string
	Role            auth.Role
	WorkspaceAccess *auth.WorkspaceAccess
	// NamespaceGrants give roles in single namespaces. With them, workspace
	// access limited to no workspace leaves the account no server-wide role.
	NamespaceGrants []auth.NamespaceGrant
	// Admit, when set, runs once the account is stored. An error from it
	// removes the account, and is returned.
	Admit func(ctx context.Context) error
}

// CreateServiceAccount creates an enabled service account with no keys.
// Returns auth.ErrServiceAccountNameTaken if another account has the name,
// ignoring case.
func (s *Service) CreateServiceAccount(
	ctx context.Context, input CreateServiceAccountInput, creatorID string,
) (*auth.ServiceAccount, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}
	if creatorID == "" {
		return nil, ErrInvalidCreatorID
	}
	now := time.Now().UTC()
	account := &auth.ServiceAccount{
		ID:              uuid.NewString(),
		Name:            input.Name,
		Description:     input.Description,
		Role:            input.Role,
		WorkspaceAccess: auth.CloneWorkspaceAccess(input.WorkspaceAccess),
		NamespaceGrants: slices.Clone(input.NamespaceGrants),
		CreatedAt:       now,
		CreatedBy:       creatorID,
		UpdatedAt:       now,
	}
	if err := s.serviceAccountStore.Create(ctx, account); err != nil {
		return nil, err
	}
	if input.Admit != nil {
		if err := input.Admit(ctx); err != nil {
			return nil, s.undoCreate(ctx, err, nil, account)
		}
	}
	return account, nil
}

// UpdateServiceAccountInput contains the input for updating a service
// account. Nil fields stay as they are.
type UpdateServiceAccountInput struct {
	Name            *string
	Description     *string
	Role            *auth.Role
	WorkspaceAccess *auth.WorkspaceAccess
	// NamespaceGrants, when non-nil, replaces the account's namespace grants.
	NamespaceGrants *[]auth.NamespaceGrant
	Disabled        *bool
	// Check, when set, is given the account as stored and as it would be
	// stored, and an error from it refuses the change. It may run more than
	// once; the last run decides.
	Check func(before, after *auth.ServiceAccount) error
}

// UpdateServiceAccount changes the service account with the given ID,
// applying input to the account as stored when the change is written. A
// new name or access applies to the next request with any of its keys.
// Returns auth.ErrServiceAccountNotFound if the account does not exist,
// auth.ErrServiceAccountNameTaken if another account has the new name, and
// auth.ErrServiceAccountManaged for a change to a managed account other
// than disabling or enabling it.
func (s *Service) UpdateServiceAccount(
	ctx context.Context, id string, input UpdateServiceAccountInput,
) (*auth.ServiceAccount, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}
	// The account is written first: it decides what its keys may do, and
	// each key keeps a copy of its access and name for older releases.
	account, err := s.serviceAccountStore.Modify(ctx, id, func(account *auth.ServiceAccount) error {
		before := cloneServiceAccount(account)
		if input.Name != nil {
			account.Name = *input.Name
		}
		if input.Description != nil {
			account.Description = *input.Description
		}
		if input.Role != nil {
			account.Role = *input.Role
		}
		if input.WorkspaceAccess != nil {
			account.WorkspaceAccess = auth.CloneWorkspaceAccess(input.WorkspaceAccess)
		}
		if input.NamespaceGrants != nil {
			account.NamespaceGrants = slices.Clone(*input.NamespaceGrants)
		}
		if input.Disabled != nil {
			account.Disabled = *input.Disabled
		}
		account.UpdatedAt = time.Now().UTC()
		if input.Check != nil {
			if err := input.Check(&before, account); err != nil {
				return err
			}
		}
		return refuseManagedChange(&before, account)
	})
	if err != nil {
		return nil, err
	}
	if input.Name == nil && input.Role == nil && input.WorkspaceAccess == nil && input.NamespaceGrants == nil {
		return account, nil
	}
	// The account write is the change: the copies only serve older releases,
	// and each start rewrites a copy that differs. They are written even
	// when the request goes away, and a copy that fails does not fail the
	// change.
	s.copyServiceAccount(context.WithoutCancel(ctx), account)
	return account, nil
}

// DeleteServiceAccount deletes the service account with the given ID and its
// keys. A delete stopped part way can be repeated. Returns
// auth.ErrServiceAccountNotFound if the account does not exist, and
// auth.ErrServiceAccountManaged if it is managed.
func (s *Service) DeleteServiceAccount(ctx context.Context, id string) error {
	if s.apiKeyStore == nil {
		return ErrAPIKeyNotConfigured
	}
	account, err := s.serviceAccountStore.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if isManagedByConfig(account) {
		return auth.ErrServiceAccountManaged
	}
	// The keys go first. A start gives a key whose account is missing a new
	// account, so the account is deleted only once no key names it.
	return s.serviceAccountStore.Delete(ctx, id, s.deleteServiceAccountKeys)
}

// deleteServiceAccountKeys deletes the keys of the account with the given
// ID. A key already gone is skipped.
func (s *Service) deleteServiceAccountKeys(ctx context.Context, id string) error {
	keys, err := s.keysByServiceAccount(ctx)
	if err != nil {
		return err
	}
	for _, key := range keys[id] {
		if err := s.apiKeyStore.Delete(ctx, key.ID); err != nil && !errors.Is(err, auth.ErrAPIKeyNotFound) {
			return fmt.Errorf("delete API key %s: %w", key.Name, err)
		}
	}
	return nil
}

// CreateServiceAccountKeyInput contains the input for creating a key of a
// service account.
type CreateServiceAccountKeyInput struct {
	Name            string
	Description     string
	AllowedSurfaces []auth.APIKeySurface
	// ExpiresAt, when set, is the time from which the key fails. It must be
	// in the future.
	ExpiresAt *time.Time
	// Check, when set, is given the account as stored once its key count is
	// checked, and an error from it refuses the create.
	Check func(ctx context.Context, account *auth.ServiceAccount) error
}

// CreateServiceAccountKey creates a key of the service account with the
// given ID. The key runs as the account. Returns
// auth.ErrServiceAccountNotFound if the account does not exist,
// auth.ErrServiceAccountKeyLimit if it holds auth.MaxServiceAccountKeys keys,
// and auth.ErrServiceAccountManaged if it is managed.
func (s *Service) CreateServiceAccountKey(
	ctx context.Context, accountID string, input CreateServiceAccountKeyInput, creatorID string,
) (*CreateAPIKeyResult, error) {
	check := input.Check
	input.Check = func(ctx context.Context, account *auth.ServiceAccount) error {
		if check != nil {
			if err := check(ctx, account); err != nil {
				return err
			}
		}
		if isManagedByConfig(account) {
			return auth.ErrServiceAccountManaged
		}
		return nil
	}
	return s.createServiceAccountKey(ctx, accountID, input, creatorID, generateAPIKey)
}

// createServiceAccountKey is CreateServiceAccountKey with the secret that
// newKey returns for the bcrypt cost.
func (s *Service) createServiceAccountKey(
	ctx context.Context, accountID string, input CreateServiceAccountKeyInput, creatorID string,
	newKey func(bcryptCost int) (*apiKeyParts, error),
) (*CreateAPIKeyResult, error) {
	if s.apiKeyStore == nil {
		return nil, ErrAPIKeyNotConfigured
	}
	if input.Name == "" {
		return nil, auth.ErrInvalidAPIKeyName
	}
	if creatorID == "" {
		return nil, ErrInvalidCreatorID
	}
	if err := validateAPIKeySurfaces(input.AllowedSurfaces); err != nil {
		return nil, err
	}
	expiresAt, err := s.newKeyExpiry(input.ExpiresAt)
	if err != nil {
		return nil, err
	}
	// The secret is hashed before the account is held, so a slow hash does
	// not hold back other writes of the account.
	keyParts, err := newKey(s.config.BcryptCost)
	if err != nil {
		return nil, fmt.Errorf("failed to generate API key: %w", err)
	}
	var apiKey *auth.APIKey
	err = s.serviceAccountStore.AddKey(ctx, accountID, func(
		ctx context.Context, account *auth.ServiceAccount, held func() error,
	) error {
		keys, err := s.keysByServiceAccount(ctx)
		if err != nil {
			return err
		}
		if len(keys[account.ID]) >= auth.MaxServiceAccountKeys {
			return auth.ErrServiceAccountKeyLimit
		}
		if input.Check != nil {
			if err := input.Check(ctx, account); err != nil {
				return err
			}
		}
		key, err := auth.NewAPIKey(input.Name, input.Description, account.Role, keyParts.keyHash, keyParts.keyPrefix, creatorID)
		if err != nil {
			return err
		}
		key.KeyDigest = keyParts.keyDigest
		key.ExpiresAt = expiresAt
		key.AllowedSurfaces = auth.CloneAPIKeySurfaces(input.AllowedSurfaces)
		key.ServiceAccountID = account.ID
		// The key keeps a copy of the account's access for older releases.
		applyServiceAccount(key, account)
		// A request that went away would never receive the secret.
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		// A failed write may still have stored the key, so the key is
		// removed on any failure from here on.
		apiKey = key
		return s.apiKeyStore.Create(ctx, key)
	})
	if err != nil {
		if apiKey != nil {
			return nil, s.undoCreate(ctx, err, apiKey, nil)
		}
		return nil, err
	}
	return &CreateAPIKeyResult{APIKey: apiKey, FullKey: keyParts.fullKey}, nil
}

// copyServiceAccount rewrites the copy of account's access and name on each
// of its keys whose copy differs. It logs a copy it cannot write and goes on
// with the other keys.
func (s *Service) copyServiceAccount(ctx context.Context, account *auth.ServiceAccount) {
	keys, err := s.keysByServiceAccount(ctx)
	if err != nil {
		slog.Error("failed to read the keys of a changed service account; the next start copies its access to them",
			"serviceAccountID", account.ID, "error", err)
		return
	}
	for _, key := range keys[account.ID] {
		if copiesServiceAccount(key, account) {
			continue
		}
		if err := s.apiKeyStore.CopyServiceAccount(ctx, key.ID, account); err != nil && !errors.Is(err, auth.ErrAPIKeyNotFound) {
			slog.Error("failed to copy a changed service account to its API key; the next start copies it",
				"serviceAccountID", account.ID, "keyID", key.ID, "error", err)
		}
	}
}

// keysByServiceAccount reads the keys once and returns the service-account
// keys by account ID, oldest first, as stored.
func (s *Service) keysByServiceAccount(ctx context.Context) (map[string][]*auth.APIKey, error) {
	stored, err := s.apiKeyStore.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the API keys: %w", err)
	}
	byAccount := make(map[string][]*auth.APIKey)
	for _, key := range stored {
		if key = auth.NormalizeAPIKeyMetadata(key); key.AttributionClass == auth.APIKeyAttributionServiceAccount {
			byAccount[key.ServiceAccountID] = append(byAccount[key.ServiceAccountID], key)
		}
	}
	for _, keys := range byAccount {
		slices.SortFunc(keys, func(a, b *auth.APIKey) int {
			return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
		})
	}
	return byAccount, nil
}

// withKeys returns account with keys, giving each key the account's access
// and name.
func withKeys(account *auth.ServiceAccount, keys []*auth.APIKey) *ServiceAccountWithKeys {
	for _, key := range keys {
		applyServiceAccount(key, account)
	}
	return &ServiceAccountWithKeys{Account: account, Keys: keys}
}

// undoCreate removes what a refused create stored, key and then account
// when set, and returns cause. The removal runs even when the request went
// away, so nothing stays behind. When the removal fails, what it left is
// logged and the error returned is the removal's, which does not wrap cause:
// the caller must not read it as a plain refusal.
func (s *Service) undoCreate(ctx context.Context, cause error, key *auth.APIKey, account *auth.ServiceAccount) error {
	ctx = context.WithoutCancel(ctx)
	err := func() error {
		if key != nil {
			if err := s.apiKeyStore.Delete(ctx, key.ID); err != nil && !errors.Is(err, auth.ErrAPIKeyNotFound) {
				return err
			}
		}
		if account != nil {
			// A key another process added to the new account goes with it.
			if err := s.serviceAccountStore.Delete(ctx, account.ID, s.deleteServiceAccountKeys); err != nil &&
				!errors.Is(err, auth.ErrServiceAccountNotFound) {
				return err
			}
		}
		return nil
	}()
	if err == nil {
		return cause
	}
	var keyID, accountID string
	if key != nil {
		keyID = key.ID
	}
	if account != nil {
		accountID = account.ID
	}
	slog.Error("failed to remove what a refused create stored; delete the service account to remove it",
		"serviceAccountID", accountID, "keyID", keyID, "refusal", cause.Error(), "error", err)
	return fmt.Errorf("remove what a refused create stored: %w", err)
}

func (s *Service) serviceAccountsByID(ctx context.Context) (map[string]*auth.ServiceAccount, error) {
	list, err := s.serviceAccountStore.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the service accounts: %w", err)
	}
	byID := make(map[string]*auth.ServiceAccount, len(list))
	for _, account := range list {
		byID[account.ID] = account
	}
	return byID, nil
}

// updateServiceAccount gives account the role, workspace access, and namespace
// grants that input sets and, when input sets a service account name that is
// not the account's, a name by the naming rule. A taken name gets a number,
// since /api-keys never refuses a request for a name. Only those fields are
// written, over the account as stored, so a change another process made to
// any other field, such as a disable or a demotion, stays. input.Check, when
// set, is given the account as stored and as it would be stored. account is
// set to the stored result, and the account as stored just before the write
// is returned.
func (s *Service) updateServiceAccount(
	ctx context.Context, account *auth.ServiceAccount, key *auth.APIKey, input UpdateAPIKeyInput,
) (auth.ServiceAccount, error) {
	base := ""
	if name := input.ServiceAccountName; name != nil && *name != account.Name {
		base = serviceAccountName(*name, key.Name, key.ID)
	}
	var before auth.ServiceAccount
	for n := 1; ; n++ {
		stored, err := s.serviceAccountStore.Modify(ctx, account.ID, func(stored *auth.ServiceAccount) error {
			before = cloneServiceAccount(stored)
			if input.Role != nil {
				stored.Role = *input.Role
			}
			if input.WorkspaceAccess != nil {
				stored.WorkspaceAccess = auth.CloneWorkspaceAccess(input.WorkspaceAccess)
			}
			if input.NamespaceGrants != nil {
				stored.NamespaceGrants = slices.Clone(*input.NamespaceGrants)
			}
			stored.UpdatedAt = key.UpdatedAt
			if base != "" {
				stored.Name = auth.NumberedServiceAccountName(base, n)
			}
			if input.Check != nil {
				return input.Check(&before, stored)
			}
			return nil
		})
		if base != "" && errors.Is(err, auth.ErrServiceAccountNameTaken) {
			continue
		}
		if err != nil {
			return auth.ServiceAccount{}, err
		}
		*account = *stored
		return before, nil
	}
}

// restoreServiceAccount gives the stored account the access and name of
// previous, keeping its other fields as stored, if it is still written, the
// account this request stored. A later write is left as it is, and logged.
func (s *Service) restoreServiceAccount(ctx context.Context, previous, written *auth.ServiceAccount) error {
	_, err := s.serviceAccountStore.Modify(ctx, previous.ID, func(stored *auth.ServiceAccount) error {
		if !sameServiceAccount(stored, written) {
			return errServiceAccountChanged
		}
		stored.Name = previous.Name
		stored.Role = previous.Role
		stored.WorkspaceAccess = auth.CloneWorkspaceAccess(previous.WorkspaceAccess)
		stored.NamespaceGrants = slices.Clone(previous.NamespaceGrants)
		stored.UpdatedAt = previous.UpdatedAt
		return nil
	})
	if errors.Is(err, errServiceAccountChanged) {
		slog.Warn("a refused API key change left its service account, which another write changed since",
			"serviceAccountID", previous.ID)
		return nil
	}
	return err
}

// refuseSharedAccountChange returns check, which may be nil, extended to
// refuse a change to the access or name of an account that holds more than
// one key with auth.ErrServiceAccountHasOtherKeys. Resending a current value
// is no change. The keys are counted on each run: a key added since the
// account was read changes the account, so the change runs the check again.
func (s *Service) refuseSharedAccountChange(
	ctx context.Context, check func(before, after *auth.ServiceAccount) error,
) func(before, after *auth.ServiceAccount) error {
	return func(before, after *auth.ServiceAccount) error {
		if check != nil {
			if err := check(before, after); err != nil {
				return err
			}
		}
		if before.Name == after.Name && before.Role == after.Role &&
			auth.WorkspaceAccessEqual(before.WorkspaceAccess, after.WorkspaceAccess) &&
			auth.NamespaceGrantsEqual(before.NamespaceGrants, after.NamespaceGrants) {
			return nil
		}
		keys, err := s.keysByServiceAccount(ctx)
		if err != nil {
			return err
		}
		if len(keys[before.ID]) > 1 {
			return auth.ErrServiceAccountHasOtherKeys
		}
		return nil
	}
}

// errServiceAccountChanged stops a restore of an account that another write
// changed.
var errServiceAccountChanged = errors.New("service account changed")

// sameServiceAccount reports whether a and b hold the same fields. UpdatedAt
// is left out, since adding a key sets it without changing the account.
func sameServiceAccount(a, b *auth.ServiceAccount) bool {
	return a.Name == b.Name && a.Description == b.Description && a.Role == b.Role &&
		auth.WorkspaceAccessEqual(a.WorkspaceAccess, b.WorkspaceAccess) &&
		slices.Equal(a.NamespaceGrants, b.NamespaceGrants) &&
		a.Disabled == b.Disabled
}

// refuseManagedChange returns auth.ErrServiceAccountManaged when the
// configuration manages before and after changes more of it than whether it
// is disabled.
func refuseManagedChange(before, after *auth.ServiceAccount) error {
	if !isManagedByConfig(before) {
		return nil
	}
	toggled := cloneServiceAccount(before)
	toggled.Disabled = after.Disabled
	if !sameServiceAccount(&toggled, after) {
		return auth.ErrServiceAccountManaged
	}
	return nil
}

// cloneServiceAccount returns a copy of account that shares no slice or
// pointer with it.
func cloneServiceAccount(account *auth.ServiceAccount) auth.ServiceAccount {
	clone := *account
	clone.WorkspaceAccess = auth.CloneWorkspaceAccess(account.WorkspaceAccess)
	clone.NamespaceGrants = slices.Clone(account.NamespaceGrants)
	return clone
}

// serviceAccountForKey returns the account with ID id that key is given:
// named from the key, with the key's access, made when and by whom the key
// was.
func serviceAccountForKey(key *auth.APIKey, id string) *auth.ServiceAccount {
	return &auth.ServiceAccount{
		ID:              id,
		Name:            serviceAccountName(key.ServiceAccountName, key.Name, key.ID),
		Role:            key.Role,
		WorkspaceAccess: auth.CloneWorkspaceAccess(key.WorkspaceAccess),
		NamespaceGrants: slices.Clone(key.NamespaceGrants),
		CreatedAt:       key.CreatedAt,
		CreatedBy:       key.CreatedBy,
		UpdatedAt:       key.UpdatedAt,
	}
}

// serviceAccountName returns the first of names that is not blank, cut to
// the longest account name.
func serviceAccountName(names ...string) string {
	for _, name := range names {
		if strings.TrimSpace(name) != "" {
			return auth.NumberedServiceAccountName(name, 1)
		}
	}
	return ""
}

// applyServiceAccount gives key the access and name of its account, which
// decide what a service-account key may do. The key's own fields keep a
// copy for older releases.
func applyServiceAccount(key *auth.APIKey, account *auth.ServiceAccount) {
	key.Role = account.Role
	key.WorkspaceAccess = auth.CloneWorkspaceAccess(account.WorkspaceAccess)
	key.NamespaceGrants = slices.Clone(account.NamespaceGrants)
	key.ServiceAccountName = account.Name
	key.ServiceAccountManagedBy = account.ManagedBy
}

// copiesServiceAccount reports whether key holds its account's access and
// name.
func copiesServiceAccount(key *auth.APIKey, account *auth.ServiceAccount) bool {
	return key.Role == account.Role &&
		auth.WorkspaceAccessEqual(key.WorkspaceAccess, account.WorkspaceAccess) &&
		slices.Equal(key.NamespaceGrants, account.NamespaceGrants) &&
		key.ServiceAccountName == account.Name
}
