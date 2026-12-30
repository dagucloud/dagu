// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
)

// ListSandboxCache lists the images and the builds of agent CLIs that a host
// keeps for its sandboxes, to an admin: the list names the sandboxes of every
// namespace (Spec 117, "The cache").
func (a *API) ListSandboxCache(ctx context.Context, request api.ListSandboxCacheRequestObject) (api.ListSandboxCacheResponseObject, error) {
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}
	host, _, err := a.sandboxHost(ctx, request.Params.Host)
	if err != nil {
		return nil, err
	}
	items, err := host.ListCache(ctx)
	if err != nil {
		return nil, sandboxHostError(err)
	}
	return api.ListSandboxCache200JSONResponse{Items: toSandboxCacheItems(items)}, nil
}

// DeleteSandboxCache deletes from a host the image or the build of an agent
// CLI that the request names, or each one that nothing needs, for an admin.
// The audit log has the request, and what it deleted.
func (a *API) DeleteSandboxCache(ctx context.Context, request api.DeleteSandboxCacheRequestObject) (api.DeleteSandboxCacheResponseObject, error) {
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}
	id, unused := request.Params.Id, request.Params.Unused
	switch {
	case unused != nil && !unused.Valid():
		return nil, badCacheRequest("unused takes only true")
	case (id == nil) == (unused == nil):
		return nil, badCacheRequest("give either id or unused=true")
	}
	host, worker, err := a.sandboxHost(ctx, request.Params.Host)
	if err != nil {
		return nil, err
	}
	var deleted []storage.CacheItem
	details := map[string]any{}
	if unused != nil {
		details["unused"] = true
		deleted, err = host.DeleteUnusedCache(ctx)
	} else {
		details["id"] = *id
		var item storage.CacheItem
		if item, err = host.DeleteCache(ctx, *id); err == nil {
			deleted = []storage.CacheItem{item}
		}
	}
	// A deletion that failed after some items went is audited as partial.
	var failed error
	if err != nil && len(deleted) > 0 {
		failed, err = err, nil
		details["outcome"] = "partial"
	}
	items := toSandboxCacheItems(deleted)
	if err == nil {
		details["deleted"] = items
	}
	if err := a.auditHostAction(ctx, "sandbox_cache_delete", details, request.Params.Host, worker, err, cacheError); err != nil {
		return nil, err
	}
	if failed != nil {
		return nil, &Error{
			HTTPStatus: http.StatusInternalServerError,
			Code:       api.ErrorCodeInternalError,
			Message:    fmt.Sprintf("Dagu deleted %d of the unused items, and failed to delete the others: %v", len(deleted), failed),
		}
	}
	return api.DeleteSandboxCache200JSONResponse{Deleted: items}, nil
}

func badCacheRequest(message string) error {
	return &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: message}
}

// cacheError returns the API error of err, an error of a deletion of an
// image or a build of an agent CLI.
func cacheError(err error) error {
	switch {
	case errors.Is(err, storage.ErrCacheInUse):
		return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: err.Error()}
	case errors.Is(err, storage.ErrNotFound):
		return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: err.Error()}
	}
	return sandboxHostError(err)
}

func toSandboxCacheItems(items []storage.CacheItem) []api.SandboxCacheItem {
	out := make([]api.SandboxCacheItem, 0, len(items))
	for _, item := range items {
		needs := make([]api.SandboxCacheNeed, 0, len(item.NeededBy))
		for _, need := range item.NeededBy {
			n := api.SandboxCacheNeed{Namespace: need.Namespace.Name}
			if need.Name != "" {
				n.Name = &need.Name
			}
			needs = append(needs, n)
		}
		out = append(out, api.SandboxCacheItem{
			Id:       item.ID,
			Kind:     api.SandboxCacheKind(item.Kind),
			Names:    append([]string{}, item.Names...),
			Size:     item.Size,
			LastUsed: item.LastUsed,
			NeededBy: needs,
		})
	}
	return out
}
