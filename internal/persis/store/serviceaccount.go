// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

var _ auth.ServiceAccountStore = (*ServiceAccountStore)(nil)

const maxServiceAccountNameLength = 64

// ServiceAccountStore implements [auth.ServiceAccountStore]. Names stay
// unique across every process that opens the same collection and lock.
type ServiceAccountStore struct {
	col persis.Collection
	// lock is held by every write of an account: Create, Update, Delete, and
	// RemoveProjectGrants. Under it, a write that sets a name checks it
	// against every stored account, and RemoveProjectGrants holds it from
	// reading an account to deleting it, so that no write changes the
	// account between the decision and the delete.
	lock persis.Lock
}

// NewServiceAccountStore creates a ServiceAccountStore backed by col. lock
// must be the lock of col that every process opening col shares.
func NewServiceAccountStore(col persis.Collection, lock persis.Lock) *ServiceAccountStore {
	return &ServiceAccountStore{col: col, lock: lock}
}

// Create stores a new service account.
// Returns [auth.ErrServiceAccountIDTaken] if an account with the same ID
// exists, checked first, and [auth.ErrServiceAccountNameTaken] if an account
// with the same name exists, ignoring case.
func (s *ServiceAccountStore) Create(ctx context.Context, account *auth.ServiceAccount) error {
	if account.ID == "" {
		return errors.New("service account store: ID is required")
	}
	if err := validateServiceAccount(account); err != nil {
		return err
	}
	data, err := persis.Encode(account)
	if err != nil {
		return err
	}
	return s.lock.Do(ctx, func(held func() error) error {
		_, err := s.col.Get(ctx, account.ID)
		switch {
		case err == nil:
			return auth.ErrServiceAccountIDTaken
		case !errors.Is(err, persis.ErrNotFound):
			return err
		}
		if err := s.checkNameFree(ctx, account.ID, account.Name); err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		err = s.col.Create(ctx, &persis.Record{
			ID:        account.ID,
			Data:      data,
			CreatedAt: account.CreatedAt,
			UpdatedAt: account.UpdatedAt,
		})
		if errors.Is(err, persis.ErrConflict) {
			return auth.ErrServiceAccountIDTaken
		}
		return err
	})
}

// GetByID retrieves a service account by its ID.
// Returns [auth.ErrServiceAccountNotFound] if the account does not exist.
func (s *ServiceAccountStore) GetByID(ctx context.Context, id string) (*auth.ServiceAccount, error) {
	rec, err := s.get(ctx, id)
	if err != nil {
		return nil, err
	}
	return serviceAccountFromRecord(rec)
}

// List returns all service accounts in the store.
func (s *ServiceAccountStore) List(ctx context.Context) ([]*auth.ServiceAccount, error) {
	recs, err := listAll(ctx, s.col, persis.ListQuery{})
	if err != nil {
		return nil, err
	}
	out := make([]*auth.ServiceAccount, 0, len(recs))
	for _, rec := range recs {
		account, err := serviceAccountFromRecord(rec)
		if err != nil {
			continue
		}
		out = append(out, account)
	}
	return out, nil
}

// Update replaces an existing service account.
// Returns [auth.ErrServiceAccountNotFound] if the account does not exist, and
// [auth.ErrServiceAccountNameTaken] if another account has the new name,
// ignoring case.
func (s *ServiceAccountStore) Update(ctx context.Context, account *auth.ServiceAccount) error {
	if err := validateServiceAccount(account); err != nil {
		return err
	}
	data, err := persis.Encode(account)
	if err != nil {
		return err
	}
	// A write or delete by another process since the read conflicts, and
	// the update applies again to what it left.
	return retryConflict(ctx, func(ctx context.Context) error {
		return s.updateOnce(ctx, account.ID, account.Name, data)
	})
}

// updateOnce writes data over the stored account as read, and returns
// [persis.ErrConflict] when the stored account changed before the write.
func (s *ServiceAccountStore) updateOnce(ctx context.Context, id, name string, data []byte) error {
	rec, err := s.get(ctx, id)
	if err != nil {
		return err
	}
	var stored auth.ServiceAccount
	if err := persis.Decode(rec, &stored); err != nil {
		return fmt.Errorf("service account store: decode existing: %w", err)
	}
	return s.lock.Do(ctx, func(held func() error) error {
		if stored.Name != name {
			if err := s.checkNameFree(ctx, id, name); err != nil {
				return err
			}
		}
		if err := held(); err != nil {
			return err
		}
		return s.swap(ctx, rec, data)
	})
}

// Delete removes a service account by its ID.
// Returns [auth.ErrServiceAccountNotFound] if the account does not exist.
func (s *ServiceAccountStore) Delete(ctx context.Context, id string) error {
	return s.lock.Do(ctx, func(held func() error) error {
		if _, err := s.get(ctx, id); err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		return s.col.Delete(ctx, id)
	})
}

// RemoveProjectGrants removes every account's grant on the project with the
// given ID, and deletes each account left with no project grant and no
// server-wide role once deleteKeys has deleted its keys. An account is
// written or deleted only if no write changed it since it was read, and is
// read again otherwise.
func (s *ServiceAccountStore) RemoveProjectGrants(
	ctx context.Context, projectID string, deleteKeys func(ctx context.Context, accountID string) error,
) error {
	recs, err := listAll(ctx, s.col, persis.ListQuery{})
	if err != nil {
		return err
	}
	for _, rec := range recs {
		var stored auth.ServiceAccount
		if persis.Decode(rec, &stored) != nil || !hasProjectGrant(stored.ProjectGrants, projectID) {
			continue
		}
		if err := retryConflict(ctx, func(ctx context.Context) error {
			return s.removeProjectGrant(ctx, rec.ID, projectID, deleteKeys)
		}); err != nil {
			return fmt.Errorf("service account store: remove the project grant of %s: %w", stored.Name, err)
		}
	}
	return nil
}

// removeProjectGrant removes account id's grant on projectID, or its keys
// and then the account when that leaves it no role, and returns
// [persis.ErrConflict] when the account changed before the write.
func (s *ServiceAccountStore) removeProjectGrant(
	ctx context.Context, id, projectID string, deleteKeys func(ctx context.Context, accountID string) error,
) error {
	return s.lock.Do(ctx, func(held func() error) error {
		return s.removeProjectGrantHeld(ctx, id, projectID, deleteKeys, held)
	})
}

// removeProjectGrantHeld is removeProjectGrant while the caller holds lock.
func (s *ServiceAccountStore) removeProjectGrantHeld(
	ctx context.Context, id, projectID string,
	deleteKeys func(ctx context.Context, accountID string) error, held func() error,
) error {
	rec, err := s.col.Get(ctx, id)
	if errors.Is(err, persis.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var stored auth.ServiceAccount
	if err := persis.Decode(rec, &stored); err != nil {
		return err
	}
	if !hasProjectGrant(stored.ProjectGrants, projectID) {
		return nil
	}
	stored.ProjectGrants = withoutProjectGrant(stored.ProjectGrants, projectID)
	if hasNoRole(stored.Role, stored.WorkspaceAccess, stored.ProjectGrants) {
		// The account keeps its grant until its keys are gone, so a removal
		// stopped in between finds it again, and no key names a deleted
		// account.
		if err := held(); err != nil {
			return err
		}
		if err := deleteKeys(ctx, id); err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		err := s.col.CompareAndDelete(ctx, rec)
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		return err
	}
	stored.UpdatedAt = time.Now().UTC()
	data, err := persis.Encode(&stored)
	if err != nil {
		return err
	}
	if err := held(); err != nil {
		return err
	}
	err = s.col.CompareAndSwap(ctx, id, rec.Data, data)
	if errors.Is(err, persis.ErrNotFound) {
		return nil
	}
	return err
}

// checkNameFree returns [auth.ErrServiceAccountNameTaken] when an account
// other than id has name, ignoring case. An account it cannot read fails the
// check, since its name is unknown. The caller holds lock.
func (s *ServiceAccountStore) checkNameFree(ctx context.Context, id, name string) error {
	recs, err := listAllStrictExcept(ctx, s.col, persis.ListQuery{}, func(recID string) bool { return recID == id })
	if err != nil {
		return err
	}
	for _, rec := range recs {
		stored, err := serviceAccountFromRecord(rec)
		if err != nil {
			return err
		}
		if strings.EqualFold(stored.Name, name) {
			return auth.ErrServiceAccountNameTaken
		}
	}
	return nil
}

func (s *ServiceAccountStore) get(ctx context.Context, id string) (*persis.Record, error) {
	if id == "" {
		return nil, auth.ErrServiceAccountNotFound
	}
	rec, err := s.col.Get(ctx, id)
	if errors.Is(err, persis.ErrNotFound) {
		return nil, auth.ErrServiceAccountNotFound
	}
	return rec, err
}

// swap writes data over rec only if the stored account still matches it.
func (s *ServiceAccountStore) swap(ctx context.Context, rec *persis.Record, data []byte) error {
	err := s.col.CompareAndSwap(ctx, rec.ID, rec.Data, data)
	if errors.Is(err, persis.ErrNotFound) {
		return auth.ErrServiceAccountNotFound
	}
	return err
}

// validateServiceAccount trims the account's name, then checks the name and
// the account's access as an API key's access is checked.
func validateServiceAccount(account *auth.ServiceAccount) error {
	account.Name = strings.TrimSpace(account.Name)
	if account.Name == "" || utf8.RuneCountInString(account.Name) > maxServiceAccountNameLength {
		return auth.ErrInvalidServiceAccountName
	}
	return auth.ValidateAccess(account.Role, account.WorkspaceAccess, account.ProjectGrants)
}

func serviceAccountFromRecord(rec *persis.Record) (*auth.ServiceAccount, error) {
	var account auth.ServiceAccount
	if err := persis.Decode(rec, &account); err != nil {
		return nil, fmt.Errorf("service account store: decode record %q: %w", rec.ID, err)
	}
	return &account, nil
}
