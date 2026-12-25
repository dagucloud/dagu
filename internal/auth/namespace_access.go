// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"errors"
	"fmt"
	"slices"
)

// ErrInvalidNamespaceGrant is returned when namespace grants are malformed.
var ErrInvalidNamespaceGrant = errors.New("invalid namespace grant")

// NamespaceGrant gives a user or API key a role in one namespace.
type NamespaceGrant struct {
	// NamespaceID identifies the namespace. A namespace created again under a
	// deleted one's name has a new ID, so the grant does not carry over.
	NamespaceID string `json:"namespace_id"`
	// Role is below RoleAdmin, which applies only server-wide.
	Role Role `json:"role"`
	// Fallback marks the viewer grant on the default namespace that keeps
	// v2's view for a user limited to workspaces or matched by no mapping:
	// v2 showed such a user the DAGs without a workspace label, and no DAG
	// whose label named no workspace.
	Fallback bool `json:"fallback,omitempty"`
}

// NamespaceGrantsEqual reports whether a and b hold the same grants, in any
// order.
func NamespaceGrantsEqual(a, b []NamespaceGrant) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(grant NamespaceGrant) bool {
		return !slices.Contains(b, grant)
	})
}

// FallbackOnlyIn reports whether the role in the namespace with the given ID
// comes only from a Fallback grant, with no server-wide role and no other
// grant on that namespace.
func FallbackOnlyIn(serverRole Role, grants []NamespaceGrant, namespaceID string) bool {
	if serverRole.Valid() {
		return false
	}
	fallback := false
	for _, grant := range grants {
		if grant.NamespaceID != namespaceID {
			continue
		}
		if !grant.Fallback {
			return false
		}
		fallback = true
	}
	return fallback
}

// ServerRole returns the role that applies in every namespace to a user or
// API key with role and workspace access: role, unless the workspace access
// is limited to some workspaces, which leaves no server-wide role.
func ServerRole(role Role, access *WorkspaceAccess) Role {
	if !NormalizeWorkspaceAccess(access).All {
		return RoleNone
	}
	return role
}

// RoleInNamespace returns the role that applies in the namespace with the given
// ID: the higher of serverRole and the role grants give that namespace.
// RoleNone means no access to the namespace. A grant never gives RoleAdmin.
func RoleInNamespace(serverRole Role, grants []NamespaceGrant, namespaceID string) Role {
	role := RoleNone
	if serverRole.Valid() {
		role = serverRole
	}
	for _, grant := range grants {
		if grant.NamespaceID == namespaceID && grant.Role != RoleAdmin && grant.Role.Outranks(role) {
			role = grant.Role
		}
	}
	return role
}

// ValidateAccess checks the role, workspace access, and namespace grants of a
// user or API key. With namespace grants, workspace access may be limited to
// no workspace, which leaves no server-wide role; the role is then viewer.
// Otherwise the workspace access must pass ValidateWorkspaceAccess.
func ValidateAccess(role Role, workspaceAccess *WorkspaceAccess, namespaceGrants []NamespaceGrant) error {
	if err := ValidateNamespaceGrants(namespaceGrants, nil); err != nil {
		return err
	}
	access := NormalizeWorkspaceAccess(workspaceAccess)
	if len(namespaceGrants) > 0 && !access.All && len(access.Grants) == 0 {
		if role != RoleViewer {
			return fmt.Errorf("%w: an account without server-wide access has the role viewer, and its grants give its roles", ErrInvalidWorkspaceAccess)
		}
		return nil
	}
	return ValidateWorkspaceAccess(role, workspaceAccess, nil)
}

// ValidateNamespaceGrants returns an error wrapping ErrInvalidNamespaceGrant when
// a grant lacks a namespace ID, repeats a namespace, has a role that is not valid
// or is RoleAdmin, or names a namespace for which namespaceExists returns false.
// A nil namespaceExists accepts every namespace ID.
func ValidateNamespaceGrants(grants []NamespaceGrant, namespaceExists func(id string) bool) error {
	seen := make(map[string]struct{}, len(grants))
	for _, grant := range grants {
		if grant.NamespaceID == "" {
			return fmt.Errorf("%w: namespace ID is required", ErrInvalidNamespaceGrant)
		}
		if _, ok := seen[grant.NamespaceID]; ok {
			return fmt.Errorf("%w: more than one grant on namespace %q", ErrInvalidNamespaceGrant, grant.NamespaceID)
		}
		seen[grant.NamespaceID] = struct{}{}

		if !grant.Role.Valid() {
			return fmt.Errorf("%w: invalid role %q", ErrInvalidNamespaceGrant, grant.Role)
		}
		if grant.Role == RoleAdmin {
			return fmt.Errorf("%w: admin applies only server-wide", ErrInvalidNamespaceGrant)
		}
		if namespaceExists != nil && !namespaceExists(grant.NamespaceID) {
			return fmt.Errorf("%w: namespace %q does not exist", ErrInvalidNamespaceGrant, grant.NamespaceID)
		}
	}
	return nil
}
