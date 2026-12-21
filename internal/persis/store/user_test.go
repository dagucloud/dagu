// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
)

func newUserStore(t *testing.T) *store.UserStore {
	t.Helper()
	col := testutil.NewMemoryBackend().Collection("users")
	s, err := store.NewUserStore(col)
	require.NoError(t, err)
	return s
}

func newUser(username string) *auth.User {
	now := time.Now().UTC()
	return &auth.User{
		ID:           "id-" + username,
		Username:     username,
		PasswordHash: "hash-" + username,
		Role:         auth.RoleAdmin,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
}

func TestUserCreate(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("alice")

	require.NoError(t, s.Create(ctx, u))

	got, err := s.GetByID(ctx, u.ID)
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
	assert.Equal(t, u.Username, got.Username)
	assert.Equal(t, u.PasswordHash, got.PasswordHash)
}

func TestUserCreate_DuplicateUsername(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)

	require.NoError(t, s.Create(ctx, newUser("alice")))

	dup := newUser("alice")
	dup.ID = "other-id"
	assert.ErrorIs(t, s.Create(ctx, dup), auth.ErrUserAlreadyExists)
}

func TestUserCreate_DuplicateOIDCIdentity(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)

	u1 := newUser("alice")
	u1.OIDCIssuer = "https://issuer.example"
	u1.OIDCSubject = "sub-1"
	require.NoError(t, s.Create(ctx, u1))

	u2 := newUser("bob")
	u2.OIDCIssuer = "https://issuer.example"
	u2.OIDCSubject = "sub-1"
	assert.ErrorIs(t, s.Create(ctx, u2), auth.ErrOIDCIdentityAlreadyExists)
}

func TestUserCreate_DuplicateTrustedProxyIdentity(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)

	u1 := newUser("alice")
	u1.AuthProvider = auth.AuthProviderProxy
	u1.TrustedProxySource = "edge-a"
	u1.TrustedProxyUser = "opaque-user"
	require.NoError(t, s.Create(ctx, u1))

	u2 := newUser("bob")
	u2.AuthProvider = auth.AuthProviderProxy
	u2.TrustedProxySource = "edge-a"
	u2.TrustedProxyUser = "opaque-user"
	assert.ErrorIs(t, s.Create(ctx, u2), auth.ErrTrustedProxyIdentityAlreadyExists)
}

func TestUserCreate_AllowsSameTrustedProxyUserFromDifferentSources(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)

	first := newUser("alice")
	first.AuthProvider = auth.AuthProviderProxy
	first.TrustedProxySource = "edge-a"
	first.TrustedProxyUser = "opaque-user"
	require.NoError(t, s.Create(ctx, first))

	second := newUser("bob")
	second.AuthProvider = auth.AuthProviderProxy
	second.TrustedProxySource = "edge-b"
	second.TrustedProxyUser = "opaque-user"
	require.NoError(t, s.Create(ctx, second))

	got, err := s.GetByTrustedProxyIdentity(ctx, "edge-a", "opaque-user")
	require.NoError(t, err)
	assert.Equal(t, first.ID, got.ID)
	got, err = s.GetByTrustedProxyIdentity(ctx, "edge-b", "opaque-user")
	require.NoError(t, err)
	assert.Equal(t, second.ID, got.ID)
	_, err = s.GetByTrustedProxyIdentity(ctx, "", "opaque-user")
	assert.ErrorIs(t, err, auth.ErrTrustedProxyIdentityNotFound)
}

func TestUserCreate_ReportsTrustedIdentityConflictBeforeUsernameConflict(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u1 := newUser("same-name")
	u1.AuthProvider = auth.AuthProviderProxy
	u1.TrustedProxyUser = "same-identity"
	require.NoError(t, s.Create(ctx, u1))
	u2 := newUser("same-name")
	u2.ID = "different-id"
	u2.AuthProvider = auth.AuthProviderProxy
	u2.TrustedProxyUser = "same-identity"

	assert.ErrorIs(t, s.Create(ctx, u2), auth.ErrTrustedProxyIdentityAlreadyExists)
}

func TestUserGetByID_NotFound(t *testing.T) {
	ctx := context.Background()
	_, err := newUserStore(t).GetByID(ctx, "missing")
	assert.ErrorIs(t, err, auth.ErrUserNotFound)
}

func TestUserGetByUsername(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("bob")
	require.NoError(t, s.Create(ctx, u))

	got, err := s.GetByUsername(ctx, "bob")
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
}

func TestUserGetByUsername_NotFound(t *testing.T) {
	ctx := context.Background()
	_, err := newUserStore(t).GetByUsername(ctx, "nobody")
	assert.ErrorIs(t, err, auth.ErrUserNotFound)
}

func TestUserGetByOIDCIdentity(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("carol")
	u.OIDCIssuer = "https://accounts.example.com"
	u.OIDCSubject = "sub-carol"
	require.NoError(t, s.Create(ctx, u))

	got, err := s.GetByOIDCIdentity(ctx, "https://accounts.example.com", "sub-carol")
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
}

func TestUserGetByOIDCIdentity_NotFound(t *testing.T) {
	ctx := context.Background()
	_, err := newUserStore(t).GetByOIDCIdentity(ctx, "https://x.example", "unknown")
	assert.ErrorIs(t, err, auth.ErrOIDCIdentityNotFound)
}

func TestUserGetByTrustedProxyIdentity(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("proxy-user")
	u.AuthProvider = auth.AuthProviderProxy
	u.TrustedProxySource = "edge-a"
	u.TrustedProxyUser = "opaque-proxy-id"
	require.NoError(t, s.Create(ctx, u))

	got, err := s.GetByTrustedProxyIdentity(ctx, "edge-a", "opaque-proxy-id")
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
	assert.Equal(t, "edge-a", got.TrustedProxySource)
	_, err = s.GetByTrustedProxyIdentity(ctx, "edge-b", "opaque-proxy-id")
	assert.ErrorIs(t, err, auth.ErrTrustedProxyIdentityNotFound)
}

func TestUserGetByTrustedProxyIdentity_NotFound(t *testing.T) {
	ctx := context.Background()
	_, err := newUserStore(t).GetByTrustedProxyIdentity(ctx, "", "unknown")
	assert.ErrorIs(t, err, auth.ErrTrustedProxyIdentityNotFound)
}

func TestUserList(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	for _, name := range []string{"u1", "u2", "u3"} {
		require.NoError(t, s.Create(ctx, newUser(name)))
	}
	list, err := s.List(ctx)
	require.NoError(t, err)
	assert.Len(t, list, 3)
}

func TestUserUpdate(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("dave")
	require.NoError(t, s.Create(ctx, u))

	u.PasswordHash = "new-hash"
	require.NoError(t, s.Update(ctx, u))

	got, err := s.GetByID(ctx, u.ID)
	require.NoError(t, err)
	assert.Equal(t, "new-hash", got.PasswordHash)
}

func TestUserUpdate_NotFound(t *testing.T) {
	ctx := context.Background()
	assert.ErrorIs(t, newUserStore(t).Update(ctx, newUser("ghost")), auth.ErrUserNotFound)
}

func TestUserUpdate_UsernameChange(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("eve")
	require.NoError(t, s.Create(ctx, u))

	u.Username = "eve-renamed"
	require.NoError(t, s.Update(ctx, u))

	_, err := s.GetByUsername(ctx, "eve")
	assert.ErrorIs(t, err, auth.ErrUserNotFound)

	got, err := s.GetByUsername(ctx, "eve-renamed")
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
}

func TestUserUpdate_UsernameConflict(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	require.NoError(t, s.Create(ctx, newUser("frank")))
	g := newUser("grace")
	require.NoError(t, s.Create(ctx, g))

	g.Username = "frank"
	assert.ErrorIs(t, s.Update(ctx, g), auth.ErrUserAlreadyExists)
}

func TestUserUpdate_OIDCIdentityChange(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("heidi")
	u.OIDCIssuer = "https://a.example"
	u.OIDCSubject = "old-sub"
	require.NoError(t, s.Create(ctx, u))

	u.OIDCIssuer = "https://a.example"
	u.OIDCSubject = "new-sub"
	require.NoError(t, s.Update(ctx, u))

	_, err := s.GetByOIDCIdentity(ctx, "https://a.example", "old-sub")
	assert.ErrorIs(t, err, auth.ErrOIDCIdentityNotFound)

	got, err := s.GetByOIDCIdentity(ctx, "https://a.example", "new-sub")
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
}

func TestUserUpdate_TrustedProxyIdentityIsImmutable(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("proxy-renamed")
	u.AuthProvider = auth.AuthProviderProxy
	u.TrustedProxyUser = "old-identity"
	require.NoError(t, s.Create(ctx, u))

	u.TrustedProxyUser = "new-identity"
	assert.ErrorIs(t, s.Update(ctx, u), auth.ErrTrustedProxyIdentityImmutable)

	got, err := s.GetByTrustedProxyIdentity(ctx, "", "old-identity")
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
	_, err = s.GetByTrustedProxyIdentity(ctx, "", "new-identity")
	assert.ErrorIs(t, err, auth.ErrTrustedProxyIdentityNotFound)
}

func TestUserUpdate_TrustedProxySourceIsImmutable(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("proxy-source")
	u.AuthProvider = auth.AuthProviderProxy
	u.TrustedProxySource = "edge-a"
	u.TrustedProxyUser = "stable-identity"
	require.NoError(t, s.Create(ctx, u))

	u.TrustedProxySource = "edge-b"
	assert.ErrorIs(t, s.Update(ctx, u), auth.ErrTrustedProxyIdentityImmutable)

	got, err := s.GetByTrustedProxyIdentity(ctx, "edge-a", "stable-identity")
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
	_, err = s.GetByTrustedProxyIdentity(ctx, "edge-b", "stable-identity")
	assert.ErrorIs(t, err, auth.ErrTrustedProxyIdentityNotFound)
}

func TestUserUpdate_TrustedProxyProviderCannotBeRemoved(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("proxy-provider")
	u.AuthProvider = auth.AuthProviderProxy
	u.TrustedProxyUser = "stable-identity"
	require.NoError(t, s.Create(ctx, u))

	u.AuthProvider = auth.AuthProviderBuiltin
	u.TrustedProxyUser = ""
	assert.ErrorIs(t, s.Update(ctx, u), auth.ErrTrustedProxyIdentityImmutable)

	got, err := s.GetByTrustedProxyIdentity(ctx, "", "stable-identity")
	require.NoError(t, err)
	assert.Equal(t, auth.AuthProviderProxy, got.AuthProvider)
}

func TestUserPatchPreservesUnspecifiedAuthorization(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("proxy-patch")
	u.AuthProvider = auth.AuthProviderProxy
	u.TrustedProxySource = "edge-a"
	u.TrustedProxyUser = "patch-identity"
	require.NoError(t, s.Create(ctx, u))

	_, err := s.SyncAuthorization(ctx, u.ID, auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}, nil)
	require.NoError(t, err)
	username := "proxy-renamed"
	patched, err := s.Patch(ctx, u.ID, auth.UserPatch{Username: &username})
	require.NoError(t, err)
	assert.Equal(t, username, patched.Username)
	assert.Equal(t, auth.RoleViewer, patched.Role)
	assert.False(t, patched.WorkspaceAccess.All)
	assert.Empty(t, patched.WorkspaceAccess.Grants)
	assert.Equal(t, "edge-a", patched.TrustedProxySource)
	assert.Equal(t, "patch-identity", patched.TrustedProxyUser)
	assert.Equal(t, u.PasswordHash, patched.PasswordHash)
}

// Namespace grants stay when other authorization fields change.
func TestUserKeepsNamespaceGrants(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("granted")
	grants := []auth.NamespaceGrant{{NamespaceID: "namespace-a", Role: auth.RoleManager}}
	u.NamespaceGrants = grants
	require.NoError(t, s.Create(ctx, u))

	role := auth.RoleOperator
	_, err := s.Patch(ctx, u.ID, auth.UserPatch{Role: &role})
	require.NoError(t, err)
	result, err := s.SyncAuthorization(ctx, u.ID, auth.RoleViewer, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, grants, result.User.NamespaceGrants)

	got, err := s.GetByID(ctx, u.ID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, got.Role)
	assert.Equal(t, grants, got.NamespaceGrants)
}

func TestUserSyncAuthorizationSetsNamespaceGrants(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("mapped")
	u.Role = auth.RoleViewer
	before := []auth.NamespaceGrant{{NamespaceID: "namespace-a", Role: auth.RoleManager}}
	u.NamespaceGrants = before
	require.NoError(t, s.Create(ctx, u))

	mapped := []auth.NamespaceGrant{
		{NamespaceID: "namespace-b", Role: auth.RoleViewer},
		{NamespaceID: "namespace-a", Role: auth.RoleOperator},
	}
	result, err := s.SyncAuthorization(ctx, u.ID, auth.RoleViewer, nil, &mapped)
	require.NoError(t, err)
	assert.True(t, result.Changed)
	assert.Equal(t, before, result.PreviousNamespaceGrants)
	assert.Equal(t, mapped, result.User.NamespaceGrants)

	reordered := []auth.NamespaceGrant{mapped[1], mapped[0]}
	result, err = s.SyncAuthorization(ctx, u.ID, auth.RoleViewer, nil, &reordered)
	require.NoError(t, err)
	assert.False(t, result.Changed, "grants in another order are the same grants")

	result, err = s.SyncAuthorization(ctx, u.ID, auth.RoleViewer, nil, &[]auth.NamespaceGrant{})
	require.NoError(t, err)
	assert.True(t, result.Changed)
	got, err := s.GetByID(ctx, u.ID)
	require.NoError(t, err)
	assert.Empty(t, got.NamespaceGrants)
}

func TestUserSyncAuthorizationPreservesAdministrativeFields(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("proxy-original")
	u.AuthProvider = auth.AuthProviderProxy
	u.TrustedProxySource = "edge-a"
	u.TrustedProxyUser = "stable-identity"
	u.Role = auth.RoleViewer
	require.NoError(t, s.Create(ctx, u))

	u.Username = "proxy-renamed"
	require.NoError(t, s.Update(ctx, u))
	result, err := s.SyncAuthorization(ctx, u.ID, auth.RoleOperator, &auth.WorkspaceAccess{
		Grants: []auth.WorkspaceGrant{{Workspace: "payments", Role: auth.RoleDeveloper}},
	}, nil)
	require.NoError(t, err)
	assert.True(t, result.Changed)
	assert.Equal(t, auth.RoleViewer, result.PreviousRole)
	assert.True(t, auth.WorkspaceAccessEqual(auth.AllWorkspaceAccess(), result.PreviousWorkspaceAccess))
	updated := result.User
	assert.Equal(t, "proxy-renamed", updated.Username)
	assert.Equal(t, "edge-a", updated.TrustedProxySource)
	assert.Equal(t, "stable-identity", updated.TrustedProxyUser)
	assert.Equal(t, auth.RoleOperator, updated.Role)
	assert.Equal(t, &auth.WorkspaceAccess{
		Grants: []auth.WorkspaceGrant{{Workspace: "payments", Role: auth.RoleDeveloper}},
	}, updated.WorkspaceAccess)
}

func TestUserSyncAuthorizationPreservesWorkspaceAccessWhenUnmanaged(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("oidc-role-only")
	u.Role = auth.RoleViewer
	u.WorkspaceAccess = &auth.WorkspaceAccess{
		Grants: []auth.WorkspaceGrant{{Workspace: "payments", Role: auth.RoleDeveloper}},
	}
	require.NoError(t, s.Create(ctx, u))

	result, err := s.SyncAuthorization(ctx, u.ID, auth.RoleViewer, nil, nil)
	require.NoError(t, err)
	assert.False(t, result.Changed)
	updated := result.User
	assert.Equal(t, u.WorkspaceAccess, updated.WorkspaceAccess)
}

func TestUserSyncAuthorizationRejectsDisabledUser(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("proxy-disabled")
	u.AuthProvider = auth.AuthProviderProxy
	u.TrustedProxyUser = "disabled-identity"
	u.IsDisabled = true
	require.NoError(t, s.Create(ctx, u))

	result, err := s.SyncAuthorization(ctx, u.ID, auth.RoleViewer, auth.AllWorkspaceAccess(), nil)
	assert.Nil(t, result.User)
	assert.ErrorIs(t, err, auth.ErrUserDisabled)

	stored, err := s.GetByID(ctx, u.ID)
	require.NoError(t, err)
	assert.True(t, stored.IsDisabled)
	assert.Equal(t, auth.RoleAdmin, stored.Role)
}

func TestUserCreate_ValidatesTrustedProxyProviderAndIdentity(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)

	missingIdentity := newUser("missing-identity")
	missingIdentity.AuthProvider = auth.AuthProviderProxy
	assert.ErrorIs(t, s.Create(ctx, missingIdentity), auth.ErrInvalidTrustedProxyIdentity)

	wrongProvider := newUser("wrong-provider")
	wrongProvider.TrustedProxyUser = "opaque-id"
	assert.ErrorIs(t, s.Create(ctx, wrongProvider), auth.ErrInvalidTrustedProxyIdentity)

	wrongProviderSource := newUser("wrong-provider-source")
	wrongProviderSource.TrustedProxySource = "edge-a"
	assert.ErrorIs(t, s.Create(ctx, wrongProviderSource), auth.ErrInvalidTrustedProxyIdentity)

	mixedIdentity := newUser("mixed-identity")
	mixedIdentity.AuthProvider = auth.AuthProviderProxy
	mixedIdentity.TrustedProxyUser = "opaque-id"
	mixedIdentity.OIDCIssuer = "https://issuer.example"
	assert.ErrorIs(t, s.Create(ctx, mixedIdentity), auth.ErrInvalidTrustedProxyIdentity)
}

func TestUserDelete(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("ivan")
	u.OIDCIssuer = "https://b.example"
	u.OIDCSubject = "ivan-sub"
	require.NoError(t, s.Create(ctx, u))

	require.NoError(t, s.Delete(ctx, u.ID))

	_, err := s.GetByID(ctx, u.ID)
	assert.ErrorIs(t, err, auth.ErrUserNotFound)

	_, err = s.GetByUsername(ctx, "ivan")
	assert.ErrorIs(t, err, auth.ErrUserNotFound)

	_, err = s.GetByOIDCIdentity(ctx, "https://b.example", "ivan-sub")
	assert.ErrorIs(t, err, auth.ErrOIDCIdentityNotFound)

}

func TestUserDelete_TrustedProxyIdentity(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)
	u := newUser("proxy-delete")
	u.AuthProvider = auth.AuthProviderProxy
	u.TrustedProxySource = "edge-a"
	u.TrustedProxyUser = "delete-identity"
	require.NoError(t, s.Create(ctx, u))

	require.NoError(t, s.Delete(ctx, u.ID))
	_, err := s.GetByTrustedProxyIdentity(ctx, "edge-a", "delete-identity")
	assert.ErrorIs(t, err, auth.ErrTrustedProxyIdentityNotFound)
}

func TestUserDelete_NotFound(t *testing.T) {
	ctx := context.Background()
	assert.ErrorIs(t, newUserStore(t).Delete(ctx, "nope"), auth.ErrUserNotFound)
}

func TestUserCount(t *testing.T) {
	ctx := context.Background()
	s := newUserStore(t)

	n, err := s.Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)

	require.NoError(t, s.Create(ctx, newUser("j1")))
	require.NoError(t, s.Create(ctx, newUser("j2")))

	n, err = s.Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(2), n)

	require.NoError(t, s.Delete(ctx, "id-j1"))
	n, err = s.Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
}

func TestUserIndexRebuiltOnStartup(t *testing.T) {
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("users")

	s1, err := store.NewUserStore(col)
	require.NoError(t, err)
	require.NoError(t, s1.Create(ctx, newUser("kate")))
	leo := newUser("leo")
	leo.AuthProvider = auth.AuthProviderProxy
	leo.TrustedProxySource = "edge-a"
	leo.TrustedProxyUser = "leo-proxy-id"
	require.NoError(t, s1.Create(ctx, leo))
	maya := newUser("maya")
	maya.AuthProvider = auth.AuthProviderProxy
	maya.TrustedProxySource = "edge-b"
	maya.TrustedProxyUser = "leo-proxy-id"
	require.NoError(t, s1.Create(ctx, maya))

	s2, err := store.NewUserStore(col)
	require.NoError(t, err)

	got, err := s2.GetByUsername(ctx, "kate")
	require.NoError(t, err)
	assert.Equal(t, "id-kate", got.ID)
	got, err = s2.GetByTrustedProxyIdentity(ctx, "edge-a", "leo-proxy-id")
	require.NoError(t, err)
	assert.Equal(t, "id-leo", got.ID)
	got, err = s2.GetByTrustedProxyIdentity(ctx, "edge-b", "leo-proxy-id")
	require.NoError(t, err)
	assert.Equal(t, "id-maya", got.ID)

	n, err := s2.Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(3), n)
}

func TestUserIndexRebuildRejectsDuplicateTrustedProxyIdentity(t *testing.T) {
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("users")
	now := time.Now().UTC()
	for _, username := range []string{"first", "second"} {
		user := newUser(username)
		user.AuthProvider = auth.AuthProviderProxy
		user.TrustedProxySource = "edge-a"
		user.TrustedProxyUser = "duplicate-identity"
		data, err := persis.Encode(user.ToStorage())
		require.NoError(t, err)
		require.NoError(t, col.Put(ctx, &persis.Record{
			ID: user.ID, Data: data, CreatedAt: now, UpdatedAt: now,
		}))
	}

	_, err := store.NewUserStore(col)
	assert.ErrorIs(t, err, auth.ErrTrustedProxyIdentityAlreadyExists)
}

// Removing either of two records that share a username must keep the other
// one reachable by that username. Login starts on id-b, the later record.
func TestUserDuplicateCleanupKeepsLogin(t *testing.T) {
	deleteUser := func(id string) func(t *testing.T, s *store.UserStore) {
		return func(t *testing.T, s *store.UserStore) {
			require.NoError(t, s.Delete(context.Background(), id))
		}
	}
	renameUser := func(id string) func(t *testing.T, s *store.UserStore) {
		return func(t *testing.T, s *store.UserStore) {
			username := "admin-old"
			_, err := s.Patch(context.Background(), id, auth.UserPatch{Username: &username})
			require.NoError(t, err)
		}
	}
	tests := []struct {
		name   string
		remove func(t *testing.T, s *store.UserStore)
		want   string
	}{
		{"DeleteOther", deleteUser("id-a"), "id-b"},
		{"RenameOther", renameUser("id-a"), "id-b"},
		{"DeleteLogin", deleteUser("id-b"), "id-a"},
		{"RenameLogin", renameUser("id-b"), "id-a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			col := testutil.NewMemoryBackend().Collection("users")
			putDuplicateAdmins(t, col)

			s, err := store.NewUserStore(col)
			require.NoError(t, err)
			tt.remove(t, s)

			got, err := s.GetByUsername(ctx, "admin")
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.ID)
		})
	}
}

// A delete that cannot find the remaining duplicate must fail before writing,
// so the record and its login stay in place.
func TestUserDuplicateDeleteFailsBeforeWrite(t *testing.T) {
	ctx := context.Background()
	col := &failingUserCollection{Collection: testutil.NewMemoryBackend().Collection("users")}
	putDuplicateAdmins(t, col)
	s, err := store.NewUserStore(col)
	require.NoError(t, err)

	col.listErr = errors.New("list failed")
	assert.Error(t, s.Delete(ctx, "id-b"))
	col.listErr = nil

	got, err := s.GetByUsername(ctx, "admin")
	require.NoError(t, err)
	assert.Equal(t, "id-b", got.ID)
}

// Two stores on one collection stand in for two server processes sharing a
// users directory; each builds its index before the other writes.
func TestUserCreateSeesOtherStore(t *testing.T) {
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("users")
	s1, err := store.NewUserStore(col)
	require.NoError(t, err)
	s2, err := store.NewUserStore(col)
	require.NoError(t, err)

	require.NoError(t, s1.Create(ctx, newUser("alice")))

	dup := newUser("alice")
	dup.ID = "id-alice-2"
	assert.ErrorIs(t, s2.Create(ctx, dup), auth.ErrUserAlreadyExists)
}

func TestUserCountSeesOtherStore(t *testing.T) {
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("users")
	s1, err := store.NewUserStore(col)
	require.NoError(t, err)
	s2, err := store.NewUserStore(col)
	require.NoError(t, err)

	require.NoError(t, s1.Create(ctx, newUser("admin")))

	n, err := s2.Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	got, err := s2.GetByUsername(ctx, "admin")
	require.NoError(t, err)
	assert.Equal(t, "id-admin", got.ID)
}

// putDuplicateAdmins stores two "admin" records; login uses id-b, the later one.
func putDuplicateAdmins(t *testing.T, col persis.Collection) {
	t.Helper()
	older := newUser("admin")
	older.ID = "id-a"
	older.CreatedAt = time.Now().UTC().Add(-2 * time.Hour)
	putUserRecord(t, col, older)
	newer := newUser("admin")
	newer.ID = "id-b"
	newer.CreatedAt = time.Now().UTC().Add(-time.Hour)
	putUserRecord(t, col, newer)
}

// putUserRecord writes u straight to col, bypassing the store's uniqueness
// checks, to reproduce records left by another process.
func putUserRecord(t *testing.T, col persis.Collection, u *auth.User) {
	t.Helper()
	data, err := persis.Encode(u.ToStorage())
	require.NoError(t, err)
	require.NoError(t, col.Put(context.Background(), &persis.Record{
		ID: u.ID, Data: data, CreatedAt: u.CreatedAt, UpdatedAt: u.CreatedAt,
	}))
}

type failingUserCollection struct {
	persis.Collection
	putErr    error
	deleteErr error
	listErr   error
}

func (c *failingUserCollection) Put(ctx context.Context, record *persis.Record) error {
	if c.putErr != nil {
		return c.putErr
	}
	return c.Collection.Put(ctx, record)
}

func (c *failingUserCollection) Delete(ctx context.Context, id string) error {
	if c.deleteErr != nil {
		return c.deleteErr
	}
	return c.Collection.Delete(ctx, id)
}

func (c *failingUserCollection) List(ctx context.Context, q persis.ListQuery) (*persis.Page, error) {
	if c.listErr != nil {
		return nil, c.listErr
	}
	return c.Collection.List(ctx, q)
}

func TestUserTrustedProxyIndexChangesOnlyAfterPersistence(t *testing.T) {
	ctx := context.Background()
	collection := &failingUserCollection{
		Collection: testutil.NewMemoryBackend().Collection("users"),
	}
	userStore, err := store.NewUserStore(collection)
	require.NoError(t, err)
	user := newUser("proxy-index")
	user.AuthProvider = auth.AuthProviderProxy
	user.TrustedProxySource = "edge-a"
	user.TrustedProxyUser = "proxy-index-identity"

	collection.putErr = errors.New("put failed")
	assert.Error(t, userStore.Create(ctx, user))
	_, err = userStore.GetByTrustedProxyIdentity(ctx, user.TrustedProxySource, user.TrustedProxyUser)
	assert.ErrorIs(t, err, auth.ErrTrustedProxyIdentityNotFound)

	collection.putErr = nil
	require.NoError(t, userStore.Create(ctx, user))
	collection.deleteErr = errors.New("delete failed")
	assert.Error(t, userStore.Delete(ctx, user.ID))
	got, err := userStore.GetByTrustedProxyIdentity(ctx, user.TrustedProxySource, user.TrustedProxyUser)
	require.NoError(t, err)
	assert.Equal(t, user.ID, got.ID)
}

// writeAfterReadCollection runs onRead once, right after a Get, so a write
// from another server lands between a store's read and its write.
type writeAfterReadCollection struct {
	persis.Collection
	onRead func()
}

func (c *writeAfterReadCollection) Get(ctx context.Context, id string) (*persis.Record, error) {
	rec, err := c.Collection.Get(ctx, id)
	if hook := c.onRead; hook != nil {
		c.onRead = nil
		hook()
	}
	return rec, err
}

// newUserStoresSharingCollection returns two stores over one collection, as
// two servers sharing a data directory see it, and the first store's
// collection for injecting a write after its read.
func newUserStoresSharingCollection(t *testing.T, user *auth.User) (*store.UserStore, *store.UserStore, *writeAfterReadCollection) {
	t.Helper()
	backend := testutil.NewMemoryBackend()
	col := &writeAfterReadCollection{Collection: backend.Collection("users")}
	first, err := store.NewUserStore(col)
	require.NoError(t, err)
	require.NoError(t, first.Create(context.Background(), user))
	second, err := store.NewUserStore(backend.Collection("users"))
	require.NoError(t, err)
	return first, second, col
}

// A password change keeps a role change that another server writes between
// the change's read and its write.
func TestUserPatchKeepsConcurrentChange(t *testing.T) {
	ctx := context.Background()
	user := newUser("bob")
	user.Role = auth.RoleViewer
	first, second, col := newUserStoresSharingCollection(t, user)

	admin := auth.RoleAdmin
	col.onRead = func() {
		_, err := second.Patch(ctx, user.ID, auth.UserPatch{Role: &admin})
		require.NoError(t, err)
	}
	hash := "new-hash"
	_, err := first.Patch(ctx, user.ID, auth.UserPatch{PasswordHash: &hash})
	require.NoError(t, err)

	got, err := second.GetByID(ctx, user.ID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleAdmin, got.Role)
	assert.Equal(t, hash, got.PasswordHash)
}

// An authorization sync keeps a change that another server writes between
// the sync's read and its write.
func TestUserSyncAuthorizationKeepsConcurrentChange(t *testing.T) {
	ctx := context.Background()
	user := newUser("bob")
	first, second, col := newUserStoresSharingCollection(t, user)

	hash := "new-hash"
	col.onRead = func() {
		_, err := second.Patch(ctx, user.ID, auth.UserPatch{PasswordHash: &hash})
		require.NoError(t, err)
	}
	result, err := first.SyncAuthorization(ctx, user.ID, auth.RoleViewer, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleAdmin, result.PreviousRole)

	got, err := second.GetByID(ctx, user.ID)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, got.Role)
	assert.Equal(t, hash, got.PasswordHash)
}
