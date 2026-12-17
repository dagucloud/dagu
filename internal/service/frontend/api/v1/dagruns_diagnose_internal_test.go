// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

func TestDiagnosisMergedOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "merged.log")
	require.NoError(t, os.WriteFile(path, []byte("permission denied"), 0o600))
	var d runDiagnosis
	d.failure(nil, &ir.Node{Stdout: path, Stderr: path}, "failed")
	require.Equal(t, map[string]any{"available": false}, d.failed[0]["stderr"])
	d.failure(nil, &ir.Node{Stderr: path}, "failed")
	require.Equal(t, []string{"permission denied"}, d.failed[1]["stderr"].(map[string]any)["matched"])
}

func TestDiagnosisQueuedStop(t *testing.T) {
	a := &API{coordinatorCli: &retryCoordinatorRecorder{}}
	attempt := &manualStepAttempt{dag: &ir.DAG{WorkerSelector: map[string]string{"pool": "workers"}}}
	status := &ir.DAGRunStatus{Status: ir.Queued}
	require.Empty(t, a.diagnosisQueuedStop(t.Context(), attempt, status))

	status.WorkerID = "assigned-worker"
	require.Equal(t, "queued_worker_assigned", a.diagnosisQueuedStop(t.Context(), attempt, status))

	attempt.dag.ForceLocal = true
	require.Equal(t, "queued_use_dequeue", a.diagnosisQueuedStop(t.Context(), attempt, status))
}
