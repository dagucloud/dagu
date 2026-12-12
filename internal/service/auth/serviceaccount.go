// Copyright (C) 2026 Yota Hamada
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

	"github.com/dagucloud/dagu/v2/internal/auth"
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
		if err := auth.ValidateAccess(key.Role, key.WorkspaceAccess, key.ProjectGrants); err != nil {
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

// updateServiceAccount gives account the access of key and, when name is
// set and is not the account's name, a name by the naming rule. A taken name
// gets a number, since /api-keys never refuses a request for a name.
func (s *Service) updateServiceAccount(ctx context.Context, account *auth.ServiceAccount, key *auth.APIKey, name *string) error {
	account.Role = key.Role
	account.WorkspaceAccess = auth.CloneWorkspaceAccess(key.WorkspaceAccess)
	account.ProjectGrants = slices.Clone(key.ProjectGrants)
	account.UpdatedAt = key.UpdatedAt
	if name == nil || *name == account.Name {
		return s.serviceAccountStore.Update(ctx, account)
	}
	base := serviceAccountName(*name, key.Name, key.ID)
	for n := 1; ; n++ {
		account.Name = auth.NumberedServiceAccountName(base, n)
		if err := s.serviceAccountStore.Update(ctx, account); !errors.Is(err, auth.ErrServiceAccountNameTaken) {
			return err
		}
	}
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
		ProjectGrants:   slices.Clone(key.ProjectGrants),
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
	key.ProjectGrants = slices.Clone(account.ProjectGrants)
	key.ServiceAccountName = account.Name
}

// copiesServiceAccount reports whether key holds its account's access and
// name.
func copiesServiceAccount(key *auth.APIKey, account *auth.ServiceAccount) bool {
	return key.Role == account.Role &&
		auth.WorkspaceAccessEqual(key.WorkspaceAccess, account.WorkspaceAccess) &&
		slices.Equal(key.ProjectGrants, account.ProjectGrants) &&
		key.ServiceAccountName == account.Name
}
