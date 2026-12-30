// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// errLibraryEnqueue refuses to queue a library DAG's run: no scheduler
// reads a namespace's library queues, so the run would never start.
var errLibraryEnqueue = errors.New("library DAGs cannot be queued; no scheduler reads a namespace's library queues")

// inLibraryOf returns c, or a copy of c that records runs in its namespace's
// library stores when the DAG file that args name is a library DAG. A
// sub-DAG run stays in the stores of its root's run.
func (c *Context) inLibraryOf(args []string) (*Context, error) {
	if c.namespaceStores == nil || len(args) == 0 ||
		!takesDAGFile(commandFamilyName(c.Command)) || c.isSubDAGRunCommand() {
		return c, nil
	}
	path, err := spec.ResolveDAGFile(args[0], c.namespacePaths().DAGsDir)
	if err != nil || !fileutil.FileExists(path) {
		return c, nil
	}
	stores, err := c.namespaceStores.RunStores(c, path)
	if err != nil || stores == c.namespaceStores {
		return c, err
	}
	managerOpts, err := namespaceManagerOptions(c.Config, c.namespace)
	if err != nil {
		return nil, err
	}
	persistence := c.desktopCoordinator.persistence(newPersistence(c.serverStores, stores))
	clone := *c
	clone.namespaceStores = stores
	clone.Persistence = persistence
	clone.DAGRunMgr = runtime.NewManager(persistence.DAGRunRepository, persistence.ProcRepository, c.Config,
		append(managerOpts, runtime.WithManagerLibrary())...)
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
// file, names a library DAG of the addressed namespace.
func (c *Context) libraryDAGArg(arg string) (bool, error) {
	path, err := spec.ResolveDAGFile(arg, c.namespacePaths().DAGsDir)
	if err != nil || !fileutil.FileExists(path) {
		return false, nil
	}
	return c.libraryDAGFile(path)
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

// subDAGStateStore returns how a child run finds its state store, or nil
// when the command opened no namespace's stores.
func (c *Context) subDAGStateStore() func(ctx context.Context, path string) (dagrun.StateStore, error) {
	if c.namespaceStores == nil {
		return nil
	}
	return c.namespaceStores.StateStoreFor
}

// subDAGLibrary returns how a child run finds whether its DAG is a library
// DAG of the namespace, or nil when the command opened no namespace's stores.
func (c *Context) subDAGLibrary() func(ctx context.Context, path string) (bool, error) {
	if c.namespaceStores == nil {
		return nil
	}
	stores := c.namespaceStores
	return func(ctx context.Context, path string) (bool, error) {
		runs, err := stores.RunStores(ctx, path)
		if err != nil {
			return false, err
		}
		return runs.InLibrary(), nil
	}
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
