// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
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
	if dag.Location != "" {
		// The run takes its name from the file, as the CLI's check does.
		name = fileutil.TrimYAMLFileExtension(filepath.Base(dag.Location))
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
				"retry from one step with stepName, which skips the queue, or move the DAG into the project to run it through its queue", name),
		}
	}
	if toWorker {
		return errLibraryOnWorker(name)
	}
	return nil
}

// libraryRetryTarget makes spec, the command of a retry of a run of dag in
// the library, name the DAG by its library file, since the retry process
// reads a library DAG's runs only when given its file and the project's
// DAG of the name otherwise.
func libraryRetryTarget(ctx context.Context, spec *launcher.CmdSpec, dag *ir.DAG) error {
	if !inLibraryScope(ctx) {
		return nil
	}
	if dag.Location == "" || !fileutil.FileExists(dag.Location) {
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("the library file of DAG %s is gone: restore %s in the library to retry its runs",
				dag.Name, dag.Location),
		}
	}
	// The DAG is the command's last argument.
	spec.Args[len(spec.Args)-1] = dag.Location
	return nil
}

// errLibraryRename refuses a start of the library DAG called name under
// another name: a library run is retried from its file, which names it.
func errLibraryRename(name string) *Error {
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message: fmt.Sprintf("dagName cannot rename a run of library DAG %s, since a library run keeps the name its file gives it: "+
			"start it without dagName", name),
	}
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

// libraryDAGByFile returns dag, a library DAG, as its file loads by path.
// A library DAG reached through a file symlink is named after the link,
// while a library run, started or retried, loads the file the link names
// and takes its name from it; the API addresses the run by that name.
func (a *API) libraryDAGByFile(ctx context.Context, dag *ir.DAG) (*ir.DAG, error) {
	if !inLibraryScope(ctx) || dag.Location == "" ||
		fileutil.TrimYAMLFileExtension(filepath.Base(dag.Location)) == dag.Name {
		return dag, nil
	}
	name := fileutil.TrimYAMLFileExtension(filepath.Base(dag.Location))
	byFile, err := a.dagRepository.GetDetails(ctx, name, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err != nil || !sameDAGFile(byFile.Location, dag.Location) {
		return nil, &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("library DAG %s links to %s, which the library does not list as DAG %s: "+
				"start the DAG by the name of the file it links to", dag.Name, dag.Location, name),
		}
	}
	return byFile, nil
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
