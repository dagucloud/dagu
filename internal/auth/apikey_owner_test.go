// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// limited is workspace access that leaves no server-wide role, so only
// namespace grants give roles.
func limited() *WorkspaceAccess { return &WorkspaceAccess{Grants: []WorkspaceGrant{}} }

// TestOwnerCappedAccessInNamespace checks the three ordered rules of a user's
// key in one namespace, by the role and fallback state the result gives there.
func TestOwnerCappedAccessInNamespace(t *testing.T) {
	const namespace = "intraday"
	grant := func(role Role) []NamespaceGrant { return []NamespaceGrant{{NamespaceID: namespace, Role: role}} }
	fallback := []NamespaceGrant{{NamespaceID: namespace, Role: RoleViewer, Fallback: true}}
	tests := []struct {
		name         string
		key, owner   APIKeyAccess
		wantRole     Role
		wantFallback bool
	}{
		{
			name:     "KeyWiderThanOwner",
			key:      APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: grant(RoleDeveloper)},
			owner:    APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: grant(RoleViewer)},
			wantRole: RoleViewer,
		},
		{
			name:     "OwnerWiderThanKey",
			key:      APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: grant(RoleOperator)},
			owner:    APIKeyAccess{Role: RoleManager, WorkspaceAccess: AllWorkspaceAccess()},
			wantRole: RoleOperator,
		},
		{
			name:     "OwnerServerRoleAboveOwnerGrant",
			key:      APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: grant(RoleManager)},
			owner:    APIKeyAccess{Role: RoleDeveloper, WorkspaceAccess: AllWorkspaceAccess(), NamespaceGrants: grant(RoleViewer)},
			wantRole: RoleDeveloper,
		},
		{
			name:  "OwnerHasNoRole",
			key:   APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: grant(RoleDeveloper)},
			owner: APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: []NamespaceGrant{{NamespaceID: "other", Role: RoleManager}}},
		},
		{
			name:  "KeyHasNoRole",
			key:   APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: []NamespaceGrant{{NamespaceID: "other", Role: RoleViewer}}},
			owner: APIKeyAccess{Role: RoleAdmin, WorkspaceAccess: AllWorkspaceAccess()},
		},
		{
			name:         "OwnerFallbackOnly",
			key:          APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: grant(RoleDeveloper)},
			owner:        APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: fallback},
			wantRole:     RoleViewer,
			wantFallback: true,
		},
		{
			name:         "KeyFallbackOnly",
			key:          APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: fallback},
			owner:        APIKeyAccess{Role: RoleAdmin, WorkspaceAccess: AllWorkspaceAccess()},
			wantRole:     RoleViewer,
			wantFallback: true,
		},
		{
			// Rule 1 comes before rule 2: an owner with no role there
			// leaves a fallback-only key none.
			name:  "FallbackKeyOwnerNoRole",
			key:   APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: fallback},
			owner: APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), NamespaceGrants: []NamespaceGrant{{NamespaceID: "other", Role: RoleViewer}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := &APIKey{Role: tt.key.Role, WorkspaceAccess: tt.key.WorkspaceAccess, NamespaceGrants: tt.key.NamespaceGrants}
			owner := &User{Role: tt.owner.Role, WorkspaceAccess: tt.owner.WorkspaceAccess, NamespaceGrants: tt.owner.NamespaceGrants}

			got := OwnerCappedAccess(key, owner)

			serverRole := ServerRole(got.Role, got.WorkspaceAccess)
			assert.Equal(t, tt.wantRole, RoleInNamespace(serverRole, got.NamespaceGrants, namespace))
			assert.Equal(t, tt.wantFallback, FallbackOnlyIn(serverRole, got.NamespaceGrants, namespace))
		})
	}
}

// TestOwnerCappedAccessServerAndWorkspaces checks the server-wide role and
// the role in each workspace of a user's key.
func TestOwnerCappedAccessServerAndWorkspaces(t *testing.T) {
	workspaces := func(grants ...WorkspaceGrant) *WorkspaceAccess { return &WorkspaceAccess{Grants: grants} }
	tests := []struct {
		name       string
		key, owner APIKeyAccess
		want       map[string]Role
	}{
		{
			name:  "ServerRole",
			key:   APIKeyAccess{Role: RoleManager, WorkspaceAccess: AllWorkspaceAccess()},
			owner: APIKeyAccess{Role: RoleOperator, WorkspaceAccess: AllWorkspaceAccess()},
			want:  map[string]Role{"": RoleOperator, "ops": RoleOperator},
		},
		{
			name:  "OwnerLimitedToWorkspaces",
			key:   APIKeyAccess{Role: RoleDeveloper, WorkspaceAccess: AllWorkspaceAccess()},
			owner: APIKeyAccess{Role: RoleViewer, WorkspaceAccess: workspaces(WorkspaceGrant{Workspace: "ops", Role: RoleManager})},
			want:  map[string]Role{"": RoleViewer, "ops": RoleDeveloper, "sales": RoleNone},
		},
		{
			name: "BothLimitedToWorkspaces",
			key: APIKeyAccess{Role: RoleViewer, WorkspaceAccess: workspaces(
				WorkspaceGrant{Workspace: "ops", Role: RoleManager},
				WorkspaceGrant{Workspace: "sales", Role: RoleOperator},
			)},
			owner: APIKeyAccess{Role: RoleViewer, WorkspaceAccess: workspaces(WorkspaceGrant{Workspace: "ops", Role: RoleOperator})},
			want:  map[string]Role{"": RoleViewer, "ops": RoleOperator, "sales": RoleNone},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := &APIKey{Role: tt.key.Role, WorkspaceAccess: tt.key.WorkspaceAccess}
			owner := &User{Role: tt.owner.Role, WorkspaceAccess: tt.owner.WorkspaceAccess}

			got := OwnerCappedAccess(key, owner)

			for workspace, want := range tt.want {
				role, _ := EffectiveRole(got.Role, got.WorkspaceAccess, workspace)
				assert.Equal(t, want, role, "workspace %q", workspace)
			}
		})
	}
}

// TestOwnerCappedAccessKeepsUncappedKey checks that a key its owner does not
// lower keeps its own access as given, so a reader can tell a capped key by
// comparing the two.
func TestOwnerCappedAccessKeepsUncappedKey(t *testing.T) {
	key := &APIKey{
		Role:            RoleOperator,
		WorkspaceAccess: AllWorkspaceAccess(),
		NamespaceGrants: []NamespaceGrant{
			{NamespaceID: "intraday", Role: RoleViewer},
			{NamespaceID: "day-ahead", Role: RoleDeveloper},
		},
	}
	owner := &User{
		Role:            RoleOperator,
		WorkspaceAccess: AllWorkspaceAccess(),
		NamespaceGrants: []NamespaceGrant{{NamespaceID: "day-ahead", Role: RoleManager}},
	}

	got := OwnerCappedAccess(key, owner)

	assert.Equal(t, APIKeyAccess{
		Role:            key.Role,
		WorkspaceAccess: key.WorkspaceAccess,
		NamespaceGrants: key.NamespaceGrants,
	}, got)
}
