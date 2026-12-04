// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// A project's git sync pulls its own path of the repository into its DAG
// directory and keeps its clone in its state directory. git_sync, syncing
// the whole repository, leaves out that path and paths.projects_dir. A
// project marked deleting stops syncing before its release is recorded.
func TestProjectSyncs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	root := t.TempDir()

	remote := filepath.Join(root, "remote")
	repo, err := git.PlainInit(remote, false)
	require.NoError(t, err)
	require.NoError(t, repo.Storer.SetReference(plumbing.NewSymbolicReference(
		plumbing.HEAD, plumbing.NewBranchReferenceName("main"))))
	for _, file := range []string{"main.yaml", "ops/etl.yaml", "projects/ops/stray.yaml"} {
		full := filepath.Join(remote, filepath.FromSlash(file))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte("steps: []\n"), 0o600))
		wt, err := repo.Worktree()
		require.NoError(t, err)
		_, err = wt.Add(file)
		require.NoError(t, err)
		_, err = wt.Commit("add "+file, &git.CommitOptions{
			Author: &object.Signature{Name: "Test", Email: "test@example.com", When: time.Now()},
		})
		require.NoError(t, err)
	}

	cfg := &config.Config{ProjectsEnabled: true}
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.ProjectsDir = filepath.Join(root, "dags", "projects")
	server := persisfile.NewServerStores(cfg)
	registry := projectregistry.New(cfg.Paths.DataDir)
	_, err = registry.EnsureDefault(ctx)
	require.NoError(t, err)
	ops, err := registry.Create(ctx, project.CreateInput{Name: "ops"})
	require.NoError(t, err)
	opsPaths, err := cfg.ProjectPaths("ops")
	require.NoError(t, err)
	// A create makes the DAG directory; a sync makes none.
	require.NoError(t, os.MkdirAll(opsPaths.DAGsDir, 0o750))

	// The test's remote is a local path, which a clone does not take as a
	// URL, so each clone is made beforehand where the sync keeps it.
	for _, dir := range []string{cfg.Paths.DataDir, opsPaths.StateDir} {
		_, err := git.PlainCloneContext(ctx, filepath.Join(dir, "gitsync", "repo"), false, &git.CloneOptions{
			URL:           remote,
			ReferenceName: plumbing.NewBranchReferenceName("main"),
			SingleBranch:  true,
		})
		require.NoError(t, err)
	}
	settings, err := persisfile.NewProjectSettings(cfg, server, "ops")
	require.NoError(t, err)
	gitSyncStore, err := settings.GitSyncStore()
	require.NoError(t, err)
	onStartup := gitsync.AutoSyncConfig{Enabled: true, OnStartup: true, Interval: 3600}
	require.NoError(t, gitSyncStore.Save(ctx, &gitsync.Config{
		Enabled: true, Repository: remote, Branch: "main", Path: "ops", AutoSync: onStartup,
	}))

	open := func(ctx context.Context, p project.Project) (*persisfile.ProjectStores, error) {
		return persisfile.NewProjectStores(ctx, cfg, server, p, persisfile.ProjectStoreOptions{})
	}
	defaults, err := open(ctx, project.Project{Name: project.DefaultName})
	require.NoError(t, err)
	cache := persisfile.NewProjectStoreCache(registry, defaults, open, server.ProjectReleases)
	cacheDone := make(chan struct{})
	go func() {
		defer close(cacheDone)
		cache.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-cacheDone
	})

	globalCfg := &gitsync.Config{Enabled: true, Repository: remote, Branch: "main", AutoSync: onStartup}
	syncs := newProjectSyncs(ctx, cfg, cache)
	global := gitsync.NewService(globalCfg, cfg.Paths.DAGsDir, "", "", cfg.Paths.DataDir,
		gitsync.WithExcludedPaths(syncs.excluded))
	syncs.follow(global)
	t.Cleanup(func() {
		syncs.stop()
		_ = global.Stop()
	})

	require.Eventually(t, func() bool {
		return fileExists(filepath.Join(opsPaths.DAGsDir, "etl.yaml")) &&
			fileExists(filepath.Join(cfg.Paths.DAGsDir, "main.yaml"))
	}, 10*time.Second, 20*time.Millisecond)
	assert.NoFileExists(t, filepath.Join(opsPaths.DAGsDir, "main.yaml"), "the project syncs only its path")
	assert.NoDirExists(t, filepath.Join(opsPaths.DAGsDir, ".git"))
	assert.DirExists(t, filepath.Join(opsPaths.StateDir, "gitsync", "repo", ".git"))
	assert.NoFileExists(t, filepath.Join(cfg.Paths.DAGsDir, "ops", "etl.yaml"), "git_sync leaves out what the project syncs")
	assert.NoFileExists(t, filepath.Join(opsPaths.DAGsDir, "stray.yaml"), "git_sync leaves out paths.projects_dir")

	_, err = registry.SetDeleting(ctx, ops.ID, true)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		syncs.mu.Lock()
		defer syncs.mu.Unlock()
		_, running := syncs.running[ops.ID]
		return !running
	}, 10*time.Second, 20*time.Millisecond)
	excluded, err := syncs.excluded(globalCfg)
	require.NoError(t, err)
	assert.Equal(t, []string{"projects", "ops"}, excluded, "a project marked deleting keeps its path out")

	require.NoError(t, registry.Delete(ctx, ops.ID))
	require.Eventually(t, func() bool {
		excluded, err := syncs.excluded(globalCfg)
		return err == nil && len(excluded) == 1 && excluded[0] == "projects"
	}, 10*time.Second, 20*time.Millisecond, "once the project is gone, only paths.projects_dir stays left out")
}

// git_sync refuses to work while the registry could not be read, or while
// a project marked deleting has settings this process never read, as after
// a restart during a delete.
func TestProjectSyncsUnknownSettings(t *testing.T) {
	cfg := &config.Config{ProjectsEnabled: true}
	cache := persisfile.NewProjectStoreCache(projectregistry.New(t.TempDir()), &persisfile.ProjectStores{}, nil, nil)
	syncs := newProjectSyncs(context.Background(), cfg, cache)
	t.Cleanup(syncs.stop)
	global := &gitsync.Config{Enabled: true, Repository: "github.com/acme/dags"}

	syncs.heard(nil)
	_, err := syncs.excluded(global)
	require.ErrorIs(t, err, errSettingsUnknown)

	defaults := project.Project{ID: "id-default", Name: project.DefaultName}
	syncs.heard([]project.Project{defaults, {ID: "id-ops", Name: "ops", Deleting: true}})
	_, err = syncs.excluded(global)
	require.ErrorIs(t, err, errSettingsUnknown)

	syncs.heard([]project.Project{defaults})
	_, err = syncs.excluded(global)
	require.NoError(t, err)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
