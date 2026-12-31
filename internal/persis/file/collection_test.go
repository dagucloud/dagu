// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
)

func TestFileCollection(t *testing.T) {
	t.Parallel()

	factory := func(t *testing.T) (persis.Collection, persis.Collection) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "test")
		return file.NewCollection(dir), file.NewCollection(dir)
	}
	testutil.RunCollectionContract(t, factory)
}

func TestFileBackendPreservesCollectionLayout(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	paths := config.PathsConfig{
		DataDir:        dataDir,
		DAGStateDir:    filepath.Join(root, "custom-dag-state"),
		QueueDir:       filepath.Join(root, "custom-queue"),
		UsersDir:       filepath.Join(root, "custom-users"),
		APIKeysDir:     filepath.Join(root, "custom-api-keys"),
		WebhooksDir:    filepath.Join(root, "custom-webhooks"),
		RemoteNodesDir: filepath.Join(root, "custom-remote-nodes"),
		WorkspacesDir:  filepath.Join(root, "custom-workspaces"),
		ViewsDir:       filepath.Join(root, "custom-views"),
	}
	backend := file.NewBackend(paths)
	distributedDir := filepath.Join(dataDir, "distributed")

	tests := []struct {
		name     string
		dir      string
		indented bool
	}{
		{persis.CollectionAPIKeys, paths.APIKeysDir, true},
		{persis.CollectionActiveDistributedRuns, filepath.Join(distributedDir, "active-runs"), false},
		{persis.CollectionAgentSessionCleanups, filepath.Join(dataDir, "agent-session-cleanups"), false},
		{persis.CollectionDAGPins, filepath.Join(dataDir, "dag-pins"), true},
		{persis.CollectionDAGRunLeases, filepath.Join(distributedDir, "leases"), false},
		{persis.CollectionDAGSettings, filepath.Join(dataDir, "dag-settings"), true},
		{persis.CollectionDAGState, paths.DAGStateDir, false},
		{persis.CollectionDispatchTasks, distributedDir, false},
		{persis.CollectionHostKeys, filepath.Join(dataDir, "host-keys"), true},
		{persis.CollectionIncidentProviders, filepath.Join(dataDir, "incidents"), true},
		{persis.CollectionIncidents, filepath.Join(dataDir, "incidents"), true},
		{persis.CollectionInventories, filepath.Join(dataDir, "inventories"), true},
		{persis.CollectionLicense, filepath.Join(dataDir, "license"), true},
		{persis.CollectionNotificationChannels, filepath.Join(dataDir, "notifications"), true},
		{persis.CollectionNotifications, filepath.Join(dataDir, "notifications"), true},
		{persis.CollectionProfiles, filepath.Join(dataDir, "profiles"), true},
		{persis.CollectionQueue, paths.QueueDir, false},
		{persis.CollectionRemoteNodes, paths.RemoteNodesDir, true},
		{persis.CollectionSchedulerProcess, filepath.Join(dataDir, "scheduler"), true},
		{persis.CollectionSchedulerState, filepath.Join(dataDir, "scheduler"), true},
		{persis.CollectionSecrets, filepath.Join(dataDir, "secrets"), true},
		{persis.CollectionServiceAccounts, filepath.Join(dataDir, "service-accounts"), true},
		{persis.CollectionUpgradeCheck, filepath.Join(dataDir, "upgrade"), true},
		{persis.CollectionUsers, paths.UsersDir, true},
		{persis.CollectionViews, paths.ViewsDir, true},
		{persis.CollectionWatchState, filepath.Join(dataDir, "watch_state"), false},
		{persis.CollectionWebhooks, paths.WebhooksDir, true},
		{persis.CollectionWorkerCertificates, filepath.Join(dataDir, "worker-certificates"), true},
		{persis.CollectionWorkerHeartbeats, filepath.Join(distributedDir, "workers"), false},
		{persis.CollectionWorkerInvites, filepath.Join(dataDir, "worker-invites"), true},
		{persis.CollectionWorkerNodes, filepath.Join(dataDir, "worker-nodes"), true},
		{persis.CollectionWorkspaces, paths.WorkspacesDir, true},
		{"custom", filepath.Join(dataDir, "custom"), false},
	}

	// Collections that accept only some record IDs are probed with one of
	// their own.
	probeIDs := map[string]string{
		persis.CollectionDispatchTasks:        "pending/probe",
		persis.CollectionIncidentProviders:    "providers/probe",
		persis.CollectionIncidents:            "states/probe",
		persis.CollectionNotificationChannels: "channels/probe",
		persis.CollectionNotifications:        "routes/probe",
		persis.CollectionSchedulerProcess:     "paused",
		persis.CollectionSchedulerState:       "state",
	}
	compact := []byte(`{"value":1}`)
	var indented bytes.Buffer
	require.NoError(t, json.Indent(&indented, compact, "", "  "))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			col := backend.Collection(tt.name)
			id := cmp.Or(probeIDs[tt.name], "probe")
			require.NoError(t, col.Put(t.Context(), &persis.Record{ID: id, Data: compact}))

			raw, err := os.ReadFile(filepath.Join(tt.dir, filepath.FromSlash(id)+".json"))
			require.NoError(t, err)
			if tt.indented {
				assert.Equal(t, indented.Bytes(), raw)
			} else {
				assert.Equal(t, compact, raw)
			}

			got, err := backend.Collection(tt.name).Get(t.Context(), id)
			require.NoError(t, err)
			assert.Equal(t, compact, got.Data)
		})
	}
}

func TestFileBackendCollectionsAreIsolated(t *testing.T) {
	t.Parallel()

	backend := file.NewBackend(config.PathsConfig{DataDir: t.TempDir()})
	activeRuns := backend.Collection(persis.CollectionActiveDistributedRuns)
	dispatchTasks := backend.Collection(persis.CollectionDispatchTasks)
	require.NoError(t, activeRuns.Put(t.Context(), &persis.Record{ID: "run-1", Data: []byte(`{}`)}))
	for _, id := range []string{"pending/task-1", "claims/task-1", "admissions/attempts/task-1"} {
		require.NoError(t, dispatchTasks.Put(t.Context(), &persis.Record{ID: id, Data: []byte(`{}`)}))
	}

	page, err := dispatchTasks.List(t.Context(), persis.ListQuery{})
	require.NoError(t, err)
	require.Len(t, page.Records, 3)
	assert.ElementsMatch(t, []string{
		"pending/task-1",
		"claims/task-1",
		"admissions/attempts/task-1",
	}, []string{page.Records[0].ID, page.Records[1].ID, page.Records[2].ID})

	_, err = dispatchTasks.Get(t.Context(), "active-runs/run-1")
	assert.ErrorIs(t, err, persis.ErrNotFound)
}

// A server-wide collection and a namespace collection that share a directory
// each read, write, and list only their own records, and list each once.
func TestFileBackendSplitCollectionsKeepTheirRecords(t *testing.T) {
	t.Parallel()

	tests := []struct {
		server, namespace       string
		serverIDs, namespaceIDs []string
	}{
		{
			persis.CollectionSchedulerProcess, persis.CollectionSchedulerState,
			[]string{"down", "paused", "restart_backoff"},
			[]string{"catchup", "checkpoint", "dags/etl", "state"},
		},
		{
			persis.CollectionNotificationChannels, persis.CollectionNotifications,
			[]string{"channels/ops", "workspace"},
			[]string{"dags/etl", "routes/global", "routes/workspaces/ops"},
		},
		{
			persis.CollectionIncidentProviders, persis.CollectionIncidents,
			[]string{"providers/pagerduty"},
			[]string{"policies/global", "policies/dags/etl", "states/open"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.server, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			backend := file.NewBackend(config.PathsConfig{DataDir: t.TempDir()})
			server, namespace := backend.Collection(tt.server), backend.Collection(tt.namespace)
			for _, side := range []struct {
				col, other persis.Collection
				ids        []string
			}{{server, namespace, tt.serverIDs}, {namespace, server, tt.namespaceIDs}} {
				for _, id := range side.ids {
					require.NoError(t, side.col.Put(ctx, &persis.Record{ID: id, Data: []byte(`{}`)}), id)
					_, err := side.other.Get(ctx, id)
					assert.ErrorIs(t, err, persis.ErrNotFound, id)
					assert.Error(t, side.other.Put(ctx, &persis.Record{ID: id, Data: []byte(`{}`)}), id)
				}
			}
			for col, want := range map[persis.Collection][]string{server: tt.serverIDs, namespace: tt.namespaceIDs} {
				page, err := col.List(ctx, persis.ListQuery{})
				require.NoError(t, err)
				var ids []string
				for _, rec := range page.Records {
					ids = append(ids, rec.ID)
				}
				assert.ElementsMatch(t, want, ids)
			}
		})
	}
}

func TestFileBackendRejectsInvalidCollectionNames(t *testing.T) {
	t.Parallel()

	backend := file.NewBackend(config.PathsConfig{DataDir: t.TempDir()})
	for _, name := range []string{"", ".", "..", "../escape", "nested/name", `nested\name`} {
		t.Run(name, func(t *testing.T) {
			assert.Panics(t, func() { backend.Collection(name) })
		})
	}
}

// Two backends on one data directory stand for two processes, such as the
// server and a CLI command.
func TestFileBackendLockSpansBackends(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	first := file.NewBackend(config.PathsConfig{DataDir: dataDir})
	second := file.NewBackend(config.PathsConfig{DataDir: dataDir})
	col := first.Collection(persis.CollectionInventories)
	require.NoError(t, col.Put(t.Context(), &persis.Record{ID: "probe", Data: []byte(`{}`)}))

	err := first.Lock(persis.CollectionInventories).Do(t.Context(), func(held func() error) error {
		require.NoError(t, held())

		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		err := second.Lock(persis.CollectionInventories).Do(ctx, func(func() error) error {
			t.Error("the second backend acquired a held lock")
			return nil
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)

		// The lock lives in the collection's directory but is not a record.
		page, err := col.List(t.Context(), persis.ListQuery{})
		require.NoError(t, err)
		require.Len(t, page.Records, 1)
		assert.Equal(t, "probe", page.Records[0].ID)
		return nil
	})
	require.NoError(t, err)

	ran := false
	err = second.Lock(persis.CollectionInventories).Do(t.Context(), func(held func() error) error {
		ran = true
		return held()
	})
	require.NoError(t, err)
	assert.True(t, ran)
}

func TestFileCollectionRejectsEscapingListPrefix(t *testing.T) {
	t.Parallel()

	col := file.NewCollection(filepath.Join(t.TempDir(), "collection"))
	_, err := col.List(t.Context(), persis.ListQuery{Prefix: "../"})
	assert.Error(t, err)
	_, err = col.RecordIDs(t.Context(), "../")
	assert.Error(t, err)
}

func TestFileCollectionWritesRawJSONBody(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	col := file.NewCollection(root)
	raw := []byte(`{"id":"user-1","name":"admin"}`)
	rec := &persis.Record{
		ID:        "users/user-1",
		Data:      raw,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}

	require.NoError(t, col.Put(ctx, rec))

	path := filepath.Join(root, "users", "user-1.json")
	gotRaw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, raw, gotRaw)

	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(gotRaw, &body))
	assert.NotContains(t, body, "encoding")
	assert.NotContains(t, body, "data")

	got, err := col.Get(ctx, "users/user-1")
	require.NoError(t, err)
	assert.Equal(t, raw, got.Data)
}

// TestFileCollectionIndentedMatchesReleasedFormat pins the on-disk bytes of an
// indented collection to json.MarshalIndent(v, "", "  ") — the exact format the
// pre-refactor (<= v2.7.4) file stores wrote — so upgrades need no migration.
func TestFileCollectionIndentedMatchesReleasedFormat(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	col := file.NewCollection(root, file.WithIndentedJSON())

	type sample struct {
		ID   string   `json:"id"`
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}
	v := sample{ID: "u1", Name: "admin", Tags: []string{"a", "b"}}

	compact, err := json.Marshal(v)
	require.NoError(t, err)
	rec := &persis.Record{
		ID:        "users/u1",
		Data:      compact,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	require.NoError(t, col.Put(ctx, rec))

	// On-disk bytes must equal the released json.MarshalIndent output.
	onDisk, err := os.ReadFile(filepath.Join(root, "users", "u1.json"))
	require.NoError(t, err)
	wantIndented, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	assert.Equal(t, wantIndented, onDisk)

	// Get normalizes back to canonical compact Data.
	got, err := col.Get(ctx, "users/u1")
	require.NoError(t, err)
	assert.Equal(t, compact, got.Data)
}

// TestFileCollectionIndentedReadsLegacyIndentedFile verifies a file written by
// an older release (indented, no envelope) is read back as canonical compact
// Data without any migration step.
func TestFileCollectionIndentedReadsLegacyIndentedFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	col := file.NewCollection(root, file.WithIndentedJSON())

	compact := []byte(`{"id":"k1","name":"ci"}`)
	legacy, err := json.MarshalIndent(json.RawMessage(compact), "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "api_keys"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "api_keys", "k1.json"), legacy, 0o600))

	got, err := col.Get(ctx, "api_keys/k1")
	require.NoError(t, err)
	assert.Equal(t, compact, got.Data)
}

// TestFileCollectionIndentedContract runs the full Collection contract against
// an indented collection, proving CompareAndSwap, CompareAndDelete, List, and
// Claim all stay correct when records are indented on disk.
func TestFileCollectionIndentedContract(t *testing.T) {
	t.Parallel()

	factory := func(t *testing.T) (persis.Collection, persis.Collection) {
		t.Helper()
		dir := t.TempDir()
		return file.NewCollection(dir, file.WithIndentedJSON()), file.NewCollection(dir, file.WithIndentedJSON())
	}
	testutil.RunCollectionContract(t, factory)
}

func TestFileCollectionNilRecordReturnsError(t *testing.T) {
	t.Parallel()

	col := file.NewCollection(t.TempDir())
	for name, operation := range map[string]func() error{
		"put":                func() error { return col.Put(t.Context(), nil) },
		"create":             func() error { return col.Create(t.Context(), nil) },
		"compare_and_delete": func() error { return col.CompareAndDelete(t.Context(), nil) },
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, operation(), "nil record")
		})
	}
}

func TestFileCollectionGetReportsTypedCorruption(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "broken.json"), nil, 0o600))

	_, err := file.NewCollection(root).Get(context.Background(), "broken")
	assert.ErrorIs(t, err, persis.ErrCorrupt)
}

func TestFileCollectionListingIgnoresLockMetadata(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	col := file.NewCollection(root)
	record := &persis.Record{
		ID:        "queue/item",
		Data:      []byte(`{"value":1}`),
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	require.NoError(t, col.Put(ctx, record))

	for _, name := range []string{
		dirlock.LockDirectoryName,
		dirlock.LockDirectoryName + ".releasing.1234.test",
	} {
		lockDir := filepath.Join(root, "queue", name)
		require.NoError(t, os.MkdirAll(lockDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(lockDir, "metadata.json"), []byte(`{}`), 0o600))
	}

	ids, err := col.RecordIDs(ctx, "queue/")
	require.NoError(t, err)
	assert.Equal(t, []string{"queue/item"}, ids)

	page, err := col.List(ctx, persis.ListQuery{Prefix: "queue/"})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
	assert.Equal(t, record.ID, page.Records[0].ID)
}

// Another process deletes the last record of a folder, and so the folder,
// while a listing runs. The listing passes over the folder and still lists
// the records after it.
func TestFileCollectionListingSkipsRemovedFolder(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	col := file.NewCollection(root)
	for _, id := range []string{"a/item", "b/item", "c/item"} {
		require.NoError(t, col.Put(ctx, &persis.Record{ID: id, Data: []byte(`{}`)}))
	}

	// The listing has read the collection folder when it reaches a/item, so
	// it visits the folder b after the delete has removed it.
	other := file.NewCollection(root)
	var ids []string
	require.NoError(t, col.VisitRecordIDs("", func(id string) {
		if id == "a/item" {
			require.NoError(t, other.Delete(ctx, "b/item"))
		}
		ids = append(ids, id)
	}))
	assert.Equal(t, []string{"a/item", "c/item"}, ids)
}

// A link to a missing folder takes the name of the folder of a record. The
// record does not exist then, so its Create is no conflict.
func TestFileCollectionCreateInDanglingLink(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(root, "queue")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	err := file.NewCollection(root).Create(context.Background(), &persis.Record{ID: "queue/item", Data: []byte(`{}`)})
	require.Error(t, err)
	require.NotErrorIs(t, err, persis.ErrConflict)
}

// The delete of the last record in a folder removes the folder, also right
// after a write in another process has made sure that it exists. The write
// still stores its record.
func TestFileCollectionWriteOutlivesRemovedFolder(t *testing.T) {
	ctx := context.Background()
	for name, write := range map[string]func(*file.Collection, *persis.Record) error{
		"Put":    func(c *file.Collection, rec *persis.Record) error { return c.Put(ctx, rec) },
		"Create": func(c *file.Collection, rec *persis.Record) error { return c.Create(ctx, rec) },
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			folder := filepath.Join(root, "queue")
			other := file.NewCollection(root)
			removed := false
			// The folder that the write created is synced before its file is.
			fileutil.OnSyncDirForTest(t, func(string) error {
				if _, err := os.Stat(folder); removed || err != nil {
					return nil
				}
				removed = true
				last := &persis.Record{ID: "queue/last", Data: []byte(`{}`)}
				require.NoError(t, other.Put(ctx, last))
				require.NoError(t, other.Delete(ctx, last.ID))
				require.NoDirExists(t, folder)
				return nil
			})

			col := file.NewCollection(root)
			rec := &persis.Record{ID: "queue/next", Data: []byte(`{"v":1}`)}
			require.NoError(t, write(col, rec))

			require.True(t, removed)
			got, err := col.Get(ctx, rec.ID)
			require.NoError(t, err)
			assert.JSONEq(t, `{"v":1}`, string(got.Data))
		})
	}
}
