// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/gitsync"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
)

const (
	lockTestSynced = "steps:\n  - run: echo synced\n"
	lockTestRemote = "steps:\n  - run: echo remote\n"
	lockTestSaved  = "steps:\n  - run: echo saved\n"
)

// withLocks returns a service on the files of e that orders its writes of
// DAG files with locks.
func (e *pullExternalPushTest) withLocks(t *testing.T, locks gitsync.DAGFileLocks) gitsync.Service {
	t.Helper()
	cfg, err := e.svc.GetConfig(e.ctx)
	require.NoError(t, err)
	return gitsync.NewService(cfg, e.dagsDir, filepath.Join(e.dagsDir, "wiki"), e.calendarsDir, e.dataDir,
		gitsync.WithDAGFileLocks(locks))
}

// pushSeed pushes the commits made in the seed repository to the remote.
func (e *pullExternalPushTest) pushSeed(t *testing.T) {
	t.Helper()
	require.NoError(t, e.seedRepo.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs:   []gitconfig.RefSpec{"refs/heads/main:refs/heads/main"},
	}))
}

// saveBeforeLockedStep returns locks under which the DAG editor saves content
// to path just before the first step that takes a lock: after the service
// refreshed its statuses, and before it checks the file under the lock.
func saveBeforeLockedStep(t *testing.T, path, content string) gitsync.DAGFileLocks {
	t.Helper()
	var once sync.Once
	return func(_ context.Context, _ []string, fn func() error) error {
		once.Do(func() {
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		})
		return fn()
	}
}

// A save that lands after a pull refreshed its statuses is found when the
// pull checks the file under its lock, so the pull keeps the saved content
// and reports a conflict instead of writing the remote's over it.
func TestPullKeepsSaveBeforeWrite(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "ops/etl.yaml", content: lockTestSynced}})
	local := filepath.Join(env.dagsDir, "ops", "etl.yaml")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "ops/etl.yaml", lockTestRemote, "change etl")
	env.pushSeed(t)

	result, err := env.withLocks(t, saveBeforeLockedStep(t, local, lockTestSaved)).Pull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, []string{"ops/etl"}, result.Conflicts)
	assert.Equal(t, lockTestSaved, readPullExternalTestFile(t, local))
}

// A pull takes locks only for the DAGs whose files it writes, so a new
// remote commit costs no lock for the DAGs it leaves as they are.
func TestPullLocksOnlyWrittenDAGs(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "main.yaml", content: lockTestSynced},
		{path: "ops/etl.yaml", content: lockTestSynced},
		{path: "ops/load.yml", content: lockTestSynced},
	})
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "ops/etl.yaml", lockTestRemote, "change etl")
	env.pushSeed(t)
	var locked [][]string
	svc := env.withLocks(t, func(_ context.Context, paths []string, fn func() error) error {
		locked = append(locked, paths)
		return fn()
	})

	_, err := svc.Pull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, [][]string{{
		filepath.Join(env.dagsDir, "ops", "etl.yaml"),
		filepath.Join(env.dagsDir, "ops", "etl.yml"),
	}}, locked)
	assert.Equal(t, lockTestRemote, readPullExternalTestFile(t, filepath.Join(env.dagsDir, "ops", "etl.yaml")))
}

// A pull that finds a DAG deleted on the remote keeps a file saved since its
// statuses were refreshed, as a conflict with the deletion.
func TestPullKeepsSaveBeforeRemoteDelete(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "main.yaml", content: lockTestSynced},
		{path: "ops/etl.yaml", content: lockTestSynced},
	})
	local := filepath.Join(env.dagsDir, "ops", "etl.yaml")
	removePullExternalTestFile(t, env.seedRepo, "ops/etl.yaml", "remove etl")
	env.pushSeed(t)
	svc := env.withLocks(t, saveBeforeLockedStep(t, local, lockTestSaved))

	result, err := svc.Pull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, []string{"ops/etl"}, result.Conflicts)
	assert.Empty(t, result.Deleted)
	assert.Equal(t, lockTestSaved, readPullExternalTestFile(t, local))
	status, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.True(t, status.Items["ops/etl"].RemoteDeleted)
}

// A DAG created under one extension while a pull brings the same DAG under
// the other is not left beside the remote's file: the pull finds it under
// the locks of both files, and keeps its content as a conflict.
func TestPullKeepsCreateUnderOtherExtension(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "main.yaml", content: lockTestSynced}})
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "etl.yml", lockTestRemote, "add etl")
	env.pushSeed(t)
	created := filepath.Join(env.dagsDir, "etl.yaml")

	result, err := env.withLocks(t, saveBeforeLockedStep(t, created, lockTestSaved)).Pull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, []string{"etl"}, result.Conflicts)
	assert.NoFileExists(t, created)
	assert.Equal(t, lockTestSaved, readPullExternalTestFile(t, filepath.Join(env.dagsDir, "etl.yml")))
}

// A deletion checks the file before it pushes. A file saved while the push
// runs is kept, and the item becomes a conflict with the deletion.
func TestDeleteKeepsSaveDuringPush(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "main.yaml", content: lockTestSynced},
		{path: "ops/etl.yaml", content: lockTestSynced},
	})
	local := filepath.Join(env.dagsDir, "ops", "etl.yaml")
	svc := env.withLocks(t, saveBeforeLockedStep(t, local, lockTestSaved))

	err := svc.Delete(env.ctx, "ops/etl", "", false)

	require.ErrorContains(t, err, "the local file was edited while the deletion was in progress")
	assert.Equal(t, lockTestSaved, readPullExternalTestFile(t, local))
	status, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusConflict, status.Items["ops/etl"].Status)
	assert.True(t, status.Items["ops/etl"].RemoteDeleted)
}

// With the DAG store's locks, a save through the store waits while a pull
// checks and writes the DAG's file, and lands after the pull.
func TestPullHoldsStoreLock(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "ops/etl.yaml", content: lockTestSynced}})
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "ops/etl.yaml", lockTestRemote, "change etl")
	env.pushSeed(t)
	store := filedag.NewStore(env.dagsDir, filedag.WithSkipExamples(true), filedag.WithIndexDir(t.TempDir()))

	saved := make(chan error, 1)
	var once sync.Once
	svc := env.withLocks(t, func(ctx context.Context, paths []string, fn func() error) error {
		return store.WithFileLocks(ctx, paths, func() error {
			once.Do(func() {
				go func() { saved <- store.Update(ctx, "ops/etl", []byte(lockTestSaved)) }()
				select {
				case err := <-saved:
					t.Errorf("the save returned while the pull held the lock: %v", err)
					saved <- err
				case <-time.After(300 * time.Millisecond):
				}
			})
			return fn()
		})
	})

	result, err := svc.Pull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, []string{"ops/etl"}, result.Synced)
	require.NoError(t, <-saved)
	assert.Equal(t, lockTestSaved, readPullExternalTestFile(t, filepath.Join(env.dagsDir, "ops", "etl.yaml")))
}

// withSuspension returns a service on the files of e that asks carry to keep
// the suspension of a DAG it renames.
func (e *pullExternalPushTest) withSuspension(t *testing.T, carry gitsync.DAGSuspensionCarrier) gitsync.Service {
	t.Helper()
	cfg, err := e.svc.GetConfig(e.ctx)
	require.NoError(t, err)
	return gitsync.NewService(cfg, e.dagsDir, filepath.Join(e.dagsDir, "wiki"), e.calendarsDir, e.dataDir,
		gitsync.WithDAGSuspension(carry))
}

// A pull of a rename keeps the DAG suspended before the new file appears, and
// a pull that fails to do so changes nothing, so the next one finds the rename
// again. Every removed DAG with the content counts. A new DAG with other
// content, and one that is here already, are no renames.
func TestPullKeepsRenamedDAGSuspended(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "ops/etl.yaml", content: lockTestSynced},
		{path: "ops/load.yaml", content: lockTestSynced},
	})
	removePullExternalTestFile(t, env.seedRepo, "ops/etl.yaml", "remove etl")
	removePullExternalTestFile(t, env.seedRepo, "ops/load.yaml", "remove load")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "ops/nightly.yaml", lockTestSynced, "add nightly")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "ops/here.yaml", lockTestSynced, "add here")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "ops/other.yaml", lockTestRemote, "add other")
	env.pushSeed(t)
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "ops", "here.yaml"), []byte(lockTestSynced), 0o600))

	_, err := env.withSuspension(t, func(context.Context, string, string) error {
		return assert.AnError
	}).Pull(env.ctx)
	require.ErrorIs(t, err, assert.AnError)
	assert.FileExists(t, filepath.Join(env.dagsDir, "ops", "etl.yaml"))

	var carried [][2]string
	_, err = env.withSuspension(t, func(_ context.Context, oldName, newName string) error {
		assert.NoFileExists(t, filepath.Join(env.dagsDir, "ops", newName+".yaml"))
		carried = append(carried, [2]string{oldName, newName})
		return nil
	}).Pull(env.ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, [][2]string{{"etl", "nightly"}, {"load", "nightly"}}, carried)
	assert.FileExists(t, filepath.Join(env.dagsDir, "ops", "nightly.yaml"))
}

// A move keeps the DAG suspended before the file has its new name. A move that
// records a rename made on disk does so too.
func TestMoveKeepsDAGSuspended(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "ops/etl.yaml", content: lockTestSynced},
		{path: "ops/load.yaml", content: lockTestRemote},
	})
	var carried [][2]string
	svc := env.withSuspension(t, func(_ context.Context, oldName, newName string) error {
		if newName == "nightly" {
			assert.NoFileExists(t, filepath.Join(env.dagsDir, "ops", "nightly.yaml"))
		}
		carried = append(carried, [2]string{oldName, newName})
		return nil
	})

	require.NoError(t, svc.Move(env.ctx, "ops/etl", "ops/nightly", "", false))
	assert.Equal(t, lockTestSynced, readPullExternalTestFile(t, filepath.Join(env.dagsDir, "ops", "nightly.yaml")))

	require.NoError(t, os.Rename(filepath.Join(env.dagsDir, "ops", "load.yaml"), filepath.Join(env.dagsDir, "ops", "import.yaml")))
	_, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.NoError(t, svc.Move(env.ctx, "ops/load", "ops/import", "", false))
	assert.Equal(t, [][2]string{{"etl", "nightly"}, {"load", "import"}}, carried)
}
