// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/stretchr/testify/require"
)

// The first run of a DAG creates every directory from the store's own down
// to the attempt's, some of them while taking the DAG's lock. Each new entry
// must reach stable storage, as must those of a sub-run created later.
func TestCreateAttemptDurable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := NewStore(filepath.Join(dir, "dag-runs"))
	synced := recordDirSyncs(t)

	root, err := store.CreateAttempt(ctx, persis.DAGRunCreateAttemptRequest{
		DAG: &ir.DAG{Name: "etl"}, Timestamp: time.Now(), DAGRunID: "run-1",
	})
	require.NoError(t, err)
	runDir := filepath.Dir(attemptDir(root))
	requireSyncedDown(t, *synced, dir, runDir)

	*synced = nil
	sub, err := store.CreateAttempt(ctx, persis.DAGRunCreateAttemptRequest{
		DAG: &ir.DAG{Name: "load"}, Timestamp: time.Now(), DAGRunID: "sub-1",
		RootDAGRun: ir.NewDAGRunRef("etl", "run-1"),
	})
	require.NoError(t, err)
	requireSyncedDown(t, *synced, runDir, filepath.Dir(attemptDir(sub)))
}

func TestAbortSyncFailure(t *testing.T) {
	ctx := t.Context()
	store := NewStore(t.TempDir())
	attempt, err := store.CreateAttempt(ctx, persis.DAGRunCreateAttemptRequest{
		DAG: &ir.DAG{Name: "etl"}, Timestamp: time.Now(), DAGRunID: "run-1",
	})
	require.NoError(t, err)
	fail := true
	fileutil.OnSyncDirForTest(t, func(path string) error {
		if fail && path == attemptDir(attempt) {
			return os.ErrPermission
		}
		return nil
	})
	for range 2 {
		err = attempt.Abort(ctx)
		require.ErrorIs(t, err, os.ErrPermission)
		require.ErrorIs(t, err, dagrun.ErrStopSyncUnconfirmed)
		require.ErrorContains(t, err, "run may already be stopping")
		stopped, err := attempt.IsAborting(ctx)
		require.NoError(t, err)
		require.True(t, stopped)
	}
	fail = false
	require.NoError(t, attempt.Abort(ctx))
}

// Opening a status file that does not exist yet creates it, and its entry
// must reach stable storage before records are written to it.
func TestWriterOpenDurable(t *testing.T) {
	dir := t.TempDir()
	synced := recordDirSyncs(t)

	w := NewWriter(filepath.Join(dir, JSONLStatusFile))
	require.NoError(t, w.Open())
	t.Cleanup(func() { _ = w.Close(context.Background()) })

	require.Contains(t, *synced, dir)
}

// recordDirSyncs makes fileutil.SyncDir record each directory it is given.
func recordDirSyncs(t *testing.T) *[]string {
	t.Helper()
	var synced []string
	fileutil.OnSyncDirForTest(t, func(path string) error {
		synced = append(synced, path)
		return nil
	})
	return &synced
}

// attemptDir returns the directory that holds the attempt's status file.
func attemptDir(attempt dagrun.Attempt) string {
	return filepath.Dir(attempt.(*Attempt).file)
}

// requireSyncedDown requires that top and each directory below it down to
// bottom were synced.
func requireSyncedDown(t *testing.T, synced []string, top, bottom string) {
	t.Helper()
	rel, err := filepath.Rel(top, bottom)
	require.NoError(t, err)
	dir := top
	require.Contains(t, synced, dir)
	for name := range strings.SplitSeq(rel, string(filepath.Separator)) {
		dir = filepath.Join(dir, name)
		require.Contains(t, synced, dir)
	}
}
