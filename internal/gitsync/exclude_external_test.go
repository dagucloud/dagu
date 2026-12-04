// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
)

func TestSharedPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		global     gitsync.Config
		project    gitsync.Config
		wantPath   string
		wantShared bool
	}{
		{
			name:       "ProjectPathInsideRoot",
			global:     gitsync.Config{Repository: "github.com/acme/dags"},
			project:    gitsync.Config{Repository: "https://github.com/acme/dags.git", Path: "teams/ops/"},
			wantPath:   "teams/ops",
			wantShared: true,
		},
		{
			name:       "ProjectPathInsideGlobalPath",
			global:     gitsync.Config{Repository: "git@github.com:acme/dags.git", Path: "teams"},
			project:    gitsync.Config{Repository: "github.com/acme/dags", Path: "teams/ops"},
			wantPath:   "ops",
			wantShared: true,
		},
		{
			name:       "SamePath",
			global:     gitsync.Config{Repository: "github.com/acme/dags", Path: "teams"},
			project:    gitsync.Config{Repository: "github.com/acme/dags", Path: "/teams"},
			wantPath:   ".",
			wantShared: true,
		},
		{
			name:       "ProjectSyncsAbove",
			global:     gitsync.Config{Repository: "github.com/acme/dags", Path: "teams/ops"},
			project:    gitsync.Config{Repository: "github.com/acme/dags", Path: "teams"},
			wantPath:   ".",
			wantShared: true,
		},
		{
			name:    "SiblingPaths",
			global:  gitsync.Config{Repository: "github.com/acme/dags", Path: "teams/ops"},
			project: gitsync.Config{Repository: "github.com/acme/dags", Path: "teams/opsx"},
		},
		{
			name:    "OtherRepository",
			global:  gitsync.Config{Repository: "github.com/acme/dags"},
			project: gitsync.Config{Repository: "github.com/acme/other", Path: "ops"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, shared := tc.global.SharedPath(&tc.project)
			assert.Equal(t, tc.wantShared, shared)
			assert.Equal(t, tc.wantPath, got)
		})
	}
}

func TestExcludedPaths(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	cfg := &config.Config{ProjectsEnabled: true}
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.ProjectsDir = filepath.Join(root, "dags", "projects")
	global := &gitsync.Config{Enabled: true, Repository: "github.com/acme/dags"}
	projects := []*gitsync.Config{
		{Enabled: true, Repository: "github.com/acme/dags", Path: "ops"},
		{Enabled: false, Repository: "github.com/acme/dags", Path: "billing"},
		{Enabled: true, Repository: "github.com/acme/other", Path: "sales"},
		nil,
	}
	assert.Equal(t, []string{"projects", "ops"}, gitsync.ExcludedPaths(cfg, global, projects))

	// A DAG directory reached through a link still holds the projects.
	if runtime.GOOS != "windows" {
		realDir := filepath.Join(root, "real")
		require.NoError(t, os.MkdirAll(realDir, 0o750))
		require.NoError(t, os.Symlink(realDir, filepath.Join(root, "link")))
		cfg.Paths.DAGsDir = filepath.Join(root, "link")
		cfg.Paths.ProjectsDir = filepath.Join(realDir, "projects")
		assert.Equal(t, []string{"projects", "ops"}, gitsync.ExcludedPaths(cfg, global, projects))
	}

	cfg.Paths.ProjectsDir = filepath.Join(root, "projects")
	assert.Equal(t, []string{"ops"}, gitsync.ExcludedPaths(cfg, global, projects))

	cfg.ProjectsEnabled = false
	assert.Empty(t, gitsync.ExcludedPaths(cfg, global, projects))
}

// A pull leaves an excluded path alone: it writes nothing there, and an item
// synced before the path was excluded leaves the state with its file kept.
func TestPullLeavesExcludedPathsOut(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "main.yaml", "steps: []\n", "main")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "ops/etl.yaml", "steps: []\n", "ops")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")

	var (
		mu       sync.Mutex
		excluded []string
		unknown  error
	)
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:     true,
		Repository:  remotePath,
		Branch:      "main",
		PushEnabled: true,
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir, gitsync.WithExcludedPaths(func(*gitsync.Config) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		return excluded, unknown
	}))

	_, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(dagsDir, "ops", "etl.yaml"))

	mu.Lock()
	excluded, unknown = []string{"ops"}, errors.New("settings unknown")
	mu.Unlock()

	// While the exclusions are unknown, nothing is pulled or written.
	_, err = svc.Pull(ctx)
	require.ErrorContains(t, err, "settings unknown")
	require.ErrorContains(t, svc.Delete(ctx, "ops/etl", "remove", true), "settings unknown")

	mu.Lock()
	unknown = nil
	mu.Unlock()

	// While the state still lists it, the item cannot be deleted from the
	// remote, and no item moves under the excluded path.
	require.ErrorContains(t, svc.Delete(ctx, "ops/etl", "remove", true), "leaves out")
	require.ErrorContains(t, svc.Move(ctx, "main", "ops/main", "move", true), "leaves out")
	require.ErrorContains(t, svc.Discard(ctx, "ops/etl"), "leaves out")
	require.ErrorContains(t, svc.Move(ctx, "main", "OPS/main", "move", true), "leaves out", "matched without regard to case")
	assert.Equal(t, "steps: []\n", pullExternalFileContent(t, remoteRepo, "ops/etl.yaml"))
	assert.Equal(t, "steps: []\n", pullExternalFileContent(t, remoteRepo, "main.yaml"))

	commitPullExternalTestFile(t, remoteRepo, remotePath, "ops/report.yaml", "steps: []\n", "report")
	removePullExternalTestFile(t, remoteRepo, "ops/etl.yaml", "remove etl")

	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	assert.NotContains(t, result.Deleted, "ops/etl")
	assert.FileExists(t, filepath.Join(dagsDir, "ops", "etl.yaml"), "the excluded item's file stays")
	assert.NoFileExists(t, filepath.Join(dagsDir, "ops", "report.yaml"), "nothing is written under an excluded path")

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Contains(t, status.Items, "main")
	assert.NotContains(t, status.Items, "ops/etl")
	assert.NotContains(t, status.Items, "ops/report")
}

// A clone whose origin is not the configured repository is not fetched, so
// no credential goes to the repository the settings named before.
func TestPullRefusesCloneOfOtherRepository(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	oldRemote := filepath.Join(root, "old")
	oldRepo := initPullExternalTestRepo(t, oldRemote)
	commitPullExternalTestFile(t, oldRepo, oldRemote, "old.yaml", "steps: []\n", "old")
	newRemote := filepath.Join(root, "new")
	newRepo := initPullExternalTestRepo(t, newRemote)
	commitPullExternalTestFile(t, newRepo, newRemote, "new.yaml", "steps: []\n", "new")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, oldRemote)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: newRemote,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

	_, err := svc.Pull(ctx)
	require.ErrorContains(t, err, "remove the clone")
	assert.NoFileExists(t, filepath.Join(dagsDir, "old.yaml"))
}
