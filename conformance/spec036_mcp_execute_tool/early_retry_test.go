// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec036_mcp_execute_tool_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/mcptest"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/test"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestLegacyWorkerEarlyRetryFailure(t *testing.T) {
	legacy := os.Getenv("SPEC036_LEGACY_WORKER")
	if legacy == "" {
		t.Skip("set SPEC036_LEGACY_WORKER to a pre-retry Dagu binary")
	}
	binary := test.Setup(t, test.WithBuiltExecutable()).Config.Paths.Executable
	fixture := startRetryServices(t, binary)
	dagu := fixture.dagu
	const name, runID = "early_retry", "load-failure"
	counter := dagu.ProjectPath("executions")
	definition := fmt.Sprintf("queue: retry_queue\nworker_selector: {retry-test: 'yes'}\nsteps:\n  - name: count\n    run: %q\n",
		"echo ran >> "+test.PosixQuote(test.ShellPath(counter))+"; exit 1")
	dagu.WriteFile(name+".yaml", definition)
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "retry-test", Version: "1"}, nil).
		Connect(mcptest.Context(t), &mcpsdk.StreamableClientTransport{Endpoint: fixture.baseURL + "/mcp", DisableStandaloneSSE: true}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	seed := fixture.startWorker(t, "seed-worker", "yes")
	dagu.RunWithEnv(fixture.env, "enqueue", "--run-id="+runID, name+".yaml").ExpectExitCode(0)
	dagu.WaitForStatus(fixture.env, runID, name+".yaml", "Failed")
	seed.Stop()

	tmp := t.TempDir()
	private := filepath.Join(tmp, "dagu", "worker-dags")
	require.NoError(t, os.MkdirAll(filepath.Dir(private), 0o700))
	require.NoError(t, os.WriteFile(private, []byte("worker temporary directory unavailable"), 0o600))
	worker := dagu.WithBinary(legacy).StartWithEnv(append(fixture.env, "TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp),
		"worker", "--worker.id=test-worker", "--worker.max-active-runs=1", "--worker.health-port=0",
		"--worker.labels=retry-test=yes", "--worker.coordinators="+fixture.coordinator)
	t.Cleanup(func() {
		if t.Failed() {
			worker.Stop()
			t.Log(worker.FailureOutput())
		}
	})
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: fixture.dataDir, DAGRunsDir: fixture.runsDir}}
	repo := persisfile.NewDAGRunRepository(cfg)
	stores := persisfile.NewServerStores(cfg)
	ref := ir.NewDAGRunRef(name, runID)
	read := func() *ir.DAGRunStatus {
		t.Helper()
		attempt, err := repo.FindAttempt(t.Context(), ref)
		require.NoError(t, err)
		saved, err := attempt.ReadStatusUncached(t.Context())
		require.NoError(t, err)
		return saved
	}
	prior := read()

	result := callExecute(t, session, map[string]any{
		"action": "retry", "name": name, "dagRunId": runID, "wait": true, "waitTimeoutSeconds": 3,
	})
	require.False(t, result.IsError)
	wait := mcptest.StructuredMap(t, result)
	require.Equal(t, false, wait["completed"])
	require.NotContains(t, wait, "run")
	queued := read()
	require.Equal(t, ir.Queued, queued.Status)
	require.Equal(t, prior.AttemptID, queued.AttemptID)
	require.NotEmpty(t, queued.QueuedAt)
	require.Eventually(t, func() bool {
		lease, err := stores.DAGRunLeaseStore.Get(t.Context(), queued.AttemptKey)
		return err == nil && lease.QueuedAt == queued.QueuedAt
	}, 8*time.Second, 50*time.Millisecond)

	// Use the production recovery loop over the same files, with a short
	// lease period so this fixture need not wait for the service's defaults.
	reaper := coordinator.NewHandler(coordinator.HandlerConfig{
		DAGRunRepository: repo, DAGRunLeaseStore: stores.DAGRunLeaseStore,
		DispatchTaskStore: stores.DispatchTaskStore, WorkerHeartbeatStore: stores.WorkerHeartbeatStore,
		ActiveDistributedRunStore: stores.ActiveDistributedRunStore,
		StaleLeaseThreshold:       time.Second, StaleHeartbeatThreshold: time.Second,
	})
	ctx, stop := context.WithCancel(t.Context())
	defer func() { stop(); reaper.WaitZombieDetector(); reaper.Close(context.Background()) }()
	reaper.StartZombieDetector(ctx, 50*time.Millisecond)
	dagu.WaitForStatus(fixture.env, runID, name+".yaml", "Failed")
	failed := read()
	require.Equal(t, queued.AttemptID, failed.AttemptID)
	require.Equal(t, queued.QueuedAt, failed.QueuedAt)
	require.Equal(t, dispatch.DistributedLeaseExpiredReason("test-worker"), failed.Error)
	require.Eventually(t, func() bool {
		_, err := stores.DAGRunLeaseStore.Get(t.Context(), failed.AttemptKey)
		return errors.Is(err, dispatch.ErrDAGRunLeaseNotFound)
	}, 3*time.Second, 25*time.Millisecond)

	worker.Stop()
	logs := worker.FailureOutput()
	require.Equal(t, 1, strings.Count(logs, "Executing remote task"), logs)
	require.Equal(t, 1, strings.Count(logs, "Failed to load DAG on worker"), logs)
	require.Equal(t, 1, strings.Count(logs, "Failed to report load failure status"), logs)
	lines, err := os.ReadFile(counter)
	require.NoError(t, err)
	require.Len(t, strings.Fields(string(lines)), 1)
	t.Logf("wait completed=%v, reclaimed status=%s, legacy claims=1, script executions=1", wait["completed"], failed.Status)
}
