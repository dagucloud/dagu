// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
)

// storeIdentity is a user store identity in memory.
type storeIdentity struct{ id string }

func (s *storeIdentity) Read() (string, error) { return s.id, nil }

func (s *storeIdentity) Ensure() (string, error) {
	if s.id == "" {
		s.id = "created"
	}
	return s.id, nil
}

// TestBoundUserBinding shows a recorded binding applying only to the user
// store that it names, and each server starting a new generation.
func TestBoundUserBinding(t *testing.T) {
	t.Parallel()
	users, alice := newBoundUsers(t)
	identity := &storeIdentity{id: "store"}

	bound, err := NewBoundUser(users, identity, &Binding{StoreID: "store", UserID: alice.ID})
	require.NoError(t, err)
	user, generation, err := bound.Resolve(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, alice.ID, user.ID)
	assert.NotEmpty(t, generation)

	restarted, err := NewBoundUser(users, identity, &Binding{StoreID: "store", UserID: alice.ID})
	require.NoError(t, err)
	_, next, err := restarted.Resolve(t.Context(), "")
	require.NoError(t, err)
	assert.NotEqual(t, generation, next)

	for _, b := range []struct {
		identity *storeIdentity
		binding  *Binding
	}{
		{identity: identity, binding: &Binding{StoreID: "replaced", UserID: alice.ID}},
		{identity: &storeIdentity{}, binding: &Binding{UserID: alice.ID}},
		{identity: identity},
	} {
		unbound, err := NewBoundUser(users, b.identity, b.binding)
		require.NoError(t, err)
		_, _, err = unbound.Resolve(t.Context(), "")
		assert.ErrorIs(t, err, ErrNotBound)
	}
}

// TestBoundUserResolve shows each request reading the bound user, and
// refusing a user that is gone or disabled and a request of another
// generation.
func TestBoundUserResolve(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	users, alice := newBoundUsers(t)
	bound, err := NewBoundUser(users, &storeIdentity{id: "store"}, &Binding{StoreID: "store", UserID: alice.ID})
	require.NoError(t, err)
	_, generation, err := bound.Resolve(ctx, "")
	require.NoError(t, err)

	_, _, err = bound.Resolve(ctx, generation)
	require.NoError(t, err)
	_, _, err = bound.Resolve(ctx, "older")
	assert.ErrorIs(t, err, ErrGenerationChanged)

	_, err = users.Patch(ctx, alice.ID, auth.UserPatch{Role: new(auth.RoleViewer)})
	require.NoError(t, err)
	user, _, err := bound.Resolve(ctx, generation)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, user.Role)

	_, err = users.Patch(ctx, alice.ID, auth.UserPatch{IsDisabled: new(true)})
	require.NoError(t, err)
	_, _, err = bound.Resolve(ctx, generation)
	assert.ErrorIs(t, err, ErrUserDisabled)

	require.NoError(t, users.Delete(ctx, alice.ID))
	_, _, err = bound.Resolve(ctx, generation)
	assert.ErrorIs(t, err, auth.ErrUserNotFound)
}

// TestBoundUserBind shows a bind giving the user store an identity, and a
// new generation only for another user.
func TestBoundUserBind(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	users, alice := newBoundUsers(t)
	bob := auth.NewUser("bob", "hash", auth.RoleAdmin)
	require.NoError(t, users.Create(ctx, bob))
	bound, err := NewBoundUser(users, &storeIdentity{}, nil)
	require.NoError(t, err)

	binding, err := bound.Bind(alice.ID)
	require.NoError(t, err)
	assert.Equal(t, Binding{StoreID: "created", UserID: alice.ID}, binding)
	user, generation, err := bound.Resolve(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, alice.ID, user.ID)

	_, err = bound.Bind(alice.ID)
	require.NoError(t, err)
	_, _, err = bound.Resolve(ctx, generation)
	require.NoError(t, err)

	_, err = bound.Bind(bob.ID)
	require.NoError(t, err)
	_, _, err = bound.Resolve(ctx, generation)
	assert.ErrorIs(t, err, ErrGenerationChanged)
	user, _, err = bound.Resolve(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, bob.ID, user.ID)
}

// TestNamedUser shows a user bound by name read by name for each request,
// and refused once renamed.
func TestNamedUser(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	users, alice := newBoundUsers(t)
	bound := NewNamedUser(users, "alice")

	user, generation, err := bound.Resolve(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, alice.ID, user.ID)
	assert.NotEmpty(t, generation)

	_, err = users.Patch(ctx, alice.ID, auth.UserPatch{Username: new("alicia")})
	require.NoError(t, err)
	_, _, err = bound.Resolve(ctx, generation)
	assert.ErrorIs(t, err, auth.ErrUserNotFound)
}

// newBoundUsers returns a user store that holds the administrator alice.
func newBoundUsers(t *testing.T) (auth.UserStore, *auth.User) {
	t.Helper()
	users, err := persiststore.NewUserStore(testutil.NewMemoryBackend().Collection("users"))
	require.NoError(t, err)
	alice := auth.NewUser("alice", "hash", auth.RoleAdmin)
	require.NoError(t, users.Create(context.Background(), alice))
	return users, alice
}
