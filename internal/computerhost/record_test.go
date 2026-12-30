// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package computerhost_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreRoundTrip(t *testing.T) {
	t.Parallel()

	store := computerhost.NewStore(t.TempDir())
	record := computerhost.Record{
		DAGName:    "invoices",
		DAGRunID:   "run-1",
		StepName:   "post",
		Generation: 2,
		Deadline:   time.Now().Add(time.Hour).UTC().Truncate(time.Second),
		Cursor:     3,
		Outputs:    map[string]any{"doc": "42"},
	}
	require.NoError(t, store.Save(record))

	loaded, err := store.Load(record.Step, "")
	require.NoError(t, err)
	assert.Equal(t, record, loaded)
	assert.True(t, loaded.Waiting(time.Now()))

	_, err = store.Load(computerhost.Step{Run: record.Run, StepName: "other"}, "")
	require.ErrorIs(t, err, os.ErrNotExist, "each step has its own record")

	require.NoError(t, store.Delete(loaded))
	require.NoError(t, store.Delete(loaded), "deleting twice is not an error")
	_, err = store.Load(record.Step, "")
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// Deleting one pause must leave the same step of the other DAG resumable.
func TestRecordScope(t *testing.T) {
	t.Parallel()

	store := computerhost.NewStore(t.TempDir())
	for _, dag := range []string{"orders", "returns"} {
		require.NoError(t, store.Save(computerhost.Record{
			DAGName: dag, DAGRunID: "run-1", StepName: "post", Deadline: time.Now().Add(time.Hour),
		}))
	}
	step := computerhost.Step{DAGName: "orders", DAGRunID: "run-1", StepName: "post"}
	first, err := store.Load(step, "")
	require.NoError(t, err)
	assert.Equal(t, "orders", first.DAGName)
	require.NoError(t, store.Delete(first))
	step.DAGName = "returns"
	second, err := store.Load(step, "")
	require.NoError(t, err)
	assert.Equal(t, "returns", second.DAGName)
}

func TestNamespaceAlias(t *testing.T) {
	t.Parallel()

	store := computerhost.NewStore(t.TempDir())
	old := computerhost.Step{Namespace: "@namespace-ops-id", DAGName: "orders", DAGRunID: "run-1", ForeachItem: "item", StepName: "post"}
	step := old
	step.Namespace, step.NamespaceAlias = "ops", old.Namespace
	other := step
	other.Namespace, other.NamespaceAlias = "billing", "@namespace-billing-id"
	record := computerhost.Record{Step: old, Deadline: time.Now().Add(time.Hour)}
	require.NoError(t, store.Save(record))
	require.NoError(t, store.Clear(other, ""))
	_, err := store.Load(other, "")
	assert.ErrorIs(t, err, os.ErrNotExist)
	got, err := store.Load(step, "")
	require.NoError(t, err)
	assert.Equal(t, old, got.Step)
	require.NoError(t, store.Delete(got))
	_, err = store.Load(old, "")
	assert.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, store.Save(record))
	record.Step = step
	require.NoError(t, store.Save(record))
	got, err = store.Load(step, "")
	require.NoError(t, err)
	assert.Equal(t, "ops", got.Namespace)
	require.NoError(t, store.Clear(step, ""))
	_, err = store.Load(old, "")
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = store.Load(step, "")
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestWaitingChild(t *testing.T) {
	t.Parallel()

	root := host.Run{Namespace: "ops", NamespaceAlias: "@namespace-ops-id", DAGName: "batch", DAGRunID: "root"}
	now := time.Now()
	for _, tc := range []struct {
		name, rootID, ns string
		legacy, want     bool
	}{
		{"Owned", "root", "OPS", false, true},
		{"Alias", "root", "@namespace-ops-id", false, true},
		{"OtherID", "root", "@namespace-other-id", false, false},
		{"OtherRoot", "other", "ops", false, false},
		{"OtherNamespace", "root", "other", false, false},
		{"Default", "root", "", false, false},
		{"Rootless", "", "", false, false},
		{"OldWorker", "root", "", true, true},
		{"Legacy", "", "", true, true},
		{"ScopedLegacy", "", "ops", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			store := computerhost.NewStore(dir)
			require.NoError(t, os.Mkdir(filepath.Join(dir, "sessions"), 0o700))
			child := host.Run{Namespace: tc.ns, DAGName: "orders", DAGRunID: "child"}
			id := host.RecordID(child.Key(), "", "post")
			if tc.legacy {
				id = host.RecordID(child.DAGRunID, "post")
			}
			record := computerhost.Record{Run: child, StepName: "post", Deadline: now.Add(time.Hour)}
			if tc.rootID != "" {
				record.RootDAGName, record.RootDAGRunID = "batch", tc.rootID
			}
			lookup := func(want bool) {
				t.Helper()
				require.NoError(t, fileutil.WriteJSONAtomic(filepath.Join(dir, "sessions", id+".json"), record, 0o600))
				got, err := store.WaitingChild(root, child.DAGRunID, "post", now)
				if want {
					require.NoError(t, err)
					assert.Equal(t, "orders", got.DAGName)
				} else {
					require.ErrorIs(t, err, os.ErrNotExist)
				}
			}
			lookup(tc.want)
			record.Deadline = now
			lookup(false)
		})
	}
}

// Names are hashed into file names, so path separators in them cannot reach
// outside the store.
func TestStoreKeepsRecordsInside(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := computerhost.NewStore(dir)
	require.NoError(t, store.Save(computerhost.Record{DAGRunID: "../../run", StepName: "../step", Deadline: time.Now().Add(time.Hour)}))

	_, err := store.Load(computerhost.Step{DAGRunID: "../../run", StepName: "../step"}, "")
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "only the store's own directory")
}

func TestStoreRemovesExpiredRecords(t *testing.T) {
	t.Parallel()

	store := computerhost.NewStore(t.TempDir())
	require.NoError(t, store.Save(computerhost.Record{DAGRunID: "run-1", StepName: "expired", Deadline: time.Now().Add(-time.Minute)}))
	require.NoError(t, store.Save(computerhost.Record{DAGRunID: "run-1", StepName: "waiting", Deadline: time.Now().Add(time.Hour)}))

	_, err := store.Load(computerhost.Step{DAGRunID: "run-1", StepName: "expired"}, "")
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = store.Load(computerhost.Step{DAGRunID: "run-1", StepName: "waiting"}, "")
	assert.NoError(t, err)
}

func TestStoreRequiresStep(t *testing.T) {
	t.Parallel()

	store := computerhost.NewStore(t.TempDir())
	require.Error(t, store.Save(computerhost.Record{DAGRunID: "run-1"}))
}
