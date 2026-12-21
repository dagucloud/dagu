// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package store consolidates small persistence stores that each wrap a [persis.Collection].
package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

var _ auth.APIKeyStore = (*APIKeyStore)(nil)

const apiKeyLastUsedWriteInterval = time.Minute

// APIKeyStore implements [auth.APIKeyStore].
// Name and credential-digest lookups use in-memory indexes rebuilt from the
// collection on startup; all writes keep them in sync under mu.
type APIKeyStore struct {
	col persis.Collection

	mu       sync.RWMutex
	byName   map[string]string // name → keyID
	byDigest map[string]string // digest → keyID
}

// NewAPIKeyStore creates a APIKeyStore backed by col.
func NewAPIKeyStore(col persis.Collection) (*APIKeyStore, error) {
	s := &APIKeyStore{col: col}
	if err := s.rebuildIndex(context.Background()); err != nil {
		return nil, fmt.Errorf("apikey store: build index: %w", err)
	}
	return s, nil
}

// rebuildIndex replaces the indexes with ones built from the stored keys. It
// holds mu throughout, so that no write between the read and the swap is lost,
// and keeps the old indexes on error.
func (s *APIKeyStore) rebuildIndex(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs, err := listAll(ctx, s.col, persis.ListQuery{})
	if err != nil {
		return err
	}
	byName := make(map[string]string, len(recs))
	byDigest := make(map[string]string, len(recs))
	for _, rec := range recs {
		var stored auth.APIKeyForStorage
		if err := persis.Decode(rec, &stored); err != nil {
			continue
		}
		byName[stored.Name] = stored.ID
		if stored.KeyDigest == "" {
			continue
		}
		if id, exists := byDigest[stored.KeyDigest]; exists && id != stored.ID {
			return fmt.Errorf("duplicate API key digest for %q and %q", id, stored.ID)
		}
		byDigest[stored.KeyDigest] = stored.ID
	}
	s.byName, s.byDigest = byName, byDigest
	return nil
}

// Reindex rebuilds the indexes from the stored keys, so that keys another
// process stored or removed since the store was opened apply here.
func (s *APIKeyStore) Reindex(ctx context.Context) error {
	return s.rebuildIndex(ctx)
}

// Create stores a new API key.
// Returns [auth.ErrAPIKeyAlreadyExists] if a key with the same name exists.
func (s *APIKeyStore) Create(ctx context.Context, key *auth.APIKey) error {
	if key == nil {
		return errors.New("apikey store: key cannot be nil")
	}
	if key.ID == "" {
		return auth.ErrInvalidAPIKeyID
	}
	if key.Name == "" {
		return auth.ErrInvalidAPIKeyName
	}

	data, err := persis.Encode(key.ToStorage())
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkFree(ctx, s.byName, key.Name); err != nil {
		return err
	}
	if key.KeyDigest != "" {
		if err := s.checkFree(ctx, s.byDigest, key.KeyDigest); err != nil {
			return err
		}
	}
	if _, err := s.col.Get(ctx, key.ID); err == nil {
		return auth.ErrAPIKeyAlreadyExists
	}
	if err := s.col.Put(ctx, &persis.Record{
		ID:        key.ID,
		Data:      data,
		CreatedAt: key.CreatedAt,
		UpdatedAt: key.UpdatedAt,
	}); err != nil {
		return err
	}
	s.byName[key.Name] = key.ID
	if key.KeyDigest != "" {
		s.byDigest[key.KeyDigest] = key.ID
	}
	return nil
}

// checkFree returns [auth.ErrAPIKeyAlreadyExists] while index maps value
// to a stored key. An entry whose key another process removed is dropped.
// The caller holds mu.
func (s *APIKeyStore) checkFree(ctx context.Context, index map[string]string, value string) error {
	id, exists := index[value]
	if !exists {
		return nil
	}
	_, err := s.col.Get(ctx, id)
	switch {
	case err == nil:
		return auth.ErrAPIKeyAlreadyExists
	case !errors.Is(err, persis.ErrNotFound):
		return err
	}
	delete(index, value)
	return nil
}

// GetByID retrieves an API key by its unique ID.
// Returns [auth.ErrAPIKeyNotFound] if the key does not exist.
func (s *APIKeyStore) GetByID(ctx context.Context, id string) (*auth.APIKey, error) {
	if id == "" {
		return nil, auth.ErrInvalidAPIKeyID
	}
	rec, err := s.col.Get(ctx, id)
	if err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return nil, auth.ErrAPIKeyNotFound
		}
		return nil, err
	}
	return apikeyFromRecord(rec)
}

// GetByDigest retrieves an API key by its credential digest.
// Returns [auth.ErrAPIKeyNotFound] if the key does not exist.
func (s *APIKeyStore) GetByDigest(ctx context.Context, digest string) (*auth.APIKey, error) {
	if digest == "" {
		return nil, auth.ErrAPIKeyNotFound
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	id, ok := s.byDigest[digest]
	if !ok {
		return nil, auth.ErrAPIKeyNotFound
	}
	rec, err := s.col.Get(ctx, id)
	if err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return nil, auth.ErrAPIKeyNotFound
		}
		return nil, err
	}
	key, err := apikeyFromRecord(rec)
	if err != nil {
		return nil, err
	}
	if key.KeyDigest != digest {
		return nil, auth.ErrAPIKeyNotFound
	}
	return key, nil
}

// List returns all API keys in the store.
func (s *APIKeyStore) List(ctx context.Context) ([]*auth.APIKey, error) {
	recs, err := listAll(ctx, s.col, persis.ListQuery{})
	if err != nil {
		return nil, err
	}
	out := make([]*auth.APIKey, 0, len(recs))
	for _, rec := range recs {
		key, err := apikeyFromRecord(rec)
		if err != nil {
			continue
		}
		out = append(out, key)
	}
	return out, nil
}

// Update modifies an existing API key.
// Credential fields and a newer LastUsedAt value in storage are preserved.
// Returns [auth.ErrAPIKeyNotFound] if the key does not exist.
func (s *APIKeyStore) Update(ctx context.Context, key *auth.APIKey) error {
	if key == nil {
		return errors.New("apikey store: key cannot be nil")
	}
	if key.ID == "" {
		return auth.ErrInvalidAPIKeyID
	}
	if key.Name == "" {
		return auth.ErrInvalidAPIKeyName
	}
	// A write or delete by another process since the read conflicts, and
	// the update applies again to what it left.
	return retryConflict(ctx, func(ctx context.Context) error {
		return s.updateOnce(ctx, key)
	})
}

// updateOnce writes key over the stored key as read, and returns
// [persis.ErrConflict] when the stored key changed before the write.
func (s *APIKeyStore) updateOnce(ctx context.Context, key *auth.APIKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	existingRec, err := s.col.Get(ctx, key.ID)
	if err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return auth.ErrAPIKeyNotFound
		}
		return err
	}
	var existingStored auth.APIKeyForStorage
	if err := persis.Decode(existingRec, &existingStored); err != nil {
		return fmt.Errorf("apikey store: decode existing: %w", err)
	}
	if existingStored.Name != key.Name {
		if id, taken := s.byName[key.Name]; taken && id != key.ID {
			return auth.ErrAPIKeyAlreadyExists
		}
	}

	updatedStored := key.ToStorage()
	updatedStored.KeyHash = existingStored.KeyHash
	updatedStored.KeyDigest = existingStored.KeyDigest
	updatedStored.LastUsedAt = latestTime(existingStored.LastUsedAt, updatedStored.LastUsedAt)
	key.KeyHash = updatedStored.KeyHash
	key.KeyDigest = updatedStored.KeyDigest
	key.LastUsedAt = updatedStored.LastUsedAt

	data, err := persis.Encode(updatedStored)
	if err != nil {
		return err
	}

	if err := s.col.CompareAndSwap(ctx, key.ID, existingRec.Data, data); err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return auth.ErrAPIKeyNotFound
		}
		return err
	}
	if existingStored.Name != key.Name {
		delete(s.byName, existingStored.Name)
		s.byName[key.Name] = key.ID
	}
	return nil
}

// Delete removes an API key by its ID.
// Returns [auth.ErrAPIKeyNotFound] if the key does not exist.
func (s *APIKeyStore) Delete(ctx context.Context, id string) error {
	if id == "" {
		return auth.ErrInvalidAPIKeyID
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.col.Get(ctx, id)
	if err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return auth.ErrAPIKeyNotFound
		}
		return err
	}
	var stored auth.APIKeyForStorage
	if err := persis.Decode(rec, &stored); err != nil {
		return fmt.Errorf("apikey store: decode for delete: %w", err)
	}

	if err := s.col.Delete(ctx, id); err != nil {
		return err
	}
	delete(s.byName, stored.Name)
	if stored.KeyDigest != "" && s.byDigest[stored.KeyDigest] == id {
		delete(s.byDigest, stored.KeyDigest)
	}
	return nil
}

// PromoteDigest atomically assigns a credential digest to an API key.
// Repeating the promotion with the same digest is idempotent.
func (s *APIKeyStore) PromoteDigest(ctx context.Context, id, digest string) error {
	if id == "" {
		return auth.ErrInvalidAPIKeyID
	}
	if digest == "" {
		return auth.ErrInvalidAPIKeyHash
	}
	// A write by another process since the read conflicts, and the
	// promotion applies again to what it left.
	return retryConflict(ctx, func(ctx context.Context) error {
		return s.promoteDigestOnce(ctx, id, digest)
	})
}

// promoteDigestOnce adds digest to the stored key as read, and returns
// [persis.ErrConflict] when the stored key changed before the write.
func (s *APIKeyStore) promoteDigestOnce(ctx context.Context, id, digest string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.col.Get(ctx, id)
	if err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return auth.ErrAPIKeyNotFound
		}
		return err
	}
	var stored auth.APIKeyForStorage
	if err := persis.Decode(rec, &stored); err != nil {
		return fmt.Errorf("apikey store: decode for PromoteDigest: %w", err)
	}
	if stored.KeyDigest == digest {
		s.byDigest[digest] = id
		return nil
	}
	if stored.KeyDigest != "" {
		return fmt.Errorf("apikey store: API key %q already has a credential digest", id)
	}
	if ownerID, exists := s.byDigest[digest]; exists && ownerID != id {
		return auth.ErrAPIKeyAlreadyExists
	}

	stored.KeyDigest = digest
	data, err := persis.Encode(stored)
	if err != nil {
		return err
	}
	if err := s.col.CompareAndSwap(ctx, id, rec.Data, data); err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return auth.ErrAPIKeyNotFound
		}
		return err
	}
	s.byDigest[digest] = id
	return nil
}

// UpdateLastUsed records recent API key use without persisting more than once per minute.
func (s *APIKeyStore) UpdateLastUsed(ctx context.Context, id string) error {
	if id == "" {
		return auth.ErrInvalidAPIKeyID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.col.Get(ctx, id)
	if err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return auth.ErrAPIKeyNotFound
		}
		return err
	}
	var stored auth.APIKeyForStorage
	if err := persis.Decode(rec, &stored); err != nil {
		return fmt.Errorf("apikey store: decode for UpdateLastUsed: %w", err)
	}
	now := time.Now().UTC()
	if stored.LastUsedAt != nil && now.Sub(*stored.LastUsedAt) < apiKeyLastUsedWriteInterval {
		return nil
	}
	stored.LastUsedAt = &now
	data, err := persis.Encode(stored)
	if err != nil {
		return err
	}
	// Written only over the key as read, so a key that another process
	// changed or deleted meanwhile is not written back. A use is recorded
	// at most once a minute anyway.
	err = s.col.CompareAndSwap(ctx, rec.ID, rec.Data, data)
	switch {
	case errors.Is(err, persis.ErrNotFound):
		return auth.ErrAPIKeyNotFound
	case errors.Is(err, persis.ErrConflict):
		return nil
	}
	return err
}

// RemoveNamespaceGrants removes every key's grant on the namespace with the
// given ID, and deletes each key left with no namespace grant and no
// server-wide role, unless it is a service-account key for whose account
// hasAccount reports true. A key is written or deleted only if no write
// changed it since it was read, and is read again otherwise.
func (s *APIKeyStore) RemoveNamespaceGrants(ctx context.Context, namespaceID string, hasAccount func(accountID string) bool) error {
	recs, err := listAll(ctx, s.col, persis.ListQuery{})
	if err != nil {
		return err
	}
	for _, rec := range recs {
		var stored auth.APIKeyForStorage
		if persis.Decode(rec, &stored) != nil || !hasNamespaceGrant(stored.NamespaceGrants, namespaceID) {
			continue
		}
		if err := retryConflict(ctx, func(ctx context.Context) error {
			return s.removeNamespaceGrant(ctx, rec.ID, namespaceID, hasAccount)
		}); err != nil {
			return fmt.Errorf("apikey store: remove the namespace grant of %s: %w", stored.Name, err)
		}
	}
	return nil
}

// removeNamespaceGrant removes key id's grant on namespaceID, or the key when
// that leaves it no role and no account that hasAccount reports, and
// returns [persis.ErrConflict] when the key changed before the write.
func (s *APIKeyStore) removeNamespaceGrant(ctx context.Context, id, namespaceID string, hasAccount func(string) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.col.Get(ctx, id)
	if errors.Is(err, persis.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var stored auth.APIKeyForStorage
	if err := persis.Decode(rec, &stored); err != nil {
		return err
	}
	if !hasNamespaceGrant(stored.NamespaceGrants, namespaceID) {
		return nil
	}
	stored.NamespaceGrants = withoutNamespaceGrant(stored.NamespaceGrants, namespaceID)
	key := auth.NormalizeAPIKeyMetadata(stored.ToAPIKey())
	hasOwnAccount := key.AttributionClass == auth.APIKeyAttributionServiceAccount && hasAccount(key.ServiceAccountID)
	if !hasOwnAccount && hasNoRole(stored.Role, stored.WorkspaceAccess, stored.NamespaceGrants) {
		err := s.col.CompareAndDelete(ctx, rec)
		switch {
		case errors.Is(err, persis.ErrNotFound):
			return nil
		case err != nil:
			return err
		}
		deleteOwned(s.byName, stored.Name, id)
		if stored.KeyDigest != "" {
			deleteOwned(s.byDigest, stored.KeyDigest, id)
		}
		return nil
	}
	stored.UpdatedAt = time.Now().UTC()
	data, err := persis.Encode(&stored)
	if err != nil {
		return err
	}
	err = s.col.CompareAndSwap(ctx, id, rec.Data, data)
	if errors.Is(err, persis.ErrNotFound) {
		return nil
	}
	return err
}

// CopyServiceAccount sets the role, workspace access, namespace grants, and
// service account name of key id to those of account, keeping its other
// fields as stored. The key is written only if no write changed it since it
// was read, and is read again otherwise.
// Returns [auth.ErrAPIKeyNotFound] if the key does not exist.
func (s *APIKeyStore) CopyServiceAccount(ctx context.Context, id string, account *auth.ServiceAccount) error {
	return retryConflict(ctx, func(ctx context.Context) error {
		return s.copyServiceAccount(ctx, id, account)
	})
}

// copyServiceAccount writes account's copy over key id as read, and returns
// [persis.ErrConflict] when the key changed before the write.
func (s *APIKeyStore) copyServiceAccount(ctx context.Context, id string, account *auth.ServiceAccount) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.col.Get(ctx, id)
	if errors.Is(err, persis.ErrNotFound) {
		return auth.ErrAPIKeyNotFound
	}
	if err != nil {
		return err
	}
	var stored auth.APIKeyForStorage
	if err := persis.Decode(rec, &stored); err != nil {
		return err
	}
	stored.Role = account.Role
	stored.WorkspaceAccess = auth.CloneWorkspaceAccess(account.WorkspaceAccess)
	stored.NamespaceGrants = slices.Clone(account.NamespaceGrants)
	stored.ServiceAccountName = account.Name
	data, err := persis.Encode(&stored)
	if err != nil {
		return err
	}
	err = s.col.CompareAndSwap(ctx, id, rec.Data, data)
	if errors.Is(err, persis.ErrNotFound) {
		return auth.ErrAPIKeyNotFound
	}
	return err
}

// hasNoRole reports whether access of role, workspace access, and namespace
// grants gives no role anywhere: no namespace grant and no server-wide role.
func hasNoRole(role auth.Role, access *auth.WorkspaceAccess, grants []auth.NamespaceGrant) bool {
	return len(grants) == 0 && !auth.ServerRole(role, access).IsSet()
}

func apikeyFromRecord(rec *persis.Record) (*auth.APIKey, error) {
	var stored auth.APIKeyForStorage
	if err := persis.Decode(rec, &stored); err != nil {
		return nil, fmt.Errorf("apikey store: decode record %q: %w", rec.ID, err)
	}
	return stored.ToAPIKey(), nil
}

func latestTime(a, b *time.Time) *time.Time {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case a.After(*b):
		return a
	default:
		return b
	}
}
