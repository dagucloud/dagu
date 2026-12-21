// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/textsearch"
	"github.com/dagucloud/dagu/v2/internal/wiki"
)

const (
	searchDefaultLimit        = 20
	searchDefaultMatchLimit   = 5
	searchMaxLimit            = 50
	searchPreviewMatchesLimit = 1
)

func validateSearchQuery(query string) (string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", &Error{
			Code:       api.ErrorCodeBadRequest,
			Message:    "query parameter 'q' is required",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	return query, nil
}

func normalizeSearchLimit(limit int, defaultValue int) int {
	if limit <= 0 {
		limit = defaultValue
	}
	if limit > searchMaxLimit {
		limit = searchMaxLimit
	}
	return limit
}

func invalidSearchCursorError() error {
	return &Error{
		Code:       api.ErrorCodeBadRequest,
		Message:    "invalid search cursor: pass the nextCursor of the previous page of the same search, or start the search again without cursor",
		HTTPStatus: http.StatusBadRequest,
	}
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return ptrOf(value)
}

func scopedDAGSearchLabels(labelsParam *string) ([]string, error) {
	return parseCommaSeparatedLabels(labelsParam)
}

func toSearchMatchItems(matches []*textsearch.Match) []api.SearchMatchItem {
	items := make([]api.SearchMatchItem, 0, len(matches))
	for _, match := range matches {
		items = append(items, api.SearchMatchItem{
			Line:       match.Line,
			LineNumber: match.LineNumber,
			StartLine:  match.StartLine,
		})
	}
	return items
}

func mapCursorItems[TIn any, TOut any](result *pagination.CursorResult[TIn], mapItem func(TIn) TOut) ([]TOut, bool, *string) {
	items := make([]TOut, 0, len(result.Items))
	for _, item := range result.Items {
		items = append(items, mapItem(item))
	}
	return items, result.HasMore, optionalString(result.NextCursor)
}

func toDAGSearchPageItem(item persis.DAGSearchResult) api.DAGSearchPageItem {
	name := item.Name
	if name == "" {
		// File-backed DAG search uses the DAG file name as its display label.
		name = item.FileName
	}
	return api.DAGSearchPageItem{
		FileName:          item.FileName,
		Name:              name,
		Workspace:         optionalString(item.Workspace),
		HasMoreMatches:    item.HasMoreMatches,
		NextMatchesCursor: optionalString(item.NextMatchesCursor),
		Matches:           toSearchMatchItems(item.Matches),
	}
}

func toDAGSearchFeedResponse(result *pagination.CursorResult[persis.DAGSearchResult]) api.DAGSearchFeedResponse {
	items, hasMore, nextCursor := mapCursorItems(result, toDAGSearchPageItem)
	return api.DAGSearchFeedResponse{
		Results:    items,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	}
}

func toWikiPageSearchPageItem(
	item wiki.PageSearchResult,
	workspaceName string,
	visibility wikiWorkspaceVisibility,
) api.WikiPageSearchPageItem {
	result := api.WikiPageSearchPageItem{
		Id:                item.ID,
		Title:             item.Title,
		Description:       item.Description,
		Tags:              wikiPageTagsValue(item.Tags),
		Workspace:         wikiWorkspaceValue(workspaceName, item.ID, visibility, false),
		HasMoreMatches:    item.HasMoreMatches,
		NextMatchesCursor: optionalString(item.NextMatchesCursor),
		Matches:           toSearchMatchItems(item.Matches),
	}
	if !item.ModTime.IsZero() {
		result.ModifiedAt = ptrOf(item.ModTime)
	}
	return result
}

func toWikiPageSearchFeedResponse(
	result *pagination.CursorResult[wiki.PageSearchResult],
	workspaceName string,
	visibility wikiWorkspaceVisibility,
) api.WikiPageSearchFeedResponse {
	items, hasMore, nextCursor := mapCursorItems(result, func(item wiki.PageSearchResult) api.WikiPageSearchPageItem {
		return toWikiPageSearchPageItem(item, workspaceName, visibility)
	})
	return api.WikiPageSearchFeedResponse{
		Results:    items,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	}
}

func toSearchMatchesResponse(result *pagination.CursorResult[*textsearch.Match]) api.SearchMatchesResponse {
	return api.SearchMatchesResponse{
		Matches:    toSearchMatchItems(result.Items),
		HasMore:    result.HasMore,
		NextCursor: optionalString(result.NextCursor),
	}
}

// SearchDAGFeed returns cursor-based DAG search results for the global search page.
func (a *API) SearchDAGFeed(ctx context.Context, request api.SearchDAGFeedRequestObject) (api.SearchDAGFeedResponseObject, error) {
	query, err := validateSearchQuery(request.Params.Q)
	if err != nil {
		return nil, err
	}
	labels, err := scopedDAGSearchLabels(request.Params.Labels)
	if err != nil {
		return nil, err
	}
	if a.searchesAllNamespaces(ctx) {
		return a.searchDAGFeedInNamespaces(ctx, request, query)
	}
	workspaceFilter, err := a.workspaceFilterForParams(ctx, request.Params.Workspace)
	if err != nil {
		return nil, err
	}
	cursor, bind, err := a.namespaceSearchCursor(ctx, dagSearchScope(ctx, request.Params, query), valueOf(request.Params.Cursor))
	if err != nil {
		return nil, err
	}

	result, errs, err := a.dagRepository.SearchCursor(ctx, persis.DAGSearchOptions{
		Cursor:          cursor,
		Limit:           normalizeSearchLimit(valueOf(request.Params.Limit), searchDefaultLimit),
		Query:           query,
		MatchLimit:      searchPreviewMatchesLimit,
		Labels:          labels,
		WorkspaceFilter: workspaceFilter,
	})
	if err != nil {
		if errors.Is(err, pagination.ErrInvalidCursor) {
			return nil, invalidSearchCursorError()
		}
		logger.Error(ctx, "Failed to search DAGs", tag.Error(err))
		return nil, internalError(err)
	}
	for _, searchErr := range errs {
		logger.Warn(ctx, "Skipped DAG while searching", tag.Reason(searchErr))
	}

	response := toDAGSearchFeedResponse(result)
	response.NextCursor = bind(response.NextCursor)
	if scope, ok := namespaceScopeFrom(ctx); ok {
		for i := range response.Results {
			item := &response.Results[i]
			item.NextMatchesCursor = a.bindMatchesCursor(ctx,
				dagMatchesScope(ctx, item.FileName, query, valueOf(request.Params.Labels)), item.NextMatchesCursor)
			response.Results[i].Namespace = ptrOf(scope.Namespace.Name)
			if inLibraryScope(ctx) {
				response.Results[i].Library = ptrOf(true)
			}
		}
	}
	return api.SearchDAGFeed200JSONResponse(response), nil
}

// searchDAGFeedInNamespaces searches the DAGs of every namespace the caller
// can see.
func (a *API) searchDAGFeedInNamespaces(ctx context.Context, request api.SearchDAGFeedRequestObject, query string) (api.SearchDAGFeedResponseObject, error) {
	page, err := searchNamespaces(ctx, a,
		dagSearchScope(ctx, request.Params, query),
		valueOf(request.Params.Cursor),
		normalizeSearchLimit(valueOf(request.Params.Limit), searchDefaultLimit),
		func(ctx context.Context, target *API, cursor string, limit int) (namespaceSearchPage[api.DAGSearchPageItem], error) {
			inner := request
			inner.Params.Cursor, inner.Params.Limit = optionalString(cursor), &limit
			response, err := target.SearchDAGFeed(ctx, inner)
			if err != nil {
				return namespaceSearchPage[api.DAGSearchPageItem]{}, err
			}
			body, ok := response.(api.SearchDAGFeed200JSONResponse)
			if !ok {
				return namespaceSearchPage[api.DAGSearchPageItem]{}, fmt.Errorf("unexpected search response %T", response)
			}
			return namespaceSearchPage[api.DAGSearchPageItem]{items: body.Results, hasMore: body.HasMore, next: valueOf(body.NextCursor)}, nil
		})
	if err != nil {
		return nil, err
	}
	return api.SearchDAGFeed200JSONResponse{
		Results:    append([]api.DAGSearchPageItem{}, page.items...),
		HasMore:    page.hasMore,
		NextCursor: optionalString(page.next),
	}, nil
}

// SearchWikiPageFeed returns cursor-based Wiki page search results for the global search page.
func (a *API) SearchWikiPageFeed(ctx context.Context, request api.SearchWikiPageFeedRequestObject) (api.SearchWikiPageFeedResponseObject, error) {
	if err := a.requireWikiManagement(); err != nil {
		return nil, err
	}
	query, err := validateSearchQuery(request.Params.Q)
	if err != nil {
		return nil, err
	}
	if a.searchesAllNamespaces(ctx) {
		return a.searchWikiPageFeedInNamespaces(ctx, request, query)
	}
	a.workspaceWikiMu.RLock()
	defer a.workspaceWikiMu.RUnlock()

	workspaceName, visibility, err := a.wikiReadScopeForParams(ctx, request.Params.Workspace)
	if err != nil {
		return nil, err
	}
	filterPrefix := string(valueOf(request.Params.Prefix))
	if filterPrefix != "" {
		if err := validateWikiPagePath(filterPrefix); err != nil {
			return nil, err
		}
	}

	cursor, bind, err := a.namespaceSearchCursor(ctx, wikiSearchScope(request.Params, query), valueOf(request.Params.Cursor))
	if err != nil {
		return nil, err
	}

	result, err := a.wikiStore.SearchCursor(ctx, wiki.SearchPagesOptions{
		Cursor:           cursor,
		Limit:            normalizeSearchLimit(valueOf(request.Params.Limit), searchDefaultLimit),
		Query:            query,
		MatchLimit:       searchPreviewMatchesLimit,
		PathPrefix:       workspaceName,
		FilterPrefix:     filterPrefix,
		Tags:             valueOf(request.Params.Tags),
		ExcludePathRoots: visibility.excludedPathRoots(),
	})
	if err != nil {
		if errors.Is(err, pagination.ErrInvalidCursor) {
			return nil, invalidSearchCursorError()
		}
		logger.Error(ctx, "Failed to search Wiki pages", tag.Error(err))
		return nil, internalError(err)
	}
	if workspaceName == "" && !visibility.all {
		items := result.Items[:0]
		for _, item := range result.Items {
			if visibility.visible(item.ID) {
				items = append(items, item)
			}
		}
		result.Items = items
	}

	response := toWikiPageSearchFeedResponse(result, workspaceName, visibility)
	response.NextCursor = bind(response.NextCursor)
	if scope, ok := namespaceScopeFrom(ctx); ok {
		for i := range response.Results {
			response.Results[i].NextMatchesCursor = a.bindMatchesCursor(ctx, wikiMatchesScope(query), response.Results[i].NextMatchesCursor)
			response.Results[i].Namespace = ptrOf(scope.Namespace.Name)
		}
	}
	return api.SearchWikiPageFeed200JSONResponse(response), nil
}

// searchWikiPageFeedInNamespaces searches the Wiki pages of every namespace the
// caller can see.
func (a *API) searchWikiPageFeedInNamespaces(ctx context.Context, request api.SearchWikiPageFeedRequestObject, query string) (api.SearchWikiPageFeedResponseObject, error) {
	page, err := searchNamespaces(ctx, a,
		wikiSearchScope(request.Params, query),
		valueOf(request.Params.Cursor),
		normalizeSearchLimit(valueOf(request.Params.Limit), searchDefaultLimit),
		func(ctx context.Context, target *API, cursor string, limit int) (namespaceSearchPage[api.WikiPageSearchPageItem], error) {
			inner := request
			inner.Params.Cursor, inner.Params.Limit = optionalString(cursor), &limit
			response, err := target.SearchWikiPageFeed(ctx, inner)
			if err != nil {
				return namespaceSearchPage[api.WikiPageSearchPageItem]{}, err
			}
			body, ok := response.(api.SearchWikiPageFeed200JSONResponse)
			if !ok {
				return namespaceSearchPage[api.WikiPageSearchPageItem]{}, fmt.Errorf("unexpected search response %T", response)
			}
			return namespaceSearchPage[api.WikiPageSearchPageItem]{items: body.Results, hasMore: body.HasMore, next: valueOf(body.NextCursor)}, nil
		})
	if err != nil {
		return nil, err
	}
	return api.SearchWikiPageFeed200JSONResponse{
		Results:    append([]api.WikiPageSearchPageItem{}, page.items...),
		HasMore:    page.hasMore,
		NextCursor: optionalString(page.next),
	}, nil
}

// dagSearchScope names a DAG search by its query and filters, and by
// whether it searches the library, so a cursor resumes only the search
// that made it.
func dagSearchScope(ctx context.Context, params api.SearchDAGFeedParams, query string) string {
	kind := "dag"
	if inLibraryScope(ctx) {
		kind = "library"
	}
	return strings.Join([]string{kind, query, valueOf(params.Labels), string(valueOf(params.Workspace))}, "\x00")
}

// wikiSearchScope names a Wiki page search by its query and filters.
func wikiSearchScope(params api.SearchWikiPageFeedParams, query string) string {
	scope := []string{"wiki", query, string(valueOf(params.Workspace)), string(valueOf(params.Prefix))}
	return strings.Join(append(scope, valueOf(params.Tags)...), "\x00")
}

// dagMatchesScope names the snippets of one DAG result, so a cursor of
// them resumes only those.
func dagMatchesScope(ctx context.Context, fileName, query, labels string) string {
	kind := "dag-matches"
	if inLibraryScope(ctx) {
		kind = "library-matches"
	}
	return strings.Join([]string{kind, fileName, query, labels}, "\x00")
}

// wikiMatchesScope names the snippets of a Wiki page result.
func wikiMatchesScope(query string) string {
	return "wiki-matches\x00" + query
}

// SearchDagMatches returns cursor-based snippets for one DAG result.
func (a *API) SearchDagMatches(ctx context.Context, request api.SearchDagMatchesRequestObject) (api.SearchDagMatchesResponseObject, error) {
	query, err := validateSearchQuery(request.Params.Q)
	if err != nil {
		return nil, err
	}
	labels, err := scopedDAGSearchLabels(request.Params.Labels)
	if err != nil {
		return nil, err
	}
	workspaceFilter, err := a.workspaceFilterForParams(ctx, request.Params.Workspace)
	if err != nil {
		return nil, err
	}
	scope := dagMatchesScope(ctx, request.FileName, query, valueOf(request.Params.Labels))
	cursor, err := a.matchesCursor(ctx, scope, valueOf(request.Params.Cursor))
	if err != nil {
		return nil, err
	}

	result, err := a.dagRepository.SearchMatches(ctx, request.FileName, persis.DAGMatchSearchOptions{
		Cursor:          cursor,
		Limit:           normalizeSearchLimit(valueOf(request.Params.Limit), searchDefaultMatchLimit),
		Query:           query,
		Labels:          labels,
		WorkspaceFilter: workspaceFilter,
	})
	if err != nil {
		switch {
		case errors.Is(err, persis.ErrDAGNotFound):
			return nil, &Error{
				Code:       api.ErrorCodeNotFound,
				Message:    "DAG not found",
				HTTPStatus: http.StatusNotFound,
			}
		case errors.Is(err, pagination.ErrInvalidCursor):
			return nil, invalidSearchCursorError()
		default:
			logger.Error(ctx, "Failed to search DAG matches", tag.Name(request.FileName), tag.Error(err))
			return nil, internalError(err)
		}
	}

	response := toSearchMatchesResponse(result)
	response.NextCursor = a.bindMatchesCursor(ctx, scope, response.NextCursor)
	return api.SearchDagMatches200JSONResponse(response), nil
}

// SearchWikiPageMatches returns cursor-based snippets for one Wiki page result.
func (a *API) SearchWikiPageMatches(ctx context.Context, request api.SearchWikiPageMatchesRequestObject) (api.SearchWikiPageMatchesResponseObject, error) {
	if err := a.requireWikiManagement(); err != nil {
		return nil, err
	}
	a.workspaceWikiMu.RLock()
	defer a.workspaceWikiMu.RUnlock()
	if err := validateWikiPagePath(request.Params.Path); err != nil {
		return nil, err
	}
	workspaceName, visibility, err := a.wikiPointReadScopeForParams(ctx, request.Params.Workspace)
	if err != nil {
		return nil, err
	}
	if workspaceName == "" && !visibility.all {
		if !visibility.visible(request.Params.Path) {
			return nil, errWikiPageNotFound
		}
	}

	query, err := validateSearchQuery(request.Params.Q)
	if err != nil {
		return nil, err
	}

	scope := wikiMatchesScope(query)
	cursor, err := a.matchesCursor(ctx, scope, valueOf(request.Params.Cursor))
	if err != nil {
		return nil, err
	}
	matchOpts := wiki.SearchPageMatchesOptions{
		Cursor:     cursor,
		Limit:      normalizeSearchLimit(valueOf(request.Params.Limit), searchDefaultMatchLimit),
		Query:      query,
		PathPrefix: workspaceName,
	}
	result, err := a.wikiStore.SearchMatches(ctx, request.Params.Path, matchOpts)
	if err != nil && errors.Is(err, pagination.ErrInvalidCursor) && workspaceName != "" && cursor != "" {
		// Aggregate-search cursors encode an empty path prefix. Replaying the
		// workspace-qualified ID preserves the authorized Wiki page scope.
		aggregatePath, scopeErr := scopedWikiPagePath(workspaceName, request.Params.Path)
		if scopeErr == nil {
			aggregateOpts := matchOpts
			aggregateOpts.PathPrefix = ""
			if aggregateResult, aggregateErr := a.wikiStore.SearchMatches(ctx, aggregatePath, aggregateOpts); aggregateErr == nil {
				response := toSearchMatchesResponse(aggregateResult)
				response.NextCursor = a.bindMatchesCursor(ctx, scope, response.NextCursor)
				return api.SearchWikiPageMatches200JSONResponse(response), nil
			}
		}
	}
	if err != nil {
		switch {
		case errors.Is(err, wiki.ErrPageNotFound):
			return nil, errWikiPageNotFound
		case errors.Is(err, pagination.ErrInvalidCursor):
			return nil, invalidSearchCursorError()
		default:
			logger.Error(ctx, "Failed to search page matches", tag.Name(request.Params.Path), tag.Error(err))
			return nil, internalError(err)
		}
	}

	response := toSearchMatchesResponse(result)
	response.NextCursor = a.bindMatchesCursor(ctx, scope, response.NextCursor)
	return api.SearchWikiPageMatches200JSONResponse(response), nil
}
