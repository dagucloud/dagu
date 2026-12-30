// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator/subflow"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// errLibraryEnqueue refuses to queue a library DAG's run: no scheduler
// reads a namespace's library queues, so the run would never start.
var errLibraryEnqueue = errors.New("library DAGs cannot be queued; no scheduler reads a namespace's library queues")

// inLibraryOf returns c, or a copy of c that records runs in its namespace's
// library stores when the DAG file that args name is a library DAG. A
// sub-DAG run stays in the stores of its root's run, and a DAG's name for a
// RemoteNamespace finds no file (see remoteDAGArg).
func (c *Context) inLibraryOf(args []string) (*Context, error) {
	if c.namespaceStores == nil || len(args) == 0 ||
		!takesDAGFile(commandFamilyName(c.Command)) || c.isSubDAGRunCommand() ||
		(c.remote != nil && !fileutil.IsYAMLFile(args[0])) {
		return c, nil
	}
	path, err := spec.ResolveDAGFile(args[0], c.namespacePaths().DAGsDir)
	if err != nil || !fileutil.FileExists(path) {
		return c, nil
	}
	return c.inScopeOf(path)
}

// inScopeOf returns c, or a copy of c that records runs in the stores that
// record a run of the DAG file at path: its namespace's library stores or
// its own.
func (c *Context) inScopeOf(path string) (*Context, error) {
	stores, err := c.namespaceStores.RunStores(c, path)
	if err != nil || stores == c.namespaceStores {
		return c, err
	}
	managerOpts, err := namespaceManagerOptions(c.Config, c.namespace)
	if err != nil {
		return nil, err
	}
	if stores.InLibrary() {
		managerOpts = append(managerOpts, runtime.WithManagerLibrary())
	}
	persistence := c.desktopCoordinator.persistence(newPersistence(c.serverStores, stores))
	clone := *c
	clone.namespaceStores = stores
	clone.Persistence = persistence
	clone.DAGRunMgr = runtime.NewManager(persistence.DAGRunRepository, persistence.ProcRepository, c.Config, managerOpts...)
	return &clone, nil
}

// isSubDAGRunCommand reports whether the command runs a sub-DAG run, which
// its caller resolved.
func (c *Context) isSubDAGRunCommand() bool {
	parent, err := c.Command.Flags().GetString("parent")
	return err == nil && parent != ""
}

// inLibrary reports whether the command records runs in a library's stores.
func (c *Context) inLibrary() bool {
	return c.namespaceStores != nil && c.namespaceStores.InLibrary()
}

// libraryDAGFile reports whether the DAG file at path is a library DAG of
// the addressed namespace.
func (c *Context) libraryDAGFile(path string) (bool, error) {
	if c.namespaceStores == nil {
		return false, nil
	}
	stores, err := c.namespaceStores.RunStores(c, path)
	if err != nil {
		return false, err
	}
	return stores.InLibrary(), nil
}

// libraryDAGArg reports whether arg, the name of a DAG or the path of its
// file, names a library DAG of the addressed namespace. It refuses the file
// of another namespace's DAG.
func (c *Context) libraryDAGArg(arg string) (bool, error) {
	if c.remote != nil {
		return c.remoteDAGArg(arg)
	}
	path, err := spec.ResolveDAGFile(arg, c.namespacePaths().DAGsDir)
	if err != nil || !fileutil.FileExists(path) {
		return false, nil
	}
	if err := c.checkDAGOwner(arg, path); err != nil {
		return false, err
	}
	return c.libraryDAGFile(path)
}

// remoteDAGArg is libraryDAGArg for a RemoteNamespace, whose own DAGs have no
// file on this host: arg is a DAG's name, which it means as it is, or the
// path of a library DAG's file. The path of any other file is refused, so
// that no file of this host stands in for that namespace's DAG.
func (c *Context) remoteDAGArg(arg string) (bool, error) {
	if !fileutil.IsYAMLFile(arg) {
		return false, nil
	}
	path, err := spec.ResolveDAGFile(arg, c.namespacePaths().DAGsDir)
	if err == nil && fileutil.FileExists(path) {
		if library, err := c.libraryDAGFile(path); err != nil || library {
			return library, err
		}
	}
	return false, fmt.Errorf("%s is not the file of a library DAG; namespace %s keeps no DAG files on this host, so give the DAG's name",
		arg, cmp.Or(c.remote.Name, c.remote.ID))
}

// dispatchNamespace returns the scope in which the coordinator records the
// runs the command sends to workers: those of the addressed namespace's own
// DAGs, or of its library DAGs.
func (c *Context) dispatchNamespace() dispatch.NamespaceScope {
	scope := dispatch.NamespaceScope{Library: c.inLibrary()}
	if !strings.EqualFold(c.namespace.Name, namespace.DefaultName) {
		scope.ID = c.namespace.ID
	}
	return scope
}

// subDAGScope returns how a child run finds its scope from its DAG's file,
// or nil when the command opened no namespace's stores.
func (c *Context) subDAGScope() func(ctx context.Context, path string) (subflow.DAGScope, error) {
	if c.namespaceStores == nil {
		return nil
	}
	return c.dagScope
}

// dagScope returns the state store and the recordings directory of the DAG
// file at path in a run whose root the command's stores record.
func (c *Context) dagScope(ctx context.Context, path string) (subflow.DAGScope, error) {
	state, library, err := c.namespaceStores.StateStoreFor(ctx, path)
	if err != nil {
		return subflow.DAGScope{}, err
	}
	dir, err := c.recordingsDir(library)
	return subflow.DAGScope{StateStore: state, RecordingsDir: dir}, err
}

// runScope returns the state store and the recordings directory of a run of
// dag that the command starts: a root run takes those of the command's
// stores, and a sub-DAG run those of the file dag was written in, in its
// root's stores. A DAG defined in its parent's file runs from a copy, which
// keeps that file as its source.
func (c *Context) runScope(dag *ir.DAG, subDAGRun bool) (subflow.DAGScope, error) {
	if subDAGRun && c.namespaceStores != nil {
		return c.dagScope(c, cmp.Or(dag.SourceFile, dag.Location))
	}
	dir, err := c.recordingsDir(c.inLibrary())
	return subflow.DAGScope{StateStore: c.Persistence.StateStore, RecordingsDir: dir}, err
}

// recordingsDir returns the directory of the recordings of the addressed
// namespace's own DAGs, or of its library DAGs when library is set.
func (c *Context) recordingsDir(library bool) (string, error) {
	if c.remote != nil {
		return c.remote.RecordingsDir(c.Config.Paths.DataDir, library), nil
	}
	return c.Config.RecordingsDir(c.namespace.Name, library)
}

// enqueueStores returns how dag.enqueue finds the stores that record the run
// it admits, or nil when the command opened no namespace's stores. A library
// DAG's run is refused.
func (c *Context) enqueueStores() func(ctx context.Context, path string) (coordinator.EnqueueStores, error) {
	if c.namespaceStores == nil {
		return nil
	}
	stores := c.namespaceStores
	return func(ctx context.Context, path string) (coordinator.EnqueueStores, error) {
		runs, err := stores.RunStores(ctx, path)
		if err != nil {
			return coordinator.EnqueueStores{}, err
		}
		if runs.InLibrary() {
			return coordinator.EnqueueStores{}, errLibraryEnqueue
		}
		return coordinator.EnqueueStores{
			DAGRunRepository: runs.DAGRunRepository,
			QueueStore:       runs.QueueStore,
			LogDir:           runs.Paths.LogDir,
			ArtifactDir:      runs.Paths.ArtifactDir,
		}, nil
	}
}
