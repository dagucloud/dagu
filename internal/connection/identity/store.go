// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"context"
	"errors"
	"time"
)

// ErrNoKeySet reports that a server has no key set yet.
var ErrNoKeySet = errors.New("the server has no identity key set")

// KeyStore keeps a server's key set. Every process of the server sees one key
// set, whichever process creates it. It is safe for concurrent use.
type KeyStore interface {
	// Keys returns the key set, or ErrNoKeySet when none was created. A set
	// that exists and cannot be read is another error, and no method
	// replaces it.
	Keys(ctx context.Context) (KeySet, error)
	// CreateKeys stores set unless a key set exists, and returns the stored
	// one.
	CreateKeys(ctx context.Context, set KeySet) (KeySet, error)
	// UpdateKeys replaces the key set with what fn returns for it, one
	// update at a time, and returns the stored set. An error from fn stores
	// nothing and is returned. It returns ErrNoKeySet when none was created.
	UpdateKeys(ctx context.Context, fn func(KeySet) (KeySet, error)) (KeySet, error)
}

// EnsureKeys returns the key set in store, creating it with a key made at
// now when the server has none.
func EnsureKeys(ctx context.Context, store KeyStore, now time.Time) (KeySet, error) {
	set, err := store.Keys(ctx)
	if !errors.Is(err, ErrNoKeySet) {
		return set, err
	}
	if set, err = NewKeySet(now); err != nil {
		return nil, err
	}
	return store.CreateKeys(ctx, set)
}
