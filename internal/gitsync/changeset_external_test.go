// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/gitsync"
)

func TestPublishChangesCommitsOnlyListedItems(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.writeDAG(t, "a", "steps: [a]\n")
	env.writeDAG(t, "b", "steps: [b]\n")

	result, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{
		Items:   env.revisions(t, "a"),
		Message: "Update a",
	})

	require.NoError(t, err)
	require.True(t, result.Committed)
	head := env.remoteHead(t)
	assert.Equal(t, result.Commit, head.Hash.String())
	assert.Equal(t, "Update a", strings.TrimSpace(head.Message))
	assert.Equal(t, []string{env.baseHead.String()}, parentHashes(head))
	assert.Equal(t, "steps: [a]\n", pullExternalFileContent(t, env.remoteRepo, "a.yaml"))
	assert.Equal(t, "steps: []\n", pullExternalFileContent(t, env.remoteRepo, "b.yaml"))
	assert.Equal(t, map[string]gitsync.SyncStatus{"a": gitsync.StatusSynced, "b": gitsync.StatusModified}, env.statuses(t, "a", "b"))
}

func TestPublishChangesRefusesStaleRevision(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.writeDAG(t, "a", "steps: [a]\n")
	read := env.revisions(t, "a")
	env.writeDAG(t, "a", "steps: [changed]\n")

	_, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: read, Message: "Update a"})

	stale, ok := errors.AsType[*gitsync.StaleRevisionError](err)
	require.True(t, ok, "error = %v", err)
	require.Len(t, stale.Items, 1)
	assert.Equal(t, env.revisions(t, "a")[0].Revision, stale.Items[0].Revision)
	assert.Equal(t, env.baseHead, env.remoteHead(t).Hash)
}

// A rename publishes the deletion of the old item and the new item in one
// commit.
func TestPublishChangesRenameInOneCommit(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	require.NoError(t, os.Rename(filepath.Join(env.dagsDir, "a.yaml"), filepath.Join(env.dagsDir, "c.yaml")))
	items := env.revisions(t, "a", "c")
	require.Equal(t, gitsync.RevisionDeleted, items[0].Revision)

	result, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Rename a to c"})

	require.NoError(t, err)
	require.True(t, result.Committed)
	assert.Equal(t, []string{env.baseHead.String()}, parentHashes(env.remoteHead(t)))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "a.yaml")
	assert.Equal(t, "steps: []\n", pullExternalFileContent(t, env.remoteRepo, "c.yaml"))
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, "a")
	assert.Equal(t, gitsync.StatusSynced, status.Items["c"].Status)
}

func TestPublishChangesMakesNoCommitForSyncedItems(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)

	result, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: env.revisions(t, "a"), Message: "Nothing"})

	require.NoError(t, err)
	assert.False(t, result.Committed)
	assert.Equal(t, gitsync.ItemOperationUnchanged, result.Items[0].Operation)
	assert.Equal(t, env.baseHead, env.remoteHead(t).Hash)
}

// A publish behind the remote is refused until a pull, after which the same
// revisions publish.
func TestPublishChangesRemoteAheadThenPull(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.writeDAG(t, "a", "steps: [a]\n")
	items := env.revisions(t, "a")
	env.advanceRemote(t)
	advanced := env.remoteHead(t).Hash

	plan, err := env.svc.PlanChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Update a"})
	require.NoError(t, err)
	assert.True(t, plan.Behind)
	assert.Empty(t, plan.RemoteChanged)
	assert.Equal(t, advanced.String(), plan.RemoteCommit)

	_, err = env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Update a"})
	ahead, ok := errors.AsType[*gitsync.RemoteAheadError](err)
	require.True(t, ok, "error = %v", err)
	assert.Equal(t, advanced.String(), ahead.RemoteCommit)
	assertPullExternalCloneAt(t, env.dataDir, env.baseHead)

	_, err = env.svc.Pull(env.ctx)
	require.NoError(t, err)
	result, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Update a"})
	require.NoError(t, err)
	assert.Equal(t, []string{advanced.String()}, parentHashes(env.remoteHead(t)))
	assert.Equal(t, result.Commit, env.remoteHead(t).Hash.String())
}

// A pull keeps a conflict's remote commit while the branch leaves the item
// as the conflict recorded it, so a resolution of the conflict publishes
// after the pull that remote_ahead asks for, as the same call.
func TestPublishChangesResolvesAfterUnrelatedPull(t *testing.T) {
	t.Parallel()

	tests := map[string]func(t *testing.T, env changeSetTest) string{
		"Edit": func(t *testing.T, env changeSetTest) string {
			remote := env.conflict(t)
			env.writeDAG(t, "a", "steps: [merged]\n")
			return remote
		},
		"LocalDeletion": func(t *testing.T, env changeSetTest) string {
			require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "a.yaml")))
			remote := commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yaml", "steps: [remote edit]\n", "remote edit")
			env.push(t)
			_, err := env.svc.Pull(env.ctx)
			require.NoError(t, err)
			return remote.String()
		},
		"RemoteDeletion": func(t *testing.T, env changeSetTest) string {
			env.writeDAG(t, "a", "steps: [local edit]\n")
			remote := removePullExternalTestFile(t, env.seedRepo, "a.yaml", "remove a")
			env.push(t)
			_, err := env.svc.Pull(env.ctx)
			require.NoError(t, err)
			return remote.String()
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newChangeSetTest(t)
			items := []gitsync.ItemRevision{{ID: "a", Resolves: setup(t, env)}}
			items[0].Revision = env.revisions(t, "a")[0].Revision
			change := gitsync.ChangeSet{Items: items, Message: "Settle a"}
			commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "b.yaml", "steps: [b]\n", "edit b")
			env.push(t)
			_, err := env.svc.PublishChanges(env.ctx, change)
			_, ok := errors.AsType[*gitsync.RemoteAheadError](err)
			require.True(t, ok, "error = %v", err)

			_, err = env.svc.Pull(env.ctx)
			require.NoError(t, err)
			_, err = env.svc.PublishChanges(env.ctx, change)

			require.NoError(t, err)
			status, err := env.svc.GetStatus(env.ctx)
			require.NoError(t, err)
			assert.Zero(t, status.Counts.Conflict)
		})
	}
}

// A pull keeps the deletion of a renamed item pending, so the rename that
// remote_ahead refused publishes after the pull it asks for. The remote's
// new file has the renamed item's content, which must not pass for a move
// of the item either.
func TestPublishChangesRenameAfterRemoteAhead(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	require.NoError(t, os.Rename(filepath.Join(env.dagsDir, "a.yaml"), filepath.Join(env.dagsDir, "c.yaml")))
	items := env.revisions(t, "a", "c")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "d.yaml", "steps: []\n", "add d")
	env.push(t)
	_, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Rename a to c"})
	_, ok := errors.AsType[*gitsync.RemoteAheadError](err)
	require.True(t, ok, "error = %v", err)

	_, err = env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(env.dagsDir, "a.yaml"))
	result, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Rename a to c"})

	require.NoError(t, err)
	require.True(t, result.Committed)
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "a.yaml")
	assert.Equal(t, "steps: []\n", pullExternalFileContent(t, env.remoteRepo, "c.yaml"))
}

// The Wiki directory lies in the DAGs directory, which still holds tracked
// files, so a pull keeps the deletion of its last page pending, and the
// deletion that remote_ahead refused publishes after the pull it asks for.
func TestPublishChangesLastWikiPageAfterRemoteAhead(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t, pullExternalTestFile{path: "wiki/home.md", content: "# home\n"})
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "wiki", "home.md")))
	items := env.revisions(t, "wiki/home")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "c.yaml", "steps: []\n", "add c")
	env.push(t)
	_, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Delete home"})
	_, ok := errors.AsType[*gitsync.RemoteAheadError](err)
	require.True(t, ok, "error = %v", err)

	_, err = env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(env.dagsDir, "wiki", "home.md"))
	result, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Delete home"})

	require.NoError(t, err)
	require.True(t, result.Committed)
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "wiki/home.md")
}

// A pull keeps the local deletion of a file the remote edited as a
// conflict, which neither a publish without its resolution nor a delete
// without force pushes over the remote edit.
func TestPullKeepsDeletionOfRemoteEditAsConflict(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "a.yaml")))
	items := env.revisions(t, "a")
	remote := commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yaml", "steps: [remote edit]\n", "remote edit")
	env.push(t)

	result, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, result.Conflicts)
	assert.NoFileExists(t, filepath.Join(env.dagsDir, "a.yaml"))
	// Callers that pin revisions see the conflict it needs resolves for.
	views, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{{Path: "a"}})
	require.NoError(t, err)
	assert.Equal(t, []gitsync.ItemView{{ID: "a", Kind: gitsync.SyncItemKindDAG, Status: gitsync.StatusConflict, Revision: gitsync.RevisionDeleted}}, views)
	diff, err := env.svc.GetSyncItemDiff(env.ctx, "a")
	require.NoError(t, err)
	assert.True(t, diff.Conflict)
	assert.Equal(t, gitsync.StatusMissing, diff.Status)
	assert.Equal(t, remote.String(), diff.RemoteCommit)
	assert.Equal(t, "steps: [remote edit]\n", diff.RemoteContent)
	require.NotNil(t, diff.BaseContent)
	assert.Equal(t, "steps: []\n", *diff.BaseContent)
	// The status counts it as the conflict it is, so the delete of every
	// missing item, which leaves it out, is not offered for it.
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.SummaryConflict, status.Summary)
	assert.Equal(t, 1, status.Counts.Conflict)
	assert.Zero(t, status.Counts.Missing)

	_, err = env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Delete a"})
	conflict, ok := errors.AsType[*gitsync.ConflictError](err)
	require.True(t, ok, "error = %v", err)
	assert.Equal(t, remote.String(), conflict.RemoteCommit)
	require.Error(t, env.svc.Delete(env.ctx, "a", "Delete a", false))
	assert.Equal(t, "steps: [remote edit]\n", pullExternalFileContent(t, env.remoteRepo, "a.yaml"))

	items[0].Resolves = remote.String()
	_, err = env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Delete a"})

	require.NoError(t, err)
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "a.yaml")
}

// A conflict ends when the remote returns to the version last synced. What is
// left is the local edit or deletion, which a discard undoes.
func TestConflictEndsWhenRemoteReverts(t *testing.T) {
	t.Parallel()

	edit := func(t *testing.T, env changeSetTest) { env.writeDAG(t, "a", "steps: [local edit]\n") }
	remoteEdit := func(t *testing.T, env changeSetTest) {
		commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yaml", "steps: [remote edit]\n", "edit a")
	}
	for name, tc := range map[string]struct {
		local, remote func(t *testing.T, env changeSetTest)
		want          gitsync.SyncStatus
	}{
		"Edit": {local: edit, remote: remoteEdit, want: gitsync.StatusModified},
		"EditOfDeleted": {
			local: edit,
			remote: func(t *testing.T, env changeSetTest) {
				removePullExternalTestFile(t, env.seedRepo, "a.yaml", "remove a")
			},
			want: gitsync.StatusModified,
		},
		"Deletion": {
			local: func(t *testing.T, env changeSetTest) {
				require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "a.yaml")))
			},
			remote: remoteEdit,
			want:   gitsync.StatusMissing,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newChangeSetTest(t)
			tc.local(t, env)
			require.Equal(t, tc.want, env.statuses(t, "a")["a"])
			tc.remote(t, env)
			env.push(t)
			result, err := env.svc.Pull(env.ctx)
			require.NoError(t, err)
			require.Equal(t, []string{"a"}, result.Conflicts)

			commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yaml", "steps: []\n", "revert a")
			env.push(t)
			preview, err := env.svc.PreviewPull(env.ctx)
			require.NoError(t, err)
			assert.Equal(t, []gitsync.IncomingItem{{ID: "a"}}, preview.Items)
			result, err = env.svc.Pull(env.ctx)
			require.NoError(t, err)
			require.Empty(t, result.Conflicts)

			diff, err := env.svc.GetSyncItemDiff(env.ctx, "a")
			require.NoError(t, err)
			assert.Equal(t, tc.want, diff.Status)
			assert.False(t, diff.Conflict)
			assert.Equal(t, "steps: []\n", diff.RemoteContent)
			require.NoError(t, env.svc.Discard(env.ctx, "a"))
			assert.Equal(t, "steps: []\n", readPullExternalTestFile(t, filepath.Join(env.dagsDir, "a.yaml")))
		})
	}
}

// The diff of a conflicted item whose file was deleted since the last
// status scan still shows the conflict and its remote version.
func TestSyncItemDiffOfConflictDeletedSinceScan(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	remote := env.conflict(t)
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "a.yaml")))

	diff, err := env.svc.GetSyncItemDiff(env.ctx, "a")

	require.NoError(t, err)
	assert.True(t, diff.Conflict)
	assert.Equal(t, gitsync.StatusMissing, diff.Status)
	assert.Equal(t, remote, diff.RemoteCommit)
	assert.Equal(t, "steps: [remote edit]\n", diff.RemoteContent)
}

// Deleting every missing item from the branch leaves a deletion in
// conflict, which would push the deletion over the branch's newer version.
// c.yaml stays, so the pull keeps the deletions.
func TestDeleteAllMissingLeavesDeletionConflict(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t, pullExternalTestFile{path: "c.yaml", content: "steps: [c]\n"})
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "a.yaml")))
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "b.yaml")))
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yaml", "steps: [remote edit]\n", "remote edit")
	env.push(t)
	_, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)

	deleted, err := env.svc.DeleteAllMissing(env.ctx, "Delete missing")

	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, deleted)
	assert.Equal(t, "steps: [remote edit]\n", pullExternalFileContent(t, env.remoteRepo, "a.yaml"))
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "b.yaml")
}

// A server that cannot publish follows the branch: nothing could publish a
// local deletion, so a pull writes the file back, the branch's newer
// version too, which loses nothing.
func TestPullRestoresDeletionsWhilePushIsOff(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	cfg.PushEnabled = false
	require.NoError(t, env.svc.UpdateConfig(env.ctx, cfg))
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "a.yaml")))
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "b.yaml")))
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yaml", "steps: [remote edit]\n", "remote edit")
	env.push(t)

	preview, err := env.svc.PreviewPull(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, []gitsync.IncomingItem{{ID: "a"}, {ID: "b"}}, preview.Items)

	result, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.Empty(t, result.Conflicts)
	assert.Equal(t, "steps: [remote edit]\n", readPullExternalTestFile(t, filepath.Join(env.dagsDir, "a.yaml")))
	assert.Equal(t, "steps: []\n", readPullExternalTestFile(t, filepath.Join(env.dagsDir, "b.yaml")))
	assert.Equal(t, map[string]gitsync.SyncStatus{"a": gitsync.StatusSynced, "b": gitsync.StatusSynced}, env.statuses(t, "a", "b"))
}

// A DAGs directory that holds no tracked file was lost, as a fresh volume
// beside a kept data directory, rather than emptied file by file. A pull
// writes the branch's files back, as the preview lists them, so a delete
// of every missing item removes nothing from the branch.
func TestPullRestoresLostDAGsDir(t *testing.T) {
	t.Parallel()

	for name, lose := range map[string]func(dir string) error{
		"Absent": os.RemoveAll,
		"RecreatedEmpty": func(dir string) error {
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
			return os.Mkdir(dir, 0o750)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newChangeSetTest(t)
			require.NoError(t, lose(env.dagsDir))

			preview, err := env.svc.PreviewPull(env.ctx)
			require.NoError(t, err)
			assert.Equal(t, []gitsync.IncomingItem{{ID: "a"}, {ID: "b"}}, preview.Items)

			_, err = env.svc.Pull(env.ctx)
			require.NoError(t, err)
			assert.FileExists(t, filepath.Join(env.dagsDir, "a.yaml"))
			assert.FileExists(t, filepath.Join(env.dagsDir, "b.yaml"))
			assert.Equal(t, map[string]gitsync.SyncStatus{"a": gitsync.StatusSynced, "b": gitsync.StatusSynced}, env.statuses(t, "a", "b"))

			deleted, err := env.svc.DeleteAllMissing(env.ctx, "Delete missing")
			require.NoError(t, err)
			assert.Empty(t, deleted)
			assert.Equal(t, "steps: []\n", pullExternalFileContent(t, env.remoteRepo, "a.yaml"))
			assert.Equal(t, "steps: []\n", pullExternalFileContent(t, env.remoteRepo, "b.yaml"))
		})
	}
}

// A file in a folder that cannot be read may still be there: it keeps its
// status, the status names it, and a delete of every missing item leaves it
// on the branch. A file deleted beside it is still deleted from the branch.
func TestDeleteAllMissingKeepsUnreadableFile(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t, pullExternalTestFile{path: "scripts/run.sh", content: "echo run\n"})
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "b.yaml")))
	makeUnreadable(t, filepath.Join(env.dagsDir, "scripts"))

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusSynced, status.Items["scripts/run.sh"].Status)
	assert.Equal(t, gitsync.StatusMissing, status.Items["b"].Status)
	assert.Equal(t, gitsync.SummaryError, status.Summary)
	require.NotNil(t, status.LastError)
	assert.Contains(t, *status.LastError, "scripts/run.sh")

	deleted, err := env.svc.DeleteAllMissing(env.ctx, "Delete missing")

	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, deleted)
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "b.yaml")
	assert.Equal(t, "echo run\n", pullExternalFileContent(t, env.remoteRepo, "scripts/run.sh"))
}

// A delete of every missing item looks at the disk again: the file of an
// item recorded as missing that is back, or that cannot be read, stays on
// the branch, and the item is no longer missing.
func TestDeleteAllMissingRechecksDisk(t *testing.T) {
	t.Parallel()

	for name, after := range map[string]func(t *testing.T, script string){
		"Back": func(*testing.T, string) {},
		"Unreadable": func(t *testing.T, script string) {
			makeUnreadable(t, filepath.Dir(script))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newChangeSetTest(t, pullExternalTestFile{path: "scripts/run.sh", content: "echo run\n"})
			script := filepath.Join(env.dagsDir, "scripts", "run.sh")
			require.NoError(t, os.Remove(script))
			require.Equal(t, gitsync.StatusMissing, env.statuses(t, "scripts/run.sh")["scripts/run.sh"])
			require.NoError(t, os.WriteFile(script, []byte("echo run\n"), 0o600))
			after(t, script)

			deleted, err := env.svc.DeleteAllMissing(env.ctx, "Delete missing")

			require.NoError(t, err)
			assert.Empty(t, deleted)
			assert.Equal(t, env.baseHead, env.remoteHead(t).Hash)
			assert.Equal(t, gitsync.StatusSynced, env.statuses(t, "scripts/run.sh")["scripts/run.sh"])
		})
	}
}

// A DAGs directory that holds none of its synced files may be a disk that
// is not mounted, so a delete of every missing item is refused, and the
// error names the directory. A pull then restores the files, and a delete
// of the items by name still removes them from the branch.
func TestDeleteAllMissingRefusesLostDAGsDir(t *testing.T) {
	t.Parallel()

	for name, then := range map[string]func(t *testing.T, env changeSetTest){
		"Pull": func(t *testing.T, env changeSetTest) {
			_, err := env.svc.Pull(env.ctx)
			require.NoError(t, err)
			assert.Equal(t, map[string]gitsync.SyncStatus{"a": gitsync.StatusSynced, "b": gitsync.StatusSynced}, env.statuses(t, "a", "b"))
			assert.FileExists(t, filepath.Join(env.dagsDir, "a.yaml"))
		},
		"DeleteByName": func(t *testing.T, env changeSetTest) {
			deleted, err := env.svc.DeleteBatch(env.ctx, []string{"a", "b"}, "Delete a and b", false)
			require.NoError(t, err)
			assert.Equal(t, []string{"a", "b"}, deleted)
			assertPullExternalHeadFileMissing(t, env.remoteRepo, "a.yaml")
			assertPullExternalHeadFileMissing(t, env.remoteRepo, "b.yaml")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newChangeSetTest(t)
			require.NoError(t, os.RemoveAll(env.dagsDir))
			require.NoError(t, os.Mkdir(env.dagsDir, 0o750))
			require.Equal(t, map[string]gitsync.SyncStatus{"a": gitsync.StatusMissing, "b": gitsync.StatusMissing}, env.statuses(t, "a", "b"))

			_, err := env.svc.DeleteAllMissing(env.ctx, "Delete missing")

			_, ok := errors.AsType[*gitsync.ValidationError](err)
			require.True(t, ok, "error = %v", err)
			assert.ErrorContains(t, err, env.dagsDir)
			assert.ErrorContains(t, err, "not be mounted")
			assert.Equal(t, env.baseHead, env.remoteHead(t).Hash)
			then(t, env)
		})
	}
}

// dagu_sync reads a file that cannot be read as an error rather than as
// deleted, so a deletion of it does not publish.
func TestPublishChangesRefusesUnreadableFile(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t, pullExternalTestFile{path: "scripts/run.sh", content: "echo run\n"})
	makeUnreadable(t, filepath.Join(env.dagsDir, "scripts"))

	_, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{{Path: "scripts/run.sh"}})
	require.Error(t, err)
	_, err = env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{
		Items:   []gitsync.ItemRevision{{ID: "scripts/run.sh", Revision: gitsync.RevisionDeleted}},
		Message: "Delete run.sh",
	})
	require.Error(t, err)
	assert.Equal(t, env.baseHead, env.remoteHead(t).Hash)
}

// A forced delete looks up the file first: one in a folder that cannot be
// read is refused before anything is pushed, while one that can be found
// but not opened is still deleted.
func TestForcedDeleteLooksUpFile(t *testing.T) {
	t.Parallel()

	for name, deleteScript := range map[string]func(env changeSetTest) error{
		"Delete": func(env changeSetTest) error {
			return env.svc.Delete(env.ctx, "scripts/run.sh", "", true)
		},
		"DeleteBatch": func(env changeSetTest) error {
			_, err := env.svc.DeleteBatch(env.ctx, []string{"scripts/run.sh"}, "", true)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newChangeSetTest(t, pullExternalTestFile{path: "scripts/run.sh", content: "echo run\n"})
			script := filepath.Join(env.dagsDir, "scripts", "run.sh")
			require.NoError(t, os.WriteFile(script, []byte("echo edited\n"), 0o600))
			require.Equal(t, gitsync.StatusModified, env.statuses(t, "scripts/run.sh")["scripts/run.sh"])
			makeUnreadable(t, filepath.Dir(script))

			_, ok := errors.AsType[*gitsync.ValidationError](deleteScript(env))
			require.True(t, ok)
			assert.Equal(t, env.baseHead, env.remoteHead(t).Hash)

			require.NoError(t, os.Chmod(filepath.Dir(script), 0o750))
			makeUnreadable(t, script)
			require.NoError(t, deleteScript(env))
			assertPullExternalHeadFileMissing(t, env.remoteRepo, "scripts/run.sh")
			assert.NoFileExists(t, script)
		})
	}
}

// A directory whose only synced file left cannot be read is no proof that
// its disk is there, so a delete of every missing item is refused. A pull
// then restores the files that are gone and writes over nothing.
func TestDeleteAllMissingRefusesDirWithOnlyUnreadableFile(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t, pullExternalTestFile{path: "scripts/run.sh", content: "echo run\n"})
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "a.yaml")))
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "b.yaml")))
	scripts := filepath.Join(env.dagsDir, "scripts")
	require.NoError(t, os.WriteFile(filepath.Join(scripts, "run.sh"), []byte("echo edited\n"), 0o600))
	makeUnreadable(t, scripts)
	require.Equal(t, map[string]gitsync.SyncStatus{"a": gitsync.StatusMissing, "b": gitsync.StatusMissing}, env.statuses(t, "a", "b"))

	_, err := env.svc.DeleteAllMissing(env.ctx, "Delete missing")

	_, ok := errors.AsType[*gitsync.ValidationError](err)
	require.True(t, ok, "error = %v", err)
	assert.Equal(t, env.baseHead, env.remoteHead(t).Hash)
	_, err = env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(env.dagsDir, "a.yaml"))
	assert.FileExists(t, filepath.Join(env.dagsDir, "b.yaml"))
	require.NoError(t, os.Chmod(scripts, 0o750))
	assert.Equal(t, "echo edited\n", readPullExternalTestFile(t, filepath.Join(scripts, "run.sh")))
}

// The file of a missing item that is back but cannot be opened may hold
// anything: the item is no longer missing, and the status names the file.
func TestStatusNamesMissingFileThatCannotBeOpened(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t, pullExternalTestFile{path: "scripts/run.sh", content: "echo run\n"})
	script := filepath.Join(env.dagsDir, "scripts", "run.sh")
	require.NoError(t, os.Remove(script))
	require.Equal(t, gitsync.StatusMissing, env.statuses(t, "scripts/run.sh")["scripts/run.sh"])
	require.NoError(t, os.WriteFile(script, []byte("echo run\n"), 0o600))
	makeUnreadable(t, script)

	// Each poll names the file while it cannot be read.
	for poll := range 2 {
		status, err := env.svc.GetStatus(env.ctx)

		require.NoError(t, err)
		assert.Equal(t, gitsync.StatusSynced, status.Items["scripts/run.sh"].Status, "poll %d", poll)
		require.NotNil(t, status.LastError, "poll %d", poll)
		assert.Contains(t, *status.LastError, "scripts/run.sh", "poll %d", poll)
	}
}

// An item that left missing while its file could not be read is hashed
// once the file can be read again, rather than trusting a size and time
// recorded before the file was deleted and written again.
func TestUnreadableMissingItemIsHashedLater(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t, pullExternalTestFile{path: "scripts/run.sh", content: "echo run\n"})
	script := filepath.Join(env.dagsDir, "scripts", "run.sh")
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(script, old, old))
	require.Equal(t, gitsync.StatusSynced, env.statuses(t, "scripts/run.sh")["scripts/run.sh"])
	require.NoError(t, os.Remove(script))
	require.Equal(t, gitsync.StatusMissing, env.statuses(t, "scripts/run.sh")["scripts/run.sh"])
	// The same size and modification time as the synced file.
	require.NoError(t, os.WriteFile(script, []byte("echo new\n"), 0o600))
	require.NoError(t, os.Chtimes(script, old, old))
	makeUnreadable(t, filepath.Dir(script))
	require.Equal(t, gitsync.StatusSynced, env.statuses(t, "scripts/run.sh")["scripts/run.sh"])

	require.NoError(t, os.Chmod(filepath.Dir(script), 0o750))

	assert.Equal(t, gitsync.StatusModified, env.statuses(t, "scripts/run.sh")["scripts/run.sh"])
}

// A file whose folder was replaced by a file does not exist: its item is
// missing, a read of it gives the revision deleted, and a delete removes it
// from the branch.
func TestFileUnderReplacedFolderIsGone(t *testing.T) {
	t.Parallel()

	for name, deleteScript := range map[string]func(env changeSetTest) error{
		"Delete": func(env changeSetTest) error {
			return env.svc.Delete(env.ctx, "scripts/run.sh", "", false)
		},
		"DeleteAllMissing": func(env changeSetTest) error {
			_, err := env.svc.DeleteAllMissing(env.ctx, "")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newChangeSetTest(t, pullExternalTestFile{path: "scripts/run.sh", content: "echo run\n"})
			scripts := filepath.Join(env.dagsDir, "scripts")
			require.NoError(t, os.RemoveAll(scripts))
			require.NoError(t, os.WriteFile(scripts, []byte("not a folder\n"), 0o600))

			assert.Equal(t, gitsync.StatusMissing, env.statuses(t, "scripts/run.sh")["scripts/run.sh"])
			assert.Equal(t, gitsync.RevisionDeleted, env.revisions(t, "scripts/run.sh")[0].Revision)
			require.NoError(t, deleteScript(env))
			assertPullExternalHeadFileMissing(t, env.remoteRepo, "scripts/run.sh")
			assert.FileExists(t, scripts)
		})
	}
}

// A pull counts a file under a replaced folder as deleted here, as its
// preview does, so an edit of it on the branch is a conflict.
func TestPullKeepsFileUnderReplacedFolderDeleted(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t, pullExternalTestFile{path: "scripts/run.sh", content: "echo run\n"})
	scripts := filepath.Join(env.dagsDir, "scripts")
	require.NoError(t, os.RemoveAll(scripts))
	require.NoError(t, os.WriteFile(scripts, []byte("not a folder\n"), 0o600))
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "scripts/run.sh", "echo edited\n", "Edit run.sh")
	env.push(t)

	preview, err := env.svc.PreviewPull(env.ctx)
	require.NoError(t, err)
	require.Equal(t, []gitsync.IncomingItem{{ID: "scripts/run.sh", Conflict: true}}, preview.Items)

	result, err := env.svc.Pull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, []string{"scripts/run.sh"}, result.Conflicts)
	assert.Equal(t, "not a folder\n", readPullExternalTestFile(t, scripts))
}

// A pull that restores a file forgets a missing item of the same content,
// as moved, only once the file is written, so a failed restore keeps both.
func TestFailedRestoreKeepsMissingItems(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t,
		pullExternalTestFile{path: "scripts/run.sh", content: "echo run\n"},
		pullExternalTestFile{path: "scripts/jobs/run.sh", content: "echo run\n"},
	)
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	cfg.PushEnabled = false
	require.NoError(t, env.svc.UpdateConfig(env.ctx, cfg))
	scripts := filepath.Join(env.dagsDir, "scripts")
	require.NoError(t, os.RemoveAll(scripts))
	require.NoError(t, os.WriteFile(scripts, []byte("not a folder\n"), 0o600))

	_, err = env.svc.Pull(env.ctx)

	require.Error(t, err)
	assert.Equal(t, map[string]gitsync.SyncStatus{
		"scripts/run.sh":      gitsync.StatusMissing,
		"scripts/jobs/run.sh": gitsync.StatusMissing,
	}, env.statuses(t, "scripts/run.sh", "scripts/jobs/run.sh"))
}

// makeUnreadable takes all permissions from path until the test ends. It
// skips the test on Windows and as root, which reads any file.
func makeUnreadable(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file that the process cannot read")
	}
	require.NoError(t, os.Chmod(path, 0))
	t.Cleanup(func() { _ = os.Chmod(path, 0o750) })
}

// A conflict publishes only with resolves set to its remote commit.
func TestPublishChangesConflictNeedsResolves(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	remoteCommit := env.conflict(t)
	items := env.revisions(t, "a")

	_, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Merge a"})
	conflict, ok := errors.AsType[*gitsync.ConflictError](err)
	require.True(t, ok, "error = %v", err)
	assert.Equal(t, remoteCommit, conflict.RemoteCommit)

	items[0].Resolves = remoteCommit
	result, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Merge a"})

	require.NoError(t, err)
	require.True(t, result.Committed)
	assert.Equal(t, "steps: [local edit]\n", pullExternalFileContent(t, env.remoteRepo, "a.yaml"))
	assert.Equal(t, gitsync.StatusSynced, env.statuses(t, "a")["a"])
}

// A preview names each listed item whose file the branch changed since the
// clone's commit, also one the publish would leave as it is.
func TestPlanChangesNamesRemoteChanges(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.writeDAG(t, "a", "steps: [a]\n")
	items := env.revisions(t, "a", "b")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yaml", "steps: [remote a]\n", "edit a")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "b.yaml", "steps: [remote b]\n", "edit b")
	env.push(t)

	plan, err := env.svc.PlanChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Update a"})

	require.NoError(t, err)
	assert.True(t, plan.Behind)
	assert.Equal(t, []string{"a", "b"}, plan.RemoteChanged)
}

// A push that the remote refuses, as a server-side hook does, is reported
// as refused, and leaves the branch and the item as they were.
func TestPublishChangesReportsRejectedPush(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the refusing hook is a shell script")
	}
	t.Parallel()

	env := newChangeSetTest(t)
	remote, err := env.seedRepo.Remote("upstream")
	require.NoError(t, err)
	hook := filepath.Join(remote.Config().URLs[0], "hooks", "pre-receive")
	require.NoError(t, os.MkdirAll(filepath.Dir(hook), 0o750))
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700))
	env.writeDAG(t, "a", "steps: [a]\n")

	_, err = env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: env.revisions(t, "a"), Message: "Update a"})

	_, rejected := errors.AsType[*gitsync.PushRejectedError](err)
	assert.True(t, rejected, "error = %v", err)
	assert.Equal(t, env.baseHead, env.remoteHead(t).Hash)
	assert.Equal(t, gitsync.StatusModified, env.statuses(t, "a")["a"])
}

// A preview keeps only the sizes of an item over the preview limit, and the
// publish commits the whole file.
func TestPlanChangesLeavesOutLargeContent(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	large := "steps: [a]\n" + strings.Repeat("# padding\n", gitsync.PreviewContentLimit/10)
	env.writeDAG(t, "a", large)
	items := env.revisions(t, "a")

	plan, err := env.svc.PlanChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Update a"})
	require.NoError(t, err)
	require.Len(t, plan.Items, 1)
	item := plan.Items[0]
	assert.Equal(t, int64(len("steps: []\n")), item.BeforeSize)
	assert.Equal(t, int64(len(large)), item.AfterSize)
	assert.Nil(t, item.Before)
	assert.Nil(t, item.After)

	_, err = env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Update a"})
	require.NoError(t, err)
	assert.Equal(t, large, pullExternalFileContent(t, env.remoteRepo, "a.yaml"))
}

func TestDiscardItemsTakesRemoteVersionOfConflict(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.conflict(t)
	items := env.revisions(t, "a")

	planned, err := env.svc.DiscardItems(env.ctx, items, true)
	require.NoError(t, err)
	require.Len(t, planned, 1)
	assert.Equal(t, gitsync.ItemOperationRestore, planned[0].Operation)
	assert.Equal(t, "steps: [remote edit]\n", string(planned[0].After))
	assert.Equal(t, "steps: [local edit]\n", readPullExternalTestFile(t, filepath.Join(env.dagsDir, "a.yaml")))

	_, err = env.svc.DiscardItems(env.ctx, items, false)

	require.NoError(t, err)
	assert.Equal(t, "steps: [remote edit]\n", readPullExternalTestFile(t, filepath.Join(env.dagsDir, "a.yaml")))
	assert.Equal(t, gitsync.StatusSynced, env.statuses(t, "a")["a"])
}

type changeSetTest struct {
	*pullExternalPushTest
}

// newChangeSetTest syncs a.yaml, b.yaml, and the extra files.
func newChangeSetTest(t *testing.T, extra ...pullExternalTestFile) changeSetTest {
	t.Helper()
	return changeSetTest{newPullExternalPushTest(t, append([]pullExternalTestFile{
		{path: "a.yaml", content: "steps: []\n"},
		{path: "b.yaml", content: "steps: []\n"},
	}, extra...))}
}

func (e changeSetTest) writeDAG(t *testing.T, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(e.dagsDir, name+".yaml"), []byte(content), 0600))
}

// revisions returns the items ids as they are now, in the order of ids.
func (e changeSetTest) revisions(t *testing.T, ids ...string) []gitsync.ItemRevision {
	t.Helper()
	selectors := make([]gitsync.ItemSelector, len(ids))
	for i, id := range ids {
		selectors[i] = gitsync.ItemSelector{Path: id}
	}
	views, err := e.svc.Items(e.ctx, selectors)
	require.NoError(t, err)
	require.Len(t, views, len(ids))
	items := make([]gitsync.ItemRevision, len(views))
	for i, view := range views {
		items[i] = gitsync.ItemRevision{ID: view.ID, Revision: view.Revision}
	}
	return items
}

func (e changeSetTest) statuses(t *testing.T, ids ...string) map[string]gitsync.SyncStatus {
	t.Helper()
	status, err := e.svc.GetStatus(e.ctx)
	require.NoError(t, err)
	out := make(map[string]gitsync.SyncStatus, len(ids))
	for _, id := range ids {
		require.Contains(t, status.Items, id)
		out[id] = status.Items[id].Status
	}
	return out
}

func (e changeSetTest) remoteHead(t *testing.T) *object.Commit {
	t.Helper()
	head, err := e.remoteRepo.Head()
	require.NoError(t, err)
	commit, err := e.remoteRepo.CommitObject(head.Hash())
	require.NoError(t, err)
	return commit
}

// conflict edits a.yaml locally and on the remote, pulls, and returns the
// remote commit of the conflict.
func (e changeSetTest) conflict(t *testing.T) string {
	t.Helper()
	e.writeDAG(t, "a", "steps: [local edit]\n")
	remote := commitPullExternalTestFile(t, e.seedRepo, e.seedPath, "a.yaml", "steps: [remote edit]\n", "remote edit")
	e.push(t)
	result, err := e.svc.Pull(e.ctx)
	require.NoError(t, err)
	require.Contains(t, result.Conflicts, "a")
	return remote.String()
}

// push sends the seed repository's commits to the remote.
func (e changeSetTest) push(t *testing.T) {
	t.Helper()
	require.NoError(t, e.seedRepo.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs:   []gitconfig.RefSpec{"refs/heads/main:refs/heads/main"},
	}))
}

// service returns another service of the test's configuration over
// dagsDir and dataDir.
func (e changeSetTest) service(t *testing.T, dagsDir, dataDir string, opts ...gitsync.ServiceOption) gitsync.Service {
	t.Helper()
	cfg, err := e.svc.GetConfig(e.ctx)
	require.NoError(t, err)
	return gitsync.NewService(cfg, dagsDir, filepath.Join(dagsDir, "wiki"), e.calendarsDir, dataDir, opts...)
}

func parentHashes(commit *object.Commit) []string {
	parents := make([]string, len(commit.ParentHashes))
	for i, hash := range commit.ParentHashes {
		parents[i] = hash.String()
	}
	return parents
}

// A pull keeps a local edit that differs from the remote, and a local
// deletion of a file the remote changed, as conflicts.
func TestPreviewPullMarksConflicts(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.writeDAG(t, "a", "steps: [local edit]\n")
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "b.yaml")))
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yaml", "steps: [remote edit]\n", "remote edit")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "b.yaml", "steps: [remote]\n", "remote b")
	env.push(t)

	preview, err := env.svc.PreviewPull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, env.baseHead.String(), preview.HeadCommit)
	assert.Equal(t, env.remoteHead(t).Hash.String(), preview.RemoteCommit)
	assert.ElementsMatch(t, []gitsync.IncomingItem{{ID: "a", Conflict: true}, {ID: "b", Conflict: true}}, preview.Items)
	result, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"a", "b"}, result.Conflicts)
	assert.NoFileExists(t, filepath.Join(env.dagsDir, "b.yaml"))
}

// A pull writes a file of the branch that no local item records even when
// the branch has not moved, and leaves a local deletion pending, so the
// preview lists the first alone. c.yaml stays, so the pull keeps the
// deletion.
func TestPreviewPullListsMissingFiles(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t, pullExternalTestFile{path: "c.yaml", content: "steps: [c]\n"})
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "a.yaml")))
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "b.yaml")))
	env.statuses(t, "a", "b")
	_, err := env.svc.Forget(env.ctx, []string{"b"})
	require.NoError(t, err)

	preview, err := env.svc.PreviewPull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, preview.HeadCommit, preview.RemoteCommit)
	assert.Equal(t, []gitsync.IncomingItem{{ID: "b"}}, preview.Items)
	_, err = env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(env.dagsDir, "a.yaml"))
	assert.FileExists(t, filepath.Join(env.dagsDir, "b.yaml"))
}

// Only a pull clones the branch, so a preview before the first pull leaves
// no clone that a publish could use.
func TestPreviewPullBeforeFirstPull(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	dataDir := filepath.Join(t.TempDir(), "data")
	fresh := env.service(t, filepath.Join(t.TempDir(), "dags"), dataDir)

	preview, err := fresh.PreviewPull(env.ctx)

	require.NoError(t, err)
	assert.True(t, preview.FirstPull)
	assert.Empty(t, preview.Items)
	assert.NoDirExists(t, filepath.Join(dataDir, "gitsync", "repo"))
}

// A first pull that cloned the branch and then failed synced nothing, so
// the next pull still takes every file, as the preview says.
func TestPreviewPullAfterFailedFirstPull(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	// A branch with both Wiki folders fails a pull right after its clone.
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "wiki/home.md", "# Home\n", "add wiki")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "docs/home.md", "# Home\n", "add docs")
	env.push(t)
	fresh := env.service(t, filepath.Join(t.TempDir(), "dags"), filepath.Join(t.TempDir(), "data"))
	_, err := fresh.Pull(env.ctx)
	require.ErrorContains(t, err, "Wiki directories")

	preview, err := fresh.PreviewPull(env.ctx)

	require.NoError(t, err)
	assert.True(t, preview.FirstPull)
}

// A first pull that cloned and then failed synced nothing, so the clone is
// no base for a publish or a discard yet: a publish there would replace a
// branch file that this server never pulled, without a conflict.
func TestChangesWaitForFirstPull(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	// A DAG under both extensions fails a pull right after its clone.
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yml", "steps: []\n", "add a.yml")
	env.push(t)
	dagsDir := filepath.Join(t.TempDir(), "dags")
	fresh := env.service(t, dagsDir, filepath.Join(t.TempDir(), "data"))
	_, err := fresh.Pull(env.ctx)
	require.Error(t, err)
	require.NoError(t, os.MkdirAll(dagsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "b.yaml"), []byte("steps: [local]\n"), 0o600))
	views, err := fresh.Items(env.ctx, []gitsync.ItemSelector{{Path: "b"}})
	require.NoError(t, err)
	items := []gitsync.ItemRevision{{ID: "b", Revision: views[0].Revision}}

	_, err = fresh.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Add b"})
	require.ErrorIs(t, err, gitsync.ErrPullPending)
	_, err = fresh.GetStatus(env.ctx)
	require.NoError(t, err)
	_, err = fresh.Publish(env.ctx, "b", "Add b", true)
	require.ErrorIs(t, err, gitsync.ErrPullPending)
	_, err = fresh.DiscardItems(env.ctx, items, true)
	require.ErrorIs(t, err, gitsync.ErrPullPending)

	assert.Equal(t, "steps: []\n", pullExternalFileContent(t, env.remoteRepo, "b.yaml"))
}

// failPull edits a.yaml and b.yaml on the remote, and makes a pull of them
// fail after it handled both: a directory is where z.yaml goes. It returns
// the remote commit, and a function that lets the next pull through.
func (e changeSetTest) failPull(t *testing.T) (remote string, unblock func()) {
	t.Helper()
	commitPullExternalTestFile(t, e.seedRepo, e.seedPath, "a.yaml", "steps: [remote a]\n", "remote a")
	commitPullExternalTestFile(t, e.seedRepo, e.seedPath, "b.yaml", "steps: [remote b]\n", "remote b")
	commit := commitPullExternalTestFile(t, e.seedRepo, e.seedPath, "z.yaml", "steps: [z]\n", "add z")
	e.push(t)
	blocker := filepath.Join(e.dagsDir, "z.yaml")
	require.NoError(t, os.MkdirAll(blocker, 0o750))
	_, err := e.svc.Pull(e.ctx)
	require.Error(t, err)
	return commit.String(), func() { require.NoError(t, os.Remove(blocker)) }
}

// A pull that failed on the way settled nothing, so what the remote changed
// is still news: every change of the remote is refused until a pull
// finishes, and none replaces the remote's version.
func TestChangesAfterFailedPull(t *testing.T) {
	t.Parallel()

	changes := map[string]func(t *testing.T, env changeSetTest) error{
		"PublishChanges": func(t *testing.T, env changeSetTest) error {
			_, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: env.revisions(t, "a"), Message: "Update a"})
			ahead, ok := errors.AsType[*gitsync.RemoteAheadError](err)
			require.True(t, ok, "error = %v", err)
			assert.Equal(t, env.remoteHead(t).Hash.String(), ahead.RemoteCommit)
			return err
		},
		"Publish": func(_ *testing.T, env changeSetTest) error {
			_, err := env.svc.Publish(env.ctx, "a", "", true)
			return err
		},
		"PublishAll": func(_ *testing.T, env changeSetTest) error {
			_, err := env.svc.PublishAll(env.ctx, "", []string{"a"}, nil)
			return err
		},
		"Delete": func(_ *testing.T, env changeSetTest) error {
			return env.svc.Delete(env.ctx, "a", "", true)
		},
		"DeleteBatch": func(_ *testing.T, env changeSetTest) error {
			_, err := env.svc.DeleteBatch(env.ctx, []string{"a"}, "", true)
			return err
		},
		"DeleteAllMissing": func(t *testing.T, env changeSetTest) error {
			require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "a.yaml")))
			env.statuses(t, "a")
			_, err := env.svc.DeleteAllMissing(env.ctx, "")
			return err
		},
		"Move": func(_ *testing.T, env changeSetTest) error {
			return moveError(env.svc.Move(env.ctx, "a", "c", "", true))
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newChangeSetTest(t)
			env.writeDAG(t, "a", "steps: [local a]\n")
			// Both extensions of one DAG fail a pull before it reads any item.
			commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yaml", "steps: [remote a]\n", "remote a")
			commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "b.yml", "steps: []\n", "add b.yml")
			env.push(t)
			_, err := env.svc.Pull(env.ctx)
			require.Error(t, err)
			require.Equal(t, gitsync.StatusModified, env.statuses(t, "a")["a"])

			require.ErrorIs(t, change(t, env), gitsync.ErrNetworkError)

			assert.Equal(t, "steps: [remote a]\n", pullExternalFileContent(t, env.remoteRepo, "a.yaml"))
		})
	}
}

// Previews after a failed pull compare with the last pull that finished.
func TestPreviewsAfterFailedPull(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.writeDAG(t, "a", "steps: [local a]\n")
	remote, unblock := env.failPull(t)
	unblock()

	plan, err := env.svc.PlanChanges(env.ctx, gitsync.ChangeSet{
		Items:   []gitsync.ItemRevision{{ID: "a", Revision: env.revisions(t, "a")[0].Revision, Resolves: remote}},
		Message: "Update a",
	})
	require.NoError(t, err)
	assert.True(t, plan.Behind)
	assert.Equal(t, []string{"a"}, plan.RemoteChanged)

	preview, err := env.svc.PreviewPull(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, env.baseHead.String(), preview.HeadCommit)
	assert.Contains(t, preview.Items, gitsync.IncomingItem{ID: "z"})
}

// A discard restores the version that the item's state names, which a pull
// that failed later may have brought.
func TestDiscardAfterFailedPull(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.writeDAG(t, "a", "steps: [local a]\n")
	_, unblock := env.failPull(t)
	env.writeDAG(t, "b", "steps: [local b]\n")

	_, err := env.svc.DiscardItems(env.ctx, env.revisions(t, "a"), false)
	require.NoError(t, err)
	require.NoError(t, env.svc.Discard(env.ctx, "b"))
	restored := func() {
		for _, name := range []string{"a", "b"} {
			assert.Equal(t, "steps: [remote "+name+"]\n", readPullExternalTestFile(t, filepath.Join(env.dagsDir, name+".yaml")))
		}
	}
	restored()

	unblock()
	_, err = env.svc.Pull(env.ctx)
	require.NoError(t, err)
	restored()
}

// A process killed during a publish leaves its files, or its commit, in the
// clone. The next operation starts without them.
func TestInterruptedPublish(t *testing.T) {
	t.Parallel()

	interruptions := map[string]func(t *testing.T, repo *git.Repository, clone string){
		"WhileStaging": func(t *testing.T, _ *git.Repository, clone string) {
			require.NoError(t, os.WriteFile(filepath.Join(clone, "a.yaml"), []byte("steps: [local a]\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(clone, "new.yaml"), []byte("steps: [new]\n"), 0o600))
		},
		"BeforePush": func(t *testing.T, repo *git.Repository, clone string) {
			commitPullExternalTestFile(t, repo, clone, "a.yaml", "steps: [local a]\n", "unpushed")
		},
	}
	for name, interrupt := range interruptions {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			setup := func(t *testing.T) changeSetTest {
				env := newChangeSetTest(t)
				env.writeDAG(t, "a", "steps: [local a]\n")
				clone := filepath.Join(env.dataDir, "gitsync", "repo")
				repo, err := git.PlainOpen(clone)
				require.NoError(t, err)
				interrupt(t, repo, clone)
				env.svc = env.service(t, env.dagsDir, env.dataDir)
				return env
			}

			t.Run("ThenPublish", func(t *testing.T) {
				t.Parallel()

				env := setup(t)
				_, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: env.revisions(t, "a"), Message: "Update a"})
				require.NoError(t, err)

				head := env.remoteHead(t)
				assert.Equal(t, []string{env.baseHead.String()}, parentHashes(head))
				assertPullExternalHeadFileMissing(t, env.remoteRepo, "new.yaml")
				assertPullExternalCloneAt(t, env.dataDir, head.Hash)
			})

			t.Run("ThenPull", func(t *testing.T) {
				t.Parallel()

				env := setup(t)
				env.advanceRemote(t)
				_, err := env.svc.Pull(env.ctx)
				require.NoError(t, err)

				assertPullExternalCloneAt(t, env.dataDir, env.remoteHead(t).Hash)
				assert.Equal(t, gitsync.StatusModified, env.statuses(t, "a")["a"])
			})
		})
	}
}

// A discard checks every listed item again while the DAG files are locked
// for its writes, so a save of a listed synced DAG that lands before the
// locks leaves every file as it is.
func TestDiscardItemsRechecksEveryItemUnderLocks(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.writeDAG(t, "a", "steps: [local edit]\n")
	items := env.revisions(t, "a", "b")
	saveB := func(_ context.Context, _ []string, fn func() error) error {
		env.writeDAG(t, "b", "steps: [saved meanwhile]\n")
		return fn()
	}
	svc := env.service(t, env.dagsDir, env.dataDir, gitsync.WithDAGFileLocks(saveB))

	_, err := svc.DiscardItems(env.ctx, items, false)

	stale, ok := errors.AsType[*gitsync.StaleRevisionError](err)
	require.True(t, ok, "error = %v", err)
	require.Len(t, stale.Items, 1)
	assert.Equal(t, "b", stale.Items[0].ID)
	assert.Equal(t, "steps: [local edit]\n", readPullExternalTestFile(t, filepath.Join(env.dagsDir, "a.yaml")))
}

// A conflict whose file is deleted and written again still publishes only
// with its resolution.
func TestPublishChangesConflictSurvivesDeleteAndRecreate(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.conflict(t)
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "a.yaml")))
	require.Equal(t, gitsync.StatusMissing, env.statuses(t, "a")["a"])
	env.writeDAG(t, "a", "steps: [rewritten after delete]\n")
	require.Equal(t, gitsync.StatusConflict, env.statuses(t, "a")["a"])

	_, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: env.revisions(t, "a"), Message: "Rewrite a"})

	_, ok := errors.AsType[*gitsync.ConflictError](err)
	require.True(t, ok, "error = %v", err)
	assert.Equal(t, "steps: [remote edit]\n", pullExternalFileContent(t, env.remoteRepo, "a.yaml"))
}

// A folder selector lists the items under that folder alone, including
// local files that no status read has recorded.
func TestItemsTreeListsOneFolder(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	for _, name := range []string{"review", "other"} {
		dir := filepath.Join(env.dagsDir, "skills", name)
		require.NoError(t, os.MkdirAll(dir, 0750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\n---\n"), 0600))
	}

	views, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{{Kind: gitsync.SyncItemKindSkill, Path: "review", Tree: true}})

	require.NoError(t, err)
	require.Len(t, views, 1)
	assert.Equal(t, "skills/review/SKILL.md", views[0].ID)
	assert.Equal(t, gitsync.StatusUntracked, views[0].Status)
}

// A new file of the DAG directory is an item by its path, before a status
// read records it, so a publish takes it by the ID that its path gives: a
// script keeps its name, and a DAG in a folder drops its extension.
func TestPublishChangesNewFilesByPath(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	writeDAGsFile(t, env.dagsDir, "scripts/load.sh", "#!/bin/sh\n")
	writeDAGsFile(t, env.dagsDir, "scripts/deploy.yaml", "steps: []\n")

	views, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{
		{Kind: gitsync.SyncItemKindFile, Path: "scripts/load.sh"},
		{Kind: gitsync.SyncItemKindFile, Path: "scripts/deploy.yaml"},
	})
	require.NoError(t, err)
	require.Len(t, views, 2)
	assert.Equal(t, "scripts/load.sh", views[0].ID)
	assert.Equal(t, gitsync.SyncItemKindFile, views[0].Kind)
	assert.Equal(t, "scripts/deploy", views[1].ID)
	assert.Equal(t, gitsync.SyncItemKindDAG, views[1].Kind)
	items := make([]gitsync.ItemRevision, len(views))
	for i, view := range views {
		assert.Equal(t, gitsync.StatusUntracked, view.Status)
		items[i] = gitsync.ItemRevision{ID: view.ID, Revision: view.Revision}
	}

	result, err := env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{Items: items, Message: "Add the deploy DAG"})

	require.NoError(t, err)
	require.True(t, result.Committed)
	assert.Equal(t, "#!/bin/sh\n", pullExternalFileContent(t, env.remoteRepo, "scripts/load.sh"))
	assert.Equal(t, "steps: []\n", pullExternalFileContent(t, env.remoteRepo, "scripts/deploy.yaml"))
}

// A new file that a .gitignore ignores is no item, also when a status
// recorded it before the .gitignore did.
func TestItemsLeavesOutIgnoredNewFile(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		rel, id string
		// readStatus reads the status between the write of the file and that
		// of the .gitignore.
		readStatus bool
	}{
		"NotRecorded":      {rel: "out/report.csv", id: "out/report.csv"},
		"RecordedByStatus": {rel: "report.yaml", id: "report", readStatus: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newChangeSetTest(t)
			writeDAGsFile(t, env.dagsDir, tt.rel, "steps: []\n")
			if tt.readStatus {
				_, err := env.svc.GetStatus(env.ctx)
				require.NoError(t, err)
			}
			writeDAGsFile(t, env.dagsDir, ".gitignore", tt.rel+"\n")

			views, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{{Kind: gitsync.SyncItemKindFile, Path: tt.rel}})

			require.NoError(t, err)
			assert.Empty(t, views)
			_, err = env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{
				Items:   []gitsync.ItemRevision{{ID: tt.id, Revision: "sha256:any"}},
				Message: "Add the report",
			})
			assert.True(t, gitsync.IsDAGNotFound(err), "error = %v", err)
		})
	}
}

// A file whose item ID is that of another file gets no item of the other
// file, and the error names both, also when the other file is selected too.
func TestItemsRefusesFileOfAnotherItem(t *testing.T) {
	t.Parallel()

	tests := map[string][]string{
		"Alone":              {"scripts/deploy"},
		"BeforeTheOtherFile": {"scripts/deploy", "scripts/deploy.yaml"},
	}
	for name, paths := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := newChangeSetTest(t)
			writeDAGsFile(t, env.dagsDir, "scripts/deploy.yaml", "steps: []\n")
			writeDAGsFile(t, env.dagsDir, "scripts/deploy", "#!/bin/sh\n")
			var selectors []gitsync.ItemSelector
			for _, path := range paths {
				selectors = append(selectors, gitsync.ItemSelector{Kind: gitsync.SyncItemKindFile, Path: path})
			}

			_, err := env.svc.Items(env.ctx, selectors)

			require.Error(t, err)
			assert.Contains(t, err.Error(), "scripts/deploy.yaml")
			assert.Contains(t, err.Error(), "scripts/deploy ")
		})
	}
}

// A DAG selector gives no item of another file with the ID of the DAG, such
// as a script left beside a new DAG that was deleted.
func TestItemsGivesDAGSelectorNoFile(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	writeDAGsFile(t, env.dagsDir, "deploy", "#!/bin/sh\n")

	views, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{{Kind: gitsync.SyncItemKindDAG, Path: "deploy"}})

	require.NoError(t, err)
	assert.Empty(t, views)
}

// writeDAGsFile writes content at rel of the DAG directory dagsDir.
func writeDAGsFile(t *testing.T, dagsDir, rel, content string) {
	t.Helper()
	full := filepath.Join(dagsDir, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0750))
	require.NoError(t, os.WriteFile(full, []byte(content), 0600))
}
