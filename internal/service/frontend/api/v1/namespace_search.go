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

// searchesNamespaces holds the IDs of the operations that, while namespaces are
// on, search every namespace the caller can see when the request names none.
var searchesNamespaces = map[string]bool{
	"SearchDAGFeed":      true,
	"SearchWikiPageFeed": true,
}

const (
	// namespaceSearchBatch is how many namespaces a search reads at once.
	namespaceSearchBatch = 4
	// namespaceSearchCursorVersion is the version of namespaceSearchCursor.
	namespaceSearchCursorVersion = 1
)

// A search across namespaces reads each visible namespace's index, a batch at
// a time, and returns the results in namespace order:
//
//	cursor {namespace, its cursor} ──▶ namespaces from that one on
//	  batch of namespaceSearchBatch ──▶ each namespace's page, read at once
//	  pages in order ──▶ results until limit; the cursor of the next
//	                     page names the namespace it resumes in

// namespaceSearchCursor is where a search across namespaces resumes: in the
// namespace called Namespace, at that namespace's own cursor.
type namespaceSearchCursor struct {
	Version   int    `json:"v"`
	Scope     string `json:"s"`
	Namespace string `json:"p"`
	// NamespaceID tells the namespace apart from one created again under its
	// name.
	NamespaceID string `json:"i,omitempty"`
	// One reports a search of the namespace alone, which names it.
	One    bool   `json:"o,omitempty"`
	Cursor string `json:"c,omitempty"`
}

// namespaceSearchPage is one page of search results.
type namespaceSearchPage[T any] struct {
	items   []T
	hasMore bool
	next    string
}

// namespaceSearch searches one namespace's API from cursor for up to limit
// results. ctx addresses the namespace.
type namespaceSearch[T any] func(ctx context.Context, target *API, cursor string, limit int) (namespaceSearchPage[T], error)

// allNamespacesSearchKey marks a REST search that names no namespace while
// namespaces are on. Other callers of the search handlers, such as MCP,
// carry no mark and search the default namespace.
type allNamespacesSearchKey struct{}

// searchesAllNamespaces reports whether a search request reaches every
// namespace the caller can see.
func (a *API) searchesAllNamespaces(ctx context.Context) bool {
	all, _ := ctx.Value(allNamespacesSearchKey{}).(bool)
	return all && a.namespaceRequests != nil
}

// searchNamespaces returns up to limit results of search in the namespaces the
// caller can see, from cursor on. scope names the query and filters, so a
// cursor resumes only the search that made it.
func searchNamespaces[T any](
	ctx context.Context,
	a *API,
	scope, cursor string,
	limit int,
	search namespaceSearch[T],
) (namespaceSearchPage[T], error) {
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return namespaceSearchPage[T]{}, err
	}
	visible, err := a.namespaceRequests.List(ctx, user)
	if err != nil {
		return namespaceSearchPage[T]{}, err
	}
	start, inner, err := resumeNamespaceSearch(visible, scope, cursor)
	if err != nil {
		return namespaceSearchPage[T]{}, err
	}
	cursorOf := func(i int) string {
		if i == start {
			return inner
		}
		return ""
	}
	nextCursor := func(i int, next string) string {
		return pagination.EncodeSearchCursor(namespaceSearchCursor{
			Version:     namespaceSearchCursorVersion,
			Scope:       scope,
			Namespace:   visible[i].Namespace.Name,
			NamespaceID: visible[i].Namespace.ID,
			Cursor:      next,
		})
	}

	var (
		result namespaceSearchPage[T]
		last   int
	)
	for first := start; first < len(visible); first = last {
		if len(result.items) == limit {
			// A full page reads no further namespace: the next page starts
			// at this batch, and may be empty.
			result.hasMore, result.next = true, nextCursor(first, cursorOf(first))
			return result, nil
		}
		// A page resuming inside a namespace reads that namespace alone first,
		// as it often fills the page; the later ones go in batches.
		last = min(first+namespaceSearchBatch, len(visible))
		if first == start && inner != "" {
			last = first + 1
		}
		batchLimit := max(limit-len(result.items), 1)
		pages, errs := searchNamespaceBatch(ctx, a, visible[first:last], func(j int) string { return cursorOf(first + j) }, batchLimit, search)
		for j, page := range pages {
			i := first + j
			room := limit - len(result.items)
			if room == 0 {
				// A full page ends before this namespace. The next page starts
				// in it and reports its failure, if it fails again.
				if len(page.items) > 0 || errs[j] != nil {
					result.hasMore, result.next = true, nextCursor(i, cursorOf(i))
					return result, nil
				}
				continue
			}
			if errs[j] != nil {
				return namespaceSearchPage[T]{}, errs[j]
			}
			var err error
			if len(page.items) > room {
				// Read the namespace again for exactly room results, so
				// that its own cursor resumes after the last one kept.
				page, err = searchNamespace(ctx, a, visible[i], cursorOf(i), room, search)
				if err != nil {
					return namespaceSearchPage[T]{}, err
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

// resumeNamespaceSearch returns the index in visible of the namespace a search
// resumes in, and that namespace's own cursor.
func resumeNamespaceSearch(visible []namespaceaccess.Access, scope, raw string) (int, string, error) {
	if raw == "" {
		return 0, "", nil
	}
	cursor, err := decodeNamespaceSearchCursor(scope, raw)
	if err != nil {
		return 0, "", err
	}
	if cursor.One {
		return 0, "", &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("this cursor continues a search of namespace %s alone: send namespace=%s, or start the search again without cursor",
				cursor.Namespace, cursor.Namespace),
		}
	}
	for i, access := range visible {
		if strings.EqualFold(access.Namespace.Name, cursor.Namespace) && access.Namespace.ID == cursor.NamespaceID {
			return i, cursor.Cursor, nil
		}
	}
	// The namespace is gone or hidden from the caller since the cursor was
	// made.
	return 0, "", &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message: fmt.Sprintf("this cursor continues the search in namespace %s, which is gone or hidden from you: "+
			"start the search again without cursor", cursor.Namespace),
	}
}

// decodeNamespaceSearchCursor decodes raw, a cursor of the search that scope
// names.
func decodeNamespaceSearchCursor(scope, raw string) (namespaceSearchCursor, error) {
	var cursor namespaceSearchCursor
	if err := pagination.DecodeSearchCursor(raw, &cursor); err != nil {
		return namespaceSearchCursor{}, invalidSearchCursorError()
	}
	if cursor.Version != namespaceSearchCursorVersion || cursor.Scope != scope {
		return namespaceSearchCursor{}, invalidSearchCursorError()
	}
	return cursor, nil
}

// namespaceSearchCursor returns the cursor that the store of a one-namespace
// search resumes from, and what turns the store's next cursor into the one
// the response gives. While namespaces are on, a search that names a namespace
// gives cursors that name it too, in the form of a search across namespaces,
// so a cursor never resumes a search of another namespace.
func (a *API) namespaceSearchCursor(ctx context.Context, scope, raw string) (string, func(*string) *string, error) {
	keep := func(next *string) *string { return next }
	access, ok := namespaceScopeFrom(ctx)
	if _, inner := ctx.Value(allNamespacesSearchKey{}).(bool); inner || !ok || a.namespaceRequests == nil {
		return raw, keep, nil
	}
	bind := func(next *string) *string {
		if next == nil || *next == "" {
			return next
		}
		return ptrOf(pagination.EncodeSearchCursor(namespaceSearchCursor{
			Version:     namespaceSearchCursorVersion,
			Scope:       scope,
			Namespace:   access.Namespace.Name,
			NamespaceID: access.Namespace.ID,
			One:         true,
			Cursor:      *next,
		}))
	}
	if raw == "" {
		return "", bind, nil
	}
	cursor, err := decodeNamespaceSearchCursor(scope, raw)
	if err != nil {
		return "", nil, err
	}
	if !cursor.One {
		return "", nil, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    "this cursor continues a search of every namespace you can see: send the request without namespace, or start the search again without cursor",
		}
	}
	if err := cursorNamespaceMismatch(cursor, access, "a search"); err != nil {
		return "", nil, err
	}
	return cursor.Cursor, bind, nil
}

// cursorNamespaceMismatch refuses cursor, made in what, unless it names the
// namespace of access, the same namespace and not one created again under its
// name.
func cursorNamespaceMismatch(cursor namespaceSearchCursor, access namespaceaccess.Access, what string) error {
	switch {
	case !strings.EqualFold(cursor.Namespace, access.Namespace.Name):
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("this cursor continues %s of namespace %s: send namespace=%s, or start again without cursor",
				what, cursor.Namespace, cursor.Namespace),
		}
	case cursor.NamespaceID != access.Namespace.ID:
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("namespace %s was created again since this cursor was made: start again without cursor",
				cursor.Namespace),
		}
	default:
		return nil
	}
}

// searchNamespaceBatch searches each namespace of batch at once, from the
// cursor that cursorOf gives for its index in batch, and returns each
// namespace's page and error at its index.
func searchNamespaceBatch[T any](
	ctx context.Context,
	a *API,
	batch []namespaceaccess.Access,
	cursorOf func(int) string,
	limit int,
	search namespaceSearch[T],
) ([]namespaceSearchPage[T], []error) {
	pages := make([]namespaceSearchPage[T], len(batch))
	errs := make([]error, len(batch))
	var wg sync.WaitGroup
	for j, access := range batch {
		wg.Go(func() {
			pages[j], errs[j] = searchNamespace(ctx, a, access, cursorOf(j), limit, search)
		})
	}
	wg.Wait()
	return pages, errs
}

// searchNamespace searches the namespace of access. A namespace being deleted,
// and one that serves no wiki to a wiki search, have no results. Any other
// failure fails the search, naming the namespace, so a page never leaves out
// a namespace the caller can see.
func searchNamespace[T any](
	ctx context.Context,
	a *API,
	access namespaceaccess.Access,
	cursor string,
	limit int,
	search namespaceSearch[T],
) (namespaceSearchPage[T], error) {
	p := access.Namespace
	if p.Deleting {
		return namespaceSearchPage[T]{}, nil
	}
	target, ok := a.namespaceAPIs(p)
	if !ok {
		return namespaceSearchPage[T]{}, namespaceUnserved(p, p.Name)
	}
	ctx = context.WithValue(withNamespaceScope(ctx, access), allNamespacesSearchKey{}, false)
	page, err := search(ctx, target, cursor, limit)
	var apiErr *Error
	switch {
	case err == nil:
		return page, nil
	case errors.Is(err, errWikiStoreNotAvailable):
		return namespaceSearchPage[T]{}, nil
	case errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusBadRequest:
		return namespaceSearchPage[T]{}, err
	default:
		logger.Warn(ctx, "Failed to search a namespace", tag.Name(p.Name), tag.Error(err))
		return namespaceSearchPage[T]{}, &Error{
			HTTPStatus: http.StatusServiceUnavailable,
			Code:       api.ErrorCodeInternalError,
			Message:    fmt.Sprintf("namespace %s cannot be searched: its DAGs or wiki could not be read (see the server log); retry, or search other namespaces with namespace=<name>", p.Name),
		}
	}
}

// bindMatchesCursor returns next, a cursor of more snippets of one search
// result, naming the namespace of the request while namespaces are on, so the
// snippets resume only in that namespace.
func (a *API) bindMatchesCursor(ctx context.Context, scope string, next *string) *string {
	access, ok := namespaceScopeFrom(ctx)
	if !ok || a.namespaceRequests == nil || next == nil || *next == "" {
		return next
	}
	return ptrOf(pagination.EncodeSearchCursor(namespaceSearchCursor{
		Version:     namespaceSearchCursorVersion,
		Scope:       scope,
		Namespace:   access.Namespace.Name,
		NamespaceID: access.Namespace.ID,
		One:         true,
		Cursor:      *next,
	}))
}

// matchesCursor returns the store's cursor of raw, a cursor that
// bindMatchesCursor made, and refuses one of another namespace.
func (a *API) matchesCursor(ctx context.Context, scope, raw string) (string, error) {
	access, ok := namespaceScopeFrom(ctx)
	if !ok || a.namespaceRequests == nil || raw == "" {
		return raw, nil
	}
	cursor, err := decodeNamespaceSearchCursor(scope, raw)
	if err != nil {
		return "", err
	}
	if err := cursorNamespaceMismatch(cursor, access, "the matches of a result"); err != nil {
		return "", err
	}
	return cursor.Cursor, nil
}
