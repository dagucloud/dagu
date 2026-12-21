// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/license"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
)

// ListUsers returns a list of all users. Requires admin role.
func (a *API) ListUsers(ctx context.Context, _ api.ListUsersRequestObject) (api.ListUsersResponseObject, error) {
	if err := a.requireUserManagement(); err != nil {
		return nil, err
	}
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}

	users, err := a.authService.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	grants, err := a.userGrants(ctx)
	if err != nil {
		return nil, err
	}
	mapping := a.currentOIDCMapping()
	workspaceSync := a.oidcWorkspaceSync(mapping)

	apiUsers := make([]api.User, len(users))
	for i, user := range users {
		apiUsers[i] = grants.toAPIUser(user)
	}
	return api.ListUsers200JSONResponse{
		Users:                           apiUsers,
		OidcWorkspaceAccessSyncEnabled:  &workspaceSync,
		ManagedRoleProviders:            a.managedProviders(a.oidcRoleSync(mapping)),
		ManagedWorkspaceAccessProviders: a.managedProviders(workspaceSync),
	}, nil
}

// userGrants returns the namespaces in which an admin grants users roles, or
// nil while namespaces are off, when users have no namespace grants.
func (a *API) userGrants(ctx context.Context) (*apiKeyManager, error) {
	if a.namespaceAccess == nil {
		return nil, nil
	}
	return a.apiKeyManager(ctx)
}

// toAPIUser converts user, naming each namespace of its grants. Grants are
// left out while namespaces are off.
func (m *apiKeyManager) toAPIUser(user *auth.User) api.User {
	apiUser := toAPIUser(user)
	apiUser.NamespaceGrants = m.namedGrants(user.NamespaceGrants)
	return apiUser
}

func (a *API) managedProviders(oidcSyncEnabled bool) []api.UserAuthProvider {
	providers := make([]api.UserAuthProvider, 0, 2)
	if oidcSyncEnabled {
		providers = append(providers, api.UserAuthProviderOidc)
	}
	if a.config == nil {
		return providers
	}
	if a.licenseManager != nil && !a.licenseManager.Checker().IsFeatureEnabled(license.FeatureSSO) {
		return providers
	}
	authConfig := a.config.Server.Auth
	if authConfig.Mode == config.AuthModeBuiltin &&
		authConfig.Proxy.Enabled &&
		!authConfig.Proxy.RoleMapping.SkipOrgRoleSync {
		providers = append(providers, api.UserAuthProviderProxy)
	}
	return providers
}

func (a *API) currentOIDCMapping() config.OIDCRoleMapping {
	if a.config == nil {
		return config.OIDCRoleMapping{}
	}
	if a.oidcRoleMapping != nil {
		return a.oidcRoleMapping()
	}
	return a.config.Server.Auth.OIDC.RoleMapping
}

func (a *API) oidcWorkspaceSync(mapping config.OIDCRoleMapping) bool {
	return a.oidcSyncEnabled(mapping) && mapping.WorkspaceAccessPolicyActive()
}

func (a *API) oidcRoleSync(mapping config.OIDCRoleMapping) bool {
	if !a.oidcSyncEnabled(mapping) {
		return false
	}
	return len(mapping.GroupMappings) > 0 ||
		mapping.RoleAttributePath != "" ||
		mapping.WorkspaceAccessPolicyActive()
}

func (a *API) oidcSyncEnabled(mapping config.OIDCRoleMapping) bool {
	if a.config == nil {
		return false
	}
	if a.licenseManager != nil && !a.licenseManager.Checker().IsFeatureEnabled(license.FeatureSSO) {
		return false
	}
	authConfig := a.config.Server.Auth
	return authConfig.Mode == config.AuthModeBuiltin &&
		authConfig.OIDC.IsConfigured() &&
		!mapping.SkipOrgRoleSync
}

// requireLicensedAccess checks that, without an RBAC license, a user request
// either leaves access as it is or makes the user an admin of every
// workspace. A nil field leaves that part of access as it is.
func (a *API) requireLicensedAccess(role *api.UserRole, access *api.WorkspaceAccess, grants *api.NamespaceGrants) error {
	if a.licenseManager != nil && a.licenseManager.Checker().IsFeatureEnabled(license.FeatureRBAC) {
		return nil
	}
	if role == nil && access == nil && grants == nil {
		return nil
	}
	if role == nil || *role != api.UserRoleAdmin {
		return errRBACNotLicensed
	}
	if access != nil && !access.All {
		return errRBACNotLicensed
	}
	if grants != nil && len(*grants) > 0 {
		return errRBACNotLicensed
	}
	return nil
}

// errLastAdmin refuses a change that would leave no enabled admin.
var errLastAdmin = &Error{
	Code:       api.ErrorCodeForbidden,
	Message:    "At least one enabled admin must remain",
	HTTPStatus: http.StatusForbidden,
}

// CreateUser creates a new user. Requires admin role.
func (a *API) CreateUser(ctx context.Context, request api.CreateUserRequestObject) (api.CreateUserResponseObject, error) {
	if err := a.requireUserManagement(); err != nil {
		return nil, err
	}
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}

	if request.Body == nil {
		return nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "Invalid request body",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	if err := readLegacyGrants(request.Body.ProjectGrants, &request.Body.NamespaceGrants); err != nil {
		return nil, err
	}
	if err := a.requireLicensedAccess(&request.Body.Role, request.Body.WorkspaceAccess, request.Body.NamespaceGrants); err != nil {
		return nil, err
	}

	role, err := auth.ParseRole(string(request.Body.Role))
	if err != nil {
		return nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "Invalid role",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	grants, err := a.userGrants(ctx)
	if err != nil {
		return nil, err
	}
	var namespaceGrants []auth.NamespaceGrant
	if grants != nil && request.Body.NamespaceGrants != nil {
		if namespaceGrants, err = grants.namespaceGrants(*request.Body.NamespaceGrants); err != nil {
			return nil, err
		}
	}
	workspaceAccess, err := a.parseAPIKeyWorkspaceAccess(ctx, role, request.Body.WorkspaceAccess, len(namespaceGrants) > 0)
	if err != nil {
		return nil, err
	}

	// A namespace delete removes grants under the same lock, so no grant
	// written here outlives its namespace.
	a.apiKeyWriteMu.Lock()
	defer a.apiKeyWriteMu.Unlock()
	if err := a.refuseGrantsOnDeleting(ctx, namespaceGrants); err != nil {
		return nil, err
	}

	user, err := a.authService.CreateUser(ctx, authservice.CreateUserInput{
		Username:        request.Body.Username,
		Password:        request.Body.Password,
		Role:            role,
		WorkspaceAccess: workspaceAccess,
		NamespaceGrants: namespaceGrants,
	})
	if err != nil {
		if errors.Is(err, auth.ErrUserAlreadyExists) {
			return nil, &Error{
				Code:       api.ErrorCodeAlreadyExists,
				Message:    "Username already exists",
				HTTPStatus: http.StatusConflict,
			}
		}
		if errors.Is(err, auth.ErrInvalidUsername) {
			return nil, &Error{
				Code:       api.ErrorCodeBadRequest,
				Message:    "Invalid username",
				HTTPStatus: http.StatusBadRequest,
			}
		}
		if errors.Is(err, authservice.ErrWeakPassword) {
			return nil, &Error{
				Code:       api.ErrorCodeBadRequest,
				Message:    "Password does not meet security requirements",
				HTTPStatus: http.StatusBadRequest,
			}
		}
		if errors.Is(err, auth.ErrInvalidWorkspaceAccess) {
			return nil, badWorkspaceAccessError(err.Error())
		}
		if errors.Is(err, auth.ErrInvalidNamespaceGrant) {
			return nil, badNamespaceGrantError(err.Error())
		}
		return nil, err
	}

	createDetails := map[string]any{
		"target_user_id":  user.ID,
		"target_username": user.Username,
		"role":            string(user.Role),
	}
	if named := grants.namedGrants(user.NamespaceGrants); named != nil {
		createDetails["namespace_grants"] = named
	}
	a.logAudit(ctx, audit.CategoryUser, "user_create", createDetails)

	return api.CreateUser201JSONResponse{
		User: grants.toAPIUser(user),
	}, nil
}

// GetUser returns a specific user by ID. Requires admin role.
func (a *API) GetUser(ctx context.Context, request api.GetUserRequestObject) (api.GetUserResponseObject, error) {
	if err := a.requireUserManagement(); err != nil {
		return nil, err
	}
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}

	user, err := a.authService.GetUser(ctx, request.UserId)
	if err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			return nil, &Error{
				Code:       api.ErrorCodeNotFound,
				Message:    "User not found",
				HTTPStatus: http.StatusNotFound,
			}
		}
		return nil, err
	}
	grants, err := a.userGrants(ctx)
	if err != nil {
		return nil, err
	}

	return api.GetUser200JSONResponse{
		User: grants.toAPIUser(user),
	}, nil
}

// UpdateUser updates a user's information. Requires admin role.
func (a *API) UpdateUser(ctx context.Context, request api.UpdateUserRequestObject) (api.UpdateUserResponseObject, error) {
	if err := a.requireUserManagement(); err != nil {
		return nil, err
	}
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}

	if request.Body == nil {
		return nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "Invalid request body",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	if err := readLegacyGrants(request.Body.ProjectGrants, &request.Body.NamespaceGrants); err != nil {
		return nil, err
	}
	if err := a.requireLicensedAccess(request.Body.Role, request.Body.WorkspaceAccess, request.Body.NamespaceGrants); err != nil {
		return nil, err
	}

	grants, err := a.userGrants(ctx)
	if err != nil {
		return nil, err
	}
	// The lock keeps the grants as checked here until the update writes
	// them; a namespace delete removes grants under the same lock.
	a.apiKeyWriteMu.Lock()
	defer a.apiKeyWriteMu.Unlock()

	input := authservice.UpdateUserInput{}
	if request.Body.Username != nil {
		input.Username = request.Body.Username
	}
	if request.Body.Role != nil {
		role, err := auth.ParseRole(string(*request.Body.Role))
		if err != nil {
			return nil, &Error{
				Code:       api.ErrorCodeBadRequest,
				Message:    "Invalid role",
				HTTPStatus: http.StatusBadRequest,
			}
		}
		input.Role = &role
	}
	var currentUser *auth.User
	loadCurrent := func() error {
		if currentUser != nil {
			return nil
		}
		user, err := a.authService.GetUser(ctx, request.UserId)
		if err != nil {
			if errors.Is(err, auth.ErrUserNotFound) {
				return &Error{
					Code:       api.ErrorCodeNotFound,
					Message:    "User not found",
					HTTPStatus: http.StatusNotFound,
				}
			}
			return err
		}
		currentUser = user
		return nil
	}
	if grants != nil && request.Body.NamespaceGrants != nil {
		if err := loadCurrent(); err != nil {
			return nil, err
		}
		namespaceGrants, err := grants.namespaceGrants(*request.Body.NamespaceGrants)
		if err != nil {
			return nil, err
		}
		if err := a.refuseGrantsOnDeleting(ctx, namespaceGrants); err != nil {
			return nil, err
		}
		keepFallback(namespaceGrants, currentUser.NamespaceGrants)
		input.NamespaceGrants = &namespaceGrants
	}
	if request.Body.WorkspaceAccess != nil {
		var roleForAccess auth.Role
		if input.Role != nil {
			roleForAccess = *input.Role
		} else {
			if err := loadCurrent(); err != nil {
				return nil, err
			}
			roleForAccess = currentUser.Role
		}
		// A request that leaves the grants out keeps the user's own.
		var hasNamespaceGrants bool
		switch {
		case input.NamespaceGrants != nil:
			hasNamespaceGrants = len(*input.NamespaceGrants) > 0
		case grants != nil:
			if err := loadCurrent(); err != nil {
				return nil, err
			}
			hasNamespaceGrants = len(currentUser.NamespaceGrants) > 0
		}
		workspaceAccess, err := a.parseAPIKeyWorkspaceAccess(ctx, roleForAccess, request.Body.WorkspaceAccess, hasNamespaceGrants)
		if err != nil {
			return nil, err
		}
		input.WorkspaceAccess = workspaceAccess
	}
	if request.Body.IsDisabled != nil {
		// Prevent self-disable
		if *request.Body.IsDisabled {
			currentUser, ok := auth.UserFromContext(ctx)
			if ok && currentUser.ID == request.UserId {
				return nil, &Error{
					Code:       api.ErrorCodeForbidden,
					Message:    "Cannot disable your own account",
					HTTPStatus: http.StatusForbidden,
				}
			}
		}
		input.IsDisabled = request.Body.IsDisabled
	}

	user, err := a.authService.UpdateUser(ctx, request.UserId, input)
	if err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			return nil, &Error{
				Code:       api.ErrorCodeNotFound,
				Message:    "User not found",
				HTTPStatus: http.StatusNotFound,
			}
		}
		if errors.Is(err, authservice.ErrLastAdmin) {
			return nil, errLastAdmin
		}
		if errors.Is(err, auth.ErrUserAlreadyExists) {
			return nil, &Error{
				Code:       api.ErrorCodeAlreadyExists,
				Message:    "Username already exists",
				HTTPStatus: http.StatusConflict,
			}
		}
		if errors.Is(err, auth.ErrInvalidUsername) {
			return nil, &Error{
				Code:       api.ErrorCodeBadRequest,
				Message:    "Invalid username",
				HTTPStatus: http.StatusBadRequest,
			}
		}
		if errors.Is(err, auth.ErrInvalidWorkspaceAccess) {
			return nil, badWorkspaceAccessError(err.Error())
		}
		if errors.Is(err, auth.ErrInvalidNamespaceGrant) {
			return nil, badNamespaceGrantError(err.Error())
		}
		return nil, err
	}

	changes := map[string]any{"target_user_id": request.UserId}
	if input.Username != nil {
		changes["username"] = *input.Username
	}
	if input.Role != nil {
		changes["role"] = string(*input.Role)
	}
	if input.WorkspaceAccess != nil {
		changes["workspace_access"] = toAPIWorkspaceAccess(input.WorkspaceAccess)
	}
	if input.NamespaceGrants != nil {
		changes["namespace_grants"] = grants.namedGrants(*input.NamespaceGrants)
	}
	if input.IsDisabled != nil {
		changes["is_disabled"] = *input.IsDisabled
	}
	a.logAudit(ctx, audit.CategoryUser, "user_update", changes)

	return api.UpdateUser200JSONResponse{
		User: grants.toAPIUser(user),
	}, nil
}

// DeleteUser deletes a user account. Requires admin role. Cannot delete yourself.
func (a *API) DeleteUser(ctx context.Context, request api.DeleteUserRequestObject) (api.DeleteUserResponseObject, error) {
	if err := a.requireUserManagement(); err != nil {
		return nil, err
	}
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}

	// Get current user to prevent self-deletion
	currentUser, ok := auth.UserFromContext(ctx)
	if !ok {
		return nil, &Error{
			Code:       api.ErrorCodeUnauthorized,
			Message:    "Not authenticated",
			HTTPStatus: http.StatusUnauthorized,
		}
	}

	// Get target user info before deletion for audit logging
	targetUser, _ := a.authService.GetUser(ctx, request.UserId)

	err := a.authService.DeleteUser(ctx, request.UserId, currentUser.ID)
	if err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			return nil, &Error{
				Code:       api.ErrorCodeNotFound,
				Message:    "User not found",
				HTTPStatus: http.StatusNotFound,
			}
		}
		if errors.Is(err, authservice.ErrCannotDeleteSelf) {
			return nil, &Error{
				Code:       api.ErrorCodeForbidden,
				Message:    "Cannot delete your own account",
				HTTPStatus: http.StatusForbidden,
			}
		}
		if errors.Is(err, authservice.ErrLastAdmin) {
			return nil, errLastAdmin
		}
		return nil, err
	}

	deleteDetails := map[string]string{"target_user_id": request.UserId}
	if targetUser != nil {
		deleteDetails["target_username"] = targetUser.Username
	}
	a.logAudit(ctx, audit.CategoryUser, "user_delete", deleteDetails)

	return api.DeleteUser204Response{}, nil
}

// ResetUserPassword resets a user's password. Requires admin role.
func (a *API) ResetUserPassword(ctx context.Context, request api.ResetUserPasswordRequestObject) (api.ResetUserPasswordResponseObject, error) {
	if err := a.requireUserManagement(); err != nil {
		return nil, err
	}
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}

	if request.Body == nil {
		return nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "Invalid request body",
			HTTPStatus: http.StatusBadRequest,
		}
	}

	// Get target user info for audit logging
	targetUser, _ := a.authService.GetUser(ctx, request.UserId)

	err := a.authService.ResetPassword(ctx, request.UserId, request.Body.NewPassword)
	if err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			return nil, &Error{
				Code:       api.ErrorCodeNotFound,
				Message:    "User not found",
				HTTPStatus: http.StatusNotFound,
			}
		}
		if errors.Is(err, authservice.ErrWeakPassword) {
			return nil, &Error{
				Code:       api.ErrorCodeBadRequest,
				Message:    "Password does not meet security requirements",
				HTTPStatus: http.StatusBadRequest,
			}
		}
		if errors.Is(err, authservice.ErrExternalAuthPasswordManagement) {
			return nil, &Error{
				Code:       api.ErrorCodeForbidden,
				Message:    "Password is managed by the authentication provider for this user",
				HTTPStatus: http.StatusForbidden,
			}
		}
		return nil, err
	}

	resetDetails := map[string]string{"target_user_id": request.UserId}
	if targetUser != nil {
		resetDetails["target_username"] = targetUser.Username
	}
	a.logAudit(ctx, audit.CategoryUser, "password_reset", resetDetails)

	return api.ResetUserPassword200JSONResponse{
		Message: "Password reset successfully",
	}, nil
}
