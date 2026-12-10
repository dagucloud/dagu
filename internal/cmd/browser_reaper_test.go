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

// A sweep releases the browser of a stopped run in a project other than the
// default one, reading the run where the server's project cache keeps it.
func TestBrowserReaperReleasesStoppedProjectRun(t *testing.T) {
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

	now := time.Now()
	dag := &ir.DAG{Name: "portal"}
	attempt, err := projectStores.DAGRunRepository.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), Status: ir.Aborted,
		Nodes: []*ir.Node{{Step: ir.Step{Name: "sign-in"}, Status: ir.NodeAborted}},
	}))
	require.NoError(t, attempt.Close(ctx))

	store := browserhost.NewStore(filepath.Join(cfg.Paths.DataDir, browserhost.DataDirName))
	record := browserhost.Record{
		ID: "detached", DAGName: dag.Name, DAGRunID: "run-1", StepName: "sign-in", Project: "ops",
		Profile: "portal", State: browserhost.StateDetached, Deadline: now.Add(time.Hour),
	}
	require.NoError(t, store.Save(record))
	resumable := browserStepResumable(runRepositoryOf(defaultStores.DAGRunRepository, projects))
	require.NoError(t, browserhost.Sweep(ctx, store, now, resumable))
	_, err = store.Load(record.ID)
	require.ErrorIs(t, err, os.ErrNotExist, "the stopped project's browser still holds the portal profile")
}
