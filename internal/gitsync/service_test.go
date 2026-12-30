// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- Test helpers ---

var (
	testCfgReadOnly  = &Config{Enabled: true, Repository: "r", Branch: "main"}
	testCfgReadWrite = &Config{Enabled: true, Repository: "r", Branch: "main", PushEnabled: true}
	testCfgPushOff   = &Config{Enabled: true, Repository: "r", Branch: "main", PushEnabled: false}
)

// newTestService creates a service with temp directories for testing.
func newTestService(t *testing.T, cfg *Config) (*serviceImpl, string) {
	t.Helper()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	dataDir := filepath.Join(tempDir, "data")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))
	require.NoError(t, os.MkdirAll(dataDir, 0755))
	svc := NewService(cfg, dagsDir, filepath.Join(dagsDir, wikiDir), "", dataDir)
	return svc.(*serviceImpl), dagsDir
}

// An auto-sync interval too long for a duration, as a setting saved before
// the API bounded it may hold, must not crash the server when the sync
// starts: Start creates the ticker in the loop that Stop waits for.
func TestService_StartWithOverlongInterval(t *testing.T) {
	t.Parallel()
	cfg := &Config{Enabled: true, Repository: "r", Branch: "main",
		AutoSync: AutoSyncConfig{Enabled: true, Interval: math.MaxInt}}
	impl, _ := newTestService(t, cfg)

	require.NoError(t, impl.Start(t.Context()))
	require.NoError(t, impl.Stop())
}

// UpdateConfig ends the auto sync of the settings it replaces, also one
// that a start in flight began after the caller's Stop, so the next Start
// runs the new settings instead of finding the old loop running.
func TestService_UpdateConfigEndsAutoSync(t *testing.T) {
	t.Parallel()
	cfg := &Config{Enabled: true, Repository: "r", Branch: "main",
		AutoSync: AutoSyncConfig{Enabled: true, Interval: 3600}}
	impl, _ := newTestService(t, cfg)
	require.NoError(t, impl.Start(t.Context()))

	next := *cfg
	next.AutoSync.Interval = 60
	require.NoError(t, impl.UpdateConfig(t.Context(), &next))
	ended := make(chan struct{})
	go func() {
		impl.loops.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the auto sync of the replaced settings still runs")
	}
	require.NoError(t, impl.Start(t.Context()))
	require.NoError(t, impl.Stop())
}

// A change of repository replaces the clone whole: a clone that cannot be
// moved aside stays as it is, and the change is refused.
func TestService_UpdateConfigKeepsCloneOnFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory the process cannot write")
	}
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadOnly)
	clone := impl.gitClient.repoPath
	head := filepath.Join(clone, ".git", "HEAD")
	require.NoError(t, os.MkdirAll(filepath.Dir(head), 0o750))
	require.NoError(t, os.WriteFile(head, []byte("ref: refs/heads/main\n"), 0o600))
	require.NoError(t, os.Chmod(filepath.Dir(clone), 0o500))
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(clone), 0o750) })

	next := *testCfgReadOnly
	next.Repository = "other"
	require.Error(t, impl.UpdateConfig(t.Context(), &next))
	assert.FileExists(t, head)
	current, err := impl.GetConfig(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "r", current.Repository)

	require.NoError(t, os.Chmod(filepath.Dir(clone), 0o750))
	require.NoError(t, impl.UpdateConfig(t.Context(), &next))
	assert.NoDirExists(t, clone)
	assert.NoDirExists(t, clone+".previous")
}

func TestSelectRepoWikiDirCompatibility(t *testing.T) {
	repoDir := t.TempDir()
	service := &serviceImpl{
		cfg:       &Config{},
		gitClient: NewGitClient(&Config{}, repoDir),
	}

	selected, err := service.selectRepoWikiDir()
	require.NoError(t, err)
	assert.Equal(t, wikiDir, selected)

	require.NoError(t, os.Mkdir(filepath.Join(repoDir, legacyDocsDir), 0o750))
	selected, err = service.selectRepoWikiDir()
	require.NoError(t, err)
	assert.Equal(t, legacyDocsDir, selected)

	require.NoError(t, os.Mkdir(filepath.Join(repoDir, wikiDir), 0o750))
	_, err = service.selectRepoWikiDir()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "both")
}

// --- Pre-existing tests ---

func TestService_GetStatus(t *testing.T) {
	t.Parallel()
	cfg := &Config{
		Enabled:    true,
		Repository: "host.com/org/repo",
		Branch:     "main",
	}
	impl, _ := newTestService(t, cfg)

	status, err := impl.GetStatus(context.Background())
	require.NoError(t, err)

	require.True(t, status.Enabled)
	require.Equal(t, cfg.Repository, status.Repository)
	require.Equal(t, cfg.Branch, status.Branch)
}

func TestService_GetStatusAdoptsLegacyDocsDirectory(t *testing.T) {
	t.Parallel()

	impl, dagsDir := newTestService(t, &Config{
		Enabled:    true,
		Repository: "host.com/org/repo",
		Branch:     "main",
	})
	require.NoError(t, os.MkdirAll(filepath.Join(impl.gitClient.repoPath, legacyDocsDir), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(dagsDir, wikiDir), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, wikiDir, "runbook.md"), []byte("# Runbook\n"), 0o600))

	status, err := impl.GetStatus(context.Background())
	require.NoError(t, err)
	require.Contains(t, status.Items, "docs/runbook")
	assert.Equal(t, StatusUntracked, status.Items["docs/runbook"].Status)
}

func TestService_StatusReadsAreConcurrentSafe(t *testing.T) {
	t.Parallel()

	impl, dagsDir := newTestService(t, &Config{
		Enabled:    true,
		Repository: "host.com/org/repo",
		Branch:     "main",
	})
	content := []byte("steps: []\n")
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "concurrent.yml"), content, 0600))
	require.NoError(t, impl.stateManager.Save(&State{
		Version: 1,
		Items: map[string]*SyncItemState{
			"concurrent": {
				Status:         StatusSynced,
				LastSyncedHash: ComputeContentHash(content),
				LocalHash:      ComputeContentHash(content),
			},
		},
	}))

	const readerCount = 12
	errCh := make(chan error, readerCount)
	var wg sync.WaitGroup
	for reader := range readerCount {
		wg.Go(func() {
			var err error
			switch reader % 3 {
			case 0:
				_, err = impl.GetStatus(context.Background())
			case 1:
				_, err = impl.GetSyncItemStatus(context.Background(), "concurrent")
			case 2:
				_, err = impl.GetSyncItemDiff(context.Background(), "concurrent")
			}
			errCh <- err
		})
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		require.NoError(t, err)
	}

	dagStatus, err := impl.GetSyncItemStatus(context.Background(), "concurrent")
	require.NoError(t, err)
	dagStatus.Status = StatusConflict

	overallStatus, err := impl.GetStatus(context.Background())
	require.NoError(t, err)
	assert.Equal(t, StatusSynced, overallStatus.Items["concurrent"].Status)
	overallStatus.Items["concurrent"].Status = StatusConflict

	freshStatus, err := impl.GetSyncItemStatus(context.Background(), "concurrent")
	require.NoError(t, err)
	assert.Equal(t, StatusSynced, freshStatus.Status)
	assert.Equal(t, dagYMLExtension, freshStatus.FileExtension)
}

func TestIsBinaryReader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content []byte
		binary  bool
	}{
		{name: "text", content: []byte("hello, 世界\n")},
		{name: "nul", content: []byte("hello\x00world"), binary: true},
		{name: "invalid UTF-8", content: []byte{0xff}, binary: true},
		{name: "replacement rune", content: []byte("\ufffd")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			binary, err := isBinaryReader(iotest.OneByteReader(bytes.NewReader(tc.content)))

			require.NoError(t, err)
			assert.Equal(t, tc.binary, binary)
		})
	}

	readErr := errors.New("read past binary marker")
	binary, err := isBinaryReader(io.MultiReader(
		bytes.NewReader([]byte{0}),
		iotest.ErrReader(readErr),
	))
	require.NoError(t, err)
	assert.True(t, binary)
}

func TestService_PathHelpers(t *testing.T) {
	s := &serviceImpl{
		cfg: &Config{
			Path: "subdir",
		},
	}

	// Test filePathToDAGID
	dagID := s.filePathToDAGID(filepath.Join("subdir", "my_dag.yaml"))
	require.Equal(t, "my_dag", dagID)
}

func TestScanLocalItems(t *testing.T) {
	tempDir := t.TempDir()
	wikiPath := filepath.Join(tempDir, "wiki-root")

	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "README.md"), []byte("# readme"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "my-dag.yaml"), []byte("steps: []"), 0600))
	require.NoError(t, os.MkdirAll(filepath.Join(wikiPath, "operations"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(wikiPath, "operations", "deploy.MD"), []byte("# Deploy"), 0600))

	s := &serviceImpl{
		dagsDir:     tempDir,
		wikiDir:     wikiPath,
		repoWikiDir: wikiDir,
		cfg:         &Config{},
	}

	state := &State{Items: make(map[string]*SyncItemState)}
	err := s.scanLocalItems(state)
	require.NoError(t, err)

	require.Len(t, state.Items, 2)
	assert.Contains(t, state.Items, "my-dag")
	assert.Equal(t, SyncItemKindWikiPage, state.Items["wiki/operations/deploy"].Kind)
	assert.Equal(t, ".MD", state.Items["wiki/operations/deploy"].FileExtension)

	localPath, err := s.safeDAGIDToFilePath("wiki/operations/deploy", ".MD")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(wikiPath, "operations", "deploy.MD"), localPath)
}

func TestScanLocalWikiPageAssets(t *testing.T) {
	tempDir := t.TempDir()
	wikiPath := filepath.Join(tempDir, "wiki-root")

	assetDir := filepath.Join(wikiPath, ".attachments", "guides", "deploy")
	require.NoError(t, os.MkdirAll(assetDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(assetDir, "logo.png"), []byte{0x89, 'P', 'N', 'G'}, 0600))
	// A markdown-named file inside the asset subtree is neither a Wiki page
	// nor an asset because Markdown is a reserved extension.
	require.NoError(t, os.WriteFile(filepath.Join(assetDir, "evil.md"), []byte("# evil"), 0600))
	// Files placed directly under .attachments have no Wiki page segment.
	require.NoError(t, os.WriteFile(filepath.Join(wikiPath, ".attachments", "stray.png"), []byte("x"), 0600))

	s := &serviceImpl{
		dagsDir:     tempDir,
		wikiDir:     wikiPath,
		repoWikiDir: wikiDir,
		cfg:         &Config{},
	}

	state := &State{Items: make(map[string]*SyncItemState)}
	require.NoError(t, s.scanLocalItems(state))

	require.Len(t, state.Items, 1)
	item := state.Items["wiki/.attachments/guides/deploy/logo.png"]
	require.NotNil(t, item)
	assert.Equal(t, SyncItemKindWikiPageAsset, item.Kind)
	assert.Equal(t, StatusUntracked, item.Status)
	assert.Empty(t, item.FileExtension)

	localPath, err := s.safeDAGIDToFilePath("wiki/.attachments/guides/deploy/logo.png", "")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(assetDir, "logo.png"), localPath)
}

func TestSyncItemKindForIDAssets(t *testing.T) {
	t.Parallel()

	assert.Equal(t, SyncItemKindWikiPageAsset, SyncItemKindForID("wiki/.attachments/guides/deploy/logo.png"))
	assert.Equal(t, SyncItemKindWikiPage, SyncItemKindForID("wiki/guides/deploy"))
	assert.Equal(t, SyncItemKindWikiPageAsset, SyncItemKindForID("docs/.attachments/guides/deploy/logo.png"))
	assert.Equal(t, SyncItemKindWikiPage, SyncItemKindForID("docs/guides/deploy"))
	assert.Equal(t, SyncItemKindDAG, SyncItemKindForID("my-dag"))
	// A page that happens to be named .attachments.md is not an asset.
	assert.Equal(t, SyncItemKindWikiPage, SyncItemKindForID("wiki/.attachments"))
}

func TestSyncItemKindForIDCalendars(t *testing.T) {
	t.Parallel()

	assert.Equal(t, SyncItemKindCalendar, SyncItemKindForID("calendars/jp-banking"))
	// Only a valid calendar name directly in the folder is a calendar file.
	assert.Equal(t, SyncItemKindDAG, SyncItemKindForID("calendars/nested/jp"))
	assert.Equal(t, SyncItemKindDAG, SyncItemKindForID("calendars/jp.banking"))
	assert.Equal(t, SyncItemKindDAG, SyncItemKindForID("calendars"))
}

func TestScanLocalCalendars(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	calendarsPath := filepath.Join(tempDir, "calendars-root")
	require.NoError(t, os.MkdirAll(filepath.Join(calendarsPath, "nested"), 0755))
	for _, name := range []string{"jp.yaml", "notes.yml", "jp.banking.yaml", filepath.Join("nested", "x.yaml")} {
		require.NoError(t, os.WriteFile(filepath.Join(calendarsPath, name), []byte("holidays: []\n"), 0600))
	}

	s := &serviceImpl{
		dagsDir:      tempDir,
		wikiDir:      filepath.Join(tempDir, "wiki"),
		repoWikiDir:  wikiDir,
		calendarsDir: calendarsPath,
		cfg:          &Config{},
	}
	state := &State{Items: make(map[string]*SyncItemState)}
	require.NoError(t, s.scanLocalItems(state))

	require.Len(t, state.Items, 1)
	item := state.Items["calendars/jp"]
	require.NotNil(t, item)
	assert.Equal(t, SyncItemKindCalendar, item.Kind)
	assert.Equal(t, StatusUntracked, item.Status)
	assert.Equal(t, ".yaml", item.FileExtension)
}

// Calendars live outside the DAGs directory, so they are listed even before
// that directory exists.
func TestScanLocalCalendarsWithoutDAGsDir(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	calendarsPath := filepath.Join(tempDir, "calendars")
	require.NoError(t, os.MkdirAll(calendarsPath, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(calendarsPath, "jp.yaml"), []byte("holidays: []\n"), 0600))

	dagsDir := filepath.Join(tempDir, "dags")
	s := &serviceImpl{
		dagsDir:      dagsDir,
		wikiDir:      filepath.Join(dagsDir, "wiki"),
		repoWikiDir:  wikiDir,
		calendarsDir: calendarsPath,
		cfg:          &Config{},
	}
	state := &State{Items: make(map[string]*SyncItemState)}
	require.NoError(t, s.scanLocalItems(state))

	require.Contains(t, state.Items, "calendars/jp")
	assert.Equal(t, StatusUntracked, state.Items["calendars/jp"].Status)
}

func TestIsValidAssetItemID(t *testing.T) {
	t.Parallel()

	assert.True(t, isValidAssetItemID("wiki/.attachments/guides/deploy/logo.png"))
	assert.True(t, isValidAssetItemID("docs/.attachments/guides/deploy/logo.png"))
	assert.True(t, isValidAssetItemID("wiki/.attachments/page/image with space.jpg"))

	// No Wiki page segment.
	assert.False(t, isValidAssetItemID("wiki/.attachments/logo.png"))
	// Reserved extensions.
	assert.False(t, isValidAssetItemID("wiki/.attachments/page/evil.md"))
	assert.False(t, isValidAssetItemID("wiki/.attachments/page/flow.yaml"))
	// Invalid page segment (leading dot) and invalid file name.
	assert.False(t, isValidAssetItemID("wiki/.attachments/.hidden/logo.png"))
	assert.False(t, isValidAssetItemID("wiki/.attachments/page/.hidden"))
	// Not under the asset prefix at all.
	assert.False(t, isValidAssetItemID("wiki/guides/deploy"))
}

func TestNormalizeTrackedItemsKeepsAssetKind(t *testing.T) {
	t.Parallel()

	state := &State{Items: map[string]*SyncItemState{
		"wiki/.attachments/page/logo.png": {Kind: SyncItemKindWikiPageAsset, Status: StatusSynced},
		"wiki/guides/deploy":              {Kind: SyncItemKindWikiPage, Status: StatusSynced},
		"scripts/run.sh":                  {Kind: SyncItemKindFile, Status: StatusSynced},
		"calendars/jp":                    {Kind: SyncItemKindCalendar, Status: StatusSynced},
		"bogus":                           {Kind: SyncItemKind("mystery"), Status: StatusSynced},
	}}
	normalizeTrackedItems(state)

	require.Contains(t, state.Items, "wiki/.attachments/page/logo.png")
	assert.Equal(t, SyncItemKindWikiPageAsset, state.Items["wiki/.attachments/page/logo.png"].Kind)
	assert.Equal(t, SyncItemKindFile, state.Items["scripts/run.sh"].Kind)
	assert.Equal(t, SyncItemKindCalendar, state.Items["calendars/jp"].Kind)
	assert.NotContains(t, state.Items, "bogus")
}

// A record without a kind predates calendar items, when a calendars/ ID
// named a DAG. Keeping that kind lets a pull move the DAG copy aside.
func TestNormalizeTrackedItemsInfersLegacyKinds(t *testing.T) {
	t.Parallel()

	state := &State{Items: map[string]*SyncItemState{
		"calendars/jp":  {Status: StatusSynced},
		"wiki/guides/a": {Status: StatusSynced},
	}}
	normalizeTrackedItems(state)

	assert.Equal(t, SyncItemKindDAG, state.Items["calendars/jp"].Kind)
	assert.Equal(t, SyncItemKindWikiPage, state.Items["wiki/guides/a"].Kind)
}

func TestIsSyncableRepoFile(t *testing.T) {
	t.Parallel()

	assert.True(t, isSyncableRepoFile("workflow.yml", "workflow"))
	assert.True(t, isSyncableRepoFile("wiki/operations/deploy.md", "wiki/operations/deploy"))
	assert.False(t, isSyncableRepoFile("README.md", "README"))

	// Attachments: any valid name syncs, invalid locations and reserved
	// extensions never do — even as wiki.
	assert.True(t, isSyncableRepoFile(
		"wiki/.attachments/guides/deploy/logo.png", "wiki/.attachments/guides/deploy/logo.png"))
	assert.False(t, isSyncableRepoFile(
		"wiki/.attachments/guides/deploy/evil.md", "wiki/.attachments/guides/deploy/evil.md"))
	assert.False(t, isSyncableRepoFile(
		"wiki/.attachments/stray.png", "wiki/.attachments/stray.png"))
}

func TestResolvePublishTargets(t *testing.T) {
	t.Parallel()

	now := time.Now()
	baseState := &State{
		Items: map[string]*SyncItemState{
			"alpha":    {Status: StatusModified, ModifiedAt: &now},
			"beta":     {Status: StatusUntracked, ModifiedAt: &now},
			"synced":   {Status: StatusSynced, LastSyncedAt: &now},
			"conflict": {Status: StatusConflict, ConflictDetectedAt: &now},
		},
	}

	s := &serviceImpl{}

	t.Run("returns sorted unique publishable IDs", func(t *testing.T) {
		targets, _, err := s.resolvePublishTargets(baseState, []string{"beta", "alpha", "beta"}, nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"alpha", "beta"}, targets)
	})

	t.Run("rejects empty dagIds", func(t *testing.T) {
		_, _, err := s.resolvePublishTargets(baseState, nil, nil)
		require.Error(t, err)
		var validationErr *ValidationError
		require.ErrorAs(t, err, &validationErr)
		assert.Equal(t, "dagIds", validationErr.Field)
	})

	t.Run("rejects unknown dag", func(t *testing.T) {
		_, _, err := s.resolvePublishTargets(baseState, []string{"missing"}, nil)
		require.Error(t, err)
		var validationErr *ValidationError
		require.ErrorAs(t, err, &validationErr)
		assert.Contains(t, validationErr.Message, "not tracked")
	})

	t.Run("rejects synced dag", func(t *testing.T) {
		_, _, err := s.resolvePublishTargets(baseState, []string{"synced"}, nil)
		require.Error(t, err)
		var validationErr *ValidationError
		require.ErrorAs(t, err, &validationErr)
		assert.Contains(t, validationErr.Message, "no local changes")
	})

	t.Run("rejects conflict dag", func(t *testing.T) {
		_, _, err := s.resolvePublishTargets(baseState, []string{"conflict"}, nil)
		require.Error(t, err)
		var validationErr *ValidationError
		require.ErrorAs(t, err, &validationErr)
		assert.Contains(t, validationErr.Message, "has conflicts")
	})
}

func TestSafeDAGIDPathValidation(t *testing.T) {
	t.Parallel()

	s := &serviceImpl{
		dagsDir: "/dags",
		cfg:     &Config{Path: "subdir"},
		gitClient: &GitClient{
			repoPath: "/repo",
		},
	}

	t.Run("valid regular DAG path", func(t *testing.T) {
		path, err := s.safeDAGIDToFilePath("my-dag", dagYAMLExtension)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join("/dags", "my-dag.yaml"), path)
	})

	t.Run("valid nested DAG path", func(t *testing.T) {
		path, err := s.safeDAGIDToRepoPath("reports/monthly", dagYAMLExtension)
		require.NoError(t, err)
		assert.Equal(t, "subdir/reports/monthly.yaml", path)
	})

	t.Run("preserves short YAML extension", func(t *testing.T) {
		path, err := s.safeDAGIDToRepoPath("reports/monthly", dagYMLExtension)
		require.NoError(t, err)
		assert.Equal(t, "subdir/reports/monthly.yml", path)
	})

	t.Run("uses markdown extension for Wiki pages", func(t *testing.T) {
		path, err := s.safeDAGIDToRepoPath("wiki/operations/deploy", wikiPageExtension)
		require.NoError(t, err)
		assert.Equal(t, "subdir/wiki/operations/deploy.md", path)
	})

	t.Run("valid repo file path", func(t *testing.T) {
		path, err := s.safeRepoPathToFilePath("subdir/my-dag.yaml")
		require.NoError(t, err)
		assert.Equal(t, filepath.Join("/repo", "subdir", "my-dag.yaml"), path)
	})

	t.Run("normalizes backslash separators", func(t *testing.T) {
		path, err := s.safeDAGIDToRepoPath(`reports\monthly`, dagYAMLExtension)
		require.NoError(t, err)
		assert.Equal(t, "subdir/reports/monthly.yaml", path)
	})

	t.Run("rejects traversal DAG ID", func(t *testing.T) {
		_, err := s.safeDAGIDToFilePath("../etc/passwd", dagYAMLExtension)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidDAGID)
	})

	t.Run("rejects absolute DAG ID", func(t *testing.T) {
		_, err := s.safeDAGIDToRepoPath("/tmp/file", dagYAMLExtension)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidDAGID)
	})

	t.Run("rejects traversal repo file path", func(t *testing.T) {
		_, err := s.safeRepoPathToFilePath("../outside.yaml")
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidDAGID)
	})

	t.Run("rejects non-canonical DAG ID", func(t *testing.T) {
		_, _, err := s.resolvePublishTargets(
			&State{Items: map[string]*SyncItemState{"a/b": {Status: StatusModified}}},
			[]string{"a/./b"},
			nil,
		)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidDAGID)
	})
}

// --- Phase 1: Reconciliation tests ---

func TestReconcile_SyncedFileDeleted(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	now := time.Now()
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:         StatusSynced,
			BaseCommit:     "abc123",
			LastSyncedHash: "sha256:aaa",
			LastSyncedAt:   &now,
			LocalHash:      "sha256:aaa",
		},
	}}

	// File does NOT exist on disk — should transition to missing
	changed := s.reconcile(context.Background(), state, map[string]string{})
	require.True(t, changed)

	ds := state.Items["my-dag"]
	assert.Equal(t, StatusMissing, ds.Status)
	assert.Equal(t, "synced", ds.PreviousStatus)
	assert.NotNil(t, ds.MissingAt)
}

func TestReconcile_ModifiedFileDeleted(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	now := time.Now()
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:         StatusModified,
			BaseCommit:     "abc123",
			LastSyncedHash: "sha256:aaa",
			LocalHash:      "sha256:bbb",
			ModifiedAt:     &now,
		},
	}}

	changed := s.reconcile(context.Background(), state, map[string]string{})
	require.True(t, changed)

	ds := state.Items["my-dag"]
	assert.Equal(t, StatusMissing, ds.Status)
	assert.Equal(t, "modified", ds.PreviousStatus)
	assert.NotNil(t, ds.MissingAt)
}

func TestReconcile_ConflictFileDeleted(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	now := time.Now()
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:             StatusConflict,
			BaseCommit:         "abc123",
			LastSyncedHash:     "sha256:aaa",
			LocalHash:          "sha256:bbb",
			ConflictDetectedAt: &now,
		},
	}}

	changed := s.reconcile(context.Background(), state, map[string]string{})
	require.True(t, changed)

	ds := state.Items["my-dag"]
	assert.Equal(t, StatusMissing, ds.Status)
	assert.Equal(t, "conflict", ds.PreviousStatus)
	assert.NotNil(t, ds.MissingAt)
}

func TestReconcile_MissingFileReappears_Synced(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	// Write file matching LastSyncedHash
	content := []byte("steps: []")
	hash := ComputeContentHash(content)
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "my-dag.yaml"), content, 0600))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	missingAt := time.Now().Add(-time.Hour)
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:         StatusMissing,
			BaseCommit:     "abc123",
			LastSyncedHash: hash,
			LocalHash:      "",
			PreviousStatus: "synced",
			MissingAt:      &missingAt,
		},
	}}

	changed := s.reconcile(context.Background(), state, map[string]string{})
	require.True(t, changed)

	ds := state.Items["my-dag"]
	assert.Equal(t, StatusSynced, ds.Status)
	assert.Equal(t, hash, ds.LocalHash)
	assert.Empty(t, ds.PreviousStatus)
	assert.Nil(t, ds.MissingAt)
}

func TestReconcile_MissingFileReappears_Modified(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	// Write file with different content
	content := []byte("steps: [new-stuff]")
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "my-dag.yaml"), content, 0600))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	missingAt := time.Now().Add(-time.Hour)
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:         StatusMissing,
			BaseCommit:     "abc123",
			LastSyncedHash: "sha256:old-hash",
			LocalHash:      "",
			PreviousStatus: "synced",
			MissingAt:      &missingAt,
		},
	}}

	changed := s.reconcile(context.Background(), state, map[string]string{})
	require.True(t, changed)

	ds := state.Items["my-dag"]
	assert.Equal(t, StatusModified, ds.Status)
	assert.Equal(t, ComputeContentHash(content), ds.LocalHash)
	assert.NotNil(t, ds.ModifiedAt)
	assert.Empty(t, ds.PreviousStatus)
	assert.Nil(t, ds.MissingAt)
}

func TestReconcile_UntrackedFileDeleted(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	now := time.Now()
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:     StatusUntracked,
			LocalHash:  "sha256:aaa",
			ModifiedAt: &now,
		},
	}}

	changed := s.reconcile(context.Background(), state, map[string]string{})
	require.True(t, changed)

	// Entry should be removed entirely
	assert.NotContains(t, state.Items, "my-dag")
}

func TestReconcile_SyncedFileStillExists(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	// File exists on disk
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "my-dag.yaml"), []byte("steps: []"), 0600))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	now := time.Now()
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:         StatusSynced,
			BaseCommit:     "abc123",
			LastSyncedHash: "sha256:aaa",
			LastSyncedAt:   &now,
			LocalHash:      "sha256:aaa",
		},
	}}

	changed := s.reconcile(context.Background(), state, map[string]string{})
	require.False(t, changed)

	ds := state.Items["my-dag"]
	assert.Equal(t, StatusSynced, ds.Status)
}

func TestReconcile_BackwardCompatibility(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	dataDir := filepath.Join(tempDir, "data")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))
	require.NoError(t, os.MkdirAll(dataDir, 0755))

	// Write file on disk
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "my-dag.yaml"), []byte("steps: []"), 0600))

	svc := NewService(&Config{
		Enabled:    true,
		Repository: "host.com/org/repo",
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, legacyDocsDir), "", dataDir)
	impl := svc.(*serviceImpl)

	// Save old state without PreviousStatus/MissingAt fields
	now := time.Now()
	oldState := &State{
		Version: 1,
		Items: map[string]*SyncItemState{
			"my-dag": {
				Status:         StatusSynced,
				BaseCommit:     "abc123",
				LastSyncedHash: ComputeContentHash([]byte("steps: []")),
				LastSyncedAt:   &now,
				LocalHash:      ComputeContentHash([]byte("steps: []")),
			},
		},
	}
	require.NoError(t, impl.stateManager.Save(oldState))

	// Load and verify — no fields should be populated
	loaded, err := impl.stateManager.Load()
	require.NoError(t, err)
	ds := loaded.Items["my-dag"]
	assert.Empty(t, ds.PreviousStatus)
	assert.Nil(t, ds.MissingAt)
}

func TestStateManagerLoadIgnoresNullItems(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	stateDir := filepath.Join(dataDir, "gitsync")
	require.NoError(t, os.MkdirAll(stateDir, 0755))
	require.NoError(t, os.WriteFile(
		filepath.Join(stateDir, "state.json"),
		[]byte(`{"version":1,"dags":{"invalid":null}}`),
		0600,
	))

	state, err := NewStateManager(dataDir).Load()
	require.NoError(t, err)
	assert.NotContains(t, state.Items, "invalid")
}

func TestStatusCounts_IncludesMissing(t *testing.T) {
	t.Parallel()

	dags := map[string]*SyncItemState{
		"a": {Status: StatusSynced},
		"b": {Status: StatusModified},
		"c": {Status: StatusUntracked},
		"d": {Status: StatusConflict},
		"e": {Status: StatusMissing},
		"f": {Status: StatusMissing},
	}

	counts := computeStatusCounts(dags)
	assert.Equal(t, 1, counts.Synced)
	assert.Equal(t, 1, counts.Modified)
	assert.Equal(t, 1, counts.Untracked)
	assert.Equal(t, 1, counts.Conflict)
	assert.Equal(t, 2, counts.Missing)
}

func TestSummaryPriority_MissingBetweenConflictAndPending(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Enabled:    true,
		Repository: "host.com/org/repo",
		Branch:     "main",
	}

	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	dataDir := filepath.Join(tempDir, "data")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))
	require.NoError(t, os.MkdirAll(dataDir, 0755))

	svc := NewService(cfg, dagsDir, filepath.Join(dagsDir, legacyDocsDir), "", dataDir)
	impl := svc.(*serviceImpl)

	t.Run("missing overrides pending", func(t *testing.T) {
		now := time.Now()
		state := &State{
			Version: 1,
			Items: map[string]*SyncItemState{
				"a": {Status: StatusMissing, PreviousStatus: "synced", MissingAt: &now},
			},
		}
		require.NoError(t, impl.stateManager.Save(state))

		status, err := svc.GetStatus(context.Background())
		require.NoError(t, err)
		assert.Equal(t, SummaryMissing, status.Summary)
	})

	t.Run("conflict overrides missing", func(t *testing.T) {
		// Create conflict file on disk so reconcile doesn't transition it to missing
		require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "b.yaml"), []byte("conflict content"), 0600))

		now := time.Now()
		state := &State{
			Version: 1,
			Items: map[string]*SyncItemState{
				"a": {Status: StatusMissing, PreviousStatus: "synced", MissingAt: &now},
				"b": {Status: StatusConflict, ConflictDetectedAt: &now},
			},
		}
		require.NoError(t, impl.stateManager.Save(state))

		status, err := svc.GetStatus(context.Background())
		require.NoError(t, err)
		assert.Equal(t, SummaryConflict, status.Summary)
	})
}

// --- Phase 2: Stat-before-hash tests ---

func TestStatCacheUnchanged(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	content := []byte("steps: []")
	filePath := filepath.Join(dagsDir, "my-dag.yaml")
	require.NoError(t, os.WriteFile(filePath, content, 0600))
	mtime := time.Now().Add(-2 * statCacheRacyWindow)
	require.NoError(t, os.Chtimes(filePath, mtime, mtime))

	fi, err := os.Stat(filePath)
	require.NoError(t, err)

	hash := ComputeContentHash(content)
	modTime := fi.ModTime()
	size := fi.Size()

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:          StatusSynced,
			LastSyncedHash:  hash,
			LocalHash:       hash,
			LastStatModTime: &modTime,
			LastStatSize:    &size,
		},
	}}

	// Stable metadata permits the unchanged file to use the cache.
	assert.True(t, statMatchesCache(state.Items["my-dag"], fi))
	changed := s.refreshLocalHashes(state, time.Now(), map[string]string{})
	require.False(t, changed)
	assert.Equal(t, StatusSynced, state.Items["my-dag"].Status)
}

func TestStatCacheChanged(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	originalContent := []byte("steps: []")
	filePath := filepath.Join(dagsDir, "my-dag.yaml")
	require.NoError(t, os.WriteFile(filePath, originalContent, 0600))

	fi, err := os.Stat(filePath)
	require.NoError(t, err)

	oldHash := ComputeContentHash(originalContent)
	oldModTime := fi.ModTime()
	oldSize := fi.Size()

	// Write different content
	newContent := []byte("steps: [a, b, c]")
	require.NoError(t, os.WriteFile(filePath, newContent, 0600))
	mtime := time.Now().Add(-2 * statCacheRacyWindow)
	require.NoError(t, os.Chtimes(filePath, mtime, mtime))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:          StatusSynced,
			LastSyncedHash:  oldHash,
			LocalHash:       oldHash,
			LastStatModTime: &oldModTime,
			LastStatSize:    &oldSize,
		},
	}}

	changed := s.refreshLocalHashes(state, time.Now(), map[string]string{})
	require.True(t, changed)
	assert.Equal(t, StatusModified, state.Items["my-dag"].Status)
	assert.Equal(t, ComputeContentHash(newContent), state.Items["my-dag"].LocalHash)
	// Stat cache should be updated
	assert.NotNil(t, state.Items["my-dag"].LastStatModTime)
	assert.NotNil(t, state.Items["my-dag"].LastStatSize)
}

func TestStatCacheRacyEdit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "future", delay: -statCacheRacyWindow / 2},
		{name: "recent", delay: 3 * statCacheRacyWindow / 4},
		{name: "boundary", delay: statCacheRacyWindow},
		{name: "delayed", delay: 2 * statCacheRacyWindow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, dagsDir := newTestService(t, testCfgReadOnly)
			original := []byte("echo remote\n")
			edited := []byte("echo edited\n")
			filePath := filepath.Join(dagsDir, "my-dag.yaml")
			require.NoError(t, os.WriteFile(filePath, original, 0600))

			mtime := time.Unix(1_700_000_000, 0)
			oldTime := mtime.Add(-2 * statCacheRacyWindow)
			require.NoError(t, os.Chtimes(filePath, oldTime, oldTime))
			hash := ComputeContentHash(original)
			state := &State{Items: map[string]*SyncItemState{
				"my-dag": {
					Status:         StatusSynced,
					LastSyncedHash: hash,
					LocalHash:      hash,
				},
			}}
			require.False(t, s.refreshLocalHashes(state, mtime, map[string]string{}))

			// Refreshes inside the timestamp tick must leave the next edit detectable.
			require.NoError(t, os.Chtimes(filePath, mtime, mtime))
			require.False(t, s.refreshLocalHashes(state, mtime.Add(statCacheRacyWindow/4), map[string]string{}))
			require.False(t, s.refreshLocalHashes(state, mtime.Add(statCacheRacyWindow/2), map[string]string{}))
			require.NoError(t, os.WriteFile(filePath, edited, 0600))
			require.NoError(t, os.Chtimes(filePath, mtime, mtime))

			require.True(t, s.refreshLocalHashes(state, mtime.Add(tc.delay), map[string]string{}))
			assert.Equal(t, StatusModified, state.Items["my-dag"].Status)
			assert.Equal(t, ComputeContentHash(edited), state.Items["my-dag"].LocalHash)

			// A later stable read restores the cache without changing sync status.
			require.False(t, s.refreshLocalHashes(state, mtime.Add(3*statCacheRacyWindow), map[string]string{}))
			info, err := os.Stat(filePath)
			require.NoError(t, err)
			assert.True(t, statMatchesCache(state.Items["my-dag"], info))
		})
	}
}

func TestStatCacheRestart(t *testing.T) {
	t.Parallel()

	s, dagsDir := newTestService(t, testCfgReadOnly)
	original := []byte("echo remote\n")
	edited := []byte("echo edited\n")
	filePath := filepath.Join(dagsDir, "my-dag.yaml")
	require.NoError(t, os.WriteFile(filePath, original, 0600))
	mtime := time.Unix(1_700_000_000, 0)
	require.NoError(t, os.Chtimes(filePath, mtime, mtime))
	fi, err := os.Stat(filePath)
	require.NoError(t, err)
	modTime := fi.ModTime()
	size := fi.Size()
	hash := ComputeContentHash(original)

	// Older versions can persist an unverified stat alongside the synced hash.
	require.NoError(t, s.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {
			Status:          StatusSynced,
			LastSyncedHash:  hash,
			LocalHash:       hash,
			LastStatModTime: &modTime,
			LastStatSize:    &size,
		},
	}}))
	require.NoError(t, os.WriteFile(filePath, edited, 0600))
	require.NoError(t, os.Chtimes(filePath, modTime, modTime))

	restarted := NewService(s.cfg, dagsDir, s.wikiDir, s.calendarsDir, s.dataDir)
	status, err := restarted.GetStatus(context.Background())
	require.NoError(t, err)
	assert.Equal(t, StatusModified, status.Items["my-dag"].Status)
	assert.Equal(t, ComputeContentHash(edited), status.Items["my-dag"].LocalHash)
}

func TestStatCacheRebuild(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	content := []byte("steps: []")
	filePath := filepath.Join(dagsDir, "my-dag.yaml")
	require.NoError(t, os.WriteFile(filePath, content, 0600))
	mtime := time.Now().Add(-2 * statCacheRacyWindow)
	require.NoError(t, os.Chtimes(filePath, mtime, mtime))

	hash := ComputeContentHash(content)

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:         StatusSynced,
			LastSyncedHash: hash,
			LocalHash:      hash,
			// No stat cache fields — backward compatibility
		},
	}}

	// Nil cache fields → should read file and populate cache
	changed := s.refreshLocalHashes(state, time.Now(), map[string]string{})
	// No status change since content matches
	require.False(t, changed)
	// But stat cache should now be populated
	assert.NotNil(t, state.Items["my-dag"].LastStatModTime)
	assert.NotNil(t, state.Items["my-dag"].LastStatSize)
}

func TestStatCacheScan(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := tempDir

	// Stable files can populate the cache during discovery.
	filePath := filepath.Join(dagsDir, "new-dag.yaml")
	require.NoError(t, os.WriteFile(filePath, []byte("steps: []"), 0600))
	mtime := time.Now().Add(-2 * statCacheRacyWindow)
	require.NoError(t, os.Chtimes(filePath, mtime, mtime))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	state := &State{Items: make(map[string]*SyncItemState)}

	err := s.scanLocalItems(state)
	require.NoError(t, err)

	ds := state.Items["new-dag"]
	require.NotNil(t, ds)
	assert.NotNil(t, ds.LastStatModTime)
	assert.NotNil(t, ds.LastStatSize)
}

// A missing item publishes only as a deletion, and a deletion only of an
// item that is still missing and has no conflict.
func TestResolvePublishTargets_Deletions(t *testing.T) {
	t.Parallel()

	now := time.Now()
	state := &State{
		Items: map[string]*SyncItemState{
			"edited":       {Status: StatusModified, ModifiedAt: &now},
			"missing-dag":  {Status: StatusMissing, PreviousStatus: string(StatusSynced), MissingAt: &now},
			"conflict-dag": {Status: StatusMissing, PreviousStatus: string(StatusConflict), MissingAt: &now},
		},
	}
	s := &serviceImpl{}

	targets, deletions, err := s.resolvePublishTargets(state, []string{"edited"}, []string{"missing-dag"})
	require.NoError(t, err)
	assert.Equal(t, []string{"edited"}, targets)
	assert.Equal(t, []string{"missing-dag"}, deletions)

	targets, deletions, err = s.resolvePublishTargets(state, nil, []string{"missing-dag"})
	require.NoError(t, err)
	assert.Empty(t, targets)
	assert.Equal(t, []string{"missing-dag"}, deletions)

	for name, tc := range map[string]struct {
		dagIDs, deleteIDs []string
		message           string
	}{
		"missing item to publish":   {dagIDs: []string{"missing-dag"}, message: "missing from disk"},
		"edited item to delete":     {deleteIDs: []string{"edited"}, message: "not missing any more"},
		"deletion with a conflict":  {deleteIDs: []string{"conflict-dag"}, message: "has conflicts"},
		"item in both of the lists": {dagIDs: []string{"edited"}, deleteIDs: []string{"edited"}, message: "both to publish and to delete"},
	} {
		_, _, err := s.resolvePublishTargets(state, tc.dagIDs, tc.deleteIDs)
		var validationErr *ValidationError
		require.ErrorAs(t, err, &validationErr, name)
		assert.Contains(t, validationErr.Message, tc.message, name)
	}
}

// --- Phase 3: Forget + Cleanup tests ---

// A read of git sync stops waiting for an operation that holds the
// service, such as a pull from a slow remote, when its context ends.
func TestReadsStopWaitingWhenContextEnds(t *testing.T) {
	t.Parallel()
	reads := map[string]func(context.Context, *serviceImpl) error{
		"Items": func(ctx context.Context, impl *serviceImpl) error {
			_, err := impl.Items(ctx, []ItemSelector{{Path: "etl"}})
			return err
		},
		"Diff": func(ctx context.Context, impl *serviceImpl) error {
			_, err := impl.GetSyncItemDiff(ctx, "etl")
			return err
		},
		"Status": func(ctx context.Context, impl *serviceImpl) error {
			_, err := impl.GetStatus(ctx)
			return err
		},
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			impl, _ := newTestService(t, testCfgReadWrite)
			impl.mu.Lock()
			defer impl.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
			defer cancel()

			require.ErrorIs(t, read(ctx, impl), context.DeadlineExceeded)
		})
	}
}

// A text read keeps a text file's content, and reads a binary file, which
// has no size limit, without holding it in memory: by the hash a status
// scan recorded while the file is as that scan saw it, as the git sync
// page polls the diff.
func TestReadTextKeepsOnlyText(t *testing.T) {
	t.Parallel()
	impl, dagsDir := newTestService(t, testCfgReadWrite)
	binary := []byte{0x00, 0xff, 0x00, 0x01}
	cachedPath := filepath.Join(dagsDir, "cached.yaml")
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "text.yaml"), []byte("steps: []\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "binary.yaml"), binary, 0o600))
	require.NoError(t, os.WriteFile(cachedPath, binary, 0o600))
	scanned := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(cachedPath, scanned, scanned))
	info, err := os.Stat(cachedPath)
	require.NoError(t, err)
	recorded := &SyncItemState{Status: StatusModified, Kind: SyncItemKindDAG, LocalHash: "sha256:scanned"}
	updateStatCache(recorded, info, time.Now())
	state := &State{Items: map[string]*SyncItemState{"cached": recorded}}

	text, err := impl.readLocalItem(state, "text", readText)
	require.NoError(t, err)
	got, err := impl.readLocalItem(state, "binary", readText)
	require.NoError(t, err)
	cached, err := impl.readLocalItem(state, "cached", readText)
	require.NoError(t, err)

	assert.Equal(t, "steps: []\n", string(text.content))
	assert.False(t, text.binary)
	assert.Nil(t, got.content)
	assert.True(t, got.binary)
	assert.Equal(t, ComputeContentHash(binary), got.hash)
	assert.Equal(t, "sha256:scanned", cached.hash)
}

// A publish stages each item only while its file still has the revision
// the publish checked: a file saved since, or written again after its
// deletion was checked, is refused before the clone changes.
func TestStageChangeRefusesStaleItems(t *testing.T) {
	t.Parallel()
	saved := []byte("steps: [saved since]\n")
	tests := map[string]ItemOperation{"Write": ItemOperationWrite, "Delete": ItemOperationDelete}
	for name, operation := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			impl, dagsDir := newTestService(t, testCfgReadWrite)
			state := &State{Items: map[string]*SyncItemState{"etl": {Status: StatusModified, Kind: SyncItemKindDAG}}}
			checked := &localItem{id: "etl", kind: SyncItemKindDAG, status: StatusModified,
				revision: ComputeContentHash([]byte("steps: [checked]\n"))}
			if operation == ItemOperationDelete {
				state.Items["etl"].Status = StatusMissing
				checked.status, checked.revision = StatusMissing, RevisionDeleted
			}
			require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "etl.yaml"), saved, 0o600))

			err := impl.stageChange(state, plannedChange{operation: operation, item: checked, repoPath: "etl.yaml"})

			stale, ok := errors.AsType[*StaleRevisionError](err)
			require.True(t, ok, "error = %v", err)
			assert.Equal(t, ComputeContentHash(saved), stale.Items[0].Revision)
		})
	}
}

func TestForget_MissingItem(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadOnly)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {Status: StatusMissing, PreviousStatus: "synced", MissingAt: &now},
	}}))

	forgotten, err := impl.Forget(context.Background(), []string{"my-dag"})
	require.NoError(t, err)
	assert.Equal(t, []string{"my-dag"}, forgotten)

	state, _ := impl.stateManager.GetState()
	assert.NotContains(t, state.Items, "my-dag")
}

func TestForget_UntrackedItem(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadOnly)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {Status: StatusUntracked, ModifiedAt: &now},
	}}))

	forgotten, err := impl.Forget(context.Background(), []string{"my-dag"})
	require.NoError(t, err)
	assert.Equal(t, []string{"my-dag"}, forgotten)
}

func TestForget_ConflictItem(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadOnly)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {Status: StatusConflict, ConflictDetectedAt: &now},
	}}))

	forgotten, err := impl.Forget(context.Background(), []string{"my-dag"})
	require.NoError(t, err)
	assert.Equal(t, []string{"my-dag"}, forgotten)
}

func TestForget_SyncedItem_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadOnly)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {Status: StatusSynced, LastSyncedAt: &now},
	}}))

	_, err := impl.Forget(context.Background(), []string{"my-dag"})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrCannotForget)
}

func TestForget_ModifiedItem_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadOnly)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {Status: StatusModified, ModifiedAt: &now},
	}}))

	_, err := impl.Forget(context.Background(), []string{"my-dag"})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrCannotForget)
}

func TestForget_NotFound(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadOnly)
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{}}))

	_, err := impl.Forget(context.Background(), []string{"nonexistent"})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDAGNotFound)
}

// A deletion in conflict waits for a decision, so forgetting every missing
// item leaves it, which a pull would otherwise undo.
func TestCleanup_RemovesAllMissing(t *testing.T) {
	t.Parallel()
	impl, dagsDir := newTestService(t, testCfgReadOnly)

	// Create file on disk for synced item
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "synced-dag.yaml"), []byte("ok"), 0600))

	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"missing-a":        {Status: StatusMissing, PreviousStatus: "synced", MissingAt: &now},
		"missing-b":        {Status: StatusMissing, PreviousStatus: "modified", MissingAt: &now},
		"deleted-conflict": {Status: StatusMissing, PreviousStatus: string(StatusConflict), MissingAt: &now},
		"synced-dag":       {Status: StatusSynced, LastSyncedAt: &now},
	}}))

	forgotten, err := impl.Cleanup(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"missing-a", "missing-b"}, forgotten)

	state, _ := impl.stateManager.GetState()
	assert.NotContains(t, state.Items, "missing-a")
	assert.NotContains(t, state.Items, "missing-b")
	assert.Contains(t, state.Items, "deleted-conflict")
	assert.Contains(t, state.Items, "synced-dag")
}

func TestCleanup_NoMissingItems(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadOnly)
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{}}))

	forgotten, err := impl.Cleanup(context.Background())
	require.NoError(t, err)
	assert.Len(t, forgotten, 0)
}

func TestScanLocalItemsIgnoresSupportingFiles(t *testing.T) {
	t.Parallel()

	impl, dagsDir := newTestService(t, testCfgReadOnly)
	filePath := filepath.Join(dagsDir, "scripts", "local.sh")
	require.NoError(t, os.MkdirAll(filepath.Dir(filePath), 0750))
	require.NoError(t, os.WriteFile(filePath, []byte("echo local\n"), 0700))
	state := &State{Items: make(map[string]*SyncItemState)}

	require.NoError(t, impl.scanLocalItems(state))
	assert.NotContains(t, state.Items, "scripts/local.sh")
}

// --- Phase 4: Remote deletion detection tests ---

func TestReconcileAfterPull_AutoForget_BothAbsent(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	now := time.Now()
	state := &State{Items: map[string]*SyncItemState{
		"deleted-dag": {
			Status:         StatusMissing,
			PreviousStatus: "synced",
			MissingAt:      &now,
			LastSyncedHash: "sha256:aaa",
		},
	}}

	// dagID is NOT in repoFileSet and file does NOT exist on disk
	repoFileSet := map[string]struct{}{}
	s.reconcileAfterPull(state, repoFileSet)

	assert.NotContains(t, state.Items, "deleted-dag")
}

func TestReconcileAfterPull_NoAutoForget_LocalPresent(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dagsDir := filepath.Join(tempDir, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0755))

	// File exists locally
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "my-dag.yaml"), []byte("ok"), 0600))

	s := &serviceImpl{dagsDir: dagsDir, cfg: &Config{}}
	now := time.Now()
	state := &State{Items: map[string]*SyncItemState{
		"my-dag": {
			Status:         StatusModified,
			LastSyncedHash: "sha256:aaa",
			ModifiedAt:     &now,
		},
	}}

	// dagID is NOT in repo but file IS local
	repoFileSet := map[string]struct{}{}
	s.reconcileAfterPull(state, repoFileSet)

	assert.Contains(t, state.Items, "my-dag")
}

func TestPull_DuplicatePrevention(t *testing.T) {
	t.Parallel()

	repoContent := []byte("steps: [a]")
	repoHash := ComputeContentHash(repoContent)

	now := time.Now()
	state := &State{Items: map[string]*SyncItemState{
		"old-name": {
			Status:         StatusMissing,
			PreviousStatus: "synced",
			MissingAt:      &now,
			LastSyncedHash: repoHash,
		},
	}}

	// Simulate: during pull, we're about to create "new-name" from remote.
	// "old-name" is missing with matching hash — should be auto-forgotten.
	// We test the duplicate-prevention logic directly.
	dagID := "new-name"
	for otherID, otherState := range state.Items {
		if otherID != dagID && otherState.Status == StatusMissing && otherState.LastSyncedHash == repoHash {
			delete(state.Items, otherID)
			break
		}
	}

	assert.NotContains(t, state.Items, "old-name")
}

// --- Phase 5: Delete tests ---

func TestDelete_UntrackedItem_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {Status: StatusUntracked, ModifiedAt: &now},
	}}))

	err := impl.Delete(context.Background(), "my-dag", "", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrCannotDeleteUntracked)
}

func TestDelete_PushDisabled_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgPushOff)

	err := impl.Delete(context.Background(), "my-dag", "", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPushDisabled)
}

func TestDelete_ModifiedItem_WithoutForce_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {Status: StatusModified, ModifiedAt: &now},
	}}))

	err := impl.Delete(context.Background(), "my-dag", "", false)
	require.Error(t, err)
	var validationErr *ValidationError
	assert.ErrorAs(t, err, &validationErr)
}

func TestDelete_NotFound(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{}}))

	err := impl.Delete(context.Background(), "nonexistent", "", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDAGNotFound)
}

func TestDeleteAllMissing_PushDisabled_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgPushOff)

	_, err := impl.DeleteAllMissing(context.Background(), "")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPushDisabled)
}

func TestDeleteAllMissing_NoMissingItems(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"synced-dag": {Status: StatusSynced},
	}}))

	deleted, err := impl.DeleteAllMissing(context.Background(), "")
	require.NoError(t, err)
	assert.Nil(t, deleted)
}

// --- Phase 5b: DeleteBatch tests ---

func TestDeleteBatch_PushDisabled_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgPushOff)

	_, err := impl.DeleteBatch(context.Background(), []string{"dag-a"}, "", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPushDisabled)
}

func TestDeleteBatch_NotFound(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{}}))

	_, err := impl.DeleteBatch(context.Background(), []string{"nonexistent"}, "", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDAGNotFound)
}

func TestDeleteBatch_UntrackedItem_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"dag-a": {Status: StatusSynced},
		"dag-b": {Status: StatusUntracked, ModifiedAt: &now},
	}}))

	_, err := impl.DeleteBatch(context.Background(), []string{"dag-a", "dag-b"}, "", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrCannotDeleteUntracked)
}

func TestDeleteBatch_ModifiedWithoutForce_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"dag-a": {Status: StatusSynced},
		"dag-b": {Status: StatusModified, ModifiedAt: &now},
	}}))

	_, err := impl.DeleteBatch(context.Background(), []string{"dag-a", "dag-b"}, "", false)
	require.Error(t, err)
	var validationErr *ValidationError
	assert.ErrorAs(t, err, &validationErr)
}

func TestDeleteBatch_EmptyList(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)

	deleted, err := impl.DeleteBatch(context.Background(), []string{}, "", false)
	require.NoError(t, err)
	assert.Nil(t, deleted)
}

// --- Phase 6: Move tests ---

func TestMove_PushDisabled_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgPushOff)

	_, err := impl.Move(context.Background(), "old", "new", "", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPushDisabled)
}

func TestMove_UntrackedSource_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {Status: StatusUntracked, ModifiedAt: &now},
	}}))

	_, err := impl.Move(context.Background(), "my-dag", "new-dag", "", false)
	require.Error(t, err)
	var validationErr *ValidationError
	assert.ErrorAs(t, err, &validationErr)
	assert.Contains(t, validationErr.Message, "untracked")
}

func TestMove_NotFound(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{}}))

	_, err := impl.Move(context.Background(), "nonexistent", "new-dag", "", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDAGNotFound)
}

func TestMove_NonCanonicalID_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)

	_, err := impl.Move(context.Background(), "a/./b", "new-dag", "", false)
	require.Error(t, err)
	assert.True(t, IsInvalidDAGID(err))

	_, err = impl.Move(context.Background(), "my-dag", "a/../b", "", false)
	require.Error(t, err)
	assert.True(t, IsInvalidDAGID(err))
}

func TestMove_RequiresMatchingItemKinds(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)

	_, err := impl.Move(context.Background(), "workflow", "wiki/workflow", "", false)
	require.Error(t, err)
	var validationErr *ValidationError
	require.ErrorAs(t, err, &validationErr)
	assert.Equal(t, "newItemId", validationErr.Field)

	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"task": {Kind: SyncItemKindDAG, Status: StatusSynced},
	}}))
	_, err = impl.Move(context.Background(), "task", "wiki/.attachments/page/task", "", false)
	require.ErrorAs(t, err, &validationErr)
	assert.Equal(t, "newItemId", validationErr.Field)

	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"calendars/jp": {Kind: SyncItemKindCalendar, Status: StatusSynced},
	}}))
	for _, newID := range []string{"jp", "calendars/nested/jp"} {
		_, err = impl.Move(context.Background(), "calendars/jp", newID, "", false)
		require.ErrorAs(t, err, &validationErr, newID)
		assert.Equal(t, "newItemId", validationErr.Field)
	}
	_, err = impl.Move(context.Background(), "task", "calendars/task", "", false)
	require.ErrorAs(t, err, &validationErr)
}

func TestMove_ConflictSource_WithoutForce_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {
			Status:             StatusConflict,
			ConflictDetectedAt: &now,
			RemoteCommit:       "abc123",
			RemoteAuthor:       "user",
			RemoteMessage:      "remote change",
		},
	}}))

	_, err := impl.Move(context.Background(), "my-dag", "new-dag", "", false)
	require.Error(t, err)
	var conflictErr *ConflictError
	assert.ErrorAs(t, err, &conflictErr)
}

func TestMove_DestinationAlreadyTracked_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"old-dag": {Status: StatusSynced, ModifiedAt: &now},
		"new-dag": {Status: StatusSynced, ModifiedAt: &now},
	}}))

	_, err := impl.Move(context.Background(), "old-dag", "new-dag", "", false)
	require.Error(t, err)
	var validationErr *ValidationError
	assert.ErrorAs(t, err, &validationErr)
	assert.Contains(t, validationErr.Message, "already tracked")
}

func TestMove_SourceNoFileAndNoDestFile_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"my-dag": {Status: StatusSynced, ModifiedAt: &now},
	}}))

	// Neither old file nor new file exists on disk
	_, err := impl.Move(context.Background(), "my-dag", "new-dag", "", false)
	require.Error(t, err)
	var validationErr *ValidationError
	assert.ErrorAs(t, err, &validationErr)
	assert.Contains(t, validationErr.Message, "does not exist")
}

func TestMove_DestinationUntracked_Allowed(t *testing.T) {
	t.Parallel()
	impl, dagsDir := newTestService(t, testCfgReadWrite)
	now := time.Now()
	require.NoError(t, impl.stateManager.Save(&State{Version: 1, Items: map[string]*SyncItemState{
		"old-dag": {Status: StatusMissing, MissingAt: &now, PreviousStatus: "synced"},
		"new-dag": {Status: StatusUntracked, ModifiedAt: &now},
	}}))

	// Create the new file on disk for retroactive mode
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "new-dag.yaml"), []byte("content"), 0600))

	// This will fail at gitClient.Open() because there's no real repo, but it should pass all validations
	_, err := impl.Move(context.Background(), "old-dag", "new-dag", "", false)
	// We expect an error from git operations (no actual repo), not from validation
	require.Error(t, err)
	// Should NOT be a validation error or DAGNotFound — those are pre-git checks
	assert.False(t, IsDAGNotFound(err), "should not be DAGNotFound")
	var validationErr *ValidationError
	assert.False(t, errors.As(err, &validationErr), "should not be a validation error")
}

func TestMove_InvalidDAGID_Rejected(t *testing.T) {
	t.Parallel()
	impl, _ := newTestService(t, testCfgReadWrite)

	_, err := impl.Move(context.Background(), "../etc/passwd", "new-dag", "", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidDAGID)

	_, err = impl.Move(context.Background(), "old-dag", "../etc/shadow", "", false)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidDAGID)
}

func TestSyncItemKindForIDA2APublishing(t *testing.T) {
	t.Parallel()

	assert.Equal(t, SyncItemKindA2APublishing, SyncItemKindForID("a2a/incident-diagnostics"))
	assert.Equal(t, SyncItemKindDAG, SyncItemKindForID("a2a/nested/x"))
	assert.Equal(t, SyncItemKindDAG, SyncItemKindForID("a2a/not.valid"))
	assert.Equal(t, SyncItemKindDAG, SyncItemKindForID("a2a"))
}

func TestScanLocalA2APublishing(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	a2aPath := filepath.Join(tempDir, "agents")
	require.NoError(t, os.MkdirAll(filepath.Join(a2aPath, "nested"), 0755))
	for _, name := range []string{"ops.yaml", "ops.yml", "bad.id.yaml", filepath.Join("nested", "x.yaml")} {
		require.NoError(t, os.WriteFile(filepath.Join(a2aPath, name), []byte("dag: ops\n"), 0600))
	}

	s := &serviceImpl{
		dagsDir:      tempDir,
		wikiDir:      filepath.Join(tempDir, "wiki"),
		repoWikiDir:  wikiDir,
		calendarsDir: filepath.Join(tempDir, "calendars"),
		a2aDir:       a2aPath,
		cfg:          &Config{},
	}
	state := &State{Items: make(map[string]*SyncItemState)}
	require.NoError(t, s.scanLocalItems(state))

	require.Len(t, state.Items, 1)
	item := state.Items["a2a/ops"]
	require.NotNil(t, item)
	assert.Equal(t, SyncItemKindA2APublishing, item.Kind)
	assert.Equal(t, StatusUntracked, item.Status)
	assert.Equal(t, ".yaml", item.FileExtension)
}
