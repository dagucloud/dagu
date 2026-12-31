// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/gitsync"
)

func TestPullCreatesMissingDAGsDirOnInitialSync(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitHash := commitPullExternalTestFile(t, remoteRepo, remotePath, "initial.yaml", "steps: []\n", "initial")

	dataDir := filepath.Join(root, "data")
	repoPath := filepath.Join(dataDir, "gitsync", "repo")
	_, err := git.PlainCloneContext(ctx, repoPath, false, &git.CloneOptions{
		URL:           remotePath,
		ReferenceName: plumbing.NewBranchReferenceName("main"),
		SingleBranch:  true,
		Depth:         1,
	})
	require.NoError(t, err)

	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "docs"), "", dataDir)

	result, err := svc.Pull(ctx)

	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Contains(t, result.Synced, "initial")

	content, err := os.ReadFile(filepath.Join(dagsDir, "initial.yaml"))
	require.NoError(t, err)
	assert.Equal(t, "steps: []\n", string(content))

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "initial")
	assert.Equal(t, gitsync.StatusSynced, status.Items["initial"].Status)
	assert.Equal(t, commitHash.String(), status.Items["initial"].BaseCommit)
}

func TestPullPreservesShortYAMLExtension(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "short.yml", "steps: []\n", "initial")

	dataDir := filepath.Join(root, "data")
	repoPath := filepath.Join(dataDir, "gitsync", "repo")
	_, err := git.PlainCloneContext(ctx, repoPath, false, &git.CloneOptions{
		URL:           remotePath,
		ReferenceName: plumbing.NewBranchReferenceName("main"),
		SingleBranch:  true,
		Depth:         1,
	})
	require.NoError(t, err)

	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "docs"), "", dataDir)

	result, err := svc.Pull(ctx)

	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Contains(t, result.Synced, "short")

	content, err := os.ReadFile(filepath.Join(dagsDir, "short.yml"))
	require.NoError(t, err)
	assert.Equal(t, "steps: []\n", string(content))

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "short")
	assert.Equal(t, ".yml", status.Items["short"].FileExtension)
}

func TestPullSyncsTrackedSupportingFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "workflow.yaml", "steps: []\n", "workflow")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "README.md", "# Workflows\n", "readme")
	commitPullExternalExecutableFile(t, remoteRepo, remotePath, "scripts/run.sh", "#!/bin/sh\necho ok\n", "script")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "data/blob.bin", string([]byte{0x00, 0x01, 0xFF}), "binary")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Contains(t, result.Synced, "README.md")
	assert.Contains(t, result.Synced, "scripts/run.sh")

	content, err := os.ReadFile(filepath.Join(dagsDir, "scripts", "run.sh"))
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\necho ok\n", string(content))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dagsDir, "scripts", "run.sh"))
		require.NoError(t, err)
		assert.NotZero(t, info.Mode().Perm()&0100)
	}

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "scripts/run.sh")
	assert.Equal(t, gitsync.SyncItemKindFile, status.Items["scripts/run.sh"].Kind)

	localBinary := filepath.Join(dagsDir, "data", "blob.bin")
	require.NoError(t, os.WriteFile(localBinary, []byte{0x00, 0x02}, 0600))
	status, err = svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusModified, status.Items["data/blob.bin"].Status)
	diff, err := svc.GetSyncItemDiff(ctx, "data/blob.bin")
	require.NoError(t, err)
	assert.True(t, diff.Binary)
	assert.Empty(t, diff.LocalContent)
	assert.Empty(t, diff.RemoteContent)
	require.NotNil(t, diff.LocalSize)
	require.NotNil(t, diff.RemoteSize)
	assert.Equal(t, int64(2), *diff.LocalSize)
	assert.Equal(t, int64(3), *diff.RemoteSize)
}

func TestPullHandlesRemoteKindChange(t *testing.T) {
	for _, tc := range []struct {
		name             string
		modifyLocal      bool
		preserveMetadata bool
		expectConflict   bool
	}{
		{name: "unchanged local item"},
		{name: "modified local item", modifyLocal: true, expectConflict: true},
		{name: "modified local item with unchanged metadata", modifyLocal: true, preserveMetadata: true, expectConflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			remotePath := filepath.Join(root, "remote")
			remoteRepo := initPullExternalTestRepo(t, remotePath)
			commitPullExternalTestFile(t, remoteRepo, remotePath, "task.yaml", "steps: []\n", "workflow")

			dataDir := filepath.Join(root, "data")
			clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
			dagsDir := filepath.Join(root, "dags")
			svc := gitsync.NewService(&gitsync.Config{
				Enabled:    true,
				Repository: remotePath,
				Branch:     "main",
			}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

			_, err := svc.Pull(ctx)
			require.NoError(t, err)
			if tc.modifyLocal {
				localPath := filepath.Join(dagsDir, "task.yaml")
				info, err := os.Stat(localPath)
				require.NoError(t, err)
				content := "steps:\n  - command: local\n"
				if tc.preserveMetadata {
					content = "local: []\n"
				}
				require.NoError(t, os.WriteFile(localPath, []byte(content), 0600))
				if tc.preserveMetadata {
					require.NoError(t, os.Chtimes(localPath, info.ModTime(), info.ModTime()))
				}
			}

			worktree, err := remoteRepo.Worktree()
			require.NoError(t, err)
			_, err = worktree.Remove("task.yaml")
			require.NoError(t, err)
			commitPullExternalTestFile(t, remoteRepo, remotePath, "task", "supporting file\n", "change kind")

			result, err := svc.Pull(ctx)
			require.NoError(t, err)
			if tc.expectConflict {
				assert.Contains(t, result.Conflicts, "task")
				forgotten, err := svc.Forget(ctx, []string{"task"})
				require.NoError(t, err)
				assert.Equal(t, []string{"task"}, forgotten)
				return
			}

			assert.Contains(t, result.Synced, "task")
			_, err = os.Stat(filepath.Join(dagsDir, "task.yaml"))
			assert.True(t, os.IsNotExist(err))
			content, err := os.ReadFile(filepath.Join(dagsDir, "task"))
			require.NoError(t, err)
			assert.Equal(t, "supporting file\n", string(content))
			status, err := svc.GetStatus(ctx)
			require.NoError(t, err)
			assert.Equal(t, gitsync.SyncItemKindFile, status.Items["task"].Kind)
		})
	}
}

// Calendar files sync with the calendars directory, where Dagu reads them,
// not with the DAGs directory.
func TestPullSyncsCalendars(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "workflow.yaml", "steps: []\n", "workflow")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "calendars/jp.yaml", "holidays: [2027-01-11]\n", "calendar")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "calendars/nested/report.yaml", "steps: []\n", "nested")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	calendarsDir := filepath.Join(root, "calendars")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), calendarsDir, dataDir)

	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Contains(t, result.Synced, "calendars/jp")

	assert.Equal(t, "holidays: [2027-01-11]\n", readPullExternalTestFile(t, filepath.Join(calendarsDir, "jp.yaml")))
	assert.NoFileExists(t, filepath.Join(dagsDir, "calendars", "jp.yaml"))
	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.SyncItemKindCalendar, status.Items["calendars/jp"].Kind)
	assert.Equal(t, gitsync.SyncItemKindDAG, status.Items["calendars/nested/report"].Kind)
}

// Calendars are often made on the server before Git Sync is set up. One the
// repository also has must keep its content as a conflict, whether or not a
// status check listed it as untracked first.
func TestPullKeepsUntrackedLocalCalendar(t *testing.T) {
	for _, tc := range []struct {
		name          string
		checkedBefore bool
	}{
		{name: "never listed"},
		{name: "listed as untracked", checkedBefore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			root := t.TempDir()
			remotePath := filepath.Join(root, "remote")
			remoteRepo := initPullExternalTestRepo(t, remotePath)
			commitPullExternalTestFile(t, remoteRepo, remotePath, "calendars/jp.yaml", "holidays: [2027-01-11]\n", "calendar")

			dataDir := filepath.Join(root, "data")
			clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
			dagsDir := filepath.Join(root, "dags")
			calendarsDir := filepath.Join(root, "calendars")
			require.NoError(t, os.MkdirAll(calendarsDir, 0755))
			localPath := filepath.Join(calendarsDir, "jp.yaml")
			require.NoError(t, os.WriteFile(localPath, []byte("holidays: [2027-05-03]\n"), 0600))
			svc := gitsync.NewService(&gitsync.Config{
				Enabled:    true,
				Repository: remotePath,
				Branch:     "main",
			}, dagsDir, filepath.Join(dagsDir, "wiki"), calendarsDir, dataDir)
			if tc.checkedBefore {
				_, err := svc.GetStatus(ctx)
				require.NoError(t, err)
			}

			result, err := svc.Pull(ctx)
			require.NoError(t, err)
			assert.Contains(t, result.Conflicts, "calendars/jp")
			assert.Equal(t, "holidays: [2027-05-03]\n", readPullExternalTestFile(t, localPath))
			status, err := svc.GetStatus(ctx)
			require.NoError(t, err)
			assert.Equal(t, gitsync.StatusConflict, status.Items["calendars/jp"].Status)
		})
	}
}

// Calendars synced before the calendar kind existed were tracked as DAGs
// of the same ID. A .yml file is still a DAG, so renaming it to .yaml takes
// the same switch.
func TestPullSwitchesCalendarTrackedAsDAG(t *testing.T) {
	for _, tc := range []struct {
		name        string
		modifyLocal bool
	}{
		{name: "unchanged local copy"},
		{name: "modified local copy", modifyLocal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			remotePath := filepath.Join(root, "remote")
			remoteRepo := initPullExternalTestRepo(t, remotePath)
			commitPullExternalTestFile(t, remoteRepo, remotePath, "calendars/jp.yml", "holidays: []\n", "as DAG")

			dataDir := filepath.Join(root, "data")
			clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
			dagsDir := filepath.Join(root, "dags")
			calendarsDir := filepath.Join(root, "calendars")
			svc := gitsync.NewService(&gitsync.Config{
				Enabled:    true,
				Repository: remotePath,
				Branch:     "main",
			}, dagsDir, filepath.Join(dagsDir, "wiki"), calendarsDir, dataDir)
			_, err := svc.Pull(ctx)
			require.NoError(t, err)
			oldCopy := filepath.Join(dagsDir, "calendars", "jp.yml")
			if tc.modifyLocal {
				require.NoError(t, os.WriteFile(oldCopy, []byte("holidays: [2027-01-11]\n"), 0600))
			}

			removePullExternalTestFile(t, remoteRepo, "calendars/jp.yml", "remove DAG")
			commitPullExternalTestFile(t, remoteRepo, remotePath, "calendars/jp.yaml", "holidays: []\n", "as calendar")
			result, err := svc.Pull(ctx)
			require.NoError(t, err)

			if tc.modifyLocal {
				assert.Contains(t, result.Conflicts, "calendars/jp")
				assert.FileExists(t, oldCopy)
				return
			}
			assert.Contains(t, result.Synced, "calendars/jp")
			assert.NoFileExists(t, oldCopy)
			assert.FileExists(t, filepath.Join(calendarsDir, "jp.yaml"))
			status, err := svc.GetStatus(ctx)
			require.NoError(t, err)
			assert.Equal(t, gitsync.SyncItemKindCalendar, status.Items["calendars/jp"].Kind)
		})
	}
}

// A calendar made on the server is offered for publishing, and publishes,
// moves and deletes as a calendar file of the repository.
func TestCalendarWriteLifecycle(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "workflow.yaml", content: "steps: []\n"}})
	require.NoError(t, os.MkdirAll(env.calendarsDir, 0755))
	localPath := filepath.Join(env.calendarsDir, "ops.yaml")
	require.NoError(t, os.WriteFile(localPath, []byte("holidays: []\n"), 0600))

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "calendars/ops")
	assert.Equal(t, gitsync.SyncItemKindCalendar, status.Items["calendars/ops"].Kind)
	assert.Equal(t, gitsync.StatusUntracked, status.Items["calendars/ops"].Status)

	_, err = env.svc.Publish(env.ctx, "calendars/ops", "add calendar", false)
	require.NoError(t, err)
	assert.Equal(t, "holidays: []\n", pullExternalFileContent(t, env.remoteRepo, "calendars/ops.yaml"))

	require.NoError(t, os.WriteFile(localPath, []byte("holidays: [2027-01-11]\n"), 0600))
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusModified, status.Items["calendars/ops"].Status)
	_, err = env.svc.Publish(env.ctx, "calendars/ops", "edit calendar", false)
	require.NoError(t, err)
	assert.Equal(t, "holidays: [2027-01-11]\n", pullExternalFileContent(t, env.remoteRepo, "calendars/ops.yaml"))

	require.NoError(t, moveError(env.svc.Move(env.ctx, "calendars/ops", "calendars/ops-v2", "rename calendar", false)))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "calendars/ops.yaml")
	assert.Equal(t, "holidays: [2027-01-11]\n", readPullExternalTestFile(t, filepath.Join(env.calendarsDir, "ops-v2.yaml")))

	require.NoError(t, env.svc.Delete(env.ctx, "calendars/ops-v2", "delete calendar", false))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "calendars/ops-v2.yaml")
	assert.NoFileExists(t, filepath.Join(env.calendarsDir, "ops-v2.yaml"))
}

func TestPullSyncsSupportingFilesUnderConfiguredPath(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "workflows/main.yaml", "steps: []\n", "workflow")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "workflows/scripts/run.sh", "echo ok\n", "script")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "outside.txt", "outside\n", "outside")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
		Path:       "workflows",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	assert.Contains(t, result.Synced, "scripts/run.sh")
	assert.FileExists(t, filepath.Join(dagsDir, "scripts", "run.sh"))
	assert.NoFileExists(t, filepath.Join(dagsDir, "workflows", "scripts", "run.sh"))
	assert.NoFileExists(t, filepath.Join(dagsDir, "outside.txt"))
}

// remoteDeleteTestItems covers every tracked item kind. Paths are relative to
// the DAGs directory, which also hosts the Wiki directory. prunedDir is left
// empty by the removal; rootDir holds the item and must survive it.
var remoteDeleteTestItems = []struct {
	name      string
	repoPath  string
	localPath string
	prunedDir string
	rootDir   string
	id        string
	kind      gitsync.SyncItemKind
}{
	{
		name:      "supporting file",
		repoPath:  "scripts/run.sh",
		localPath: "scripts/run.sh",
		prunedDir: "scripts",
		rootDir:   ".",
		id:        "scripts/run.sh",
		kind:      gitsync.SyncItemKindFile,
	},
	{
		name:      "DAG",
		repoPath:  "task.yaml",
		localPath: "task.yaml",
		rootDir:   ".",
		id:        "task",
		kind:      gitsync.SyncItemKindDAG,
	},
	{
		name:      "Wiki page",
		repoPath:  "wiki/guides/setup.md",
		localPath: "wiki/guides/setup.md",
		prunedDir: "wiki/guides",
		rootDir:   "wiki",
		id:        "wiki/guides/setup",
		kind:      gitsync.SyncItemKindWikiPage,
	},
	{
		name:      "Wiki page attachment",
		repoPath:  "wiki/.attachments/guide/logo.png",
		localPath: "wiki/.attachments/guide/logo.png",
		prunedDir: "wiki/.attachments",
		rootDir:   "wiki",
		id:        "wiki/.attachments/guide/logo.png",
		kind:      gitsync.SyncItemKindWikiPageAsset,
	},
}

func TestPullRemovesUnchangedItemDeletedRemotely(t *testing.T) {
	t.Parallel()

	for _, tc := range remoteDeleteTestItems {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			root := t.TempDir()
			remotePath := filepath.Join(root, "remote")
			remoteRepo := initPullExternalTestRepo(t, remotePath)
			commitPullExternalTestFile(t, remoteRepo, remotePath, tc.repoPath, "remote\n", "add item")

			dataDir := filepath.Join(root, "data")
			clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
			dagsDir := filepath.Join(root, "dags")
			svc := gitsync.NewService(&gitsync.Config{
				Enabled:    true,
				Repository: remotePath,
				Branch:     "main",
			}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

			_, err := svc.Pull(ctx)
			require.NoError(t, err)
			localPath := filepath.Join(dagsDir, filepath.FromSlash(tc.localPath))
			require.FileExists(t, localPath)
			removePullExternalTestFile(t, remoteRepo, tc.repoPath, "remove item")

			result, err := svc.Pull(ctx)
			require.NoError(t, err)
			assert.Contains(t, result.Deleted, tc.id)
			assert.NoFileExists(t, localPath)
			if tc.prunedDir != "" {
				assert.NoDirExists(t, filepath.Join(dagsDir, filepath.FromSlash(tc.prunedDir)))
			}
			assert.DirExists(t, filepath.Join(dagsDir, filepath.FromSlash(tc.rootDir)))

			status, err := svc.GetStatus(ctx)
			require.NoError(t, err)
			assert.NotContains(t, status.Items, tc.id)
		})
	}
}

func TestPullPreservesModifiedItemDeletedRemotely(t *testing.T) {
	t.Parallel()

	for _, tc := range remoteDeleteTestItems {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			root := t.TempDir()
			remotePath := filepath.Join(root, "remote")
			remoteRepo := initPullExternalTestRepo(t, remotePath)
			commitPullExternalTestFile(t, remoteRepo, remotePath, tc.repoPath, "remote\n", "add item")

			dataDir := filepath.Join(root, "data")
			clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
			dagsDir := filepath.Join(root, "dags")
			svc := gitsync.NewService(&gitsync.Config{
				Enabled:    true,
				Repository: remotePath,
				Branch:     "main",
			}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

			_, err := svc.Pull(ctx)
			require.NoError(t, err)
			// Keep the size and mtime so only a content check can detect the edit.
			localPath := filepath.Join(dagsDir, filepath.FromSlash(tc.localPath))
			info, err := os.Stat(localPath)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(localPath, []byte("edited\n"), 0600))
			require.NoError(t, os.Chtimes(localPath, info.ModTime(), info.ModTime()))
			removePullExternalTestFile(t, remoteRepo, tc.repoPath, "remove item")

			result, err := svc.Pull(ctx)
			require.NoError(t, err)
			assert.Contains(t, result.Conflicts, tc.id)
			assert.NotContains(t, result.Deleted, tc.id)
			assert.Equal(t, "edited\n", readPullExternalTestFile(t, localPath))

			diff, err := svc.GetSyncItemDiff(ctx, tc.id)
			require.NoError(t, err)
			assert.True(t, diff.RemoteDeleted)
			assert.Equal(t, tc.kind, diff.Kind)
			assert.Empty(t, diff.RemoteContent)

			require.NoError(t, svc.Discard(ctx, tc.id))
			assert.NoFileExists(t, localPath)
			status, err := svc.GetStatus(ctx)
			require.NoError(t, err)
			assert.NotContains(t, status.Items, tc.id)
		})
	}
}

// A local edit that a pull keeps, as the remote file still matches its
// base, is based on the pulled commit, so its diff reads a commit the
// clone holds, also once a change of repository has replaced the clone.
func TestPullRebasesKeptEdit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	commitPullExternalTestFile(t, initPullExternalTestRepo(t, first), first, "task.yaml", "remote\n", "add task")
	commitPullExternalTestFile(t, initPullExternalTestRepo(t, second), second, "task.yaml", "remote\n", "add task to second")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, first)
	dagsDir := filepath.Join(root, "dags")
	cfg := &gitsync.Config{Enabled: true, Repository: first, Branch: "main"}
	svc := gitsync.NewService(cfg, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)
	_, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "task.yaml"), []byte("edited\n"), 0o600))

	moved := *cfg
	moved.Repository = second
	require.NoError(t, svc.UpdateConfig(ctx, &moved))
	clonePullExternalTestRepo(ctx, t, dataDir, second)
	_, err = svc.Pull(ctx)
	require.NoError(t, err)

	diff, err := svc.GetSyncItemDiff(ctx, "task")
	require.NoError(t, err)
	assert.Equal(t, "remote\n", diff.RemoteContent)
	assert.Equal(t, "edited\n", diff.LocalContent)
}

func TestPullKeepsWikiEditWhenRemoteMovesPage(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, from, to, remote string
	}{
		{name: "DocsToWiki", from: "docs", to: "wiki", remote: "remote\n"},
		{name: "DocsToWikiWithRemoteChange", from: "docs", to: "wiki", remote: "changed\n"},
		{name: "WikiToDocs", from: "wiki", to: "docs", remote: "remote\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			root := t.TempDir()
			remotePath := filepath.Join(root, "remote")
			remoteRepo := initPullExternalTestRepo(t, remotePath)
			commitPullExternalTestFile(t, remoteRepo, remotePath, tc.from+"/runbook.md", "remote\n", "add page")

			dataDir := filepath.Join(root, "data")
			clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
			wikiPath := filepath.Join(root, "content")
			svc := gitsync.NewService(&gitsync.Config{
				Enabled:    true,
				Repository: remotePath,
				Branch:     "main",
			}, filepath.Join(root, "dags"), wikiPath, "", dataDir)

			_, err := svc.Pull(ctx)
			require.NoError(t, err)
			localPath := filepath.Join(wikiPath, "runbook.md")
			require.NoError(t, os.WriteFile(localPath, []byte("edited\n"), 0600))
			commitPullExternalTestFile(t, remoteRepo, remotePath, tc.to+"/runbook.md", tc.remote, "add moved page")
			removePullExternalTestFile(t, remoteRepo, tc.from+"/runbook.md", "remove old page")

			oldID, newID := tc.from+"/runbook", tc.to+"/runbook"
			// The conflict must also survive the next pull.
			for range 2 {
				_, err = svc.Pull(ctx)
				require.NoError(t, err)
				assert.Equal(t, "edited\n", readPullExternalTestFile(t, localPath))

				status, err := svc.GetStatus(ctx)
				require.NoError(t, err)
				assert.NotContains(t, status.Items, oldID)
				require.Contains(t, status.Items, newID)
				assert.Equal(t, gitsync.StatusConflict, status.Items[newID].Status)
			}

			diff, err := svc.GetSyncItemDiff(ctx, newID)
			require.NoError(t, err)
			assert.False(t, diff.RemoteDeleted)
			assert.Equal(t, "edited\n", diff.LocalContent)
			assert.Equal(t, tc.remote, diff.RemoteContent)

			require.NoError(t, svc.Discard(ctx, newID))
			assert.Equal(t, tc.remote, readPullExternalTestFile(t, localPath))
		})
	}
}

func TestPullFollowsRemoteWikiMove(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "docs/runbook.md", "remote\n", "add page")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	wikiPath := filepath.Join(root, "content")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, filepath.Join(root, "dags"), wikiPath, "", dataDir)

	_, err := svc.Pull(ctx)
	require.NoError(t, err)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "wiki/runbook.md", "remote\n", "add moved page")
	removePullExternalTestFile(t, remoteRepo, "docs/runbook.md", "remove old page")

	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	assert.Empty(t, result.Conflicts)
	assert.Contains(t, result.Synced, "wiki/runbook")
	assert.Equal(t, "remote\n", readPullExternalTestFile(t, filepath.Join(wikiPath, "runbook.md")))
}

func TestPullFollowsRemoteDAGRename(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "old.yaml", "steps: []\n", "add workflow")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

	_, err := svc.Pull(ctx)
	require.NoError(t, err)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "new.yaml", "steps: []\n", "copy workflow")
	removePullExternalTestFile(t, remoteRepo, "old.yaml", "remove old workflow")

	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"old"}, result.Deleted)
	assert.Equal(t, []string{"new"}, result.Synced)
	assert.NoFileExists(t, filepath.Join(dagsDir, "old.yaml"))
	assert.Equal(t, "steps: []\n", readPullExternalTestFile(t, filepath.Join(dagsDir, "new.yaml")))

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, "old")
	require.Contains(t, status.Items, "new")
	assert.Equal(t, gitsync.StatusSynced, status.Items["new"].Status)
}

func TestPullKeepsUntrackedLocalDAG(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "remote.yaml", "steps: []\n", "add workflow")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

	_, err := svc.Pull(ctx)
	require.NoError(t, err)
	localPath := filepath.Join(dagsDir, "local.yaml")
	require.NoError(t, os.WriteFile(localPath, []byte("steps: []\n"), 0600))

	// The first pull registers the local DAG as untracked; the next must keep it.
	for range 2 {
		result, err := svc.Pull(ctx)
		require.NoError(t, err)
		assert.NotContains(t, result.Deleted, "local")
		assert.NotContains(t, result.Conflicts, "local")
	}
	assert.FileExists(t, localPath)

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "local")
	assert.Equal(t, gitsync.StatusUntracked, status.Items["local"].Status)
}

// A pull keeps a local DAG or Wiki page that the sync never tracked when
// the remote has other content at its path: the item becomes a conflict. A
// local DAG under the other extension, also in a subfolder, takes the
// remote's, rather than stand shadowed beside it. A status read first
// records such files as untracked, which changes nothing.
func TestPullUntrackedAsConflicts(t *testing.T) {
	t.Parallel()

	for name, statusFirst := range map[string]bool{"FirstPull": false, "AfterStatusRead": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			root := t.TempDir()
			remotePath := filepath.Join(root, "remote")
			remoteRepo := initPullExternalTestRepo(t, remotePath)
			commitPullExternalTestFile(t, remoteRepo, remotePath, "etl.yaml", "steps: [remote]\n", "add workflow")
			commitPullExternalTestFile(t, remoteRepo, remotePath, "wiki/runbook.md", "# Remote\n", "add page")
			commitPullExternalTestFile(t, remoteRepo, remotePath, "report.yaml", "steps: [remote]\n", "add report")
			commitPullExternalTestFile(t, remoteRepo, remotePath, "jobs/load.yml", "steps: [remote]\n", "add load")
			dataDir := filepath.Join(root, "data")
			clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
			dagsDir := filepath.Join(root, "dags")
			local := map[string]string{
				filepath.Join(dagsDir, "etl.yaml"):           "steps: [local]\n",
				filepath.Join(dagsDir, "wiki", "runbook.md"): "# Local\n",
			}
			for file, content := range local {
				require.NoError(t, os.MkdirAll(filepath.Dir(file), 0750))
				require.NoError(t, os.WriteFile(file, []byte(content), 0600))
			}
			require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "report.yml"), []byte("steps: [local]\n"), 0600))
			require.NoError(t, os.MkdirAll(filepath.Join(dagsDir, "jobs"), 0750))
			require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "jobs", "load.yaml"), []byte("steps: [local]\n"), 0600))
			svc := gitsync.NewService(&gitsync.Config{Enabled: true, Repository: remotePath, Branch: "main"},
				dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)
			if statusFirst {
				_, err := svc.GetStatus(ctx)
				require.NoError(t, err)
			}

			result, err := svc.Pull(ctx)
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{"etl", "report", "jobs/load", "wiki/runbook"}, result.Conflicts)
			for file, content := range local {
				assert.Equal(t, content, readPullExternalTestFile(t, file))
			}
			assert.Equal(t, "steps: [local]\n", readPullExternalTestFile(t, filepath.Join(dagsDir, "report.yaml")))
			assert.NoFileExists(t, filepath.Join(dagsDir, "report.yml"))
			assert.Equal(t, "steps: [local]\n", readPullExternalTestFile(t, filepath.Join(dagsDir, "jobs", "load.yml")))
			assert.NoFileExists(t, filepath.Join(dagsDir, "jobs", "load.yaml"))
		})
	}
}

func TestPullAfterRacyEdit(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "scripts/run.sh", content: "echo remote\n"},
	})
	localPath := filepath.Join(env.dagsDir, "scripts", "run.sh")
	info, err := os.Stat(localPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(localPath, []byte("echo edited\n"), 0600))
	require.NoError(t, os.Chtimes(localPath, info.ModTime(), info.ModTime()))

	// The first check occurs after the racy-stat window has elapsed.
	time.Sleep(time.Until(info.ModTime().Add(2 * time.Second)))
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "scripts/run.sh", "echo upstream change\n", "change script")
	require.NoError(t, env.seedRepo.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs:   []gitconfig.RefSpec{"refs/heads/main:refs/heads/main"},
	}))

	result, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.Contains(t, result.Conflicts, "scripts/run.sh")
	assert.Equal(t, "echo edited\n", readPullExternalTestFile(t, localPath))
}

func TestPullPreservesPercentInSupportingFileNames(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "assets/100%.txt", "percent\n", "percent")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "assets/literal%2F.txt", "escape\n", "escape")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	assert.Contains(t, result.Synced, "assets/100%.txt")
	assert.Contains(t, result.Synced, "assets/literal%2F.txt")
	assert.FileExists(t, filepath.Join(dagsDir, "assets", "100%.txt"))
	assert.FileExists(t, filepath.Join(dagsDir, "assets", "literal%2F.txt"))

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Contains(t, status.Items, "assets/100%.txt")
	assert.Contains(t, status.Items, "assets/literal%2F.txt")
}

func TestDeleteDetectsSameMetadataEdit(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "scripts/run.sh", content: "echo remote\n"},
	})
	localPath := filepath.Join(env.dagsDir, "scripts", "run.sh")
	info, err := os.Stat(localPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(localPath, []byte("echo edited\n"), 0600))
	require.NoError(t, os.Chtimes(localPath, info.ModTime(), info.ModTime()))

	err = env.svc.Delete(env.ctx, "scripts/run.sh", "delete script", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "local modifications")
	assert.FileExists(t, localPath)
	assert.Equal(t, "echo remote\n", pullExternalFileContent(t, env.remoteRepo, "scripts/run.sh"))
}

func TestDeleteDetectsReappearedEdit(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "scripts/run.sh", content: "echo remote\n"},
	})
	localPath := filepath.Join(env.dagsDir, "scripts", "run.sh")
	require.NoError(t, os.Remove(localPath))
	_, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(localPath, []byte("echo edited\n"), 0600))

	err = env.svc.Delete(env.ctx, "scripts/run.sh", "delete script", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "local modifications")
	assert.Equal(t, "echo edited\n", readPullExternalTestFile(t, localPath))
	assert.Equal(t, "echo remote\n", pullExternalFileContent(t, env.remoteRepo, "scripts/run.sh"))
}

func TestRejectedPushPreservesDestructiveTargets(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []pullExternalTestFile
		run   func(t *testing.T, env *pullExternalPushTest)
	}{
		{
			name: "move",
			files: []pullExternalTestFile{
				{path: "scripts/run.sh", content: "echo run\n"},
			},
			run: func(t *testing.T, env *pullExternalPushTest) {
				_, err := env.svc.Move(env.ctx, "scripts/run.sh", "scripts/job.sh", "move script", false)
				require.Error(t, err)
				assert.Equal(t, "echo run\n", pullExternalFileContent(t, env.remoteRepo, "scripts/run.sh"))
				assertPullExternalHeadFileMissing(t, env.remoteRepo, "scripts/job.sh")
				assert.FileExists(t, filepath.Join(env.dagsDir, "scripts", "run.sh"))
				assert.NoFileExists(t, filepath.Join(env.dagsDir, "scripts", "job.sh"))
				status, statusErr := env.svc.GetStatus(env.ctx)
				require.NoError(t, statusErr)
				assert.Contains(t, status.Items, "scripts/run.sh")
				assert.NotContains(t, status.Items, "scripts/job.sh")
			},
		},
		{
			name: "delete",
			files: []pullExternalTestFile{
				{path: "scripts/run.sh", content: "echo run\n"},
			},
			run: func(t *testing.T, env *pullExternalPushTest) {
				err := env.svc.Delete(env.ctx, "scripts/run.sh", "delete script", false)
				require.Error(t, err)
				assert.Equal(t, "echo run\n", pullExternalFileContent(t, env.remoteRepo, "scripts/run.sh"))
				assert.FileExists(t, filepath.Join(env.dagsDir, "scripts", "run.sh"))
				status, statusErr := env.svc.GetStatus(env.ctx)
				require.NoError(t, statusErr)
				assert.Contains(t, status.Items, "scripts/run.sh")
			},
		},
		{
			name: "batch delete",
			files: []pullExternalTestFile{
				{path: "scripts/run.sh", content: "echo run\n"},
				{path: "scripts/job.sh", content: "echo job\n"},
			},
			run: func(t *testing.T, env *pullExternalPushTest) {
				_, err := env.svc.DeleteBatch(env.ctx, []string{"scripts/run.sh", "scripts/job.sh"}, "delete scripts", false)
				require.Error(t, err)
				assert.Equal(t, "echo run\n", pullExternalFileContent(t, env.remoteRepo, "scripts/run.sh"))
				assert.Equal(t, "echo job\n", pullExternalFileContent(t, env.remoteRepo, "scripts/job.sh"))
				assert.FileExists(t, filepath.Join(env.dagsDir, "scripts", "run.sh"))
				assert.FileExists(t, filepath.Join(env.dagsDir, "scripts", "job.sh"))
				status, statusErr := env.svc.GetStatus(env.ctx)
				require.NoError(t, statusErr)
				assert.Contains(t, status.Items, "scripts/run.sh")
				assert.Contains(t, status.Items, "scripts/job.sh")
			},
		},
		{
			name: "delete all missing",
			// etl.yaml keeps the DAGs directory from looking lost.
			files: []pullExternalTestFile{
				{path: "etl.yaml", content: "steps: []\n"},
				{path: "scripts/run.sh", content: "echo run\n"},
			},
			run: func(t *testing.T, env *pullExternalPushTest) {
				require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "scripts", "run.sh")))
				_, err := env.svc.GetStatus(env.ctx)
				require.NoError(t, err)

				_, err = env.svc.DeleteAllMissing(env.ctx, "delete missing scripts")
				require.Error(t, err)
				assert.Equal(t, "echo run\n", pullExternalFileContent(t, env.remoteRepo, "scripts/run.sh"))
				status, statusErr := env.svc.GetStatus(env.ctx)
				require.NoError(t, statusErr)
				assert.Contains(t, status.Items, "scripts/run.sh")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newPullExternalPushTest(t, tc.files)
			env.advanceRemote(t)
			tc.run(t, env)
			assertPullExternalCloneAt(t, env.dataDir, env.baseHead)
		})
	}
}

func TestFailedPublishRemainsModified(t *testing.T) {
	for _, tc := range []struct {
		name    string
		publish func(context.Context, gitsync.Service) error
	}{
		{
			name: "single",
			publish: func(ctx context.Context, svc gitsync.Service) error {
				_, err := svc.Publish(ctx, "scripts/run.sh", "publish script", false)
				return err
			},
		},
		{
			name: "batch",
			publish: func(ctx context.Context, svc gitsync.Service) error {
				_, err := svc.PublishAll(ctx, "publish scripts", []string{"scripts/run.sh"}, nil)
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newPullExternalPushTest(t, []pullExternalTestFile{
				{path: "scripts/run.sh", content: "echo remote\n"},
			})
			localPath := filepath.Join(env.dagsDir, "scripts", "run.sh")
			require.NoError(t, os.WriteFile(localPath, []byte("echo edited\n"), 0600))
			status, err := env.svc.GetStatus(env.ctx)
			require.NoError(t, err)
			require.Equal(t, gitsync.StatusModified, status.Items["scripts/run.sh"].Status)

			failedCtx, cancel := context.WithCancel(env.ctx)
			cancel()
			err = tc.publish(failedCtx, env.svc)
			require.ErrorIs(t, err, context.Canceled)
			assertPullExternalCloneAt(t, env.dataDir, env.baseHead)

			_, err = env.svc.Pull(env.ctx)
			require.NoError(t, err)
			status, err = env.svc.GetStatus(env.ctx)
			require.NoError(t, err)
			assert.Equal(t, gitsync.StatusModified, status.Items["scripts/run.sh"].Status)
			assert.Equal(t, "echo remote\n", pullExternalFileContent(t, env.remoteRepo, "scripts/run.sh"))

			require.NoError(t, tc.publish(env.ctx, env.svc))
			assert.Equal(t, "echo edited\n", pullExternalFileContent(t, env.remoteRepo, "scripts/run.sh"))
		})
	}
}

func TestForcePublishResolvesRemoteKindChange(t *testing.T) {
	for _, tc := range []struct {
		name            string
		initialPath     string
		replacementPath string
		localContent    string
		kind            gitsync.SyncItemKind
	}{
		{
			name:            "DAG replaces supporting file",
			initialPath:     "task",
			replacementPath: "task.yaml",
			localContent:    "local file\n",
			kind:            gitsync.SyncItemKindFile,
		},
		{
			name:            "supporting file replaces DAG",
			initialPath:     "task.yaml",
			replacementPath: "task",
			localContent:    "steps:\n  - command: local\n",
			kind:            gitsync.SyncItemKindDAG,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newPullExternalPushTest(t, []pullExternalTestFile{{
				path:    tc.initialPath,
				content: "initial\n",
			}})
			require.NoError(t, os.WriteFile(
				filepath.Join(env.dagsDir, filepath.FromSlash(tc.initialPath)),
				[]byte(tc.localContent),
				0600,
			))

			worktree, err := env.seedRepo.Worktree()
			require.NoError(t, err)
			_, err = worktree.Remove(tc.initialPath)
			require.NoError(t, err)
			commitPullExternalTestFile(
				t, env.seedRepo, env.seedPath, tc.replacementPath, "remote replacement\n", "replace kind",
			)
			require.NoError(t, env.seedRepo.Push(&git.PushOptions{
				RemoteName: "upstream",
				RefSpecs: []gitconfig.RefSpec{
					"refs/heads/main:refs/heads/main",
				},
			}))

			result, err := env.svc.Pull(env.ctx)
			require.NoError(t, err)
			assert.Contains(t, result.Conflicts, "task")

			_, err = env.svc.Publish(env.ctx, "task", "keep local kind", true)
			require.NoError(t, err)
			assert.Equal(t, tc.localContent, pullExternalFileContent(t, env.remoteRepo, tc.initialPath))
			assertPullExternalHeadFileMissing(t, env.remoteRepo, tc.replacementPath)

			_, err = env.svc.Pull(env.ctx)
			require.NoError(t, err)
			status, err := env.svc.GetStatus(env.ctx)
			require.NoError(t, err)
			assert.Equal(t, gitsync.StatusSynced, status.Items["task"].Status)
			assert.Equal(t, tc.kind, status.Items["task"].Kind)
		})
	}
}

func TestForceDeleteResolvesRemoteKindChange(t *testing.T) {
	for _, tc := range []struct {
		name            string
		initialPath     string
		replacementPath string
		batch           bool
	}{
		{
			name:            "single delete supporting file replaced by DAG",
			initialPath:     "task",
			replacementPath: "task.yaml",
		},
		{
			name:            "batch delete DAG replaced by supporting file",
			initialPath:     "task.yaml",
			replacementPath: "task",
			batch:           true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newPullExternalPushTest(t, []pullExternalTestFile{{
				path:    tc.initialPath,
				content: "initial\n",
			}})
			require.NoError(t, os.WriteFile(
				filepath.Join(env.dagsDir, filepath.FromSlash(tc.initialPath)),
				[]byte("local change\n"),
				0600,
			))

			worktree, err := env.seedRepo.Worktree()
			require.NoError(t, err)
			_, err = worktree.Remove(tc.initialPath)
			require.NoError(t, err)
			commitPullExternalTestFile(
				t, env.seedRepo, env.seedPath, tc.replacementPath, "remote replacement\n", "replace kind",
			)
			require.NoError(t, env.seedRepo.Push(&git.PushOptions{
				RemoteName: "upstream",
				RefSpecs: []gitconfig.RefSpec{
					"refs/heads/main:refs/heads/main",
				},
			}))

			result, err := env.svc.Pull(env.ctx)
			require.NoError(t, err)
			assert.Contains(t, result.Conflicts, "task")

			if tc.batch {
				deleted, err := env.svc.DeleteBatch(env.ctx, []string{"task"}, "delete task", true)
				require.NoError(t, err)
				assert.Equal(t, []string{"task"}, deleted)
			} else {
				require.NoError(t, env.svc.Delete(env.ctx, "task", "delete task", true))
			}

			assertPullExternalHeadFileMissing(t, env.remoteRepo, tc.initialPath)
			assertPullExternalHeadFileMissing(t, env.remoteRepo, tc.replacementPath)
			for _, filePath := range []string{tc.initialPath, tc.replacementPath} {
				_, err := os.Stat(filepath.Join(env.dagsDir, filepath.FromSlash(filePath)))
				assert.True(t, os.IsNotExist(err))
			}

			result, err = env.svc.Pull(env.ctx)
			require.NoError(t, err)
			assert.NotContains(t, result.Synced, "task")
			status, err := env.svc.GetStatus(env.ctx)
			require.NoError(t, err)
			assert.NotContains(t, status.Items, "task")
		})
	}
}

func TestSupportingFileNamedBaseOperations(t *testing.T) {
	env := newPullExternalPushTest(t, []pullExternalTestFile{{
		path:    "base",
		content: "initial\n",
	}})
	localPath := filepath.Join(env.dagsDir, "base")
	require.NoError(t, os.WriteFile(localPath, []byte("edited\n"), 0600))
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Equal(t, gitsync.StatusModified, status.Items["base"].Status)

	_, err = env.svc.PublishAll(env.ctx, "publish base", []string{"base"}, nil)
	require.NoError(t, err)
	assert.Equal(t, "edited\n", pullExternalFileContent(t, env.remoteRepo, "base"))

	require.NoError(t, moveError(env.svc.Move(env.ctx, "base", "renamed", "move base", false)))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "base")
	assert.Equal(t, "edited\n", pullExternalFileContent(t, env.remoteRepo, "renamed"))
	assert.NoFileExists(t, localPath)
	assert.Equal(t, "edited\n", readPullExternalTestFile(t, filepath.Join(env.dagsDir, "renamed")))
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, "base")
	assert.Equal(t, gitsync.SyncItemKindFile, status.Items["renamed"].Kind)
	assert.Equal(t, gitsync.StatusSynced, status.Items["renamed"].Status)
}

func TestSupportingFileModeChangeIsModified(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose the Git executable bit as a POSIX mode")
	}
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalExecutableFile(t, remoteRepo, remotePath, "scripts/run.sh", "echo ok\n", "script")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

	_, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(filepath.Join(dagsDir, "scripts", "run.sh"), 0600))

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusModified, status.Items["scripts/run.sh"].Status)
	diff, err := svc.GetSyncItemDiff(ctx, "scripts/run.sh")
	require.NoError(t, err)
	require.NotNil(t, diff.LocalExecutable)
	require.NotNil(t, diff.RemoteExecutable)
	assert.False(t, *diff.LocalExecutable)
	assert.True(t, *diff.RemoteExecutable)
}

func TestPullRejectsSupportingFileIDCollision(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "workflow.yaml", "steps: []\n", "workflow")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "workflow", "supporting data\n", "supporting file")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

	_, err := svc.Pull(ctx)
	require.Error(t, err)
	var validationErr *gitsync.ValidationError
	require.ErrorAs(t, err, &validationErr)
	assert.Contains(t, validationErr.Message, "collides")
	assert.NoFileExists(t, filepath.Join(dagsDir, "workflow.yaml"))
}

func TestSupportingFileWriteLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose the Git executable bit as a POSIX mode")
	}
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote.git")
	remoteRepo, err := git.PlainInit(remotePath, true)
	require.NoError(t, err)
	require.NoError(t, remoteRepo.Storer.SetReference(plumbing.NewSymbolicReference(
		plumbing.HEAD,
		plumbing.NewBranchReferenceName("main"),
	)))
	seedPath := filepath.Join(root, "seed")
	seedRepo := initPullExternalTestRepo(t, seedPath)
	commitPullExternalTestFile(t, seedRepo, seedPath, "scripts/run.sh", "echo initial\n", "script")
	commitPullExternalTestFile(t, seedRepo, seedPath, "scripts/missing.sh", "echo missing\n", "missing script")
	_, err = seedRepo.CreateRemote(&gitconfig.RemoteConfig{Name: "upstream", URLs: []string{remotePath}})
	require.NoError(t, err)
	require.NoError(t, seedRepo.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs: []gitconfig.RefSpec{
			"refs/heads/main:refs/heads/main",
		},
	}))

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:     true,
		Repository:  remotePath,
		Branch:      "main",
		PushEnabled: true,
		Commit: gitsync.CommitConfig{
			AuthorName:  "Test User",
			AuthorEmail: "test@example.com",
		},
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

	_, err = svc.Pull(ctx)
	require.NoError(t, err)

	missingPath := filepath.Join(dagsDir, "scripts", "missing.sh")
	require.NoError(t, os.Remove(missingPath))
	_, err = svc.GetStatus(ctx)
	require.NoError(t, err)

	secretPath := filepath.Join(root, "secret")
	require.NoError(t, os.WriteFile(secretPath, []byte("secret\n"), 0600))
	linkPath := filepath.Join(dagsDir, "scripts", "leak.sh")
	require.NoError(t, os.Symlink(secretPath, linkPath))

	_, err = svc.Move(ctx, "scripts/missing.sh", "scripts/leak.sh", "reject symlink", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "symlink")
	assert.Equal(t, "echo missing\n", pullExternalFileContent(t, remoteRepo, "scripts/missing.sh"))
	assertPullExternalHeadFileMissing(t, remoteRepo, "scripts/leak.sh")
	secret, err := os.ReadFile(secretPath)
	require.NoError(t, err)
	assert.Equal(t, "secret\n", string(secret))

	localPath := filepath.Join(dagsDir, "scripts", "run.sh")
	require.NoError(t, os.WriteFile(localPath, []byte("echo published\n"), 0700))
	require.NoError(t, os.Chmod(localPath, 0700))
	_, err = svc.GetStatus(ctx)
	require.NoError(t, err)
	_, err = svc.Publish(ctx, "scripts/run.sh", "publish script", false)
	require.NoError(t, err)

	file := pullExternalHeadFile(t, remoteRepo, "scripts/run.sh")
	content, err := file.Contents()
	require.NoError(t, err)
	assert.Equal(t, "echo published\n", content)
	assert.Equal(t, filemode.Executable, file.Mode)

	existingPath := filepath.Join(dagsDir, "scripts", "existing.sh")
	require.NoError(t, os.WriteFile(existingPath, []byte("keep local\n"), 0600))
	_, err = svc.GetStatus(ctx)
	require.NoError(t, err)
	_, err = svc.Move(ctx, "scripts/run.sh", "scripts/existing.sh", "reject existing destination", false)
	require.Error(t, err)
	assert.Equal(t, "keep local\n", readPullExternalTestFile(t, existingPath))
	assert.Equal(t, "echo published\n", readPullExternalTestFile(t, localPath))
	assertPullExternalHeadFileMissing(t, remoteRepo, "scripts/existing.sh")

	require.NoError(t, moveError(svc.Move(ctx, "scripts/run.sh", "scripts/job.sh", "move script", false)))
	assertPullExternalHeadFileMissing(t, remoteRepo, "scripts/run.sh")
	file = pullExternalHeadFile(t, remoteRepo, "scripts/job.sh")
	assert.Equal(t, filemode.Executable, file.Mode)

	require.NoError(t, svc.Delete(ctx, "scripts/job.sh", "delete script", false))
	assertPullExternalHeadFileMissing(t, remoteRepo, "scripts/job.sh")
	assert.NoFileExists(t, filepath.Join(dagsDir, "scripts", "job.sh"))
}

func TestSupportingFileExecutableModePreserved(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "scripts/single.sh", content: "echo initial\n", executable: true},
		{path: "scripts/batch.sh", content: "echo initial\n", executable: true},
	})

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusSynced, status.Items["scripts/single.sh"].Status)
	assert.Equal(t, gitsync.StatusSynced, status.Items["scripts/batch.sh"].Status)

	require.NoError(t, os.WriteFile(
		filepath.Join(env.dagsDir, "scripts", "single.sh"),
		[]byte("echo single\n"),
		0600,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(env.dagsDir, "scripts", "batch.sh"),
		[]byte("echo batch\n"),
		0600,
	))
	_, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)

	_, err = env.svc.Publish(env.ctx, "scripts/single.sh", "publish single", false)
	require.NoError(t, err)
	_, err = env.svc.PublishAll(env.ctx, "publish batch", []string{"scripts/batch.sh"}, nil)
	require.NoError(t, err)

	assert.Equal(t, filemode.Executable, pullExternalHeadFile(t, env.remoteRepo, "scripts/single.sh").Mode)
	assert.Equal(t, filemode.Executable, pullExternalHeadFile(t, env.remoteRepo, "scripts/batch.sh").Mode)

	require.NoError(t, moveError(env.svc.Move(
		env.ctx,
		"scripts/single.sh",
		"scripts/moved.sh",
		"move executable",
		false,
	)))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "scripts/single.sh")
	assert.Equal(t, filemode.Executable, pullExternalHeadFile(t, env.remoteRepo, "scripts/moved.sh").Mode)
}

// Two DAGs are renamed on the disk. A batch publish of the new files with
// the deletion of one old file commits both in one commit. The other
// deletion is not named, so the branch keeps its file.
func TestPublishAllRename(t *testing.T) {
	t.Parallel()

	const etl = "steps:\n  - command: echo etl\n"
	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "etl.yaml", content: etl},
		{path: "report.yaml", content: "steps:\n  - command: echo report\n"},
	})
	for oldName, newName := range map[string]string{"etl": "nightly", "report": "weekly"} {
		require.NoError(t, os.Rename(filepath.Join(env.dagsDir, oldName+".yaml"), filepath.Join(env.dagsDir, newName+".yaml")))
	}
	_, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)

	result, err := env.svc.PublishAll(env.ctx, "rename etl", []string{"nightly", "weekly"}, []string{"etl"})
	require.NoError(t, err)
	assert.Equal(t, []string{"nightly", "weekly"}, result.Synced)
	assert.Equal(t, []string{"etl"}, result.Deleted)

	head, err := env.remoteRepo.Head()
	require.NoError(t, err)
	commit, err := env.remoteRepo.CommitObject(head.Hash())
	require.NoError(t, err)
	assert.Equal(t, []plumbing.Hash{env.baseHead}, commit.ParentHashes)
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "etl.yaml")
	assert.Equal(t, etl, pullExternalFileContent(t, env.remoteRepo, "nightly.yaml"))
	pullExternalHeadFile(t, env.remoteRepo, "report.yaml")

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, "etl")
	assert.Equal(t, gitsync.StatusSynced, status.Items["nightly"].Status)
	assert.Equal(t, gitsync.StatusMissing, status.Items["report"].Status)
}

// A file that is back since the status read was not deleted on purpose, so
// a batch publish that names its deletion commits nothing.
func TestPublishAllRefusesDeletionOfFileThatIsBack(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "etl.yaml", content: "steps:\n  - command: echo etl\n"},
		{path: "report.yaml", content: "steps:\n  - command: echo report\n"},
	})
	etlPath := filepath.Join(env.dagsDir, "etl.yaml")
	require.NoError(t, os.Remove(etlPath))
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "report.yaml"), []byte("steps:\n  - command: echo edited\n"), 0600))
	_, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(etlPath, []byte("steps:\n  - command: echo back\n"), 0600))

	_, err = env.svc.PublishAll(env.ctx, "delete etl", []string{"report"}, []string{"etl"})
	var validationErr *gitsync.ValidationError
	require.ErrorAs(t, err, &validationErr)
	assert.Equal(t, "etl", validationErr.Field)

	head, err := env.remoteRepo.Head()
	require.NoError(t, err)
	assert.Equal(t, env.baseHead, head.Hash())
}

// A batch publish deletes a file only when the caller names its deletion,
// so a list read before the file went missing deletes nothing. A refusal
// commits nothing.
func TestPublishAllRefusesUnchosenDeletion(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "etl.yaml", content: "steps:\n  - command: echo etl\n"},
		{path: "report.yaml", content: "steps:\n  - command: echo report\n"},
	})
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "etl.yaml")))
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "report.yaml"), []byte("steps:\n  - command: echo edited\n"), 0600))
	_, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		itemIDs, deleteIDs []string
		message            string
	}{
		"missing item to publish":       {itemIDs: []string{"etl"}, message: `sync item "etl" is missing from disk`},
		"deletion of an edited item":    {deleteIDs: []string{"report"}, message: `sync item "report" is not missing`},
		"item to publish and to delete": {itemIDs: []string{"report"}, deleteIDs: []string{"report"}, message: `sync item "report" is both to publish and to delete`},
	} {
		_, err := env.svc.PublishAll(env.ctx, "", tc.itemIDs, tc.deleteIDs)
		var validationErr *gitsync.ValidationError
		require.ErrorAs(t, err, &validationErr, name)
		assert.Contains(t, validationErr.Message, tc.message, name)
	}

	head, err := env.remoteRepo.Head()
	require.NoError(t, err)
	assert.Equal(t, env.baseHead, head.Hash())
}

// The deletion of a rename without its new file would lose the file from
// the branch, so a new file that cannot be read stops the whole commit.
func TestPublishAllRefusesRenameWithUnreadableFile(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "etl.yaml", content: "steps:\n  - command: echo etl\n"},
	})
	nightly := filepath.Join(env.dagsDir, "nightly.yaml")
	require.NoError(t, os.Rename(filepath.Join(env.dagsDir, "etl.yaml"), nightly))
	_, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	makeUnreadable(t, nightly)

	_, err = env.svc.PublishAll(env.ctx, "rename etl", []string{"nightly"}, []string{"etl"})
	require.ErrorContains(t, err, "nightly")

	head, err := env.remoteRepo.Head()
	require.NoError(t, err)
	assert.Equal(t, env.baseHead, head.Hash())
}

// A shell reads a script while it runs it. A pull that changes the script
// leaves the file that the shell has open as it was: the shell reads the old
// text to its end, and the next start reads the new one. Windows refuses to
// replace a file that is open, so there the pull fails, names the file, and
// changes it once the reader has closed it.
func TestPullKeepsOpenScriptWhole(t *testing.T) {
	t.Parallel()

	const (
		oldScript = "#!/bin/sh\necho old-1\nsleep 3\necho old-2\necho old-3\n"
		newScript = "#!/bin/sh\n# new\necho NEW-1\necho NEW-2\necho NEW-3\necho NEW-4\n"
	)
	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "scripts/run.sh", content: oldScript, executable: true}})
	scriptsDir := filepath.Join(env.dagsDir, "scripts")
	scriptPath := filepath.Join(scriptsDir, "run.sh")
	reader, err := os.Open(scriptPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reader.Close() })
	firstLine := make([]byte, len("#!/bin/sh\n"))
	_, err = io.ReadFull(reader, firstLine)
	require.NoError(t, err)

	commitPullExternalExecutableFile(t, env.seedRepo, env.seedPath, "scripts/run.sh", newScript, "change script")
	env.pushSeed(t)
	_, err = env.svc.Pull(env.ctx)
	if runtime.GOOS == "windows" {
		require.ErrorContains(t, err, "scripts/run.sh")
	} else {
		require.NoError(t, err)
	}

	rest, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, oldScript, string(firstLine)+string(rest))
	require.NoError(t, reader.Close())
	if runtime.GOOS == "windows" {
		_, err = env.svc.Pull(env.ctx)
		require.NoError(t, err)
	}
	content, err := os.ReadFile(scriptPath)
	require.NoError(t, err)
	assert.Equal(t, newScript, string(content))
	entries, err := os.ReadDir(scriptsDir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "a temporary file is left beside the script")
}

// A pull that changes an executable script keeps it executable, and a change
// of the execute bit alone arrives as well.
func TestPullAppliesExecuteBit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps no execute bit")
	}
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "scripts/run.sh", content: "echo old\n", executable: true},
		{path: "scripts/tool.sh", content: "echo tool\n"},
	})
	commitPullExternalExecutableFile(t, env.seedRepo, env.seedPath, "scripts/run.sh", "echo new\n", "change run")
	commitPullExternalExecutableFile(t, env.seedRepo, env.seedPath, "scripts/tool.sh", "echo tool\n", "make tool executable")
	env.pushSeed(t)

	_, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)

	for _, name := range []string{"run.sh", "tool.sh"} {
		info, err := os.Stat(filepath.Join(env.dagsDir, "scripts", name))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), name)
	}
}

func TestPullAdoptsLegacyDocsDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "docs/operations/deploy.md", "# Deploy\n", "initial")

	dataDir := filepath.Join(root, "data")
	repoPath := filepath.Join(dataDir, "gitsync", "repo")
	_, err := git.PlainCloneContext(ctx, repoPath, false, &git.CloneOptions{
		URL:           remotePath,
		ReferenceName: plumbing.NewBranchReferenceName("main"),
		SingleBranch:  true,
		Depth:         1,
	})
	require.NoError(t, err)

	dagsDir := filepath.Join(root, "dags")
	wikiPath := filepath.Join(root, "content")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, wikiPath, "", dataDir)

	result, err := svc.Pull(ctx)

	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Contains(t, result.Synced, "docs/operations/deploy")

	content, err := os.ReadFile(filepath.Join(wikiPath, "operations", "deploy.md"))
	require.NoError(t, err)
	assert.Equal(t, "# Deploy\n", string(content))
	_, err = os.Stat(filepath.Join(dagsDir, "docs", "operations", "deploy.md"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestPullReturnsErrorWhenMissingDAGsDirCannotBeCreated(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "initial.yaml", "steps: []\n", "initial")

	dataDir := filepath.Join(root, "data")
	repoPath := filepath.Join(dataDir, "gitsync", "repo")
	_, err := git.PlainCloneContext(ctx, repoPath, false, &git.CloneOptions{
		URL:           remotePath,
		ReferenceName: plumbing.NewBranchReferenceName("main"),
		SingleBranch:  true,
		Depth:         1,
	})
	require.NoError(t, err)

	blockingFile := filepath.Join(root, "dags-parent")
	require.NoError(t, os.WriteFile(blockingFile, []byte("not a directory\n"), 0600))
	dagsDir := filepath.Join(blockingFile, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "docs"), "", dataDir)

	result, err := svc.Pull(ctx)

	require.Error(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Success)
	assert.Equal(t, "Failed to sync files", result.Message)
	assert.Contains(t, err.Error(), "failed to write")
}

func TestPullSyncsWikiPageAttachments(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)

	pngBytes := string([]byte{0x89, 'P', 'N', 'G', 0x00, 0x01, 0xFF})
	commitPullExternalTestFile(t, remoteRepo, remotePath, "wiki/guides/setup.md", "# Setup\n", "page")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "wiki/.attachments/guides/setup/logo.png", pngBytes, "asset")
	// Hostile or malformed asset paths must never reach the local disk:
	// a reserved extension and a file with no doc segment.
	commitPullExternalTestFile(t, remoteRepo, remotePath, "wiki/.attachments/guides/setup/evil.md", "# evil\n", "evil")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "wiki/.attachments/stray.png", "stray", "stray")

	dataDir := filepath.Join(root, "data")
	_, err := git.PlainCloneContext(ctx, filepath.Join(dataDir, "gitsync", "repo"), false, &git.CloneOptions{
		URL:           remotePath,
		ReferenceName: plumbing.NewBranchReferenceName("main"),
		SingleBranch:  true,
		Depth:         1,
	})
	require.NoError(t, err)

	dagsDir := filepath.Join(root, "dags")
	wikiDir := filepath.Join(dagsDir, "wiki")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, wikiDir, "", dataDir)

	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.True(t, result.Success)

	assetID := "wiki/.attachments/guides/setup/logo.png"
	assert.Contains(t, result.Synced, assetID)

	localAsset := filepath.Join(wikiDir, ".attachments", "guides", "setup", "logo.png")
	content, err := os.ReadFile(localAsset)
	require.NoError(t, err)
	assert.Equal(t, pngBytes, string(content))

	_, err = os.Lstat(filepath.Join(wikiDir, ".attachments", "guides", "setup", "evil.md"))
	assert.True(t, os.IsNotExist(err))
	_, err = os.Lstat(filepath.Join(wikiDir, ".attachments", "stray.png"))
	assert.True(t, os.IsNotExist(err))

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assetState := status.Items[assetID]
	require.NotNil(t, assetState)
	assert.Equal(t, gitsync.SyncItemKindWikiPageAsset, assetState.Kind)
	assert.Equal(t, gitsync.StatusSynced, assetState.Status)
	assert.NotContains(t, status.Items, "wiki/.attachments/guides/setup/evil")
	assert.NotContains(t, status.Items, "wiki/.attachments/guides/setup/evil.md")
	assert.NotContains(t, status.Items, "wiki/.attachments/stray.png")

	// A second pull is idempotent.
	result, err = svc.Pull(ctx)
	require.NoError(t, err)
	require.True(t, result.Success)

	// Local modification surfaces as modified, and the diff withholds the
	// binary content while reporting sizes. An edit older than the stat
	// cache's racy window lets the status record the file's stat, and the
	// diff then reads no byte of it, which it could not.
	require.NoError(t, os.WriteFile(localAsset, []byte("changed-bytes"), 0600))
	edited := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(localAsset, edited, edited))
	status, err = svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusModified, status.Items[assetID].Status)
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Chmod(localAsset, 0000))
		defer func() {
			_ = os.Chmod(localAsset, 0600)
		}()
	}

	diff, err := svc.GetSyncItemDiff(ctx, assetID)
	require.NoError(t, err)
	assert.Equal(t, gitsync.ComputeContentHash([]byte("changed-bytes")), diff.Revision)
	assert.True(t, diff.Binary)
	assert.Empty(t, diff.LocalContent)
	assert.Empty(t, diff.RemoteContent)
	require.NotNil(t, diff.LocalSize)
	require.NotNil(t, diff.RemoteSize)
	assert.Equal(t, int64(len("changed-bytes")), *diff.LocalSize)
	assert.Equal(t, int64(len(pngBytes)), *diff.RemoteSize)
}

type pullExternalTestFile struct {
	path       string
	content    string
	executable bool
}

type pullExternalPushTest struct {
	ctx          context.Context
	remotePath   string
	remoteRepo   *git.Repository
	seedRepo     *git.Repository
	seedPath     string
	dataDir      string
	dagsDir      string
	calendarsDir string
	svc          gitsync.Service
	baseHead     plumbing.Hash
}

func newPullExternalPushTest(t *testing.T, files []pullExternalTestFile) *pullExternalPushTest {
	t.Helper()
	return newPullExternalPushTestAt(t, "", files)
}

// newPullExternalPushTestAt is newPullExternalPushTest with the sync path
// syncPath, under which files must lie to be synced.
func newPullExternalPushTestAt(t *testing.T, syncPath string, files []pullExternalTestFile, opts ...gitsync.ServiceOption) *pullExternalPushTest {
	t.Helper()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote.git")
	remoteRepo, err := git.PlainInit(remotePath, true)
	require.NoError(t, err)
	require.NoError(t, remoteRepo.Storer.SetReference(plumbing.NewSymbolicReference(
		plumbing.HEAD,
		plumbing.NewBranchReferenceName("main"),
	)))

	seedPath := filepath.Join(root, "seed")
	seedRepo := initPullExternalTestRepo(t, seedPath)
	var baseHead plumbing.Hash
	for _, file := range files {
		if file.executable {
			baseHead = commitPullExternalExecutableFile(t, seedRepo, seedPath, file.path, file.content, "add "+file.path)
		} else {
			baseHead = commitPullExternalTestFile(t, seedRepo, seedPath, file.path, file.content, "add "+file.path)
		}
	}
	_, err = seedRepo.CreateRemote(&gitconfig.RemoteConfig{Name: "upstream", URLs: []string{remotePath}})
	require.NoError(t, err)
	require.NoError(t, seedRepo.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs: []gitconfig.RefSpec{
			"refs/heads/main:refs/heads/main",
		},
	}))

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	calendarsDir := filepath.Join(root, "calendars")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:     true,
		Repository:  remotePath,
		Branch:      "main",
		Path:        syncPath,
		PushEnabled: true,
		Commit: gitsync.CommitConfig{
			AuthorName:  "Test User",
			AuthorEmail: "test@example.com",
		},
	}, dagsDir, filepath.Join(dagsDir, "wiki"), calendarsDir, dataDir, opts...)
	_, err = svc.Pull(ctx)
	require.NoError(t, err)

	return &pullExternalPushTest{
		ctx:          ctx,
		remotePath:   remotePath,
		remoteRepo:   remoteRepo,
		seedRepo:     seedRepo,
		seedPath:     seedPath,
		dataDir:      dataDir,
		dagsDir:      dagsDir,
		calendarsDir: calendarsDir,
		svc:          svc,
		baseHead:     baseHead,
	}
}

func (e *pullExternalPushTest) advanceRemote(t *testing.T) {
	t.Helper()

	commitPullExternalTestFile(t, e.seedRepo, e.seedPath, "remote.txt", "advanced\n", "advance remote")
	require.NoError(t, e.seedRepo.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs: []gitconfig.RefSpec{
			"refs/heads/main:refs/heads/main",
		},
	}))
}

func assertPullExternalCloneAt(t *testing.T, dataDir string, want plumbing.Hash) {
	t.Helper()

	repo, err := git.PlainOpen(filepath.Join(dataDir, "gitsync", "repo"))
	require.NoError(t, err)
	head, err := repo.Head()
	require.NoError(t, err)
	assert.Equal(t, want, head.Hash())
	worktree, err := repo.Worktree()
	require.NoError(t, err)
	status, err := worktree.Status()
	require.NoError(t, err)
	assert.True(t, status.IsClean(), status.String())
}

func TestPullReturnsErrorWhenStateCannotBeRead(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "initial.yaml", "steps: []\n", "initial")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "gitsync", "state.json"), []byte("{"), 0600))

	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "docs"), "", dataDir)

	result, err := svc.Pull(ctx)

	require.Error(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Success)
	assert.Contains(t, err.Error(), "failed to parse state file")
}

func TestStatusKeepsPullErrorWhenStateCouldNotBeRead(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "initial.yaml", "steps: []\n", "initial")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	statePath := filepath.Join(dataDir, "gitsync", "state.json")

	dagsDir := filepath.Join(root, "dags")
	cfg := &gitsync.Config{Enabled: true, Repository: remotePath, Branch: "main"}
	svc := gitsync.NewService(cfg, dagsDir, filepath.Join(dagsDir, "docs"), "", dataDir)

	_, err := svc.Pull(ctx)
	require.NoError(t, err)
	before, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, "success", before.LastSyncStatus)
	good, err := os.ReadFile(statePath)
	require.NoError(t, err)

	// A fresh service has no cached state, so the broken file is read.
	svc = gitsync.NewService(cfg, dagsDir, filepath.Join(dagsDir, "docs"), "", dataDir)
	require.NoError(t, os.WriteFile(statePath, []byte("{"), 0600))
	_, err = svc.Pull(ctx)
	require.Error(t, err)

	// Once the file is readable again, the status still reports the failure.
	require.NoError(t, os.WriteFile(statePath, good, 0600))
	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.SummaryError, status.Summary)
	assert.Equal(t, "error", status.LastSyncStatus)
	require.NotNil(t, status.LastError)
	assert.Contains(t, *status.LastError, "failed to parse state file")

	// A successful pull clears it.
	_, err = svc.Pull(ctx)
	require.NoError(t, err)
	status, err = svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, "success", status.LastSyncStatus)
	assert.Nil(t, status.LastError)
}

func initPullExternalTestRepo(t *testing.T, repoPath string) *git.Repository {
	t.Helper()

	repo, err := git.PlainInit(repoPath, false)
	require.NoError(t, err)
	require.NoError(t, repo.Storer.SetReference(plumbing.NewSymbolicReference(
		plumbing.HEAD,
		plumbing.NewBranchReferenceName("main"),
	)))
	_, err = repo.CreateRemote(&gitconfig.RemoteConfig{Name: "origin", URLs: []string{repoPath}})
	require.NoError(t, err)
	return repo
}

func clonePullExternalTestRepo(ctx context.Context, t *testing.T, dataDir, remotePath string) {
	t.Helper()

	_, err := git.PlainCloneContext(ctx, filepath.Join(dataDir, "gitsync", "repo"), false, &git.CloneOptions{
		URL:           remotePath,
		ReferenceName: plumbing.NewBranchReferenceName("main"),
		SingleBranch:  true,
		Depth:         1,
	})
	require.NoError(t, err)
}

// moveError returns the error of a move whose result does not matter.
func moveError(_ *gitsync.SyncResult, err error) error {
	return err
}

func commitPullExternalTestFile(t *testing.T, repo *git.Repository, repoPath, filePath, content, message string) plumbing.Hash {
	t.Helper()

	fullPath := filepath.Join(repoPath, filePath)
	require.NoError(t, os.MkdirAll(filepath.Dir(fullPath), 0755))
	require.NoError(t, os.WriteFile(fullPath, []byte(content), 0644))

	wt, err := repo.Worktree()
	require.NoError(t, err)
	_, err = wt.Add(filePath)
	require.NoError(t, err)

	hash, err := wt.Commit(message, &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test User",
			Email: "test@example.com",
			When:  time.Now(),
		},
	})
	require.NoError(t, err)
	return hash
}

func commitPullExternalExecutableFile(t *testing.T, repo *git.Repository, repoPath, filePath, content, message string) plumbing.Hash {
	t.Helper()

	fullPath := filepath.Join(repoPath, filePath)
	require.NoError(t, os.MkdirAll(filepath.Dir(fullPath), 0755))
	require.NoError(t, os.WriteFile(fullPath, []byte(content), 0755))
	require.NoError(t, os.Chmod(fullPath, 0755))

	wt, err := repo.Worktree()
	require.NoError(t, err)
	_, err = wt.Add(filePath)
	require.NoError(t, err)
	idx, err := repo.Storer.Index()
	require.NoError(t, err)
	entry, err := idx.Entry(filepath.ToSlash(filePath))
	require.NoError(t, err)
	entry.Mode = filemode.Executable
	require.NoError(t, repo.Storer.SetIndex(idx))

	hash, err := wt.Commit(message, &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test User",
			Email: "test@example.com",
			When:  time.Now(),
		},
	})
	require.NoError(t, err)
	return hash
}

func removePullExternalTestFile(t *testing.T, repo *git.Repository, filePath, message string) plumbing.Hash {
	t.Helper()

	wt, err := repo.Worktree()
	require.NoError(t, err)
	_, err = wt.Remove(filePath)
	require.NoError(t, err)

	hash, err := wt.Commit(message, &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test User",
			Email: "test@example.com",
			When:  time.Now(),
		},
	})
	require.NoError(t, err)
	return hash
}

func pullExternalHeadFile(t *testing.T, repo *git.Repository, filePath string) *object.File {
	t.Helper()

	head, err := repo.Head()
	require.NoError(t, err)
	commit, err := repo.CommitObject(head.Hash())
	require.NoError(t, err)
	tree, err := commit.Tree()
	require.NoError(t, err)
	file, err := tree.File(filePath)
	require.NoError(t, err)
	return file
}

func pullExternalFileContent(t *testing.T, repo *git.Repository, filePath string) string {
	t.Helper()

	content, err := pullExternalHeadFile(t, repo, filePath).Contents()
	require.NoError(t, err)
	return content
}

func readPullExternalTestFile(t *testing.T, filePath string) string {
	t.Helper()

	content, err := os.ReadFile(filePath)
	require.NoError(t, err)
	return string(content)
}

func assertPullExternalHeadFileMissing(t *testing.T, repo *git.Repository, filePath string) {
	t.Helper()

	head, err := repo.Head()
	require.NoError(t, err)
	commit, err := repo.CommitObject(head.Hash())
	require.NoError(t, err)
	tree, err := commit.Tree()
	require.NoError(t, err)
	_, err = tree.File(filePath)
	require.Error(t, err)
}

// After the configured path changes, a pull at the same commit takes each
// unedited item from the new path, keeps a local edit the new path does not
// change, removes an unedited item only the old path has, and marks an
// edited one a conflict, as a remote delete does.
func TestPullAfterPathChange(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	for _, file := range []struct{ path, content string }{
		{"old/etl.yaml", "steps: [old]\n"},
		{"new/etl.yaml", "steps: [new]\n"},
		{"old/kept.yaml", "steps: [kept]\n"},
		{"new/kept.yaml", "steps: [kept]\n"},
		{"old/legacy.yaml", "steps: [legacy]\n"},
		{"old/notes.yaml", "steps: [notes]\n"},
	} {
		commitPullExternalTestFile(t, remoteRepo, remotePath, file.path, file.content, "add "+file.path)
	}
	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	service := func(path string) gitsync.Service {
		return gitsync.NewService(&gitsync.Config{Enabled: true, Repository: remotePath, Branch: "main", Path: path},
			dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)
	}
	_, err := service("old").Pull(ctx)
	require.NoError(t, err)
	local := func(name string) string { return filepath.Join(dagsDir, name+".yaml") }
	require.NoError(t, os.WriteFile(local("kept"), []byte("steps: [edited]\n"), 0600))
	require.NoError(t, os.WriteFile(local("notes"), []byte("steps: [edited]\n"), 0600))

	svc := service("new")
	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	assert.Equal(t, "steps: [new]\n", readPullExternalTestFile(t, local("etl")))
	assert.Equal(t, "steps: [edited]\n", readPullExternalTestFile(t, local("kept")))
	assert.NoFileExists(t, local("legacy"))
	assert.Equal(t, "steps: [edited]\n", readPullExternalTestFile(t, local("notes")))
	assert.Equal(t, []string{"notes"}, result.Conflicts)
	assert.Contains(t, result.Deleted, "legacy")
	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusSynced, status.Items["etl"].Status)
	assert.Equal(t, gitsync.StatusModified, status.Items["kept"].Status)
}

// A state file written before it recorded the synced path makes the next
// pull compare every item once. That pull neither overwrites a local edit
// nor marks an unedited item a conflict.
func TestPullWithStateWithoutPath(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "dags/edited.yaml", "steps: [remote]\n", "add edited")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "dags/unchanged.yaml", "steps: [remote]\n", "add unchanged")
	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	service := func() gitsync.Service {
		return gitsync.NewService(&gitsync.Config{Enabled: true, Repository: remotePath, Branch: "main", Path: "dags"},
			dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)
	}
	_, err := service().Pull(ctx)
	require.NoError(t, err)
	removeStatePath(t, dataDir, "dags")
	edited := filepath.Join(dagsDir, "edited.yaml")
	require.NoError(t, os.WriteFile(edited, []byte("steps: [local]\n"), 0600))

	// A new service reads the state file, as a server started after an
	// upgrade does.
	svc := service()
	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	assert.Empty(t, result.Conflicts)
	assert.Equal(t, "steps: [local]\n", readPullExternalTestFile(t, edited))
	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusModified, status.Items["edited"].Status)
	assert.Equal(t, gitsync.StatusSynced, status.Items["unchanged"].Status)
}

// A state file written before it recorded the synced path counts as
// synced at the configured path, so publish goes on after an upgrade.
func TestWritesAfterUpgrade(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "dags/etl.yaml", content: "steps: []\n"}})
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	cfg.Path = "dags"
	service := func() gitsync.Service {
		return gitsync.NewService(cfg, env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir)
	}
	_, err = service().Pull(env.ctx)
	require.NoError(t, err)
	removeStatePath(t, env.dataDir, "dags")
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "etl.yaml"), []byte("steps: [edited]\n"), 0600))

	svc := service()
	status, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Empty(t, status.PendingPath)
	_, err = svc.Publish(env.ctx, "etl", "", false)
	require.NoError(t, err)
}

// After a change of path, publish, delete, and move are refused until a
// pull of the new path finishes, and the status names the path until
// then. Starting the service, or a change of its configuration, starts
// that pull.
func TestWritesWaitForPathPull(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "old/kept.yaml", content: "steps: [kept]\n"},
		{path: "new/kept.yaml", content: "steps: [kept]\n"},
	})
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	withPath := func(path string) *gitsync.Config {
		copied := *cfg
		copied.Path = path
		return &copied
	}
	_, err = gitsync.NewService(withPath("old"), env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir).Pull(env.ctx)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "kept.yaml"), []byte("steps: [edited]\n"), 0600))

	svc := gitsync.NewService(withPath("new"), env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir)
	status, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, "new", status.PendingPath)
	_, err = svc.Publish(env.ctx, "kept", "", false)
	require.ErrorIs(t, err, gitsync.ErrPullPending)
	assert.EqualError(t, err, `the sync path changed to "new" and no pull of it has finished; pull, then retry`)
	require.ErrorIs(t, svc.Delete(env.ctx, "kept", "", false), gitsync.ErrPullPending)
	require.ErrorIs(t, moveError(svc.Move(env.ctx, "kept", "moved", "", false)), gitsync.ErrPullPending)
	// The item still lies under "old", so "new" cannot be handed over.
	_, err = svc.Release(env.ctx, []string{"new"}, func() error {
		t.Error("commit ran while the path waits for a pull")
		return nil
	})
	require.ErrorIs(t, err, gitsync.ErrPullPending)
	assert.FileExists(t, filepath.Join(env.dagsDir, "kept.yaml"))

	require.NoError(t, svc.Start(env.ctx))
	t.Cleanup(func() { _ = svc.Stop() })
	status, err = svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Empty(t, status.PendingPath)
	_, err = svc.Publish(env.ctx, "kept", "", false)
	require.NoError(t, err)

	require.NoError(t, svc.UpdateConfig(env.ctx, withPath("old")))
	require.Eventually(t, func() bool {
		status, err := svc.GetStatus(env.ctx)
		return err == nil && status.PendingPath == ""
	}, 10*time.Second, 20*time.Millisecond)
}

// After a change of path into one where another sync owns a folder, the
// copy synced from the old path is removed as any item the new path lacks,
// rather than left in place untracked. An edited copy is a conflict, and
// then stays, named in the status until it is deleted.
func TestPathChangeIntoExcludedPath(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "old/ops/etl.yaml", content: "steps: [old]\n"},
		{path: "old/ops/report.yaml", content: "steps: [old]\n"},
		{path: "new/ops/etl.yaml", content: "steps: [new]\n"},
	})
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	withPath := func(path string) *gitsync.Config {
		copied := *cfg
		copied.Path = path
		return &copied
	}
	_, err = gitsync.NewService(withPath("old"), env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir).Pull(env.ctx)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(env.dagsDir, "ops", "etl.yaml"))
	report := filepath.Join(env.dagsDir, "ops", "report.yaml")
	require.NoError(t, os.WriteFile(report, []byte("steps: [edited]\n"), 0600))

	svc := gitsync.NewService(withPath("new"), env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir,
		gitsync.WithExcludedPaths(func(*gitsync.Config) ([]string, error) { return []string{"new/ops"}, nil }))
	result, err := svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"ops/etl"}, result.Deleted)
	assert.Equal(t, []string{"ops/report"}, result.Conflicts)
	assert.NoFileExists(t, filepath.Join(env.dagsDir, "ops", "etl.yaml"))

	for range 2 {
		status, err := svc.GetStatus(env.ctx)
		require.NoError(t, err)
		require.NotNil(t, status.LastError)
		assert.Contains(t, *status.LastError, "could not be removed: ops/report.yaml; delete them")
		edited, err := os.ReadFile(report) // #nosec G304 -- the test's own file.
		require.NoError(t, err)
		assert.Equal(t, "steps: [edited]\n", string(edited))
	}
	require.NoError(t, os.Remove(report))
	status, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Nil(t, status.LastError)
}

// A write to a state that names no path, as an earlier version saved it,
// records the path it synced, so a later change of path is seen.
func TestPublishRecordsPath(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTestAt(t, "old", []pullExternalTestFile{{path: "old/etl.yaml", content: "steps: []\n"}})
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	service := func(path string) gitsync.Service {
		copied := *cfg
		copied.Path = path
		return gitsync.NewService(&copied, env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir)
	}
	removeStatePath(t, env.dataDir, "old")
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "etl.yaml"), []byte("steps: [edited]\n"), 0600))
	old := service("old")
	_, err = old.GetStatus(env.ctx)
	require.NoError(t, err)
	_, err = old.Publish(env.ctx, "etl", "", false)
	require.NoError(t, err)

	svc := service("new")
	status, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, "new", status.PendingPath)
	_, err = svc.Publish(env.ctx, "etl", "", false)
	require.ErrorIs(t, err, gitsync.ErrPullPending)
}

// A pull follows a branch whose history was rewritten, which leaves the
// clone's commit out.
func TestPullFollowsRewrittenBranch(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	rewrittenPath := filepath.Join(t.TempDir(), "rewritten")
	rewritten := initPullExternalTestRepo(t, rewrittenPath)
	want := commitPullExternalTestFile(t, rewritten, rewrittenPath, "etl.yaml", "steps: [rewritten]\n", "rewrite")
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	_, err = rewritten.CreateRemote(&gitconfig.RemoteConfig{Name: "upstream", URLs: []string{cfg.Repository}})
	require.NoError(t, err)
	require.NoError(t, rewritten.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs:   []gitconfig.RefSpec{"+refs/heads/main:refs/heads/main"},
	}))

	_, err = env.svc.Pull(env.ctx)

	require.NoError(t, err)
	assertPullExternalCloneAt(t, env.dataDir, want)
	assert.Equal(t, "steps: [rewritten]\n", readPullExternalTestFile(t, filepath.Join(env.dagsDir, "etl.yaml")))
}

// A branch that held both Wiki folders fails the pull of that commit alone.
func TestPullAfterBothWikiFolders(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "wiki/home.md", content: "# Home\n"}})
	push := func() {
		require.NoError(t, env.seedRepo.Push(&git.PushOptions{
			RemoteName: "upstream",
			RefSpecs:   []gitconfig.RefSpec{"refs/heads/main:refs/heads/main"},
		}))
	}
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "docs/home.md", "# Home\n", "add docs")
	push()
	_, err := env.svc.Pull(env.ctx)
	require.ErrorContains(t, err, "Wiki directories")
	removePullExternalTestFile(t, env.seedRepo, "docs/home.md", "remove docs")
	push()

	_, err = env.svc.Pull(env.ctx)

	require.NoError(t, err)
}

// A pull into a new clone keeps a pending deletion, which a discard still
// undoes: the new clone may lack the commit that the item was synced at.
func TestDiscardDeletionAfterNewClone(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "etl.yaml", content: "steps: []\n"},
		{path: "kept.yaml", content: "steps: []\n"},
	})
	dagPath := filepath.Join(env.dagsDir, "etl.yaml")
	require.NoError(t, os.Remove(dagPath))
	env.advanceRemote(t)
	require.NoError(t, os.RemoveAll(filepath.Join(env.dataDir, "gitsync", "repo")))
	_, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)
	require.NoFileExists(t, dagPath)

	require.NoError(t, env.svc.Discard(env.ctx, "etl"))

	assert.Equal(t, "steps: []\n", readPullExternalTestFile(t, dagPath))
}

// A file never synced has no base, so its conflict offers none to merge
// with: the remote's version as the base would drop the remote's lines.
func TestConflictOfUnsyncedDAGHasNoBase(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: [remote]\n"}})
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	dagsDir := filepath.Join(t.TempDir(), "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "etl.yaml"), []byte("steps: [local]\n"), 0o600))
	svc := gitsync.NewService(cfg, dagsDir, filepath.Join(dagsDir, "wiki"), "", filepath.Join(t.TempDir(), "data"))
	// A pull that finds the remote unchanged changes nothing of that.
	for range 2 {
		result, err := svc.Pull(env.ctx)
		require.NoError(t, err)
		require.Equal(t, []string{"etl"}, result.Conflicts)

		diff, err := svc.GetSyncItemDiff(env.ctx, "etl")

		require.NoError(t, err)
		assert.True(t, diff.Conflict)
		assert.Equal(t, "steps: [remote]\n", diff.RemoteContent)
		assert.Nil(t, diff.BaseContent)
	}
}

// A process stopped right after a handoff's commit, before it removed the
// handed-off copies, removes them on its next pass.
func TestReleaseSurvivesStop(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "main.yaml", content: "steps: []\n"},
		{path: "ops/etl.yaml", content: "steps: []\n"},
	})
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	copied := filepath.Join(env.dagsDir, "ops", "etl.yaml")
	require.FileExists(t, copied)

	_, err = env.svc.Release(env.ctx, []string{"ops"}, func() error {
		// The process that runs after a stop here sees the paths given up.
		restarted := gitsync.NewService(cfg, env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir,
			gitsync.WithExcludedPaths(func(*gitsync.Config) ([]string, error) { return []string{"ops"}, nil }))
		_, err := restarted.GetStatus(env.ctx)
		require.NoError(t, err)
		assert.NoFileExists(t, copied)
		return nil
	})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(env.dagsDir, "main.yaml"))
}

// A path from which the other sync would read none of the synced files is
// refused before anything changes: one that names them in another case
// than the repository spells them, or one that is a synced DAG itself.
func TestReleaseRefusesPath(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct{ path, err string }{
		"OtherCase": {path: "OPS", err: `validation error for path: "OPS" names "ops/etl.yaml" in another case than the repository spells it; give the path as the repository spells it`},
		"DAGFile":   {path: "ops/etl.yaml", err: `validation error for path: "ops/etl.yaml" names a file, not a folder; give the folder that holds the files`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newPullExternalPushTest(t, []pullExternalTestFile{
				{path: "ops/etl.yaml", content: "steps: []\n"},
			})
			_, err := env.svc.Release(env.ctx, []string{tt.path}, func() error {
				t.Error("commit ran for a path the other sync reads nothing from")
				return nil
			})
			var invalid *gitsync.ValidationError
			require.ErrorAs(t, err, &invalid)
			assert.EqualError(t, err, tt.err)
			assert.FileExists(t, filepath.Join(env.dagsDir, "ops", "etl.yaml"))
		})
	}
}

// A handoff removes only the copies under its own paths. One that an
// earlier handoff left marked, after its path became this service's again,
// stays for a later pass, which reads the paths left out then.
func TestReleaseLeavesEarlierMark(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "ops/etl.yaml", content: "steps: []\n"},
		{path: "web/app.yaml", content: "steps: []\n"},
	})
	statePath := filepath.Join(env.dataDir, "gitsync", "state.json")
	data, err := os.ReadFile(statePath) // #nosec G304 -- the test's own file.
	require.NoError(t, err)
	var state map[string]any
	require.NoError(t, json.Unmarshal(data, &state))
	state["dags"].(map[string]any)["ops/etl"].(map[string]any)["handedOff"] = true
	data, err = json.Marshal(state)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(statePath, data, 0600))
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	svc := gitsync.NewService(cfg, env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir)

	removed, err := svc.Release(env.ctx, []string{"web"}, func() error { return nil })
	require.NoError(t, err)
	assert.Equal(t, []string{"web/app"}, removed)
	assert.FileExists(t, filepath.Join(env.dagsDir, "ops", "etl.yaml"))
	status, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Nil(t, status.LastError)
	assert.FileExists(t, filepath.Join(env.dagsDir, "ops", "etl.yaml"))
}

// An edit that lands during a handoff, after its check for edits, is kept:
// the file stays, and the handoff's error and the status name it until it
// is deleted.
func TestReleaseKeepsLateEdit(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "main.yaml", content: "steps: []\n"},
		{path: "ops/etl.yaml", content: "steps: []\n"},
	})
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	handedOver := false
	svc := gitsync.NewService(cfg, env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir,
		gitsync.WithExcludedPaths(func(*gitsync.Config) ([]string, error) {
			if handedOver {
				return []string{"ops"}, nil
			}
			return nil, nil
		}))
	copied := filepath.Join(env.dagsDir, "ops", "etl.yaml")

	removed, err := svc.Release(env.ctx, []string{"ops"}, func() error {
		handedOver = true
		return os.WriteFile(copied, []byte("steps: [late]\n"), 0600)
	})
	require.EqualError(t, err, "ops/etl.yaml (edited since its last sync)")
	assert.Empty(t, removed)
	assert.FileExists(t, copied)
	status, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.NotNil(t, status.LastError)
	assert.Contains(t, *status.LastError, "could not be removed: ops/etl.yaml; delete them")

	require.NoError(t, os.Remove(copied))
	status, err = svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Nil(t, status.LastError)
}

// removeStatePath rewrites the sync state in dataDir, whose recorded path
// is want, as a state written before the synced path was recorded.
func removeStatePath(t *testing.T, dataDir, want string) {
	t.Helper()
	statePath := filepath.Join(dataDir, "gitsync", "state.json")
	data, err := os.ReadFile(statePath)
	require.NoError(t, err)
	var state map[string]any
	require.NoError(t, json.Unmarshal(data, &state))
	require.Equal(t, want, state["path"])
	delete(state, "path")
	data, err = json.Marshal(state)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(statePath, data, 0600))
}

// The base config of a namespace syncs as an item of its own: a round trip
// covers pull, edit, delete, and a file that only the server has. No other
// file named base is a base config, and no item is renamed to or from it.
func TestBaseConfigLifecycle(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTestAt(t, "ops", []pullExternalTestFile{
		{path: "ops/base.yaml", content: "env: []\n"},
		{path: "ops/etl.yaml", content: "steps: []\n"},
		{path: "ops/nested/base.yaml", content: "steps: []\n"},
	}, gitsync.WithBaseConfig())
	localPath := filepath.Join(env.dagsDir, "base.yaml")
	assert.Equal(t, "env: []\n", readPullExternalTestFile(t, localPath))
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "base")
	assert.Equal(t, gitsync.SyncItemKindBaseConfig, status.Items["base"].Kind)
	assert.Equal(t, gitsync.StatusSynced, status.Items["base"].Status)
	assert.Equal(t, gitsync.SyncItemKindDAG, status.Items["nested/base"].Kind)

	require.NoError(t, os.WriteFile(localPath, []byte("env: [A: 1]\n"), 0600))
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusModified, status.Items["base"].Status)
	_, err = env.svc.PublishAll(env.ctx, "edit base config", []string{"base"}, nil)
	require.NoError(t, err)
	assert.Equal(t, "env: [A: 1]\n", pullExternalFileContent(t, env.remoteRepo, "ops/base.yaml"))

	require.Error(t, moveError(env.svc.Move(env.ctx, "base", "other", "bad move", false)))
	require.Error(t, moveError(env.svc.Move(env.ctx, "etl", "base", "bad move", false)))

	require.NoError(t, env.svc.Delete(env.ctx, "base", "delete base config", false))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "ops/base.yaml")
	assert.NoFileExists(t, localPath)

	require.NoError(t, os.WriteFile(localPath, []byte("env: [B: 2]\n"), 0600))
	views, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{{Path: "base"}})
	require.NoError(t, err)
	require.Len(t, views, 1, "a base config that no sync has recorded")
	assert.Equal(t, gitsync.StatusUntracked, views[0].Status)
	_, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	_, err = env.svc.Publish(env.ctx, "base", "add base config", false)
	require.NoError(t, err)
	assert.Equal(t, "env: [B: 2]\n", pullExternalFileContent(t, env.remoteRepo, "ops/base.yaml"))
}

// A base config made on the server is kept as a conflict when the repository
// has another one.
func TestPullKeepsLocalBaseConfig(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTestAt(t, "", []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}}, gitsync.WithBaseConfig())
	localPath := filepath.Join(env.dagsDir, "base.yaml")
	require.NoError(t, os.WriteFile(localPath, []byte("env: [LOCAL: 1]\n"), 0600))
	_, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "base.yaml", "env: [REMOTE: 1]\n", "add base config")
	env.advanceRemote(t)

	result, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.Contains(t, result.Conflicts, "base")
	assert.Equal(t, "env: [LOCAL: 1]\n", readPullExternalTestFile(t, localPath))
}

// The default namespace reads its base config from paths.base_config, so its
// sync neither writes nor publishes a base.yaml.
func TestBaseConfigOfDefaultNamespace(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "base.yaml", content: "env: []\n"},
		{path: "etl.yaml", content: "steps: []\n"},
	})
	localPath := filepath.Join(env.dagsDir, "base.yaml")
	assert.NoFileExists(t, localPath)
	require.NoError(t, os.WriteFile(localPath, []byte("env: [SECRET: 1]\n"), 0600))

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, "base")
	views, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{{Path: "base"}})
	require.NoError(t, err)
	assert.Empty(t, views)
	_, err = env.svc.Publish(env.ctx, "base", "publish base config", false)
	require.Error(t, err)
	assert.Equal(t, "env: []\n", pullExternalFileContent(t, env.remoteRepo, "base.yaml"))
}

// Publishing files sync with the a2a directory as their own item kind: a
// round trip covers publish, edit, pull into a clean install, move, delete.
func TestA2APublishingLifecycle(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "workflow.yaml", content: "steps: []\n"}})
	a2aDir := filepath.Join(env.dagsDir, "a2a")
	require.NoError(t, os.MkdirAll(a2aDir, 0755))
	localPath := filepath.Join(a2aDir, "ops.yaml")
	require.NoError(t, os.WriteFile(localPath, []byte("dag: workflow\n"), 0600))

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "a2a/ops")
	assert.Equal(t, gitsync.SyncItemKindA2APublishing, status.Items["a2a/ops"].Kind)
	assert.Equal(t, gitsync.StatusUntracked, status.Items["a2a/ops"].Status)

	_, err = env.svc.Publish(env.ctx, "a2a/ops", "add agent", false)
	require.NoError(t, err)
	assert.Equal(t, "dag: workflow\n", pullExternalFileContent(t, env.remoteRepo, "a2a/ops.yaml"))

	require.NoError(t, os.WriteFile(localPath, []byte("dag: workflow\nretired: true\n"), 0600))
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusModified, status.Items["a2a/ops"].Status)
	_, err = env.svc.Publish(env.ctx, "a2a/ops", "retire agent", false)
	require.NoError(t, err)
	assert.Equal(t, "dag: workflow\nretired: true\n", pullExternalFileContent(t, env.remoteRepo, "a2a/ops.yaml"))

	require.Error(t, moveError(env.svc.Move(env.ctx, "a2a/ops", "a2a/nested/ops", "bad move", false)))
	require.NoError(t, moveError(env.svc.Move(env.ctx, "a2a/ops", "a2a/ops-v2", "rename agent", false)))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "a2a/ops.yaml")
	assert.Equal(t, "dag: workflow\nretired: true\n", readPullExternalTestFile(t, filepath.Join(a2aDir, "ops-v2.yaml")))

	require.NoError(t, env.svc.Delete(env.ctx, "a2a/ops-v2", "delete agent", false))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "a2a/ops-v2.yaml")
	assert.NoFileExists(t, filepath.Join(a2aDir, "ops-v2.yaml"))
}

// A publishing file in the repository lands in the configured a2a
// directory, not in the DAGs directory, and is not a DAG.
func TestPullSyncsA2APublishing(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "workflow.yaml", "steps: []\n", "workflow")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "a2a/ops.yaml", "dag: workflow\n", "agent")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "a2a/nested/x.yaml", "steps: []\n", "nested")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	a2aDir := filepath.Join(root, "agents")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), filepath.Join(root, "calendars"), dataDir, gitsync.WithA2ADir(a2aDir))

	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Contains(t, result.Synced, "a2a/ops")
	assert.Equal(t, "dag: workflow\n", readPullExternalTestFile(t, filepath.Join(a2aDir, "ops.yaml")))
	assert.NoFileExists(t, filepath.Join(dagsDir, "a2a", "ops.yaml"))

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.SyncItemKindA2APublishing, status.Items["a2a/ops"].Kind)
	assert.Equal(t, gitsync.SyncItemKindDAG, status.Items["a2a/nested/x"].Kind)
	assert.Equal(t, gitsync.SyncItemKindDAG, status.Items["workflow"].Kind)
}

// A DAG whose local file would be a publishing file's is not synced, so the
// two items never write the same file.
func TestPullSkipsDAGInPublishingDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "a2a/ops.yaml", "dag: workflow\n", "agent")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "team/agents/ops.yaml", "steps: []\n", "colliding DAG")
	commitPullExternalTestFile(t, remoteRepo, remotePath, "team/other.yaml", "steps: []\n", "DAG")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	a2aDir := filepath.Join(dagsDir, "team", "agents")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), filepath.Join(root, "calendars"), dataDir, gitsync.WithA2ADir(a2aDir))

	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.True(t, result.Success)
	assert.Equal(t, "dag: workflow\n", readPullExternalTestFile(t, filepath.Join(a2aDir, "ops.yaml")))

	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.SyncItemKindA2APublishing, status.Items["a2a/ops"].Kind)
	assert.NotContains(t, status.Items, "team/agents/ops")
	assert.Contains(t, status.Items, "team/other")
}

// A DAG synced before the publishing folder took its folder stops being a
// sync item, but its local file is kept: the remote never deleted it.
func TestPullKeepsDAGInPublishingDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "a2a/ops.yml", "steps: []\n", "DAG")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	cfg := &gitsync.Config{Enabled: true, Repository: remotePath, Branch: "main"}
	newService := func(opts ...gitsync.ServiceOption) gitsync.Service {
		return gitsync.NewService(cfg, dagsDir, filepath.Join(dagsDir, "wiki"), filepath.Join(root, "calendars"), dataDir, opts...)
	}
	// Before the upgrade, a2a/ in the DAGs directory was an ordinary folder.
	_, err := newService(gitsync.WithA2ADir(filepath.Join(root, "agents"))).Pull(ctx)
	require.NoError(t, err)
	local := filepath.Join(dagsDir, "a2a", "ops.yml")
	require.FileExists(t, local)

	svc := newService()
	result, err := svc.Pull(ctx)
	require.NoError(t, err)
	assert.NotContains(t, result.Deleted, "a2a/ops")
	assert.FileExists(t, local)
	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, "a2a/ops")
}

// A DAG in the publishing directory that Git no longer tracks was deleted
// upstream, so the pull removes its local copy rather than leaving it among
// the publishing files.
func TestPullRemovesDeletedDAGInPublishingDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "a2a/ops.yml", "steps: []\n", "DAG")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	cfg := &gitsync.Config{Enabled: true, Repository: remotePath, Branch: "main"}
	newService := func(opts ...gitsync.ServiceOption) gitsync.Service {
		return gitsync.NewService(cfg, dagsDir, filepath.Join(dagsDir, "wiki"), filepath.Join(root, "calendars"), dataDir, opts...)
	}
	// Before the upgrade, a2a/ in the DAGs directory was an ordinary folder.
	_, err := newService(gitsync.WithA2ADir(filepath.Join(root, "agents"))).Pull(ctx)
	require.NoError(t, err)
	local := filepath.Join(dagsDir, "a2a", "ops.yml")
	require.FileExists(t, local)

	removePullExternalTestFile(t, remoteRepo, "a2a/ops.yml", "remove DAG")
	result, err := newService().Pull(ctx)
	require.NoError(t, err)
	assert.Contains(t, result.Deleted, "a2a/ops")
	assert.NoFileExists(t, local)
}

// A move of a DAG into the publishing directory is refused: a later pull
// would skip that file and remove the local copy.
func TestMoveRefusesDestinationInPublishingDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remoteRepo := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remoteRepo, remotePath, "workflow.yaml", "steps: []\n", "workflow")
	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	dagsDir := filepath.Join(root, "dags")
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:     true,
		PushEnabled: true,
		Repository:  remotePath,
		Branch:      "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), filepath.Join(root, "calendars"), dataDir,
		gitsync.WithA2ADir(filepath.Join(dagsDir, "team", "agents")))
	_, err := svc.Pull(ctx)
	require.NoError(t, err)

	_, err = svc.Move(ctx, "workflow", "team/agents/workflow", "move", false)
	var invalid *gitsync.ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Equal(t, "newItemId", invalid.Field)
	assert.FileExists(t, filepath.Join(dagsDir, "workflow.yaml"))
}

// A .yml file under a2a/ is a DAG, not a publishing file, so it can be
// renamed within that folder when the publishing directory is elsewhere.
func TestMoveYMLDAGWithinA2AFolder(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "a2a/ops.yml", content: "steps: []\n"}})
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:     true,
		Repository:  filepath.Join(filepath.Dir(env.dataDir), "remote.git"),
		Branch:      "main",
		PushEnabled: true,
		Commit:      gitsync.CommitConfig{AuthorName: "Test User", AuthorEmail: "test@example.com"},
	}, env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir,
		gitsync.WithA2ADir(filepath.Join(filepath.Dir(env.dataDir), "agents")))
	_, err := svc.Pull(env.ctx)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(env.dagsDir, "a2a", "ops.yml"))

	require.NoError(t, moveError(svc.Move(env.ctx, "a2a/ops", "a2a/ops-v2", "rename", false)))
	assert.Equal(t, "steps: []\n", pullExternalFileContent(t, env.remoteRepo, "a2a/ops-v2.yml"))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "a2a/ops.yml")
	assert.FileExists(t, filepath.Join(env.dagsDir, "a2a", "ops-v2.yml"))
	assert.NoFileExists(t, filepath.Join(env.dagsDir, "a2a", "ops.yml"))
}

const pullExternalSkill = "---\nname: refund-policy\ndescription: How to refund.\n---\nRefund within 30 days.\n"

// Skills sync as their own item kind. A pull places the files of a skill in
// the skills folder with their execute bits, a YAML file of a skill is no
// DAG, and a file that no skill can hold stays a supporting file. A skill
// made on the server is offered for publishing, and its files move only
// within skills.
func TestSkillSyncLifecycle(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "skills/refund-policy/SKILL.md", content: pullExternalSkill},
		{path: "skills/refund-policy/scripts/refund.sh", content: "#!/bin/sh\necho refunded\n", executable: true},
		{path: "skills/refund-policy/references/regions.yaml", content: "eu: 14\n"},
		{path: "skills/README.md", content: "# Skills\n"},
	})
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	for _, id := range []string{
		"skills/refund-policy/SKILL.md",
		"skills/refund-policy/scripts/refund.sh",
		"skills/refund-policy/references/regions.yaml",
	} {
		require.Contains(t, status.Items, id)
		assert.Equal(t, gitsync.SyncItemKindSkill, status.Items[id].Kind, id)
		assert.Equal(t, gitsync.StatusSynced, status.Items[id].Status, id)
	}
	assert.Equal(t, gitsync.SyncItemKindFile, status.Items["skills/README.md"].Kind)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(env.dagsDir, "skills", "refund-policy", "scripts", "refund.sh"))
		require.NoError(t, err)
		assert.NotZero(t, info.Mode().Perm()&0o100)
	}

	// The lock folder of the skill store and a temporary file are not
	// offered. A file that no skill can hold is offered as a plain file, the
	// kind that a pull gives it.
	skillsDir := filepath.Join(env.dagsDir, "skills")
	for rel, perm := range map[string]os.FileMode{
		"tone/SKILL.md":         0o600,
		"tone/scripts/greet.sh": 0o700,
		"tone/notes.txt":        0o600,
		"tone/SKILL.md.tmp.42":  0o600,
		".locks/tone/owner":     0o600,
	} {
		path := filepath.Join(skillsDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("---\nname: tone\ndescription: How to talk.\n---\n"), perm))
	}
	// Files written in a subfolder show at the next look, which FilesChanged
	// asks for.
	env.svc.FilesChanged(env.ctx)
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	for _, id := range []string{"skills/tone/SKILL.md", "skills/tone/scripts/greet.sh"} {
		require.Contains(t, status.Items, id)
		assert.Equal(t, gitsync.SyncItemKindSkill, status.Items[id].Kind, id)
		assert.Equal(t, gitsync.StatusUntracked, status.Items[id].Status, id)
	}
	require.Contains(t, status.Items, "skills/tone/notes.txt")
	assert.Equal(t, gitsync.SyncItemKindFile, status.Items["skills/tone/notes.txt"].Kind)
	for _, id := range []string{"skills/tone/SKILL.md.tmp.42", "skills/.locks/tone/owner"} {
		assert.NotContains(t, status.Items, id)
	}

	_, err = env.svc.PublishAll(env.ctx, "add skill", []string{"skills/tone/SKILL.md", "skills/tone/scripts/greet.sh"}, nil)
	require.NoError(t, err)
	assert.Equal(t, "---\nname: tone\ndescription: How to talk.\n---\n", pullExternalFileContent(t, env.remoteRepo, "skills/tone/SKILL.md"))
	if runtime.GOOS != "windows" {
		assert.Equal(t, filemode.Executable, pullExternalHeadFile(t, env.remoteRepo, "skills/tone/scripts/greet.sh").Mode)
	}

	require.Error(t, moveError(env.svc.Move(env.ctx, "skills/tone/scripts/greet.sh", "scripts/greet.sh", "move out", false)))
	require.NoError(t, moveError(env.svc.Move(env.ctx, "skills/tone/scripts/greet.sh", "skills/tone/scripts/hello.sh", "rename", false)))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "skills/tone/scripts/greet.sh")
	assert.FileExists(t, filepath.Join(skillsDir, "tone", "scripts", "hello.sh"))
}

// A local script that a status read recorded as untracked, and that the
// remote then adds with the same bytes and an execute bit, is the remote's
// file. Windows keeps no execute bit, so the pull must not take the bit from
// the untracked record.
func TestPullAdoptsUntrackedExecutableSkillFile(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "skills/refund-policy/SKILL.md", content: pullExternalSkill}})
	const id, content = "skills/refund-policy/scripts/refund.sh", "#!/bin/sh\necho refunded\n"
	local := filepath.Join(env.dagsDir, filepath.FromSlash(id))
	require.NoError(t, os.MkdirAll(filepath.Dir(local), 0o750))
	require.NoError(t, os.WriteFile(local, []byte(content), 0o700))
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, id)
	require.Equal(t, gitsync.StatusUntracked, status.Items[id].Status)

	commitPullExternalExecutableFile(t, env.seedRepo, env.seedPath, id, content, "add "+id)
	require.NoError(t, env.seedRepo.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs:   []gitconfig.RefSpec{"refs/heads/main:refs/heads/main"},
	}))
	result, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.Empty(t, result.Conflicts)
	assert.Contains(t, result.Synced, id)
}

// A sync path whose name is also a folder of the items, such as skills, does
// not change the kind of a move destination.
func TestSkillMoveUnderSyncPath(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTestAt(t, "skills", []pullExternalTestFile{
		{path: "skills/skills/tone/SKILL.md", content: "---\nname: tone\ndescription: How to talk.\n---\n"},
		{path: "skills/skills/tone/scripts/greet.sh", content: "#!/bin/sh\necho hi\n", executable: true},
	})
	require.Error(t, moveError(env.svc.Move(env.ctx, "skills/tone/scripts/greet.sh", "scripts/greet.sh", "move out", false)))
	require.NoError(t, moveError(env.svc.Move(env.ctx, "skills/tone/scripts/greet.sh", "skills/tone/scripts/hello.sh", "rename", false)))
	assert.Equal(t, "#!/bin/sh\necho hi\n", pullExternalFileContent(t, env.remoteRepo, "skills/skills/tone/scripts/hello.sh"))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "skills/skills/tone/scripts/greet.sh")
}

// Files of skills synced before the skill kind were supporting files, and a
// YAML file of a skill was a DAG without the extension in its ID. Loading
// the state makes them skill items with their sync state, also when the ID
// of one is the old ID of another (foo.yaml and foo.yaml.yaml).
func TestSkillItemsTrackedAsOtherKinds(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	statePath := filepath.Join(dataDir, "gitsync", "state.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o750))
	require.NoError(t, os.WriteFile(statePath, []byte(`{"version":1,"dags":{
		"skills/refund-policy/SKILL.md":{"status":"synced","kind":"file","lastSyncedHash":"sha256:a"},
		"skills/refund-policy/references/regions":{"status":"modified","kind":"dag","fileExtension":".yaml","lastSyncedHash":"sha256:b"},
		"skills/refund-policy/references/notes":{"status":"synced","fileExtension":".yaml","lastSyncedHash":"sha256:e"},
		"skills/refund-policy/references/foo":{"status":"synced","kind":"dag","fileExtension":".yaml","lastSyncedHash":"sha256:c"},
		"skills/refund-policy/references/foo.yaml":{"status":"synced","kind":"dag","fileExtension":".yaml","lastSyncedHash":"sha256:d"},
		"skills/README.md":{"status":"synced","kind":"file"},
		"daily":{"status":"synced","kind":"dag"}
	}}`), 0o600))

	state, err := gitsync.NewStateManager(dataDir).Load()
	require.NoError(t, err)
	assert.Equal(t, gitsync.SyncItemKindSkill, state.Items["skills/refund-policy/SKILL.md"].Kind)
	assert.NotContains(t, state.Items, "skills/refund-policy/references/regions")
	regions := state.Items["skills/refund-policy/references/regions.yaml"]
	require.NotNil(t, regions)
	assert.Equal(t, gitsync.SyncItemKindSkill, regions.Kind)
	assert.Equal(t, gitsync.StatusModified, regions.Status)
	assert.Equal(t, "sha256:b", regions.LastSyncedHash)
	assert.Empty(t, regions.FileExtension)
	// A record without a kind, from before the kinds, migrates the same way.
	for id, hash := range map[string]string{
		"skills/refund-policy/references/foo.yaml":      "sha256:c",
		"skills/refund-policy/references/foo.yaml.yaml": "sha256:d",
		"skills/refund-policy/references/notes.yaml":    "sha256:e",
	} {
		require.Contains(t, state.Items, id)
		assert.Equal(t, gitsync.SyncItemKindSkill, state.Items[id].Kind, id)
		assert.Equal(t, hash, state.Items[id].LastSyncedHash, id)
	}
	assert.NotContains(t, state.Items, "skills/refund-policy/references/notes")
	assert.Equal(t, gitsync.SyncItemKindFile, state.Items["skills/README.md"].Kind)
	assert.Equal(t, gitsync.SyncItemKindDAG, state.Items["daily"].Kind)
}

// commandBesideServer returns a service that shares the folders of env with
// env.svc, as a CLI command on the host of a running server does.
func commandBesideServer(env *pullExternalPushTest) gitsync.Service {
	return gitsync.NewService(&gitsync.Config{
		Enabled:     true,
		Repository:  env.remotePath,
		Branch:      "main",
		PushEnabled: true,
		Commit: gitsync.CommitConfig{
			AuthorName:  "Test User",
			AuthorEmail: "test@example.com",
		},
	}, env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir)
}

func savedPullExternalState(t *testing.T, env *pullExternalPushTest) *gitsync.State {
	t.Helper()

	state, err := gitsync.NewStateManager(env.dataDir).Load()
	require.NoError(t, err)
	return state
}

func TestStatusAfterPullOfAnotherProcess(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "etl.yaml", content: "steps: []\n"},
		{path: "scripts/old.sh", content: "echo hi\n"},
	})
	_, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)

	removePullExternalTestFile(t, env.seedRepo, "scripts/old.sh", "remove old script")
	pushRemoteFile(t, env, "scripts/new.sh", "echo hi\n")
	_, err = commandBesideServer(env).Pull(env.ctx)
	require.NoError(t, err)
	pulled := savedPullExternalState(t, env).LastSyncCommit
	require.NotEqual(t, env.baseHead.String(), pulled)

	// The status saves the state, since a file changed.
	writeLocalFile(t, env.dagsDir, "etl.yaml", "steps: [] # edited\n", 0o644)
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, pulled, status.LastSyncCommit)
	assert.NotContains(t, status.Items, "scripts/old.sh")
	require.Contains(t, status.Items, "scripts/new.sh")
	assert.Equal(t, gitsync.StatusSynced, status.Items["scripts/new.sh"].Status)

	saved := savedPullExternalState(t, env)
	assert.Equal(t, pulled, saved.LastSyncCommit)
	assert.Equal(t, gitsync.StatusModified, saved.Items["etl"].Status)
}

func TestPublishAfterPublishOfAnotherProcess(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "a.yaml", content: "steps: []\n"},
		{path: "b.yaml", content: "steps: []\n"},
	})
	writeLocalFile(t, env.dagsDir, "a.yaml", "steps: [] # a\n", 0o644)
	writeLocalFile(t, env.dagsDir, "b.yaml", "steps: [] # b\n", 0o644)
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Equal(t, gitsync.StatusModified, status.Items["a"].Status)

	_, err = commandBesideServer(env).Publish(env.ctx, "a", "", false)
	require.NoError(t, err)

	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, savedPullExternalState(t, env).LastSyncCommit, status.LastSyncCommit)
	assert.Equal(t, gitsync.StatusSynced, status.Items["a"].Status)

	_, err = env.svc.Publish(env.ctx, "b", "", false)
	require.NoError(t, err)
	assert.Equal(t, "steps: [] # a\n", pullExternalFileContent(t, env.remoteRepo, "a.yaml"))
	assert.Equal(t, "steps: [] # b\n", pullExternalFileContent(t, env.remoteRepo, "b.yaml"))
}

// A file of the same size and time can still hold another state.
func TestStateRewrittenWithSameSizeAndTime(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	statePath := filepath.Join(dataDir, "gitsync", "state.json")
	server := gitsync.NewStateManager(dataDir)
	require.NoError(t, server.Save(&gitsync.State{LastSyncCommit: "aaaa"}))
	before, err := os.Stat(statePath)
	require.NoError(t, err)

	require.NoError(t, gitsync.NewStateManager(dataDir).Save(&gitsync.State{LastSyncCommit: "bbbb"}))
	require.NoError(t, os.Chtimes(statePath, before.ModTime(), before.ModTime()))
	after, err := os.Stat(statePath)
	require.NoError(t, err)
	require.Equal(t, before.Size(), after.Size())

	state, err := server.GetState()
	require.NoError(t, err)
	assert.Equal(t, "bbbb", state.LastSyncCommit)
}

// A status must not replace a state file that it cannot read.
func TestStatusLeavesBrokenStateFile(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	statePath := filepath.Join(env.dataDir, "gitsync", "state.json")
	good := readPullExternalTestFile(t, statePath)
	require.NoError(t, os.WriteFile(statePath, []byte("{"), 0o600))
	writeLocalFile(t, env.dagsDir, "etl.yaml", "steps: [] # edited\n", 0o644)

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.SummaryError, status.Summary)
	assert.Equal(t, "{", readPullExternalTestFile(t, statePath))

	require.NoError(t, os.WriteFile(statePath, []byte(good), 0o600))
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Nil(t, status.LastError)
	assert.Equal(t, gitsync.StatusModified, status.Items["etl"].Status)
}

// The last look for new files is of no use to a state that does not have them.
func TestStatusAfterStateFileIsDeleted(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	// A look serves the next status only if the folder did not just change.
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(env.dagsDir, old, old))
	_, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)

	require.NoError(t, os.Remove(filepath.Join(env.dataDir, "gitsync", "state.json")))
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "etl")
	assert.Equal(t, gitsync.StatusUntracked, status.Items["etl"].Status)
}

// Changes made to the state in memory stay while the file is as it was, also
// when there is no file yet.
func TestStateKeepsUnsavedChanges(t *testing.T) {
	t.Parallel()

	manager := gitsync.NewStateManager(t.TempDir())
	for _, commit := range []string{"before the first save", "after a save"} {
		state, err := manager.GetState()
		require.NoError(t, err)
		state.LastSyncCommit = commit
		again, err := manager.GetState()
		require.NoError(t, err)
		assert.Same(t, state, again)
		require.NoError(t, manager.Save(state))
	}
}
