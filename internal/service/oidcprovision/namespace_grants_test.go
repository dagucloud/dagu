// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package oidcprovision

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/service/authmapping"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProcessLogin_MapsNamespaceGrants(t *testing.T) {
	ctx := context.Background()
	registry := namespaceregistry.New(t.TempDir())
	payments, err := registry.Create(ctx, namespace.CreateInput{Name: "payments"})
	require.NoError(t, err)

	store := newMockUserStore()
	svc, err := New(store, Config{
		Issuer:      "https://issuer.example.com",
		AutoSignup:  true,
		DefaultRole: auth.RoleManager,
		RoleMapping: RoleMapperConfig{
			DefaultRole: auth.RoleManager,
			Namespaces:  registry,
			NamespaceMappings: map[string][]authmapping.NamespaceGrantConfig{
				"payments-team": {{Namespace: "payments", Role: auth.RoleDeveloper}},
			},
			DefaultNamespaceAccess: authmapping.DefaultWorkspaceAccessNone,
		},
	})
	require.NoError(t, err)
	claims := OIDCClaims{
		Subject:   "subject",
		Email:     "dev@example.com",
		RawClaims: map[string]any{"groups": []any{"payments-team"}},
	}

	user, isNew, err := svc.ProcessLogin(ctx, claims)
	require.NoError(t, err)
	assert.True(t, isNew)
	assert.Equal(t, auth.RoleViewer, user.Role)
	assert.Equal(t, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}, user.WorkspaceAccess)
	assert.Equal(t, []auth.NamespaceGrant{{NamespaceID: payments.ID, Role: auth.RoleDeveloper}}, user.NamespaceGrants)
	assert.Equal(t, auth.RoleDeveloper, auth.RoleInNamespace(auth.RoleNone, user.NamespaceGrants, payments.ID))

	// Leaving the group removes the grant at the next login.
	claims.RawClaims = map[string]any{"groups": []any{"other"}}
	user, _, err = svc.ProcessLogin(ctx, claims)
	require.NoError(t, err)
	assert.Empty(t, user.NamespaceGrants)
	stored, err := store.GetByID(ctx, user.ID)
	require.NoError(t, err)
	assert.Empty(t, stored.NamespaceGrants)
}

// A role from role_attribute_path is the server-wide role and keeps the
// namespace grants, as a role from group_mappings does.
func TestProcessLogin_RoleAttributePathKeepsNamespaceGrants(t *testing.T) {
	ctx := context.Background()
	registry := namespaceregistry.New(t.TempDir())
	payments, err := registry.Create(ctx, namespace.CreateInput{Name: "payments"})
	require.NoError(t, err)

	svc, err := New(newMockUserStore(), Config{
		Issuer:      "https://issuer.example.com",
		AutoSignup:  true,
		DefaultRole: auth.RoleViewer,
		RoleMapping: RoleMapperConfig{
			DefaultRole:       auth.RoleViewer,
			RoleAttributePath: ".dagu_role",
			Namespaces:        registry,
			NamespaceMappings: map[string][]authmapping.NamespaceGrantConfig{
				"payments-team": {{Namespace: "payments", Role: auth.RoleManager}},
			},
			DefaultNamespaceAccess: authmapping.DefaultWorkspaceAccessNone,
		},
	})
	require.NoError(t, err)

	user, _, err := svc.ProcessLogin(ctx, OIDCClaims{
		Subject:   "subject",
		Email:     "lead@example.com",
		RawClaims: map[string]any{"groups": []any{"payments-team"}, "dagu_role": "operator"},
	})
	require.NoError(t, err)
	assert.Equal(t, auth.RoleOperator, user.Role)
	assert.True(t, auth.NormalizeWorkspaceAccess(user.WorkspaceAccess).All)
	assert.Equal(t, []auth.NamespaceGrant{{NamespaceID: payments.ID, Role: auth.RoleManager}}, user.NamespaceGrants)
}

// Without a namespace registry, login leaves namespace grants as stored.
func TestProcessLogin_KeepsNamespaceGrantsWithoutRegistry(t *testing.T) {
	ctx := context.Background()
	store := newMockUserStore()
	grants := []auth.NamespaceGrant{{NamespaceID: "namespace-a", Role: auth.RoleManager}}
	require.NoError(t, store.Create(ctx, &auth.User{
		ID:              "existing-id",
		Username:        "existing",
		Role:            auth.RoleViewer,
		WorkspaceAccess: auth.AllWorkspaceAccess(),
		NamespaceGrants: grants,
		AuthProvider:    auth.AuthProviderOIDC,
		OIDCIssuer:      "https://issuer.example.com",
		OIDCSubject:     "subject",
	}))

	svc, err := New(store, Config{
		Issuer:      "https://issuer.example.com",
		DefaultRole: auth.RoleViewer,
		RoleMapping: RoleMapperConfig{
			DefaultRole: auth.RoleViewer,
			WorkspaceMappings: map[string][]WorkspaceGrantConfig{
				"team": {{Workspace: "payments", Role: "operator"}},
			},
			DefaultWorkspaceAccess: authmapping.DefaultWorkspaceAccessNone,
		},
	})
	require.NoError(t, err)

	user, _, err := svc.ProcessLogin(ctx, OIDCClaims{
		Subject:   "subject",
		Email:     "existing@example.com",
		RawClaims: map[string]any{"groups": []any{"team"}},
	})
	require.NoError(t, err)
	assert.Equal(t, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "payments", Role: auth.RoleOperator}}}, user.WorkspaceAccess)
	assert.Equal(t, grants, user.NamespaceGrants)
}

// default_workspace_access: none keeps v2's meaning at login: a user no
// group matches keeps viewer on the default namespace, which migration gave
// it, instead of losing all access.
func TestProcessLogin_WorkspaceKeyNoneKeepsDefaultViewer(t *testing.T) {
	ctx := context.Background()
	registry := namespaceregistry.New(t.TempDir())
	def, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	store := newMockUserStore()
	svc, err := New(store, Config{
		Issuer:      "https://issuer.example.com",
		AutoSignup:  true,
		DefaultRole: auth.RoleViewer,
		RoleMapping: RoleMapperConfig{
			DefaultRole:                   auth.RoleViewer,
			Namespaces:                    registry,
			DefaultNamespaceAccess:        authmapping.DefaultWorkspaceAccessNone,
			DefaultAccessFromWorkspaceKey: true,
		},
	})
	require.NoError(t, err)

	user, _, err := svc.ProcessLogin(ctx, OIDCClaims{
		Subject: "subject", Email: "user@example.com", RawClaims: map[string]any{"groups": []any{"other"}},
	})
	require.NoError(t, err)
	assert.Equal(t, []auth.NamespaceGrant{{NamespaceID: def.ID, Role: auth.RoleViewer, Fallback: true}}, user.NamespaceGrants)
}

// A role from role_attribute_path matches the user, so the workspace key's
// none gives it no extra grant on the default namespace.
func TestProcessLogin_RoleAttributeSkipsDefaultViewer(t *testing.T) {
	ctx := context.Background()
	registry := namespaceregistry.New(t.TempDir())
	_, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	svc, err := New(newMockUserStore(), Config{
		Issuer:      "https://issuer.example.com",
		AutoSignup:  true,
		DefaultRole: auth.RoleViewer,
		RoleMapping: RoleMapperConfig{
			DefaultRole:                   auth.RoleViewer,
			RoleAttributePath:             ".dagu_role",
			Namespaces:                    registry,
			DefaultNamespaceAccess:        authmapping.DefaultWorkspaceAccessNone,
			DefaultAccessFromWorkspaceKey: true,
		},
	})
	require.NoError(t, err)

	user, _, err := svc.ProcessLogin(ctx, OIDCClaims{
		Subject: "subject", Email: "admin@example.com", RawClaims: map[string]any{"dagu_role": "admin"},
	})
	require.NoError(t, err)
	assert.Equal(t, auth.RoleAdmin, user.Role)
	assert.Empty(t, user.NamespaceGrants)
}
