// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/stretchr/testify/require"
)

func TestCreateDAGRunAndAttemptSyncParentDirs(t *testing.T) {
	baseDir := t.TempDir()
	root := NewDataRoot(baseDir, "my-dag")
	ts := persis.TimeInUTC{Time: time.Date(2026, 12, 17, 15, 52, 58, 0, time.UTC)}

	var synced []string
	fileutil.OnSyncDirForTest(t, func(path string) error {
		synced = append(synced, filepath.Clean(path))
		return nil
	})

	run, err := root.CreateDAGRun(ts, "run-v2-9")
	require.NoError(t, err)

	// Every newly created directory's parent from the leaf up to baseDir must be synced.
	expectedCreateRun := []string{
		filepath.Join(root.dagRunsDir, "2026", "12", "17"),
		filepath.Join(root.dagRunsDir, "2026", "12"),
		filepath.Join(root.dagRunsDir, "2026"),
		root.dagRunsDir,
		filepath.Dir(root.dagRunsDir),
		baseDir,
	}
	for _, dir := range expectedCreateRun {
		require.Contains(t, synced, dir, "CreateDAGRun must sync parent directory %s", dir)
	}

	synced = nil
	att, err := run.CreateAttempt(context.Background(), ts, nil, "att-1")
	require.NoError(t, err)
	require.Contains(t, synced, filepath.Clean(run.baseDir), "CreateAttempt must sync run directory")

	// Writer.Open must sync the attempt directory when status.jsonl is first created.
	synced = nil
	w := NewWriter(att.file)
	require.NoError(t, w.Open())
	require.NoError(t, w.Close(context.Background()))
	require.Contains(t, synced, filepath.Dir(att.file), "Writer.Open must sync parent dir when creating status.jsonl")

	// Re-opening an already-existing status.jsonl does not need to re-sync its parent dir.
	synced = nil
	w2 := NewWriter(att.file)
	require.NoError(t, w2.Open())
	require.NoError(t, w2.Close(context.Background()))
	require.Empty(t, synced)

	// CreateSubDAGRun must sync both the run directory and the children directory.
	synced = nil
	_, err = run.CreateSubDAGRun(context.Background(), "sub-run-1")
	require.NoError(t, err)
	require.Contains(t, synced, filepath.Join(run.baseDir, SubDAGRunsDir))
	require.Contains(t, synced, filepath.Clean(run.baseDir))
}
