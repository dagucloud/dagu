// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// A namespace's git sync pulls its own path of the repository into its DAG
// directory and keeps its clone in its state directory. git_sync, syncing
// the whole repository, leaves out that path and paths.namespaces_dir. A
// namespace marked deleting stops syncing before its release is recorded.
func TestNamespaceSyncs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	root := t.TempDir()

	remote := filepath.Join(root, "remote")
	initSyncRemote(t, remote, "main.yaml", "ops/etl.yaml", "namespaces/ops/stray.yaml")

	cfg := &config.Config{NamespacesEnabled: true}
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.NamespacesDir = filepath.Join(root, "dags", "namespaces")
	server := persisfile.NewServerStores(cfg)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	_, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	ops, err := registry.Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	opsPaths, err := cfg.NamespacePaths("ops")
	require.NoError(t, err)
	// A create makes the DAG directory; a sync makes none.
	require.NoError(t, os.MkdirAll(opsPaths.DAGsDir, 0o750))

	// Each clone is made beforehand where the sync keeps it.
	for _, dir := range []string{cfg.Paths.DataDir, opsPaths.StateDir} {
		_, err := git.PlainCloneContext(ctx, filepath.Join(dir, "gitsync", "repo"), false, &git.CloneOptions{
			URL:           remote,
			ReferenceName: plumbing.NewBranchReferenceName("main"),
			SingleBranch:  true,
		})
		require.NoError(t, err)
	}
	settings, err := persisfile.NewNamespaceSettings(cfg, server, "ops")
	require.NoError(t, err)
	gitSyncStore, err := settings.GitSyncStore()
	require.NoError(t, err)
	onStartup := gitsync.AutoSyncConfig{Enabled: true, OnStartup: true, Interval: 3600}
	require.NoError(t, gitSyncStore.Save(ctx, &gitsync.Config{
		Enabled: true, Repository: remote, Branch: "main", Path: "ops", AutoSync: onStartup,
	}))

	open := func(ctx context.Context, p namespace.Namespace) (*persisfile.NamespaceStores, error) {
		return persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
	}
	defaults, err := open(ctx, namespace.Namespace{Name: namespace.DefaultName})
	require.NoError(t, err)
	cache := persisfile.NewNamespaceStoreCache(registry, defaults, open, server.NamespaceReleases)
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
	running := *globalCfg
	syncs := newNamespaceSyncs(ctx, cfg, cache, &running, defaults.GitSyncStore)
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
	assert.NoFileExists(t, filepath.Join(opsPaths.DAGsDir, "main.yaml"), "the namespace syncs only its path")
	assert.NoDirExists(t, filepath.Join(opsPaths.DAGsDir, ".git"))
	assert.DirExists(t, filepath.Join(opsPaths.StateDir, "gitsync", "repo", ".git"))
	assert.NoFileExists(t, filepath.Join(cfg.Paths.DAGsDir, "ops", "etl.yaml"), "git_sync leaves out what the namespace syncs")
	assert.NoFileExists(t, filepath.Join(opsPaths.DAGsDir, "stray.yaml"), "git_sync leaves out paths.namespaces_dir")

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
	assert.Equal(t, []string{"namespaces", "ops"}, excluded, "a namespace marked deleting keeps its path out")

	require.NoError(t, registry.Delete(ctx, ops.ID))
	require.Eventually(t, func() bool {
		excluded, err := syncs.excluded(globalCfg)
		return err == nil && len(excluded) == 1 && excluded[0] == "namespaces"
	}, 10*time.Second, 20*time.Millisecond, "once the namespace is gone, only paths.namespaces_dir stays left out")
}

// git_sync refuses to work while the registry could not be read, or while
// a namespace marked deleting has settings this process never read, as after
// a restart during a delete.
func TestNamespaceSyncsUnknownSettings(t *testing.T) {
	cfg := &config.Config{NamespacesEnabled: true}
	cache := persisfile.NewNamespaceStoreCache(namespaceregistry.New(t.TempDir()), &persisfile.NamespaceStores{}, nil, nil)
	syncs := newNamespaceSyncs(context.Background(), cfg, cache, &gitsync.Config{}, nil)
	t.Cleanup(syncs.stop)
	global := &gitsync.Config{Enabled: true, Repository: "github.com/acme/dags"}

	syncs.heard(nil)
	_, err := syncs.excluded(global)
	require.ErrorIs(t, err, errSettingsUnknown)

	defaults := namespace.Namespace{ID: "id-default", Name: namespace.DefaultName}
	syncs.heard([]namespace.Namespace{defaults, {ID: "id-ops", Name: "ops", Deleting: true}})
	_, err = syncs.excluded(global)
	require.ErrorIs(t, err, errSettingsUnknown)

	syncs.heard([]namespace.Namespace{defaults})
	_, err = syncs.excluded(global)
	require.NoError(t, err)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// A namespace whose saved settings conflict with git_sync's, as when git_sync
// is turned on in config.yaml after the save, stays stopped. Its status
// and each call to it say what conflicts and how to fix it, and git_sync
// keeps the namespace's path.
func TestNamespaceSyncsConflictAtStart(t *testing.T) {
	cfg := &config.Config{}
	cfg.GitSync = config.GitSyncConfig{Enabled: true, Repository: testSyncRepo, Branch: "main"}
	inWiki := &gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "wiki/ops"}
	syncs, namespaces := startNamespaceSyncs(t, cfg, map[string]*gitsync.Config{"ops": inWiki})
	global := gitsync.NewConfigFromGlobal(cfg.GitSync)
	conflict := gitsync.CheckNamespaceSync(global, "ops", inWiki, nil)
	require.Error(t, conflict)

	svc := namespaceSyncService{syncs: syncs, namespace: namespaces["ops"]}
	status, err := svc.GetStatus(t.Context())
	require.NoError(t, err)
	assert.True(t, status.Enabled)
	assert.Equal(t, gitsync.SummaryError, status.Summary)
	require.NotNil(t, status.LastError)
	assert.Equal(t, conflict.Error(), *status.LastError)
	_, err = svc.Pull(t.Context())
	requireAPIError(t, err, http.StatusConflict, conflict.Error())

	excluded, err := syncs.excluded(global)
	require.NoError(t, err)
	assert.NotContains(t, excluded, "wiki/ops")

	// Once git_sync's operation in flight ends, the next one leaves out the
	// path of the settings that repair the conflict, and the inventory file.
	// Only the path's files change hands: the inventory file holds no DAG.
	barrier := &barrierGitSync{excluded: func() ([]string, error) { return syncs.excluded(global) }}
	syncs.gitSyncService = barrier
	require.NoError(t, replaceConfig(t.Context(), svc, gitsync.Config{
		Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "ops", InventoryPath: "hosts/ops.json",
	}))
	assert.Subset(t, barrier.seen, []string{"ops", "hosts/ops.json"})
	assert.Equal(t, []string{"ops"}, barrier.released)

	// A later save that keeps the path, such as one that rotates a token,
	// hands nothing over again.
	barrier.released = nil
	require.NoError(t, replaceConfig(t.Context(), svc, gitsync.Config{
		Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "ops", InventoryPath: "hosts/ops.json",
		AutoSync: gitsync.AutoSyncConfig{Enabled: true, Interval: 300},
	}))
	assert.Nil(t, barrier.released)
}

// Servers sharing a data directory each check a save against the settings
// stored by the others. Overlapping settings saved at once leave the
// namespace first by name running and the other stopped with the conflict.
func TestNamespaceSyncsOverlapAcrossServers(t *testing.T) {
	alpha := &gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "ops"}
	beta := &gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "ops/beta"}
	cfg := &config.Config{}
	syncs, namespaces := startNamespaceSyncs(t, cfg, map[string]*gitsync.Config{
		"alpha": alpha, "beta": beta, "gamma": nil,
	})
	conflict := gitsync.CheckNamespaceSync(nil, "beta", beta, map[string]*gitsync.Config{"alpha": alpha})
	require.Error(t, conflict)
	status, err := namespaceSyncService{syncs: syncs, namespace: namespaces["alpha"]}.GetStatus(t.Context())
	require.NoError(t, err)
	assert.Nil(t, status.LastError)
	_, err = namespaceSyncService{syncs: syncs, namespace: namespaces["beta"]}.Pull(t.Context())
	requireAPIError(t, err, http.StatusConflict, conflict.Error())

	// Another server holds the lock while it saves gamma's settings, which
	// this one has not read. A save here waits, then checks against them.
	lock, err := fileutil.TryLockFile(t.Context(), filepath.Join(cfg.Paths.DataDir, settingsLockFile), 0o600)
	require.NoError(t, err)
	saved := make(chan error, 1)
	go func() {
		saved <- replaceConfig(t.Context(), namespaceSyncService{syncs: syncs, namespace: namespaces["alpha"]}, gitsync.Config{
			Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "web/alpha",
		})
	}()
	gammaSync, err := syncs.lookup(namespaces["gamma"])
	require.NoError(t, err)
	store, err := gammaSync.stores.GitSyncStore()
	require.NoError(t, err)
	require.NoError(t, store.Save(t.Context(), &gitsync.Config{
		Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "web",
	}))
	select {
	case err := <-saved:
		t.Fatalf("the save ended while another server held the lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	require.NoError(t, lock.Unlock())
	err = <-saved
	var validation *gitsync.ValidationError
	require.ErrorAs(t, err, &validation)
	assert.Contains(t, err.Error(), "namespace gamma")

	// Another server creates delta and saves its settings while it holds
	// the lock. The save waiting here holds saves, so this server cannot
	// hear of delta before the save checks against it.
	lock, err = fileutil.TryLockFile(t.Context(), filepath.Join(cfg.Paths.DataDir, settingsLockFile), 0o600)
	require.NoError(t, err)
	go func() {
		saved <- replaceConfig(t.Context(), namespaceSyncService{syncs: syncs, namespace: namespaces["alpha"]}, gitsync.Config{
			Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "infra/alpha",
		})
	}()
	require.Eventually(t, func() bool {
		if syncs.saves.TryLock() {
			syncs.saves.Unlock()
			return false
		}
		return true
	}, 10*time.Second, 5*time.Millisecond, "the save holds saves while it waits for the lock")
	_, err = namespaceregistry.New(cfg.Paths.DataDir).Create(t.Context(), namespace.CreateInput{Name: "delta"})
	require.NoError(t, err)
	delta, err := persisfile.NewNamespaceSettings(cfg, persisfile.NewServerStores(cfg), "delta")
	require.NoError(t, err)
	store, err = delta.GitSyncStore()
	require.NoError(t, err)
	require.NoError(t, store.Save(t.Context(), &gitsync.Config{
		Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "infra",
	}))
	require.NoError(t, lock.Unlock())
	err = <-saved
	require.ErrorAs(t, err, &validation)
	assert.Contains(t, err.Error(), "namespace delta")

	// Another server saved the default namespace's settings, which this one
	// runs only from its next start. A save here checks against them.
	defaults, err := syncs.defaultStore()
	require.NoError(t, err)
	require.NoError(t, defaults.Save(t.Context(), &gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main"}))
	err = replaceConfig(t.Context(), namespaceSyncService{syncs: syncs, namespace: namespaces["alpha"]}, gitsync.Config{
		Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "wiki",
	})
	require.ErrorAs(t, err, &validation)
	assert.Contains(t, err.Error(), "the default namespace's wiki")
}

// An update starts from the settings stored, not from those this server
// read: a token that another server sharing the data directory rotated
// since is kept when this server changes another field, and this server
// runs the result.
func TestNamespaceSyncsUpdateStored(t *testing.T) {
	settings := gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "ops",
		Auth: gitsync.AuthConfig{Type: gitsync.AuthTypeToken, Token: "old-token"}}
	syncs, namespaces := startNamespaceSyncs(t, &config.Config{}, map[string]*gitsync.Config{"ops": new(settings)})
	svc := namespaceSyncService{syncs: syncs, namespace: namespaces["ops"]}
	running, err := syncs.lookup(namespaces["ops"])
	require.NoError(t, err)
	store, err := running.stores.GitSyncStore()
	require.NoError(t, err)
	rotated := settings
	rotated.Auth.Token = "new-token"
	require.NoError(t, store.Save(t.Context(), &rotated))

	saved, _, err := svc.UpdateConfig(t.Context(), func(cfg *gitsync.Config) error {
		cfg.PushEnabled = true
		return nil
	})
	require.NoError(t, err)
	stored, err := store.Get(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "new-token", stored.Auth.Token)
	assert.True(t, stored.PushEnabled)
	assert.Equal(t, stored, saved)
	current, err := svc.GetConfig(t.Context())
	require.NoError(t, err)
	assert.Equal(t, stored, current)
}

// A namespace that takes over a path git_sync syncs takes its files: git_sync
// removes its copies there before the namespace's first pull, which follows
// at once, and keeps the files it never synced. A save that would lose an unpublished edit is
// refused and names the file. A copy that cannot be removed leaves the save
// done with a warning, and git_sync's status names it until a later pass
// removes it. The namespace's pull keeps a local DAG it never tracked as a
// conflict.
func TestNamespaceSyncsHandoff(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory whose entries the test cannot remove")
	}
	remote := filepath.Join(t.TempDir(), "remote")
	repo, err := git.PlainInit(remote, false)
	require.NoError(t, err)
	require.NoError(t, repo.Storer.SetReference(plumbing.NewSymbolicReference(
		plumbing.HEAD, plumbing.NewBranchReferenceName("main"))))
	wt, err := repo.Worktree()
	require.NoError(t, err)
	for _, file := range []string{"main.yaml", "ops/etl.yaml", "ops/report.yaml", "ops/mine.yaml", "ops/held/audit.yaml"} {
		full := filepath.Join(remote, filepath.FromSlash(file))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte("steps: []\n"), 0o600))
		_, err = wt.Add(file)
		require.NoError(t, err)
	}
	_, err = wt.Commit("add DAGs", &git.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "test@example.com", When: time.Now()},
	})
	require.NoError(t, err)

	cfg := &config.Config{}
	cfg.GitSync = config.GitSyncConfig{Enabled: true, Repository: remote, Branch: "main"}
	// The namespace starts with its sync off, on the same repository and
	// branch, so the save keeps the clone made below.
	off := &gitsync.Config{Repository: remote, Branch: "main", Path: "ops"}
	syncs, namespaces := startNamespaceSyncs(t, cfg, map[string]*gitsync.Config{"ops": off})
	var released []string
	syncs.onRelease = func(_ context.Context, _ namespace.Namespace, removed []string) {
		released = append(released, removed...)
	}
	running, err := syncs.lookup(namespaces["ops"])
	require.NoError(t, err)
	opsPaths := running.stores.Paths
	// Each clone is made beforehand where the sync keeps it.
	for _, dir := range []string{cfg.Paths.DataDir, opsPaths.StateDir} {
		_, err := git.PlainClone(filepath.Join(dir, "gitsync", "repo"), false, &git.CloneOptions{
			URL: remote, ReferenceName: plumbing.NewBranchReferenceName("main"), SingleBranch: true,
		})
		require.NoError(t, err)
	}
	global := gitsync.NewService(gitsync.NewConfigFromGlobal(cfg.GitSync), cfg.Paths.DAGsDir, "", "", cfg.Paths.DataDir,
		gitsync.WithExcludedPaths(syncs.excluded))
	syncs.gitSyncService = global
	_, err = global.Pull(t.Context())
	require.NoError(t, err)
	copyOf := func(file string) string { return filepath.Join(cfg.Paths.DAGsDir, filepath.FromSlash(file)) }
	require.FileExists(t, copyOf("ops/etl.yaml"))
	require.NoError(t, os.WriteFile(copyOf("ops/local.yaml"), []byte("steps: [local]\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(opsPaths.DAGsDir, "mine.yaml"), []byte("steps: [mine]\n"), 0o600))
	_, err = global.GetStatus(t.Context())
	require.NoError(t, err)

	svc := namespaceSyncService{syncs: syncs, namespace: namespaces["ops"]}
	on := *off
	on.Enabled = true
	// A path a pull would refuse hands nothing over.
	absolute := on
	absolute.Path = "/ops"
	err = replaceConfig(t.Context(), svc, absolute)
	var invalid *gitsync.ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Equal(t, "path", invalid.Field)
	assert.FileExists(t, copyOf("ops/etl.yaml"))

	require.NoError(t, os.WriteFile(copyOf("ops/report.yaml"), []byte("steps: [edited]\n"), 0o600))
	err = replaceConfig(t.Context(), svc, on)
	requireAPIError(t, err, http.StatusConflict,
		`the default namespace has unpublished edits to files under "ops" that git_sync syncs: ops/report.yaml; publish or discard them, then save`)
	assert.FileExists(t, copyOf("ops/etl.yaml"))
	stored, err := syncs.read(running.stores)
	require.NoError(t, err)
	assert.False(t, stored.Enabled)

	require.NoError(t, os.WriteFile(copyOf("ops/report.yaml"), []byte("steps: []\n"), 0o600))
	held := copyOf("ops/held")
	require.NoError(t, os.Chmod(held, 0o500))
	t.Cleanup(func() { _ = os.Chmod(held, 0o750) })
	_, warnings, err := svc.UpdateConfig(t.Context(), func(cfg *gitsync.Config) error {
		cfg.Enabled = true
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"the settings are saved, but these files that git_sync synced to the default namespace could not be removed: " +
		"ops/held/audit.yaml (permission denied); delete them, or retry: the next git_sync pull removes those not edited"}, warnings)
	assert.Equal(t, []string{"ops/etl", "ops/mine", "ops/report"}, released)
	for _, file := range []string{"ops/etl.yaml", "ops/report.yaml", "ops/mine.yaml"} {
		assert.NoFileExists(t, copyOf(file))
	}
	assert.FileExists(t, copyOf("ops/local.yaml"), "a file git_sync never synced stays")

	// The namespace pulls at once, though its settings do not pull on start.
	require.Eventually(t, func() bool {
		status, err := svc.GetStatus(t.Context())
		return err == nil && status.LastSyncAt != nil
	}, 10*time.Second, 20*time.Millisecond)
	status, err := svc.GetStatus(t.Context())
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(opsPaths.DAGsDir, "etl.yaml"))
	require.Contains(t, status.Items, "mine")
	assert.Equal(t, gitsync.StatusConflict, status.Items["mine"].Status)
	mine, err := os.ReadFile(filepath.Join(opsPaths.DAGsDir, "mine.yaml")) // #nosec G304 -- the test's own file.
	require.NoError(t, err)
	assert.Equal(t, "steps: [mine]\n", string(mine))

	// The leftover does not hold up git_sync's own pulls.
	_, err = global.Pull(t.Context())
	require.NoError(t, err)
	assert.FileExists(t, copyOf("main.yaml"))
	status, err = global.GetStatus(t.Context())
	require.NoError(t, err)
	require.NotNil(t, status.LastError)
	assert.Contains(t, *status.LastError, "ops/held/audit.yaml; delete them, or retry")
	assert.Equal(t, gitsync.SummaryError, status.Summary)
	require.NoError(t, os.Chmod(held, 0o750))
	status, err = global.GetStatus(t.Context())
	require.NoError(t, err)
	assert.Nil(t, status.LastError)
	assert.NoFileExists(t, copyOf("ops/held/audit.yaml"))
}

// barrierGitSync stands for git_sync's service. A save hands it paths, or
// reads its settings, which waits for its operation in flight;
// barrierGitSync then records the paths an operation starting at that
// moment would leave out.
type barrierGitSync struct {
	gitsync.Service
	excluded func() ([]string, error)
	seen     []string
	released []string
}

func (b *barrierGitSync) GetConfig(context.Context) (*gitsync.Config, error) {
	b.seen, _ = b.excluded()
	return &gitsync.Config{}, nil
}

func (b *barrierGitSync) Release(_ context.Context, paths []string, commit func() error) ([]string, error) {
	b.released = paths
	if err := commit(); err != nil {
		return nil, err
	}
	b.seen, _ = b.excluded()
	return nil, nil
}

// A save applies a namespace's settings at once. A change of repository or
// branch removes the clone and keeps the DAG files; a change of path keeps
// the clone. Settings overlapping another namespace's path of the same
// branch, or that the store refuses, change nothing.
func TestNamespaceSyncsSave(t *testing.T) {
	syncs, namespaces := startNamespaceSyncs(t, &config.Config{}, map[string]*gitsync.Config{
		"ops": nil,
		"web": {Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "web"},
	})
	var saved []string
	syncs.onSave = func(p namespace.Namespace) { saved = append(saved, p.Name) }
	ops := namespaces["ops"]
	svc := namespaceSyncService{syncs: syncs, namespace: ops}
	_, err := svc.Pull(t.Context())
	requireAPIError(t, err, http.StatusServiceUnavailable,
		"git sync is off for namespace ops: an admin sets its repository and turns it on in the namespace's git sync settings")
	// MCP leaves the git items of a change out, as for a server without git sync.
	require.ErrorIs(t, err, gitsync.ErrNotEnabled)

	settings := gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "ops"}
	require.NoError(t, replaceConfig(t.Context(), svc, settings))
	status, err := svc.GetStatus(t.Context())
	require.NoError(t, err)
	assert.True(t, status.Enabled)
	assert.Equal(t, testSyncRepo, status.Repository)
	assert.Equal(t, []string{"ops"}, saved)

	running, err := syncs.lookup(ops)
	require.NoError(t, err)
	paths := running.stores.Paths
	clone := filepath.Join(paths.StateDir, "gitsync", "repo")
	dagFile := filepath.Join(paths.DAGsDir, "etl.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte("steps: []\n"), 0o600))
	require.NoError(t, os.MkdirAll(clone, 0o750))
	settings.Path = "ops/dags"
	require.NoError(t, replaceConfig(t.Context(), svc, settings))
	assert.DirExists(t, clone)
	settings.Branch = "release"
	require.NoError(t, replaceConfig(t.Context(), svc, settings))
	assert.NoDirExists(t, clone)
	assert.FileExists(t, dagFile)

	err = replaceConfig(t.Context(), svc, gitsync.Config{
		Enabled: true, Repository: "https://EXAMPLE.com/acme/dags", Branch: "main", Path: "web/ops",
	})
	var validation *gitsync.ValidationError
	require.ErrorAs(t, err, &validation)
	assert.Contains(t, err.Error(), "namespace web")
	current, err := svc.GetConfig(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "release", current.Branch)
	stored, err := syncs.read(running.stores)
	require.NoError(t, err)
	assert.Equal(t, "release", stored.Branch)

	require.NoError(t, os.MkdirAll(filepath.Join(clone, ".git"), 0o750))
	err = replaceConfig(t.Context(), svc, gitsync.Config{
		Enabled: true, Repository: "https://ci:s3cret@example.com/acme/dags.git", Branch: "main", Path: "ops/dags",
	})
	require.ErrorAs(t, err, &validation)
	assert.DirExists(t, filepath.Join(clone, ".git"), "a refused save keeps the clone")
}

// A save that cannot set aside the clone of the previous branch changes
// nothing and keeps the sync running, so the same save succeeds once the
// clone can go. A save after the namespace's stores were released, as before
// a delete removes its state directory, writes nothing.
func TestNamespaceSyncsSaveFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory whose entries the test cannot remove")
	}
	settings := gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "ops"}
	syncs, namespaces := startNamespaceSyncs(t, &config.Config{}, map[string]*gitsync.Config{"ops": new(settings)})
	svc := namespaceSyncService{syncs: syncs, namespace: namespaces["ops"]}
	running, err := syncs.lookup(namespaces["ops"])
	require.NoError(t, err)
	clones := filepath.Join(running.stores.Paths.StateDir, "gitsync")
	require.NoError(t, os.MkdirAll(filepath.Join(clones, "repo", ".git"), 0o750))
	require.NoError(t, os.Chmod(clones, 0o500))
	t.Cleanup(func() { _ = os.Chmod(clones, 0o750) })

	settings.Branch = "release"
	err = replaceConfig(t.Context(), svc, settings)
	require.ErrorContains(t, err, "the settings did not change")
	current, err := svc.GetConfig(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "main", current.Branch)
	stored, err := syncs.read(running.stores)
	require.NoError(t, err)
	assert.Equal(t, "main", stored.Branch)
	status, err := svc.GetStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "main", status.Branch, "the sync runs with the settings it had")

	require.NoError(t, os.Chmod(clones, 0o750))
	require.NoError(t, replaceConfig(t.Context(), svc, settings))
	assert.NoDirExists(t, filepath.Join(clones, "repo"))

	running.stop()
	settings.Path = "ops/dags"
	err = replaceConfig(t.Context(), svc, settings)
	requireAPIError(t, err, http.StatusServiceUnavailable,
		"the git sync settings of namespace ops have not been read yet; retry in a few seconds, and see the server log if this persists")
	stored, err = syncs.read(running.stores)
	require.NoError(t, err)
	assert.Equal(t, "ops", stored.Path)
}

// A change of git_sync's settings that a namespace's git sync would conflict
// with is refused and leaves git_sync as it was. One that is not is kept
// with the default namespace's settings, so the next start runs it too, and
// a change of repository removes the clone of the previous one.
func TestNamespaceSyncsGitSyncUpdate(t *testing.T) {
	cfg := &config.Config{}
	syncs, namespaces := startNamespaceSyncs(t, cfg, map[string]*gitsync.Config{
		"ops": {Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "wiki"},
	})
	global := gitsync.NewService(&gitsync.Config{}, cfg.Paths.DAGsDir, "", "", cfg.Paths.DataDir)
	checked := checkedGitSync{Service: global, namespaces: syncs}

	err := replaceConfig(t.Context(), checked, gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main"})
	var validation *gitsync.ValidationError
	require.ErrorAs(t, err, &validation)
	assert.Contains(t, err.Error(), "namespace ops")
	current, err := global.GetConfig(t.Context())
	require.NoError(t, err)
	assert.False(t, current.Enabled)

	clone := filepath.Join(cfg.Paths.DataDir, "gitsync", "repo")
	require.NoError(t, os.MkdirAll(filepath.Join(clone, ".git"), 0o750))
	require.NoError(t, replaceConfig(t.Context(), checked, gitsync.Config{
		Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "dags",
	}))
	current, err = global.GetConfig(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "dags", current.Path)
	assert.Equal(t, "dags", readStoredGitSync(t, syncs.defaultStore).Path)
	assert.NoDirExists(t, clone)

	// Another server moved ops to docs, which this server has not heard of
	// and still runs ops in wiki. A save here checks against both.
	ops, err := syncs.lookup(namespaces["ops"])
	require.NoError(t, err)
	store, err := ops.stores.GitSyncStore()
	require.NoError(t, err)
	require.NoError(t, store.Save(t.Context(), &gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "docs"}))
	err = replaceConfig(t.Context(), checked, gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main", Path: "wiki"})
	require.ErrorAs(t, err, &validation)
	assert.Contains(t, err.Error(), "namespace ops")
}

// While config.yaml sets git_sync, a change of its settings through the
// API is refused, so none is lost at the next start.
func TestNamespaceSyncsGitSyncFromConfig(t *testing.T) {
	cfg := &config.Config{GitSync: config.GitSyncConfig{Enabled: true, Repository: testSyncRepo, Branch: "main"}}
	syncs, _ := startNamespaceSyncs(t, cfg, nil)
	global := gitsync.NewService(gitsync.NewConfigFromGlobal(cfg.GitSync), cfg.Paths.DAGsDir, "", "", cfg.Paths.DataDir)
	checked := checkedGitSync{Service: global, namespaces: syncs}

	err := replaceConfig(t.Context(), checked, gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "release"})
	requireAPIError(t, err, http.StatusConflict,
		"git_sync in the server's config.yaml or the DAGU_GITSYNC_* environment variables set the default namespace's git sync; change them there, or remove them to set it in the UI")
	current, err := global.GetConfig(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "main", current.Branch)
}

// While namespaces are off, a change of git_sync's settings through the API
// is kept with the default namespace's settings too, so the next start runs
// it, and is refused while config.yaml sets them.
func TestGitSyncAPIKeepsSettings(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{}
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	defaults, err := persisfile.NewNamespaceSettings(cfg, persisfile.NewServerStores(cfg), namespace.DefaultName)
	require.NoError(t, err)
	newAPI := func(running *gitsync.Config) *gitSyncAPI {
		svc := gitsync.NewService(running, cfg.Paths.DAGsDir, "", "", cfg.Paths.DataDir)
		return &gitSyncAPI{Service: svc, ctx: t.Context(), dataDir: cfg.Paths.DataDir, open: defaults.GitSyncStore}
	}

	stored := newAPI(readStoredGitSync(t, defaults.GitSyncStore))
	require.NoError(t, replaceConfig(t.Context(), stored, gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main"}))
	next := readStoredGitSync(t, defaults.GitSyncStore)
	assert.True(t, next.Enabled)
	assert.Equal(t, testSyncRepo, next.Repository)

	fromConfig := newAPI(gitsync.NewConfigFromGlobal(config.GitSyncConfig{Enabled: true, Repository: testSyncRepo, Branch: "release"}))
	err = replaceConfig(t.Context(), fromConfig, gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main"})
	requireAPIError(t, err, http.StatusConflict,
		"git_sync in the server's config.yaml or the DAGU_GITSYNC_* environment variables set the default namespace's git sync; change them there, or remove them to set it in the UI")
	assert.Equal(t, "main", readStoredGitSync(t, defaults.GitSyncStore).Branch)
}

// A git_sync in config.yaml that is off but names a repository still sets
// the git sync, so the server shows its settings and refuses a change.
func TestGitSyncAPIConfigOff(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{}
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	defaults, err := persisfile.NewNamespaceSettings(cfg, persisfile.NewServerStores(cfg), namespace.DefaultName)
	require.NoError(t, err)
	off := gitsync.NewConfigFromGlobal(config.GitSyncConfig{Repository: testSyncRepo, Branch: "release"})
	svc := initSyncService(t.Context(), cfg, off, nil, nil, nil, &persis.DAGRepository{})
	require.NotNil(t, svc)

	current, err := svc.GetConfig(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "release", current.Branch)
	api := &gitSyncAPI{Service: svc, ctx: t.Context(), dataDir: cfg.Paths.DataDir, open: defaults.GitSyncStore}
	err = replaceConfig(t.Context(), api, gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main"})
	requireAPIError(t, err, http.StatusConflict,
		"git_sync in the server's config.yaml or the DAGU_GITSYNC_* environment variables set the default namespace's git sync; change them there, or remove them to set it in the UI")
}

// A save that the store refuses leaves the clone of the previous repository
// and the settings that ran, and settings that cannot be read keep the
// server from starting without their read-only mode.
func TestGitSyncAPIRefusedSave(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{}
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	defaults, err := persisfile.NewNamespaceSettings(cfg, persisfile.NewServerStores(cfg), namespace.DefaultName)
	require.NoError(t, err)
	running := &gitsync.Config{Enabled: true, Repository: testSyncRepo, Branch: "main"}
	svc := gitsync.NewService(running, cfg.Paths.DAGsDir, "", "", cfg.Paths.DataDir)
	api := &gitSyncAPI{Service: svc, ctx: t.Context(), dataDir: cfg.Paths.DataDir, open: defaults.GitSyncStore}
	clone := filepath.Join(cfg.Paths.DataDir, "gitsync", "repo")
	require.NoError(t, os.MkdirAll(filepath.Join(clone, ".git"), 0o750))

	err = replaceConfig(t.Context(), api, gitsync.Config{Enabled: true, Repository: "https://ops:secret@example.com/acme/other.git", Branch: "main"})
	require.ErrorContains(t, err, "the repository URL carries credentials")
	assert.DirExists(t, clone)
	current, err := svc.GetConfig(t.Context())
	require.NoError(t, err)
	assert.Equal(t, testSyncRepo, current.Repository)

	file := filepath.Join(cfg.Paths.DataDir, "git-sync", "config.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750))
	require.NoError(t, os.WriteFile(file, []byte("{"), 0o600))
	_, err = storedGitSync(t.Context(), defaults.GitSyncStore)
	require.ErrorContains(t, err, "read the git sync settings of the default namespace")
}

// Settings that the UI saves pull when the server starts without a
// schedule, as a namespace's do, and a save starts the sync with them.
func TestGitSyncAPIPullsOnStart(t *testing.T) {
	root := t.TempDir()
	remote := filepath.Join(root, "remote")
	initSyncRemote(t, remote, "main.yaml")
	cfg := &config.Config{}
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	_, err := git.PlainClone(filepath.Join(cfg.Paths.DataDir, "gitsync", "repo"), false, &git.CloneOptions{URL: remote})
	require.NoError(t, err)
	defaults, err := persisfile.NewNamespaceSettings(cfg, persisfile.NewServerStores(cfg), namespace.DefaultName)
	require.NoError(t, err)
	off := gitsync.Config{Repository: remote, Branch: "main"}
	svc := gitsync.NewService(&off, cfg.Paths.DAGsDir, "", "", cfg.Paths.DataDir)
	api := &gitSyncAPI{Service: svc, ctx: t.Context(), dataDir: cfg.Paths.DataDir, open: defaults.GitSyncStore}

	on := off
	on.Enabled, on.AutoSync.OnStartup = true, true
	require.NoError(t, replaceConfig(t.Context(), api, on))
	require.Eventually(t, func() bool {
		status, err := svc.GetStatus(t.Context())
		return err == nil && status.LastSyncCommit != ""
	}, 10*time.Second, 20*time.Millisecond)
	assert.FileExists(t, filepath.Join(cfg.Paths.DAGsDir, "main.yaml"))
}

// initSyncRemote makes a repository at dir, on branch main, with a commit
// of a DAG at each of files.
func initSyncRemote(t *testing.T, dir string, files ...string) {
	t.Helper()
	repo, err := git.PlainInit(dir, false)
	require.NoError(t, err)
	require.NoError(t, repo.Storer.SetReference(plumbing.NewSymbolicReference(
		plumbing.HEAD, plumbing.NewBranchReferenceName("main"))))
	for _, file := range files {
		full := filepath.Join(dir, filepath.FromSlash(file))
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
}

// readStoredGitSync returns the git sync settings that the default namespace
// keeps in the store that open opens.
func readStoredGitSync(t *testing.T, open func() (*store.GitSyncStore, error)) *gitsync.Config {
	t.Helper()
	settings, err := storedGitSync(t.Context(), open)
	require.NoError(t, err)
	return settings
}

// testSyncRepo is a repository the tests never reach: their settings start
// no pull.
const testSyncRepo = "https://example.com/acme/dags.git"

// replaceConfig saves cfg as the settings of svc, whatever they were.
func replaceConfig(ctx context.Context, svc apiv1.SyncService, cfg gitsync.Config) error {
	_, _, err := svc.UpdateConfig(ctx, func(current *gitsync.Config) error {
		*current = cfg
		return nil
	})
	return err
}

// startNamespaceSyncs runs the git syncs of an install with cfg's git_sync
// and a namespace of each name in settings, which has those git sync
// settings when not nil. It returns, with the namespaces by name, once every
// namespace's settings are read.
func startNamespaceSyncs(t *testing.T, cfg *config.Config, settings map[string]*gitsync.Config) (*namespaceSyncs, map[string]namespace.Namespace) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	root := t.TempDir()
	cfg.NamespacesEnabled = true
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.NamespacesDir = filepath.Join(root, "dags", "namespaces")
	server := persisfile.NewServerStores(cfg)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	_, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	namespaces := make(map[string]namespace.Namespace, len(settings))
	for name, saved := range settings {
		namespaces[name], err = registry.Create(ctx, namespace.CreateInput{Name: name})
		require.NoError(t, err)
		paths, err := cfg.NamespacePaths(name)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(paths.DAGsDir, 0o750))
		if saved == nil {
			continue
		}
		stores, err := persisfile.NewNamespaceSettings(cfg, server, name)
		require.NoError(t, err)
		store, err := stores.GitSyncStore()
		require.NoError(t, err)
		require.NoError(t, store.Save(ctx, saved))
	}

	open := func(ctx context.Context, p namespace.Namespace) (*persisfile.NamespaceStores, error) {
		return persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
	}
	defaults, err := open(ctx, namespace.Namespace{Name: namespace.DefaultName})
	require.NoError(t, err)
	cache := persisfile.NewNamespaceStoreCache(registry, defaults, open, server.NamespaceReleases)
	cacheDone := make(chan struct{})
	go func() {
		defer close(cacheDone)
		cache.Run(ctx)
	}()
	gitSync := gitsync.NewConfigFromGlobal(cfg.GitSync)
	if !cfg.GitSync.IsSet() {
		gitSync = readStoredGitSync(t, defaults.GitSyncStore)
	}
	syncs := newNamespaceSyncs(ctx, cfg, cache, gitSync, defaults.GitSyncStore)
	syncs.follow(nil)
	t.Cleanup(func() {
		syncs.stop()
		cancel()
		<-cacheDone
	})
	require.Eventually(t, func() bool {
		syncs.mu.Lock()
		defer syncs.mu.Unlock()
		return syncs.known && len(syncs.running) == len(settings)
	}, 10*time.Second, 20*time.Millisecond)
	return syncs, namespaces
}

// requireAPIError requires err to be an API error with status and message.
func requireAPIError(t *testing.T, err error, status int, message string) {
	t.Helper()
	var apiErr *apiv1.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, status, apiErr.HTTPStatus)
	assert.Equal(t, message, apiErr.Message)
}
