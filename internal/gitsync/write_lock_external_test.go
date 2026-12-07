// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
)

func setupGitSyncWithSpecLock(t *testing.T) (context.Context, string, *git.Repository, string, string, *filedag.Store, *persis.DAGRepository, func(extra ...gitsync.ServiceOption) gitsync.Service) {
	t.Helper()

	ctx := context.Background()
	root := t.TempDir()
	barePath := filepath.Join(root, "remote.git")
	workPath := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	dagsDir := filepath.Join(root, "dags")
	indexDir := filepath.Join(root, "index")
	require.NoError(t, os.MkdirAll(dagsDir, 0o750))

	bareRepo, err := git.PlainInit(barePath, true)
	require.NoError(t, err)
	require.NoError(t, bareRepo.Storer.SetReference(plumbing.NewSymbolicReference(
		plumbing.HEAD,
		plumbing.NewBranchReferenceName("main"),
	)))

	store := filedag.NewStore(dagsDir,
		filedag.WithSkipExamples(true),
		filedag.WithRecursiveDiscovery(true),
		filedag.WithIndexDir(indexDir),
	)
	require.NoError(t, store.Initialize())
	dagRepo := persis.NewDAGRepository(store, persis.DAGRepositoryOptions{DAGsDir: dagsDir})

	workRepo := initPullExternalTestRepo(t, workPath)
	_, err = workRepo.CreateRemote(&gitconfig.RemoteConfig{Name: "bare", URLs: []string{barePath}})
	require.NoError(t, err)
	_ = commitPullExternalTestFile(t, workRepo, workPath, "ops/etl.yaml", "steps:\n  - run: echo v1\n", "initial")
	require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))
	clonePullExternalTestRepo(ctx, t, dataDir, barePath)

	makeSvc := func(extra ...gitsync.ServiceOption) gitsync.Service {
		opts := append([]gitsync.ServiceOption{gitsync.WithDAGWriteLock(dagRepo.WithWriteLock)}, extra...)
		return gitsync.NewService(&gitsync.Config{
			Enabled:     true,
			Repository:  barePath,
			Branch:      "main",
			PushEnabled: true,
		}, dagsDir, filepath.Join(root, "wiki"), filepath.Join(root, "calendars"), dataDir, opts...)
	}

	return ctx, workPath, workRepo, dagsDir, barePath, store, dagRepo, makeSvc
}

func TestDAGWriteLock_PullOrdersWithStoreLockAndPreservesEditorSave(t *testing.T) {
	t.Parallel()

	ctx, workPath, workRepo, dagsDir, _, store, dagRepo, makeSvc := setupGitSyncWithSpecLock(t)
	svc := makeSvc()

	res, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.True(t, res.Success)

	localPath := filepath.Join(dagsDir, "ops", "etl.yaml")
	_ = commitPullExternalTestFile(t, workRepo, workPath, "ops/etl.yaml", "steps:\n  - run: echo remote-v2\n", "remote update")
	require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))

	// Hold the store's spec lock before starting Pull, simulating an editor save
	// that begins while Pull checks and writes the file.
	lockHeld := make(chan struct{})
	release := make(chan struct{})
	lockErr := make(chan error, 1)
	go func() {
		lockErr <- dagRepo.WithWriteLock(ctx, localPath, func() error {
			close(lockHeld)
			<-release
			// Write editor update cleanly inside the store lock.
			return os.WriteFile(localPath, []byte("steps:\n  - run: echo editor-save\n"), 0o600)
		})
	}()
	<-lockHeld

	type pullOut struct {
		res *gitsync.SyncResult
		err error
	}
	pullDone := make(chan pullOut, 1)
	go func() {
		r, err := svc.Pull(ctx)
		pullDone <- pullOut{res: r, err: err}
	}()

	select {
	case out := <-pullDone:
		close(release)
		t.Fatalf("Pull finished while DAG store write lock was held: %+v err=%v", out.res, out.err)
	case <-time.After(250 * time.Millisecond):
	}

	close(release)
	require.NoError(t, <-lockErr)
	out := <-pullDone
	require.NoError(t, out.err)
	assert.Contains(t, out.res.Conflicts, "ops/etl")
	assert.Contains(t, readPullExternalTestFile(t, localPath), "echo editor-save")

	// Verify the symmetric direction: an editor Update waits while Pull holds
	// the DAG store's write lock during check+write.
	_ = commitPullExternalTestFile(t, workRepo, workPath, "ops/etl.yaml", "steps:\n  - run: echo remote-v3\n", "remote update 3")
	require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))
	require.NoError(t, svc.Discard(ctx, "ops/etl"))

	pullEnteredLock := make(chan struct{})
	releasePull := make(chan struct{})
	var gatedOnce atomic.Bool
	gatedSvc := makeSvc(gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
		return dagRepo.WithWriteLock(c, target, func() error {
			if filepath.Clean(target) == filepath.Clean(localPath) && gatedOnce.CompareAndSwap(false, true) {
				close(pullEnteredLock)
				<-releasePull
			}
			return fn()
		})
	}))

	gatedDone := make(chan pullOut, 1)
	go func() {
		r, err := gatedSvc.Pull(ctx)
		gatedDone <- pullOut{res: r, err: err}
	}()
	<-pullEnteredLock

	updateDone := make(chan error, 1)
	go func() {
		updateDone <- store.Update(ctx, "etl", []byte("steps:\n  - run: echo concurrent-editor\n"))
	}()
	select {
	case err := <-updateDone:
		close(releasePull)
		t.Fatalf("DAGRepository.Update returned while Pull held spec lock: %v", err)
	case <-time.After(250 * time.Millisecond):
	}

	close(releasePull)
	gatedOut := <-gatedDone
	require.NoError(t, gatedOut.err)
	require.NoError(t, <-updateDone)
	assert.Contains(t, readPullExternalTestFile(t, localPath), "echo concurrent-editor")
}

func TestDAGWriteLock_RemoteDeletePreservesEditorSave(t *testing.T) {
	t.Parallel()

	ctx, _, workRepo, dagsDir, _, _, dagRepo, makeSvc := setupGitSyncWithSpecLock(t)
	svc := makeSvc()

	res, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.True(t, res.Success)

	localPath := filepath.Join(dagsDir, "ops", "etl.yaml")
	_ = removePullExternalTestFile(t, workRepo, "ops/etl.yaml", "remote delete")
	require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))

	lockHeld := make(chan struct{})
	release := make(chan struct{})
	lockErr := make(chan error, 1)
	go func() {
		lockErr <- dagRepo.WithWriteLock(ctx, localPath, func() error {
			close(lockHeld)
			<-release
			return os.WriteFile(localPath, []byte("steps:\n  - run: echo keep-me\n"), 0o600)
		})
	}()
	<-lockHeld

	type pullOut struct {
		res *gitsync.SyncResult
		err error
	}
	pullDone := make(chan pullOut, 1)
	go func() {
		r, err := svc.Pull(ctx)
		pullDone <- pullOut{res: r, err: err}
	}()

	select {
	case out := <-pullDone:
		close(release)
		t.Fatalf("Pull finished remote delete while spec lock was held: %+v err=%v", out.res, out.err)
	case <-time.After(250 * time.Millisecond):
	}

	close(release)
	require.NoError(t, <-lockErr)
	out := <-pullDone
	require.NoError(t, out.err)
	assert.Empty(t, out.res.Deleted)
	assert.Contains(t, out.res.Conflicts, "ops/etl")
	assert.Contains(t, readPullExternalTestFile(t, localPath), "echo keep-me")
}

func TestDAGWriteLock_ReleaseDiscardAndMoveWaitForSpecLock(t *testing.T) {
	t.Parallel()

	ctx, _, _, dagsDir, _, _, dagRepo, makeSvc := setupGitSyncWithSpecLock(t)
	svc := makeSvc()

	res, err := svc.Pull(ctx)
	require.NoError(t, err)
	require.True(t, res.Success)

	localPath := filepath.Join(dagsDir, "ops", "etl.yaml")

	// Discard must wait for the DAG store write lock.
	lockHeld := make(chan struct{})
	release := make(chan struct{})
	lockErr := make(chan error, 1)
	go func() {
		lockErr <- dagRepo.WithWriteLock(ctx, localPath, func() error {
			close(lockHeld)
			<-release
			return os.WriteFile(localPath, []byte("steps:\n  - run: echo temp-dirty\n"), 0o600)
		})
	}()
	<-lockHeld

	discardDone := make(chan error, 1)
	go func() { discardDone <- svc.Discard(ctx, "ops/etl") }()
	select {
	case err := <-discardDone:
		close(release)
		t.Fatalf("Discard returned while spec lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-lockErr)
	require.NoError(t, <-discardDone)
	assert.Contains(t, readPullExternalTestFile(t, localPath), "echo v1")

	// Move destination lock must order local rename with the store's spec lock.
	moveDst := filepath.Join(dagsDir, "ops", "etl-moved.yaml")
	moveLockHeld := make(chan struct{})
	moveRelease := make(chan struct{})
	moveLockErr := make(chan error, 1)
	go func() {
		moveLockErr <- dagRepo.WithWriteLock(ctx, moveDst, func() error {
			close(moveLockHeld)
			<-moveRelease
			return nil
		})
	}()
	<-moveLockHeld

	moveDone := make(chan error, 1)
	go func() { moveDone <- svc.Move(ctx, "ops/etl", "ops/etl-moved", "move etl", false) }()
	select {
	case err := <-moveDone:
		close(moveRelease)
		t.Fatalf("Move finished while destination spec lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(moveRelease)
	require.NoError(t, <-moveLockErr)
	require.NoError(t, <-moveDone)
	assert.FileExists(t, moveDst)

	// Release must hold the lock around checking and removing handed-off files.
	relLockHeld := make(chan struct{})
	relRelease := make(chan struct{})
	relLockErr := make(chan error, 1)
	go func() {
		relLockErr <- dagRepo.WithWriteLock(ctx, moveDst, func() error {
			close(relLockHeld)
			<-relRelease
			return os.WriteFile(moveDst, []byte("steps:\n  - run: echo release-edit\n"), 0o600)
		})
	}()
	<-relLockHeld

	relDone := make(chan error, 1)
	go func() {
		_, err := svc.Release(ctx, []string{"ops"}, func() error { return nil })
		relDone <- err
	}()
	select {
	case err := <-relDone:
		close(relRelease)
		t.Fatalf("Release finished while spec lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(relRelease)
	require.NoError(t, <-relLockErr)
	relErr := <-relDone
	var unpub *gitsync.UnpublishedEditsError
	require.ErrorAs(t, relErr, &unpub)
	assert.Contains(t, unpub.Items, "ops/etl-moved.yaml")
	assert.Contains(t, readPullExternalTestFile(t, moveDst), "echo release-edit")

	// When an edit arrives during commit (between Release's check and
	// removeHandedOff), removeHandedOff acquires the spec lock, detects the edit,
	// and keeps the local file untouched.
	require.NoError(t, svc.Discard(ctx, "ops/etl-moved"))
	_, relPostErr := svc.Release(ctx, []string{"ops"}, func() error {
		return dagRepo.WithWriteLock(ctx, moveDst, func() error {
			return os.WriteFile(moveDst, []byte("steps:\n  - run: echo post-commit-edit\n"), 0o600)
		})
	})
	require.Error(t, relPostErr)
	assert.Contains(t, relPostErr.Error(), "edited since its last sync")
	assert.Contains(t, readPullExternalTestFile(t, moveDst), "echo post-commit-edit")
}

func TestDAGWriteLock_DeleteAndStatusMissingCreateAndMoveDrift(t *testing.T) {
	t.Parallel()

	t.Run("DeleteRechecksLocalEditAfterPush", func(t *testing.T) {
		t.Parallel()

		ctx, _, _, dagsDir, _, store, dagRepo, makeSvc := setupGitSyncWithSpecLock(t)
		localETL := filepath.Join(dagsDir, "ops", "etl.yaml")

		var deleteLockCalls atomic.Int32
		deleteSvc := makeSvc(gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
			if filepath.Clean(target) == filepath.Clean(localETL) && deleteLockCalls.Add(1) == 2 {
				require.NoError(t, store.Update(c, "ops/etl", []byte("steps:\n  - run: echo saved-during-delete-push\n")))
			}
			return dagRepo.WithWriteLock(c, target, fn)
		}))
		res, err := deleteSvc.Pull(ctx)
		require.NoError(t, err)
		require.True(t, res.Success)

		deleteLockCalls.Store(0)
		delErr := deleteSvc.Delete(ctx, "ops/etl", "delete etl", false)
		require.Error(t, delErr)
		assert.Contains(t, readPullExternalTestFile(t, localETL), "echo saved-during-delete-push")
		st, err := deleteSvc.GetSyncItemStatus(ctx, "ops/etl")
		require.NoError(t, err)
		assert.Equal(t, gitsync.StatusConflict, st.Status)
	})

	t.Run("PullPreservesStatusMissingRecreatedByStoreCreate", func(t *testing.T) {
		t.Parallel()

		ctx, workPath, workRepo, dagsDir, _, store, dagRepo, makeSvc := setupGitSyncWithSpecLock(t)
		svc := makeSvc()

		alphaPath := filepath.Join(dagsDir, "alpha.yaml")
		_ = commitPullExternalTestFile(t, workRepo, workPath, "alpha.yaml", "steps:\n  - run: echo alpha-v1\n", "add alpha")
		require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))
		_, err := svc.Pull(ctx)
		require.NoError(t, err)
		require.NoError(t, os.Remove(alphaPath))
		_ = commitPullExternalTestFile(t, workRepo, workPath, "alpha.yaml", "steps:\n  - run: echo alpha-v2\n", "update alpha")
		require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))

		var createOnce atomic.Bool
		missingSvc := makeSvc(gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
			if filepath.Clean(target) == filepath.Clean(alphaPath) && createOnce.CompareAndSwap(false, true) {
				require.NoError(t, store.Create(c, "alpha", []byte("steps:\n  - run: echo created-after-reconcile\n")))
			}
			return dagRepo.WithWriteLock(c, target, fn)
		}))
		pullRes, err := missingSvc.Pull(ctx)
		require.NoError(t, err)
		assert.Contains(t, pullRes.Conflicts, "alpha")
		assert.Contains(t, readPullExternalTestFile(t, alphaPath), "echo created-after-reconcile")
	})

	t.Run("MoveDetectsPostPushLocalDrift", func(t *testing.T) {
		t.Parallel()

		ctx, workPath, workRepo, dagsDir, _, store, dagRepo, makeSvc := setupGitSyncWithSpecLock(t)
		betaPath := filepath.Join(dagsDir, "beta.yaml")
		betaMovedPath := filepath.Join(dagsDir, "beta-moved.yaml")
		_ = commitPullExternalTestFile(t, workRepo, workPath, "beta.yaml", "steps:\n  - run: echo beta-v1\n", "add beta")
		require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))

		var moveCallsForBeta atomic.Int32
		moveSvc := makeSvc(gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
			if filepath.Clean(target) == filepath.Clean(betaPath) && moveCallsForBeta.Add(1) == 2 {
				require.NoError(t, store.Update(c, "beta", []byte("steps:\n  - run: echo beta-drifted\n")))
			}
			return dagRepo.WithWriteLock(c, target, fn)
		}))
		_, err := moveSvc.Pull(ctx)
		require.NoError(t, err)

		moveCallsForBeta.Store(0)
		require.NoError(t, moveSvc.Move(ctx, "beta", "beta-moved", "move beta", false))
		assert.Contains(t, readPullExternalTestFile(t, betaMovedPath), "echo beta-drifted")
		movedStatus, err := moveSvc.GetSyncItemStatus(ctx, "beta-moved")
		require.NoError(t, err)
		assert.Equal(t, gitsync.StatusModified, movedStatus.Status)
	})

	t.Run("PullPreservesRemoteDeletedStatusMissingRecreatedByStoreCreate", func(t *testing.T) {
		t.Parallel()

		ctx, workPath, workRepo, dagsDir, _, store, dagRepo, makeSvc := setupGitSyncWithSpecLock(t)
		svc := makeSvc()

		gammaPath := filepath.Join(dagsDir, "gamma.yaml")
		_ = commitPullExternalTestFile(t, workRepo, workPath, "gamma.yaml", "steps:\n  - run: echo gamma-v1\n", "add gamma")
		require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))
		_, err := svc.Pull(ctx)
		require.NoError(t, err)

		require.NoError(t, store.Update(ctx, "gamma", []byte("steps:\n  - run: echo gamma-local-conflict\n")))
		_ = removePullExternalTestFile(t, workRepo, "gamma.yaml", "remote delete gamma")
		require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))
		conflictPull, err := svc.Pull(ctx)
		require.NoError(t, err)
		assert.Contains(t, conflictPull.Conflicts, "gamma")

		require.NoError(t, os.Remove(gammaPath))
		allStatus, err := svc.GetStatus(ctx)
		require.NoError(t, err)
		missingStatus := allStatus.Items["gamma"]
		require.NotNil(t, missingStatus)
		assert.Equal(t, gitsync.StatusMissing, missingStatus.Status)
		assert.True(t, missingStatus.RemoteDeleted)

		_ = commitPullExternalTestFile(t, workRepo, workPath, "gamma.yaml", "steps:\n  - run: echo gamma-remote-readded\n", "readd gamma")
		require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))

		var recreateOnce atomic.Bool
		recreateSvc := makeSvc(gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
			if filepath.Clean(target) == filepath.Clean(gammaPath) && recreateOnce.CompareAndSwap(false, true) {
				require.NoError(t, store.Create(c, "gamma", []byte("steps:\n  - run: echo gamma-recreated\n")))
			}
			return dagRepo.WithWriteLock(c, target, fn)
		}))
		rePull, err := recreateSvc.Pull(ctx)
		require.NoError(t, err)
		assert.Contains(t, rePull.Conflicts, "gamma")
		assert.Contains(t, readPullExternalTestFile(t, gammaPath), "echo gamma-recreated")
	})
}
