// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/view"
	"github.com/google/uuid"
)

func viewStoreUnavailable() *Error {
	return &Error{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       api.ErrorCodeInternalError,
		Message:    "View store not configured",
	}
}

func viewBadRequest(message string) api.Error {
	return api.Error{Code: api.ErrorCodeBadRequest, Message: message}
}

func viewNotFound() api.Error {
	return api.Error{Code: api.ErrorCodeNotFound, Message: "View not found"}
}

func viewChanged() *Error {
	return &Error{
		HTTPStatus: http.StatusConflict,
		Code:       api.ErrorCodeBadRequest,
		Message:    "View changed; reload and try again",
	}
}

// ListViews returns the saved views visible to the caller (see visibleViews).
func (a *API) ListViews(ctx context.Context, _ api.ListViewsRequestObject) (api.ListViewsResponseObject, error) {
	if a.viewStore == nil {
		return nil, viewStoreUnavailable()
	}
	views, err := a.visibleViews(ctx)
	if err != nil {
		return nil, err
	}
	defaults := defaultViews(views)
	out := make([]api.View, 0, len(views))
	for _, v := range views {
		resp := toViewResponse(v)
		if !defaults[v.ID] {
			resp.IsDefault = nil
		}
		out = append(out, resp)
	}
	return api.ListViews200JSONResponse{Views: out}, nil
}

// visibleViews returns the saved views the caller may see, oldest first. A
// view that v2 saved for a workspace is visible only to callers with access
// to that workspace; every other view, to every authenticated user.
func (a *API) visibleViews(ctx context.Context) ([]*view.View, error) {
	views, err := a.viewStore.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list views: %w", err)
	}
	visible := make([]*view.View, 0, len(views))
	for _, v := range views {
		if a.canViewViewWorkspace(ctx, v.Workspace) {
			visible = append(visible, v)
		}
	}
	return visible, nil
}

// defaultViews returns the IDs of the views that pages open by default: for
// each type, its default in the all scope, else its first default, which v2
// kept per workspace scope.
func defaultViews(views []*view.View) map[string]bool {
	chosen := make(map[string]*view.View)
	for _, v := range views {
		if !v.Default {
			continue
		}
		current, ok := chosen[v.Type]
		if !ok || (current.WorkspaceScope != view.WorkspaceScopeAll && v.WorkspaceScope == view.WorkspaceScopeAll) {
			chosen[v.Type] = v
		}
	}
	ids := make(map[string]bool, len(chosen))
	for _, v := range chosen {
		ids[v.ID] = true
	}
	return ids
}

// toVisibleViewResponse converts v as ListViews shows it to the caller.
func (a *API) toVisibleViewResponse(ctx context.Context, v *view.View) (api.View, error) {
	resp := toViewResponse(v)
	if !v.Default || v.WorkspaceScope == view.WorkspaceScopeAll {
		return resp, nil
	}
	views, err := a.visibleViews(ctx)
	if err != nil {
		return api.View{}, err
	}
	if !defaultViews(views)[v.ID] {
		resp.IsDefault = nil
	}
	return resp, nil
}

// CreateView creates a saved view. Requires the developer role.
func (a *API) CreateView(ctx context.Context, request api.CreateViewRequestObject) (api.CreateViewResponseObject, error) {
	if a.viewStore == nil {
		return nil, viewStoreUnavailable()
	}
	if request.Body == nil {
		return api.CreateView400JSONResponse(viewBadRequest("Request body is required")), nil
	}
	if request.Body.Columns != nil && len(*request.Body.Columns) == 0 {
		return api.CreateView400JSONResponse(viewBadRequest(view.ErrInvalidColumns.Error())), nil
	}

	now := time.Now().UTC()
	v := viewFromSpec(*request.Body)
	v.ID = uuid.NewString()
	v.CreatedBy = viewActor(ctx)
	v.CreatedAt = now
	v.UpdatedAt = now
	v.Normalize()
	if err := v.Validate(); err != nil {
		return api.CreateView400JSONResponse(viewBadRequest(err.Error())), nil
	}
	if err := a.requireViewWriteForWorkspace(ctx, v.Workspace); err != nil {
		return nil, err
	}

	if err := a.viewStore.Create(ctx, v); err != nil {
		if errors.Is(err, view.ErrViewExists) {
			return api.CreateView400JSONResponse(viewBadRequest("View already exists")), nil
		}
		return nil, fmt.Errorf("failed to create view: %w", err)
	}

	a.logAudit(ctx, audit.CategorySystem, "view_create", viewAuditDetails(v))
	return api.CreateView201JSONResponse(toViewResponse(v)), nil
}

// GetView returns a single view by ID. It returns 404 when the view is scoped
// to a workspace the caller cannot access, so its existence is not revealed.
func (a *API) GetView(ctx context.Context, request api.GetViewRequestObject) (api.GetViewResponseObject, error) {
	if a.viewStore == nil {
		return nil, viewStoreUnavailable()
	}
	v, err := a.viewStore.GetByID(ctx, request.ViewId)
	if err != nil {
		if errors.Is(err, view.ErrViewNotFound) {
			return api.GetView404JSONResponse(viewNotFound()), nil
		}
		return nil, err
	}
	if !a.canViewViewWorkspace(ctx, v.Workspace) {
		return api.GetView404JSONResponse(viewNotFound()), nil
	}
	resp, err := a.toVisibleViewResponse(ctx, v)
	if err != nil {
		return nil, err
	}
	return api.GetView200JSONResponse(resp), nil
}

// UpdateView replaces a view's configuration. Requires write access to the
// view. ID, CreatedBy, CreatedAt, and the scope the view was saved with are
// preserved from the existing record.
func (a *API) UpdateView(ctx context.Context, request api.UpdateViewRequestObject) (api.UpdateViewResponseObject, error) {
	if a.viewStore == nil {
		return nil, viewStoreUnavailable()
	}

	existing, err := a.viewStore.GetByID(ctx, request.ViewId)
	if err != nil {
		if errors.Is(err, view.ErrViewNotFound) {
			return api.UpdateView404JSONResponse(viewNotFound()), nil
		}
		return nil, err
	}
	if !a.canViewViewWorkspace(ctx, existing.Workspace) {
		return api.UpdateView404JSONResponse(viewNotFound()), nil
	}
	if err := a.requireViewWriteForWorkspace(ctx, existing.Workspace); err != nil {
		return nil, err
	}
	if request.Body == nil {
		return api.UpdateView400JSONResponse(viewBadRequest("Request body is required")), nil
	}
	if request.Body.Columns != nil && len(*request.Body.Columns) == 0 {
		return api.UpdateView400JSONResponse(viewBadRequest(view.ErrInvalidColumns.Error())), nil
	}

	updated := viewFromSpec(*request.Body)
	// The scope decides who may see and change a view that v2 saved for a
	// workspace, so an edit keeps it.
	updated.Workspace = existing.Workspace
	updated.WorkspaceScope = existing.WorkspaceScope
	if request.Body.Columns == nil {
		updated.Columns = slices.Clone(existing.Columns)
	}
	if request.Body.DagName == nil {
		updated.DAGName = existing.DAGName
	}
	if request.Body.FileName == nil {
		updated.FileName = existing.FileName
	}
	if request.Body.Labels == nil {
		updated.Labels = slices.Clone(existing.Labels)
	}
	if request.Body.Pinned == nil {
		updated.Pinned = existing.Pinned
	}
	if request.Body.SortField == nil {
		updated.SortField = existing.SortField
	}
	if request.Body.SortOrder == nil {
		updated.SortOrder = existing.SortOrder
	}
	if request.Body.ActiveOnly == nil {
		updated.ActiveOnly = existing.ActiveOnly
	}
	if request.Body.DagRunId == nil {
		updated.DAGRunID = existing.DAGRunID
	}
	if request.Body.RunStatus == nil {
		updated.RunStatus = existing.RunStatus
	}
	if request.Body.Backfill == nil {
		updated.Backfill = existing.Backfill
	}
	if request.Body.DateMode == nil {
		updated.DateMode = existing.DateMode
	}
	if request.Body.DatePreset == nil {
		updated.DatePreset = existing.DatePreset
	}
	if request.Body.SpecificPeriod == nil {
		updated.SpecificPeriod = existing.SpecificPeriod
	}
	if request.Body.SpecificValue == nil {
		updated.SpecificValue = existing.SpecificValue
	}
	if request.Body.FromDate == nil {
		updated.FromDate = existing.FromDate
	}
	if request.Body.ToDate == nil {
		updated.ToDate = existing.ToDate
	}
	if request.Body.IsDefault == nil {
		updated.Default = existing.Default
	}
	updated.ID = existing.ID
	updated.CreatedBy = existing.CreatedBy
	updated.CreatedAt = existing.CreatedAt
	updated.Normalize()
	if err := updated.Validate(); err != nil {
		return api.UpdateView400JSONResponse(viewBadRequest(err.Error())), nil
	}

	if err := a.viewStore.Update(ctx, updated, existing.Workspace); err != nil {
		if errors.Is(err, view.ErrViewNotFound) {
			return api.UpdateView404JSONResponse(viewNotFound()), nil
		}
		if errors.Is(err, view.ErrViewChanged) {
			return nil, viewChanged()
		}
		return nil, fmt.Errorf("failed to update view: %w", err)
	}

	a.logAudit(ctx, audit.CategorySystem, "view_update", viewAuditDetails(updated))
	resp, err := a.toVisibleViewResponse(ctx, updated)
	if err != nil {
		return nil, err
	}
	return api.UpdateView200JSONResponse(resp), nil
}

// DeleteView removes a view by ID. Requires write access to the view's workspace.
func (a *API) DeleteView(ctx context.Context, request api.DeleteViewRequestObject) (api.DeleteViewResponseObject, error) {
	if a.viewStore == nil {
		return nil, viewStoreUnavailable()
	}

	existing, err := a.viewStore.GetByID(ctx, request.ViewId)
	if err != nil {
		if errors.Is(err, view.ErrViewNotFound) {
			return api.DeleteView404JSONResponse(viewNotFound()), nil
		}
		return nil, err
	}
	if !a.canViewViewWorkspace(ctx, existing.Workspace) {
		return api.DeleteView404JSONResponse(viewNotFound()), nil
	}
	if err := a.requireViewWriteForWorkspace(ctx, existing.Workspace); err != nil {
		return nil, err
	}

	if err := a.viewStore.Delete(ctx, request.ViewId, existing.Workspace); err != nil {
		if errors.Is(err, view.ErrViewNotFound) {
			return api.DeleteView404JSONResponse(viewNotFound()), nil
		}
		if errors.Is(err, view.ErrViewChanged) {
			return nil, viewChanged()
		}
		return nil, fmt.Errorf("failed to delete view: %w", err)
	}

	a.logAudit(ctx, audit.CategorySystem, "view_delete", map[string]any{"id": request.ViewId})
	return api.DeleteView204Response{}, nil
}

// canViewViewWorkspace reports whether the caller may see a view scoped to the
// given workspace. All-workspace views (empty workspace) are visible to every
// authenticated user; a workspace-scoped view is visible only to callers who
// can access that workspace.
func (a *API) canViewViewWorkspace(ctx context.Context, workspace string) bool {
	if workspace == "" {
		return true
	}
	_, ok, err := a.viewRole(ctx, workspace)
	return err == nil && ok
}

// requireViewWriteForWorkspace authorizes a write to a view scoped to the given
// workspace using the caller's effective role for that workspace, so a
// workspace-scoped developer (a global viewer with a per-workspace write grant)
// can manage views in workspaces they can write. All-workspace views (empty
// workspace) are governed by the global role.
func (a *API) requireViewWriteForWorkspace(ctx context.Context, workspace string) error {
	role, ok, err := a.viewRole(ctx, workspace)
	if err != nil {
		return err
	}
	if !ok || !role.CanWrite() {
		return errInsufficientPermissions
	}
	return nil
}

// viewRole returns the caller's role for a view scoped to workspace, and
// false when the caller may not see it. In a namespace, the role there
// applies, except that a view scoped to a workspace in the default namespace,
// where migration keeps such views, keeps the role that workspace gives.
func (a *API) viewRole(ctx context.Context, workspace string) (auth.Role, bool, error) {
	scope, scoped := namespaceScopeFrom(ctx)
	if workspace == "" || !a.rolesApply(ctx) || (scoped && scope.Namespace.Name != namespace.DefaultName) {
		return a.effectiveRoleForWorkspace(ctx, workspace)
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return auth.RoleNone, false, errAuthRequired
	}
	role, ok := auth.EffectiveRole(user.Role, user.WorkspaceAccess, canonicalWorkspaceForAuth(ctx, workspace))
	return role, ok, nil
}

func viewFromSpec(spec api.ViewSpec) *view.View {
	v := &view.View{
		Name:          spec.Name,
		IntervalDays:  spec.IntervalDays,
		DAGName:       valueOf(spec.DagName),
		FileName:      valueOf(spec.FileName),
		Pinned:        valueOf(spec.Pinned),
		ActiveOnly:    valueOf(spec.ActiveOnly),
		Default:       valueOf(spec.IsDefault),
		DAGRunID:      valueOf(spec.DagRunId),
		RunStatus:     valueOf(spec.RunStatus),
		SpecificValue: valueOf(spec.SpecificValue),
		FromDate:      valueOf(spec.FromDate),
		ToDate:        valueOf(spec.ToDate),
	}
	if spec.Type != nil {
		v.Type = string(*spec.Type)
	}
	if spec.Backfill != nil {
		v.Backfill = string(*spec.Backfill)
	}
	if spec.Labels != nil {
		v.Labels = slices.Clone(*spec.Labels)
	}
	if spec.Columns != nil {
		v.Columns = make([]string, len(*spec.Columns))
		for i, column := range *spec.Columns {
			v.Columns[i] = string(column)
		}
	}
	if spec.SortField != nil {
		v.SortField = string(*spec.SortField)
	}
	if spec.SortOrder != nil {
		v.SortOrder = string(*spec.SortOrder)
	}
	if spec.DateMode != nil {
		v.DateMode = string(*spec.DateMode)
	}
	if spec.DatePreset != nil {
		v.DatePreset = string(*spec.DatePreset)
	}
	if spec.SpecificPeriod != nil {
		v.SpecificPeriod = string(*spec.SpecificPeriod)
	}
	return v
}

func toViewResponse(v *view.View) api.View {
	resp := api.View{
		Id:           v.ID,
		Name:         v.Name,
		Type:         v.Type,
		IntervalDays: v.IntervalDays,
		CreatedAt:    v.CreatedAt,
		UpdatedAt:    v.UpdatedAt,
	}
	resp.DagName = ptrOf(v.DAGName)
	resp.Pinned = ptrOf(v.Pinned)
	resp.CreatedBy = ptrOf(v.CreatedBy)
	columns := make([]api.ViewColumn, len(v.Columns))
	for i, column := range v.Columns {
		columns[i] = api.ViewColumn(column)
	}
	resp.Columns = &columns
	if len(v.Labels) > 0 {
		labels := slices.Clone(v.Labels)
		resp.Labels = &labels
	}
	if v.Type == view.TypeWorkflow {
		sortField := api.ViewSortField(v.SortField)
		sortOrder := api.ViewSortOrder(v.SortOrder)
		resp.SortField = &sortField
		resp.SortOrder = &sortOrder
		resp.ActiveOnly = ptrOf(v.ActiveOnly)
		resp.IsDefault = ptrOf(v.Default)
	}
	if v.Type == view.TypeRun {
		resp.DagRunId = ptrOf(v.DAGRunID)
		resp.RunStatus = ptrOf(v.RunStatus)
		backfill := api.RunBackfillFilter(v.Backfill)
		resp.Backfill = &backfill
		dateMode := api.RunDateMode(v.DateMode)
		datePreset := api.RunDatePreset(v.DatePreset)
		specificPeriod := api.RunSpecificPeriod(v.SpecificPeriod)
		resp.DateMode = &dateMode
		resp.DatePreset = &datePreset
		resp.SpecificPeriod = &specificPeriod
		resp.SpecificValue = ptrOf(v.SpecificValue)
		resp.FromDate = ptrOf(v.FromDate)
		resp.ToDate = ptrOf(v.ToDate)
		resp.IsDefault = ptrOf(v.Default)
	}
	if v.Type == view.TypeArtifact {
		resp.FileName = ptrOf(v.FileName)
		dateMode := api.RunDateMode(v.DateMode)
		datePreset := api.RunDatePreset(v.DatePreset)
		resp.DateMode = &dateMode
		resp.DatePreset = &datePreset
		resp.FromDate = ptrOf(v.FromDate)
		resp.ToDate = ptrOf(v.ToDate)
		resp.IsDefault = ptrOf(v.Default)
	}
	return resp
}

// viewActor returns the display name recorded as a view's creator. It prefers
// the username, falls back to the user ID, and defaults to "admin" when no
// user is present (no-auth mode).
func viewActor(ctx context.Context) string {
	if user, ok := auth.UserFromContext(ctx); ok && user != nil {
		if user.Username != "" {
			return user.Username
		}
		if user.ID != "" {
			return user.ID
		}
	}
	return "admin"
}

func viewAuditDetails(v *view.View) map[string]any {
	return map[string]any{
		"id":   v.ID,
		"name": v.Name,
		"type": v.Type,
	}
}
