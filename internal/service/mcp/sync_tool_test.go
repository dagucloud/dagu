// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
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

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/testutil"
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
	remoteRepo *git.Repository
	baseHead   plumbing.Hash
}

// newSyncToolTest returns an API whose DAGs git sync tracks in a fresh
// remote that holds etl.yaml.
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
	require.NoError(t, os.WriteFile(filepath.Join(seedPath, "etl.yaml"), []byte("steps:\n  - run: echo hello\n"), 0600))
	worktree, err := seedRepo.Worktree()
	require.NoError(t, err)
	_, err = worktree.Add("etl.yaml")
	require.NoError(t, err)
	baseHead, err := worktree.Commit("add etl", &git.CommitOptions{
		Author: &object.Signature{Name: "Seed", Email: "seed@example.com", When: time.Now()},
	})
	require.NoError(t, err)
	_, err = seedRepo.CreateRemote(&gitconfig.RemoteConfig{Name: "origin", URLs: []string{remotePath}})
	require.NoError(t, err)
	require.NoError(t, seedRepo.Push(&git.PushOptions{RefSpecs: []gitconfig.RefSpec{"refs/heads/main:refs/heads/main"}}))

	dagsDir := filepath.Join(root, "dags")
	syncService := gitsync.NewService(&gitsync.Config{
		Enabled:     true,
		Repository:  remotePath,
		Branch:      "main",
		PushEnabled: true,
		Commit:      gitsync.CommitConfig{AuthorName: "Dagu", AuthorEmail: "dagu@example.com"},
	}, dagsDir, filepath.Join(dagsDir, "wiki"), "", filepath.Join(root, "data"))
	_, err = syncService.Pull(ctx)
	require.NoError(t, err)

	cfg := &config.Config{}
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true}
	store := testutil.NewFileDAGRepository(dagsDir, filedag.WithSkipExamples(true))
	api := frontendapi.New(store, nil, nil, nil, runtime.Manager{}, cfg, nil, nil, prometheus.NewRegistry(), nil,
		frontendapi.WithSyncService(apiSyncService{syncService}))
	return syncToolTest{api: api, remoteRepo: remoteRepo, baseHead: baseHead}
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
