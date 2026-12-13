// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// limited is workspace access that leaves no server-wide role, so only
// project grants give roles.
func limited() *WorkspaceAccess { return &WorkspaceAccess{Grants: []WorkspaceGrant{}} }

// TestOwnerCappedAccessInProject checks the three ordered rules of a user's
// key in one project, by the role and fallback state the result gives there.
func TestOwnerCappedAccessInProject(t *testing.T) {
	const project = "intraday"
	grant := func(role Role) []ProjectGrant { return []ProjectGrant{{ProjectID: project, Role: role}} }
	fallback := []ProjectGrant{{ProjectID: project, Role: RoleViewer, Fallback: true}}
	tests := []struct {
		name         string
		key, owner   APIKeyAccess
		wantRole     Role
		wantFallback bool
	}{
		{
			name:     "KeyWiderThanOwner",
			key:      APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: grant(RoleDeveloper)},
			owner:    APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: grant(RoleViewer)},
			wantRole: RoleViewer,
		},
		{
			name:     "OwnerWiderThanKey",
			key:      APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: grant(RoleOperator)},
			owner:    APIKeyAccess{Role: RoleManager, WorkspaceAccess: AllWorkspaceAccess()},
			wantRole: RoleOperator,
		},
		{
			name:     "OwnerServerRoleAboveOwnerGrant",
			key:      APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: grant(RoleManager)},
			owner:    APIKeyAccess{Role: RoleDeveloper, WorkspaceAccess: AllWorkspaceAccess(), ProjectGrants: grant(RoleViewer)},
			wantRole: RoleDeveloper,
		},
		{
			name:  "OwnerHasNoRole",
			key:   APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: grant(RoleDeveloper)},
			owner: APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: []ProjectGrant{{ProjectID: "other", Role: RoleManager}}},
		},
		{
			name:  "KeyHasNoRole",
			key:   APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: []ProjectGrant{{ProjectID: "other", Role: RoleViewer}}},
			owner: APIKeyAccess{Role: RoleAdmin, WorkspaceAccess: AllWorkspaceAccess()},
		},
		{
			name:         "OwnerFallbackOnly",
			key:          APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: grant(RoleDeveloper)},
			owner:        APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: fallback},
			wantRole:     RoleViewer,
			wantFallback: true,
		},
		{
			name:         "KeyFallbackOnly",
			key:          APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: fallback},
			owner:        APIKeyAccess{Role: RoleAdmin, WorkspaceAccess: AllWorkspaceAccess()},
			wantRole:     RoleViewer,
			wantFallback: true,
		},
		{
			// Rule 1 comes before rule 2: an owner with no role there
			// leaves a fallback-only key none.
			name:  "FallbackKeyOwnerNoRole",
			key:   APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: fallback},
			owner: APIKeyAccess{Role: RoleViewer, WorkspaceAccess: limited(), ProjectGrants: []ProjectGrant{{ProjectID: "other", Role: RoleViewer}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := &APIKey{Role: tt.key.Role, WorkspaceAccess: tt.key.WorkspaceAccess, ProjectGrants: tt.key.ProjectGrants}
			owner := &User{Role: tt.owner.Role, WorkspaceAccess: tt.owner.WorkspaceAccess, ProjectGrants: tt.owner.ProjectGrants}

			got := OwnerCappedAccess(key, owner)

			serverRole := ServerRole(got.Role, got.WorkspaceAccess)
			assert.Equal(t, tt.wantRole, RoleInProject(serverRole, got.ProjectGrants, project))
			assert.Equal(t, tt.wantFallback, FallbackOnlyIn(serverRole, got.ProjectGrants, project))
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
		ProjectGrants: []ProjectGrant{
			{ProjectID: "intraday", Role: RoleViewer},
			{ProjectID: "day-ahead", Role: RoleDeveloper},
		},
	}
	owner := &User{
		Role:            RoleOperator,
		WorkspaceAccess: AllWorkspaceAccess(),
		ProjectGrants:   []ProjectGrant{{ProjectID: "day-ahead", Role: RoleManager}},
	}

	got := OwnerCappedAccess(key, owner)

	assert.Equal(t, APIKeyAccess{
		Role:            key.Role,
		WorkspaceAccess: key.WorkspaceAccess,
		ProjectGrants:   key.ProjectGrants,
	}, got)
}
