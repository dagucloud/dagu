// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"os"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// checkLibraryStart refuses an explicit start of the library DAG called
// name in the project a request addresses, when the project has a DAG of
// that name, since the name there addresses the project's own DAG, and
// when the run would leave this server. It passes every request outside
// the library.
func (a *API) checkLibraryStart(ctx context.Context, name string, dag *ir.DAG, targetNodes []string) error {
	if !inLibraryScope(ctx) {
		return nil
	}
	scope, _ := projectScopeFrom(ctx)
	if dags, ok := a.projectDAGs(scope.Project); ok {
		own, err := dags.GetMetadata(ctx, name)
		if err == nil && !sameDAGFile(own.Location, dag.Location) {
			return &Error{
				HTTPStatus: http.StatusConflict,
				Code:       api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("library DAG %s cannot start in project %s, which has a DAG named %s: "+
					"rename one of the two, or start it in a project without a DAG of that name",
					name, scope.Project.Name, name),
			}
		}
	}
	worker, err := a.boundWorker(ctx, dag, targetNodes, "", false)
	if err != nil {
		return err
	}
	if worker != "" || dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode) {
		return errLibraryOnWorker(name)
	}
	return nil
}

// checkLibraryRetry refuses a retry of a run of the library DAG called name
// that would leave this server: through a queue, or on a worker.
func (a *API) checkLibraryRetry(ctx context.Context, name string, queued, toWorker bool) error {
	if !inLibraryScope(ctx) {
		return nil
	}
	if queued {
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("library DAG %s uses a queue defined in config.yaml, and no scheduler reads a project's library queues: "+
				"retry one step with stepName, or move the DAG into the project to retry it through its queue", name),
		}
	}
	if toWorker {
		return errLibraryOnWorker(name)
	}
	return nil
}

// errLibraryOnWorker refuses a run of the library DAG called name on a
// worker.
func errLibraryOnWorker(name string) *Error {
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message: fmt.Sprintf("library DAG %s would run on a worker, and library runs run only on this server: "+
			"remove workerSelector and targetNodes from the request and the DAG, or move the DAG into the project to run it on workers", name),
	}
}

// sameDAGFile reports whether two DAG file paths name one file.
func sameDAGFile(a, b string) bool {
	if a == b {
		return true
	}
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}
