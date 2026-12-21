// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
)

// NamespaceLifecycle creates and deletes the namespaces of the registry that
// the API's namespace access reads. Create, Delete, and the CLI's namespace
// commands refuse the same requests.
type NamespaceLifecycle interface {
	// Create registers a namespace. It refuses with an error wrapping
	// namespace.ErrInvalidName, namespace.ErrInvalidDisplayName,
	// namespace.ErrNameTaken, namespace.ErrStateDirTaken,
	// namespace.ErrProtectedPath, or namespace.ErrLifecycleBusy.
	Create(ctx context.Context, in namespace.CreateInput) (namespace.Namespace, error)
	// SetDisplayName changes the display name of the namespace with the
	// given ID, as namespace.Registry does.
	SetDisplayName(ctx context.Context, id, displayName string) (namespace.Namespace, error)
	// Delete deletes the namespace called name, holding grantsLock, when set,
	// while it changes grants and API keys. It returns the service accounts
	// it deleted, also when it fails. It refuses with an error wrapping
	// namespace.ErrNotFound, namespace.ErrDefaultNamespace,
	// namespace.ErrLifecycleBusy, or namespace.ErrDeleteRefused.
	Delete(ctx context.Context, name string, grantsLock sync.Locker) (namespace.Namespace, []auth.ServiceAccount, error)
	// State returns the state of p, a registered namespace.
	State(ctx context.Context, p namespace.Namespace) (api.NamespaceState, error)
	// Unattached returns the state directories that record a namespace the
	// registry lacks.
	Unattached(ctx context.Context) ([]api.UnattachedStateDir, error)
	// RestoreUnattached registers again the namespace called name that
	// unattached state directories record, under the ID they record. It
	// refuses with an error wrapping namespace.ErrNotFound when no unattached
	// state directory records that name, one wrapping namespace.ErrNameTaken
	// that names the namespace with the name, one wrapping
	// namespace.ErrStateDirTaken when the directories record different
	// namespaces, and the errors of Create.
	RestoreUnattached(ctx context.Context, name string) (namespace.Namespace, error)
	// DeleteUnattached removes the unattached state directories that record
	// a namespace called name. It refuses with an error wrapping
	// namespace.ErrNotFound, namespace.ErrDeleteRefused, or
	// namespace.ErrLifecycleBusy.
	DeleteUnattached(ctx context.Context, name string) error
	// InPlaceFilesOf returns the files that run in place as each namespace
	// called one of names, keyed by the name as given, from one read of the
	// registry. A namespace with no such file has no entry.
	InPlaceFilesOf(ctx context.Context, names []string) (map[string][]string, error)
}

// WithNamespaceLifecycle sets what creates and deletes namespaces. The
// /namespaces paths answer only with it and namespace access set, while
// namespaces are on.
func WithNamespaceLifecycle(l NamespaceLifecycle) APIOption {
	return func(a *API) {
		a.namespaceLifecycle = l
	}
}

// ListNamespaces lists the namespaces the caller has a role in.
func (a *API) ListNamespaces(ctx context.Context, _ api.ListNamespacesRequestObject) (api.ListNamespacesResponseObject, error) {
	caller, err := a.namespacesCaller(ctx)
	if err != nil {
		return nil, err
	}
	visible, err := a.namespaceAccess.List(ctx, caller)
	if err != nil {
		return nil, fmt.Errorf("list namespaces: %w", err)
	}
	slices.SortStableFunc(visible, func(x, y namespaceaccess.Access) int {
		return namespace.CompareNames(x.Namespace.Name, y.Namespace.Name)
	})
	resp := api.ListNamespaces200JSONResponse{Namespaces: make([]api.Namespace, 0, len(visible))}
	for _, access := range visible {
		p, err := a.toAPINamespace(ctx, access)
		if err != nil {
			return nil, err
		}
		resp.Namespaces = append(resp.Namespaces, p)
	}
	if caller.Role.IsAdmin() {
		names := make([]string, 0, len(resp.Namespaces))
		for _, p := range resp.Namespaces {
			names = append(names, p.Name)
		}
		inPlace, err := a.namespaceLifecycle.InPlaceFilesOf(ctx, names)
		if err != nil {
			return nil, fmt.Errorf("list the files that run in place: %w", err)
		}
		for i := range resp.Namespaces {
			if files, ok := inPlace[resp.Namespaces[i].Name]; ok {
				resp.Namespaces[i].InPlaceFiles = &files
			}
		}
		unattached, err := a.namespaceLifecycle.Unattached(ctx)
		if err != nil {
			return nil, fmt.Errorf("list unattached state directories: %w", err)
		}
		resp.UnattachedStateDirs = &unattached
		warnings := append([]string{}, a.config.NamespaceWarnings()...)
		resp.Warnings = &warnings
	}
	return resp, nil
}

// CreateNamespace registers a namespace.
func (a *API) CreateNamespace(ctx context.Context, request api.CreateNamespaceRequestObject) (api.CreateNamespaceResponseObject, error) {
	caller, err := a.namespacesAdmin(ctx)
	if err != nil {
		return nil, err
	}
	in := namespace.CreateInput{Name: request.Body.Name, DisplayName: valueOf(request.Body.DisplayName)}
	created, err := a.namespaceLifecycle.Create(ctx, in)
	if err != nil {
		return nil, namespaceError(err)
	}
	a.logAudit(ctx, audit.CategorySystem, "namespace_create", map[string]string{
		"namespace_id": created.ID,
		"namespace":    created.Name,
	})
	p, err := a.toAPINamespace(ctx, namespaceaccess.Access{Namespace: created, Role: caller.Role})
	if err != nil {
		return nil, err
	}
	return api.CreateNamespace201JSONResponse(p), nil
}

// UpdateNamespace changes a namespace's display name.
func (a *API) UpdateNamespace(ctx context.Context, request api.UpdateNamespaceRequestObject) (api.UpdateNamespaceResponseObject, error) {
	caller, err := a.namespacesAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if request.Body.DisplayName == nil {
		return nil, &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: "displayName is required"}
	}
	access, err := a.namespaceAccess.Get(ctx, caller, request.NamespaceName)
	if err != nil {
		return nil, namespaceError(err)
	}
	updated, err := a.namespaceLifecycle.SetDisplayName(ctx, access.Namespace.ID, *request.Body.DisplayName)
	if err != nil {
		return nil, namespaceError(err)
	}
	a.logAudit(ctx, audit.CategorySystem, "namespace_update", map[string]string{
		"namespace_id": updated.ID,
		"namespace":    updated.Name,
		"display_name": updated.DisplayName,
	})
	p, err := a.toAPINamespace(ctx, namespaceaccess.Access{Namespace: updated, Role: access.Role})
	if err != nil {
		return nil, err
	}
	return api.UpdateNamespace200JSONResponse(p), nil
}

// DeleteNamespace deletes a namespace once every live process has released it.
func (a *API) DeleteNamespace(ctx context.Context, request api.DeleteNamespaceRequestObject) (api.DeleteNamespaceResponseObject, error) {
	if _, err := a.namespacesAdmin(ctx); err != nil {
		return nil, err
	}
	// The delete removes the namespace's DAG directory.
	if err := a.requireDAGWrite(ctx); err != nil {
		return nil, err
	}
	// The delete removes grants from API keys, which other key writes must
	// not overwrite.
	deleted, accounts, err := a.namespaceLifecycle.Delete(ctx, request.NamespaceName, &a.apiKeyWriteMu)
	// An account stays deleted when a later step of the delete fails.
	for i := range accounts {
		a.logAudit(ctx, audit.CategoryAPIKey, "service_account_delete", serviceAccountAuditDetails(&accounts[i]))
	}
	if err != nil {
		return nil, namespaceError(err)
	}
	a.logAudit(ctx, audit.CategorySystem, "namespace_delete", map[string]string{
		"namespace_id": deleted.ID,
		"namespace":    deleted.Name,
	})
	return api.DeleteNamespace204Response{}, nil
}

// RestoreUnattachedNamespace registers again the namespace that unattached
// state directories record.
func (a *API) RestoreUnattachedNamespace(ctx context.Context, request api.RestoreUnattachedNamespaceRequestObject) (api.RestoreUnattachedNamespaceResponseObject, error) {
	caller, err := a.namespacesAdmin(ctx)
	if err != nil {
		return nil, err
	}
	restored, err := a.namespaceLifecycle.RestoreUnattached(ctx, request.UnattachedNamespaceName)
	if err != nil {
		return nil, namespaceError(err)
	}
	a.logAudit(ctx, audit.CategorySystem, "namespace_restore", map[string]string{
		"namespace_id": restored.ID,
		"namespace":    restored.Name,
	})
	p, err := a.toAPINamespace(ctx, namespaceaccess.Access{Namespace: restored, Role: caller.Role})
	if err != nil {
		return nil, err
	}
	return api.RestoreUnattachedNamespace200JSONResponse(p), nil
}

// DeleteUnattachedStateDirs removes the unattached state directories that
// record a namespace of the name.
func (a *API) DeleteUnattachedStateDirs(ctx context.Context, request api.DeleteUnattachedStateDirsRequestObject) (api.DeleteUnattachedStateDirsResponseObject, error) {
	if _, err := a.namespacesAdmin(ctx); err != nil {
		return nil, err
	}
	if err := a.namespaceLifecycle.DeleteUnattached(ctx, request.UnattachedNamespaceName); err != nil {
		return nil, namespaceError(err)
	}
	a.logAudit(ctx, audit.CategorySystem, "namespace_state_delete", map[string]string{
		"namespace": request.UnattachedNamespaceName,
	})
	return api.DeleteUnattachedStateDirs204Response{}, nil
}

// namespacesCaller returns the user whose access the /namespaces paths check:
// the caller, or an admin when roles do not apply to the caller. The paths
// are not found while namespaces are off.
func (a *API) namespacesCaller(ctx context.Context) (*auth.User, error) {
	if a.config == nil || !a.config.NamespacesEnabled || a.namespaceAccess == nil || a.namespaceLifecycle == nil {
		return nil, &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: "not found"}
	}
	if !a.rolesApply(ctx) {
		return &auth.User{Role: auth.RoleAdmin}, nil
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return nil, errAuthRequired
	}
	return user, nil
}

// namespacesAdmin is namespacesCaller for a path that only admins may use.
func (a *API) namespacesAdmin(ctx context.Context) (*auth.User, error) {
	caller, err := a.namespacesCaller(ctx)
	if err != nil {
		return nil, err
	}
	if !caller.Role.IsAdmin() {
		return nil, errInsufficientPermissions
	}
	return caller, nil
}

func (a *API) toAPINamespace(ctx context.Context, access namespaceaccess.Access) (api.Namespace, error) {
	state, err := a.namespaceLifecycle.State(ctx, access.Namespace)
	if err != nil {
		return api.Namespace{}, fmt.Errorf("read the state of namespace %s: %w", access.Namespace.Name, err)
	}
	return api.Namespace{
		Name:        access.Namespace.Name,
		DisplayName: access.Namespace.DisplayName,
		CreatedAt:   access.Namespace.CreatedAt,
		State:       state,
		Role:        api.UserRole(access.Role),
	}, nil
}

// namespacesOffMiddleware answers every /namespaces request, and every
// /projects request of releases with projects, while namespaces are off as
// the router answers a path that does not exist, before the body is read or
// the request reaches a remote node.
func (a *API) namespacesOffMiddleware(mountedAPIPath string) func(http.Handler) http.Handler {
	root := strings.TrimRight(mountedAPIPath, "/")
	bases := []string{root + "/namespaces", root + "/projects"}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !a.config.NamespacesEnabled && slices.ContainsFunc(bases, func(base string) bool {
				return r.URL.Path == base || strings.HasPrefix(r.URL.Path, base+"/")
			}) {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// isNamespaceDelete reports whether r deletes a namespace, by its path or by
// the path of releases with projects that a remote node may still serve.
func isNamespaceDelete(r *http.Request, apiBasePath string) bool {
	if r.Method != http.MethodDelete {
		return false
	}
	root := strings.TrimRight(apiBasePath, "/")
	for _, prefix := range []string{root + "/namespaces/", root + "/projects/"} {
		if name, ok := strings.CutPrefix(r.URL.Path, prefix); ok {
			return name != "" && !strings.Contains(name, "/")
		}
	}
	return false
}

// namespaceError answers a refused namespace request with its status, and
// passes other errors on.
func namespaceError(err error) error {
	status, code := 0, api.ErrorCodeConflict
	switch {
	case errors.Is(err, namespace.ErrNotFound):
		status, code = http.StatusNotFound, api.ErrorCodeNotFound
	case errors.Is(err, namespace.ErrInvalidName), errors.Is(err, namespace.ErrInvalidDisplayName):
		status, code = http.StatusBadRequest, api.ErrorCodeBadRequest
	case errors.Is(err, namespace.ErrNameTaken):
		status, code = http.StatusConflict, api.ErrorCodeAlreadyExists
	case errors.Is(err, namespace.ErrStateDirTaken), errors.Is(err, namespace.ErrProtectedPath),
		errors.Is(err, namespace.ErrDeleteRefused), errors.Is(err, namespace.ErrDefaultNamespace),
		errors.Is(err, namespace.ErrLifecycleBusy):
		status = http.StatusConflict
	default:
		return err
	}
	return &Error{HTTPStatus: status, Code: code, Message: err.Error()}
}
