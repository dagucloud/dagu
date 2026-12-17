// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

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
