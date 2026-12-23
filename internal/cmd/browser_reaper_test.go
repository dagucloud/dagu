// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/stretchr/testify/require"
)

// reaperFixture holds the stores of namespace "ops" and a sweep that reads
// runs where the server's namespace cache keeps them.
type reaperFixture struct {
	ops       *file.NamespaceStores
	store     *browserhost.Store
	resumable browserhost.ResumableFunc
}

func newReaperFixture(t *testing.T) reaperFixture {
	t.Helper()
	ctx := t.Context()
	root := t.TempDir()
	cfg := &config.Config{NamespacesEnabled: true}
	cfg.Core.SkipExamples = true
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.NamespacesDir = filepath.Join(root, "namespaces")
	server := file.NewServerStores(cfg)
	defaultStores, err := file.NewNamespaceStores(ctx, cfg, server, namespace.Namespace{Name: namespace.DefaultName}, file.NamespaceStoreOptions{})
	require.NoError(t, err)
	namespaceStores, err := file.NewNamespaceStores(ctx, cfg, server, namespace.Namespace{Name: "ops"}, file.NamespaceStoreOptions{})
	require.NoError(t, err)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	_, err = registry.Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	namespaces := file.NewNamespaceStoreCache(registry, defaultStores,
		func(context.Context, namespace.Namespace) (*file.NamespaceStores, error) { return namespaceStores, nil },
		server.NamespaceReleases)
	require.NoError(t, namespaces.Refresh(ctx))
	return reaperFixture{
		ops:       namespaceStores,
		store:     browserhost.NewStore(filepath.Join(cfg.Paths.DataDir, browserhost.DataDirName)),
		resumable: browserStepResumable(runRepositoryOf(defaultStores.DAGRunRepository, namespaces)),
	}
}

// writeRun records run-1 of DAG portal in repository with its sign-in step
// in the given state.
func writeRun(t *testing.T, repository *persis.DAGRunRepository, status ir.Status, step ir.NodeStatus) {
	t.Helper()
	writeRunUnder(t, repository, ir.DAGRunRef{}, status, step)
}

// writeRunUnder records run-1 as writeRun does, as a child run of root unless
// root is zero.
func writeRunUnder(t *testing.T, repository *persis.DAGRunRepository, root ir.DAGRunRef, status ir.Status, step ir.NodeStatus) {
	t.Helper()
	ctx := t.Context()
	dag := &ir.DAG{Name: "portal"}
	attempt, err := repository.CreateAttempt(ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), Status: status,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "sign-in"}, Status: step}},
	}))
	require.NoError(t, attempt.Close(ctx))
}

// sweep saves a detached browser of run-1's sign-in step and reports
// whether one sweep kept it.
func (f reaperFixture) sweep(t *testing.T, library bool) bool {
	t.Helper()
	return f.sweepUnder(t, ir.DAGRunRef{}, library)
}

// sweepUnder sweeps as sweep does, with run-1 a child run of root unless root
// is zero.
func (f reaperFixture) sweepUnder(t *testing.T, root ir.DAGRunRef, library bool) bool {
	t.Helper()
	now := time.Now()
	record := browserhost.Record{
		ID: "detached", DAGName: "portal", DAGRunID: "run-1", StepName: "sign-in", Namespace: "ops", Library: library,
		RootDAGName: root.Name, RootDAGRunID: root.ID,
		Profile: "portal", State: browserhost.StateDetached, Deadline: now.Add(time.Hour),
	}
	require.NoError(t, f.store.Save(record))
	require.NoError(t, browserhost.Sweep(t.Context(), f.store, now, f.resumable))
	_, err := f.store.Load(record.ID)
	if err == nil {
		return true
	}
	require.ErrorIs(t, err, os.ErrNotExist)
	return false
}

// A sweep releases the browser of a stopped run in a namespace other than the
// default one, reading the run where the server's namespace cache keeps it.
func TestBrowserReaperReleasesStoppedNamespaceRun(t *testing.T) {
	f := newReaperFixture(t)
	writeRun(t, f.ops.DAGRunRepository, ir.Aborted, ir.NodeAborted)
	require.False(t, f.sweep(t, false), "the stopped namespace's browser still holds the portal profile")
}

// A library DAG's run is read from the namespace's library runs, not from the
// namespace's own runs of the same DAG name and run ID.
func TestBrowserReaperReadsLibraryRuns(t *testing.T) {
	t.Run("StoppedLibraryRunReleasesBrowser", func(t *testing.T) {
		f := newReaperFixture(t)
		libraryRuns, _ := f.ops.LibraryRuns()
		writeRun(t, libraryRuns, ir.Aborted, ir.NodeAborted)
		require.False(t, f.sweep(t, true), "the stopped library run's browser still holds the portal profile")
	})
	t.Run("FinishedNamespaceRunKeepsWaitingLibraryBrowser", func(t *testing.T) {
		f := newReaperFixture(t)
		libraryRuns, _ := f.ops.LibraryRuns()
		writeRun(t, libraryRuns, ir.Waiting, ir.NodeWaiting)
		writeRun(t, f.ops.DAGRunRepository, ir.Succeeded, ir.NodeSucceeded)
		require.True(t, f.sweep(t, true), "a finished namespace run closed the waiting library run's browser")
	})
}

// The browser of a child run closes once the child run is stopped, which it
// is with its root, and stays open while the child run waits.
func TestBrowserReaperReadsChildRuns(t *testing.T) {
	root := ir.NewDAGRunRef("month-end", "root-1")
	for name, tc := range map[string]struct {
		status ir.Status
		step   ir.NodeStatus
		kept   bool
	}{
		"Stopped": {status: ir.Aborted, step: ir.NodeAborted},
		"Waiting": {status: ir.Waiting, step: ir.NodeWaiting, kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReaperFixture(t)
			_, err := f.ops.DAGRunRepository.CreateAttempt(t.Context(), &ir.DAG{Name: root.Name}, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			writeRunUnder(t, f.ops.DAGRunRepository, root, tc.status, tc.step)
			require.Equal(t, tc.kept, f.sweepUnder(t, root, false))
		})
	}
}
