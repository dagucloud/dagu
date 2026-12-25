// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrunindex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dagrun/statusfile"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	indexv1 "github.com/dagucloud/dagu/v2/proto/index/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// createDayDir creates a day directory with the given number of terminal runs.
func createDayDir(t *testing.T, dayDir string, numRuns int, status ir.Status) {
	t.Helper()
	for i := range numRuns {
		runName := "dag-run_20240115_120000Z_run" + string(rune('A'+i))
		runDir := filepath.Join(dayDir, runName)
		attemptDir := filepath.Join(runDir, "attempt_20240115_120000_001Z_abc123")
		require.NoError(t, os.MkdirAll(attemptDir, 0750))

		st := ir.DAGRunStatus{
			Name:       "test",
			DAGRunID:   "run" + string(rune('A'+i)),
			AttemptID:  "abc123",
			Status:     status,
			StartedAt:  "2024-01-15T12:00:00Z",
			FinishedAt: "2024-01-15T12:01:00Z",
			Labels:     []string{"env=prod"},
		}
		data, err := json.Marshal(st)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(attemptDir, "status.jsonl"), append(data, '\n'), 0600))
	}
}

func readDayDir(t *testing.T, dayDir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dayDir)
	require.NoError(t, err)
	return entries
}

func TestTryLoadForDay_FewRuns(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 5, ir.Succeeded) // < 10

	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Nil(t, entries)
	assert.False(t, fromIndex)
}

func TestTryLoadForDay_NoIndex_AllTerminal(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 12, ir.Succeeded)

	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	require.Len(t, entries, 12)
	assert.True(t, fromIndex)

	// Verify index file was created.
	_, statErr := os.Stat(filepath.Join(dayDir, IndexFileName))
	assert.NoError(t, statErr)
}

func TestTryLoadForDay_NoIndex_ActiveRun(t *testing.T) {
	dayDir := t.TempDir()

	// Create 9 terminal + 1 active = 10 total
	createDayDir(t, dayDir, 10, ir.Succeeded)

	// Override one run to be active.
	dirEntries := readDayDir(t, dayDir)
	// Find the first dag-run dir and replace its status.
	for _, de := range dirEntries {
		if de.IsDir() {
			attemptDir := filepath.Join(dayDir, de.Name(), "attempt_20240115_120000_001Z_abc123")
			st := ir.DAGRunStatus{
				Status:    ir.Running,
				StartedAt: "2024-01-15T12:00:00Z",
				LeaseAt:   1705320030000,
			}
			data, err := json.Marshal(st)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(attemptDir, "status.jsonl"), append(data, '\n'), 0600))
			break
		}
	}

	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Len(t, entries, 10)
	assert.False(t, fromIndex) // No index written because one run is active.

	var runningEntry *Entry
	for i := range entries {
		if entries[i].Status == ir.Running {
			runningEntry = &entries[i]
			break
		}
	}
	require.NotNil(t, runningEntry)
	assert.Equal(t, int64(1705320030000), runningEntry.LeaseAt)

	// No index file should exist.
	_, statErr := os.Stat(filepath.Join(dayDir, IndexFileName))
	assert.True(t, os.IsNotExist(statErr))
}

func TestTryLoadForDay_ValidIndex(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 10, ir.Succeeded)

	// First call: builds index.
	entries1, fromIndex1, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	require.Len(t, entries1, 10)
	assert.True(t, fromIndex1)

	// Second call: loads from index.
	entries2, fromIndex2, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	require.Len(t, entries2, 10)
	assert.True(t, fromIndex2)
}

func TestTryLoadForDay_PreservesRetryMetadata(t *testing.T) {
	dayDir := t.TempDir()
	runDir := filepath.Join(dayDir, "dag-run_20240115_120000Z_retry-run")
	attemptDir := filepath.Join(runDir, "attempt_20240115_120000_001Z_abc123")
	require.NoError(t, os.MkdirAll(attemptDir, 0750))

	st := ir.DAGRunStatus{
		Name:                 "retry-dag",
		DAGRunID:             "retry-run",
		AttemptID:            "abc123",
		Status:               ir.Failed,
		StartedAt:            "2024-01-15T12:00:00Z",
		FinishedAt:           "2024-01-15T12:01:00Z",
		Parent:               ir.NewDAGRunRef("parent-dag", "parent-run"),
		AutoRetryCount:       1,
		AutoRetryLimit:       3,
		AutoRetryInterval:    2 * time.Minute,
		AutoRetryBackoff:     2.0,
		AutoRetryMaxInterval: 10 * time.Minute,
		ProcGroup:            "shared-queue",
		SuspendFlagName:      "retry-dag",
	}
	data, err := json.Marshal(st)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(attemptDir, "status.jsonl"), append(data, '\n'), 0600))

	// Add enough runs for the index to be written.
	createDayDir(t, dayDir, 9, ir.Succeeded)

	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	require.True(t, fromIndex)
	require.Len(t, entries, 10)

	var found *Entry
	for i := range entries {
		if entries[i].DagRunID == "retry-run" {
			found = &entries[i]
			break
		}
	}
	require.NotNil(t, found)
	assert.Equal(t, "parent-dag", found.ParentName)
	assert.Equal(t, "parent-run", found.ParentID)
	assert.Equal(t, 1, found.AutoRetryCount)
	assert.Equal(t, 3, found.AutoRetryLimit)
	assert.Equal(t, 2*time.Minute, found.AutoRetryInterval)
	assert.Equal(t, 2.0, found.AutoRetryBackoff)
	assert.Equal(t, 10*time.Minute, found.AutoRetryMaxInterval)
	assert.Equal(t, "shared-queue", found.ProcGroup)
	assert.Equal(t, "retry-dag", found.DefinitionID)
}

// A run's dates survive the index, so a list read from it has them.
func TestTryLoadForDay_KeepsDates(t *testing.T) {
	dayDir := t.TempDir()
	runDir := filepath.Join(dayDir, "dag-run_20240115_120000Z_dated-run")
	attemptDir := filepath.Join(runDir, "attempt_20240115_120000_001Z_abc123")
	require.NoError(t, os.MkdirAll(attemptDir, 0750))
	dates := []ir.DateValue{
		{Name: "target_day", Value: "2024-01-14"},
		{Name: "window_days", List: true, Values: []string{"2024-01-13", "2024-01-14"}},
	}
	data, err := json.Marshal(ir.DAGRunStatus{
		Name: "dated-dag", DAGRunID: "dated-run", AttemptID: "abc123", Status: ir.Succeeded,
		StartedAt: "2024-01-15T12:00:00Z", FinishedAt: "2024-01-15T12:01:00Z", Dates: dates,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(attemptDir, "status.jsonl"), append(data, '\n'), 0600))
	createDayDir(t, dayDir, 9, ir.Succeeded)

	// The first load writes the index; the second reads it.
	_, _, err = TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	require.True(t, fromIndex)
	for _, entry := range entries {
		if entry.DagRunID == "dated-run" {
			assert.Equal(t, dates, entry.Dates)
			return
		}
	}
	t.Fatal("the dated run is not in the index")
}

// The retry-disabled flag survives the index, and runs recorded without it
// read as retryable.
func TestTryLoadForDay_KeepsRetryDisabled(t *testing.T) {
	dayDir := t.TempDir()
	attemptDir := filepath.Join(dayDir, "dag-run_20240115_120000Z_task-run", "attempt_20240115_120000_001Z_abc123")
	require.NoError(t, os.MkdirAll(attemptDir, 0750))
	data, err := json.Marshal(ir.DAGRunStatus{
		Name: "task-dag", DAGRunID: "task-run", AttemptID: "abc123", Status: ir.Failed,
		StartedAt: "2024-01-15T12:00:00Z", FinishedAt: "2024-01-15T12:01:00Z",
		RetryDisabled:  true,
		TriggerSubject: &ir.TriggerSubject{Type: "a2a-task", ID: "t1"},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(attemptDir, "status.jsonl"), append(data, '\n'), 0600))
	createDayDir(t, dayDir, 9, ir.Succeeded)

	// The first load writes the index; the second reads it.
	_, _, err = TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	require.True(t, fromIndex)
	require.Len(t, entries, 10)
	for _, entry := range entries {
		assert.Equal(t, entry.DagRunID == "task-run", entry.RetryDisabled, entry.DagRunID)
	}
}

func TestTryLoadForDay_StaleIndex_NewRun(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 10, ir.Succeeded)

	// Build index.
	_, _, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)

	// Add another run.
	runDir := filepath.Join(dayDir, "dag-run_20240115_130000Z_newrun")
	attemptDir := filepath.Join(runDir, "attempt_20240115_130000_001Z_xyz789")
	require.NoError(t, os.MkdirAll(attemptDir, 0750))
	st := ir.DAGRunStatus{Status: ir.Succeeded, StartedAt: "2024-01-15T13:00:00Z", FinishedAt: "2024-01-15T13:01:00Z"}
	data, _ := json.Marshal(st)
	require.NoError(t, os.WriteFile(filepath.Join(attemptDir, "status.jsonl"), append(data, '\n'), 0600))

	// Should detect new run and rebuild.
	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Len(t, entries, 11)
	assert.True(t, fromIndex)
}

func TestTryLoadForDay_StaleIndex_NewAttempt(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 10, ir.Succeeded)

	// Build index.
	_, _, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)

	// Add a new attempt to an existing run (simulating a retry).
	dirEntries := readDayDir(t, dayDir)
	for _, de := range dirEntries {
		if de.IsDir() {
			newAttemptDir := filepath.Join(dayDir, de.Name(), "a_20240115_130000_002Z_retry1")
			require.NoError(t, os.MkdirAll(newAttemptDir, 0750))
			st := ir.DAGRunStatus{Status: ir.Succeeded, StartedAt: "2024-01-15T13:00:00Z", FinishedAt: "2024-01-15T13:01:00Z"}
			data, _ := json.Marshal(st)
			require.NoError(t, os.WriteFile(filepath.Join(newAttemptDir, "status.jsonl"), append(data, '\n'), 0600))
			break
		}
	}

	// Should detect new attempt and rebuild.
	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Len(t, entries, 10)
	assert.True(t, fromIndex)

	// Verify the rebuilt index reflects the new attempt.
	found := false
	for _, e := range entries {
		if e.LatestAttemptDir == "a_20240115_130000_002Z_retry1" {
			found = true
			break
		}
	}
	assert.True(t, found, "Expected rebuilt index to contain the new attempt directory")
}

func TestTryLoadForDay_CorruptIndex(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 10, ir.Succeeded)

	// Write corrupt data to index file.
	require.NoError(t, os.WriteFile(filepath.Join(dayDir, IndexFileName), []byte("garbage"), 0600))

	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Len(t, entries, 10)
	assert.True(t, fromIndex) // Rebuilt and wrote new index.
}

func TestTryLoadForDay_VersionMismatch(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 10, ir.Succeeded)

	// Write index with wrong version.
	idx := &indexv1.DAGRunIndex{Version: 999}
	data, err := proto.Marshal(idx)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dayDir, IndexFileName), data, 0600))

	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Len(t, entries, 10)
	assert.True(t, fromIndex)
}

func TestDayIndexLookup(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 12, ir.Succeeded)
	_, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	require.True(t, fromIndex)
	created := time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC)

	// Change one run after the index was written.
	statusPath := filepath.Join(dayDir, "dag-run_20240115_120000Z_runB", "attempt_20240115_120000_001Z_abc123", "status.jsonl")
	f, err := os.OpenFile(statusPath, os.O_APPEND|os.O_WRONLY, 0600)
	require.NoError(t, err)
	_, err = f.WriteString(`{"status":3}` + "\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	index := NewDayIndex(dayDir, 12)
	_, ok := index.Lookup("dag-run_20240115_120000Z_runL", time.Now().Add(time.Hour))
	assert.False(t, ok, "a run created after the index was written")
	entry, ok := index.Lookup("dag-run_20240115_120000Z_runL", created)
	require.True(t, ok)
	assert.Equal(t, "runL", entry.DagRunID)
	assert.Equal(t, ir.Succeeded, entry.Status)
	assert.Equal(t, []string{"env=prod"}, entry.Labels)
	_, ok = index.Lookup("dag-run_20240115_120000Z_runC0", created)
	assert.False(t, ok, "a run the index does not hold")
	_, ok = index.Lookup("dag-run_20240115_120000Z_runB", created)
	assert.False(t, ok, "a run changed after the index was written")
	_, ok = index.Lookup("dag-run_20240115_120000Z_runA", created)
	assert.True(t, ok)
}

// A day index keeps only the entries its lookups can reach, counted from the
// first run looked up.
func TestDayIndexLookup_Reach(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 12, ir.Succeeded)
	_, _, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	created := time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC)

	index := NewDayIndex(dayDir, 2)
	for _, run := range []string{"runK", "runJ"} {
		_, ok := index.Lookup("dag-run_20240115_120000Z_"+run, created)
		assert.True(t, ok, run)
	}
	for _, run := range []string{"runL", "runI"} {
		_, ok := index.Lookup("dag-run_20240115_120000Z_"+run, created)
		assert.False(t, ok, run)
	}
}

func TestDayIndexLookup_NoUsableIndex(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 12, ir.Succeeded)
	created := time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC)

	_, ok := NewDayIndex(dayDir, 12).Lookup("dag-run_20240115_120000Z_runA", created)
	assert.False(t, ok, "no index")

	data, err := proto.Marshal(&indexv1.DAGRunIndex{
		Version: 999,
		Entries: []*indexv1.DAGRunIndexEntry{{DagRunDir: "dag-run_20240115_120000Z_runA"}},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dayDir, IndexFileName), data, 0600))
	_, ok = NewDayIndex(dayDir, 12).Lookup("dag-run_20240115_120000Z_runA", created)
	assert.False(t, ok, "an index of another version")
}

func TestDeleteIndex(t *testing.T) {
	dayDir := t.TempDir()

	indexPath := filepath.Join(dayDir, IndexFileName)
	require.NoError(t, os.WriteFile(indexPath, []byte("data"), 0600))

	DeleteIndex(dayDir)

	_, err := os.Stat(indexPath)
	assert.True(t, os.IsNotExist(err))
}

func TestDeleteIndex_NotExist(t *testing.T) {
	// Should not panic or error on non-existent file.
	DeleteIndex(t.TempDir())
}

func TestFilterDAGRunDirs(t *testing.T) {
	dir := t.TempDir()

	// Create some directories.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "dag-run_20240115_120000Z_abc"), 0750))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "dag-run_20240115_120000Z_def"), 0750))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "not-a-run"), 0750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file.txt"), []byte("hi"), 0600))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	filtered := filterDAGRunDirs(entries)
	assert.Len(t, filtered, 2)
}

func TestFindLatestAttempt(t *testing.T) {
	dir := t.TempDir()

	// Create current and legacy attempt directories.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "attempt_20240115_120000_001Z_aaa"), 0750))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "a_20240115_130000_002Z_bbb"), 0750))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "attempt_20240115_140000_002Z_later-legacy"), 0750))
	// Hidden attempt (dequeued).
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".a_20240115_140000_003Z_ccc"), 0750))

	latest, err := findLatestAttempt(dir)
	require.NoError(t, err)
	assert.Equal(t, "a_20240115_130000_002Z_bbb", latest)
}

func TestFindLatestAttempt_Empty(t *testing.T) {
	dir := t.TempDir()
	latest, err := findLatestAttempt(dir)
	require.NoError(t, err)
	assert.Empty(t, latest)
}

func TestParseDagRunID(t *testing.T) {
	assert.Equal(t, "myrun123", parseDagRunID("dag-run_20240115_120000Z_myrun123"))
	assert.Equal(t, "", parseDagRunID("invalid"))
}

func TestRebuildForDay_MixedStatuses(t *testing.T) {
	dayDir := t.TempDir()

	// Create 10 terminal + 2 active = 12 total
	createDayDir(t, dayDir, 10, ir.Succeeded)

	// Add 2 more active runs with different names.
	for i := range 2 {
		runName := fmt.Sprintf("dag-run_20240115_130000Z_active%d", i)
		runDir := filepath.Join(dayDir, runName)
		attemptDir := filepath.Join(runDir, "attempt_20240115_130000_001Z_abc123")
		require.NoError(t, os.MkdirAll(attemptDir, 0750))

		st := ir.DAGRunStatus{
			Name:      "test",
			DAGRunID:  fmt.Sprintf("active%d", i),
			AttemptID: "abc123",
			Status:    ir.Running,
			StartedAt: "2024-01-15T13:00:00Z",
		}
		data, err := json.Marshal(st)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(attemptDir, "status.jsonl"), append(data, '\n'), 0600))
	}

	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Len(t, entries, 12, "every run in the day is returned")
	assert.True(t, fromIndex, "the terminal runs are indexed even though two are still active")

	// The index is written for the finished runs only. Active runs are excluded
	// so they are rescanned until they reach a terminal state.
	idx, err := readIndex(filepath.Join(dayDir, IndexFileName))
	require.NoError(t, err)
	assert.Len(t, idx.Entries, 10, "only the terminal runs are indexed")
	for _, e := range idx.Entries {
		assert.NotContains(t, e.DagRunDir, "active", "active runs must not be indexed")
	}
}

func TestParseStatusFile_MultiLine(t *testing.T) {
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.jsonl")

	// Write multiple status lines (simulating updates during a run).
	line1 := `{"status":1,"startedAt":"2024-01-15T12:00:00Z"}`
	line2 := `{"status":4,"startedAt":"2024-01-15T12:00:00Z","finishedAt":"2024-01-15T12:01:00Z"}`
	content := line1 + "\n" + line2 + "\n"
	require.NoError(t, os.WriteFile(statusPath, []byte(content), 0600))

	status, err := parseStatusFile(statusPath)
	require.NoError(t, err)
	// Should return the last valid line (succeeded status).
	assert.Equal(t, ir.Succeeded, status.Status)
}

// A status file that ends in change records reads as its newest status.
func TestParseStatusFile_ChangeRecords(t *testing.T) {
	statusPath := filepath.Join(t.TempDir(), "status.jsonl")
	status := ir.DAGRunStatus{Name: "etl", Status: ir.Running}
	for i := range 10 {
		status.Nodes = append(status.Nodes, ir.NewNodeFromStep(ir.Step{Name: fmt.Sprintf("step%d", i)}))
	}
	var enc statusfile.Encoder
	var content []byte
	for _, st := range []ir.Status{ir.Running, ir.Succeeded} {
		status.Status = st
		status.Nodes[0].Status = ir.NodeSucceeded
		line, err := enc.Encode(status)
		require.NoError(t, err)
		content = append(append(content, line...), '\n')
	}
	require.Contains(t, string(content), "\n~")
	require.NoError(t, os.WriteFile(statusPath, content, 0600))

	got, err := parseStatusFile(statusPath)
	require.NoError(t, err)
	assert.Equal(t, ir.Succeeded, got.Status)
	assert.Equal(t, ir.NodeSucceeded, got.Nodes[0].Status)
}

func TestParseStatusFile_EmptyFile(t *testing.T) {
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.jsonl")
	require.NoError(t, os.WriteFile(statusPath, []byte(""), 0600))

	_, err := parseStatusFile(statusPath)
	assert.Error(t, err)
}

func TestParseStatusFile_AllInvalid(t *testing.T) {
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "status.jsonl")
	require.NoError(t, os.WriteFile(statusPath, []byte("not json\nalso not json\n"), 0600))

	_, err := parseStatusFile(statusPath)
	assert.Error(t, err)
}

func TestParseTimeToUnix_EdgeCases(t *testing.T) {
	// Empty string returns 0.
	assert.Equal(t, int64(0), parseTimeToUnix(""))

	// Invalid string returns 0.
	assert.Equal(t, int64(0), parseTimeToUnix("not-a-time"))

	// Valid RFC3339 returns correct unix timestamp.
	ts := parseTimeToUnix("2024-01-15T12:00:00Z")
	assert.Greater(t, ts, int64(0))
}

func TestParseDagRunID_MoreEdgeCases(t *testing.T) {
	// Empty string
	assert.Equal(t, "", parseDagRunID(""))

	// Prefix only
	assert.Equal(t, "", parseDagRunID("dag-run_"))

	// Valid with special characters in ID
	assert.Equal(t, "run-with-dashes", parseDagRunID("dag-run_20240115_120000Z_run-with-dashes"))
}

func TestRebuildForDay_WriteFailure(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 12, ir.Succeeded)

	require.NoError(t, os.MkdirAll(filepath.Join(dayDir, IndexFileName), 0750))

	entries, fromIndex, err := RebuildForDay(dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Len(t, entries, 12)
	assert.False(t, fromIndex, "should return false when index write fails")
}

func TestRebuildForDay_UnreadableStatus(t *testing.T) {
	dayDir := t.TempDir()

	runName := "dag-run_20240115_120000Z_badstatus"
	runDir := filepath.Join(dayDir, runName)
	attemptDir := filepath.Join(runDir, "attempt_20240115_120000_001Z_abc123")
	require.NoError(t, os.MkdirAll(attemptDir, 0750))

	statusPath := filepath.Join(attemptDir, "status.jsonl")
	require.NoError(t, os.MkdirAll(statusPath, 0750))

	entries, fromIndex, err := RebuildForDay(dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Empty(t, entries, "unreadable status should be skipped")
	assert.False(t, fromIndex)
}

func TestRebuildForDay_AttemptReadError(t *testing.T) {
	dayDir := t.TempDir()

	runName := "dag-run_20240115_120000Z_noperm"
	runDir := filepath.Join(dayDir, runName)
	require.NoError(t, os.MkdirAll(runDir, 0750))
	entries := readDayDir(t, dayDir)
	require.NoError(t, os.RemoveAll(runDir))
	testutil.BlockPathWithFile(t, runDir)

	_, _, err := RebuildForDay(dayDir, entries)
	require.Error(t, err, "should return error when findLatestAttempt fails")
}

func TestValidateIndex_RunDirDeleted(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 12, ir.Succeeded) // 12 so after deleting 1 we still have 11 >= MinRunsForIndex

	// Build index.
	_, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	require.True(t, fromIndex)

	// Delete one run dir.
	dirEntries := readDayDir(t, dayDir)
	for _, de := range dirEntries {
		if de.IsDir() {
			require.NoError(t, os.RemoveAll(filepath.Join(dayDir, de.Name())))
			break
		}
	}

	// Should detect missing dir and rebuild.
	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Len(t, entries, 11)
	assert.True(t, fromIndex, "should rebuild and write new index")
}

func TestValidateIndex_StatusFileModified(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 10, ir.Succeeded)

	// Build index.
	snapshot, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	require.True(t, fromIndex)

	// Modify a status file (append data to change size).
	dirEntries := readDayDir(t, dayDir)
	modifiedRunDir := ""
	for _, de := range dirEntries {
		if de.IsDir() {
			modifiedRunDir = de.Name()
			attemptDir := filepath.Join(dayDir, de.Name(), "attempt_20240115_120000_001Z_abc123")
			statusPath := filepath.Join(attemptDir, "status.jsonl")
			f, err := os.OpenFile(statusPath, os.O_APPEND|os.O_WRONLY, 0600)
			require.NoError(t, err)
			_, err = f.WriteString(`{"status":3}` + "\n")
			require.NoError(t, err)
			require.NoError(t, f.Close())
			break
		}
	}
	require.NotEmpty(t, modifiedRunDir)

	// Simulate an older rebuild finishing after the status update.
	require.NoError(t, writeIndex(dayDir, snapshot))

	// Should detect modified status and rebuild.
	entries, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Len(t, entries, 10)
	assert.True(t, fromIndex, "should rebuild and write new index")
	for _, entry := range entries {
		if entry.DagRunDir == modifiedRunDir {
			assert.Equal(t, ir.Aborted, entry.Status)
			return
		}
	}
	t.Fatalf("modified DAG run %q not found", modifiedRunDir)
}

func TestRebuildForDay_EmptyAttempts(t *testing.T) {
	dayDir := t.TempDir()

	// Create a run directory with no attempt subdirectories.
	runDir := filepath.Join(dayDir, "dag-run_20240115_120000Z_noattempts")
	require.NoError(t, os.MkdirAll(runDir, 0750))

	// Need at least MinRunsForIndex entries for TryLoadForDay to consider indexing.
	// But RebuildForDay doesn't have that restriction.
	entries, fromIndex, err := RebuildForDay(dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Empty(t, entries) // No valid attempts found.
	assert.False(t, fromIndex)
}

// TestTryLoadForDay_ReusesIndexedTerminalRunsWhileDayIsActive proves the partial
// index is actually consulted: a terminal run whose status file has been made
// unparseable, without changing its size or mtime, is still served from the
// index. A rescan would drop it, so its presence shows it was not re-read.
func TestTryLoadForDay_ReusesIndexedTerminalRunsWhileDayIsActive(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 10, ir.Succeeded)

	// One active run keeps the day from ever being fully terminal.
	activeDir := filepath.Join(dayDir, "dag-run_20240115_130000Z_active0")
	activeAttempt := filepath.Join(activeDir, "attempt_20240115_130000_001Z_abc123")
	require.NoError(t, os.MkdirAll(activeAttempt, 0750))
	activeStatus, err := json.Marshal(ir.DAGRunStatus{
		Name: "test", DAGRunID: "active0", AttemptID: "abc123",
		Status: ir.Running, StartedAt: "2024-01-15T13:00:00Z",
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(activeAttempt, "status.jsonl"), append(activeStatus, '\n'), 0600))

	// First load writes the index for the ten terminal runs.
	first, fromIndex, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	require.True(t, fromIndex)
	require.Len(t, first, 11)

	// Corrupt one indexed run's status in place, preserving size and mtime so the
	// entry still validates. Only a re-read would notice.
	victim := ""
	for _, e := range first {
		if e.DagRunDir != "dag-run_20240115_130000Z_active0" {
			victim = e.DagRunDir
			break
		}
	}
	require.NotEmpty(t, victim)

	statusPath := filepath.Join(dayDir, victim, "attempt_20240115_120000_001Z_abc123", "status.jsonl")
	original, err := os.ReadFile(statusPath)
	require.NoError(t, err)
	info, err := os.Stat(statusPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(statusPath, bytes.Repeat([]byte("x"), len(original)), 0600))
	require.NoError(t, os.Chtimes(statusPath, info.ModTime(), info.ModTime()))

	second, _, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)
	assert.Len(t, second, 11, "the corrupted run is served from the index, not re-read")

	found := false
	for _, e := range second {
		if e.DagRunDir == victim {
			found = true
			assert.Equal(t, ir.Succeeded, e.Status, "cached status survives the unreadable file")
		}
	}
	assert.True(t, found, "indexed run must still be present")
}

// TestTryLoadForDay_DoesNotRewriteIndexWhenTerminalSubsetIsUnchanged guards the
// cost of the partial index. A partial index never satisfies validateIndex, so
// every read reaches the rebuild path. Rewriting there would turn each read into
// a durable, fsync'd write proportional to the finished runs in the day.
func TestTryLoadForDay_DoesNotRewriteIndexWhenTerminalSubsetIsUnchanged(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 10, ir.Succeeded)

	// One active run keeps the day from ever being fully terminal.
	activeAttempt := filepath.Join(dayDir, "dag-run_20240115_130000Z_active0", "attempt_20240115_130000_001Z_abc123")
	require.NoError(t, os.MkdirAll(activeAttempt, 0750))
	activeStatus, err := json.Marshal(ir.DAGRunStatus{
		Name: "test", DAGRunID: "active0", AttemptID: "abc123",
		Status: ir.Running, StartedAt: "2024-01-15T13:00:00Z",
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(activeAttempt, "status.jsonl"), append(activeStatus, '\n'), 0600))

	// First read writes the index for the ten terminal runs.
	_, _, err = TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)

	indexPath := filepath.Join(dayDir, IndexFileName)
	before, err := os.Stat(indexPath)
	require.NoError(t, err)

	// Age the index so any rewrite is detectable by mtime.
	stale := before.ModTime().Add(-time.Hour)
	require.NoError(t, os.Chtimes(indexPath, stale, stale))

	// Further reads change nothing: the same ten runs are terminal, and the
	// active one is still active.
	for range 3 {
		_, _, err = TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
		require.NoError(t, err)
	}

	after, err := os.Stat(indexPath)
	require.NoError(t, err)
	assert.Equal(t, stale.UnixNano(), after.ModTime().UnixNano(),
		"reads must not rewrite an index whose terminal subset is unchanged")
}

// TestTryLoadForDay_RewritesIndexWhenAnotherRunFinishes confirms the skip does
// not stop the index growing as runs reach a terminal state.
func TestTryLoadForDay_RewritesIndexWhenAnotherRunFinishes(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 10, ir.Succeeded)

	runDir := filepath.Join(dayDir, "dag-run_20240115_130000Z_active0")
	attemptDir := filepath.Join(runDir, "attempt_20240115_130000_001Z_abc123")
	require.NoError(t, os.MkdirAll(attemptDir, 0750))
	statusPath := filepath.Join(attemptDir, "status.jsonl")

	writeStatus := func(st ir.Status) {
		data, err := json.Marshal(ir.DAGRunStatus{
			Name: "test", DAGRunID: "active0", AttemptID: "abc123",
			Status: st, StartedAt: "2024-01-15T13:00:00Z",
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(statusPath, append(data, '\n'), 0600))
	}

	writeStatus(ir.Running)
	_, _, err := TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)

	idx, err := readIndex(filepath.Join(dayDir, IndexFileName))
	require.NoError(t, err)
	require.Len(t, idx.Entries, 10, "the active run is not indexed while running")

	// The run finishes; the next read must pick it up.
	writeStatus(ir.Succeeded)
	_, _, err = TryLoadForDay(t.Context(), dayDir, readDayDir(t, dayDir))
	require.NoError(t, err)

	idx, err = readIndex(filepath.Join(dayDir, IndexFileName))
	require.NoError(t, err)
	assert.Len(t, idx.Entries, 11, "a newly finished run is added to the index")
}

// Calls of a batch that waited for a load whose caller ended share one new
// load.
func TestTryLoadForDay_SharesTheLoadAfterItsCallerEnds(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, MinRunsForIndex, ir.Succeeded)
	dirs := readDayDir(t, dayDir)
	synctest.Test(t, func(t *testing.T) {
		batch := persis.WithDAGRunListReadBatch(t.Context(), persis.NewDAGRunListReadBatch())
		// The loading call reads until it ends.
		loader, end := context.WithCancel(WithReadEach(batch, func(ctx context.Context, _ int, _ func(int) error) error {
			<-ctx.Done()
			return ctx.Err()
		}))
		// A load by a waiting call takes a second, for the others to join it.
		var loads atomic.Int32
		waiting := WithReadEach(batch, func(ctx context.Context, n int, read func(int) error) error {
			loads.Add(1)
			time.Sleep(time.Second)
			return readOneByOne(ctx, n, read)
		})
		go func() { _, _, _ = TryLoadForDay(loader, dayDir, dirs) }()
		synctest.Wait()
		for range 3 {
			go func() {
				entries, _, err := TryLoadForDay(waiting, dayDir, dirs)
				assert.NoError(t, err)
				assert.Len(t, entries, MinRunsForIndex)
			}()
		}
		synctest.Wait()
		end()
		synctest.Wait()
		require.Equal(t, int32(1), loads.Load())
		time.Sleep(2 * time.Second)
	})
}

// A load that the end of its call stops saves the finished runs it read
// beside those the index held, so each later load reads only the rest, and
// the day ends with the entries of a load that never stopped. A run read by a
// stopped load is then changed behind the index, so a later load that read it
// again would list the change.
func TestTryLoadForDay_ContinuesAStoppedLoad(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 20, ir.Succeeded)
	dirs := readDayDir(t, dayDir)
	want, _, err := TryLoadForDay(t.Context(), dayDir, dirs)
	require.NoError(t, err)
	DeleteIndex(dayDir)

	// stoppedLoad reads the runs at indexes, in that order, and then ends
	// its call.
	stoppedLoad := func(indexes ...int) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		ctx = WithReadEach(ctx, func(ctx context.Context, _ int, read func(int) error) error {
			for _, i := range indexes {
				if err := read(i); err != nil {
					return err
				}
			}
			stop()
			return ctx.Err()
		})
		_, _, err := TryLoadForDay(ctx, dayDir, dirs)
		require.ErrorIs(t, err, context.Canceled)
		for _, i := range indexes {
			matches, err := filepath.Glob(filepath.Join(dayDir, dirs[i].Name(), "*", "status.jsonl"))
			require.NoError(t, err)
			require.Len(t, matches, 1)
			info, err := os.Stat(matches[0])
			require.NoError(t, err)
			data, err := os.ReadFile(matches[0])
			require.NoError(t, err)
			// Same size and time, so the index still matches the run.
			require.NoError(t, os.WriteFile(matches[0], bytes.ReplaceAll(data, []byte("env=prod"), []byte("env=read")), 0600))
			require.NoError(t, os.Chtimes(matches[0], info.ModTime(), info.ModTime()))
		}
	}
	// The oldest twelve, enough for an index, then five newer runs read
	// before the load reaches those that the index holds.
	stoppedLoad(0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11)
	stoppedLoad(19, 18, 17, 16, 15)

	got, fromIndex, err := TryLoadForDay(t.Context(), dayDir, dirs)
	require.NoError(t, err)
	require.True(t, fromIndex)
	require.Equal(t, want, got)
}

// A stopped load leaves the fuller index that another load wrote meanwhile.
func TestTryLoadForDay_StoppedLoadKeepsAFullerIndex(t *testing.T) {
	dayDir := t.TempDir()
	createDayDir(t, dayDir, 20, ir.Succeeded)
	dirs := readDayDir(t, dayDir)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ctx = WithReadEach(ctx, func(ctx context.Context, _ int, read func(int) error) error {
		for i := range 12 {
			require.NoError(t, read(i))
		}
		_, _, err := TryLoadForDay(t.Context(), dayDir, dirs)
		require.NoError(t, err)
		stop()
		return ctx.Err()
	})
	_, _, err := TryLoadForDay(ctx, dayDir, dirs)
	require.ErrorIs(t, err, context.Canceled)
	idx, err := readIndex(filepath.Join(dayDir, IndexFileName))
	require.NoError(t, err)
	require.Len(t, idx.Entries, 20)
}
