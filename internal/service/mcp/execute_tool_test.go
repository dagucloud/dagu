// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// A refused start or stop keeps the reason the API gives it, and a refused
// stop the run's status, so a client that starts runs with its own dagRunId
// can tell its own earlier start from a conflict with another run.
func TestExecuteRefusalCarriesReason(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dataDir := t.TempDir()
	cfg := &config.Config{}
	cfg.Paths.DataDir = dataDir
	cfg.Paths.DAGRunsDir = filepath.Join(dataDir, "dag-runs")
	cfg.Paths.ProcDir = filepath.Join(dataDir, "proc")
	cfg.Paths.QueueDir = filepath.Join(dataDir, "queue")
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true}

	runs := persisfile.NewDAGRunRepository(cfg)
	procs := persisfile.NewProcRepository(cfg)
	queueStore := persiststore.NewQueueStore(persisfile.NewBackend(cfg.Paths).Collection(persis.CollectionQueue))
	dags := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	api := frontendapi.New(dags, runs, queueStore, procs, runtime.NewManager(runs, procs, cfg), cfg, nil, nil, prometheus.NewRegistry(), nil)
	session := connectTestClient(t, ctx, NewServer(api))

	// seed stores the DAG and writes one run of it directly, so no process
	// runs, and returns the run's attempt ID.
	seed := func(name, yaml, dagRunID string, status ir.Status) string {
		t.Helper()
		require.NoError(t, dags.Create(ctx, name, []byte(yaml)))
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		attempt, err := runs.CreateAttempt(ctx, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		runStatus := ir.InitialStatus(dag)
		runStatus.DAGRunID = dagRunID
		runStatus.AttemptID = attempt.ID()
		runStatus.Status = status
		require.NoError(t, attempt.Write(ctx, runStatus))
		require.NoError(t, attempt.Close(ctx))
		return attempt.ID()
	}
	seed("job", "name: job\nsteps:\n  - run: echo hi\n", "done", ir.Succeeded)
	busyAttempt := seed("busy", "name: busy\nsteps:\n  - run: echo hi\n", "busy-1", ir.Succeeded)
	seed("svc", "name: svc\nrestart_policy: always\nrestart_wait_sec: 5\nsteps:\n  - run: echo hi\n", "svc-1", ir.Queued)

	// A live process of busy makes a singleton start of it conflict.
	handle, err := procs.Acquire(ctx, (&ir.DAG{Name: "busy"}).ProcGroup(), proc.ProcMeta{
		Name: "busy", DAGRunID: "busy-1", AttemptID: busyAttempt, RootName: "busy", RootDAGRunID: "busy-1",
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, handle.Stop(ctx)) })

	for _, tc := range []struct {
		name    string
		args    map[string]any
		code    string
		reason  string
		details map[string]any
	}{
		{
			name:   "duplicate run ID",
			args:   map[string]any{"action": executeActionStart, "name": "job", "dagRunId": "done"},
			code:   executeErrorConflict,
			reason: "run_id_exists",
		},
		{
			name:   "singleton",
			args:   map[string]any{"action": executeActionStart, "name": "busy", "singleton": true},
			code:   executeErrorConflict,
			reason: "singleton_running",
		},
		{
			name:   "service",
			args:   map[string]any{"action": executeActionStart, "name": "svc"},
			code:   executeErrorConflict,
			reason: "service_running",
		},
		{
			name:    "stop of a run that is not running",
			args:    map[string]any{"action": executeActionStop, "name": "job", "dagRunId": "done"},
			code:    executeErrorInvalidToolInput,
			reason:  "not_running",
			details: map[string]any{"status": "succeeded"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := callTool(t, ctx, session, toolExecute, tc.args)
			require.True(t, result.IsError)
			output := structuredMap(t, result)
			require.Equal(t, tc.code, output["code"], output)
			require.Equal(t, tc.reason, output["reason"], output)
			if tc.details == nil {
				require.NotContains(t, output, "details")
			} else {
				require.Equal(t, tc.details, output["details"])
			}
		})
	}
}
