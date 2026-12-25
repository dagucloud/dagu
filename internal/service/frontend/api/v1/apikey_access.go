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
// An admin manages every key. A manager of a namespace also manages each key
// whose only roles are grants on namespaces in which the caller is manager,
// up to the manager role, and that is a service account or owned by the
// caller. A key with a server-wide role, a workspace grant, or another user
// as owner needs an admin.
type apiKeyManager struct {
	// user is the caller while roles apply to it.
	user  *auth.User
	admin bool
	// namespacesOn reports that the API surface of namespaces is on.
	namespacesOn bool
	// namespaces holds the namespaces the caller can see, by ID.
	namespaces map[string]namespaceaccess.Access
}

// apiKeyManager returns what the caller of an API key route manages. While
// the API surface of namespaces is off, the caller must be an admin.
func (a *API) apiKeyManager(ctx context.Context) (*apiKeyManager, error) {
	if a.namespaceAccess == nil {
		if err := a.requireAdmin(ctx); err != nil {
			return nil, err
		}
		return &apiKeyManager{admin: true}, nil
	}

	manager := &apiKeyManager{namespacesOn: true}
	checkedUser, err := a.namespaceCaller(ctx)
	if err != nil {
		return nil, err
	}
	if a.rolesApply(ctx) {
		manager.user = checkedUser
	}
	manager.admin = checkedUser.Role.IsAdmin()

	visible, err := a.namespaceAccess.List(ctx, checkedUser)
	if err != nil {
		return nil, fmt.Errorf("list namespaces for API key access: %w", err)
	}
	manager.namespaces = make(map[string]namespaceaccess.Access, len(visible))
	managesNamespace := false
	for _, access := range visible {
		manager.namespaces[access.Namespace.ID] = access
		managesNamespace = managesNamespace || access.Role == auth.RoleManager
	}
	if !manager.admin && !managesNamespace {
		return nil, errInsufficientPermissions
	}
	return manager, nil
}

// manages reports whether the caller may create, see, change, or delete a key
// with the workspace access, namespace grants, and owner of key.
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
		if namespace, ok := m.namespaces[grant.NamespaceID]; !ok || namespace.Role != auth.RoleManager {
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

// namespaceGrants resolves the namespace names of grants. A namespace the caller
// cannot see is reported as one that does not exist.
func (m *apiKeyManager) namespaceGrants(grants []api.NamespaceGrant) ([]auth.NamespaceGrant, error) {
	idsByName := make(map[string]string, len(m.namespaces))
	for id, access := range m.namespaces {
		idsByName[strings.ToLower(access.Namespace.Name)] = id
	}
	resolved := make([]auth.NamespaceGrant, 0, len(grants))
	for _, grant := range grants {
		role, err := auth.ParseRole(string(grant.Role))
		if err != nil {
			return nil, badNamespaceGrantError(fmt.Sprintf("Invalid role for namespace %q", grant.Namespace))
		}
		id, ok := idsByName[strings.ToLower(grant.Namespace)]
		if !ok {
			return nil, badNamespaceGrantError(fmt.Sprintf("Namespace %q not found", grant.Namespace))
		}
		resolved = append(resolved, auth.NamespaceGrant{NamespaceID: id, Role: role})
	}
	return resolved, nil
}

// readLegacyGrants reads the projectGrants of a client of a release with
// projects into grants. A request that gives both must give the same grants.
func readLegacyGrants(legacy *[]api.LegacyNamespaceGrant, grants **api.NamespaceGrants) error {
	if legacy == nil {
		return nil
	}
	converted := make(api.NamespaceGrants, len(*legacy))
	for i, grant := range *legacy {
		converted[i] = api.NamespaceGrant{Namespace: grant.Project, Role: grant.Role}
	}
	if *grants != nil && !slices.Equal(**grants, converted) {
		return badNamespaceGrantError("Grants take namespaceGrants or its old name projectGrants, not two different lists")
	}
	*grants = &converted
	return nil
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

// refuseGrantsOnDeleting refuses grants on a namespace that is marked
// deleting or no longer registered. Call it holding apiKeyWriteMu, which a
// namespace delete holds while it removes the namespace's grants, so a grant
// written after that removal cannot outlive the namespace.
func (a *API) refuseGrantsOnDeleting(ctx context.Context, grants []auth.NamespaceGrant) error {
	if len(grants) == 0 || a.namespaceAccess == nil {
		return nil
	}
	registered, err := a.namespaceAccess.List(ctx, &auth.User{Role: auth.RoleAdmin})
	if err != nil {
		return fmt.Errorf("list namespaces for API key grants: %w", err)
	}
	for _, grant := range grants {
		i := slices.IndexFunc(registered, func(access namespaceaccess.Access) bool {
			return access.Namespace.ID == grant.NamespaceID
		})
		if i < 0 {
			return badNamespaceGrantError("Namespace not found")
		}
		if registered[i].Namespace.Deleting {
			return badNamespaceGrantError(fmt.Sprintf("Namespace %q is being deleted", registered[i].Namespace.Name))
		}
	}
	return nil
}

// toAPIKey converts key, naming each namespace of its grants that the caller
// can see. Grants are left out while the API surface of namespaces is off.
func (m *apiKeyManager) toAPIKey(key *auth.APIKey) api.APIKey {
	apiKey := toAPIKey(key)
	apiKey.NamespaceGrants = m.namedGrants(key.NamespaceGrants)
	if access := key.EffectiveAccess; access != nil {
		apiKey.EffectiveAccess = &api.APIKeyAccess{
			Role:            apiServerRole(access.Role, access.WorkspaceAccess),
			NamespaceGrants: m.namedGrants(access.NamespaceGrants),
		}
	}
	return apiKey
}

// namedGrants names the namespace of each of grants that the caller can see.
// It returns nil while the API surface of namespaces is off or when there are
// no grants.
func (m *apiKeyManager) namedGrants(namespaceGrants []auth.NamespaceGrant) *api.NamespaceGrants {
	if m == nil || !m.namespacesOn || len(namespaceGrants) == 0 {
		return nil
	}
	grants := make(api.NamespaceGrants, 0, len(namespaceGrants))
	for _, grant := range namespaceGrants {
		if access, ok := m.namespaces[grant.NamespaceID]; ok {
			grants = append(grants, api.NamespaceGrant{Namespace: access.Namespace.Name, Role: api.UserRole(grant.Role)})
		}
	}
	return &grants
}

// storedAccess returns the role and workspace access that store the
// server-wide role of a user or key. A nil role stores no server-wide role,
// which leaves the account the roles of its namespace grants alone; the auth
// service refuses such an account without grants.
func storedAccess(role *api.UserRole) (auth.Role, *auth.WorkspaceAccess, error) {
	if role == nil {
		return auth.RoleViewer, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}, nil
	}
	parsed, err := auth.ParseRole(string(*role))
	if err != nil {
		return auth.RoleNone, nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "Invalid role",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	return parsed, auth.AllWorkspaceAccess(), nil
}

// updatedAccess returns the role and workspace access that an update with
// role and clearRole stores, or nil ones when it leaves the server-wide role
// as it is.
func updatedAccess(role *api.UserRole, clearRole *bool) (*auth.Role, *auth.WorkspaceAccess, error) {
	clearing := valueOf(clearRole)
	if role != nil && clearing {
		return nil, nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "role and clearRole cannot be sent together",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	if role == nil && !clearing {
		return nil, nil, nil
	}
	stored, access, err := storedAccess(role)
	if err != nil {
		return nil, nil, err
	}
	return &stored, access, nil
}

// apiServerRole returns the server-wide role of a user or key with the
// stored role and workspace access, or nil when it has none.
func apiServerRole(role auth.Role, access *auth.WorkspaceAccess) *api.UserRole {
	serverRole := auth.ServerRole(role, access)
	if !serverRole.IsSet() {
		return nil
	}
	return ptrOf(api.UserRole(serverRole))
}

func badNamespaceGrantError(message string) *Error {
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
	Message:    "Only an admin can manage an API key with a server-wide role, a grant on a namespace the caller does not manage, or another user as owner",
	HTTPStatus: http.StatusForbidden,
}
