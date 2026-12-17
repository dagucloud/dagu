// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
)

// A run record stores its log path relative to paths.log_dir only while
// projects are on, and reads back the same path either way.
func TestDAGRunRepositoryRunPaths(t *testing.T) {
	for _, tc := range []struct {
		name     string
		projects bool
		stored   string
	}{
		{name: "ProjectsOff", projects: false},
		{name: "ProjectsOn", projects: true, stored: "./etl/dag-run_run-1/dag-run.log"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			home := t.TempDir()
			cfg := &config.Config{ProjectsEnabled: tc.projects}
			cfg.Paths.DataDir = filepath.Join(home, "data")
			cfg.Paths.DAGRunsDir = filepath.Join(home, "data", "dag-runs")
			cfg.Paths.LogDir = filepath.Join(home, "logs")
			cfg.Paths.ArtifactDir = filepath.Join(home, "data", "artifacts")
			logFile := filepath.Join(cfg.Paths.LogDir, "etl", "dag-run_run-1", "dag-run.log")
			if tc.stored == "" {
				tc.stored = logFile
			}
			repo := persisfile.NewDAGRunRepository(cfg)

			attempt, err := repo.CreateAttempt(ctx, &ir.DAG{Name: "etl"}, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			require.NoError(t, attempt.Open(ctx))
			require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: "etl", DAGRunID: "run-1", Status: ir.Succeeded, Log: logFile}))
			require.NoError(t, attempt.Close(ctx))

			stored, err := filedagrun.ParseStatusFile(statusFile(t, cfg.Paths.DAGRunsDir))
			require.NoError(t, err)
			assert.Equal(t, tc.stored, stored.Log)

			found, err := repo.FindAttempt(ctx, ir.NewDAGRunRef("etl", "run-1"))
			require.NoError(t, err)
			status, err := found.ReadStatus(ctx)
			require.NoError(t, err)
			assert.Equal(t, logFile, status.Log)
		})
	}
}

func TestLiveRetryInboxIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := &config.Config{}
	cfg.Paths.DAGRunsDir = filepath.Join(t.TempDir(), "dag-runs")
	repository := persisfile.NewDAGRunRepository(cfg)
	current := repository.LiveRetryInbox()
	preview := persis.NewDAGRunRepository(nil, nil, persis.DAGRunRepositoryOptions{
		LiveRetries: persisfile.NewCollection(filepath.Join(cfg.Paths.DAGRunsDir, ".live-retries")),
	}).LiveRetryInbox()
	req := dagrun.LiveRetry{
		ID: "live-retry", Root: ir.NewDAGRunRef("sample", "run"), State: dagrun.LiveRetryPending,
	}
	require.NoError(t, current.Create(ctx, req))
	offered, err := preview.Pending(ctx, ir.DAGRunRef{})
	require.NoError(t, err)
	require.Empty(t, offered)

	_, err = preview.Get(ctx, req.Root, req.ID)
	require.ErrorIs(t, err, persis.ErrNotFound)
	offered, err = current.Pending(ctx, req.Root)
	require.NoError(t, err)
	require.Len(t, offered, 1)
	require.Equal(t, req.ID, offered[0].ID)

	retired := persis.NewDAGRunRepository(nil, nil, persis.DAGRunRepositoryOptions{
		LiveRetries: persisfile.NewCollection(filepath.Join(cfg.Paths.DAGRunsDir, ".live-retries-v2")),
	}).LiveRetryInbox()
	require.NoError(t, retired.Create(ctx, req))
	// The new inbox scans its own requests, and the janitor retires old ones.
	require.NoError(t, repository.PruneLiveRetries(ctx, time.Now().Add(11*time.Minute)))
	_, err = retired.Get(ctx, req.Root, req.ID)
	require.ErrorIs(t, err, persis.ErrNotFound)
}

func TestPruneLiveRetriesAcrossRoots(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := &config.Config{}
	cfg.Paths.DAGRunsDir = filepath.Join(t.TempDir(), "dag-runs")
	writer := persisfile.NewDAGRunRepository(cfg)
	reader := persisfile.NewDAGRunRepository(cfg)
	inbox := writer.LiveRetryInbox()
	now := time.Now()
	for _, state := range []dagrun.LiveRetryState{dagrun.LiveRetryPending, dagrun.LiveRetryAuthorized, dagrun.LiveRetryAccepted} {
		root := ir.NewDAGRunRef("sample", string(state))
		require.NoError(t, inbox.Create(ctx, dagrun.LiveRetry{ID: "request", Root: root, State: state, OwnerWorker: "worker", CarrierAttemptKey: "carrier"}))
	}
	require.NoError(t, reader.PruneLiveRetries(ctx, now.Add(9*time.Minute)))
	accepted := ir.NewDAGRunRef("sample", string(dagrun.LiveRetryAccepted))
	require.NoError(t, inbox.Confirm(ctx, accepted, "request", "worker", "carrier"))
	require.NoError(t, reader.PruneLiveRetries(ctx, now.Add(11*time.Minute)))
	for _, state := range []dagrun.LiveRetryState{dagrun.LiveRetryPending, dagrun.LiveRetryAuthorized, dagrun.LiveRetryAccepted} {
		_, err := inbox.Get(ctx, ir.NewDAGRunRef("sample", string(state)), "request")
		require.ErrorIs(t, err, persis.ErrNotFound)
	}
}

func statusFile(t *testing.T, root string) string {
	t.Helper()
	var found string
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == filedagrun.JSONLStatusFile {
			found = path
		}
		return err
	}))
	require.NotEmpty(t, found)
	return found
}
