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
		opts := append([]gitsync.ServiceOption{
			gitsync.WithDAGWriteLock(dagRepo.WithWriteLock),
			gitsync.WithDAGWriteLocks(dagRepo.WithWriteLocks),
		}, extra...)
		return gitsync.NewService(&gitsync.Config{
			Enabled:     true,
			Repository:  barePath,
			Branch:      "main",
			PushEnabled: true,
		}, dagsDir, filepath.Join(root, "wiki"), filepath.Join(root, "calendars"), dataDir, opts...)
	}

	return ctx, workPath, workRepo, dagsDir, barePath, store, dagRepo, makeSvc
}

func makeArrivalGatedSvc(
	dagRepo *persis.DAGRepository,
	makeSvc func(extra ...gitsync.ServiceOption) gitsync.Service,
	targetPath string,
	triggerCall int32,
	arrived chan struct{},
) gitsync.Service {
	var calls atomic.Int32
	signalIfTarget := func(target string) {
		if filepath.Clean(target) == filepath.Clean(targetPath) && calls.Add(1) == triggerCall {
			close(arrived)
		}
	}
	return makeSvc(
		gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
			signalIfTarget(target)
			return dagRepo.WithWriteLock(c, target, fn)
		}),
		gitsync.WithDAGWriteLocks(func(c context.Context, targets []string, fn func() error) error {
			for _, target := range targets {
				if filepath.Clean(target) == filepath.Clean(targetPath) {
					signalIfTarget(target)
					break
				}
			}
			return dagRepo.WithWriteLocks(c, targets, fn)
		}),
	)
}

func waitForHolderGate(t *testing.T, held <-chan struct{}, errCh <-chan error, release chan struct{}, name string) {
	t.Helper()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	select {
	case <-held:
	case err := <-errCh:
		t.Fatalf("%s exited before acquiring lock: %v", name, err)
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s to acquire lock", name)
	}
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
	waitForHolderGate(t, lockHeld, lockErr, release, "pull holder")

	type pullOut struct {
		res *gitsync.SyncResult
		err error
	}
	pullWaiting := make(chan struct{})
	pullSvc := makeArrivalGatedSvc(dagRepo, makeSvc, localPath, 1, pullWaiting)
	pullDone := make(chan pullOut, 1)
	go func() {
		r, err := pullSvc.Pull(ctx)
		pullDone <- pullOut{res: r, err: err}
	}()

	select {
	case <-pullWaiting:
	case out := <-pullDone:
		close(release)
		t.Fatalf("Pull finished before requesting spec lock: %+v err=%v", out.res, out.err)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("timed out waiting for Pull to request spec lock")
	}

	select {
	case out := <-pullDone:
		close(release)
		t.Fatalf("Pull finished while DAG store write lock was held: %+v err=%v", out.res, out.err)
	case <-time.After(200 * time.Millisecond):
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
	t.Cleanup(func() {
		select {
		case <-releasePull:
		default:
			close(releasePull)
		}
	})
	var gatedOnce atomic.Bool
	gatedSvc := makeSvc(
		gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
			return dagRepo.WithWriteLock(c, target, func() error {
				if filepath.Clean(target) == filepath.Clean(localPath) && gatedOnce.CompareAndSwap(false, true) {
					close(pullEnteredLock)
					<-releasePull
				}
				return fn()
			})
		}),
		gitsync.WithDAGWriteLocks(func(c context.Context, targets []string, fn func() error) error {
			return dagRepo.WithWriteLocks(c, targets, func() error {
				for _, target := range targets {
					if filepath.Clean(target) == filepath.Clean(localPath) && gatedOnce.CompareAndSwap(false, true) {
						close(pullEnteredLock)
						<-releasePull
						break
					}
				}
				return fn()
			})
		}),
	)

	gatedDone := make(chan pullOut, 1)
	go func() {
		r, err := gatedSvc.Pull(ctx)
		gatedDone <- pullOut{res: r, err: err}
	}()
	select {
	case <-pullEnteredLock:
	case out := <-gatedDone:
		t.Fatalf("Pull exited before entering spec lock: %+v err=%v", out.res, out.err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Pull to enter spec lock")
	}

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
	waitForHolderGate(t, lockHeld, lockErr, release, "remote-delete holder")

	type pullOut struct {
		res *gitsync.SyncResult
		err error
	}
	pullWaiting := make(chan struct{})
	pullSvc := makeArrivalGatedSvc(dagRepo, makeSvc, localPath, 1, pullWaiting)
	pullDone := make(chan pullOut, 1)
	go func() {
		r, err := pullSvc.Pull(ctx)
		pullDone <- pullOut{res: r, err: err}
	}()

	select {
	case <-pullWaiting:
	case out := <-pullDone:
		close(release)
		t.Fatalf("Pull finished remote delete before requesting spec lock: %+v err=%v", out.res, out.err)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("timed out waiting for remote-delete Pull to request spec lock")
	}

	select {
	case out := <-pullDone:
		close(release)
		t.Fatalf("Pull finished remote delete while spec lock was held: %+v err=%v", out.res, out.err)
	case <-time.After(200 * time.Millisecond):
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
	waitForHolderGate(t, lockHeld, lockErr, release, "discard holder")

	discardWaiting := make(chan struct{})
	discardSvc := makeArrivalGatedSvc(dagRepo, makeSvc, localPath, 1, discardWaiting)
	discardDone := make(chan error, 1)
	go func() { discardDone <- discardSvc.Discard(ctx, "ops/etl") }()
	select {
	case <-discardWaiting:
	case err := <-discardDone:
		close(release)
		t.Fatalf("Discard returned before requesting spec lock: %v", err)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("timed out waiting for Discard to request spec lock")
	}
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
	waitForHolderGate(t, moveLockHeld, moveLockErr, moveRelease, "move holder")

	moveWaiting := make(chan struct{})
	moveSvc := makeArrivalGatedSvc(dagRepo, makeSvc, moveDst, 1, moveWaiting)
	moveDone := make(chan error, 1)
	go func() { moveDone <- moveSvc.Move(ctx, "ops/etl", "ops/etl-moved", "move etl", false) }()
	select {
	case <-moveWaiting:
	case err := <-moveDone:
		close(moveRelease)
		t.Fatalf("Move finished before requesting destination spec lock: %v", err)
	case <-time.After(5 * time.Second):
		close(moveRelease)
		t.Fatal("timed out waiting for Move to request destination spec lock")
	}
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
	waitForHolderGate(t, relLockHeld, relLockErr, relRelease, "release pre-commit holder")

	relWaiting := make(chan struct{})
	relSvc := makeArrivalGatedSvc(dagRepo, makeSvc, moveDst, 1, relWaiting)
	relDone := make(chan error, 1)
	go func() {
		_, err := relSvc.Release(ctx, []string{"ops"}, func() error { return nil })
		relDone <- err
	}()
	select {
	case <-relWaiting:
	case err := <-relDone:
		close(relRelease)
		t.Fatalf("Release finished before requesting spec lock: %v", err)
	case <-time.After(5 * time.Second):
		close(relRelease)
		t.Fatal("timed out waiting for Release to request spec lock")
	}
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

	// Release must hold the lock around post-commit handoff cleanup when an
	// active lock holder starts during the commit callback.
	require.NoError(t, makeSvc().Discard(ctx, "ops/etl-moved"))
	postHeld := make(chan struct{})
	postRelease := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-postRelease:
		default:
			close(postRelease)
		}
	})
	postHolderErr := make(chan error, 1)
	postCleanupWaiting := make(chan struct{})
	relPostSvc := makeArrivalGatedSvc(dagRepo, makeSvc, moveDst, 2, postCleanupWaiting)
	relPostDone := make(chan error, 1)
	go func() {
		_, err := relPostSvc.Release(ctx, []string{"ops"}, func() error {
			go func() {
				postHolderErr <- dagRepo.WithWriteLock(ctx, moveDst, func() error {
					close(postHeld)
					<-postRelease
					return os.WriteFile(moveDst, []byte("steps:\n  - run: echo post-commit-edit\n"), 0o600)
				})
			}()
			select {
			case <-postHeld:
				return nil
			case err := <-postHolderErr:
				return err
			case <-time.After(5 * time.Second):
				return context.DeadlineExceeded
			}
		})
		relPostDone <- err
	}()
	select {
	case <-postHeld:
	case err := <-relPostDone:
		t.Fatalf("Release returned before post-commit holder acquired lock: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for post-commit holder")
	}
	select {
	case <-postCleanupWaiting:
	case err := <-relPostDone:
		close(postRelease)
		t.Fatalf("Release finished handoff cleanup before requesting spec lock: %v", err)
	case <-time.After(5 * time.Second):
		close(postRelease)
		t.Fatal("timed out waiting for Release handoff cleanup to request spec lock")
	}
	select {
	case err := <-relPostDone:
		t.Fatalf("Release finished handoff cleanup while holder kept spec lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(postRelease)
	require.NoError(t, <-postHolderErr)
	relPostErr := <-relPostDone
	require.Error(t, relPostErr)
	assert.Contains(t, relPostErr.Error(), "edited since its last sync")
	assert.Contains(t, readPullExternalTestFile(t, moveDst), "echo post-commit-edit")

	// Move post-push rename phase must also re-acquire the destination lock.
	require.NoError(t, makeSvc().Discard(ctx, "ops/etl-moved"))
	moveDst2 := filepath.Join(dagsDir, "ops", "etl-moved-2.yaml")
	postPushLockHeld := make(chan struct{})
	postPushRelease := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-postPushRelease:
		default:
			close(postPushRelease)
		}
	})
	var dstLocks atomic.Int32
	postMoveDone := make(chan error, 1)
	postMoveSvc := makeSvc(
		gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
			if filepath.Clean(target) == filepath.Clean(moveDst2) && dstLocks.Add(1) == 2 {
				close(postPushLockHeld)
				<-postPushRelease
			}
			return dagRepo.WithWriteLock(c, target, fn)
		}),
		gitsync.WithDAGWriteLocks(func(c context.Context, targets []string, fn func() error) error {
			for _, target := range targets {
				if filepath.Clean(target) == filepath.Clean(moveDst2) && dstLocks.Add(1) == 2 {
					close(postPushLockHeld)
					<-postPushRelease
					break
				}
			}
			return dagRepo.WithWriteLocks(c, targets, fn)
		}),
	)
	go func() {
		postMoveDone <- postMoveSvc.Move(ctx, "ops/etl-moved", "ops/etl-moved-2", "move after push", false)
	}()
	select {
	case <-postPushLockHeld:
	case err := <-postMoveDone:
		t.Fatalf("Move finished before second destination lock call: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Move post-push destination lock")
	}
	close(postPushRelease)
	require.NoError(t, <-postMoveDone)
	assert.FileExists(t, moveDst2)
}

func TestDAGWriteLock_DeleteAndStatusMissingCreateAndMoveDrift(t *testing.T) {
	t.Parallel()

	t.Run("DeleteRechecksLocalEditAfterPush", func(t *testing.T) {
		t.Parallel()

		ctx, _, _, dagsDir, _, store, dagRepo, makeSvc := setupGitSyncWithSpecLock(t)
		localETL := filepath.Join(dagsDir, "ops", "etl.yaml")

		var deleteLockCalls atomic.Int32
		deleteSvc := makeSvc(
			gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
				if filepath.Clean(target) == filepath.Clean(localETL) && deleteLockCalls.Add(1) == 2 {
					require.NoError(t, store.Update(c, "ops/etl", []byte("steps:\n  - run: echo saved-during-delete-push\n")))
				}
				return dagRepo.WithWriteLock(c, target, fn)
			}),
			gitsync.WithDAGWriteLocks(func(c context.Context, targets []string, fn func() error) error {
				for _, target := range targets {
					if filepath.Clean(target) == filepath.Clean(localETL) && deleteLockCalls.Add(1) == 2 {
						require.NoError(t, store.Update(c, "ops/etl", []byte("steps:\n  - run: echo saved-during-delete-push\n")))
						break
					}
				}
				return dagRepo.WithWriteLocks(c, targets, fn)
			}),
		)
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
		missingSvc := makeSvc(
			gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
				if filepath.Clean(target) == filepath.Clean(alphaPath) && createOnce.CompareAndSwap(false, true) {
					require.NoError(t, store.Create(c, "alpha", []byte("steps:\n  - run: echo created-after-reconcile\n")))
				}
				return dagRepo.WithWriteLock(c, target, fn)
			}),
			gitsync.WithDAGWriteLocks(func(c context.Context, targets []string, fn func() error) error {
				for _, target := range targets {
					if filepath.Clean(target) == filepath.Clean(alphaPath) && createOnce.CompareAndSwap(false, true) {
						require.NoError(t, store.Create(c, "alpha", []byte("steps:\n  - run: echo created-after-reconcile\n")))
						break
					}
				}
				return dagRepo.WithWriteLocks(c, targets, fn)
			}),
		)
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
		moveSvc := makeSvc(
			gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
				if filepath.Clean(target) == filepath.Clean(betaPath) && moveCallsForBeta.Add(1) == 2 {
					require.NoError(t, store.Update(c, "beta", []byte("steps:\n  - run: echo beta-drifted\n")))
				}
				return dagRepo.WithWriteLock(c, target, fn)
			}),
			gitsync.WithDAGWriteLocks(func(c context.Context, targets []string, fn func() error) error {
				for _, target := range targets {
					if filepath.Clean(target) == filepath.Clean(betaPath) && moveCallsForBeta.Add(1) == 2 {
						require.NoError(t, store.Update(c, "beta", []byte("steps:\n  - run: echo beta-drifted\n")))
						break
					}
				}
				return dagRepo.WithWriteLocks(c, targets, fn)
			}),
		)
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
		recreateSvc := makeSvc(
			gitsync.WithDAGWriteLock(func(c context.Context, target string, fn func() error) error {
				if filepath.Clean(target) == filepath.Clean(gammaPath) && recreateOnce.CompareAndSwap(false, true) {
					require.NoError(t, store.Create(c, "gamma", []byte("steps:\n  - run: echo gamma-recreated\n")))
				}
				return dagRepo.WithWriteLock(c, target, fn)
			}),
			gitsync.WithDAGWriteLocks(func(c context.Context, targets []string, fn func() error) error {
				for _, target := range targets {
					if filepath.Clean(target) == filepath.Clean(gammaPath) && recreateOnce.CompareAndSwap(false, true) {
						require.NoError(t, store.Create(c, "gamma", []byte("steps:\n  - run: echo gamma-recreated\n")))
						break
					}
				}
				return dagRepo.WithWriteLocks(c, targets, fn)
			}),
		)
		rePull, err := recreateSvc.Pull(ctx)
		require.NoError(t, err)
		assert.Contains(t, rePull.Conflicts, "gamma")
		assert.Contains(t, readPullExternalTestFile(t, gammaPath), "echo gamma-recreated")
	})

	t.Run("PullNewYMLWhileStoreCreatesYamlProducesNoDuplicateFiles", func(t *testing.T) {
		t.Parallel()

		ctx, workPath, workRepo, dagsDir, _, store, dagRepo, makeSvc := setupGitSyncWithSpecLock(t)
		deltaYML := filepath.Join(dagsDir, "delta.yml")
		deltaYAML := filepath.Join(dagsDir, "delta.yaml")

		_ = commitPullExternalTestFile(t, workRepo, workPath, "delta.yml", "steps:\n  - run: echo delta-remote-yml\n", "add delta yml")
		require.NoError(t, workRepo.PushContext(ctx, &git.PushOptions{RemoteName: "bare"}))

		var raceOnce atomic.Bool
		raceSvc := makeSvc(
			gitsync.WithDAGWriteLocks(func(c context.Context, targets []string, fn func() error) error {
				for _, target := range targets {
					if filepath.Clean(target) == filepath.Clean(deltaYML) && raceOnce.CompareAndSwap(false, true) {
						require.NoError(t, store.Create(c, "delta", []byte("steps:\n  - run: echo delta-created-yaml\n")))
						break
					}
				}
				return dagRepo.WithWriteLocks(c, targets, fn)
			}),
		)

		pullRes, err := raceSvc.Pull(ctx)
		require.NoError(t, err)
		assert.Contains(t, pullRes.Conflicts, "delta")
		assert.NoFileExists(t, deltaYAML)
		assert.FileExists(t, deltaYML)
		assert.Contains(t, readPullExternalTestFile(t, deltaYML), "echo delta-created-yaml")
	})
}
