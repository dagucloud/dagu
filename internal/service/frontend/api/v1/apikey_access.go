// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
)

// apiKeyManager is the caller of an API key route and the keys it manages.
//
// An admin manages every key. While projects are on, a manager of a project
// also manages each key whose only roles are grants on projects in which the
// caller is manager, up to the manager role, and that is a service account
// or owned by the caller. A key with a server-wide role, a workspace grant,
// or another user as owner needs an admin.
type apiKeyManager struct {
	// user is the caller while projects are on and roles apply to it.
	user  *auth.User
	admin bool
	// projectsOn reports that the API surface of projects is on.
	projectsOn bool
	// projects holds the projects the caller can see, by ID.
	projects map[string]namespaceaccess.Access
}

// apiKeyManager returns what the caller of an API key route manages. While
// projects are off, the caller must be an admin, as before projects.
func (a *API) apiKeyManager(ctx context.Context) (*apiKeyManager, error) {
	if a.projectAccess == nil {
		if err := a.requireAdmin(ctx); err != nil {
			return nil, err
		}
		return &apiKeyManager{admin: true}, nil
	}

	manager := &apiKeyManager{projectsOn: true}
	checkedUser, err := a.projectCaller(ctx)
	if err != nil {
		return nil, err
	}
	if a.rolesApply(ctx) {
		manager.user = checkedUser
	}
	manager.admin = checkedUser.Role.IsAdmin()

	visible, err := a.projectAccess.List(ctx, checkedUser)
	if err != nil {
		return nil, fmt.Errorf("list projects for API key access: %w", err)
	}
	manager.projects = make(map[string]namespaceaccess.Access, len(visible))
	managesProject := false
	for _, access := range visible {
		manager.projects[access.Namespace.ID] = access
		managesProject = managesProject || access.Role == auth.RoleManager
	}
	if !manager.admin && !managesProject {
		return nil, errInsufficientPermissions
	}
	return manager, nil
}

// manages reports whether the caller may create, see, change, or delete a key
// with the workspace access, project grants, and owner of key.
func (m *apiKeyManager) manages(key *auth.APIKey) bool {
	if m.admin {
		return true
	}
	if key.AttributionClass == auth.APIKeyAttributionUserOwned && (m.user == nil || m.user.ID != key.OwnerUserID) {
		return false
	}
	access := auth.NormalizeWorkspaceAccess(key.WorkspaceAccess)
	if access.All || len(access.Grants) > 0 || len(key.NamespaceGrants) == 0 {
		return false
	}
	for _, grant := range key.NamespaceGrants {
		if project, ok := m.projects[grant.NamespaceID]; !ok || project.Role != auth.RoleManager {
			return false
		}
	}
	return true
}

// managesAccount reports whether the caller may create, see, change, or
// delete a service account with the access of account. It applies the rule
// of a service-account key.
func (m *apiKeyManager) managesAccount(account *auth.ServiceAccount) bool {
	return m.manages(&auth.APIKey{
		AttributionClass: auth.APIKeyAttributionServiceAccount,
		WorkspaceAccess:  account.WorkspaceAccess,
		NamespaceGrants:  account.NamespaceGrants,
	})
}

// accountChange is an account as stored before a change and as the change
// stores it, as the last run of a check saw them.
type accountChange struct {
	before, after auth.ServiceAccount
	seen          bool
}

// checkAccountChange returns the check of a change to a service account,
// which applies the manage rule to the account as stored when the change is
// written, since another process may have changed it after the caller read
// it. The stored account must be one the caller manages, else notFound, and
// so must the result, else needsAdmin. Each run records what it saw in
// change.
func (m *apiKeyManager) checkAccountChange(
	change *accountChange, notFound, needsAdmin error,
) func(before, after *auth.ServiceAccount) error {
	return func(before, after *auth.ServiceAccount) error {
		change.before, change.after, change.seen = *before, *after, true
		if !m.managesAccount(before) {
			return notFound
		}
		if !m.managesAccount(after) {
			return needsAdmin
		}
		return nil
	}
}

// projectGrants resolves the project names of grants. A project the caller
// cannot see is reported as one that does not exist.
func (m *apiKeyManager) projectGrants(grants []api.ProjectGrant) ([]auth.NamespaceGrant, error) {
	idsByName := make(map[string]string, len(m.projects))
	for id, access := range m.projects {
		idsByName[strings.ToLower(access.Namespace.Name)] = id
	}
	resolved := make([]auth.NamespaceGrant, 0, len(grants))
	for _, grant := range grants {
		role, err := auth.ParseRole(string(grant.Role))
		if err != nil {
			return nil, badProjectGrantError(fmt.Sprintf("Invalid role for project %q", grant.Project))
		}
		id, ok := idsByName[strings.ToLower(grant.Project)]
		if !ok {
			return nil, badProjectGrantError(fmt.Sprintf("Project %q not found", grant.Project))
		}
		resolved = append(resolved, auth.NamespaceGrant{NamespaceID: id, Role: role})
	}
	return resolved, nil
}

// keepFallback marks each of grants that current holds unchanged as a
// Fallback grant as one still, since the API shows no such mark and an
// update resends the grants it leaves as they are.
func keepFallback(grants, current []auth.NamespaceGrant) {
	for i, grant := range grants {
		if slices.Contains(current, auth.NamespaceGrant{NamespaceID: grant.NamespaceID, Role: grant.Role, Fallback: true}) {
			grants[i].Fallback = true
		}
	}
}

// refuseGrantsOnDeleting refuses grants on a project that is marked
// deleting or no longer registered. Call it holding apiKeyWriteMu, which a
// project delete holds while it removes the project's grants, so a grant
// written after that removal cannot outlive the project.
func (a *API) refuseGrantsOnDeleting(ctx context.Context, grants []auth.NamespaceGrant) error {
	if len(grants) == 0 || a.projectAccess == nil {
		return nil
	}
	registered, err := a.projectAccess.List(ctx, &auth.User{Role: auth.RoleAdmin})
	if err != nil {
		return fmt.Errorf("list projects for API key grants: %w", err)
	}
	for _, grant := range grants {
		i := slices.IndexFunc(registered, func(access namespaceaccess.Access) bool {
			return access.Namespace.ID == grant.NamespaceID
		})
		if i < 0 {
			return badProjectGrantError("Project not found")
		}
		if registered[i].Namespace.Deleting {
			return badProjectGrantError(fmt.Sprintf("Project %q is being deleted", registered[i].Namespace.Name))
		}
	}
	return nil
}

// toAPIKey converts key, naming each project of its grants that the caller
// can see. Grants are left out while projects are off.
func (m *apiKeyManager) toAPIKey(key *auth.APIKey) api.APIKey {
	apiKey := toAPIKey(key)
	apiKey.ProjectGrants = m.namedGrants(key.NamespaceGrants)
	if access := key.EffectiveAccess; access != nil {
		apiKey.EffectiveAccess = &api.APIKeyAccess{
			Role:            api.UserRole(access.Role),
			WorkspaceAccess: toAPIWorkspaceAccess(access.WorkspaceAccess),
			ProjectGrants:   m.namedGrants(access.NamespaceGrants),
		}
	}
	return apiKey
}

// namedGrants names the project of each of grants that the caller can see.
// It returns nil while projects are off or when there are no grants.
func (m *apiKeyManager) namedGrants(projectGrants []auth.NamespaceGrant) *api.ProjectGrants {
	if m == nil || !m.projectsOn || len(projectGrants) == 0 {
		return nil
	}
	grants := make(api.ProjectGrants, 0, len(projectGrants))
	for _, grant := range projectGrants {
		if access, ok := m.projects[grant.NamespaceID]; ok {
			grants = append(grants, api.ProjectGrant{Project: access.Namespace.Name, Role: api.UserRole(grant.Role)})
		}
	}
	return &grants
}

// parseAPIKeyWorkspaceAccess parses the workspace access of a key. A key
// with project grants may be limited to no workspace, which leaves it no
// server-wide role; the auth service checks the rest of that case.
func (a *API) parseAPIKeyWorkspaceAccess(
	ctx context.Context,
	role auth.Role,
	access *api.WorkspaceAccess,
	hasProjectGrants bool,
) (*auth.WorkspaceAccess, error) {
	if hasProjectGrants && access != nil && !access.All && len(access.Grants) == 0 {
		return &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}, nil
	}
	return a.parseAndValidateWorkspaceAccess(ctx, role, access)
}

func badProjectGrantError(message string) *Error {
	return &Error{
		Code:       api.ErrorCodeBadRequest,
		Message:    message,
		HTTPStatus: http.StatusBadRequest,
	}
}

func apiKeyNotFoundError() *Error {
	return &Error{
		Code:       api.ErrorCodeNotFound,
		Message:    "API key not found",
		HTTPStatus: http.StatusNotFound,
	}
}

// errAPIKeyNeedsAdmin is returned when a manager asks for a key that only an
// admin may create or change.
var errAPIKeyNeedsAdmin = &Error{
	Code:       api.ErrorCodeForbidden,
	Message:    "Only an admin can manage an API key with a server-wide role, a workspace grant, a grant on a project the caller does not manage, or another user as owner",
	HTTPStatus: http.StatusForbidden,
}
