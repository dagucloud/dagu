// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const ownerCapProject = "intraday-id"

// projectsOnly is workspace access that leaves no server-wide role.
func projectsOnly() *auth.WorkspaceAccess {
	return &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}
}

// createOwner stores an enabled user whose only roles are grants.
func createOwner(t *testing.T, svc *Service, grants ...auth.ProjectGrant) *auth.User {
	t.Helper()
	owner := auth.NewUser("alice", "unused-password-hash", auth.RoleViewer)
	owner.WorkspaceAccess = projectsOnly()
	owner.ProjectGrants = grants
	require.NoError(t, svc.store.Create(context.Background(), owner))
	return owner
}

// createOwnedKey creates a key of owner whose only roles are grants.
func createOwnedKey(t *testing.T, svc *Service, owner *auth.User, grants ...auth.ProjectGrant) *CreateAPIKeyResult {
	t.Helper()
	result, err := svc.CreateAPIKey(context.Background(), CreateAPIKeyInput{
		Name:             "alice-laptop",
		Role:             auth.RoleViewer,
		WorkspaceAccess:  projectsOnly(),
		ProjectGrants:    grants,
		AttributionClass: auth.APIKeyAttributionUserOwned,
		OwnerUserID:      owner.ID,
	}, "admin-id")
	require.NoError(t, err)
	return result
}

// roleIn returns the role a validated key has in the project.
func roleIn(key *auth.APIKey, projectID string) auth.Role {
	return auth.RoleInProject(auth.ServerRole(key.Role, key.WorkspaceAccess), key.ProjectGrants, projectID)
}

func grantOn(role auth.Role) auth.ProjectGrant {
	return auth.ProjectGrant{ProjectID: ownerCapProject, Role: role}
}

// A user's key wider than its owner in a project runs with the owner's role
// there.
func TestValidateAPIKeyOwnerCap(t *testing.T) {
	t.Parallel()
	svc, _ := setupTestServiceWithAPIKeys(t)
	owner := createOwner(t, svc, grantOn(auth.RoleViewer))
	created := createOwnedKey(t, svc, owner, grantOn(auth.RoleDeveloper))

	key, err := svc.ValidateAPIKey(context.Background(), created.FullKey)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, roleIn(key, ownerCapProject))
}

// The owner is read on every request: lowering the owner lowers the key at
// once, and raising the owner restores the key up to its own role, which
// stays stored as it was.
func TestValidateAPIKeyFollowsOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _ := setupTestServiceWithAPIKeys(t)
	owner := createOwner(t, svc, grantOn(auth.RoleDeveloper))
	created := createOwnedKey(t, svc, owner, grantOn(auth.RoleDeveloper))
	setOwner := func(role auth.Role) {
		grants := []auth.ProjectGrant{grantOn(role)}
		_, err := svc.UpdateUser(ctx, owner.ID, UpdateUserInput{ProjectGrants: &grants})
		require.NoError(t, err)
	}

	for _, step := range []struct {
		owner, want auth.Role
	}{
		{auth.RoleDeveloper, auth.RoleDeveloper},
		{auth.RoleViewer, auth.RoleViewer},
		{auth.RoleManager, auth.RoleDeveloper},
	} {
		setOwner(step.owner)
		key, err := svc.ValidateAPIKey(ctx, created.FullKey)
		require.NoError(t, err)
		assert.Equal(t, step.want, roleIn(key, ownerCapProject), "owner %s", step.owner)
	}

	stored, err := svc.apiKeyStore.GetByID(ctx, created.APIKey.ID)
	require.NoError(t, err)
	assert.Equal(t, []auth.ProjectGrant{grantOn(auth.RoleDeveloper)}, stored.ProjectGrants)
}

// A key whose owner has only the fallback grant in a project has the
// fallback grant there, whatever the key's own role there.
func TestValidateAPIKeyOwnerFallback(t *testing.T) {
	t.Parallel()
	svc, _ := setupTestServiceWithAPIKeys(t)
	owner := createOwner(t, svc, auth.ProjectGrant{ProjectID: ownerCapProject, Role: auth.RoleViewer, Fallback: true})
	created := createOwnedKey(t, svc, owner, grantOn(auth.RoleDeveloper))

	key, err := svc.ValidateAPIKey(context.Background(), created.FullKey)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, roleIn(key, ownerCapProject))
	assert.True(t, auth.FallbackOnlyIn(auth.ServerRole(key.Role, key.WorkspaceAccess), key.ProjectGrants, ownerCapProject))
}

// A grant the owner has through a group counts toward the owner's role.
// Sign-in through OIDC or proxy authentication stores the grants that the
// user's groups map to on the user, as SyncAuthorization does here.
func TestValidateAPIKeyOwnerGroupGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _ := setupTestServiceWithAPIKeys(t)
	owner := createOwner(t, svc)
	created := createOwnedKey(t, svc, owner, grantOn(auth.RoleDeveloper))
	groupGrants := []auth.ProjectGrant{grantOn(auth.RoleOperator)}
	_, err := svc.store.(*persiststore.UserStore).SyncAuthorization(ctx, owner.ID, auth.RoleViewer, projectsOnly(), &groupGrants)
	require.NoError(t, err)

	key, err := svc.ValidateAPIKey(ctx, created.FullKey)
	require.NoError(t, err)
	assert.Equal(t, auth.RoleOperator, roleIn(key, ownerCapProject))
}

// The effective access that reads of a user's key answer is the access its
// validation applies, and the key's own access stays as it was set.
func TestAPIKeyEffectiveAccessMatchesValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _ := setupTestServiceWithAPIKeys(t)
	owner := createOwner(t, svc, grantOn(auth.RoleOperator))
	created := createOwnedKey(t, svc, owner, grantOn(auth.RoleManager))

	validated, err := svc.ValidateAPIKey(ctx, created.FullKey)
	require.NoError(t, err)
	want := &auth.APIKeyAccess{
		Role:            validated.Role,
		WorkspaceAccess: validated.WorkspaceAccess,
		ProjectGrants:   validated.ProjectGrants,
	}

	got, err := svc.GetAPIKey(ctx, created.APIKey.ID)
	require.NoError(t, err)
	assert.Equal(t, want, got.EffectiveAccess)
	assert.Equal(t, []auth.ProjectGrant{grantOn(auth.RoleManager)}, got.ProjectGrants)

	listed, err := svc.ListAPIKeys(ctx)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, want, listed[0].EffectiveAccess)
	assert.Equal(t, want, created.APIKey.EffectiveAccess)
}
