// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	filedag "github.com/dagucloud/dagu/v3/internal/persis/file/dag"
	filewiki "github.com/dagucloud/dagu/v3/internal/persis/file/wiki"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/testutil"
)

// An agent writes a DAG, publishes the items the write returned, and the
// commit carries the server's trailers. A second publish of the revision
// it read after another write is refused.
func TestSyncToolPublishesChangedDAG(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))
	spec := "steps:\n  - run: echo changed\n"

	changed := callTool(t, ctx, session, toolChange, map[string]any{"type": changeTypeUpsertDAG, "name": "etl", "spec": spec, "mode": changeModeApply})
	require.False(t, changed.IsError, structuredJSON(t, changed))
	items := gitItems(t, changed)
	require.Len(t, items, 1)
	assert.Equal(t, "etl", items[0]["id"])
	assert.Equal(t, string(gitsync.StatusModified), items[0]["status"])
	publish := map[string]any{
		"action":  syncActionPublish,
		"items":   items, // as dagu_change returned them, with status
		"message": "Update etl",
	}

	preview := callTool(t, ctx, session, toolSync, publish)
	require.False(t, preview.IsError, structuredJSON(t, preview))
	assert.Contains(t, structuredMap(t, preview)["diff"], "+  - run: echo changed")
	assert.Equal(t, env.baseHead, env.remoteHead(t).Hash)

	publish["mode"] = syncModeApply
	applied := callTool(t, ctx, session, toolSync, publish)
	require.False(t, applied.IsError, structuredJSON(t, applied))
	head := env.remoteHead(t)
	assert.Equal(t, head.Hash.String(), structuredMap(t, applied)["commit"])
	assert.Equal(t, "Update etl\n\nDagu-Via: mcp (dagu-mcp-test)\n", head.Message)
	file, err := head.File("etl.yaml")
	require.NoError(t, err)
	content, err := file.Contents()
	require.NoError(t, err)
	assert.Equal(t, spec, content)

	status := callTool(t, ctx, session, toolRead, map[string]any{"target": readTargetSync})
	require.False(t, status.IsError, structuredJSON(t, status))
	assert.Empty(t, structuredMap(t, status)["data"].(map[string]any)["items"])

	callTool(t, ctx, session, toolChange, map[string]any{"type": changeTypeUpsertDAG, "name": "etl", "spec": spec + "  - run: echo again\n", "mode": changeModeApply})
	stale := callTool(t, ctx, session, toolSync, publish)
	require.True(t, stale.IsError)
	assert.Equal(t, syncErrorStaleRevision, structuredMap(t, stale)["code"])
	assert.Equal(t, head.Hash, env.remoteHead(t).Hash)
}

// A Wiki folder rename returns the items it moved, and leaves out the pages
// deleted under the folder before it, a deletion in conflict too, so a
// publish of its items moves the folder and leaves those deletions to a
// decision of their own.
func TestSyncToolPublishesWikiFolderRename(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))
	guides := filepath.Join(env.dagsDir, "wiki", "guides")
	require.NoError(t, os.Remove(filepath.Join(guides, "old.md")))
	require.NoError(t, os.Remove(filepath.Join(guides, "stale.md")))
	env.commitSeed(t, "wiki/guides/stale.md", "# stale, edited\n")
	env.pushSeed(t)
	pulled := callTool(t, ctx, session, toolSync, map[string]any{"action": syncActionPull, "mode": syncModeApply})
	require.False(t, pulled.IsError, structuredJSON(t, pulled))

	renamed := callTool(t, ctx, session, toolChange, changeInput{
		Type: changeTypeRenameWikiPage, Path: "guides", NewPath: "handbook", Mode: changeModeApply,
	})
	require.False(t, renamed.IsError, structuredJSON(t, renamed))
	items := gitItems(t, renamed)
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item["id"].(string)
	}
	assert.ElementsMatch(t, []string{"wiki/guides/deploy", "wiki/handbook/deploy"}, ids)

	published := callTool(t, ctx, session, toolSync, map[string]any{
		"action": syncActionPublish, "items": items, "message": "Move guides", "mode": syncModeApply,
	})
	require.False(t, published.IsError, structuredJSON(t, published))
	head := env.remoteHead(t)
	for path, kept := range map[string]bool{
		"wiki/handbook/deploy.md": true,
		"wiki/guides/deploy.md":   false,
		"wiki/guides/old.md":      true,
		"wiki/guides/stale.md":    true,
	} {
		_, err := head.File(path)
		assert.Equal(t, kept, err == nil, path)
	}
}

// A page of target=sync starts after the last item of the page before, so
// publishing that page's items does not skip the next one.
func TestSyncReadPagesPastPublishedItems(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "etl.yaml"), []byte("steps: []\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, "wiki", "guides", "deploy.md"), []byte("# deploy, edited\n"), 0o600))
	page := func(cursor string) map[string]any {
		t.Helper()
		result := callTool(t, ctx, session, toolRead, map[string]any{"target": readTargetSync, "limit": 1, "cursor": cursor})
		require.False(t, result.IsError, structuredJSON(t, result))
		return structuredMap(t, result)["data"].(map[string]any)
	}

	first := page("")
	items := first["items"].([]any)
	require.Len(t, items, 1)
	assert.Equal(t, "etl", items[0].(map[string]any)["id"])
	published := callTool(t, ctx, session, toolSync, map[string]any{
		"action": syncActionPublish, "items": items, "message": "Update etl", "mode": syncModeApply,
	})
	require.False(t, published.IsError, structuredJSON(t, published))

	next := page(first["nextCursor"].(string))
	items = next["items"].([]any)
	require.Len(t, items, 1)
	assert.Equal(t, "wiki/guides/deploy", items[0].(map[string]any)["id"])
}

func TestSyncToolRefusesInvalidInput(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	session := connectTestClient(t, ctx, NewServer(nil))
	item := []map[string]any{{"id": "etl", "revision": "r"}}
	tests := []struct {
		name  string
		input map[string]any
		field string
	}{
		{name: "NoAction", input: map[string]any{}, field: syncFieldAction},
		{name: "PublishWithoutMessage", input: map[string]any{"action": syncActionPublish, "items": item}, field: syncFieldMessage},
		{name: "PublishWithoutItems", input: map[string]any{"action": syncActionPublish, "message": "m"}, field: syncFieldItems},
		{name: "PullWithItems", input: map[string]any{"action": syncActionPull, "items": item}, field: syncFieldItems},
		{name: "DiscardWithMessage", input: map[string]any{"action": syncActionDiscard, "items": item, "message": "m"}, field: syncFieldMessage},
		{name: "DiscardWithResolves", input: map[string]any{"action": syncActionDiscard, "items": []map[string]any{{"id": "etl", "revision": "r", "resolves": "c"}}}, field: syncFieldItems},
		{name: "ItemWithoutRevision", input: map[string]any{"action": syncActionDiscard, "items": []map[string]any{{"id": "etl"}}}, field: syncFieldItems},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := callTool(t, ctx, session, toolSync, tt.input)

			require.True(t, result.IsError)
			assert.Equal(t, syncErrorInvalidToolInput, structuredMap(t, result)["code"])
			assert.Equal(t, tt.field, structuredMap(t, result)["field"])
		})
	}
}

// Before the first pull there is no clone to publish from or restore
// from, so the call asks for a pull rather than failing as internal.
func TestSyncToolAsksForFirstPull(t *testing.T) {
	t.Parallel()

	for _, action := range []string{syncActionPublish, syncActionDiscard} {
		got := classifySyncToolError(syncInput{Action: action}, gitsync.ErrRepoNotCloned)
		assert.Equal(t, syncErrorPullPending, got.Code, action)
	}
}

// A preview names an item too large to diff with its sizes instead of
// diffing it.
func TestUnifiedDiffsSkipsLargeItems(t *testing.T) {
	t.Parallel()

	diff, truncated := unifiedDiffs([]gitsync.PlannedItem{{
		ItemView:   gitsync.ItemView{ID: "etl"},
		Operation:  gitsync.ItemOperationWrite,
		BeforeSize: 5,
		AfterSize:  gitsync.PreviewContentLimit + 1,
	}})

	assert.False(t, truncated)
	assert.Equal(t, fmt.Sprintf("Item etl: write, too large to diff (5 bytes before, %d after)\n", gitsync.PreviewContentLimit+1), diff)
}

type syncToolTest struct {
	api        *frontendapi.API
	audit      *memoryAuditStore
	remoteRepo *git.Repository
	seedRepo   *git.Repository
	seedPath   string
	dagsDir    string
	baseHead   plumbing.Hash
}

// newSyncToolTest returns an API whose DAGs and Wiki git sync tracks in a
// fresh remote that holds etl.yaml and the Wiki pages guides/deploy,
// guides/old, and guides/stale.
func newSyncToolTest(t *testing.T) syncToolTest {
	t.Helper()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote.git")
	remoteRepo, err := git.PlainInit(remotePath, true)
	require.NoError(t, err)
	require.NoError(t, remoteRepo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("main"))))

	seedPath := filepath.Join(root, "seed")
	seedRepo, err := git.PlainInit(seedPath, false)
	require.NoError(t, err)
	require.NoError(t, seedRepo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("main"))))
	_, err = seedRepo.CreateRemote(&gitconfig.RemoteConfig{Name: "origin", URLs: []string{remotePath}})
	require.NoError(t, err)
	env := syncToolTest{remoteRepo: remoteRepo, seedRepo: seedRepo, seedPath: seedPath, dagsDir: filepath.Join(root, "dags")}
	for _, page := range []string{"deploy", "old", "stale"} {
		env.commitSeed(t, "wiki/guides/"+page+".md", "# "+page+"\n")
	}
	env.baseHead = env.commitSeed(t, "etl.yaml", "steps:\n  - run: echo hello\n")
	env.pushSeed(t)

	wikiDir := filepath.Join(env.dagsDir, "wiki")
	syncService := gitsync.NewService(&gitsync.Config{
		Enabled:     true,
		Repository:  remotePath,
		Branch:      "main",
		PushEnabled: true,
		Commit:      gitsync.CommitConfig{AuthorName: "Dagu", AuthorEmail: "dagu@example.com"},
	}, env.dagsDir, wikiDir, "", filepath.Join(root, "data"))
	_, err = syncService.Pull(ctx)
	require.NoError(t, err)

	cfg := &config.Config{}
	cfg.Paths.DAGsDir = env.dagsDir
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true}
	store := testutil.NewFileDAGRepository(env.dagsDir, filedag.WithSkipExamples(true))
	wikiStore, err := filewiki.New(wikiDir)
	require.NoError(t, err)
	env.audit = &memoryAuditStore{}
	env.api = frontendapi.New(store, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil,
		frontendapi.WithSyncService(apiSyncService{syncService}), frontendapi.WithWikiStore(wikiStore),
		frontendapi.WithAuditService(audit.New(env.audit)), withDefaultNamespace(t))
	return env
}

// commitSeed commits content at path in the seed repository.
func (e syncToolTest) commitSeed(t *testing.T, path, content string) plumbing.Hash {
	t.Helper()
	full := filepath.Join(e.seedPath, filepath.FromSlash(path))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	worktree, err := e.seedRepo.Worktree()
	require.NoError(t, err)
	_, err = worktree.Add(path)
	require.NoError(t, err)
	hash, err := worktree.Commit("change "+path, &git.CommitOptions{
		Author: &object.Signature{Name: "Seed", Email: "seed@example.com", When: time.Now()},
	})
	require.NoError(t, err)
	return hash
}

// pushSeed sends the seed repository's commits to the remote.
func (e syncToolTest) pushSeed(t *testing.T) {
	t.Helper()
	require.NoError(t, e.seedRepo.Push(&git.PushOptions{RefSpecs: []gitconfig.RefSpec{"refs/heads/main:refs/heads/main"}}))
}

// apiSyncService serves a git sync service as the API takes it. The tests
// change no settings.
type apiSyncService struct {
	gitsync.Service
}

func (apiSyncService) UpdateConfig(context.Context, func(*gitsync.Config) error) (*gitsync.Config, []string, error) {
	return nil, nil, errors.New("settings are not changed in this test")
}

func (e syncToolTest) remoteHead(t *testing.T) *object.Commit {
	t.Helper()
	head, err := e.remoteRepo.Head()
	require.NoError(t, err)
	commit, err := e.remoteRepo.CommitObject(head.Hash())
	require.NoError(t, err)
	return commit
}

// gitItems returns the git.items of a dagu_change result.
func gitItems(t *testing.T, result *mcpsdk.CallToolResult) []map[string]any {
	t.Helper()
	git, ok := structuredMap(t, result)["git"].(map[string]any)
	require.True(t, ok, structuredJSON(t, result))
	raw, ok := git["items"].([]any)
	require.True(t, ok, structuredJSON(t, result))
	items := make([]map[string]any, len(raw))
	for i, item := range raw {
		items[i] = item.(map[string]any)
	}
	return items
}

// dagu_sync reads project as namespace, as every other tool does.
func TestSyncToolInputNamesNamespaceProject(t *testing.T) {
	t.Parallel()

	input, err := parseSyncToolInput(json.RawMessage(`{"action":"pull","project":"infra"}`))
	require.Nil(t, err)
	assert.Equal(t, "infra", input.Namespace)

	_, err = parseSyncToolInput(json.RawMessage(`{"action":"pull","project":"infra","namespace":"ops"}`))
	require.NotNil(t, err)
	assert.Equal(t, fieldNamespace, err.Field)
}
