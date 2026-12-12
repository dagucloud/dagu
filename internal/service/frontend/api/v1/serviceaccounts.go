// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
)

// ListServiceAccounts returns the service accounts the caller manages (see
// apiKeyManager), by name.
func (a *API) ListServiceAccounts(ctx context.Context, _ api.ListServiceAccountsRequestObject) (api.ListServiceAccountsResponseObject, error) {
	if err := a.requireAPIKeyManagement(); err != nil {
		return nil, err
	}
	manager, err := a.apiKeyManager(ctx)
	if err != nil {
		return nil, err
	}

	accounts, err := a.authService.ListServiceAccounts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]api.ServiceAccount, 0, len(accounts))
	for _, account := range accounts {
		if manager.managesAccount(account.Account) {
			out = append(out, manager.toServiceAccount(account))
		}
	}
	return api.ListServiceAccounts200JSONResponse{ServiceAccounts: out}, nil
}

// CreateServiceAccount creates a service account the caller manages (see
// apiKeyManager).
func (a *API) CreateServiceAccount(ctx context.Context, request api.CreateServiceAccountRequestObject) (api.CreateServiceAccountResponseObject, error) {
	if err := a.requireAPIKeyManagement(); err != nil {
		return nil, err
	}
	manager, err := a.apiKeyManager(ctx)
	if err != nil {
		return nil, err
	}
	if request.Body == nil {
		return nil, invalidRequestBodyError()
	}

	role, err := auth.ParseRole(string(request.Body.Role))
	if err != nil {
		return nil, invalidRoleError()
	}
	var projectGrants []auth.ProjectGrant
	if manager.projectsOn && request.Body.ProjectGrants != nil {
		if projectGrants, err = manager.projectGrants(*request.Body.ProjectGrants); err != nil {
			return nil, err
		}
	}
	workspaceAccess, err := a.parseAPIKeyWorkspaceAccess(ctx, role, request.Body.WorkspaceAccess, len(projectGrants) > 0)
	if err != nil {
		return nil, err
	}
	currentUser, ok := auth.UserFromContext(ctx)
	if !ok {
		return nil, &Error{
			Code:       api.ErrorCodeUnauthorized,
			Message:    "Not authenticated",
			HTTPStatus: http.StatusUnauthorized,
		}
	}
	if !manager.managesAccount(&auth.ServiceAccount{WorkspaceAccess: workspaceAccess, ProjectGrants: projectGrants}) {
		return nil, errServiceAccountNeedsAdmin
	}

	a.apiKeyWriteMu.Lock()
	defer a.apiKeyWriteMu.Unlock()
	if err := a.refuseGrantsOnDeleting(ctx, projectGrants); err != nil {
		return nil, err
	}

	account, err := a.authService.CreateServiceAccount(ctx, authservice.CreateServiceAccountInput{
		Name:            request.Body.Name,
		Description:     valueOf(request.Body.Description),
		Role:            role,
		WorkspaceAccess: workspaceAccess,
		ProjectGrants:   projectGrants,
		// A delete from another process, which marks the project before it
		// removes its grants, may have removed them since the check above.
		Admit: func(ctx context.Context) error { return a.refuseGrantsOnDeleting(ctx, projectGrants) },
	}, currentUser.ID)
	if err != nil {
		return nil, serviceAccountError(err)
	}

	a.logServiceAccountCreate(ctx, account)
	return api.CreateServiceAccount201JSONResponse{
		ServiceAccount: manager.toServiceAccount(&authservice.ServiceAccountWithKeys{Account: account}),
	}, nil
}

// GetServiceAccount returns a service account the caller manages (see
// apiKeyManager), with its keys. Any other account is not found.
func (a *API) GetServiceAccount(ctx context.Context, request api.GetServiceAccountRequestObject) (api.GetServiceAccountResponseObject, error) {
	if err := a.requireAPIKeyManagement(); err != nil {
		return nil, err
	}
	manager, err := a.apiKeyManager(ctx)
	if err != nil {
		return nil, err
	}

	managed, err := a.managedServiceAccount(ctx, manager, request.ServiceAccountId)
	if err != nil {
		return nil, err
	}
	account, err := a.authService.ServiceAccountKeys(ctx, managed)
	if err != nil {
		return nil, err
	}
	keys := make([]api.APIKey, 0, len(account.Keys))
	for _, key := range account.Keys {
		keys = append(keys, manager.toAPIKey(key))
	}
	return api.GetServiceAccount200JSONResponse{
		ServiceAccount: manager.toServiceAccount(account),
		ApiKeys:        keys,
	}, nil
}

// UpdateServiceAccount changes a service account the caller manages, which
// it must still manage after the change (see apiKeyManager).
func (a *API) UpdateServiceAccount(ctx context.Context, request api.UpdateServiceAccountRequestObject) (api.UpdateServiceAccountResponseObject, error) {
	if err := a.requireAPIKeyManagement(); err != nil {
		return nil, err
	}
	manager, err := a.apiKeyManager(ctx)
	if err != nil {
		return nil, err
	}
	if request.Body == nil {
		return nil, invalidRequestBodyError()
	}
	body := request.Body

	// The lock keeps the account as read here until the update writes it.
	a.apiKeyWriteMu.Lock()
	defer a.apiKeyWriteMu.Unlock()
	current, err := a.managedServiceAccount(ctx, manager, request.ServiceAccountId)
	if err != nil {
		return nil, err
	}
	// A change leaves the keys as they are. They are read before it, so a
	// stored change is always answered with success.
	keys, err := a.authService.ServiceAccountKeys(ctx, current)
	if err != nil {
		return nil, err
	}

	input := authservice.UpdateServiceAccountInput{
		Name:        body.Name,
		Description: body.Description,
		Disabled:    body.Disabled,
	}
	if body.Role != nil {
		role, err := auth.ParseRole(string(*body.Role))
		if err != nil {
			return nil, invalidRoleError()
		}
		input.Role = &role
	}
	if manager.projectsOn && body.ProjectGrants != nil {
		projectGrants, err := manager.projectGrants(*body.ProjectGrants)
		if err != nil {
			return nil, err
		}
		if err := a.refuseGrantsOnDeleting(ctx, projectGrants); err != nil {
			return nil, err
		}
		keepFallback(projectGrants, current.ProjectGrants)
		input.ProjectGrants = &projectGrants
	}
	if body.WorkspaceAccess != nil {
		role := current.Role
		if input.Role != nil {
			role = *input.Role
		}
		hasProjectGrants := len(current.ProjectGrants) > 0
		if input.ProjectGrants != nil {
			hasProjectGrants = len(*input.ProjectGrants) > 0
		}
		if input.WorkspaceAccess, err = a.parseAPIKeyWorkspaceAccess(ctx, role, body.WorkspaceAccess, hasProjectGrants); err != nil {
			return nil, err
		}
	}
	// The rule applies to the account as stored when the change is written,
	// which another process may have changed since the read above.
	var before auth.ServiceAccount
	input.Check = func(stored, after *auth.ServiceAccount) error {
		before = *stored
		if !manager.managesAccount(stored) {
			return serviceAccountNotFoundError()
		}
		if !manager.managesAccount(after) {
			return errServiceAccountNeedsAdmin
		}
		return nil
	}

	account, err := a.authService.UpdateServiceAccount(ctx, request.ServiceAccountId, input)
	if err != nil {
		return nil, serviceAccountError(err)
	}

	a.logServiceAccountUpdate(ctx, &before, account)
	if before.Disabled != account.Disabled {
		action := "service_account_enable"
		if account.Disabled {
			action = "service_account_disable"
		}
		a.logAudit(ctx, audit.CategoryAPIKey, action, serviceAccountAuditDetails(account))
	}
	keys.Account = account
	return api.UpdateServiceAccount200JSONResponse{ServiceAccount: manager.toServiceAccount(keys)}, nil
}

// DeleteServiceAccount deletes a service account the caller manages (see
// apiKeyManager), with its keys.
func (a *API) DeleteServiceAccount(ctx context.Context, request api.DeleteServiceAccountRequestObject) (api.DeleteServiceAccountResponseObject, error) {
	if err := a.requireAPIKeyManagement(); err != nil {
		return nil, err
	}
	manager, err := a.apiKeyManager(ctx)
	if err != nil {
		return nil, err
	}

	a.apiKeyWriteMu.Lock()
	defer a.apiKeyWriteMu.Unlock()
	current, err := a.managedServiceAccount(ctx, manager, request.ServiceAccountId)
	if err != nil {
		return nil, err
	}
	if err := a.authService.DeleteServiceAccount(ctx, request.ServiceAccountId); err != nil {
		return nil, serviceAccountError(err)
	}

	a.logAudit(ctx, audit.CategoryAPIKey, "service_account_delete", serviceAccountAuditDetails(current))
	return api.DeleteServiceAccount204Response{}, nil
}

// managedServiceAccount returns the service account with the given ID when
// the caller manages it, and the not-found error of a missing account
// otherwise. It reads no key, so the answer for an account the caller may
// not manage does not depend on the keys.
func (a *API) managedServiceAccount(
	ctx context.Context, manager *apiKeyManager, id string,
) (*auth.ServiceAccount, error) {
	account, err := a.authService.GetServiceAccount(ctx, id)
	if errors.Is(err, auth.ErrServiceAccountNotFound) {
		return nil, serviceAccountNotFoundError()
	}
	if err != nil {
		return nil, err
	}
	if !manager.managesAccount(account) {
		return nil, serviceAccountNotFoundError()
	}
	return account, nil
}

// logServiceAccountCreate writes the audit entry of a created account.
func (a *API) logServiceAccountCreate(ctx context.Context, account *auth.ServiceAccount) {
	details := serviceAccountAuditDetails(account)
	details["role"] = string(account.Role)
	if len(account.ProjectGrants) > 0 {
		details["project_grants"] = account.ProjectGrants
	}
	a.logAudit(ctx, audit.CategoryAPIKey, "service_account_create", details)
}

// logServiceAccountUpdate writes the audit entry of a change to an
// account's name, description, or access, with the new value of each field
// that changed. A request that resends current values, or changes only the
// disabled state, writes none.
func (a *API) logServiceAccountUpdate(ctx context.Context, before, after *auth.ServiceAccount) {
	details := serviceAccountAuditDetails(after)
	unchanged := len(details)
	if before.Name != after.Name {
		details["name"] = after.Name
	}
	if before.Description != after.Description {
		details["description"] = after.Description
	}
	if before.Role != after.Role {
		details["role"] = string(after.Role)
	}
	if !auth.WorkspaceAccessEqual(before.WorkspaceAccess, after.WorkspaceAccess) {
		details["workspace_access"] = toAPIWorkspaceAccess(after.WorkspaceAccess)
	}
	if !sameProjectGrants(before.ProjectGrants, after.ProjectGrants) {
		details["project_grants"] = after.ProjectGrants
	}
	if len(details) > unchanged {
		a.logAudit(ctx, audit.CategoryAPIKey, "service_account_update", details)
	}
}

// sameProjectGrants reports whether a and b hold the same grants, in any
// order.
func sameProjectGrants(a, b []auth.ProjectGrant) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(grant auth.ProjectGrant) bool {
		return !slices.Contains(b, grant)
	})
}

// keyServiceAccount returns the account of a service-account key as the key
// shows it: its ID, name, and access.
func keyServiceAccount(key *auth.APIKey) *auth.ServiceAccount {
	return &auth.ServiceAccount{
		ID:              key.ServiceAccountID,
		Name:            key.ServiceAccountName,
		Role:            key.Role,
		WorkspaceAccess: key.WorkspaceAccess,
		ProjectGrants:   key.ProjectGrants,
	}
}

// serviceAccountAuditDetails names account in an audit entry.
func serviceAccountAuditDetails(account *auth.ServiceAccount) map[string]any {
	return map[string]any{
		"service_account_id":   account.ID,
		"service_account_name": account.Name,
	}
}

// toServiceAccount converts account, naming each project of its grants that
// the caller can see. Its last use is the latest use of any of its keys.
func (m *apiKeyManager) toServiceAccount(account *authservice.ServiceAccountWithKeys) api.ServiceAccount {
	var lastUsedAt *time.Time
	for _, key := range account.Keys {
		if key.LastUsedAt != nil && (lastUsedAt == nil || key.LastUsedAt.After(*lastUsedAt)) {
			lastUsedAt = key.LastUsedAt
		}
	}
	return api.ServiceAccount{
		Id:              account.Account.ID,
		Name:            account.Account.Name,
		Description:     ptrOf(account.Account.Description),
		Role:            api.UserRole(account.Account.Role),
		WorkspaceAccess: toAPIWorkspaceAccess(account.Account.WorkspaceAccess),
		ProjectGrants:   m.namedGrants(account.Account.ProjectGrants),
		Disabled:        account.Account.Disabled,
		KeyCount:        len(account.Keys),
		LastUsedAt:      lastUsedAt,
		CreatedAt:       account.Account.CreatedAt,
		CreatedBy:       account.Account.CreatedBy,
		UpdatedAt:       account.Account.UpdatedAt,
	}
}

// serviceAccountError maps a service account error of the auth service to
// its API error.
func serviceAccountError(err error) error {
	switch {
	case errors.Is(err, auth.ErrServiceAccountNotFound):
		return serviceAccountNotFoundError()
	case errors.Is(err, auth.ErrServiceAccountNameTaken):
		return &Error{
			Code:       api.ErrorCodeAlreadyExists,
			Message:    "Service account with this name already exists",
			HTTPStatus: http.StatusConflict,
		}
	case errors.Is(err, auth.ErrInvalidServiceAccountName):
		return &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "Service account name must have 1 to 64 characters",
			HTTPStatus: http.StatusBadRequest,
		}
	case errors.Is(err, auth.ErrInvalidServiceAccountDescription):
		return &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "Service account description must have at most 500 characters",
			HTTPStatus: http.StatusBadRequest,
		}
	case errors.Is(err, auth.ErrInvalidWorkspaceAccess):
		return badWorkspaceAccessError(err.Error())
	case errors.Is(err, auth.ErrInvalidProjectGrant):
		return badProjectGrantError(err.Error())
	}
	return err
}

func serviceAccountNotFoundError() *Error {
	return &Error{
		Code:       api.ErrorCodeNotFound,
		Message:    "Service account not found",
		HTTPStatus: http.StatusNotFound,
	}
}

func invalidRequestBodyError() *Error {
	return &Error{
		Code:       api.ErrorCodeBadRequest,
		Message:    "Invalid request body",
		HTTPStatus: http.StatusBadRequest,
	}
}

func invalidRoleError() *Error {
	return &Error{
		Code:       api.ErrorCodeBadRequest,
		Message:    "Invalid role",
		HTTPStatus: http.StatusBadRequest,
	}
}

// errServiceAccountNeedsAdmin is returned when a manager asks for an account
// that only an admin may create or change.
var errServiceAccountNeedsAdmin = &Error{
	Code:       api.ErrorCodeForbidden,
	Message:    "Only an admin can manage a service account with a server-wide role, a workspace grant, or a grant on a project the caller does not manage",
	HTTPStatus: http.StatusForbidden,
}
