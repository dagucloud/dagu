// Copyright (C) 2026 Yota Hamada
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
	"github.com/dagucloud/dagu/v2/internal/service/projectaccess"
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
	Cursor  string `json:"c,omitempty"`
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
			Version: projectSearchCursorVersion,
			Scope:   scope,
			Project: visible[i].Project.Name,
			Cursor:  next,
		})
	}

	var result projectSearchPage[T]
	for first := start; first < len(visible); first += projectSearchBatch {
		last := min(first+projectSearchBatch, len(visible))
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
func resumeProjectSearch(visible []projectaccess.Access, scope, raw string) (int, string, error) {
	if raw == "" {
		return 0, "", nil
	}
	var cursor projectSearchCursor
	if err := pagination.DecodeSearchCursor(raw, &cursor); err != nil {
		return 0, "", invalidSearchCursorError()
	}
	if cursor.Version != projectSearchCursorVersion || cursor.Scope != scope {
		return 0, "", invalidSearchCursorError()
	}
	for i, access := range visible {
		if strings.EqualFold(access.Project.Name, cursor.Project) {
			return i, cursor.Cursor, nil
		}
	}
	// The project is gone or hidden from the caller since the cursor was
	// made.
	return 0, "", invalidSearchCursorError()
}

// searchProjectBatch searches each project of batch at once, from the
// cursor that cursorOf gives for its index in batch, and returns each
// project's page and error at its index.
func searchProjectBatch[T any](
	ctx context.Context,
	a *API,
	batch []projectaccess.Access,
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
	access projectaccess.Access,
	cursor string,
	limit int,
	search projectSearch[T],
) (projectSearchPage[T], error) {
	p := access.Project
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
			Message:    fmt.Sprintf("project %s cannot be searched", p.Name),
		}
	}
}
