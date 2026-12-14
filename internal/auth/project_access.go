// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"errors"
	"fmt"
	"slices"
)

// ErrInvalidProjectGrant is returned when project grants are malformed.
var ErrInvalidProjectGrant = errors.New("invalid project grant")

// ProjectGrant gives a user or API key a role in one project.
type ProjectGrant struct {
	// ProjectID identifies the project. A project created again under a
	// deleted one's name has a new ID, so the grant does not carry over.
	ProjectID string `json:"project_id"`
	// Role is below RoleAdmin, which applies only server-wide.
	Role Role `json:"role"`
	// Fallback marks the viewer grant on the default project that keeps
	// v2's view for a user limited to workspaces or matched by no mapping:
	// v2 showed such a user the DAGs without a workspace label, and no DAG
	// whose label named no workspace.
	Fallback bool `json:"fallback,omitempty"`
}

// ProjectGrantsEqual reports whether a and b hold the same grants, in any
// order.
func ProjectGrantsEqual(a, b []ProjectGrant) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(grant ProjectGrant) bool {
		return !slices.Contains(b, grant)
	})
}

// FallbackOnlyIn reports whether the role in the project with the given ID
// comes only from a Fallback grant, with no server-wide role and no other
// grant on that project.
func FallbackOnlyIn(serverRole Role, grants []ProjectGrant, projectID string) bool {
	if serverRole.Valid() {
		return false
	}
	fallback := false
	for _, grant := range grants {
		if grant.ProjectID != projectID {
			continue
		}
		if !grant.Fallback {
			return false
		}
		fallback = true
	}
	return fallback
}

// ServerRole returns the role that applies in every project to a user or
// API key with role and workspace access: role, unless the workspace access
// is limited to some workspaces, which leaves no server-wide role.
func ServerRole(role Role, access *WorkspaceAccess) Role {
	if !NormalizeWorkspaceAccess(access).All {
		return RoleNone
	}
	return role
}

// RoleInProject returns the role that applies in the project with the given
// ID: the higher of serverRole and the role grants give that project.
// RoleNone means no access to the project. A grant never gives RoleAdmin.
func RoleInProject(serverRole Role, grants []ProjectGrant, projectID string) Role {
	role := RoleNone
	if serverRole.Valid() {
		role = serverRole
	}
	for _, grant := range grants {
		if grant.ProjectID == projectID && grant.Role != RoleAdmin && grant.Role.Outranks(role) {
			role = grant.Role
		}
	}
	return role
}

// ValidateAccess checks the role, workspace access, and project grants of a
// user or API key. With project grants, workspace access may be limited to
// no workspace, which leaves no server-wide role; the role is then viewer.
// Otherwise the workspace access must pass ValidateWorkspaceAccess.
func ValidateAccess(role Role, workspaceAccess *WorkspaceAccess, projectGrants []ProjectGrant) error {
	if err := ValidateProjectGrants(projectGrants, nil); err != nil {
		return err
	}
	access := NormalizeWorkspaceAccess(workspaceAccess)
	if len(projectGrants) > 0 && !access.All && len(access.Grants) == 0 {
		if role != RoleViewer {
			return fmt.Errorf("%w: an account without server-wide access has the role viewer, and its grants give its roles", ErrInvalidWorkspaceAccess)
		}
		return nil
	}
	return ValidateWorkspaceAccess(role, workspaceAccess, nil)
}

// ValidateProjectGrants returns an error wrapping ErrInvalidProjectGrant when
// a grant lacks a project ID, repeats a project, has a role that is not valid
// or is RoleAdmin, or names a project for which projectExists returns false.
// A nil projectExists accepts every project ID.
func ValidateProjectGrants(grants []ProjectGrant, projectExists func(id string) bool) error {
	seen := make(map[string]struct{}, len(grants))
	for _, grant := range grants {
		if grant.ProjectID == "" {
			return fmt.Errorf("%w: project ID is required", ErrInvalidProjectGrant)
		}
		if _, ok := seen[grant.ProjectID]; ok {
			return fmt.Errorf("%w: more than one grant on project %q", ErrInvalidProjectGrant, grant.ProjectID)
		}
		seen[grant.ProjectID] = struct{}{}

		if !grant.Role.Valid() {
			return fmt.Errorf("%w: invalid role %q", ErrInvalidProjectGrant, grant.Role)
		}
		if grant.Role == RoleAdmin {
			return fmt.Errorf("%w: admin applies only server-wide", ErrInvalidProjectGrant)
		}
		if projectExists != nil && !projectExists(grant.ProjectID) {
			return fmt.Errorf("%w: project %q does not exist", ErrInvalidProjectGrant, grant.ProjectID)
		}
	}
	return nil
}
