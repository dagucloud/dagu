// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/dagfiles"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/extauthz"
)

// SyncService is the interface for Git sync operations.
type SyncService interface {
	Pull(ctx context.Context) (*gitsync.SyncResult, error)
	Publish(ctx context.Context, itemID, message string, force bool) (*gitsync.SyncResult, error)
	PublishAll(ctx context.Context, message string, itemIDs, deleteIDs []string) (*gitsync.SyncResult, error)
	Discard(ctx context.Context, itemID string) error
	Forget(ctx context.Context, itemIDs []string) ([]string, error)
	Cleanup(ctx context.Context) ([]string, error)
	Delete(ctx context.Context, itemID, message string, force bool) error
	DeleteBatch(ctx context.Context, itemIDs []string, message string, force bool) ([]string, error)
	DeleteAllMissing(ctx context.Context, message string) ([]string, error)
	Move(ctx context.Context, oldID, newID, message string, force bool) (*gitsync.SyncResult, error)
	GetStatus(ctx context.Context) (*gitsync.OverallStatus, error)
	GetSyncItemStatus(ctx context.Context, itemID string) (*gitsync.SyncItemState, error)
	GetSyncItemDiff(ctx context.Context, itemID string) (*gitsync.SyncItemDiff, error)
	Items(ctx context.Context, selectors []gitsync.ItemSelector) ([]gitsync.ItemView, error)
	PlanChanges(ctx context.Context, changes gitsync.ChangeSet) (*gitsync.ChangePlan, error)
	PublishChanges(ctx context.Context, changes gitsync.ChangeSet) (*gitsync.ChangeResult, error)
	DiscardItems(ctx context.Context, items []gitsync.ItemRevision, dryRun bool) ([]gitsync.PlannedItem, error)
	PreviewPull(ctx context.Context) (*gitsync.PullPreview, error)
	GetConfig(ctx context.Context) (*gitsync.Config, error)
	// UpdateConfig applies update to the current settings and saves the
	// result, which it returns with warnings naming what the save left
	// undone. When update returns an error, nothing is saved.
	UpdateConfig(ctx context.Context, update func(*gitsync.Config) error) (*gitsync.Config, []string, error)
	TestConnection(ctx context.Context) (*gitsync.ConnectionResult, error)
	FileRules(ctx context.Context) (*dagfiles.Rules, error)
	FilesChanged(ctx context.Context)
}

// errSyncNotConfigured returns an error for when sync service is not available.
var errSyncNotConfigured = &Error{
	Code:       api.ErrorCodeInternalError,
	Message:    "Git sync is not configured",
	HTTPStatus: http.StatusServiceUnavailable,
}

// requireSyncService checks if the sync service is available.
func (a *API) requireSyncService() error {
	if a.syncService == nil {
		return errSyncNotConfigured
	}
	return nil
}

// requireSyncRead allows reading git sync's status and settings: to anyone
// with a role in the namespace a request addresses, and otherwise to a user
// who can see every workspace. A Fallback grant gives no such role: the
// folder that the default namespace syncs still holds the files of the
// namespaces that migration made.
func (a *API) requireSyncRead(ctx context.Context) error {
	if access, ok := namespaceScopeFrom(ctx); ok {
		user, signedIn := auth.UserFromContext(ctx)
		if signedIn && auth.FallbackOnlyIn(auth.ServerRole(user.Role, user.WorkspaceAccess), user.NamespaceGrants, access.Namespace.ID) {
			return errInsufficientPermissions
		}
		return nil
	}
	if a.authService == nil {
		return nil
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return errAuthRequired
	}
	if !auth.NormalizeWorkspaceAccess(user.WorkspaceAccess).All {
		return errInsufficientPermissions
	}
	return nil
}

// requireSyncWrite allows pulls and pushes to whoever may edit the DAGs of
// the namespace a request addresses, and otherwise of every workspace.
func (a *API) requireSyncWrite(ctx context.Context) error {
	if _, ok := namespaceScopeFrom(ctx); ok {
		return a.requireDAGWriteForWorkspace(ctx, "")
	}
	if err := a.requireDAGWrite(ctx); err != nil {
		return err
	}
	return a.requireSyncRead(ctx)
}

// requireSyncPull allows pulls as requireSyncWrite does, except that
// read-only mode does not refuse them: a pull is how the DAGs change in
// that mode.
func (a *API) requireSyncPull(ctx context.Context) error {
	if err := a.requireWorkspaceWrite(ctx, ""); err != nil {
		return err
	}
	return a.requireSyncRead(ctx)
}

// internalError creates an internal server error from an error, or returns
// err itself when it is already an API error.
func internalError(err error) *Error {
	if apiErr, ok := errors.AsType[*Error](err); ok {
		return apiErr
	}
	if errors.Is(err, gitsync.ErrNotEnabled) {
		return &Error{
			Code:       api.ErrorCodeInternalError,
			Message:    "git sync is off: an admin sets its repository and turns it on in the git sync settings",
			HTTPStatus: http.StatusServiceUnavailable,
		}
	}
	return &Error{
		Code:       api.ErrorCodeInternalError,
		Message:    err.Error(),
		HTTPStatus: http.StatusInternalServerError,
	}
}

// GetSyncStatus returns the overall Git sync status.
func (a *API) GetSyncStatus(ctx context.Context, _ api.GetSyncStatusRequestObject) (api.GetSyncStatusResponseObject, error) {
	if err := a.requireSyncRead(ctx); err != nil {
		return nil, err
	}
	if a.syncService == nil {
		return disabledSyncStatusResponse(), nil
	}

	status, err := a.syncService.GetStatus(ctx)
	if err != nil {
		return nil, internalError(err)
	}

	return api.GetSyncStatus200JSONResponse{
		Enabled:        status.Enabled,
		Repository:     ptrOf(gitsync.DisplayURL(status.Repository)),
		Branch:         ptrOf(status.Branch),
		Summary:        toAPISyncSummary(status.Summary),
		LastSyncAt:     status.LastSyncAt,
		LastSyncCommit: ptrOf(status.LastSyncCommit),
		LastSyncStatus: ptrOf(status.LastSyncStatus),
		LastError:      status.LastError,
		PendingPath:    ptrOf(status.PendingPath),
		Items:          toAPISyncItems(status.Items),
		Counts:         toAPISyncCounts(status.Counts),
		NewFiles:       toAPISyncNewFiles(status.NewFiles),
	}, nil
}

// disabledSyncStatusResponse returns a response for when sync is disabled.
func disabledSyncStatusResponse() api.GetSyncStatus200JSONResponse {
	return api.GetSyncStatus200JSONResponse{
		Enabled: false,
		Summary: api.SyncSummarySynced,
		Items:   []api.SyncItem{},
		Counts: api.SyncStatusCounts{
			Synced:    0,
			Modified:  0,
			Untracked: 0,
			Conflict:  0,
			Missing:   0,
		},
	}
}

// SyncPull pulls changes from the remote repository.
func (a *API) SyncPull(ctx context.Context, _ api.SyncPullRequestObject) (api.SyncPullResponseObject, error) {
	if err := a.requireSyncPull(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}

	result, err := a.pullSync(ctx)
	if err != nil {
		return nil, internalError(err)
	}

	return api.SyncPull200JSONResponse(toAPISyncResult(result)), nil
}

// SyncPublishAll publishes selected sync items.
func (a *API) SyncPublishAll(ctx context.Context, req api.SyncPublishAllRequestObject) (api.SyncPublishAllResponseObject, error) {
	if err := a.requireSyncWrite(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, ErrInvalidRequestBody
	}
	message := valueOf(req.Body.Message)
	deleteIDs := valueOf(req.Body.DeleteItemIds)
	var itemIDs []string
	if req.Body.ItemIds == nil && req.Body.DeleteItemIds == nil {
		status, err := a.syncService.GetStatus(ctx)
		if err != nil {
			return nil, internalError(err)
		}
		if status.Items == nil && status.LastError != nil {
			// The status was not read, so there may be items to publish.
			return nil, internalError(errors.New(*status.LastError))
		}
		itemIDs = collectPublishableItemIDs(status)
	} else {
		itemIDs = append(itemIDs, valueOf(req.Body.ItemIds)...)
	}
	if len(itemIDs)+len(deleteIDs) == 0 {
		return nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "No modified or untracked sync items to publish",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	sort.Strings(itemIDs)

	result, err := a.syncService.PublishAll(ctx, message, itemIDs, deleteIDs)
	if err != nil {
		if apiErr, ok := errors.AsType[*Error](err); ok {
			// A namespace's git sync answers with its own error.
			return nil, apiErr
		}
		if gitsync.IsNotEnabled(err) {
			return nil, errSyncNotConfigured
		}
		if errors.Is(err, gitsync.ErrPullPending) {
			return api.SyncPublishAll409JSONResponse{Code: api.ErrorCodeConflict, Message: err.Error()}, nil
		}
		var validationErr *gitsync.ValidationError
		if errors.As(err, &validationErr) || gitsync.IsInvalidDAGID(err) || gitsync.IsDAGNotFound(err) {
			return nil, &Error{
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
				HTTPStatus: http.StatusBadRequest,
			}
		}
		return nil, internalError(err)
	}

	a.logAudit(ctx, audit.CategoryGitSync, "sync_publish_all", map[string]any{
		"message":  message,
		"item_ids": itemIDs,
		"synced":   result.Synced,
		"deleted":  result.Deleted,
		"modified": result.Modified,
	})

	return api.SyncPublishAll200JSONResponse(toAPISyncResult(result)), nil
}

func collectPublishableItemIDs(status *gitsync.OverallStatus) []string {
	if status == nil {
		return nil
	}
	itemIDs := make([]string, 0, len(status.Items))
	for id, item := range status.Items {
		if item == nil {
			continue
		}
		if item.Status == gitsync.StatusModified || item.Status == gitsync.StatusUntracked {
			itemIDs = append(itemIDs, id)
		}
	}
	return itemIDs
}

// SyncTestConnection tests the connection to the remote repository.
func (a *API) SyncTestConnection(ctx context.Context, _ api.SyncTestConnectionRequestObject) (api.SyncTestConnectionResponseObject, error) {
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if a.syncService == nil {
		return api.SyncTestConnection200JSONResponse{
			Success: false,
			Error:   ptrOf("Git sync is not configured"),
		}, nil
	}

	result, err := a.syncService.TestConnection(ctx)
	if err != nil {
		return api.SyncTestConnection200JSONResponse{
			Success: false,
			Error:   ptrOf(err.Error()),
		}, nil
	}

	resp := api.SyncTestConnection200JSONResponse{
		Success: result.Success,
	}
	if result.Message != "" {
		resp.Message = ptrOf(result.Message)
	}
	if result.Error != "" {
		resp.Error = ptrOf(result.Error)
	}
	return resp, nil
}

// GetSyncConfig returns the Git sync configuration.
func (a *API) GetSyncConfig(ctx context.Context, _ api.GetSyncConfigRequestObject) (api.GetSyncConfigResponseObject, error) {
	if err := a.requireSyncRead(ctx); err != nil {
		return nil, err
	}
	if a.syncService == nil {
		// A server built without a sync service has only config.yaml's.
		return api.GetSyncConfig200JSONResponse{Enabled: false, Source: api.SyncConfigResponseSourceConfig}, nil
	}

	cfg, err := a.syncService.GetConfig(ctx)
	if err != nil {
		return nil, internalError(err)
	}

	return api.GetSyncConfig200JSONResponse(toAPISyncConfig(cfg)), nil
}

// GetSyncItemDiff returns the diff between local and remote versions of a sync item.
func (a *API) GetSyncItemDiff(ctx context.Context, req api.GetSyncItemDiffRequestObject) (api.GetSyncItemDiffResponseObject, error) {
	if err := a.requireSyncRead(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}

	diff, err := a.syncItemDiff(ctx, req.ItemId)
	if err != nil {
		if gitsync.IsDAGNotFound(err) {
			return api.GetSyncItemDiff404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: err.Error(),
			}, nil
		}
		return nil, internalError(err)
	}

	filePath := syncItemFilePath(diff.ItemID, diff.Kind, diff.FileExtension)
	resp := api.GetSyncItemDiff200JSONResponse{
		ItemId:           diff.ItemID,
		FilePath:         filePath,
		Status:           toAPISyncStatus(diff.Status),
		Kind:             ptrOf(toAPISyncItemKind(diff.Kind)),
		RemoteCommit:     ptrOf(diff.RemoteCommit),
		RemoteAuthor:     ptrOf(diff.RemoteAuthor),
		RemoteMessage:    ptrOf(diff.RemoteMessage),
		RemoteDeleted:    ptrOf(diff.RemoteDeleted),
		LocalExecutable:  diff.LocalExecutable,
		RemoteExecutable: diff.RemoteExecutable,
	}
	if diff.Binary {
		resp.Binary = ptrOf(true)
		resp.LocalSize = diff.LocalSize
		resp.RemoteSize = diff.RemoteSize
		return resp, nil
	}
	resp.LocalContent = ptrOf(diff.LocalContent)
	resp.RemoteContent = ptrOf(diff.RemoteContent)
	return resp, nil
}

// syncItemDiff returns the local and remote versions of a sync item to a
// caller who may read git sync and the text of that item.
func (a *API) syncItemDiff(ctx context.Context, itemID string) (*gitsync.SyncItemDiff, error) {
	diff, err := a.syncService.GetSyncItemDiff(ctx, itemID)
	if err != nil {
		return nil, err
	}
	if err := a.requireSyncItemText(ctx, diff.Kind, diff.NeverSynced); err != nil {
		return nil, err
	}
	return diff, nil
}

// requireSyncItemText allows reading the text of an item of kind to whoever
// may read git sync. A base config can hold credentials, so its text takes
// the access that the base config itself takes. A file of the DAG directory
// that was never synced may hold anything, so its text takes the right to
// edit DAGs, also on a server that only pulls.
func (a *API) requireSyncItemText(ctx context.Context, kind gitsync.SyncItemKind, neverSynced bool) error {
	switch {
	case kind == gitsync.SyncItemKindBaseConfig:
		return a.requireSyncAccess(ctx, a.requireDeveloperInScope, extauthz.ActionBaseConfigRead)
	case neverSynced && (kind == gitsync.SyncItemKindDAG || kind == gitsync.SyncItemKindFile):
		return a.requireSyncAccess(ctx, func(ctx context.Context) error {
			return a.requireWorkspaceWrite(ctx, "")
		}, extauthz.ActionWorkflowsWrite)
	default:
		return nil
	}
}

// syncConfigUpdates makes each settings update read, change, and save the
// settings in one step, so two updates at once never undo each other's
// change, such as a new token. It spans every API of the server, as a
// namespace's API is built again while an update may run on the old one.
var syncConfigUpdates sync.Mutex

// maxAutoSyncIntervalSeconds is the longest auto-sync interval, one year.
// A far longer one overflows the sync's timer.
const maxAutoSyncIntervalSeconds = 365 * 24 * 60 * 60

// validateAutoSyncInterval refuses an auto-sync interval outside 0, which
// pulls on no schedule, to one year.
func validateAutoSyncInterval(body *api.UpdateSyncConfigJSONRequestBody) error {
	if body == nil || body.AutoSync == nil {
		return nil
	}
	if interval := body.AutoSync.Interval; interval < 0 || interval > maxAutoSyncIntervalSeconds {
		return &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    fmt.Sprintf("autoSync.interval must be from 0 to %d seconds (one year); got %d", maxAutoSyncIntervalSeconds, interval),
			HTTPStatus: http.StatusBadRequest,
		}
	}
	return nil
}

// UpdateSyncConfig updates the Git sync configuration.
func (a *API) UpdateSyncConfig(ctx context.Context, req api.UpdateSyncConfigRequestObject) (api.UpdateSyncConfigResponseObject, error) {
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}
	if err := validateAutoSyncInterval(req.Body); err != nil {
		return nil, err
	}

	syncConfigUpdates.Lock()
	defer syncConfigUpdates.Unlock()
	cfg, warnings, err := a.syncService.UpdateConfig(ctx, func(cfg *gitsync.Config) error {
		applyConfigUpdates(cfg, req.Body)
		if cfg.Enabled && !cfg.IsValid() {
			return &Error{
				Code:       api.ErrorCodeBadRequest,
				Message:    "Git sync configuration is incomplete - repository and branch are required",
				HTTPStatus: http.StatusBadRequest,
			}
		}
		return a.checkGitSyncConnection(ctx, cfg)
	})
	if err != nil {
		if _, ok := errors.AsType[*gitsync.ValidationError](err); ok {
			return nil, &Error{
				Code:       api.ErrorCodeBadRequest,
				Message:    err.Error(),
				HTTPStatus: http.StatusBadRequest,
			}
		}
		return nil, internalError(err)
	}

	details := map[string]any{
		"enabled":        cfg.Enabled,
		"repository":     gitsync.DisplayURL(cfg.Repository),
		"branch":         cfg.Branch,
		"path":           cfg.Path,
		"push_enabled":   cfg.PushEnabled,
		"auth_type":      cfg.Auth.Type,
		"inventory_path": cfg.InventoryPath,
	}
	// The entry names the credentials the request set or cleared, never
	// their values.
	if changed := changedCredentials(req.Body); len(changed) > 0 {
		details["credentials_changed"] = changed
	}
	a.logAudit(ctx, audit.CategoryGitSync, "sync_config_update", details)

	response := toAPISyncConfig(cfg)
	if len(warnings) > 0 {
		response.Warnings = &warnings
	}
	return api.UpdateSyncConfig200JSONResponse(response), nil
}

// PublishSyncItem publishes a single sync item.
func (a *API) PublishSyncItem(ctx context.Context, req api.PublishSyncItemRequestObject) (api.PublishSyncItemResponseObject, error) {
	if err := a.requireSyncWrite(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}

	message, force := extractPublishOptions(req.Body)

	result, err := a.syncService.Publish(ctx, req.ItemId, message, force)
	if errors.Is(err, gitsync.ErrPullPending) {
		return api.PublishSyncItem409JSONResponse{ItemId: req.ItemId, Message: err.Error()}, nil
	}
	if err != nil {
		return handlePublishError(err)
	}

	a.logAudit(ctx, audit.CategoryGitSync, "sync_publish", map[string]any{
		"item_id": req.ItemId,
		"message": message,
		"force":   force,
	})

	return api.PublishSyncItem200JSONResponse(toAPISyncResult(result)), nil
}

// DiscardSyncItemChanges discards local changes for a DAG.
func (a *API) DiscardSyncItemChanges(ctx context.Context, req api.DiscardSyncItemChangesRequestObject) (api.DiscardSyncItemChangesResponseObject, error) {
	if err := a.requireSyncWrite(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}

	if err := a.syncService.Discard(ctx, req.ItemId); err != nil {
		if gitsync.IsDAGNotFound(err) {
			return api.DiscardSyncItemChanges404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: err.Error(),
			}, nil
		}
		if errors.Is(err, gitsync.ErrPullPending) {
			return nil, &Error{
				Code:       api.ErrorCodeConflict,
				Message:    err.Error(),
				HTTPStatus: http.StatusConflict,
			}
		}
		return nil, internalError(err)
	}

	a.logAudit(ctx, audit.CategoryGitSync, "sync_discard", map[string]any{"item_id": req.ItemId})

	return api.DiscardSyncItemChanges200JSONResponse{
		Message: "Changes discarded successfully",
	}, nil
}

// ForgetSyncItem removes a DAG's sync state entry.
func (a *API) ForgetSyncItem(ctx context.Context, req api.ForgetSyncItemRequestObject) (api.ForgetSyncItemResponseObject, error) {
	if err := a.requireSyncWrite(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}

	forgotten, err := a.syncService.Forget(ctx, []string{req.ItemId})
	if err != nil {
		if gitsync.IsDAGNotFound(err) {
			return api.ForgetSyncItem404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: err.Error(),
			}, nil
		}
		if errors.Is(err, gitsync.ErrCannotForget) {
			return api.ForgetSyncItem400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		return nil, internalError(err)
	}

	a.logAudit(ctx, audit.CategoryGitSync, "sync_forget", map[string]any{
		"item_id":   req.ItemId,
		"forgotten": forgotten,
	})

	return api.ForgetSyncItem200JSONResponse{
		Message: fmt.Sprintf("Forgotten item: %s", req.ItemId),
	}, nil
}

// SyncCleanup removes all missing entries from sync state.
func (a *API) SyncCleanup(ctx context.Context, _ api.SyncCleanupRequestObject) (api.SyncCleanupResponseObject, error) {
	if err := a.requireSyncWrite(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}

	forgotten, err := a.syncService.Cleanup(ctx)
	if err != nil {
		return nil, internalError(err)
	}

	a.logAudit(ctx, audit.CategoryGitSync, "sync_cleanup", map[string]any{
		"forgotten": forgotten,
	})

	message := fmt.Sprintf("Cleaned up %d missing sync item(s)", len(forgotten))
	return api.SyncCleanup200JSONResponse{
		Forgotten: forgotten,
		Message:   message,
	}, nil
}

// DeleteSyncItem deletes a sync item from remote, local, and state.
func (a *API) DeleteSyncItem(ctx context.Context, req api.DeleteSyncItemRequestObject) (api.DeleteSyncItemResponseObject, error) {
	if err := a.requireSyncWrite(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}

	var message string
	var force bool
	if req.Body != nil {
		if req.Body.Message != nil {
			message = *req.Body.Message
		}
		if req.Body.Force != nil {
			force = *req.Body.Force
		}
	}

	if err := a.syncService.Delete(ctx, req.ItemId, message, force); err != nil {
		if errors.Is(err, gitsync.ErrPullPending) {
			return api.DeleteSyncItem409JSONResponse{Code: api.ErrorCodeConflict, Message: err.Error()}, nil
		}
		if gitsync.IsDAGNotFound(err) {
			return api.DeleteSyncItem404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: err.Error(),
			}, nil
		}
		if errors.Is(err, gitsync.ErrCannotDeleteUntracked) || errors.Is(err, gitsync.ErrPushDisabled) {
			return api.DeleteSyncItem400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		if _, ok := errors.AsType[*gitsync.ValidationError](err); ok {
			return api.DeleteSyncItem400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		return nil, internalError(err)
	}

	a.logAudit(ctx, audit.CategoryGitSync, "sync_delete", map[string]any{
		"item_id": req.ItemId,
		"force":   force,
		"message": message,
	})

	return api.DeleteSyncItem200JSONResponse{
		Message: fmt.Sprintf("Deleted item: %s", req.ItemId),
	}, nil
}

// SyncDeleteMissing deletes all missing sync items from remote, local, and state.
func (a *API) SyncDeleteMissing(ctx context.Context, req api.SyncDeleteMissingRequestObject) (api.SyncDeleteMissingResponseObject, error) {
	if err := a.requireSyncWrite(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}

	var message string
	if req.Body != nil && req.Body.Message != nil {
		message = *req.Body.Message
	}

	deleted, err := a.syncService.DeleteAllMissing(ctx, message)
	if err != nil {
		if errors.Is(err, gitsync.ErrPullPending) {
			return api.SyncDeleteMissing409JSONResponse{Code: api.ErrorCodeConflict, Message: err.Error()}, nil
		}
		if _, ok := errors.AsType[*gitsync.ValidationError](err); ok || errors.Is(err, gitsync.ErrPushDisabled) {
			return api.SyncDeleteMissing400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		return nil, internalError(err)
	}

	a.logAudit(ctx, audit.CategoryGitSync, "sync_delete_missing", map[string]any{
		"deleted": deleted,
	})

	if deleted == nil {
		deleted = []string{}
	}

	return api.SyncDeleteMissing200JSONResponse{
		Deleted: deleted,
		Message: fmt.Sprintf("Deleted %d missing sync item(s)", len(deleted)),
	}, nil
}

// SyncDeleteBatch deletes multiple sync items in a single commit.
func (a *API) SyncDeleteBatch(ctx context.Context, req api.SyncDeleteBatchRequestObject) (api.SyncDeleteBatchResponseObject, error) {
	if err := a.requireSyncWrite(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}

	if req.Body == nil || len(req.Body.ItemIds) == 0 {
		return api.SyncDeleteBatch400JSONResponse{
			Code:    api.ErrorCodeBadRequest,
			Message: "itemIds is required and must not be empty",
		}, nil
	}

	var message string
	var force bool
	if req.Body.Message != nil {
		message = *req.Body.Message
	}
	if req.Body.Force != nil {
		force = *req.Body.Force
	}

	deleted, err := a.syncService.DeleteBatch(ctx, req.Body.ItemIds, message, force)
	if err != nil {
		if errors.Is(err, gitsync.ErrPullPending) {
			return api.SyncDeleteBatch409JSONResponse{Code: api.ErrorCodeConflict, Message: err.Error()}, nil
		}
		if gitsync.IsDAGNotFound(err) {
			return api.SyncDeleteBatch404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: err.Error(),
			}, nil
		}
		if gitsync.IsInvalidDAGID(err) {
			return api.SyncDeleteBatch400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		if errors.Is(err, gitsync.ErrCannotDeleteUntracked) || errors.Is(err, gitsync.ErrPushDisabled) {
			return api.SyncDeleteBatch400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		if _, ok := errors.AsType[*gitsync.ValidationError](err); ok {
			return api.SyncDeleteBatch400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		return nil, internalError(err)
	}

	a.logAudit(ctx, audit.CategoryGitSync, "sync_delete_batch", map[string]any{
		"item_ids": req.Body.ItemIds,
		"deleted":  deleted,
		"force":    force,
		"message":  message,
	})

	if deleted == nil {
		deleted = []string{}
	}

	return api.SyncDeleteBatch200JSONResponse{
		Deleted: deleted,
		Message: fmt.Sprintf("Deleted %d sync item(s)", len(deleted)),
	}, nil
}

// MoveSyncItem renames a tracked sync item.
func (a *API) MoveSyncItem(ctx context.Context, req api.MoveSyncItemRequestObject) (api.MoveSyncItemResponseObject, error) {
	if err := a.requireSyncWrite(ctx); err != nil {
		return nil, err
	}
	if err := a.requireSyncService(); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, ErrInvalidRequestBody
	}

	var message string
	var force bool
	if req.Body.Message != nil {
		message = *req.Body.Message
	}
	if req.Body.Force != nil {
		force = *req.Body.Force
	}

	result, err := a.syncService.Move(ctx, req.ItemId, req.Body.NewItemId, message, force)
	if err != nil {
		if errors.Is(err, gitsync.ErrPullPending) {
			return api.MoveSyncItem409JSONResponse{ItemId: req.ItemId, Message: err.Error()}, nil
		}
		if gitsync.IsDAGNotFound(err) {
			return api.MoveSyncItem404JSONResponse{
				Code:    api.ErrorCodeNotFound,
				Message: err.Error(),
			}, nil
		}
		if errors.Is(err, gitsync.ErrPushDisabled) {
			return api.MoveSyncItem400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		if _, ok := errors.AsType[*gitsync.ValidationError](err); ok {
			return api.MoveSyncItem400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		if conflictErr, ok := errors.AsType[*gitsync.ConflictError](err); ok {
			return api.MoveSyncItem409JSONResponse{
				ItemId:        conflictErr.DAGID,
				RemoteCommit:  ptrOf(conflictErr.RemoteCommit),
				RemoteAuthor:  ptrOf(conflictErr.RemoteAuthor),
				RemoteMessage: ptrOf(conflictErr.RemoteMessage),
				Message:       conflictErr.Error(),
			}, nil
		}
		if gitsync.IsInvalidDAGID(err) {
			return api.MoveSyncItem400JSONResponse{
				Code:    api.ErrorCodeBadRequest,
				Message: err.Error(),
			}, nil
		}
		return nil, internalError(err)
	}

	a.logAudit(ctx, audit.CategoryGitSync, "sync_move", map[string]any{
		"old_item_id": req.ItemId,
		"new_item_id": req.Body.NewItemId,
		"force":       force,
		"message":     message,
	})

	return api.MoveSyncItem200JSONResponse{
		Message: result.Message,
	}, nil
}

// Helper functions for type conversion

func toAPISyncSummary(s gitsync.SummaryStatus) api.SyncSummary {
	switch s {
	case gitsync.SummarySynced:
		return api.SyncSummarySynced
	case gitsync.SummaryPending:
		return api.SyncSummaryPending
	case gitsync.SummaryConflict:
		return api.SyncSummaryConflict
	case gitsync.SummaryMissing:
		return api.SyncSummaryMissing
	case gitsync.SummaryError:
		return api.SyncSummaryError
	default:
		return api.SyncSummarySynced
	}
}

func toAPISyncStatus(s gitsync.SyncStatus) api.SyncStatus {
	switch s {
	case gitsync.StatusSynced:
		return api.SyncStatusSynced
	case gitsync.StatusModified:
		return api.SyncStatusModified
	case gitsync.StatusUntracked:
		return api.SyncStatusUntracked
	case gitsync.StatusConflict:
		return api.SyncStatusConflict
	case gitsync.StatusMissing:
		return api.SyncStatusMissing
	default:
		return api.SyncStatusSynced
	}
}

func syncItemFilePath(itemID string, kind gitsync.SyncItemKind, fileExtension string) string {
	switch kind {
	case gitsync.SyncItemKindFile, gitsync.SyncItemKindSkill:
		return itemID
	case gitsync.SyncItemKindWikiPageAsset:
		// Asset IDs already carry their extension.
		return itemID
	case gitsync.SyncItemKindWikiPage:
		if strings.EqualFold(fileExtension, ".md") {
			return itemID + fileExtension
		}
		return itemID + ".md"
	case gitsync.SyncItemKindDAG, gitsync.SyncItemKindCalendar, gitsync.SyncItemKindA2APublishing, gitsync.SyncItemKindBaseConfig:
	}
	if strings.EqualFold(fileExtension, ".yml") {
		return itemID + ".yml"
	}
	return itemID + ".yaml"
}

func toAPISyncItems(states map[string]*gitsync.SyncItemState) []api.SyncItem {
	if states == nil {
		return []api.SyncItem{}
	}

	result := make([]api.SyncItem, 0, len(states))
	for itemID, state := range states {
		if state == nil {
			continue
		}
		filePath := syncItemFilePath(itemID, state.Kind, state.FileExtension)
		item := api.SyncItem{
			ItemId:             itemID,
			FilePath:           filePath,
			DisplayName:        filePath,
			Status:             toAPISyncStatus(state.Status),
			Kind:               toAPISyncItemKind(state.Kind),
			BaseCommit:         ptrOf(state.BaseCommit),
			LastSyncedHash:     ptrOf(state.LastSyncedHash),
			LastSyncedAt:       state.LastSyncedAt,
			ModifiedAt:         state.ModifiedAt,
			LocalHash:          ptrOf(state.LocalHash),
			RemoteCommit:       ptrOf(state.RemoteCommit),
			RemoteAuthor:       ptrOf(state.RemoteAuthor),
			RemoteMessage:      ptrOf(state.RemoteMessage),
			ConflictDetectedAt: state.ConflictDetectedAt,
			MissingAt:          state.MissingAt,
		}
		if state.PreviousStatus != "" {
			item.PreviousStatus = ptrOf(api.SyncStatus(state.PreviousStatus))
		}
		result = append(result, item)
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].FilePath < result[j].FilePath
	})

	return result
}

func toAPISyncItemKind(kind gitsync.SyncItemKind) api.SyncItemKind {
	switch kind {
	case gitsync.SyncItemKindFile:
		return api.SyncItemKindFile
	case gitsync.SyncItemKindWikiPageAsset:
		return api.SyncItemKindDocAsset
	case gitsync.SyncItemKindWikiPage:
		return api.SyncItemKindDoc
	case gitsync.SyncItemKindCalendar:
		return api.SyncItemKindCalendar
	case gitsync.SyncItemKindA2APublishing:
		return api.SyncItemKindA2aPublishing
	case gitsync.SyncItemKindSkill:
		return api.SyncItemKindSkill
	case gitsync.SyncItemKindBaseConfig:
		return api.SyncItemKindBaseConfig
	case gitsync.SyncItemKindDAG:
	}
	return api.SyncItemKindDag
}

func toAPISyncCounts(counts gitsync.StatusCounts) api.SyncStatusCounts {
	return api.SyncStatusCounts{
		Synced:    counts.Synced,
		Modified:  counts.Modified,
		Untracked: counts.Untracked,
		Conflict:  counts.Conflict,
		Missing:   counts.Missing,
	}
}

func toAPISyncNewFiles(files *gitsync.NewFiles) *api.SyncNewFiles {
	if files == nil {
		return nil
	}
	return &api.SyncNewFiles{
		Limit:      ptrOf(api.SyncNewFilesLimit(files.Limit)),
		SameName:   ptrOf(files.SameName),
		Unreadable: ptrOf(files.Unreadable),
	}
}

func toAPISyncResult(result *gitsync.SyncResult) api.SyncResultResponse {
	return api.SyncResultResponse{
		Success:      result.Success,
		Message:      ptrOf(result.Message),
		Synced:       ptrOf(result.Synced),
		Deleted:      ptrOf(result.Deleted),
		Modified:     ptrOf(result.Modified),
		Conflicts:    ptrOf(result.Conflicts),
		Suspended:    ptrOf(result.Suspended),
		NotSuspended: ptrOf(result.NotSuspended),
		LeftWebhooks: toAPISyncLeftWebhooks(result.LeftWebhooks),
		Errors:       toAPISyncErrors(result.Errors),
		Timestamp:    result.Timestamp,
	}
}

func toAPISyncLeftWebhooks(webhooks []gitsync.LeftWebhook) *[]api.SyncLeftWebhook {
	if len(webhooks) == 0 {
		return nil
	}
	result := make([]api.SyncLeftWebhook, len(webhooks))
	for i, webhook := range webhooks {
		result[i] = api.SyncLeftWebhook{From: webhook.From, To: webhook.To}
	}
	return &result
}

func toAPISyncErrors(errors []gitsync.SyncError) *[]api.SyncError {
	if len(errors) == 0 {
		return nil
	}
	result := make([]api.SyncError, len(errors))
	for i, e := range errors {
		result[i] = api.SyncError{
			ItemId:  ptrOf(e.ItemID),
			Message: e.Message,
		}
	}
	return &result
}

// toAPISyncConfig converts a gitsync.Config to the API response format.
func toAPISyncConfig(cfg *gitsync.Config) api.SyncConfigResponse {
	// Redact SSH key path - only indicate if it's configured
	var sshKeyPath *string
	if cfg.Auth.SSHKeyPath != "" {
		sshKeyPath = ptrOf("[configured]")
	}

	source := api.SyncConfigResponseSourceSettings
	if cfg.FromConfigFile {
		source = api.SyncConfigResponseSourceConfig
	}
	// Settings without an authentication type sync without credentials.
	var auth *api.SyncAuthConfig
	if cfg.Auth.Type != "" {
		auth = &api.SyncAuthConfig{
			Type:             api.SyncAuthConfigType(cfg.Auth.Type),
			Connection:       ptrOf(cfg.Auth.Connection),
			SshKeyPath:       sshKeyPath,
			TokenSet:         new(cfg.Auth.Token != ""),
			SshKeySet:        new(cfg.Auth.SSHKey != ""),
			SshPassphraseSet: new(cfg.Auth.SSHPassphrase != ""),
		}
	}
	return api.SyncConfigResponse{
		Source:      source,
		Enabled:     cfg.Enabled,
		Repository:  ptrOf(gitsync.DisplayURL(cfg.Repository)),
		Branch:      ptrOf(cfg.Branch),
		Path:        ptrOf(cfg.Path),
		PushEnabled: ptrOf(cfg.PushEnabled),
		// Credentials are never returned, only whether each is set.
		Auth: auth,
		AutoSync: &api.SyncAutoSyncConfig{
			Enabled:   cfg.AutoSync.Enabled,
			OnStartup: cfg.AutoSync.OnStartup,
			Interval:  cfg.AutoSync.Interval,
		},
		Commit: &api.SyncCommitConfig{
			AuthorName:  ptrOf(cfg.Commit.AuthorName),
			AuthorEmail: ptrOf(cfg.Commit.AuthorEmail),
		},
		InventoryPath: ptrOf(cfg.InventoryPath),
	}
}

// applyConfigUpdates applies request body updates to the config.
func applyConfigUpdates(cfg *gitsync.Config, body *api.UpdateSyncConfigJSONRequestBody) {
	if body.Enabled != nil {
		cfg.Enabled = *body.Enabled
	}
	// A URL as a response shows it, without its credentials, keeps the URL
	// that carries them.
	if body.Repository != nil && *body.Repository != gitsync.DisplayURL(cfg.Repository) {
		cfg.Repository = *body.Repository
	}
	if body.Branch != nil {
		cfg.Branch = *body.Branch
	}
	if body.Path != nil {
		cfg.Path = *body.Path
	}
	if body.PushEnabled != nil {
		cfg.PushEnabled = *body.PushEnabled
	}
	if body.Auth != nil {
		cfg.Auth.Type = string(body.Auth.Type)
		if body.Auth.Connection != nil {
			cfg.Auth.Connection = *body.Auth.Connection
		}
		if body.Auth.Token != nil {
			cfg.Auth.Token = *body.Auth.Token
		}
		if body.Auth.SshKeyPath != nil {
			cfg.Auth.SSHKeyPath = *body.Auth.SshKeyPath
		}
		if body.Auth.SshKey != nil {
			cfg.Auth.SSHKey = *body.Auth.SshKey
		}
		if body.Auth.SshPassphrase != nil {
			cfg.Auth.SSHPassphrase = *body.Auth.SshPassphrase
		}
	}
	if body.InventoryPath != nil {
		cfg.InventoryPath = *body.InventoryPath
	}
	if body.AutoSync != nil {
		cfg.AutoSync.Enabled = body.AutoSync.Enabled
		cfg.AutoSync.OnStartup = body.AutoSync.OnStartup
		cfg.AutoSync.Interval = body.AutoSync.Interval
	}
	if body.Commit != nil {
		if body.Commit.AuthorName != nil {
			cfg.Commit.AuthorName = *body.Commit.AuthorName
		}
		if body.Commit.AuthorEmail != nil {
			cfg.Commit.AuthorEmail = *body.Commit.AuthorEmail
		}
	}
}

// changedCredentials returns the names of the credentials that body sets
// or clears.
func changedCredentials(body *api.UpdateSyncConfigJSONRequestBody) []string {
	if body == nil || body.Auth == nil {
		return nil
	}
	var changed []string
	for _, credential := range []struct {
		name  string
		value *string
	}{
		{"token", body.Auth.Token},
		{"ssh_key_path", body.Auth.SshKeyPath},
		{"ssh_key", body.Auth.SshKey},
		{"ssh_passphrase", body.Auth.SshPassphrase},
	} {
		if credential.value != nil {
			changed = append(changed, credential.name)
		}
	}
	return changed
}

// extractPublishOptions extracts message and force options from the request body.
func extractPublishOptions(body *api.PublishSyncItemJSONRequestBody) (message string, force bool) {
	if body == nil {
		return "", false
	}
	if body.Message != nil {
		message = *body.Message
	}
	if body.Force != nil {
		force = *body.Force
	}
	return message, force
}

// handlePublishError handles errors from the publish operation.
func handlePublishError(err error) (api.PublishSyncItemResponseObject, error) {
	if conflictErr, ok := errors.AsType[*gitsync.ConflictError](err); ok {
		return api.PublishSyncItem409JSONResponse{
			ItemId:        conflictErr.DAGID,
			RemoteCommit:  ptrOf(conflictErr.RemoteCommit),
			RemoteAuthor:  ptrOf(conflictErr.RemoteAuthor),
			RemoteMessage: ptrOf(conflictErr.RemoteMessage),
			Message:       conflictErr.Error(),
		}, nil
	}
	if gitsync.IsDAGNotFound(err) {
		return api.PublishSyncItem404JSONResponse{
			Code:    api.ErrorCodeNotFound,
			Message: err.Error(),
		}, nil
	}
	if _, ok := errors.AsType[*gitsync.ValidationError](err); ok {
		return nil, &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
			HTTPStatus: http.StatusBadRequest,
		}
	}
	return nil, internalError(err)
}
