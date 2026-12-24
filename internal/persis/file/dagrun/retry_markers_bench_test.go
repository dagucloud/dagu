// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/stretchr/testify/require"
)

// BenchmarkStoreRetryScanWarm times a warm scan of one DAG's runs that all
// failed, then succeeded, used up their retries or await a retry, with
// markers written fresh or eleven minutes before. It reports the statuses
// that the scan leaves in a status cache of the default size, which the UI
// shares.
func BenchmarkStoreRetryScanWarm(b *testing.B) {
	now := time.Now().UTC()
	from := persis.NewUTC(now.Add(-24 * time.Hour))
	for _, outcome := range []string{"succeeded", "exhausted", "awaiting"} {
		b.Run(outcome, func(b *testing.B) {
			for _, runs := range []int{1500, 4000} {
				b.Run(strconv.Itoa(runs), func(b *testing.B) {
					root := b.TempDir()
					markerDir := seedRetriedRuns(b, root, runs, outcome, now)
					for _, age := range []string{"fresh", "aged"} {
						if age == "aged" {
							markedAt(b, markerDir, time.Now().Add(-11*time.Minute))
						}
						for _, scan := range []string{"full", "marked"} {
							b.Run(age+"/"+scan, func(b *testing.B) {
								benchmarkRetryScan(b, root, markerDir, scan == "marked", from)
							})
						}
					}
				})
			}
		})
	}
}

// benchmarkRetryScan times a warm full or marked scan of the runs in root.
func benchmarkRetryScan(b *testing.B, root, markerDir string, marked bool, from persis.TimeInUTC) {
	ctx := context.Background()
	statuses := fileutil.NewCache[*ir.DAGRunStatus]("bench", 2000, time.Hour)
	baseDir := filepath.Join(root, "dag-runs")
	repository := persis.NewDAGRunRepository(
		filedagrun.NewStore(baseDir, filedagrun.WithRetryMarkerDir(markerDir), filedagrun.WithHistoryFileCache(statuses)),
		filedagrun.NewWorkDirStore(filepath.Join(root, "dag-run-work"), baseDir),
		persis.DAGRunRepositoryOptions{},
	)
	list := repository.ListRetryCandidates
	if marked {
		list = repository.ListMarkedRetryCandidates
	}
	_, err := list(ctx, from)
	require.NoError(b, err)
	b.ResetTimer()
	for range b.N {
		_, err := list(ctx, from)
		require.NoError(b, err)
	}
	b.ReportMetric(float64(statuses.Size()), "cached-statuses")
}

// seedRetriedRuns writes runs of one DAG that failed, and then succeeded,
// failed with no retry left, or stayed failed with retries left, and returns
// the directory of their markers.
func seedRetriedRuns(b *testing.B, root string, runs int, outcome string, now time.Time) string {
	b.Helper()
	ctx := context.Background()
	repository, markerDir := newMarkedRepository(root)
	dag := retryCandidateDAG()
	for i := range runs {
		ts := now.Add(-time.Duration(i+1) * 10 * time.Second)
		runID := fmt.Sprintf("run-%05d", i)
		attempt, err := repository.CreateAttempt(ctx, dag, ts, runID, persis.DAGRunCreateAttemptOptions{AttemptID: runID + "-attempt"})
		require.NoError(b, err)
		require.NoError(b, attempt.Open(ctx))
		status := ir.InitialStatus(dag)
		status.DAGRunID = runID
		status.AttemptID = attempt.ID()
		status.Status = ir.Failed
		status.StartedAt = ts.Format(time.RFC3339)
		status.FinishedAt = ts.Add(time.Second).Format(time.RFC3339)
		require.NoError(b, attempt.Write(ctx, status))
		switch outcome {
		case "exhausted":
			status.AutoRetryCount = dag.RetryPolicy.Limit
			require.NoError(b, attempt.Write(ctx, status))
		case "succeeded":
			status.Status = ir.Succeeded
			require.NoError(b, attempt.Write(ctx, status))
		}
		require.NoError(b, attempt.Close(ctx))
	}
	return markerDir
}
