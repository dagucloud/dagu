// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/persis"
)

var _ auth.ServiceAccountStore = (*ServiceAccountStore)(nil)

// ServiceAccountStore implements [auth.ServiceAccountStore]. Names stay
// unique across every process that opens the same collection and lock.
type ServiceAccountStore struct {
	col persis.Collection
	// lock is held by every write of an account: Create, CreateMissing,
	// Update, Modify, AddKey, Delete, and RemoveNamespaceGrants. Under it, a
	// write that sets a name checks it against every stored account, and
	// RemoveNamespaceGrants holds it from reading an account to deleting it, so
	// that no write changes the account between the decision and the delete.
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

// CreateMissing stores, in order, each of accounts whose ID no stored account
// has, and skips the others. An account whose name a stored or earlier
// account has, ignoring case, takes the first free name that
// [auth.NumberedServiceAccountName] gives. It reads the stored accounts once,
// under one hold of the lock, so its cost grows linearly with the accounts.
func (s *ServiceAccountStore) CreateMissing(ctx context.Context, accounts []*auth.ServiceAccount) error {
	for _, account := range accounts {
		if account.ID == "" {
			return errors.New("service account store: ID is required")
		}
		if err := validateServiceAccount(account); err != nil {
			return err
		}
	}
	return s.lock.Do(ctx, func(held func() error) error {
		recs, err := listAllStrict(ctx, s.col, persis.ListQuery{})
		if err != nil {
			return err
		}
		ids := make(map[string]struct{}, len(recs)+len(accounts))
		names := make(map[string]struct{}, len(recs)+len(accounts))
		for _, rec := range recs {
			stored, err := serviceAccountFromRecord(rec)
			if err != nil {
				return err
			}
			ids[rec.ID] = struct{}{}
			names[foldName(stored.Name)] = struct{}{}
		}
		// next holds, per name, the first number not yet tried, so keys
		// sharing a name do not try the same numbers again.
		next := make(map[string]int)
		for _, account := range accounts {
			if _, taken := ids[account.ID]; taken {
				continue
			}
			base := account.Name
			for n := max(next[base], 1); ; n++ {
				account.Name = auth.NumberedServiceAccountName(base, n)
				if _, taken := names[foldName(account.Name)]; !taken {
					next[base] = n + 1
					break
				}
			}
			if err := s.createHeld(ctx, account, held); err != nil {
				return err
			}
			ids[account.ID] = struct{}{}
			names[foldName(account.Name)] = struct{}{}
		}
		return nil
	})
}

// createHeld writes account as a new record while the caller holds lock. An
// ID another record has already is left as stored.
func (s *ServiceAccountStore) createHeld(ctx context.Context, account *auth.ServiceAccount, held func() error) error {
	data, err := persis.Encode(account)
	if err != nil {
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
		return nil
	}
	return err
}

// foldName returns a key that two names share exactly when strings.EqualFold
// reports them equal: each rune becomes the least rune of its case folding.
func foldName(name string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, name)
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
	return s.Replace(ctx, account)
}

// Replace is Update without the checks of the account's fields, so it can
// write an account in the form that an earlier release reads.
func (s *ServiceAccountStore) Replace(ctx context.Context, account *auth.ServiceAccount) error {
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

// Modify applies mutate to the stored account with the given ID and stores
// the result if no write changed the account since it was read; otherwise
// it reads the account again and repeats. An error from mutate stores
// nothing and is returned unchanged.
// Returns [auth.ErrServiceAccountNotFound] if the account does not exist, and
// [auth.ErrServiceAccountNameTaken] if another account has the new name,
// ignoring case.
func (s *ServiceAccountStore) Modify(
	ctx context.Context, id string, mutate func(*auth.ServiceAccount) error,
) (*auth.ServiceAccount, error) {
	var out *auth.ServiceAccount
	err := retryConflict(ctx, func(ctx context.Context) error {
		rec, err := s.get(ctx, id)
		if err != nil {
			return err
		}
		account, err := serviceAccountFromRecord(rec)
		if err != nil {
			return err
		}
		name := account.Name
		if err := mutate(account); err != nil {
			return err
		}
		account.ID = id
		if err := validateServiceAccount(account); err != nil {
			return err
		}
		data, err := persis.Encode(account)
		if err != nil {
			return err
		}
		if err := s.lock.Do(ctx, func(held func() error) error {
			if account.Name != name {
				if err := s.checkNameFree(ctx, id, account.Name); err != nil {
					return err
				}
			}
			if err := held(); err != nil {
				return err
			}
			return s.swap(ctx, rec, data)
		}); err != nil {
			return err
		}
		out = account
		return nil
	})
	return out, err
}

// AddKey runs add with the stored account of the given ID while holding
// lock, so no other write of the account, its delete included, runs until
// add returns. add calls held right before it writes the key. Once add
// succeeds, the account is written with an UpdatedAt later than the stored
// one, so a Modify that read it before the key existed conflicts and reads
// it again.
// Returns [auth.ErrServiceAccountNotFound] if the account does not exist,
// and the error of add otherwise.
func (s *ServiceAccountStore) AddKey(
	ctx context.Context, id string,
	add func(ctx context.Context, account *auth.ServiceAccount, held func() error) error,
) error {
	return s.lock.Do(ctx, func(held func() error) error {
		rec, err := s.get(ctx, id)
		if err != nil {
			return err
		}
		account, err := serviceAccountFromRecord(rec)
		if err != nil {
			return err
		}
		if err := add(ctx, account, held); err != nil {
			return err
		}
		// The write must change the record for a waiting Modify to conflict,
		// and a clock with coarse ticks can return the stored time again.
		now := time.Now().UTC()
		if !now.After(account.UpdatedAt) {
			now = account.UpdatedAt.Add(time.Nanosecond)
		}
		account.UpdatedAt = now
		data, err := persis.Encode(account)
		if err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		return s.swap(ctx, rec, data)
	})
}

// Delete removes a service account by its ID once deleteKeys, when set, has
// deleted its keys. It holds lock from the read to the delete, so no key
// that AddKey adds outlives the account.
// Returns [auth.ErrServiceAccountNotFound] if the account does not exist.
func (s *ServiceAccountStore) Delete(
	ctx context.Context, id string, deleteKeys func(ctx context.Context, accountID string) error,
) error {
	return s.lock.Do(ctx, func(held func() error) error {
		if _, err := s.get(ctx, id); err != nil {
			return err
		}
		if deleteKeys != nil {
			if err := held(); err != nil {
				return err
			}
			if err := deleteKeys(ctx, id); err != nil {
				return err
			}
		}
		if err := held(); err != nil {
			return err
		}
		return s.col.Delete(ctx, id)
	})
}

// RemoveNamespaceGrants removes every account's grant on the namespace with the
// given ID, and deletes each account left with no namespace grant and no
// server-wide role once deleteKeys has deleted its keys. An account is
// written or deleted only if no write changed it since it was read, and is
// read again otherwise. It returns the accounts it deleted, also when it
// fails.
func (s *ServiceAccountStore) RemoveNamespaceGrants(
	ctx context.Context, namespaceID string, deleteKeys func(ctx context.Context, accountID string) error,
) ([]auth.ServiceAccount, error) {
	recs, err := listAll(ctx, s.col, persis.ListQuery{})
	if err != nil {
		return nil, err
	}
	var deleted []auth.ServiceAccount
	for _, rec := range recs {
		var stored auth.ServiceAccount
		if persis.Decode(rec, &stored) != nil || !hasNamespaceGrant(stored.NamespaceGrants, namespaceID) {
			continue
		}
		var gone *auth.ServiceAccount
		if err := retryConflict(ctx, func(ctx context.Context) error {
			var err error
			gone, err = s.removeNamespaceGrant(ctx, rec.ID, namespaceID, deleteKeys)
			return err
		}); err != nil {
			return deleted, fmt.Errorf("service account store: remove the namespace grant of %s: %w", stored.Name, err)
		}
		if gone != nil {
			deleted = append(deleted, *gone)
		}
	}
	return deleted, nil
}

// removeNamespaceGrant removes account id's grant on namespaceID, or its keys
// and then the account when that leaves it no role, and returns
// [persis.ErrConflict] when the account changed before the write. It
// returns the account when it deleted it.
func (s *ServiceAccountStore) removeNamespaceGrant(
	ctx context.Context, id, namespaceID string, deleteKeys func(ctx context.Context, accountID string) error,
) (*auth.ServiceAccount, error) {
	var deleted *auth.ServiceAccount
	err := s.lock.Do(ctx, func(held func() error) error {
		var err error
		deleted, err = s.removeNamespaceGrantHeld(ctx, id, namespaceID, deleteKeys, held)
		return err
	})
	return deleted, err
}

// removeNamespaceGrantHeld is removeNamespaceGrant while the caller holds lock.
func (s *ServiceAccountStore) removeNamespaceGrantHeld(
	ctx context.Context, id, namespaceID string,
	deleteKeys func(ctx context.Context, accountID string) error, held func() error,
) (*auth.ServiceAccount, error) {
	rec, err := s.col.Get(ctx, id)
	if errors.Is(err, persis.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var stored auth.ServiceAccount
	if err := persis.Decode(rec, &stored); err != nil {
		return nil, err
	}
	if !hasNamespaceGrant(stored.NamespaceGrants, namespaceID) {
		return nil, nil
	}
	stored.NamespaceGrants = withoutNamespaceGrant(stored.NamespaceGrants, namespaceID)
	if hasNoRole(stored.Role, stored.WorkspaceAccess, stored.NamespaceGrants) {
		// The account keeps its grant until its keys are gone, so a removal
		// stopped in between finds it again, and no key names a deleted
		// account.
		if err := held(); err != nil {
			return nil, err
		}
		if err := deleteKeys(ctx, id); err != nil {
			return nil, err
		}
		if err := held(); err != nil {
			return nil, err
		}
		err := s.col.CompareAndDelete(ctx, rec)
		if errors.Is(err, persis.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &stored, nil
	}
	stored.UpdatedAt = time.Now().UTC()
	data, err := persis.Encode(&stored)
	if err != nil {
		return nil, err
	}
	if err := held(); err != nil {
		return nil, err
	}
	err = s.col.CompareAndSwap(ctx, id, rec.Data, data)
	if errors.Is(err, persis.ErrNotFound) {
		return nil, nil
	}
	return nil, err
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

// validateServiceAccount trims the account's name, then checks the name, the
// description, and the account's access as an API key's access is checked.
func validateServiceAccount(account *auth.ServiceAccount) error {
	account.Name = strings.TrimSpace(account.Name)
	if account.Name == "" || utf8.RuneCountInString(account.Name) > auth.MaxServiceAccountNameLength {
		return auth.ErrInvalidServiceAccountName
	}
	if utf8.RuneCountInString(account.Description) > auth.MaxServiceAccountDescriptionLength {
		return auth.ErrInvalidServiceAccountDescription
	}
	return auth.ValidateAccess(account.Role, account.WorkspaceAccess, account.NamespaceGrants)
}

func serviceAccountFromRecord(rec *persis.Record) (*auth.ServiceAccount, error) {
	var account auth.ServiceAccount
	if err := persis.Decode(rec, &account); err != nil {
		return nil, fmt.Errorf("service account store: decode record %q: %w", rec.ID, err)
	}
	return &account, nil
}
