// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
)

// ListAPIKeys returns the API keys the caller manages (see apiKeyManager).
func (a *API) ListAPIKeys(ctx context.Context, _ api.ListAPIKeysRequestObject) (api.ListAPIKeysResponseObject, error) {
	if err := a.requireAPIKeyManagement(); err != nil {
		return nil, err
	}
	manager, err := a.apiKeyManager(ctx)
	if err != nil {
		return nil, err
	}

	keys, err := a.authService.ListAPIKeys(ctx)
	if err != nil {
		return nil, err
	}

	apiKeys := make([]api.APIKey, 0, len(keys))
	for _, key := range keys {
		if manager.manages(key) {
			apiKeys = append(apiKeys, manager.toAPIKey(key))
		}
	}
	return api.ListAPIKeys200JSONResponse{
		ApiKeys: apiKeys,
	}, nil
}

// CreateAPIKey creates a new API key the caller manages (see apiKeyManager).
func (a *API) CreateAPIKey(ctx context.Context, request api.CreateAPIKeyRequestObject) (api.CreateAPIKeyResponseObject, error) {
	if err := a.requireAPIKeyManagement(); err != nil {
		return nil, err
	}
	manager, err := a.apiKeyManager(ctx)
	if err != nil {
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

	role, err := auth.ParseRole(string(request.Body.Role))
	if err != nil {
		return nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "Invalid role",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	var namespaceGrants []auth.NamespaceGrant
	if manager.namespacesOn && request.Body.NamespaceGrants != nil {
		if namespaceGrants, err = manager.namespaceGrants(*request.Body.NamespaceGrants); err != nil {
			return nil, err
		}
	}
	workspaceAccess, err := a.parseAPIKeyWorkspaceAccess(ctx, role, request.Body.WorkspaceAccess, len(namespaceGrants) > 0)
	if err != nil {
		return nil, err
	}
	if len(request.Body.AllowedSurfaces) == 0 {
		return nil, invalidAPIKeySurfaceError()
	}
	if request.Body.AttributionClass == "" {
		return nil, invalidAPIKeyAttributionError()
	}
	allowedSurfaces := toAuthAPIKeySurfaces(request.Body.AllowedSurfaces)
	attributionClass := auth.APIKeyAttributionClass(request.Body.AttributionClass)

	// Get current user for createdBy
	currentUser, ok := auth.UserFromContext(ctx)
	if !ok {
		return nil, &Error{
			Code:       api.ErrorCodeUnauthorized,
			Message:    "Not authenticated",
			HTTPStatus: http.StatusUnauthorized,
		}
	}
	if !manager.manages(&auth.APIKey{
		WorkspaceAccess:  workspaceAccess,
		NamespaceGrants:  namespaceGrants,
		AttributionClass: attributionClass,
		OwnerUserID:      valueOf(request.Body.OwnerUserId),
	}) {
		return nil, errAPIKeyNeedsAdmin
	}

	a.apiKeyWriteMu.Lock()
	defer a.apiKeyWriteMu.Unlock()
	if err := a.refuseGrantsOnDeleting(ctx, namespaceGrants); err != nil {
		return nil, err
	}

	result, err := a.authService.CreateAPIKey(ctx, authservice.CreateAPIKeyInput{
		Name:               request.Body.Name,
		Description:        valueOf(request.Body.Description),
		Role:               role,
		WorkspaceAccess:    workspaceAccess,
		AllowedSurfaces:    allowedSurfaces,
		AttributionClass:   attributionClass,
		OwnerUserID:        valueOf(request.Body.OwnerUserId),
		ServiceAccountName: valueOf(request.Body.ServiceAccountName),
		NamespaceGrants:    namespaceGrants,
		ExpiresAt:          request.Body.ExpiresAt,
		// A delete from another process, which marks the namespace before it
		// removes its grants, may have removed them since the check above,
		// so a key that would keep a grant on such a namespace is not kept.
		Admit: func(ctx context.Context) error { return a.refuseGrantsOnDeleting(ctx, namespaceGrants) },
	}, currentUser.ID)
	if err != nil {
		return nil, apiKeyError(err)
	}

	if result.APIKey.AttributionClass == auth.APIKeyAttributionServiceAccount {
		a.logServiceAccountCreate(ctx, keyServiceAccount(result.APIKey))
	}
	createDetails := keyAuditDetails(result.APIKey)
	createDetails["role"] = string(result.APIKey.Role)
	createDetails["allowed_surfaces"] = auth.APIKeySurfaceStrings(result.APIKey.AllowedSurfaces)
	createDetails["attribution_class"] = string(result.APIKey.AttributionClass)
	if len(namespaceGrants) > 0 {
		createDetails["namespace_grants"] = namespaceGrants
	}
	if result.APIKey.ExpiresAt != nil {
		createDetails["expires_at"] = result.APIKey.ExpiresAt
	}
	a.logAudit(ctx, audit.CategoryAPIKey, "api_key_create", createDetails)

	return api.CreateAPIKey201JSONResponse{
		ApiKey: manager.toAPIKey(result.APIKey),
		Key:    result.FullKey,
	}, nil
}

// GetAPIKey returns an API key the caller manages (see apiKeyManager). Any
// other key is not found.
func (a *API) GetAPIKey(ctx context.Context, request api.GetAPIKeyRequestObject) (api.GetAPIKeyResponseObject, error) {
	if err := a.requireAPIKeyManagement(); err != nil {
		return nil, err
	}
	manager, err := a.apiKeyManager(ctx)
	if err != nil {
		return nil, err
	}

	key, err := a.managedAPIKey(ctx, manager, request.KeyId)
	if err != nil {
		return nil, err
	}

	return api.GetAPIKey200JSONResponse{
		ApiKey: manager.toAPIKey(key),
	}, nil
}

// UpdateAPIKey updates an API key the caller manages, which it must still
// manage after the update (see apiKeyManager).
func (a *API) UpdateAPIKey(ctx context.Context, request api.UpdateAPIKeyRequestObject) (api.UpdateAPIKeyResponseObject, error) {
	if err := a.requireAPIKeyManagement(); err != nil {
		return nil, err
	}
	manager, err := a.apiKeyManager(ctx)
	if err != nil {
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

	// While the API surface of namespaces is on, the key's current grants
	// decide who may change it and how its workspace access is checked. The
	// lock keeps the key as read here until the update writes it.
	a.apiKeyWriteMu.Lock()
	defer a.apiKeyWriteMu.Unlock()
	var currentKey *auth.APIKey
	if manager.namespacesOn {
		if currentKey, err = a.managedAPIKey(ctx, manager, request.KeyId); err != nil {
			return nil, err
		}
	}

	input := authservice.UpdateAPIKeyInput{}
	if request.Body.Name != nil {
		input.Name = request.Body.Name
	}
	if request.Body.Description != nil {
		input.Description = request.Body.Description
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
	if manager.namespacesOn && request.Body.NamespaceGrants != nil {
		namespaceGrants, err := manager.namespaceGrants(*request.Body.NamespaceGrants)
		if err != nil {
			return nil, err
		}
		if err := a.refuseGrantsOnDeleting(ctx, namespaceGrants); err != nil {
			return nil, err
		}
		keepFallback(namespaceGrants, currentKey.NamespaceGrants)
		input.NamespaceGrants = &namespaceGrants
	}
	if request.Body.WorkspaceAccess != nil {
		var roleForAccess auth.Role
		if input.Role != nil {
			roleForAccess = *input.Role
		} else {
			if currentKey == nil {
				if currentKey, err = a.managedAPIKey(ctx, manager, request.KeyId); err != nil {
					return nil, err
				}
			}
			roleForAccess = currentKey.Role
		}
		hasNamespaceGrants := currentKey != nil && len(currentKey.NamespaceGrants) > 0
		if input.NamespaceGrants != nil {
			hasNamespaceGrants = len(*input.NamespaceGrants) > 0
		}
		workspaceAccess, err := a.parseAPIKeyWorkspaceAccess(ctx, roleForAccess, request.Body.WorkspaceAccess, hasNamespaceGrants)
		if err != nil {
			return nil, err
		}
		input.WorkspaceAccess = workspaceAccess
	}
	if request.Body.AllowedSurfaces != nil {
		if len(*request.Body.AllowedSurfaces) == 0 {
			return nil, invalidAPIKeySurfaceError()
		}
		allowedSurfaces := toAuthAPIKeySurfaces(*request.Body.AllowedSurfaces)
		input.AllowedSurfaces = &allowedSurfaces
	}
	if request.Body.AttributionClass != nil {
		attributionClass := auth.APIKeyAttributionClass(*request.Body.AttributionClass)
		input.AttributionClass = &attributionClass
	}
	if request.Body.OwnerUserId != nil {
		input.OwnerUserID = request.Body.OwnerUserId
	}
	if request.Body.ServiceAccountName != nil {
		input.ServiceAccountName = request.Body.ServiceAccountName
	}
	setExpiryChange(&input, request.Body.ExpiresAt)
	if !manager.admin {
		updated := *currentKey
		if input.WorkspaceAccess != nil {
			updated.WorkspaceAccess = input.WorkspaceAccess
		}
		if input.NamespaceGrants != nil {
			updated.NamespaceGrants = *input.NamespaceGrants
		}
		if input.AttributionClass != nil {
			updated.AttributionClass = *input.AttributionClass
		}
		if input.OwnerUserID != nil {
			updated.OwnerUserID = *input.OwnerUserID
		}
		if !manager.manages(&updated) {
			return nil, errAPIKeyNeedsAdmin
		}
	}
	var accountChange accountChange
	input.Check = manager.checkAccountChange(&accountChange, apiKeyNotFoundError(), errAPIKeyNeedsAdmin)

	key, err := a.authService.UpdateAPIKey(ctx, request.KeyId, input)
	if errors.Is(err, auth.ErrServiceAccountHasOtherKeys) {
		// The check ran before the refusal, so it saw the account.
		return nil, sharedAccountError(&accountChange.before)
	}
	if err != nil {
		return nil, apiKeyError(err)
	}

	updateDetails := keyAuditDetails(key)
	if input.Name != nil {
		updateDetails["name"] = *input.Name
	}
	if input.Description != nil {
		updateDetails["description"] = *input.Description
	}
	if input.Role != nil {
		updateDetails["role"] = string(*input.Role)
	}
	if input.WorkspaceAccess != nil {
		updateDetails["workspace_access"] = toAPIWorkspaceAccess(input.WorkspaceAccess)
	}
	if input.AllowedSurfaces != nil {
		updateDetails["allowed_surfaces"] = auth.APIKeySurfaceStrings(*input.AllowedSurfaces)
	}
	if input.AttributionClass != nil {
		updateDetails["attribution_class"] = string(*input.AttributionClass)
	}
	if input.OwnerUserID != nil {
		updateDetails["owner_user_id"] = *input.OwnerUserID
	}
	if input.NamespaceGrants != nil {
		updateDetails["namespace_grants"] = *input.NamespaceGrants
	}
	auditExpiryChange(updateDetails, input, key)
	a.logAudit(ctx, audit.CategoryAPIKey, "api_key_update", updateDetails)
	if accountChange.seen {
		a.logServiceAccountUpdate(ctx, &accountChange.before, &accountChange.after)
	}

	return api.UpdateAPIKey200JSONResponse{
		ApiKey: manager.toAPIKey(key),
	}, nil
}

// DeleteAPIKey deletes an API key the caller manages (see apiKeyManager).
func (a *API) DeleteAPIKey(ctx context.Context, request api.DeleteAPIKeyRequestObject) (api.DeleteAPIKeyResponseObject, error) {
	if err := a.requireAPIKeyManagement(); err != nil {
		return nil, err
	}
	manager, err := a.apiKeyManager(ctx)
	if err != nil {
		return nil, err
	}

	a.apiKeyWriteMu.Lock()
	defer a.apiKeyWriteMu.Unlock()

	// Get API key info before deletion for audit logging
	targetKey, _ := a.authService.GetAPIKey(ctx, request.KeyId)
	if !manager.admin && (targetKey == nil || !manager.manages(targetKey)) {
		return nil, apiKeyNotFoundError()
	}

	if err := a.authService.DeleteAPIKey(ctx, request.KeyId); err != nil {
		return nil, apiKeyError(err)
	}

	deleteDetails := map[string]any{"key_id": request.KeyId}
	if targetKey != nil {
		deleteDetails = keyAuditDetails(targetKey)
	}
	a.logAudit(ctx, audit.CategoryAPIKey, "api_key_delete", deleteDetails)

	return api.DeleteAPIKey204Response{}, nil
}

// managedAPIKey returns the key with the given ID when the caller manages it,
// and the not-found error of a missing key otherwise.
func (a *API) managedAPIKey(ctx context.Context, manager *apiKeyManager, id string) (*auth.APIKey, error) {
	key, err := a.authService.GetAPIKey(ctx, id)
	if errors.Is(err, auth.ErrAPIKeyNotFound) {
		return nil, apiKeyNotFoundError()
	}
	if err != nil {
		return nil, err
	}
	if !manager.manages(key) {
		return nil, apiKeyNotFoundError()
	}
	return key, nil
}

// requireAPIKeyManagement checks if API key management is enabled.
func (a *API) requireAPIKeyManagement() error {
	if a.authService == nil || !a.authService.HasAPIKeyStore() {
		return &Error{
			Code:       api.ErrorCodeForbidden,
			Message:    "API key management is not available",
			HTTPStatus: http.StatusForbidden,
		}
	}
	return nil
}

// apiKeyError maps an API key error of the auth service to its API error.
func apiKeyError(err error) error {
	switch {
	case errors.Is(err, auth.ErrAPIKeyNotFound):
		return apiKeyNotFoundError()
	case errors.Is(err, auth.ErrServiceAccountManaged):
		return errServiceAccountManagedByConfig
	case errors.Is(err, auth.ErrAPIKeyAlreadyExists):
		return &Error{
			Code:       api.ErrorCodeAlreadyExists,
			Message:    "API key with this name already exists",
			HTTPStatus: http.StatusConflict,
		}
	case errors.Is(err, auth.ErrInvalidAPIKeyName):
		return &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "Invalid API key name",
			HTTPStatus: http.StatusBadRequest,
		}
	case errors.Is(err, auth.ErrInvalidWorkspaceAccess):
		return badWorkspaceAccessError(err.Error())
	case errors.Is(err, auth.ErrInvalidNamespaceGrant):
		return badNamespaceGrantError(err.Error())
	case errors.Is(err, auth.ErrInvalidAPIKeySurface):
		return invalidAPIKeySurfaceError()
	case errors.Is(err, auth.ErrInvalidAPIKeyAttribution):
		return invalidAPIKeyAttributionError()
	case errors.Is(err, auth.ErrInvalidAPIKeyExpiry):
		return &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "Invalid API key expiry: its UTC year must be 1 through 9999, and a new key's expiry must be in the future",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	return err
}

// sharedAccountError is the answer to a change through /api-keys that would
// change account, which holds other keys.
func sharedAccountError(account *auth.ServiceAccount) *Error {
	return &Error{
		Code: api.ErrorCodeConflict,
		Message: fmt.Sprintf("The key belongs to service account %q (%s), which holds other keys. "+
			"Change the account's access or name through /service-accounts/%s.", account.Name, account.ID, account.ID),
		HTTPStatus: http.StatusConflict,
	}
}

// setExpiryChange puts a requested change of a key's expiry into input: a
// time sets the expiry and null removes it.
func setExpiryChange(input *authservice.UpdateAPIKeyInput, expiresAt api.NullableTime) {
	if expiresAt.Set {
		input.ExpiresAt = expiresAt.Time
		input.ClearExpiresAt = expiresAt.Time == nil
	}
}

// auditExpiryChange records the key's expiry in details when input changed
// it, as null when it was removed.
func auditExpiryChange(details map[string]any, input authservice.UpdateAPIKeyInput, key *auth.APIKey) {
	if input.ExpiresAt != nil || input.ClearExpiresAt {
		details["expires_at"] = key.ExpiresAt
	}
}

// keyAuditDetails names key in an audit entry, and its account when it is a
// service-account key.
func keyAuditDetails(key *auth.APIKey) map[string]any {
	details := map[string]any{"key_id": key.ID, "key_name": key.Name}
	if normalized := auth.NormalizeAPIKeyMetadata(key); normalized.AttributionClass == auth.APIKeyAttributionServiceAccount {
		details["service_account_id"] = normalized.ServiceAccountID
		details["service_account_name"] = normalized.ServiceAccountName
	}
	return details
}

func invalidAPIKeySurfaceError() *Error {
	return &Error{
		Code:       api.ErrorCodeBadRequest,
		Message:    "Invalid API key surface",
		HTTPStatus: http.StatusBadRequest,
	}
}

func invalidAPIKeyAttributionError() *Error {
	return &Error{
		Code:       api.ErrorCodeBadRequest,
		Message:    "Invalid API key attribution",
		HTTPStatus: http.StatusBadRequest,
	}
}

// toAPIKey converts a core auth.APIKey into its API representation.
func toAPIKey(key *auth.APIKey) api.APIKey {
	normalized := auth.NormalizeAPIKeyMetadata(key)
	return api.APIKey{
		Id:                       normalized.ID,
		Name:                     normalized.Name,
		Description:              ptrOf(normalized.Description),
		Role:                     api.UserRole(normalized.Role),
		WorkspaceAccess:          toAPIWorkspaceAccess(normalized.WorkspaceAccess),
		AllowedSurfaces:          toAPIAPIKeySurfaces(normalized.AllowedSurfaces),
		AttributionClass:         api.APIKeyAttributionClass(normalized.AttributionClass),
		OwnerUserId:              ptrOf(normalized.OwnerUserID),
		OwnerUsername:            ptrOf(normalized.OwnerUsername),
		ServiceAccountId:         ptrOf(normalized.ServiceAccountID),
		ServiceAccountName:       ptrOf(normalized.ServiceAccountName),
		ServiceAccountManagedBy:  ptrOf(api.ServiceAccountManager(normalized.ServiceAccountManagedBy)),
		MigratedAsServiceAccount: ptrOf(normalized.MigratedAsServiceAccount),
		KeyPrefix:                normalized.KeyPrefix,
		CreatedAt:                normalized.CreatedAt,
		UpdatedAt:                normalized.UpdatedAt,
		CreatedBy:                normalized.CreatedBy,
		LastUsedAt:               normalized.LastUsedAt,
		ExpiresAt:                normalized.ExpiresAt,
		Expired:                  new(normalized.Expired(time.Now())),
	}
}

func toAuthAPIKeySurfaces[T ~string](surfaces []T) []auth.APIKeySurface {
	out := make([]auth.APIKeySurface, 0, len(surfaces))
	for _, surface := range surfaces {
		out = append(out, auth.APIKeySurface(surface))
	}
	return out
}

func toAPIAPIKeySurfaces(surfaces []auth.APIKeySurface) []api.APIKeyAllowedSurfaces {
	normalized := auth.NormalizeAPIKeySurfaces(surfaces)
	out := make([]api.APIKeyAllowedSurfaces, 0, len(normalized))
	for _, surface := range normalized {
		out = append(out, api.APIKeyAllowedSurfaces(surface))
	}
	return out
}
