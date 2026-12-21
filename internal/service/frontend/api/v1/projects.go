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

// ProjectLifecycle creates and deletes the projects of the registry that
// the API's project access reads. Create, Delete, and the CLI's project
// commands refuse the same requests.
type ProjectLifecycle interface {
	// Create registers a project. It refuses with an error wrapping
	// project.ErrInvalidName, project.ErrInvalidDisplayName,
	// project.ErrNameTaken, project.ErrStateDirTaken,
	// project.ErrProtectedPath, or project.ErrLifecycleBusy.
	Create(ctx context.Context, in namespace.CreateInput) (namespace.Namespace, error)
	// SetDisplayName changes the display name of the project with the
	// given ID, as project.Registry does.
	SetDisplayName(ctx context.Context, id, displayName string) (namespace.Namespace, error)
	// Delete deletes the project called name, holding grantsLock, when set,
	// while it changes grants and API keys. It returns the service accounts
	// it deleted, also when it fails. It refuses with an error wrapping
	// project.ErrNotFound, project.ErrDefaultProject,
	// project.ErrLifecycleBusy, or project.ErrDeleteRefused.
	Delete(ctx context.Context, name string, grantsLock sync.Locker) (namespace.Namespace, []auth.ServiceAccount, error)
	// State returns the state of p, a registered project.
	State(ctx context.Context, p namespace.Namespace) (api.ProjectState, error)
	// Unattached returns the state directories that record a project the
	// registry lacks.
	Unattached(ctx context.Context) ([]api.UnattachedStateDir, error)
	// RestoreUnattached registers again the project called name that
	// unattached state directories record, under the ID they record. It
	// refuses with an error wrapping project.ErrNotFound when no unattached
	// state directory records that name, one wrapping project.ErrNameTaken
	// that names the project with the name, one wrapping
	// project.ErrStateDirTaken when the directories record different
	// projects, and the errors of Create.
	RestoreUnattached(ctx context.Context, name string) (namespace.Namespace, error)
	// DeleteUnattached removes the unattached state directories that record
	// a project called name. It refuses with an error wrapping
	// project.ErrNotFound, project.ErrDeleteRefused, or
	// project.ErrLifecycleBusy.
	DeleteUnattached(ctx context.Context, name string) error
	// InPlaceFilesOf returns the files that run in place as each project
	// called one of names, keyed by the name as given, from one read of the
	// registry. A project with no such file has no entry.
	InPlaceFilesOf(ctx context.Context, names []string) (map[string][]string, error)
}

// WithProjectLifecycle sets what creates and deletes projects. The
// /projects paths answer only with it and project access set, while
// projects are on.
func WithProjectLifecycle(l ProjectLifecycle) APIOption {
	return func(a *API) {
		a.projectLifecycle = l
	}
}

// ListProjects lists the projects the caller has a role in.
func (a *API) ListProjects(ctx context.Context, _ api.ListProjectsRequestObject) (api.ListProjectsResponseObject, error) {
	caller, err := a.projectsCaller(ctx)
	if err != nil {
		return nil, err
	}
	visible, err := a.projectAccess.List(ctx, caller)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	slices.SortStableFunc(visible, func(x, y namespaceaccess.Access) int {
		return namespace.CompareNames(x.Namespace.Name, y.Namespace.Name)
	})
	resp := api.ListProjects200JSONResponse{Projects: make([]api.Project, 0, len(visible))}
	for _, access := range visible {
		p, err := a.toAPIProject(ctx, access)
		if err != nil {
			return nil, err
		}
		resp.Projects = append(resp.Projects, p)
	}
	if caller.Role.IsAdmin() {
		names := make([]string, 0, len(resp.Projects))
		for _, p := range resp.Projects {
			names = append(names, p.Name)
		}
		inPlace, err := a.projectLifecycle.InPlaceFilesOf(ctx, names)
		if err != nil {
			return nil, fmt.Errorf("list the files that run in place: %w", err)
		}
		for i := range resp.Projects {
			if files, ok := inPlace[resp.Projects[i].Name]; ok {
				resp.Projects[i].InPlaceFiles = &files
			}
		}
		unattached, err := a.projectLifecycle.Unattached(ctx)
		if err != nil {
			return nil, fmt.Errorf("list unattached state directories: %w", err)
		}
		resp.UnattachedStateDirs = &unattached
		warnings := append([]string{}, a.config.NamespaceWarnings()...)
		resp.Warnings = &warnings
	}
	return resp, nil
}

// CreateProject registers a project.
func (a *API) CreateProject(ctx context.Context, request api.CreateProjectRequestObject) (api.CreateProjectResponseObject, error) {
	caller, err := a.projectsAdmin(ctx)
	if err != nil {
		return nil, err
	}
	in := namespace.CreateInput{Name: request.Body.Name, DisplayName: valueOf(request.Body.DisplayName)}
	created, err := a.projectLifecycle.Create(ctx, in)
	if err != nil {
		return nil, projectError(err)
	}
	a.logAudit(ctx, audit.CategorySystem, "project_create", map[string]string{
		"project_id": created.ID,
		"project":    created.Name,
	})
	p, err := a.toAPIProject(ctx, namespaceaccess.Access{Namespace: created, Role: caller.Role})
	if err != nil {
		return nil, err
	}
	return api.CreateProject201JSONResponse(p), nil
}

// UpdateProject changes a project's display name.
func (a *API) UpdateProject(ctx context.Context, request api.UpdateProjectRequestObject) (api.UpdateProjectResponseObject, error) {
	caller, err := a.projectsAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if request.Body.DisplayName == nil {
		return nil, &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: "displayName is required"}
	}
	access, err := a.projectAccess.Get(ctx, caller, request.ProjectName)
	if err != nil {
		return nil, projectError(err)
	}
	updated, err := a.projectLifecycle.SetDisplayName(ctx, access.Namespace.ID, *request.Body.DisplayName)
	if err != nil {
		return nil, projectError(err)
	}
	a.logAudit(ctx, audit.CategorySystem, "project_update", map[string]string{
		"project_id":   updated.ID,
		"project":      updated.Name,
		"display_name": updated.DisplayName,
	})
	p, err := a.toAPIProject(ctx, namespaceaccess.Access{Namespace: updated, Role: access.Role})
	if err != nil {
		return nil, err
	}
	return api.UpdateProject200JSONResponse(p), nil
}

// DeleteProject deletes a project once every live process has released it.
func (a *API) DeleteProject(ctx context.Context, request api.DeleteProjectRequestObject) (api.DeleteProjectResponseObject, error) {
	if _, err := a.projectsAdmin(ctx); err != nil {
		return nil, err
	}
	// The delete removes the project's DAG directory.
	if err := a.requireDAGWrite(ctx); err != nil {
		return nil, err
	}
	// The delete removes grants from API keys, which other key writes must
	// not overwrite.
	deleted, accounts, err := a.projectLifecycle.Delete(ctx, request.ProjectName, &a.apiKeyWriteMu)
	// An account stays deleted when a later step of the delete fails.
	for i := range accounts {
		a.logAudit(ctx, audit.CategoryAPIKey, "service_account_delete", serviceAccountAuditDetails(&accounts[i]))
	}
	if err != nil {
		return nil, projectError(err)
	}
	a.logAudit(ctx, audit.CategorySystem, "project_delete", map[string]string{
		"project_id": deleted.ID,
		"project":    deleted.Name,
	})
	return api.DeleteProject204Response{}, nil
}

// RestoreUnattachedProject registers again the project that unattached
// state directories record.
func (a *API) RestoreUnattachedProject(ctx context.Context, request api.RestoreUnattachedProjectRequestObject) (api.RestoreUnattachedProjectResponseObject, error) {
	caller, err := a.projectsAdmin(ctx)
	if err != nil {
		return nil, err
	}
	restored, err := a.projectLifecycle.RestoreUnattached(ctx, request.UnattachedProjectName)
	if err != nil {
		return nil, projectError(err)
	}
	a.logAudit(ctx, audit.CategorySystem, "project_restore", map[string]string{
		"project_id": restored.ID,
		"project":    restored.Name,
	})
	p, err := a.toAPIProject(ctx, namespaceaccess.Access{Namespace: restored, Role: caller.Role})
	if err != nil {
		return nil, err
	}
	return api.RestoreUnattachedProject200JSONResponse(p), nil
}

// DeleteUnattachedStateDirs removes the unattached state directories that
// record a project of the name.
func (a *API) DeleteUnattachedStateDirs(ctx context.Context, request api.DeleteUnattachedStateDirsRequestObject) (api.DeleteUnattachedStateDirsResponseObject, error) {
	if _, err := a.projectsAdmin(ctx); err != nil {
		return nil, err
	}
	if err := a.projectLifecycle.DeleteUnattached(ctx, request.UnattachedProjectName); err != nil {
		return nil, projectError(err)
	}
	a.logAudit(ctx, audit.CategorySystem, "project_state_delete", map[string]string{
		"project": request.UnattachedProjectName,
	})
	return api.DeleteUnattachedStateDirs204Response{}, nil
}

// projectsCaller returns the user whose access the /projects paths check:
// the caller, or an admin when roles do not apply to the caller. The paths
// are not found while projects are off.
func (a *API) projectsCaller(ctx context.Context) (*auth.User, error) {
	if a.config == nil || !a.config.NamespacesEnabled || a.projectAccess == nil || a.projectLifecycle == nil {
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

// projectsAdmin is projectsCaller for a path that only admins may use.
func (a *API) projectsAdmin(ctx context.Context) (*auth.User, error) {
	caller, err := a.projectsCaller(ctx)
	if err != nil {
		return nil, err
	}
	if !caller.Role.IsAdmin() {
		return nil, errInsufficientPermissions
	}
	return caller, nil
}

func (a *API) toAPIProject(ctx context.Context, access namespaceaccess.Access) (api.Project, error) {
	state, err := a.projectLifecycle.State(ctx, access.Namespace)
	if err != nil {
		return api.Project{}, fmt.Errorf("read the state of project %s: %w", access.Namespace.Name, err)
	}
	return api.Project{
		Name:        access.Namespace.Name,
		DisplayName: access.Namespace.DisplayName,
		CreatedAt:   access.Namespace.CreatedAt,
		State:       state,
		Role:        api.UserRole(access.Role),
	}, nil
}

// projectsOffMiddleware answers every /projects request while projects are
// off as the router answers a path that does not exist, before the body is
// read.
func (a *API) projectsOffMiddleware(mountedAPIPath string) func(http.Handler) http.Handler {
	base := strings.TrimRight(mountedAPIPath, "/") + "/projects"
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !a.config.NamespacesEnabled && (r.URL.Path == base || strings.HasPrefix(r.URL.Path, base+"/")) {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// isProjectDelete reports whether r deletes a project.
func isProjectDelete(r *http.Request, apiBasePath string) bool {
	name, ok := strings.CutPrefix(r.URL.Path, strings.TrimRight(apiBasePath, "/")+"/projects/")
	return r.Method == http.MethodDelete && ok && name != "" && !strings.Contains(name, "/")
}

// projectError answers a refused project request with its status, and
// passes other errors on.
func projectError(err error) error {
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
