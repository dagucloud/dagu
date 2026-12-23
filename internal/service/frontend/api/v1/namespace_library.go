// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

// checkLibraryStart refuses an explicit start of the library DAG called
// name in the namespace a request addresses, when the namespace has a DAG of
// that name, since the name there addresses the namespace's own DAG, and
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
	scope, _ := namespaceScopeFrom(ctx)
	if dags, ok := a.namespaceDAGs(scope.Namespace); ok {
		// The namespace's lookup falls back to the library, whose files are
		// no namespace DAG.
		own, err := dags.GetMetadata(ctx, name)
		missing := errors.Is(err, os.ErrNotExist) || errors.Is(err, persis.ErrDAGNotFound)
		if err != nil && (!missing || errors.Is(err, persis.ErrDAGBlocked)) {
			// A namespace file of the name that does not load still shadows
			// the library DAG, as the CLI's check holds, one blocked until
			// its workspace label is settled included.
			return &Error{
				HTTPStatus: http.StatusConflict,
				Code:       api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("library DAG %s cannot start in namespace %s until its DAG named %s can be read (%v): "+
					"fix or rename that DAG", name, scope.Namespace.Name, name, err),
			}
		}
		if err == nil && !sameDAGFile(own.Location, dag.Location) && !a.inLibraryDir(own.Location) {
			return &Error{
				HTTPStatus: http.StatusConflict,
				Code:       api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("library DAG %s cannot start in namespace %s, which has a DAG named %s: "+
					"rename one of the two, or start it in a namespace without a DAG of that name",
					name, scope.Namespace.Name, name),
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
			Message: fmt.Sprintf("library DAG %s uses a queue defined in config.yaml, and no scheduler reads a namespace's library queues: "+
				"retry from one step with stepName, which skips the queue, or move the DAG into the namespace to run it through its queue", name),
		}
	}
	if toWorker {
		return errLibraryOnWorker(name)
	}
	return nil
}

// libraryRetryTarget makes spec, the command of a retry of a run of dag in
// the library, name the DAG by its library file, since the retry process
// reads a library DAG's runs only when given its file and the namespace's
// DAG of the name otherwise. The file must still be the library's and
// define the DAG of the run, so the retry reaches that run.
func (a *API) libraryRetryTarget(ctx context.Context, spec *launcher.CmdSpec, dag *ir.DAG) error {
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
	current, err := a.loadLibraryFile(ctx, dag.Location)
	if err != nil {
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("the file %s of library DAG %s no longer loads from the library (%v): "+
				"restore it in the library to retry its runs", dag.Location, dag.Name, err),
		}
	}
	if len(current.BuildErrors) > 0 {
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("the file %s of library DAG %s does not load: %s; fix it to retry its runs",
				dag.Location, dag.Name, strings.Join(extractBuildErrors(current.BuildErrors), "; ")),
		}
	}
	if current.Name != dag.Name {
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeBadRequest,
			Message: fmt.Sprintf("the file %s of library DAG %s now defines DAG %s, so a retry would not reach this run: "+
				"start a new run of %s instead", dag.Location, dag.Name, current.Name, current.Name),
		}
	}
	// The DAG is the command's last argument.
	spec.Args[len(spec.Args)-1] = dag.Location
	return nil
}

// loadLibraryFile loads the library DAG file at path, a file in the
// library once the symbolic links of its directories resolve. A file
// symlink keeps its own name, as a run process names the DAG after it.
func (a *API) loadLibraryFile(ctx context.Context, path string) (*ir.DAG, error) {
	library, err := filepath.EvalSymlinks(a.config.Paths.AltDAGsDir)
	if err != nil {
		return nil, err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(library, filepath.Join(dir, filepath.Base(path)))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("%s is outside the library %s", path, a.config.Paths.AltDAGsDir)
	}
	// A path relative to the library names the file, whatever discovery
	// lists.
	return a.dagRepository.GetDetails(ctx, "./"+filepath.ToSlash(rel), persis.DAGLoadOptions{AllowBuildErrors: true})
}

// checkNamespaceDAGRun refuses a run, started or queued without library, of
// the DAG called name when the namespace's lookup found it in the library:
// a library run is recorded apart, and only a request with library=true
// starts one.
func (a *API) checkNamespaceDAGRun(ctx context.Context, name string, dag *ir.DAG) error {
	if a.namespaceRequests == nil || inLibraryScope(ctx) || a.config.Paths.AltDAGsDir == "" ||
		dag.Location == "" || !a.inLibraryDir(dag.Location) {
		return nil
	}
	namespaceName := namespace.DefaultName
	if scope, ok := namespaceScopeFrom(ctx); ok {
		namespaceName = scope.Namespace.Name
	}
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message: fmt.Sprintf("%s is a library DAG, not a DAG of namespace %s: start it with library=true; library runs cannot be queued",
			name, namespaceName),
	}
}

// inLibraryDir reports whether the file at path is the library's once
// symbolic links resolve: the innermost DAG root that holds it is the
// library, so a DAG directory inside the library keeps its own files.
func (a *API) inLibraryDir(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	paths := a.config.Paths
	owner, depth := "", -1
	for _, root := range []string{paths.AltDAGsDir, paths.DAGsDir, paths.NamespacesDir} {
		if root == "" {
			continue
		}
		dir, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(dir, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if d := len(strings.Split(filepath.Clean(dir), string(filepath.Separator))); d > depth {
			owner, depth = root, d
		}
	}
	return owner != "" && owner == paths.AltDAGsDir
}

// isLibraryDAG reports whether the stored DAG called name is a library DAG
// while namespaces are on.
func (a *API) isLibraryDAG(ctx context.Context, name string) bool {
	if !a.NamespacesEnabled() {
		return false
	}
	path, err := a.dagRepository.Locate(ctx, name)
	return err == nil && path != "" && a.inLibraryDir(path)
}

// requireLibraryWrite requires an admin to change, rename, or delete dag,
// called name, when its file is in the library while namespaces are on, and
// the external policy to allow the change when the external authorization
// hook is on. A library DAG is shared by every namespace, so a role or grant
// in one namespace does not cover it.
func (a *API) requireLibraryWrite(ctx context.Context, name string, dag *ir.DAG) error {
	if !a.NamespacesEnabled() || dag == nil || dag.Location == "" || !a.inLibraryDir(dag.Location) {
		return nil
	}
	if err := a.requireAdmin(ctx); err != nil {
		return &Error{
			HTTPStatus: http.StatusForbidden,
			Code:       api.ErrorCodeForbidden,
			Message: fmt.Sprintf("%s is a library DAG, shared by every namespace: only an admin changes it; "+
				"to change it for this namespace alone, create a DAG of that name in the namespace", name),
		}
	}
	return a.requireExternalLibraryWrite(ctx, name)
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
			"remove workerSelector and targetNodes from the request and the DAG, or move the DAG into the namespace to run it on workers", name),
	}
}

// libraryDAGByLink returns dag, the library DAG listed as name, located at
// the file symlink of that name, when a link lists it. A run
// process names a DAG after the path it is given, so a library run started
// from the link keeps the name the library lists, and its retries, which
// read the run's location, reach it.
func (a *API) libraryDAGByLink(ctx context.Context, name string, dag *ir.DAG) (*ir.DAG, error) {
	// A request may name the DAG by its file name.
	name = fileutil.TrimYAMLFileExtension(name)
	if !inLibraryScope(ctx) || dag.Location == "" ||
		fileutil.TrimYAMLFileExtension(filepath.Base(dag.Location)) == name {
		return dag, nil
	}
	// The walk starts at the library's real directory, since a walk does
	// not enter a root that is a link.
	root, err := filepath.EvalSymlinks(a.config.Paths.AltDAGsDir)
	if err != nil {
		return nil, fmt.Errorf("find the link of library DAG %s: %w", name, err)
	}
	isLink := func(path string) bool {
		info, err := os.Lstat(path) // #nosec G703 -- path is an entry found under the library directory.
		return err == nil && info.Mode()&os.ModeSymlink != 0 && sameDAGFile(path, dag.Location)
	}
	// A name resolves at the top of the library first, then, with
	// recursive discovery, below it outside the directories discovery
	// skips, as the library's lookups do.
	var link string
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			path := filepath.Join(root, entry.Name())
			if fileutil.IsYAMLFile(path) && fileutil.TrimYAMLFileExtension(entry.Name()) == name && isLink(path) {
				link = path
				break
			}
		}
	}
	if link == "" && a.config.DAGDiscovery.Recursive {
		skip := make(map[string]bool, len(a.config.DAGDiscovery.SkipDirs))
		for _, dir := range a.config.DAGDiscovery.SkipDirs {
			skip[filepath.Join(root, dir)] = true
		}
		// A DAG root inside the library holds no library DAG.
		for _, dir := range []string{a.config.Paths.DAGsDir, a.config.Paths.NamespacesDir} {
			if resolved, err := filepath.EvalSymlinks(dir); dir != "" && err == nil {
				skip[resolved] = true
			}
		}
		err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			switch {
			case err != nil:
				return nil
			case entry.IsDir() && path != root && (skip[path] || strings.HasPrefix(entry.Name(), ".")):
				return filepath.SkipDir
			case entry.Type()&os.ModeSymlink == 0 || !fileutil.IsYAMLFile(path) ||
				fileutil.TrimYAMLFileExtension(entry.Name()) != name || !isLink(path):
				return nil
			}
			link = path
			return filepath.SkipAll
		})
		if err != nil {
			return nil, fmt.Errorf("find the link of library DAG %s: %w", name, err)
		}
	}
	if link == "" {
		// The file names the DAG itself, by a name field.
		return dag, nil
	}
	linked := *dag
	linked.Location = link
	return &linked, nil
}

// sameDAGFile reports whether two DAG file paths name one file.
func sameDAGFile(a, b string) bool {
	if a == b {
		return true
	}
	ai, err := os.Stat(a) // #nosec G703 -- callers pass DAG file paths found on disk, not request input.
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}
