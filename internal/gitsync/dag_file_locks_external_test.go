// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/dagucloud/dagu/v3/internal/persis"
	filedag "github.com/dagucloud/dagu/v3/internal/persis/file/dag"
)

const (
	lockTestSynced = "steps:\n  - run: echo synced\n"
	lockTestRemote = "steps:\n  - run: echo remote\n"
	lockTestSaved  = "steps:\n  - run: echo saved\n"
)

// withLocks returns a service on the files of e that orders its writes of
// DAG files with locks.
func (e *pullExternalPushTest) withLocks(t *testing.T, locks gitsync.DAGFileLocks, opts ...gitsync.ServiceOption) gitsync.Service {
	t.Helper()
	cfg, err := e.svc.GetConfig(e.ctx)
	require.NoError(t, err)
	return gitsync.NewService(cfg, e.dagsDir, filepath.Join(e.dagsDir, "wiki"), e.calendarsDir, e.dataDir,
		append(opts, gitsync.WithDAGFileLocks(locks))...)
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

// A save of the base config is kept as a save of a DAG is, both by a pull
// that brings another version and by a discard.
func TestSyncKeepsBaseConfigSaveBeforeWrite(t *testing.T) {
	t.Parallel()

	const synced, remote, saved = "env: [V: synced]\n", "env: [V: remote]\n", "env: [V: saved]\n"
	env := newPullExternalPushTestAt(t, "", []pullExternalTestFile{{path: "base.yaml", content: synced}}, gitsync.WithBaseConfig())
	local := filepath.Join(env.dagsDir, "base.yaml")

	require.NoError(t, os.WriteFile(local, []byte("env: [V: edited]\n"), 0o600))
	views, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{{Path: "base"}})
	require.NoError(t, err)
	require.Len(t, views, 1)
	svc := env.withLocks(t, saveBeforeLockedStep(t, local, saved), gitsync.WithBaseConfig())
	_, err = svc.DiscardItems(env.ctx, []gitsync.ItemRevision{{ID: "base", Revision: views[0].Revision}}, false)
	var stale *gitsync.StaleRevisionError
	require.ErrorAs(t, err, &stale)
	assert.Equal(t, saved, readPullExternalTestFile(t, local))

	require.NoError(t, os.WriteFile(local, []byte(synced), 0o600))
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "base.yaml", remote, "change base config")
	env.pushSeed(t)
	var locked [][]string
	save := saveBeforeLockedStep(t, local, saved)
	svc = env.withLocks(t, func(ctx context.Context, paths []string, fn func() error) error {
		locked = append(locked, paths)
		return save(ctx, paths, fn)
	}, gitsync.WithBaseConfig())

	result, err := svc.Pull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, [][]string{{local}}, locked)
	assert.Equal(t, []string{"base"}, result.Conflicts)
	assert.Equal(t, saved, readPullExternalTestFile(t, local))
}

// A save of a script is kept as a save of a DAG is, both by a pull that
// brings another version and by a discard.
func TestSyncKeepsFileSaveBeforeWrite(t *testing.T) {
	t.Parallel()

	const synced, remote, saved = "echo synced\n", "echo remote\n", "echo saved\n"
	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "scripts/load.sh", content: synced}})
	local := filepath.Join(env.dagsDir, "scripts", "load.sh")

	var locked [][]string
	// savingService returns a service whose first lock saves the script.
	savingService := func() gitsync.Service {
		locked = nil
		save := saveBeforeLockedStep(t, local, saved)
		return env.withLocks(t, func(ctx context.Context, paths []string, fn func() error) error {
			locked = append(locked, paths)
			return save(ctx, paths, fn)
		})
	}

	require.NoError(t, os.WriteFile(local, []byte("echo edited\n"), 0o600))
	views, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{{Path: "scripts/load.sh"}})
	require.NoError(t, err)
	require.Len(t, views, 1)
	_, err = savingService().DiscardItems(env.ctx, []gitsync.ItemRevision{{ID: "scripts/load.sh", Revision: views[0].Revision}}, false)
	var stale *gitsync.StaleRevisionError
	require.ErrorAs(t, err, &stale)
	assert.Equal(t, [][]string{{local}}, locked)
	assert.Equal(t, saved, readPullExternalTestFile(t, local))

	require.NoError(t, os.WriteFile(local, []byte(synced), 0o600))
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "scripts/load.sh", remote, "change load.sh")
	env.pushSeed(t)

	result, err := savingService().Pull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, [][]string{{local}}, locked)
	assert.Equal(t, []string{"scripts/load.sh"}, result.Conflicts)
	assert.Equal(t, saved, readPullExternalTestFile(t, local))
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

// testDAGData holds the names of suspended DAGs, and by the name of each DAG
// with settings, whose they are. onCarry and onCarryData, when set, run before
// a suspension or settings are carried to newName, and onDrop before oldName
// loses its settings. The DAGs that store finds have their names, also those in
// searchPath.
type testDAGData struct {
	store       *filedag.Store
	names       map[string]bool
	settings    map[string]string
	webhooks    map[string]string
	searchPath  string
	reads       int
	lookups     int
	onCarry     func(newName string) error
	onCarryData func(newName string) error
	onDrop      func(oldName string)
}

func (s *testDAGData) IsSuspended(_ context.Context, name string) (bool, error) {
	s.reads++
	return s.names[name], nil
}

func (s *testDAGData) CarrySuspension(_ context.Context, oldName, newName string) error {
	if s.onCarry != nil {
		if err := s.onCarry(newName); err != nil {
			return err
		}
	}
	if s.names[oldName] {
		s.names[newName] = true
	}
	return nil
}

func (s *testDAGData) CarryData(_ context.Context, oldName, newName string, keep, webhook bool) (func(context.Context) (webhookLeft bool), error) {
	if s.onCarryData != nil {
		if err := s.onCarryData(newName); err != nil {
			return nil, err
		}
	}
	settings, copied := s.settings[oldName]
	if _, taken := s.settings[newName]; taken && keep {
		copied = false
	}
	if copied {
		s.settings[newName] = settings
	}
	return func(context.Context) bool {
		if s.onDrop != nil {
			s.onDrop(oldName)
		}
		if copied {
			delete(s.settings, oldName)
		}
		token, ok := s.webhooks[oldName]
		if ok && webhook {
			delete(s.webhooks, oldName)
			s.webhooks[newName] = token
		}
		return ok && !webhook
	}, nil
}

func (s *testDAGData) NamesInUse(ctx context.Context, ids []string, except string) (map[string]persis.DAGNameUse, error) {
	s.lookups++
	return s.store.NamesInUse(ctx, ids, except)
}

func (s *testDAGData) CheckVisible(ctx context.Context, relPath string) error {
	return s.store.CheckVisible(ctx, relPath)
}

// addToSearchPath makes a DAG called name that is not in the DAG directory.
func (s *testDAGData) addToSearchPath(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(s.searchPath, name+".yaml"), []byte(lockTestSaved), 0o600))
}

func (s *testDAGData) list() []string {
	return slices.Sorted(maps.Keys(s.names))
}

// withSuspensions returns a service on the files of e, whose DAGs named are
// suspended, and what the DAGs have.
func (e *pullExternalPushTest) withSuspensions(t *testing.T, names ...string) (gitsync.Service, *testDAGData) {
	t.Helper()
	cfg, err := e.svc.GetConfig(e.ctx)
	require.NoError(t, err)
	searchPath := t.TempDir()
	suspensions := &testDAGData{
		store: filedag.NewStore(e.dagsDir, filedag.WithSkipExamples(true), filedag.WithIndexDir(t.TempDir()),
			filedag.WithSearchPaths([]string{searchPath})),
		searchPath: searchPath,
		names:      make(map[string]bool),
		settings:   make(map[string]string),
	}
	for _, name := range names {
		suspensions.names[name] = true
	}
	return gitsync.NewService(cfg, e.dagsDir, filepath.Join(e.dagsDir, "wiki"), e.calendarsDir, e.dataDir,
		gitsync.WithDAGData(suspensions)), suspensions
}

// changeRemote commits the removal of the DAGs removed and the DAGs added,
// each with the content lockTestSynced, and pushes them.
func (e *pullExternalPushTest) changeRemote(t *testing.T, removed, added []string) {
	t.Helper()
	for _, id := range removed {
		removePullExternalTestFile(t, e.seedRepo, id+".yaml", "remove "+id)
	}
	for _, id := range added {
		commitPullExternalTestFile(t, e.seedRepo, e.seedPath, id+".yaml", lockTestSynced, "add "+id)
	}
	e.pushSeed(t)
}

// A pull of a rename keeps the DAG suspended.
func TestPullKeepsRenamedDAGSuspended(t *testing.T) {
	t.Parallel()

	// The DAGs before the pull all have the content of the ones it adds, so
	// their names alone tell which was renamed.
	for _, tc := range []struct {
		name                              string
		before, suspended, removed, added []string
		want, wantNot                     []string
	}{
		{
			name:   "Renamed",
			before: []string{"ops/etl"}, suspended: []string{"etl"},
			removed: []string{"ops/etl"}, added: []string{"ops/nightly"},
			want: []string{"ops/nightly"},
		},
		{
			// Which of the two became the new one is unknown.
			name:   "OneOfSeveral",
			before: []string{"ops/etl", "ops/load"}, suspended: []string{"load"},
			removed: []string{"ops/etl", "ops/load"}, added: []string{"ops/east", "ops/west"},
			want: []string{"ops/east", "ops/west"},
		},
		{
			// Every YAML file is synced, also one in a folder that no DAG is
			// read from. One with the old or the new name hides no rename.
			name:   "OldNameInFolder",
			before: []string{"etl", "sub/etl"}, suspended: []string{"etl"},
			removed: []string{"etl"}, added: []string{"nightly"},
			want: []string{"nightly"},
		},
		{
			name:   "NewNameInFolder",
			before: []string{"etl", "sub/nightly"}, suspended: []string{"etl"},
			removed: []string{"etl"}, added: []string{"nightly"},
			want: []string{"nightly"},
		},
		{
			// The suspension of the name is that of the DAG at the top.
			name:   "NewNameAtTop",
			before: []string{"etl", "nightly"}, suspended: []string{"etl"},
			removed: []string{"etl"}, added: []string{"sub/nightly"},
			wantNot: []string{"sub/nightly"},
		},
		{
			// A folder is no part of a DAG's name, which has its flag.
			name:   "MovedToFolder",
			before: []string{"a/gone", "a/x", "a/y"}, suspended: []string{"gone", "x"},
			removed: []string{"a/gone", "a/x", "a/y"}, added: []string{"b/x", "b/y"},
		},
		{
			name:   "MovedAndCopied",
			before: []string{"x"}, suspended: []string{"x"},
			removed: []string{"x"}, added: []string{"b/copy", "b/x"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := []pullExternalTestFile{{path: "main.yaml", content: lockTestRemote}}
			for _, id := range tc.before {
				files = append(files, pullExternalTestFile{path: id + ".yaml", content: lockTestSynced})
			}
			env := newPullExternalPushTest(t, files)
			env.changeRemote(t, tc.removed, tc.added)
			svc, suspensions := env.withSuspensions(t, tc.suspended...)

			result, err := svc.Pull(env.ctx)

			require.NoError(t, err)
			assert.Equal(t, tc.want, result.Suspended)
			assert.Equal(t, tc.wantNot, result.NotSuspended)
			want := slices.Clone(tc.suspended)
			for _, id := range tc.want {
				want = append(want, path.Base(id))
				assert.Contains(t, result.Message, id)
			}
			slices.Sort(want)
			assert.Equal(t, want, suspensions.list())
			assert.LessOrEqual(t, suspensions.reads, len(tc.before))
		})
	}
}

// A pull that also brings a DAG at the top with the new name of a renamed one
// gives the name to the DAG at the top. Of two in folders, neither has it.
func TestPullRenamesToOneName(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, etl, load string
		want            map[string]string
	}{
		{
			name: "Top", etl: "sub/nightly", load: "nightly",
			want: map[string]string{"etl": "etl", "nightly": "load"},
		},
		{
			name: "Folders", etl: "east/nightly", load: "west/nightly",
			want: map[string]string{"etl": "etl", "load": "load"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newPullExternalPushTest(t, []pullExternalTestFile{
				{path: "main.yaml", content: lockTestSaved},
				{path: "etl.yaml", content: lockTestSynced},
				{path: "load.yaml", content: lockTestRemote},
			})
			commitPullExternalTestFile(t, env.seedRepo, env.seedPath, tc.load+".yaml", lockTestRemote, "add "+tc.load)
			env.changeRemote(t, []string{"etl", "load"}, []string{tc.etl})
			svc, data := env.withSuspensions(t, "etl")
			data.settings = map[string]string{"etl": "etl", "load": "load"}

			result, err := svc.Pull(env.ctx)

			require.NoError(t, err)
			assert.Empty(t, result.Suspended)
			assert.Equal(t, []string{tc.etl}, result.NotSuspended)
			assert.Equal(t, []string{"etl"}, data.list())
			assert.Equal(t, tc.want, data.settings)
		})
	}
}

// A DAG with other content than the removed one, and one that is here
// already, were not renamed by the pull.
func TestPullSuspendsOnlyRenamedDAGs(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "ops/etl.yaml", content: lockTestSynced}})
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "ops/other.yaml", lockTestRemote, "add other")
	env.changeRemote(t, []string{"ops/etl"}, []string{"ops/here"})
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "ops", "here.yaml"), []byte(lockTestSynced), 0o600))
	svc, suspensions := env.withSuspensions(t, "etl")

	result, err := svc.Pull(env.ctx)

	require.NoError(t, err)
	assert.Empty(t, result.Suspended)
	assert.Equal(t, []string{"etl"}, suspensions.list())
}

// A DAG that an earlier pull found deleted, and kept for its local edits, is
// not what a later pull renames.
func TestPullForgetsEarlierDeletion(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "main.yaml", content: lockTestRemote},
		{path: "ops/etl.yaml", content: lockTestSynced},
	})
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "ops", "etl.yaml"), []byte(lockTestSaved), 0o600))
	svc, suspensions := env.withSuspensions(t, "etl")
	env.changeRemote(t, []string{"ops/etl"}, nil)
	result, err := svc.Pull(env.ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"ops/etl"}, result.Conflicts)

	env.changeRemote(t, nil, []string{"ops/nightly"})
	result, err = svc.Pull(env.ctx)

	require.NoError(t, err)
	assert.Empty(t, result.Suspended)
	assert.Equal(t, []string{"etl"}, suspensions.list())
}

// The new DAG is suspended before its file appears, and a pull that fails to
// suspend it changes nothing, so the next one finds the rename again.
func TestPullSuspendsRenamedDAGFirst(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "ops/etl.yaml", content: lockTestSynced}})
	env.changeRemote(t, []string{"ops/etl"}, []string{"ops/nightly"})
	svc, suspensions := env.withSuspensions(t, "etl")
	suspensions.onCarry = func(string) error { return assert.AnError }

	_, err := svc.Pull(env.ctx)
	require.ErrorIs(t, err, assert.AnError)
	assert.FileExists(t, filepath.Join(env.dagsDir, "ops", "etl.yaml"))

	suspensions.onCarry = func(newName string) error {
		assert.NoFileExists(t, filepath.Join(env.dagsDir, "ops", newName+".yaml"))
		return nil
	}
	_, err = svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"etl", "nightly"}, suspensions.list())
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
	svc, suspensions := env.withSuspensions(t, "etl", "load")
	suspensions.onCarry = func(newName string) error {
		if newName == "nightly" {
			assert.NoFileExists(t, filepath.Join(env.dagsDir, "ops", "nightly.yaml"))
		}
		return nil
	}

	require.NoError(t, moveError(svc.Move(env.ctx, "ops/etl", "ops/nightly", "", false)))
	assert.Equal(t, lockTestSynced, readPullExternalTestFile(t, filepath.Join(env.dagsDir, "ops", "nightly.yaml")))

	require.NoError(t, os.Rename(filepath.Join(env.dagsDir, "ops", "load.yaml"), filepath.Join(env.dagsDir, "ops", "import.yaml")))
	_, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.NoError(t, moveError(svc.Move(env.ctx, "ops/load", "ops/import", "", false)))
	assert.Equal(t, []string{"etl", "import", "load", "nightly"}, suspensions.list())
}

// A pull of a rename gives the DAG's settings to its new name.
func TestPullKeepsSettingsOfRenamedDAG(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                   string
		before, removed, added []string
		other                  string
		edited                 string
		settings, want         map[string]string
	}{
		{
			// What a deleted DAG left under the new name gives way.
			name:   "Renamed",
			before: []string{"ops/etl"}, removed: []string{"ops/etl"}, added: []string{"ops/nightly"},
			settings: map[string]string{"etl": "etl", "nightly": "deleted"},
			want:     map[string]string{"nightly": "etl"},
		},
		{
			// The DAG with the old name stays for its local edits.
			name:   "OldOneStays",
			before: []string{"ops/etl"}, removed: []string{"ops/etl"}, added: []string{"ops/nightly"}, edited: "ops/etl",
			settings: map[string]string{"etl": "etl"},
			want:     map[string]string{"etl": "etl", "nightly": "etl"},
		},
		{
			// Which of the two became which is unknown.
			name:   "SeveralOfOneContent",
			before: []string{"etl", "load"}, removed: []string{"etl", "load"}, added: []string{"east", "west"},
			settings: map[string]string{"etl": "etl", "load": "load"},
			want:     map[string]string{"etl": "etl", "load": "load"},
		},
		{
			name:   "OldNameInFolder",
			before: []string{"etl", "sub/etl"}, removed: []string{"etl"}, added: []string{"nightly"},
			settings: map[string]string{"etl": "etl"},
			want:     map[string]string{"nightly": "etl"},
		},
		{
			// The settings of the name are those of the DAG at the top.
			name:   "OldNameAtTop",
			before: []string{"etl", "sub/etl"}, removed: []string{"sub/etl"}, added: []string{"sub/nightly"},
			settings: map[string]string{"etl": "etl"},
			want:     map[string]string{"etl": "etl"},
		},
		{
			// Another DAG, which may not be published, has the new name.
			name:   "NewNameInUse",
			before: []string{"etl"}, removed: []string{"etl"}, added: []string{"nightly"}, other: "nightly",
			settings: map[string]string{"etl": "etl", "nightly": "nightly"},
			want:     map[string]string{"etl": "etl", "nightly": "nightly"},
		},
		{
			// A file in a folder that no DAG is read from has no settings.
			name:   "NewNameInFolder",
			before: []string{"etl", "sub/nightly"}, removed: []string{"etl"}, added: []string{"nightly"},
			settings: map[string]string{"etl": "etl", "nightly": "deleted"},
			want:     map[string]string{"nightly": "etl"},
		},
		{
			// A folder is no part of the name that settings are kept by.
			name:   "MovedToFolder",
			before: []string{"a/etl"}, removed: []string{"a/etl"}, added: []string{"b/etl"},
			settings: map[string]string{"etl": "etl"},
			want:     map[string]string{"etl": "etl"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := []pullExternalTestFile{{path: "main.yaml", content: lockTestRemote}}
			for _, id := range tc.before {
				files = append(files, pullExternalTestFile{path: id + ".yaml", content: lockTestSynced})
			}
			env := newPullExternalPushTest(t, files)
			env.changeRemote(t, tc.removed, tc.added)
			if tc.edited != "" {
				require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, tc.edited+".yaml"), []byte(lockTestSaved), 0o600))
			}
			svc, data := env.withSuspensions(t)
			data.settings = tc.settings
			if tc.other != "" {
				data.addToSearchPath(t, tc.other)
			}

			_, err := svc.Pull(env.ctx)

			require.NoError(t, err)
			assert.Equal(t, tc.want, data.settings)
		})
	}
}

// Files of equal content can be those of two customers, so a pull leaves the
// webhook, whose senders would start the new DAG, and says what to do. A move
// knows of the rename and takes the webhook along.
func TestPullLeavesWebhookOfRenamedDAG(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "ops/acme.yaml", content: lockTestSynced},
		{path: "load.yaml", content: lockTestRemote},
	})
	env.changeRemote(t, []string{"ops/acme"}, []string{"ops/globex"})
	svc, data := env.withSuspensions(t)
	data.settings["acme"] = "acme"
	data.webhooks = map[string]string{"acme": "token-1", "load": "token-2"}

	result, err := svc.Pull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, []gitsync.LeftWebhook{{From: "ops/acme", To: "ops/globex"}}, result.LeftWebhooks)
	assert.Equal(t, map[string]string{"globex": "acme"}, data.settings)
	assert.Contains(t, result.Message, "the webhook of acme still points to acme: create one for globex and give senders its URL")
	assert.Equal(t, 1, data.lookups)

	result, err = svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.Empty(t, result.LeftWebhooks)
	assert.Equal(t, 1, data.lookups, "a pull without a rename looks up nothing")

	require.NoError(t, moveError(svc.Move(env.ctx, "load", "import", "", false)))
	assert.Equal(t, map[string]string{"acme": "token-1", "import": "token-2"}, data.webhooks)
}

// The new DAG has its settings before its file appears, and the old name has
// them until its file is gone. A pull that fails to carry them changes
// nothing, so the next one finds the rename again.
func TestPullCarriesSettingsBeforeFiles(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: lockTestSynced}})
	env.changeRemote(t, []string{"etl"}, []string{"nightly"})
	svc, data := env.withSuspensions(t)
	data.settings["etl"] = "etl"
	data.onCarryData = func(string) error { return assert.AnError }

	_, err := svc.Pull(env.ctx)
	require.ErrorIs(t, err, assert.AnError)
	assert.FileExists(t, filepath.Join(env.dagsDir, "etl.yaml"))

	data.onCarryData = func(newName string) error {
		assert.NoFileExists(t, filepath.Join(env.dagsDir, newName+".yaml"))
		return nil
	}
	data.onDrop = func(oldName string) {
		assert.NoFileExists(t, filepath.Join(env.dagsDir, oldName+".yaml"))
		assert.FileExists(t, filepath.Join(env.dagsDir, "nightly.yaml"))
	}
	_, err = svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"nightly": "etl"}, data.settings)
}

// A move gives the DAG's settings to its new name. A DAG that was renamed on
// disk before keeps the settings it has got since.
func TestMoveKeepsSettings(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "etl.yaml", content: lockTestSynced},
		{path: "load.yaml", content: lockTestRemote},
		{path: "report.yaml", content: lockTestSaved},
	})
	svc, data := env.withSuspensions(t)
	data.settings = map[string]string{"etl": "etl", "nightly": "deleted", "load": "load", "report": "report", "weekly": "weekly"}

	require.NoError(t, moveError(svc.Move(env.ctx, "etl", "nightly", "", false)))
	for oldName, newName := range map[string]string{"load": "import", "report": "weekly"} {
		require.NoError(t, os.Rename(filepath.Join(env.dagsDir, oldName+".yaml"), filepath.Join(env.dagsDir, newName+".yaml")))
		_, err := svc.GetStatus(env.ctx)
		require.NoError(t, err)
		require.NoError(t, moveError(svc.Move(env.ctx, oldName, newName, "", false)))
	}

	assert.Equal(t, map[string]string{"nightly": "etl", "import": "load", "report": "report", "weekly": "weekly"}, data.settings)
}

// A DAG saved under the old name while a move records a rename made on disk
// keeps what is under that name by then.
func TestMoveLeavesNewDAGItsSettings(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: lockTestSynced}})
	svc, data := env.withSuspensions(t)
	data.settings["etl"] = "etl"
	oldPath := filepath.Join(env.dagsDir, "etl.yaml")
	require.NoError(t, os.Rename(oldPath, filepath.Join(env.dagsDir, "nightly.yaml")))
	_, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	data.onCarryData = func(string) error { return os.WriteFile(oldPath, []byte(lockTestSaved), 0o600) }

	require.NoError(t, moveError(svc.Move(env.ctx, "etl", "nightly", "", false)))

	assert.Equal(t, map[string]string{"etl": "etl", "nightly": "etl"}, data.settings)
}

// A move that records a rename made on disk moves nothing to a name that
// another DAG has, whose runs the webhook would start.
func TestMoveLeavesOtherDAGItsName(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, oldFile, newID, newFile string
	}{
		{name: "InFolder", oldFile: "etl.yaml", newID: "team/report", newFile: "team/report.yaml"},
		{name: "OtherExtension", oldFile: "etl.yml", newID: "report", newFile: "report.yml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newPullExternalPushTest(t, []pullExternalTestFile{{path: tc.oldFile, content: lockTestSynced}})
			svc, data := env.withSuspensions(t)
			data.settings["etl"] = "etl"
			data.webhooks = map[string]string{"etl": "token"}
			require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "report.yaml"), []byte(lockTestSaved), 0o600))
			newPath := filepath.Join(env.dagsDir, filepath.FromSlash(tc.newFile))
			require.NoError(t, os.MkdirAll(filepath.Dir(newPath), 0o750))
			require.NoError(t, os.Rename(filepath.Join(env.dagsDir, tc.oldFile), newPath))
			_, err := svc.GetStatus(env.ctx)
			require.NoError(t, err)

			require.NoError(t, moveError(svc.Move(env.ctx, "etl", tc.newID, "", false)))

			assert.Equal(t, map[string]string{"etl": "etl"}, data.settings)
			assert.Equal(t, map[string]string{"etl": "token"}, data.webhooks)
		})
	}
}

// A suspended DAG that git sync renames to the name of another DAG does not
// suspend that one, since the two have one suspend flag.
func TestRenameLeavesOtherDAGActive(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"Move", "MoveOnDisk", "Pull"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newPullExternalPushTest(t, []pullExternalTestFile{
				{path: "main.yaml", content: lockTestRemote},
				{path: "etl.yaml", content: lockTestSynced},
			})
			svc, data := env.withSuspensions(t, "etl")
			require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "report.yaml"), []byte(lockTestSaved), 0o600))

			var result *gitsync.SyncResult
			var err error
			if name == "Pull" {
				env.changeRemote(t, []string{"etl"}, []string{"team/report"})
				result, err = svc.Pull(env.ctx)
			} else {
				if name == "MoveOnDisk" {
					require.NoError(t, os.MkdirAll(filepath.Join(env.dagsDir, "team"), 0o750))
					require.NoError(t, os.Rename(filepath.Join(env.dagsDir, "etl.yaml"), filepath.Join(env.dagsDir, "team", "report.yaml")))
					_, err := svc.GetStatus(env.ctx)
					require.NoError(t, err)
				}
				result, err = svc.Move(env.ctx, "etl", "team/report", "", false)
			}

			require.NoError(t, err)
			assert.Equal(t, []string{"etl"}, data.list())
			assert.Equal(t, []string{"team/report"}, result.NotSuspended)
			assert.Contains(t, result.Message, "not suspended, since another DAG has the new name of a suspended DAG: team/report")
			assert.Equal(t, 1, data.lookups)
		})
	}
}

// A suspended DAG that git sync renames to the name of a DAG in a search path
// stays suspended. Its file hides that DAG, so the suspend flag is its own. In a
// folder that no DAG is read from, it hides nothing.
func TestRenameOverHiddenDAGStaysSuspended(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, newID string
		pull        bool
		want        []string
	}{
		{name: "Move", newID: "report", want: []string{"etl", "report"}},
		{name: "Pull", newID: "report", pull: true, want: []string{"etl", "report"}},
		{name: "MoveToFolder", newID: "team/report", want: []string{"etl"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newPullExternalPushTest(t, []pullExternalTestFile{
				{path: "main.yaml", content: lockTestRemote},
				{path: "etl.yaml", content: lockTestSynced},
			})
			svc, data := env.withSuspensions(t, "etl")
			data.settings["etl"] = "etl"
			data.addToSearchPath(t, "report")

			var result *gitsync.SyncResult
			var err error
			if tc.pull {
				env.changeRemote(t, []string{"etl"}, []string{tc.newID})
				result, err = svc.Pull(env.ctx)
			} else {
				result, err = svc.Move(env.ctx, "etl", tc.newID, "", false)
			}

			require.NoError(t, err)
			assert.Equal(t, tc.want, data.list())
			assert.Equal(t, map[string]string{"etl": "etl"}, data.settings)
			if len(tc.want) == 1 {
				assert.Equal(t, []string{tc.newID}, result.NotSuspended)
				return
			}
			assert.Empty(t, result.NotSuspended)
			assert.Contains(t, result.Message, "queued runs and retries")
		})
	}
}
