// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
)

func TestExcludedPaths(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	cfg := &config.Config{NamespacesEnabled: true}
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.NamespacesDir = filepath.Join(root, "dags", "namespaces")
	global := &gitsync.Config{Enabled: true, Repository: "github.com/acme/dags"}
	namespaces := []*gitsync.Config{
		{Enabled: true, Repository: "github.com:443/acme/dags.git", Path: "/ops/", InventoryPath: "shared/nodes.json"},
		{Enabled: false, Repository: "github.com/acme/dags", Path: "billing"},
		{Enabled: true, Repository: "github.com/acme/other", Path: "sales"},
		nil,
	}
	assert.Equal(t, []string{"namespaces", "ops", "shared/nodes.json"}, gitsync.ExcludedPaths(cfg, global, namespaces))
	// Inside the wiki folder, namespaces are left out of wiki/ and docs/,
	// which both land there.
	cfg.Paths.NamespacesDir = filepath.Join(root, "dags", "wiki", "namespaces")
	assert.Equal(t, []string{"wiki/namespaces", "wiki/namespaces", "docs/namespaces"}, gitsync.ExcludedPaths(cfg, global, nil))
	cfg.Paths.WikiDir = filepath.Join(root, "shared")
	cfg.Paths.NamespacesDir = cfg.Paths.WikiDir
	assert.Equal(t, []string{"wiki", "docs"}, gitsync.ExcludedPaths(cfg, global, nil), "a wiki folder that is namespaces_dir")
	cfg.Paths.WikiDir = ""
	cfg.Paths.NamespacesDir = filepath.Join(root, "dags", "namespaces")

	sshGlobal := &gitsync.Config{Enabled: true, Repository: "ssh://git@host/srv/dags.git"}
	scpNamespace := []*gitsync.Config{{Enabled: true, Repository: "git@host:/srv/dags.git", Path: "ops"}}
	assert.Equal(t, []string{"namespaces", "ops"}, gitsync.ExcludedPaths(cfg, sshGlobal, scpNamespace))
	portGlobal := &gitsync.Config{Enabled: true, Repository: "ssh://git@host:2222/srv/dags.git"}
	portNamespace := []*gitsync.Config{{Enabled: true, Repository: "git@host:2222:/srv/dags.git", Path: "ops"}}
	assert.Equal(t, []string{"namespaces", "ops"}, gitsync.ExcludedPaths(cfg, portGlobal, portNamespace))

	// A namespace directory linked from namespaces_dir into the DAG directory
	// is left out where it lies.
	if runtime.GOOS != "windows" {
		require.NoError(t, os.MkdirAll(filepath.Join(root, "dags", "ops"), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(root, "linked"), 0o750))
		require.NoError(t, os.Symlink(filepath.Join(root, "dags", "ops"), filepath.Join(root, "linked", "ops")))
		cfg.Paths.NamespacesDir = filepath.Join(root, "linked")
		assert.Equal(t, []string{"ops"}, gitsync.ExcludedPaths(cfg, global, nil))
		cfg.Paths.NamespacesDir = filepath.Join(root, "dags", "namespaces")
	}

	// The paths are relative to the repository's root, whatever path
	// git_sync syncs, and a namespace syncing the whole repository leaves
	// none of it to git_sync.
	teams := &gitsync.Config{Enabled: true, Repository: "git@github.com:acme/dags.git", Path: "teams"}
	whole := slices.Concat(namespaces, []*gitsync.Config{{Enabled: true, Repository: "github.com/acme/dags"}})
	assert.Equal(t, []string{"teams/namespaces", "ops", "shared/nodes.json", "."}, gitsync.ExcludedPaths(cfg, teams, whole))

	// A DAG directory reached through a link still holds the namespaces.
	if runtime.GOOS != "windows" {
		realDir := filepath.Join(root, "real")
		require.NoError(t, os.MkdirAll(realDir, 0o750))
		require.NoError(t, os.Symlink(realDir, filepath.Join(root, "link")))
		cfg.Paths.DAGsDir = filepath.Join(root, "link")
		cfg.Paths.NamespacesDir = filepath.Join(realDir, "namespaces")
		assert.Equal(t, []string{"namespaces", "ops", "shared/nodes.json"}, gitsync.ExcludedPaths(cfg, global, namespaces))
	}

	cfg.Paths.NamespacesDir = filepath.Join(root, "namespaces")
	assert.Equal(t, []string{"ops", "shared/nodes.json"}, gitsync.ExcludedPaths(cfg, global, namespaces))

	cfg.NamespacesEnabled = false
	assert.Empty(t, gitsync.ExcludedPaths(cfg, global, namespaces))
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
	commitPullExternalTestFile(t, remoteRepo, remotePath, "ops.yaml", "steps: []\n", "beside ops")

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
	require.ErrorContains(t, moveError(svc.Move(ctx, "main", "ops/main", "move", true)), "leaves out")
	require.ErrorContains(t, svc.Discard(ctx, "ops/etl"), "leaves out")
	require.ErrorContains(t, moveError(svc.Move(ctx, "main", "OPS/main", "move", true)), "leaves out", "matched without regard to case")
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
	assert.Contains(t, status.Items, "ops", "ops.yaml lies beside the excluded ops/, not in it")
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

// A local file under an excluded path is not listed as untracked.
func TestStatusLeavesExcludedLocalFilesOut(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dagsDir := filepath.Join(root, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "main.yaml"), []byte("steps: []\n"), 0o600))
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: "github.com/acme/dags",
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", filepath.Join(root, "data"), gitsync.WithExcludedPaths(func(*gitsync.Config) ([]string, error) {
		return []string{"."}, nil
	}))

	status, err := svc.GetStatus(context.Background())
	require.NoError(t, err)
	assert.Empty(t, status.Items)
	_, err = svc.GetSyncItemStatus(context.Background(), "main")
	require.Error(t, err)
}

// A legacy docs/ directory that a namespace owns does not stand beside wiki/
// as a second wiki of git_sync.
func TestPullIgnoresExcludedWikiDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "wiki/runbook.md", "# Runbook\n", "wiki")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "docs/guide.md", "# Guide\n", "docs")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir, gitsync.WithExcludedPaths(func(*gitsync.Config) ([]string, error) {
		return []string{"docs"}, nil
	}))

	_, err := svc.Pull(ctx)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dagsDir, "wiki", "runbook.md"))
}
