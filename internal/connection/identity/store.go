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

// KeyStore keeps a server's key set and the issuer it is pinned to. Every
// process of the server sees one key set and one pin, whichever process
// creates them. It is safe for concurrent use.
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

	// Issuer returns the pinned issuer, or "" when none is pinned.
	Issuer(ctx context.Context) (string, error)
	// PinIssuer pins issuer unless one is pinned, and returns the pinned
	// one.
	PinIssuer(ctx context.Context, issuer string) (string, error)
	// ReplaceIssuer pins issuer, also in place of another one. Every trust
	// policy that names the replaced issuer then refuses the server's
	// tokens, so call it only when the user asks for the change.
	ReplaceIssuer(ctx context.Context, issuer string) error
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
