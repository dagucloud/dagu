// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/project"
)

// Callers that invoke the handlers of an API directly, such as MCP, address
// projects with these functions. They select the API and the caller's access
// as the REST dispatch does, so the handlers answer such a call as they
// answer the REST request that names the same project.

// ProjectsEnabled reports whether calls address projects.
func (a *API) ProjectsEnabled() bool {
	return a.projectAPIs != nil && a.projectRequests != nil
}

// InProject returns the API that serves the project called name, the
// default project when name is empty, and ctx carrying the caller's access
// to that project, so the handlers called on that API check the caller's
// role there and record the project in audit entries. With library, the API
// serves the library DAGs that run in the project. A project the caller
// cannot see is not found, as one that does not exist. While
// ProjectsEnabled is false, it returns a and ctx, and ignores name and
// library.
func (a *API) InProject(ctx context.Context, name string, library bool) (*API, context.Context, error) {
	if !a.ProjectsEnabled() {
		return a, ctx, nil
	}
	if library && a.config.Paths.AltDAGsDir == "" {
		return nil, ctx, errNoLibrary
	}
	if name == "" {
		name = project.DefaultName
	}
	access, err := a.projectAccessFor(ctx, name)
	if err != nil {
		return nil, ctx, err
	}
	lookup := a.projectAPIs
	if library {
		lookup = a.libraryAPIs
	}
	target, ok := lookup(access.Project)
	if !ok {
		return nil, ctx, projectUnserved(access.Project, name)
	}
	ctx = withAuditProject(withProjectScope(ctx, access), access.Project)
	if library {
		ctx = context.WithValue(ctx, libraryScopeKey{}, true)
	}
	return target, ctx, nil
}

// SearchAllProjects returns ctx marked so that a DAG or wiki search called
// on the API of the default project, with ctx addressing no project, covers
// every project the caller can see, as a REST search that names no project
// does.
func SearchAllProjects(ctx context.Context) context.Context {
	return context.WithValue(ctx, allProjectsSearchKey{}, true)
}

// ExplainMissingDAG returns err, or, when err is the not-found error of the
// DAG called name in the project ctx addresses, an error that also names the
// projects the caller can see that have a DAG of that name.
func (a *API) ExplainMissingDAG(ctx context.Context, name string, err error) error {
	if !a.ProjectsEnabled() {
		return err
	}
	return a.dagNotFoundInProject(ctx, name, err)
}
