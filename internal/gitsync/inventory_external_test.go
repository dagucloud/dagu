// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
)

const inventoryTestFile = "inventories/prod.json"

// The inventory file lies inside the synced path, so it must not be copied
// into the DAGs directory as well.
func TestPullSyncsInventoryFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newInventorySyncTest(t, inventoryTestFile)
	_, err := f.inventories.Create(ctx, inventory.Inventory{Name: "Old", Nodes: []inventory.Node{{Name: "old01", Host: "10.0.0.9"}}})
	require.NoError(t, err)

	result, err := f.svc.Pull(ctx)
	require.NoError(t, err)
	assert.True(t, result.InventoriesUpdated)
	f.assertInventories(t, "Prod")
	assert.NoFileExists(t, filepath.Join(f.dagsDir, filepath.FromSlash(inventoryTestFile)))
	status, err := f.svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, inventoryTestFile)

	t.Run("UndoesChangeMadeInDagu", func(t *testing.T) {
		_, err := f.inventories.Create(ctx, inventory.Inventory{Name: "Manual", Nodes: []inventory.Node{}})
		require.NoError(t, err)

		_, err = f.svc.Pull(ctx)
		require.NoError(t, err)
		f.assertInventories(t, "Prod")
	})

	t.Run("LeavesMatchingInventoriesUnwritten", func(t *testing.T) {
		before, err := f.inventories.List(ctx)
		require.NoError(t, err)
		preview, err := f.svc.PreviewPull(ctx)
		require.NoError(t, err)
		assert.False(t, preview.InventoriesChange)

		result, err := f.svc.Pull(ctx)
		require.NoError(t, err)
		assert.False(t, result.InventoriesUpdated)
		after, err := f.inventories.List(ctx)
		require.NoError(t, err)
		assert.Equal(t, before, after)
	})

	// The import refuses an inventory that names its own ID, which decoding
	// accepts, so the preview fails as the pull would.
	t.Run("PreviewRefusesInvalidFile", func(t *testing.T) {
		commitPullExternalTestFile(t, f.remote, f.remotePath, inventoryTestFile,
			`[{"id": "fixed", "name": "Prod", "nodes": []}]`, "set an id")

		_, err := f.svc.PreviewPull(ctx)
		require.ErrorContains(t, err, inventoryTestFile)
		f.assertInventories(t, "Prod")
	})

	t.Run("AppliesChangedFile", func(t *testing.T) {
		commitPullExternalTestFile(t, f.remote, f.remotePath, inventoryTestFile,
			`[{"name": "Prod", "nodes": [{"name": "web01", "host": "10.0.0.1"}, {"name": "web02", "host": "10.0.0.2"}]}]`,
			"add web02")
		preview, err := f.svc.PreviewPull(ctx)
		require.NoError(t, err)
		assert.True(t, preview.InventoriesChange)
		nodes, err := f.inventories.Nodes(ctx)
		require.NoError(t, err)
		require.Len(t, nodes, 1, "a preview changes no inventory")

		_, err = f.svc.Pull(ctx)
		require.NoError(t, err)
		nodes, err = f.inventories.Nodes(ctx)
		require.NoError(t, err)
		require.Len(t, nodes, 2)
		assert.Equal(t, "web02", nodes[1].Name)
	})
}

func TestPullFailsWithoutInventoryFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newInventorySyncTest(t, "inventories/staging.json")
	_, err := f.inventories.Create(ctx, inventory.Inventory{Name: "Old", Nodes: []inventory.Node{}})
	require.NoError(t, err)

	result, err := f.svc.Pull(ctx)
	require.ErrorContains(t, err, "inventory file inventories/staging.json is not in the repository")
	assert.False(t, result.Success)
	f.assertInventories(t, "Old")
	status, err := f.svc.GetStatus(ctx)
	require.NoError(t, err)
	require.NotNil(t, status.LastError)
	assert.Contains(t, *status.LastError, "inventories/staging.json")
}

// A file synced before inventory_path named it stops being a sync item.
// Publishing its local copy cannot overwrite the file, and the next pull
// forgets the item and keeps the local copy.
func TestPullStopsTrackingInventoryFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newInventorySyncTest(t, "")
	_, err := f.svc.Pull(ctx)
	require.NoError(t, err)
	localCopy := filepath.Join(f.dagsDir, filepath.FromSlash(inventoryTestFile))
	require.NoError(t, os.WriteFile(localCopy, []byte("[]"), 0o600))

	before, err := f.svc.GetStatus(ctx)
	require.NoError(t, err)
	require.Contains(t, before.Items, inventoryTestFile)
	require.Equal(t, gitsync.StatusModified, before.Items[inventoryTestFile].Status)

	svc := f.service(inventoryTestFile)
	_, err = svc.Publish(ctx, inventoryTestFile, "overwrite", true)
	require.ErrorContains(t, err, "is the git sync inventory file")

	_, err = svc.Pull(ctx)
	require.NoError(t, err)
	status, err := svc.GetStatus(ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, inventoryTestFile)
	content, err := os.ReadFile(localCopy)
	require.NoError(t, err)
	assert.Equal(t, "[]", string(content))
}

type inventorySyncTest struct {
	svc         gitsync.Service
	inventories *store.InventoryStore
	remote      *git.Repository
	remotePath  string
	dagsDir     string
	dataDir     string
}

// newInventorySyncTest syncs the whole of a repository that holds a DAG and
// inventoryTestFile, with Prod as its only inventory.
func newInventorySyncTest(t *testing.T, inventoryPath string) *inventorySyncTest {
	t.Helper()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := filepath.Join(root, "remote")
	remote := initPullExternalTestRepo(t, remotePath)
	commitPullExternalTestFile(t, remote, remotePath, "deploy.yaml", "steps: []\n", "add DAG")
	commitPullExternalTestFile(t, remote, remotePath, inventoryTestFile,
		`[{"name": "Prod", "nodes": [{"name": "web01", "host": "10.0.0.1"}]}]`, "add inventory")

	dataDir := filepath.Join(root, "data")
	clonePullExternalTestRepo(ctx, t, dataDir, remotePath)
	backend := testutil.NewMemoryBackend()
	inventories, err := store.NewInventoryStore(
		backend.Collection(persis.CollectionInventories),
		backend.Lock(persis.CollectionInventories),
		nil,
	)
	require.NoError(t, err)

	dagsDir := filepath.Join(root, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0o755))
	f := &inventorySyncTest{inventories: inventories, remote: remote, remotePath: remotePath, dagsDir: dagsDir, dataDir: dataDir}
	f.svc = f.service(inventoryPath)
	return f
}

// service returns a service on the test's clone and state, with pushes on.
func (f *inventorySyncTest) service(inventoryPath string) gitsync.Service {
	return gitsync.NewService(&gitsync.Config{
		Enabled:       true,
		Repository:    f.remotePath,
		Branch:        "main",
		PushEnabled:   true,
		InventoryPath: inventoryPath,
	}, f.dagsDir, "", "", f.dataDir, gitsync.WithInventories(f.inventories))
}

func (f *inventorySyncTest) assertInventories(t *testing.T, names ...string) {
	t.Helper()

	list, err := f.inventories.List(context.Background())
	require.NoError(t, err)
	got := make([]string, len(list))
	for i, inv := range list {
		got[i] = inv.Name
	}
	assert.Equal(t, names, got)
}
