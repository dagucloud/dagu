// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// Callers that invoke the handlers of an API directly, such as MCP, address
// namespaces with these functions. They select the API and the caller's access
// as the REST dispatch does, so the handlers answer such a call as they
// answer the REST request that names the same namespace.

// NamespacesEnabled reports whether calls address namespaces.
func (a *API) NamespacesEnabled() bool {
	return a.namespaceAPIs != nil && a.namespaceRequests != nil
}

// InNamespace returns the API that serves the namespace called name, the
// default namespace when name is empty, and ctx carrying the caller's access
// to that namespace, so the handlers called on that API check the caller's
// role there and record the namespace in audit entries. With library, the API
// serves the library DAGs that run in the namespace. A namespace the caller
// cannot see is not found, as one that does not exist. While
// NamespacesEnabled is false, it returns a and ctx, and ignores name and
// library.
func (a *API) InNamespace(ctx context.Context, name string, library bool) (*API, context.Context, error) {
	if !a.NamespacesEnabled() {
		return a, ctx, nil
	}
	if library && a.config.Paths.AltDAGsDir == "" {
		return nil, ctx, errNoLibrary
	}
	if name == "" {
		name = namespace.DefaultName
	}
	access, err := a.namespaceAccessFor(ctx, name)
	if err != nil {
		return nil, ctx, err
	}
	lookup := a.namespaceAPIs
	if library {
		lookup = a.libraryAPIs
	}
	target, ok := lookup(access.Namespace)
	if !ok {
		return nil, ctx, namespaceUnserved(access.Namespace, name)
	}
	ctx = withAuditNamespace(withNamespaceScope(ctx, access), access.Namespace)
	if library {
		ctx = context.WithValue(ctx, libraryScopeKey{}, true)
	}
	return target, ctx, nil
}

// SearchAllNamespaces returns ctx marked so that a DAG or wiki search called
// on the API of the default namespace, with ctx addressing no namespace, covers
// every namespace the caller can see, as a REST search that names no namespace
// does.
func SearchAllNamespaces(ctx context.Context) context.Context {
	return context.WithValue(ctx, allNamespacesSearchKey{}, true)
}

// ExplainMissingDAG returns err, or, when err is the not-found error of the
// DAG called name in the namespace ctx addresses, an error that also names the
// namespaces the caller can see that have a DAG of that name.
func (a *API) ExplainMissingDAG(ctx context.Context, name string, err error) error {
	if !a.NamespacesEnabled() {
		return err
	}
	return a.dagNotFoundInNamespace(ctx, name, err)
}
