// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

// APIKeyAccess is the access an API key carries: a role, workspace access,
// and project grants, with the meaning they have on APIKey.
type APIKeyAccess struct {
	Role            Role
	WorkspaceAccess *WorkspaceAccess
	ProjectGrants   []ProjectGrant
}

// OwnerCappedAccess returns the access of a user's key whose owner has the
// given access now. In each scope, the server, a workspace, and a project,
// the first rule that applies gives the key's role there:
//
//  1. If the key or its owner has no role there, the key has none.
//  2. If either role comes only from a Fallback grant, the key has a
//     Fallback grant.
//  3. Otherwise the key has the lower of the two roles.
//
// A key its owner does not lower gets its own access back unchanged.
func OwnerCappedAccess(key *APIKey, owner *User) APIKeyAccess {
	role := lowerRole(key.Role, owner.Role)
	workspaceAccess := ownerCappedWorkspaceAccess(key.Role, key.WorkspaceAccess, owner.Role, owner.WorkspaceAccess)
	serverRole := ServerRole(role, workspaceAccess)
	keyServerRole := ServerRole(key.Role, key.WorkspaceAccess)
	ownerServerRole := ServerRole(owner.Role, owner.WorkspaceAccess)

	var grants []ProjectGrant
	for _, projectID := range grantedProjects(key.ProjectGrants, owner.ProjectGrants) {
		keyRole := RoleInProject(keyServerRole, key.ProjectGrants, projectID)
		ownerRole := RoleInProject(ownerServerRole, owner.ProjectGrants, projectID)
		if !keyRole.IsSet() || !ownerRole.IsSet() {
			continue
		}
		if FallbackOnlyIn(keyServerRole, key.ProjectGrants, projectID) ||
			FallbackOnlyIn(ownerServerRole, owner.ProjectGrants, projectID) {
			grants = append(grants, ProjectGrant{ProjectID: projectID, Role: RoleViewer, Fallback: true})
			continue
		}
		capped := lowerRole(keyRole, ownerRole)
		if capped.Outranks(serverRole) {
			grants = append(grants, ProjectGrant{ProjectID: projectID, Role: capped})
			continue
		}
		// The server-wide role already gives the capped role; a grant of the
		// key's own is kept, no higher than that role.
		for _, grant := range key.ProjectGrants {
			if grant.ProjectID == projectID {
				grant.Role = lowerRole(grant.Role, capped)
				grants = append(grants, grant)
			}
		}
	}

	return APIKeyAccess{Role: role, WorkspaceAccess: workspaceAccess, ProjectGrants: grants}
}

// ownerCappedWorkspaceAccess returns the workspace access of a key capped by
// its owner's: every workspace for both, else the workspaces the limited one
// names, each with the lower of the two roles there.
func ownerCappedWorkspaceAccess(keyRole Role, keyAccess *WorkspaceAccess, ownerRole Role, ownerAccess *WorkspaceAccess) *WorkspaceAccess {
	key, owner := NormalizeWorkspaceAccess(keyAccess), NormalizeWorkspaceAccess(ownerAccess)
	if key.All && owner.All {
		return AllWorkspaceAccess()
	}
	named := key.Grants
	if key.All {
		named = owner.Grants
	}
	capped := &WorkspaceAccess{Grants: []WorkspaceGrant{}}
	for _, grant := range named {
		keyIn, _ := EffectiveRole(keyRole, keyAccess, grant.Workspace)
		ownerIn, _ := EffectiveRole(ownerRole, ownerAccess, grant.Workspace)
		if role := lowerRole(keyIn, ownerIn); role.IsSet() {
			capped.Grants = append(capped.Grants, WorkspaceGrant{Workspace: grant.Workspace, Role: role})
		}
	}
	return capped
}

// grantedProjects returns the IDs of the projects that either list of grants
// names, the first list's first, each once.
func grantedProjects(first, second []ProjectGrant) []string {
	seen := make(map[string]struct{}, len(first)+len(second))
	var ids []string
	for _, grants := range [][]ProjectGrant{first, second} {
		for _, grant := range grants {
			if _, ok := seen[grant.ProjectID]; !ok {
				seen[grant.ProjectID] = struct{}{}
				ids = append(ids, grant.ProjectID)
			}
		}
	}
	return ids
}

// lowerRole returns the lower of two roles, or RoleNone when either is not
// a valid role.
func lowerRole(a, b Role) Role {
	if !a.Valid() || !b.Valid() {
		return RoleNone
	}
	if a.Outranks(b) {
		return b
	}
	return a
}
