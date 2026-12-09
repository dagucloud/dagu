// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/wiki"
)

func validateWikiPagePath(path string) error {
	if err := wiki.ValidatePageID(path); err != nil {
		return &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    fmt.Sprintf("invalid page path: %v", err),
			HTTPStatus: http.StatusBadRequest,
		}
	}
	return nil
}

func visibleWikiPageListPath(prefix, path string) string {
	if prefix == "" {
		return path
	}
	return prefix + "/" + path
}

func restoreWikiTreePrefix(node *wiki.PageTreeNode, prefix string) {
	node.ID = visibleWikiPageListPath(prefix, node.ID)
	for _, child := range node.Children {
		restoreWikiTreePrefix(child, prefix)
	}
}

type wikiWorkspaceVisibility struct {
	all     bool
	allowed map[string]struct{}
	known   map[string]struct{}
}

func (a *API) knownWikiWorkspaceNames(ctx context.Context, required bool) (map[string]struct{}, error) {
	// A project other than the default one has no v2 workspaces, so a
	// directory of its wiki is an ordinary page directory.
	if a.inOtherProject() {
		return map[string]struct{}{}, nil
	}
	if a.workspaceStore == nil {
		if required {
			return nil, workspaceStoreUnavailable()
		}
		return nil, nil
	}
	workspaces, err := a.workspaceStore.List(ctx)
	if err != nil {
		if required {
			return nil, fmt.Errorf("failed to list workspaces: %w", err)
		}
		return nil, nil
	}
	known := make(map[string]struct{}, len(workspaces))
	for _, ws := range workspaces {
		known[ws.Name] = struct{}{}
	}
	return known, nil
}

func (a *API) wikiWorkspaceVisibility(ctx context.Context) (wikiWorkspaceVisibility, error) {
	visibility := wikiWorkspaceVisibility{all: true}
	known, err := a.knownWikiWorkspaceNames(ctx, a.workspaceStore != nil)
	if err != nil {
		return visibility, err
	}
	visibility.known = known
	// In a project, the caller's role in the project covers its whole wiki.
	if _, ok := projectScopeFrom(ctx); ok || a.authService == nil {
		return visibility, nil
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return visibility, errAuthRequired
	}
	access := auth.NormalizeWorkspaceAccess(user.WorkspaceAccess)
	if access.All {
		return visibility, nil
	}
	known, err = a.knownWikiWorkspaceNames(ctx, true)
	if err != nil {
		return visibility, err
	}
	visibility.all = false
	visibility.allowed = make(map[string]struct{}, len(access.Grants))
	visibility.known = known
	for _, grant := range access.Grants {
		visibility.allowed[grant.Workspace] = struct{}{}
	}
	return visibility, nil
}

func (a *API) noWorkspaceWikiVisibility(ctx context.Context) (wikiWorkspaceVisibility, error) {
	known, err := a.knownWikiWorkspaceNames(ctx, a.workspaceStore != nil)
	if err != nil {
		return wikiWorkspaceVisibility{}, err
	}
	return wikiWorkspaceVisibility{
		allowed: make(map[string]struct{}),
		known:   known,
	}, nil
}

// wikiPointReadVisibility returns the pages a read of one page may return.
// In a project, the caller's role in the project covers its whole wiki, so a
// page of a v2 workspace reads by its path, as it lists.
func (a *API) wikiPointReadVisibility(ctx context.Context) (wikiWorkspaceVisibility, error) {
	if _, ok := projectScopeFrom(ctx); ok {
		return wikiWorkspaceVisibility{all: true}, nil
	}
	return a.noWorkspaceWikiVisibility(ctx)
}

// wikiPageMutationPath validates the path of a page to write. In a project,
// the caller's role in the project covers its whole wiki, so a page of a v2
// workspace is written by its path.
func (a *API) wikiPageMutationPath(ctx context.Context, path string) (string, error) {
	if _, inProject := projectScopeFrom(ctx); !inProject {
		known, err := a.knownWikiWorkspaceNames(ctx, a.workspaceStore != nil)
		if err != nil {
			return "", err
		}
		if wikiWorkspaceNameForPath(path, wikiWorkspaceVisibility{known: known}, true) != "" {
			return "", badWorkspaceError("path targets a workspace")
		}
	}
	if err := validateWikiPagePath(path); err != nil {
		return "", err
	}
	return path, nil
}

func (v wikiWorkspaceVisibility) knownWorkspace(name string) bool {
	if name == "" {
		return false
	}
	if v.known != nil {
		_, ok := v.known[name]
		return ok
	}
	if v.allowed != nil {
		_, ok := v.allowed[name]
		return ok
	}
	return false
}

func wikiWorkspaceNameForPath(path string, visibility wikiWorkspaceVisibility, includeWorkspaceRoot bool) string {
	workspaceName, rest, hasSlash := strings.Cut(path, "/")
	if workspaceName == "" {
		return ""
	}
	if !hasSlash && !includeWorkspaceRoot {
		return ""
	}
	if hasSlash && rest == "" {
		return ""
	}
	if visibility.knownWorkspace(workspaceName) {
		return workspaceName
	}
	return ""
}

func wikiWorkspaceValue(path string, visibility wikiWorkspaceVisibility, includeWorkspaceRoot bool) *string {
	return optionalString(wikiWorkspaceNameForPath(path, visibility, includeWorkspaceRoot))
}

func (v wikiWorkspaceVisibility) visible(path string) bool {
	if v.all {
		return true
	}
	workspaceName, _, _ := strings.Cut(path, "/")
	if workspaceName == "" {
		return true
	}
	if _, ok := v.known[workspaceName]; !ok {
		return true
	}
	_, ok := v.allowed[workspaceName]
	return ok
}

func (v wikiWorkspaceVisibility) excludedPathRoots() []string {
	if v.all || len(v.known) == 0 {
		return nil
	}
	roots := make([]string, 0, len(v.known))
	for name := range v.known {
		if _, ok := v.allowed[name]; !ok {
			roots = append(roots, name)
		}
	}
	sort.Strings(roots)
	return roots
}
