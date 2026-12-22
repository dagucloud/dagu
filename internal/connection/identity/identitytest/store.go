// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package identitytest helps test code that uses the package identity.
package identitytest

import (
	"context"
	"slices"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
)

// KeyStore is an identity.KeyStore in memory. The zero value is empty and
// ready to use.
type KeyStore struct {
	mu     sync.Mutex
	keys   identity.KeySet
	issuer string
}

var _ identity.KeyStore = (*KeyStore)(nil)

// Keys implements identity.KeyStore.
func (s *KeyStore) Keys(context.Context) (identity.KeySet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stored()
}

// CreateKeys implements identity.KeyStore.
func (s *KeyStore) CreateKeys(_ context.Context, set identity.KeySet) (identity.KeySet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys == nil {
		s.keys = slices.Clone(set)
	}
	return s.stored()
}

// UpdateKeys implements identity.KeyStore.
func (s *KeyStore) UpdateKeys(_ context.Context, fn func(identity.KeySet) (identity.KeySet, error)) (identity.KeySet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	set, err := s.stored()
	if err != nil {
		return nil, err
	}
	if set, err = fn(set); err != nil {
		return nil, err
	}
	s.keys = slices.Clone(set)
	return s.stored()
}

// Issuer implements identity.KeyStore.
func (s *KeyStore) Issuer(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issuer, nil
}

// PinIssuer implements identity.KeyStore.
func (s *KeyStore) PinIssuer(_ context.Context, issuer string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.issuer == "" {
		s.issuer = issuer
	}
	return s.issuer, nil
}

// ReplaceIssuer implements identity.KeyStore.
func (s *KeyStore) ReplaceIssuer(_ context.Context, issuer string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issuer = issuer
	return nil
}

func (s *KeyStore) stored() (identity.KeySet, error) {
	if s.keys == nil {
		return nil, identity.ErrNoKeySet
	}
	return slices.Clone(s.keys), nil
}
