// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/gitsync"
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

func newChangeSetTest(t *testing.T) changeSetTest {
	t.Helper()
	return changeSetTest{newPullExternalPushTest(t, []pullExternalTestFile{
		{path: "a.yaml", content: "steps: []\n"},
		{path: "b.yaml", content: "steps: []\n"},
	})}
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
	require.NoError(t, e.seedRepo.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs:   []gitconfig.RefSpec{"refs/heads/main:refs/heads/main"},
	}))
	result, err := e.svc.Pull(e.ctx)
	require.NoError(t, err)
	require.Contains(t, result.Conflicts, "a")
	return remote.String()
}

func parentHashes(commit *object.Commit) []string {
	parents := make([]string, len(commit.ParentHashes))
	for i, hash := range commit.ParentHashes {
		parents[i] = hash.String()
	}
	return parents
}

func TestPreviewPullMarksConflicts(t *testing.T) {
	t.Parallel()

	env := newChangeSetTest(t)
	env.writeDAG(t, "a", "steps: [local edit]\n")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "a.yaml", "steps: [remote edit]\n", "remote edit")
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, "b.yaml", "steps: [remote]\n", "remote b")
	require.NoError(t, env.seedRepo.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs:   []gitconfig.RefSpec{"refs/heads/main:refs/heads/main"},
	}))

	preview, err := env.svc.PreviewPull(env.ctx)

	require.NoError(t, err)
	assert.Equal(t, env.baseHead.String(), preview.HeadCommit)
	assert.Equal(t, env.remoteHead(t).Hash.String(), preview.RemoteCommit)
	assert.ElementsMatch(t, []gitsync.IncomingItem{{ID: "a", Conflict: true}, {ID: "b"}}, preview.Items)
	assert.Equal(t, "steps: []\n", readPullExternalTestFile(t, filepath.Join(env.dagsDir, "b.yaml")))
}
