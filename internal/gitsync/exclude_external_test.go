// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"path/filepath"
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
	)
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir, gitsync.WithExcludedPaths(func() []string {
		mu.Lock()
		defer mu.Unlock()
		return excluded
	}))

	_, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(dagsDir, "ops", "etl.yaml"))

	mu.Lock()
	excluded = []string{"ops"}
	mu.Unlock()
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
