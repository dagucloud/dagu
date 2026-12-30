// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package writegate_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/browserhost/writegate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommitPointsAreNotedApprovedAndRevoked(t *testing.T) {
	t.Parallel()

	store := writegate.NewCommitStore(t.TempDir())
	save := writegate.CommitPoint{Key: "k1", Op: 2, Operation: "Click Save", Signature: "POST https://x/deals? {amount}", Actions: json.RawMessage(`[{"selector":"xpath=/b"}]`)}
	upload := writegate.CommitPoint{Key: "k2", Op: 3, Operation: "receipt", Signature: "POST https://x/files? {file(file)}"}
	require.NoError(t, store.Note(t.Context(), "books", "enter", save, upload))

	now := time.Now()
	approved, err := store.Approve(t.Context(), "books", "enter", nil, func(p writegate.CommitPoint) bool { return p.Key == "k1" }, now)
	require.NoError(t, err)
	require.Len(t, approved, 1)
	assert.Equal(t, []string{save.Signature}, writegate.Allowed(mustLoad(t, store, "books", "enter"), "k1"))
	assert.Empty(t, writegate.Allowed(mustLoad(t, store, "books", "enter"), "k2"))

	// Seeing the point again keeps its approval and its recording.
	again := save
	again.Actions = nil
	again.Example = &writegate.Event{URL: "https://x/deals"}
	require.NoError(t, store.Note(t.Context(), "books", "enter", again))
	points := mustLoad(t, store, "books", "enter")
	require.Len(t, points, 2)
	assert.True(t, points[0].Approved)
	assert.JSONEq(t, `[{"selector":"xpath=/b"}]`, string(points[0].Actions))
	assert.Equal(t, "https://x/deals", points[0].Example.URL)

	// Approving from another DAG copies its points.
	copied, err := store.Approve(t.Context(), "books-live", "enter", points, func(writegate.CommitPoint) bool { return true }, now)
	require.NoError(t, err)
	assert.Len(t, copied, 2)
	assert.Len(t, writegate.Allowed(mustLoad(t, store, "books-live", "enter"), "k2"), 1)

	revoked, err := store.Revoke(t.Context(), "books", "enter", func(writegate.CommitPoint) bool { return true })
	require.NoError(t, err)
	assert.Len(t, revoked, 1)
	assert.Empty(t, writegate.Allowed(mustLoad(t, store, "books", "enter"), "k1"))
	steps, err := store.Steps("books")
	require.NoError(t, err)
	assert.Equal(t, []string{"enter"}, steps)
}

func mustLoad(t *testing.T, store *writegate.CommitStore, dag, step string) []writegate.CommitPoint {
	t.Helper()
	points, err := store.Load(dag, step)
	require.NoError(t, err)
	return points
}

// DAGs and steps named con and con_ keep separate commit points on every
// system, although Windows does not store con as written.
func TestCommitPointsKeepDeviceNamesApart(t *testing.T) {
	t.Parallel()

	store := writegate.NewCommitStore(t.TempDir())
	require.NoError(t, store.Note(t.Context(), "con", "con", writegate.CommitPoint{Key: "k1"}))
	assert.Empty(t, mustLoad(t, store, "con_", "con"))
	assert.Empty(t, mustLoad(t, store, "con", "con_"))
	assert.Len(t, mustLoad(t, store, "con", "con"), 1)
}

// A step whose raw name cleans to another step's name, such as ./b for b,
// keeps its own commit points.
func TestCommitPointsKeepCleanedNamesApart(t *testing.T) {
	t.Parallel()

	store := writegate.NewCommitStore(t.TempDir())
	require.NoError(t, store.Note(t.Context(), "books", "b", writegate.CommitPoint{Key: "k1"}))
	for _, step := range []string{"./b", "x/../b", "b/."} {
		assert.Empty(t, mustLoad(t, store, "books", step), step)
	}
}

// DAGs and steps whose names differ only in characters a file name cannot
// hold, such as etl.daily and etl_daily, keep separate commit points.
func TestCommitPointsKeepSimilarNamesApart(t *testing.T) {
	t.Parallel()

	store := writegate.NewCommitStore(t.TempDir())
	require.NoError(t, store.Note(t.Context(), "etl.daily", "a.b", writegate.CommitPoint{Key: "k1"}))
	assert.Empty(t, mustLoad(t, store, "etl_daily", "a.b"))
	assert.Empty(t, mustLoad(t, store, "etl.daily", "a_b"))
	assert.Len(t, mustLoad(t, store, "etl.daily", "a.b"), 1)
}

// Released versions kept commit points under the SafeNames of the DAG and
// the step, which other DAGs and steps could share, so no step reads them,
// not even a_b of etl_daily, whose names SafeName kept.
func TestCommitPointsIgnoreLegacyPoints(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	legacy := filepath.Join(dir, "writes", "etl_daily", "a_b.json")
	data, err := json.Marshal([]writegate.CommitPoint{{Key: "k1", Approved: true}})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(legacy), 0o700))
	require.NoError(t, os.WriteFile(legacy, data, 0o600))

	store := writegate.NewCommitStore(dir)
	assert.Empty(t, mustLoad(t, store, "etl_daily", "a_b"))
	steps, err := store.Steps("etl_daily")
	require.NoError(t, err)
	assert.Empty(t, steps)
}

// A step whose name is too long for a file name in full is listed by its
// name, so its points read back.
func TestCommitPointsListLongSteps(t *testing.T) {
	t.Parallel()

	store := writegate.NewCommitStore(t.TempDir())
	step := strings.Repeat("日", 12)
	require.NoError(t, store.Note(t.Context(), "billing", step, writegate.CommitPoint{Key: "k1"}))
	steps, err := store.Steps("billing")
	require.NoError(t, err)
	assert.Equal(t, []string{step}, steps)
	assert.Len(t, mustLoad(t, store, "billing", steps[0]), 1)
}

func TestCommitStoreNotePreservesIncomingApprovedAt(t *testing.T) {
	t.Parallel()

	store := writegate.NewCommitStore(t.TempDir())
	initial := writegate.CommitPoint{Key: "k1", Signature: "POST https://x/deals? {amount}"}
	require.NoError(t, store.Note(t.Context(), "books", "enter", initial))

	approvedAt := time.Date(2026, time.May, 1, 12, 0, 0, 0, time.UTC)
	updated := initial
	updated.Approved = true
	updated.ApprovedAt = &approvedAt
	require.NoError(t, store.Note(t.Context(), "books", "enter", updated))

	points := mustLoad(t, store, "books", "enter")
	require.Len(t, points, 1)
	assert.True(t, points[0].Approved)
	require.NotNil(t, points[0].ApprovedAt)
	assert.True(t, approvedAt.Equal(*points[0].ApprovedAt))
}

// Approving the points of another DAG takes its recording for a point the
// DAG already keeps.
func TestCommitPointsApprovedFromAnotherDAGTakeItsActions(t *testing.T) {
	t.Parallel()

	store := writegate.NewCommitStore(t.TempDir())
	old := writegate.CommitPoint{Key: "k1", Operation: "Click Save", Signature: "POST https://x/orders? {id}", Actions: json.RawMessage(`[{"selector":"xpath=/old"}]`), Example: &writegate.Event{URL: "https://x/orders?old"}}
	require.NoError(t, store.Note(t.Context(), "orders", "save", old))

	rehearsed := old
	rehearsed.Actions = json.RawMessage(`[{"selector":"xpath=/new"}]`)
	rehearsed.Example = &writegate.Event{URL: "https://x/orders?new"}
	approved, err := store.Approve(t.Context(), "orders", "save", []writegate.CommitPoint{rehearsed}, func(writegate.CommitPoint) bool { return true }, time.Now())
	require.NoError(t, err)
	require.Len(t, approved, 1)
	assert.JSONEq(t, `[{"selector":"xpath=/new"}]`, string(approved[0].Actions))

	points := mustLoad(t, store, "orders", "save")
	require.Len(t, points, 1)
	assert.True(t, points[0].Approved)
	assert.JSONEq(t, `[{"selector":"xpath=/new"}]`, string(points[0].Actions))
	assert.Equal(t, "https://x/orders?new", points[0].Example.URL)
}
