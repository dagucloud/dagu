// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/dagucloud/dagu/v2/internal/auth"
)

// Bound user errors.
var (
	// ErrNotBound reports that no user is bound.
	ErrNotBound = errors.New("no user is bound")
	// ErrGenerationChanged reports a request pinned to a generation other
	// than the current one.
	ErrGenerationChanged = errors.New("the generation of the bound user changed")
)

// StoreIdentity reads and creates the identity of a user store.
type StoreIdentity interface {
	// Read returns the identity, or empty when the store has none.
	Read() (string, error)
	// Ensure returns the identity, creating one when the store has none.
	Ensure() (string, error)
}

// Binding names a bound user: the identity of its user store and its ID.
type Binding struct {
	StoreID string
	UserID  string
}

// BoundUser is the user that requests without a credential act as on the
// local socket: the desktop user of the desktop service, or the user that
// server.local_socket_user names. Each request reads the user from the
// store. Its generation, an opaque value, is new for each server and for
// each user bound.
type BoundUser struct {
	users auth.UserStore
	// identity is the identity of users; nil for a user bound by name.
	identity StoreIdentity
	state    atomic.Pointer[boundState]
	// bindMu orders binds.
	bindMu sync.Mutex
}

// boundState is the bound user, by ID or by username, and its generation.
// No user is bound while both are empty.
type boundState struct {
	userID     string
	username   string
	generation string
}

// NewBoundUser returns the desktop user of a server with the user store
// users, whose identity is identity. The user of binding is bound when
// binding names that identity; no user is bound otherwise.
func NewBoundUser(users auth.UserStore, identity StoreIdentity, binding *Binding) (*BoundUser, error) {
	b := &BoundUser{users: users, identity: identity}
	var userID string
	if binding != nil {
		storeID, err := identity.Read()
		if err != nil {
			return nil, err
		}
		if storeID != "" && storeID == binding.StoreID {
			userID = binding.UserID
		}
	}
	b.state.Store(&boundState{userID: userID, generation: rand.Text()})
	return b, nil
}

// NewNamedUser returns the bound user of a server that binds the user named
// username.
func NewNamedUser(users auth.UserStore, username string) *BoundUser {
	b := &BoundUser{users: users}
	b.state.Store(&boundState{username: username, generation: rand.Text()})
	return b
}

// Resolve reads the bound user from the user store and returns it with the
// current generation. pinned is the generation that the request carries, or
// empty. It returns ErrNotBound when no user is bound, ErrGenerationChanged
// when pinned is another generation, auth.ErrUserNotFound when the user no
// longer exists, and ErrUserDisabled when it is disabled.
func (b *BoundUser) Resolve(ctx context.Context, pinned string) (*auth.User, string, error) {
	state := b.state.Load()
	if state.userID == "" && state.username == "" {
		return nil, "", ErrNotBound
	}
	if pinned != "" && pinned != state.generation {
		return nil, "", ErrGenerationChanged
	}
	user, err := b.read(ctx, state)
	if err != nil {
		return nil, "", err
	}
	if user.IsDisabled {
		return nil, "", ErrUserDisabled
	}
	return user, state.generation, nil
}

// read reads the user that state binds.
func (b *BoundUser) read(ctx context.Context, state *boundState) (*auth.User, error) {
	if state.username == "" {
		user, err := b.users.GetByID(ctx, state.userID)
		if errors.Is(err, auth.ErrInvalidUserID) {
			return nil, auth.ErrUserNotFound
		}
		return user, err
	}
	user, err := b.users.GetByUsername(ctx, state.username)
	if err != nil {
		return nil, err
	}
	// The store finds the user through an index of this process, which
	// another process sharing the users folder may have made stale by a
	// rename.
	if user.Username != state.username {
		return nil, auth.ErrUserNotFound
	}
	return user, nil
}

// Bind binds the user with userID as the desktop user and returns the
// binding. It gives the user store an identity when it has none. Binding
// another user starts a new generation.
func (b *BoundUser) Bind(userID string) (Binding, error) {
	storeID, err := b.identity.Ensure()
	if err != nil {
		return Binding{}, err
	}
	b.bindMu.Lock()
	defer b.bindMu.Unlock()
	if b.state.Load().userID != userID {
		b.state.Store(&boundState{userID: userID, generation: rand.Text()})
	}
	return Binding{StoreID: storeID, UserID: userID}, nil
}
