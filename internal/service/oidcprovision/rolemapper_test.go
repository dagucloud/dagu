// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package oidcprovision

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/service/authmapping"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRoleMapper_GroupMappings(t *testing.T) {
	tests := []struct {
		name          string
		config        RoleMapperConfig
		claims        map[string]any
		expectedRole  auth.Role
		expectedError error
	}{
		{
			name: "single_group_match",
			config: RoleMapperConfig{
				GroupsClaim: "groups",
				GroupMappings: map[string]string{
					"admins": "admin",
				},
				DefaultRole: auth.RoleViewer,
			},
			claims: map[string]any{
				"groups": []any{"admins"},
			},
			expectedRole: auth.RoleAdmin,
		},
		{
			name: "multiple_groups_highest_privilege",
			config: RoleMapperConfig{
				GroupsClaim: "groups",
				GroupMappings: map[string]string{
					"admins":     "admin",
					"developers": "developer",
					"operators":  "operator",
					"viewers":    "viewer",
				},
				DefaultRole: auth.RoleViewer,
			},
			claims: map[string]any{
				"groups": []any{"viewers", "operators", "developers", "admins"},
			},
			expectedRole: auth.RoleAdmin,
		},
		{
			name: "developer_wins_over_operator",
			config: RoleMapperConfig{
				GroupsClaim: "groups",
				GroupMappings: map[string]string{
					"developers": "developer",
					"operators":  "operator",
				},
				DefaultRole: auth.RoleViewer,
			},
			claims: map[string]any{
				"groups": []any{"operators", "developers"},
			},
			expectedRole: auth.RoleDeveloper,
		},
		{
			name: "no_matching_group_fallback_to_default",
			config: RoleMapperConfig{
				GroupsClaim: "groups",
				GroupMappings: map[string]string{
					"admins": "admin",
				},
				DefaultRole: auth.RoleViewer,
			},
			claims: map[string]any{
				"groups": []any{"developers"},
			},
			expectedRole: auth.RoleViewer,
		},
		{
			name: "no_groups_claim_fallback_to_default",
			config: RoleMapperConfig{
				GroupsClaim: "groups",
				GroupMappings: map[string]string{
					"admins": "admin",
				},
				DefaultRole: auth.RoleViewer,
			},
			claims:       map[string]any{},
			expectedRole: auth.RoleViewer,
		},
		{
			name: "strict_mode_no_match",
			config: RoleMapperConfig{
				GroupsClaim: "groups",
				GroupMappings: map[string]string{
					"admins": "admin",
				},
				RoleAttributeStrict: true,
				DefaultRole:         auth.RoleViewer,
			},
			claims: map[string]any{
				"groups": []any{"developers"},
			},
			expectedError: ErrNoRoleFound,
		},
		{
			name: "nested_claim_keycloak_style",
			config: RoleMapperConfig{
				GroupsClaim: "realm_access.roles",
				GroupMappings: map[string]string{
					"dagu_admin": "admin",
				},
				DefaultRole: auth.RoleViewer,
			},
			claims: map[string]any{
				"realm_access": map[string]any{
					"roles": []any{"dagu_admin", "other_role"},
				},
			},
			expectedRole: auth.RoleAdmin,
		},
		{
			name: "cognito_groups_claim",
			config: RoleMapperConfig{
				GroupsClaim: "cognito:groups",
				GroupMappings: map[string]string{
					"AdminGroup": "admin",
				},
				DefaultRole: auth.RoleViewer,
			},
			claims: map[string]any{
				"cognito:groups": []any{"AdminGroup"},
			},
			expectedRole: auth.RoleAdmin,
		},
		{
			name: "case_insensitive_role",
			config: RoleMapperConfig{
				GroupsClaim: "groups",
				GroupMappings: map[string]string{
					"admins": "ADMIN", // uppercase in config
				},
				DefaultRole: auth.RoleViewer,
			},
			claims: map[string]any{
				"groups": []any{"admins"},
			},
			expectedRole: auth.RoleAdmin, // should be lowercased
		},
		{
			name: "space_separated_groups",
			config: RoleMapperConfig{
				GroupsClaim: "groups",
				GroupMappings: map[string]string{
					"admins": "admin",
				},
				DefaultRole: auth.RoleViewer,
			},
			claims: map[string]any{
				"groups": "admins developers viewers", // space-separated string
			},
			expectedRole: auth.RoleAdmin,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.config.Namespaces = newRegistry(t)
			rm, err := NewRoleMapper(tc.config)
			require.NoError(t, err)

			role, err := rm.MapRole(tc.claims)
			if tc.expectedError != nil {
				assert.ErrorIs(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.expectedRole, role)
			}
		})
	}
}

func TestRoleMapper_JqExpression(t *testing.T) {
	tests := []struct {
		name          string
		config        RoleMapperConfig
		claims        map[string]any
		expectedRole  auth.Role
		expectedError error
	}{
		{
			name: "simple_conditional",
			config: RoleMapperConfig{
				RoleAttributePath: `if (.groups | contains(["admins"])) then "admin" else "viewer" end`,
				DefaultRole:       auth.RoleViewer,
			},
			claims: map[string]any{
				"groups": []any{"admins"},
			},
			expectedRole: auth.RoleAdmin,
		},
		{
			name: "chained_conditional",
			config: RoleMapperConfig{
				RoleAttributePath: `if (.groups | contains(["admins"])) then "admin" elif (.groups | contains(["managers"])) then "manager" else "viewer" end`,
				DefaultRole:       auth.RoleViewer,
			},
			claims: map[string]any{
				"groups": []any{"managers"},
			},
			expectedRole: auth.RoleManager,
		},
		{
			name: "email_based_role",
			config: RoleMapperConfig{
				RoleAttributePath: `if (.email | endswith("@admin.example.com")) then "admin" else "viewer" end`,
				DefaultRole:       auth.RoleViewer,
			},
			claims: map[string]any{
				"email": "user@admin.example.com",
			},
			expectedRole: auth.RoleAdmin,
		},
		{
			name: "jq_returns_invalid_role_fallback",
			config: RoleMapperConfig{
				RoleAttributePath: `"superuser"`, // not a valid Dagu role
				DefaultRole:       auth.RoleViewer,
			},
			claims:       map[string]any{},
			expectedRole: auth.RoleViewer,
		},
		{
			name: "jq_returns_empty_string_fallback",
			config: RoleMapperConfig{
				RoleAttributePath: `""`,
				DefaultRole:       auth.RoleViewer,
			},
			claims:       map[string]any{},
			expectedRole: auth.RoleViewer,
		},
		{
			name: "jq_error_fallback",
			config: RoleMapperConfig{
				RoleAttributePath: `.nonexistent.path`,
				DefaultRole:       auth.RoleViewer,
			},
			claims:       map[string]any{},
			expectedRole: auth.RoleViewer,
		},
		{
			name: "jq_strict_mode_no_match",
			config: RoleMapperConfig{
				RoleAttributePath:   `if (.groups | contains(["admins"])) then "admin" else null end`,
				RoleAttributeStrict: true,
				DefaultRole:         auth.RoleViewer,
			},
			claims: map[string]any{
				"groups": []any{"developers"},
			},
			expectedError: ErrNoRoleFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.config.Namespaces = newRegistry(t)
			rm, err := NewRoleMapper(tc.config)
			require.NoError(t, err)

			role, err := rm.MapRole(tc.claims)
			if tc.expectedError != nil {
				assert.ErrorIs(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.expectedRole, role)
			}
		})
	}
}

func TestRoleMapper_JqTakesPrecedence(t *testing.T) {
	// When both jq expression and group mappings are configured,
	// jq expression should be evaluated first
	rm, err := NewRoleMapper(RoleMapperConfig{
		RoleAttributePath: `"operator"`, // jq returns operator
		GroupsClaim:       "groups",
		GroupMappings: map[string]string{
			"admins": "admin", // group mapping would return admin
		},
		DefaultRole: auth.RoleViewer,
		Namespaces:  newRegistry(t),
	})
	require.NoError(t, err)

	role, err := rm.MapRole(map[string]any{
		"groups": []any{"admins"},
	})
	require.NoError(t, err)
	assert.Equal(t, auth.RoleOperator, role) // jq wins
}

func TestRoleMapper_InvalidJqExpression(t *testing.T) {
	_, err := NewRoleMapper(RoleMapperConfig{
		RoleAttributePath: `invalid jq {{{{ syntax`,
		Namespaces:        newRegistry(t),
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid roleAttributePath")
}

func TestRoleMapper_IsConfigured(t *testing.T) {
	tests := []struct {
		name     string
		config   RoleMapperConfig
		expected bool
	}{
		{
			name:     "no_config",
			config:   RoleMapperConfig{},
			expected: false,
		},
		{
			name: "group_mappings_only",
			config: RoleMapperConfig{
				GroupMappings: map[string]string{"admin": "admin"},
			},
			expected: true,
		},
		{
			name: "jq_expression_only",
			config: RoleMapperConfig{
				RoleAttributePath: `"admin"`,
			},
			expected: true,
		},
		{
			name: "both_configured",
			config: RoleMapperConfig{
				RoleAttributePath: `"admin"`,
				GroupMappings:     map[string]string{"admin": "admin"},
			},
			expected: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.config.Namespaces = newRegistry(t)
			rm, err := NewRoleMapper(tc.config)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, rm.IsConfigured())
		})
	}
}

func TestGetNestedClaim(t *testing.T) {
	claims := map[string]any{
		"simple": "value",
		"nested": map[string]any{
			"level1": map[string]any{
				"level2": "deep_value",
			},
		},
		"realm_access": map[string]any{
			"roles": []any{"role1", "role2"},
		},
	}

	tests := []struct {
		path     string
		expected any
	}{
		{"simple", "value"},
		{"nested.level1.level2", "deep_value"},
		{"realm_access.roles", []any{"role1", "role2"}},
		{"nonexistent", nil},
		{"nested.nonexistent", nil},
	}

	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			result := getNestedClaim(claims, tc.path)
			assert.Equal(t, tc.expected, result)
		})
	}
}

// The configuration loader reads workspace_mappings as namespace mappings on
// the namespaces migrated from those workspaces, and keeps the workspace
// mappings beside them.
func TestRoleMapper_MapAccess(t *testing.T) {
	ctx := context.Background()
	registry := newRegistry(t)
	payments, err := registry.RegisterMigrated(ctx, namespace.CreateInput{Name: "payments", MigratedFrom: "payments"})
	require.NoError(t, err)
	infra, err := registry.RegisterMigrated(ctx, namespace.CreateInput{Name: "infra", MigratedFrom: "infra"})
	require.NoError(t, err)
	workspaceMappings := map[string][]WorkspaceGrantConfig{
		"sre-team": {
			{Workspace: "payments", Role: "operator"},
			{Workspace: "infra", Role: "developer"},
		},
	}
	namespaceMappings := map[string][]authmapping.NamespaceGrantConfig{
		"sre-team": {
			{Namespace: "payments", Role: auth.RoleOperator},
			{Namespace: "infra", Role: auth.RoleDeveloper},
		},
	}
	sreGrants := sortedGrants(
		auth.NamespaceGrant{NamespaceID: payments.ID, Role: auth.RoleOperator},
		auth.NamespaceGrant{NamespaceID: infra.ID, Role: auth.RoleDeveloper},
	)
	noServerWideRole := &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}

	tests := []struct {
		name           string
		config         RoleMapperConfig
		claims         map[string]any
		expectedRole   auth.Role
		expectedAccess *auth.WorkspaceAccess
		expectedGrants []auth.NamespaceGrant
		expectedError  error
	}{
		{
			name: "explicit jq viewer is global",
			config: RoleMapperConfig{
				RoleAttributePath:      `"viewer"`,
				WorkspaceMappings:      workspaceMappings,
				NamespaceMappings:      namespaceMappings,
				DefaultRole:            auth.RoleManager,
				DefaultNamespaceAccess: "none",
			},
			claims:         map[string]any{"groups": []any{"sre-team"}},
			expectedRole:   auth.RoleViewer,
			expectedAccess: auth.AllWorkspaceAccess(),
		},
		{
			name: "global group mapping replaces workspace mapping",
			config: RoleMapperConfig{
				GroupMappings:          map[string]string{"staff": "operator"},
				WorkspaceMappings:      workspaceMappings,
				NamespaceMappings:      namespaceMappings,
				DefaultRole:            auth.RoleViewer,
				DefaultNamespaceAccess: "none",
			},
			claims:         map[string]any{"groups": []any{"staff", "sre-team"}},
			expectedRole:   auth.RoleOperator,
			expectedAccess: auth.AllWorkspaceAccess(),
		},
		{
			name: "global viewer mapping replaces higher workspace role",
			config: RoleMapperConfig{
				GroupMappings:          map[string]string{"auditors": "viewer"},
				WorkspaceMappings:      workspaceMappings,
				NamespaceMappings:      namespaceMappings,
				DefaultRole:            auth.RoleViewer,
				DefaultNamespaceAccess: "none",
			},
			claims:         map[string]any{"groups": []any{"auditors", "sre-team"}},
			expectedRole:   auth.RoleViewer,
			expectedAccess: auth.AllWorkspaceAccess(),
		},
		{
			name: "workspace-only match",
			config: RoleMapperConfig{
				WorkspaceMappings: workspaceMappings,
				NamespaceMappings: namespaceMappings,
				DefaultRole:       auth.RoleManager,
			},
			claims:         map[string]any{"groups": []any{"sre-team"}},
			expectedRole:   auth.RoleViewer,
			expectedAccess: noServerWideRole,
			expectedGrants: sreGrants,
		},
		{
			name: "unmatched all fallback",
			config: RoleMapperConfig{
				WorkspaceMappings: workspaceMappings,
				NamespaceMappings: namespaceMappings,
				DefaultRole:       auth.RoleManager,
			},
			claims:         map[string]any{"groups": []any{"other"}},
			expectedRole:   auth.RoleManager,
			expectedAccess: auth.AllWorkspaceAccess(),
		},
		{
			name: "unmatched none fallback uses viewer",
			config: RoleMapperConfig{
				DefaultRole:            auth.RoleManager,
				DefaultNamespaceAccess: "none",
			},
			claims:         map[string]any{"groups": []any{"other"}},
			expectedRole:   auth.RoleViewer,
			expectedAccess: noServerWideRole,
		},
		{
			name: "strict workspace-only match succeeds",
			config: RoleMapperConfig{
				WorkspaceMappings:   workspaceMappings,
				NamespaceMappings:   namespaceMappings,
				RoleAttributeStrict: true,
				DefaultRole:         auth.RoleViewer,
			},
			claims:         map[string]any{"groups": []any{"sre-team"}},
			expectedRole:   auth.RoleViewer,
			expectedAccess: noServerWideRole,
			expectedGrants: sreGrants,
		},
		{
			name: "strict total miss fails",
			config: RoleMapperConfig{
				WorkspaceMappings:   workspaceMappings,
				NamespaceMappings:   namespaceMappings,
				RoleAttributeStrict: true,
				DefaultRole:         auth.RoleViewer,
			},
			claims:        map[string]any{"groups": []any{"other"}},
			expectedError: ErrNoRoleFound,
		},
		{
			name: "group matching is case sensitive",
			config: RoleMapperConfig{
				WorkspaceMappings:      workspaceMappings,
				NamespaceMappings:      namespaceMappings,
				DefaultRole:            auth.RoleViewer,
				DefaultNamespaceAccess: "none",
			},
			claims:         map[string]any{"groups": []any{"SRE-TEAM"}},
			expectedRole:   auth.RoleViewer,
			expectedAccess: noServerWideRole,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.config.Namespaces = registry
			mapper, err := NewRoleMapper(tc.config)
			require.NoError(t, err)

			result, err := mapper.MapAccess(ctx, tc.claims)
			if tc.expectedError != nil {
				assert.ErrorIs(t, err, tc.expectedError)
				assert.Nil(t, result.WorkspaceAccess)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.expectedRole, result.Role)
			assert.Equal(t, tc.expectedAccess, result.WorkspaceAccess)
			assert.Equal(t, tc.expectedGrants, result.NamespaceGrants)
		})
	}
}

func TestRoleMapper_MapAccessMergesHighestRoleDeterministically(t *testing.T) {
	ctx := context.Background()
	registry := newRegistry(t)
	ids := make(map[string]string)
	for _, name := range []string{"alpha", "payments", "zeta"} {
		p, err := registry.Create(ctx, namespace.CreateInput{Name: name})
		require.NoError(t, err)
		ids[name] = p.ID
	}
	mapper, err := NewRoleMapper(RoleMapperConfig{
		GroupsClaim: "realm_access.roles",
		Namespaces:  registry,
		NamespaceMappings: map[string][]authmapping.NamespaceGrantConfig{
			"operators": {
				{Namespace: "payments", Role: auth.RoleOperator},
				{Namespace: "zeta", Role: auth.RoleViewer},
			},
			"developers": {
				{Namespace: "payments", Role: auth.RoleDeveloper},
				{Namespace: "alpha", Role: auth.RoleManager},
			},
		},
		DefaultRole: auth.RoleViewer,
	})
	require.NoError(t, err)

	result, err := mapper.MapAccess(ctx, map[string]any{
		"realm_access": map[string]any{"roles": "operators developers operators"},
	})
	require.NoError(t, err)
	assert.Equal(t, auth.RoleViewer, result.Role)
	assert.Equal(t, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}, result.WorkspaceAccess)
	assert.Equal(t, sortedGrants(
		auth.NamespaceGrant{NamespaceID: ids["alpha"], Role: auth.RoleManager},
		auth.NamespaceGrant{NamespaceID: ids["payments"], Role: auth.RoleDeveloper},
		auth.NamespaceGrant{NamespaceID: ids["zeta"], Role: auth.RoleViewer},
	), result.NamespaceGrants)
}

func sortedGrants(grants ...auth.NamespaceGrant) []auth.NamespaceGrant {
	slices.SortFunc(grants, func(a, b auth.NamespaceGrant) int { return strings.Compare(a.NamespaceID, b.NamespaceID) })
	return grants
}

func TestNewRoleMapper_ValidatesMappings(t *testing.T) {
	tests := []struct {
		name          string
		config        RoleMapperConfig
		errorContains string
	}{
		{
			name:          "invalid default access",
			config:        RoleMapperConfig{DefaultNamespaceAccess: "selected"},
			errorContains: "must be all or none",
		},
		{
			name: "blank group",
			config: RoleMapperConfig{NamespaceMappings: map[string][]authmapping.NamespaceGrantConfig{
				"  ": {{Namespace: "payments", Role: auth.RoleViewer}},
			}},
			errorContains: "must not be blank",
		},
		{
			name: "empty grant list",
			config: RoleMapperConfig{NamespaceMappings: map[string][]authmapping.NamespaceGrantConfig{
				"team": {},
			}},
			errorContains: "at least one grant",
		},
		{
			name: "invalid workspace role",
			config: RoleMapperConfig{WorkspaceMappings: map[string][]WorkspaceGrantConfig{
				"team": {{Workspace: "payments", Role: "owner"}},
			}},
			errorContains: "invalid role",
		},
		{
			name: "admin role",
			config: RoleMapperConfig{NamespaceMappings: map[string][]authmapping.NamespaceGrantConfig{
				"team": {{Namespace: "payments", Role: auth.RoleAdmin}},
			}},
			errorContains: "not a role below admin",
		},
		{
			name: "duplicate namespace in group",
			config: RoleMapperConfig{NamespaceMappings: map[string][]authmapping.NamespaceGrantConfig{
				"team": {
					{Namespace: "payments", Role: auth.RoleViewer},
					{Namespace: "payments", Role: auth.RoleOperator},
				},
			}},
			errorContains: "duplicate namespace",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.config.Namespaces = newRegistry(t)
			_, err := NewRoleMapper(tc.config)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.errorContains)
		})
	}
}

func TestRoleMapper_WorkspaceAccessPolicyActive(t *testing.T) {
	mappingConfig := RoleMapperConfig{
		NamespaceMappings: map[string][]authmapping.NamespaceGrantConfig{
			"team": {{Namespace: "payments", Role: auth.RoleViewer}},
		},
	}

	tests := []struct {
		name     string
		config   RoleMapperConfig
		expected bool
	}{
		{name: "absent", config: RoleMapperConfig{}, expected: false},
		{name: "explicit all", config: RoleMapperConfig{DefaultNamespaceAccess: "all"}, expected: false},
		{name: "explicit none", config: RoleMapperConfig{DefaultNamespaceAccess: "none"}, expected: true},
		{name: "namespace mappings", config: mappingConfig, expected: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.config.Namespaces = newRegistry(t)
			mapper, err := NewRoleMapper(tc.config)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, mapper.WorkspaceAccessPolicyActive())
			assert.Equal(t, tc.expected, mapper.IsConfigured())
		})
	}
}
