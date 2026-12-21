// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
)

// searchesProjects holds the IDs of the operations that, while projects are
// on, search every project the caller can see when the request names none.
var searchesProjects = map[string]bool{
	"SearchDAGFeed":      true,
	"SearchWikiPageFeed": true,
}

const (
	// projectSearchBatch is how many projects a search reads at once.
	projectSearchBatch = 4
	// projectSearchCursorVersion is the version of projectSearchCursor.
	projectSearchCursorVersion = 1
)

// A search across projects reads each visible project's index, a batch at
// a time, and returns the results in project order:
//
//	cursor {project, its cursor} ──▶ projects from that one on
//	  batch of projectSearchBatch ──▶ each project's page, read at once
//	  pages in order ──▶ results until limit; the cursor of the next
//	                     page names the project it resumes in

// projectSearchCursor is where a search across projects resumes: in the
// project called Project, at that project's own cursor.
type projectSearchCursor struct {
	Version int    `json:"v"`
	Scope   string `json:"s"`
	Project string `json:"p"`
	// ProjectID tells the project apart from one created again under its
	// name.
	ProjectID string `json:"i,omitempty"`
	// One reports a search of the project alone, which names it.
	One    bool   `json:"o,omitempty"`
	Cursor string `json:"c,omitempty"`
}

// projectSearchPage is one page of search results.
type projectSearchPage[T any] struct {
	items   []T
	hasMore bool
	next    string
}

// projectSearch searches one project's API from cursor for up to limit
// results. ctx addresses the project.
type projectSearch[T any] func(ctx context.Context, target *API, cursor string, limit int) (projectSearchPage[T], error)

// allProjectsSearchKey marks a REST search that names no project while
// projects are on. Other callers of the search handlers, such as MCP,
// carry no mark and search the default project.
type allProjectsSearchKey struct{}

// searchesAllProjects reports whether a search request reaches every
// project the caller can see.
func (a *API) searchesAllProjects(ctx context.Context) bool {
	all, _ := ctx.Value(allProjectsSearchKey{}).(bool)
	return all && a.projectRequests != nil
}

// searchProjects returns up to limit results of search in the projects the
// caller can see, from cursor on. scope names the query and filters, so a
// cursor resumes only the search that made it.
func searchProjects[T any](
	ctx context.Context,
	a *API,
	scope, cursor string,
	limit int,
	search projectSearch[T],
) (projectSearchPage[T], error) {
	user, err := a.projectCaller(ctx)
	if err != nil {
		return projectSearchPage[T]{}, err
	}
	visible, err := a.projectRequests.List(ctx, user)
	if err != nil {
		return projectSearchPage[T]{}, err
	}
	start, inner, err := resumeProjectSearch(visible, scope, cursor)
	if err != nil {
		return projectSearchPage[T]{}, err
	}
	cursorOf := func(i int) string {
		if i == start {
			return inner
		}
		return ""
	}
	nextCursor := func(i int, next string) string {
		return pagination.EncodeSearchCursor(projectSearchCursor{
			Version:   projectSearchCursorVersion,
			Scope:     scope,
			Project:   visible[i].Namespace.Name,
			ProjectID: visible[i].Namespace.ID,
			Cursor:    next,
		})
	}

	var (
		result projectSearchPage[T]
		last   int
	)
	for first := start; first < len(visible); first = last {
		if len(result.items) == limit {
			// A full page reads no further project: the next page starts
			// at this batch, and may be empty.
			result.hasMore, result.next = true, nextCursor(first, cursorOf(first))
			return result, nil
		}
		// A page resuming inside a project reads that project alone first,
		// as it often fills the page; the later ones go in batches.
		last = min(first+projectSearchBatch, len(visible))
		if first == start && inner != "" {
			last = first + 1
		}
		batchLimit := max(limit-len(result.items), 1)
		pages, errs := searchProjectBatch(ctx, a, visible[first:last], func(j int) string { return cursorOf(first + j) }, batchLimit, search)
		for j, page := range pages {
			i := first + j
			room := limit - len(result.items)
			if room == 0 {
				// A full page ends before this project. The next page starts
				// in it and reports its failure, if it fails again.
				if len(page.items) > 0 || errs[j] != nil {
					result.hasMore, result.next = true, nextCursor(i, cursorOf(i))
					return result, nil
				}
				continue
			}
			if errs[j] != nil {
				return projectSearchPage[T]{}, errs[j]
			}
			var err error
			if len(page.items) > room {
				// Read the project again for exactly room results, so
				// that its own cursor resumes after the last one kept.
				page, err = searchProject(ctx, a, visible[i], cursorOf(i), room, search)
				if err != nil {
					return projectSearchPage[T]{}, err
				}
				page.items = page.items[:min(len(page.items), room)]
			}
			result.items = append(result.items, page.items...)
			if page.hasMore {
				result.hasMore, result.next = true, nextCursor(i, page.next)
				return result, nil
			}
		}
	}
	return result, nil
}

// resumeProjectSearch returns the index in visible of the project a search
// resumes in, and that project's own cursor.
func resumeProjectSearch(visible []namespaceaccess.Access, scope, raw string) (int, string, error) {
	if raw == "" {
		return 0, "", nil
	}
	cursor, err := decodeProjectSearchCursor(scope, raw)
	if err != nil {
		return 0, "", err
	}
	if cursor.One {
		return 0, "", &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("this cursor continues a search of project %s alone: send project=%s, or start the search again without cursor",
				cursor.Project, cursor.Project),
		}
	}
	for i, access := range visible {
		if strings.EqualFold(access.Namespace.Name, cursor.Project) && access.Namespace.ID == cursor.ProjectID {
			return i, cursor.Cursor, nil
		}
	}
	// The project is gone or hidden from the caller since the cursor was
	// made.
	return 0, "", &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message: fmt.Sprintf("this cursor continues the search in project %s, which is gone or hidden from you: "+
			"start the search again without cursor", cursor.Project),
	}
}

// decodeProjectSearchCursor decodes raw, a cursor of the search that scope
// names.
func decodeProjectSearchCursor(scope, raw string) (projectSearchCursor, error) {
	var cursor projectSearchCursor
	if err := pagination.DecodeSearchCursor(raw, &cursor); err != nil {
		return projectSearchCursor{}, invalidSearchCursorError()
	}
	if cursor.Version != projectSearchCursorVersion || cursor.Scope != scope {
		return projectSearchCursor{}, invalidSearchCursorError()
	}
	return cursor, nil
}

// projectSearchCursor returns the cursor that the store of a one-project
// search resumes from, and what turns the store's next cursor into the one
// the response gives. While projects are on, a search that names a project
// gives cursors that name it too, in the form of a search across projects,
// so a cursor never resumes a search of another project.
func (a *API) projectSearchCursor(ctx context.Context, scope, raw string) (string, func(*string) *string, error) {
	keep := func(next *string) *string { return next }
	access, ok := projectScopeFrom(ctx)
	if _, inner := ctx.Value(allProjectsSearchKey{}).(bool); inner || !ok || a.projectRequests == nil {
		return raw, keep, nil
	}
	bind := func(next *string) *string {
		if next == nil || *next == "" {
			return next
		}
		return ptrOf(pagination.EncodeSearchCursor(projectSearchCursor{
			Version:   projectSearchCursorVersion,
			Scope:     scope,
			Project:   access.Namespace.Name,
			ProjectID: access.Namespace.ID,
			One:       true,
			Cursor:    *next,
		}))
	}
	if raw == "" {
		return "", bind, nil
	}
	cursor, err := decodeProjectSearchCursor(scope, raw)
	if err != nil {
		return "", nil, err
	}
	if !cursor.One {
		return "", nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "this cursor continues a search of every project you can see: send the request without project, or start the search again without cursor",
		}
	}
	if err := cursorProjectMismatch(cursor, access, "a search"); err != nil {
		return "", nil, err
	}
	return cursor.Cursor, bind, nil
}

// cursorProjectMismatch refuses cursor, made in what, unless it names the
// project of access, the same project and not one created again under its
// name.
func cursorProjectMismatch(cursor projectSearchCursor, access namespaceaccess.Access, what string) error {
	switch {
	case !strings.EqualFold(cursor.Project, access.Namespace.Name):
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("this cursor continues %s of project %s: send project=%s, or start again without cursor",
				what, cursor.Project, cursor.Project),
		}
	case cursor.ProjectID != access.Namespace.ID:
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("project %s was created again since this cursor was made: start again without cursor",
				cursor.Project),
		}
	default:
		return nil
	}
}

// searchProjectBatch searches each project of batch at once, from the
// cursor that cursorOf gives for its index in batch, and returns each
// project's page and error at its index.
func searchProjectBatch[T any](
	ctx context.Context,
	a *API,
	batch []namespaceaccess.Access,
	cursorOf func(int) string,
	limit int,
	search projectSearch[T],
) ([]projectSearchPage[T], []error) {
	pages := make([]projectSearchPage[T], len(batch))
	errs := make([]error, len(batch))
	var wg sync.WaitGroup
	for j, access := range batch {
		wg.Go(func() {
			pages[j], errs[j] = searchProject(ctx, a, access, cursorOf(j), limit, search)
		})
	}
	wg.Wait()
	return pages, errs
}

// searchProject searches the project of access. A project being deleted,
// and one that serves no wiki to a wiki search, have no results. Any other
// failure fails the search, naming the project, so a page never leaves out
// a project the caller can see.
func searchProject[T any](
	ctx context.Context,
	a *API,
	access namespaceaccess.Access,
	cursor string,
	limit int,
	search projectSearch[T],
) (projectSearchPage[T], error) {
	p := access.Namespace
	if p.Deleting {
		return projectSearchPage[T]{}, nil
	}
	target, ok := a.projectAPIs(p)
	if !ok {
		return projectSearchPage[T]{}, projectUnserved(p, p.Name)
	}
	ctx = context.WithValue(withProjectScope(ctx, access), allProjectsSearchKey{}, false)
	page, err := search(ctx, target, cursor, limit)
	var apiErr *Error
	switch {
	case err == nil:
		return page, nil
	case errors.Is(err, errWikiStoreNotAvailable):
		return projectSearchPage[T]{}, nil
	case errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusBadRequest:
		return projectSearchPage[T]{}, err
	default:
		logger.Warn(ctx, "Failed to search a project", tag.Name(p.Name), tag.Error(err))
		return projectSearchPage[T]{}, &Error{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       api.ErrorCodeInternalError,
			Message:    fmt.Sprintf("project %s cannot be searched: its DAGs or wiki could not be read (see the server log); retry, or search other projects with project=<name>", p.Name),
		}
	}
}

// bindMatchesCursor returns next, a cursor of more snippets of one search
// result, naming the project of the request while projects are on, so the
// snippets resume only in that project.
func (a *API) bindMatchesCursor(ctx context.Context, scope string, next *string) *string {
	access, ok := projectScopeFrom(ctx)
	if !ok || a.projectRequests == nil || next == nil || *next == "" {
		return next
	}
	return ptrOf(pagination.EncodeSearchCursor(projectSearchCursor{
		Version:   projectSearchCursorVersion,
		Scope:     scope,
		Project:   access.Namespace.Name,
		ProjectID: access.Namespace.ID,
		One:       true,
		Cursor:    *next,
	}))
}

// matchesCursor returns the store's cursor of raw, a cursor that
// bindMatchesCursor made, and refuses one of another project.
func (a *API) matchesCursor(ctx context.Context, scope, raw string) (string, error) {
	access, ok := projectScopeFrom(ctx)
	if !ok || a.projectRequests == nil || raw == "" {
		return raw, nil
	}
	cursor, err := decodeProjectSearchCursor(scope, raw)
	if err != nil {
		return "", err
	}
	if err := cursorProjectMismatch(cursor, access, "the matches of a result"); err != nil {
		return "", err
	}
	return cursor.Cursor, nil
}
