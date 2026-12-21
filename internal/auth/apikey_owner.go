// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

// APIKeyAccess is the access an API key carries: a role, workspace access,
// and namespace grants, with the meaning they have on APIKey.
type APIKeyAccess struct {
	Role            Role
	WorkspaceAccess *WorkspaceAccess
	NamespaceGrants []NamespaceGrant
}

// OwnerCappedAccess returns the access of a user's key whose owner has the
// given access now. In each scope, the server, a workspace, and a namespace,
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

	var grants []NamespaceGrant
	for _, namespaceID := range grantedNamespaces(key.NamespaceGrants, owner.NamespaceGrants) {
		keyRole := RoleInNamespace(keyServerRole, key.NamespaceGrants, namespaceID)
		ownerRole := RoleInNamespace(ownerServerRole, owner.NamespaceGrants, namespaceID)
		if !keyRole.IsSet() || !ownerRole.IsSet() {
			continue
		}
		if FallbackOnlyIn(keyServerRole, key.NamespaceGrants, namespaceID) ||
			FallbackOnlyIn(ownerServerRole, owner.NamespaceGrants, namespaceID) {
			grants = append(grants, NamespaceGrant{NamespaceID: namespaceID, Role: RoleViewer, Fallback: true})
			continue
		}
		capped := lowerRole(keyRole, ownerRole)
		if capped.Outranks(serverRole) {
			grants = append(grants, NamespaceGrant{NamespaceID: namespaceID, Role: capped})
			continue
		}
		// The server-wide role already gives the capped role; a grant of the
		// key's own is kept, no higher than that role.
		for _, grant := range key.NamespaceGrants {
			if grant.NamespaceID == namespaceID {
				grant.Role = lowerRole(grant.Role, capped)
				grants = append(grants, grant)
			}
		}
	}

	return APIKeyAccess{Role: role, WorkspaceAccess: workspaceAccess, NamespaceGrants: grants}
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

// grantedNamespaces returns the IDs of the namespaces that either list of grants
// names, the first list's first, each once.
func grantedNamespaces(first, second []NamespaceGrant) []string {
	seen := make(map[string]struct{}, len(first)+len(second))
	var ids []string
	for _, grants := range [][]NamespaceGrant{first, second} {
		for _, grant := range grants {
			if _, ok := seen[grant.NamespaceID]; !ok {
				seen[grant.NamespaceID] = struct{}{}
				ids = append(ids, grant.NamespaceID)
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
