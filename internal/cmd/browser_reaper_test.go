// Copyright (C) 2026 Yota Hamada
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
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/stretchr/testify/require"
)

// reaperFixture holds the stores of project "ops" and a sweep that reads
// runs where the server's project cache keeps them.
type reaperFixture struct {
	ops       *file.ProjectStores
	store     *browserhost.Store
	resumable browserhost.ResumableFunc
}

func newReaperFixture(t *testing.T) reaperFixture {
	t.Helper()
	ctx := t.Context()
	root := t.TempDir()
	cfg := &config.Config{ProjectsEnabled: true}
	cfg.Core.SkipExamples = true
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.ProjectsDir = filepath.Join(root, "projects")
	server := file.NewServerStores(cfg)
	defaultStores, err := file.NewProjectStores(ctx, cfg, server, project.Project{Name: project.DefaultName}, file.ProjectStoreOptions{})
	require.NoError(t, err)
	projectStores, err := file.NewProjectStores(ctx, cfg, server, project.Project{Name: "ops"}, file.ProjectStoreOptions{})
	require.NoError(t, err)
	registry := projectregistry.New(cfg.Paths.DataDir)
	_, err = registry.Create(ctx, project.CreateInput{Name: "ops"})
	require.NoError(t, err)
	projects := file.NewProjectStoreCache(registry, defaultStores,
		func(context.Context, project.Project) (*file.ProjectStores, error) { return projectStores, nil },
		server.ProjectReleases)
	require.NoError(t, projects.Refresh(ctx))
	return reaperFixture{
		ops:       projectStores,
		store:     browserhost.NewStore(filepath.Join(cfg.Paths.DataDir, browserhost.DataDirName)),
		resumable: browserStepResumable(runRepositoryOf(defaultStores.DAGRunRepository, projects)),
	}
}

// writeRun records run-1 of DAG portal in repository with its sign-in step
// in the given state.
func writeRun(t *testing.T, repository *persis.DAGRunRepository, status ir.Status, step ir.NodeStatus) {
	t.Helper()
	ctx := t.Context()
	dag := &ir.DAG{Name: "portal"}
	attempt, err := repository.CreateAttempt(ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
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
	now := time.Now()
	record := browserhost.Record{
		ID: "detached", DAGName: "portal", DAGRunID: "run-1", StepName: "sign-in", Project: "ops", Library: library,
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

// A sweep releases the browser of a stopped run in a project other than the
// default one, reading the run where the server's project cache keeps it.
func TestBrowserReaperReleasesStoppedProjectRun(t *testing.T) {
	f := newReaperFixture(t)
	writeRun(t, f.ops.DAGRunRepository, ir.Aborted, ir.NodeAborted)
	require.False(t, f.sweep(t, false), "the stopped project's browser still holds the portal profile")
}

// A library DAG's run is read from the project's library runs, not from the
// project's own runs of the same DAG name and run ID.
func TestBrowserReaperReadsLibraryRuns(t *testing.T) {
	t.Run("StoppedLibraryRunReleasesBrowser", func(t *testing.T) {
		f := newReaperFixture(t)
		libraryRuns, _ := f.ops.LibraryRuns()
		writeRun(t, libraryRuns, ir.Aborted, ir.NodeAborted)
		require.False(t, f.sweep(t, true), "the stopped library run's browser still holds the portal profile")
	})
	t.Run("FinishedProjectRunKeepsWaitingLibraryBrowser", func(t *testing.T) {
		f := newReaperFixture(t)
		libraryRuns, _ := f.ops.LibraryRuns()
		writeRun(t, libraryRuns, ir.Waiting, ir.NodeWaiting)
		writeRun(t, f.ops.DAGRunRepository, ir.Succeeded, ir.NodeSucceeded)
		require.True(t, f.sweep(t, true), "a finished project run closed the waiting library run's browser")
	})
}
