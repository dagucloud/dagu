// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

const (
	dequeueDAGName  = "nightly"
	dequeueDAGRunID = "run-1"
)

// dequeueFixture serves the Dagu API over file stores holding one run in a
// given status, with an item in its queue while the run is active. The run is
// written directly, so no process runs.
type dequeueFixture struct {
	svc     *Service
	runs    *persis.DAGRunRepository
	queues  queue.QueueStore
	dag     *ir.DAG
	dataDir string
}

func newDequeueFixture(t *testing.T, status ir.Status, opts ...frontendapi.APIOption) *dequeueFixture {
	t.Helper()

	ctx := context.Background()
	dataDir := t.TempDir()
	cfg := &config.Config{}
	cfg.Paths.DataDir = dataDir
	cfg.Paths.DAGRunsDir = filepath.Join(dataDir, "dag-runs")
	cfg.Paths.ProcDir = filepath.Join(dataDir, "proc")
	cfg.Paths.QueueDir = filepath.Join(dataDir, "queue")
	cfg.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true}
	// A queue for the DAG makes a retry enqueue instead of launching a process.
	cfg.Queues.Enabled = true
	cfg.Queues.Config = []config.QueueConfig{{Name: dequeueDAGName, MaxActiveRuns: 1}}

	runs := persisfile.NewDAGRunRepository(cfg)
	procs := persisfile.NewProcRepository(cfg)
	queueStore := persiststore.NewQueueStore(persisfile.NewBackend(cfg.Paths).Collection(persis.CollectionQueue))
	dags := testutil.NewFileDAGRepository(t.TempDir(), filedag.WithSkipExamples(true))
	api := frontendapi.New(dags, runs, queueStore, procs, runtime.NewManager(runs, procs, cfg), cfg, nil, nil, prometheus.NewRegistry(), nil, opts...)

	dag, err := spec.LoadYAML(ctx, []byte("name: "+dequeueDAGName+"\nsteps:\n  - name: main\n    run: \"true\"\n"))
	require.NoError(t, err)

	fixture := &dequeueFixture{svc: &Service{api: api}, runs: runs, queues: queueStore, dag: dag, dataDir: dataDir}
	fixture.addRun(t, dequeueDAGRunID, status, time.Now())
	return fixture
}

// addRun writes a run created at createdAt in status, after mutate, and
// queues it while it is active. A failed run has started and has a failed
// step.
func (f *dequeueFixture) addRun(t *testing.T, dagRunID string, status ir.Status, createdAt time.Time, mutate ...func(*ir.DAGRunStatus)) {
	t.Helper()

	ctx := context.Background()
	attempt, err := f.runs.CreateAttempt(ctx, f.dag, createdAt, dagRunID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	runStatus := ir.InitialStatus(f.dag)
	runStatus.DAGRunID = dagRunID
	runStatus.AttemptID = attempt.ID()
	runStatus.Status = status
	if status == ir.Failed {
		runStatus.StartedAt = createdAt.UTC().Format(time.RFC3339)
		runStatus.FinishedAt = runStatus.StartedAt
		runStatus.Nodes[0].Status = ir.NodeFailed
	}
	for _, fn := range mutate {
		fn(&runStatus)
	}
	require.NoError(t, attempt.Write(ctx, runStatus))
	require.NoError(t, attempt.Close(ctx))
	if status.IsActive() {
		require.NoError(t, f.queues.Enqueue(ctx, dequeueDAGName, queue.QueuePriorityLow, ir.NewDAGRunRef(dequeueDAGName, dagRunID)))
	}
}

// queuedRetry marks a queued run as a retry queued on an attempt that ran, as
// a retry leaves it.
func queuedRetry(status *ir.DAGRunStatus) {
	status.TriggerType = ir.TriggerTypeRetry
	status.StartedAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	status.FinishedAt = status.StartedAt
	status.Nodes[0].Status = ir.NodeFailed
}

// dequeue calls dagu_execute action=dequeue for dagRunID and returns whether
// the call failed and its structured output.
func (f *dequeueFixture) dequeue(t *testing.T, ctx context.Context, dagRunID string) (bool, map[string]any) {
	t.Helper()
	return f.execute(t, ctx, executeActionDequeue, dagRunID)
}

// execute calls dagu_execute with action for dagRunID and returns whether
// the call failed and its structured output.
func (f *dequeueFixture) execute(t *testing.T, ctx context.Context, action, dagRunID string) (bool, map[string]any) {
	t.Helper()

	raw, err := json.Marshal(map[string]any{
		"action":   action,
		"name":     dequeueDAGName,
		"dagRunId": dagRunID,
	})
	require.NoError(t, err)
	result, err := f.svc.executeTool(ctx, &mcpsdk.CallToolRequest{
		Params: &mcpsdk.CallToolParamsRaw{Name: toolExecute, Arguments: raw},
	})
	require.NoError(t, err)
	output, ok := result.StructuredContent.(map[string]any)
	require.True(t, ok)
	return result.IsError, output
}

func (f *dequeueFixture) queueLen(t *testing.T) int {
	t.Helper()

	n, err := f.queues.Len(context.Background(), dequeueDAGName)
	require.NoError(t, err)
	return n
}

func (f *dequeueFixture) status(t *testing.T) ir.Status {
	t.Helper()
	return f.runStatus(t).Status
}

func (f *dequeueFixture) runStatus(t *testing.T) *ir.DAGRunStatus {
	t.Helper()
	return f.runStatusOf(t, dequeueDAGRunID)
}

func (f *dequeueFixture) runStatusOf(t *testing.T, dagRunID string) *ir.DAGRunStatus {
	t.Helper()

	attempt, err := f.runs.FindAttempt(context.Background(), ir.NewDAGRunRef(dequeueDAGName, dagRunID))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(context.Background())
	require.NoError(t, err)
	return status
}

// A run with no earlier attempt leaves run history once dequeued.
func TestDequeueQueuedRun(t *testing.T) {
	t.Parallel()

	fixture := newDequeueFixture(t, ir.Queued)

	failed, output := fixture.dequeue(t, context.Background(), dequeueDAGRunID)
	require.False(t, failed, output)
	require.Equal(t, executeActionDequeue, output["action"])
	require.Equal(t, dequeueDAGName, output["dagName"])
	require.Equal(t, dequeueDAGRunID, output["dagRunId"])
	require.Equal(t, daguapi.StatusAborted, output["status"])
	require.Equal(t, daguapi.StatusLabelAborted, output["statusLabel"])
	require.Zero(t, fixture.queueLen(t))
	_, err := fixture.runs.FindAttempt(context.Background(), ir.NewDAGRunRef(dequeueDAGName, dequeueDAGRunID))
	require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
}

func TestDequeueRunningRun(t *testing.T) {
	t.Parallel()

	fixture := newDequeueFixture(t, ir.Running)

	failed, output := fixture.dequeue(t, context.Background(), dequeueDAGRunID)
	require.True(t, failed)
	require.Equal(t, executeErrorInvalidToolInput, output["code"])
	require.Contains(t, output["message"], "not queued: running")
	require.Equal(t, ir.Running, fixture.status(t))
	require.Equal(t, 1, fixture.queueLen(t))
}

func TestDequeueUnknownRun(t *testing.T) {
	t.Parallel()

	fixture := newDequeueFixture(t, ir.Queued)

	failed, output := fixture.dequeue(t, context.Background(), "missing")
	require.True(t, failed)
	require.Equal(t, executeErrorResourceNotFound, output["code"])
	require.Equal(t, 1, fixture.queueLen(t))
}

func TestDequeueRequiresExecuteRole(t *testing.T) {
	t.Parallel()

	fixture := newDequeueFixture(t, ir.Queued, frontendapi.WithAuthService(viewerAuth{}))
	ctx := auth.WithUser(context.Background(), auth.NewUser("viewer", "", auth.RoleViewer))

	failed, output := fixture.dequeue(t, ctx, dequeueDAGRunID)
	require.True(t, failed)
	require.Equal(t, executeErrorUnauthorized, output["code"])
	require.Equal(t, ir.Queued, fixture.status(t))
	require.Equal(t, 1, fixture.queueLen(t))
}

// A failure the API does not describe to callers, such as a run whose saved
// DAG definition is gone, must not expose server paths.
func TestDequeueHidesUnexpectedFailure(t *testing.T) {
	t.Parallel()

	fixture := newDequeueFixture(t, ir.Queued)
	attempt, err := fixture.runs.FindAttempt(context.Background(), ir.NewDAGRunRef(dequeueDAGName, dequeueDAGRunID))
	require.NoError(t, err)
	require.NoError(t, filepath.WalkDir(fixture.dataDir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == "dag.json" {
			return os.Remove(path)
		}
		return err
	}))
	_, err = attempt.ReadDAG(context.Background())
	require.Error(t, err)

	failed, output := fixture.dequeue(t, context.Background(), dequeueDAGRunID)
	require.True(t, failed)
	require.Equal(t, executeErrorInternal, output["code"])
	require.NotContains(t, output["message"], fixture.dataDir)
	require.Equal(t, 1, fixture.queueLen(t))
}

// A retry is queued on the attempt that already ran. The shared dequeue would
// remove that attempt, so dagu_execute refuses it and changes nothing.
func TestDequeueRefusesQueuedRetry(t *testing.T) {
	t.Parallel()

	fixture := newDequeueFixture(t, ir.Failed)
	failed := fixture.runStatus(t)

	retryFailed, output := fixture.execute(t, context.Background(), executeActionRetry, dequeueDAGRunID)
	require.False(t, retryFailed, output)
	require.Equal(t, ir.Queued, fixture.status(t))

	dequeueFailed, output := fixture.dequeue(t, context.Background(), dequeueDAGRunID)
	require.True(t, dequeueFailed)
	require.Equal(t, executeErrorConflict, output["code"])
	require.Equal(t, "queued_retry", output["reason"])
	require.Equal(t, 1, fixture.queueLen(t))
	status := fixture.runStatus(t)
	require.Equal(t, failed.AttemptID, status.AttemptID)
	require.Equal(t, ir.Queued, status.Status)
	require.Equal(t, ir.NodeFailed, status.Nodes[0].Status)
}

// Edit & Retry seeds a new run as a queued retry that has not started, so it
// dequeues as any other queued run.
func TestDequeueEditRetryRun(t *testing.T) {
	t.Parallel()

	fixture := newDequeueFixture(t, ir.Failed)
	ctx := context.Background()
	const seededRunID = "run-2"
	_, seeded, err := intake.SeedRun(ctx, intake.SeedRequest{
		DAGRunRepository: fixture.runs,
		DAG:              fixture.dag,
		DAGRunID:         seededRunID,
		TriggerType:      ir.TriggerTypeRetry,
		LogBaseDir:       filepath.Join(fixture.dataDir, "logs"),
		ArtifactBaseDir:  filepath.Join(fixture.dataDir, "artifacts"),
	})
	require.NoError(t, err)
	require.NoError(t, fixture.queues.Enqueue(ctx, dequeueDAGName, queue.QueuePriorityLow, seeded.DAGRun()))

	failed, output := fixture.dequeue(t, ctx, seededRunID)
	require.False(t, failed, output)
	require.Equal(t, daguapi.StatusLabelAborted, output["statusLabel"])
	require.Zero(t, fixture.queueLen(t))
	require.Equal(t, ir.Failed, fixture.status(t))
}

// A run ID of latest names that run, not the newest run: the refusal must
// check the run the dequeue would act on.
func TestDequeueLiteralLatestRunID(t *testing.T) {
	t.Parallel()

	fixture := newDequeueFixture(t, ir.Queued)
	fixture.addRun(t, "latest", ir.Queued, time.Now().Add(-time.Hour), queuedRetry)

	failed, output := fixture.dequeue(t, context.Background(), "latest")
	require.True(t, failed)
	require.Equal(t, executeErrorConflict, output["code"])
	require.Equal(t, "queued_retry", output["reason"])
	require.Equal(t, ir.Queued, fixture.runStatusOf(t, "latest").Status)
	require.Equal(t, ir.Queued, fixture.status(t))
	require.Equal(t, 2, fixture.queueLen(t))
}

// A viewer is refused for its role before the run's state is judged.
func TestDequeueViewerQueuedRetry(t *testing.T) {
	t.Parallel()

	fixture := newDequeueFixture(t, ir.Queued, frontendapi.WithAuthService(viewerAuth{}))
	fixture.addRun(t, "retried", ir.Queued, time.Now().Add(-time.Hour), queuedRetry)
	ctx := auth.WithUser(context.Background(), auth.NewUser("viewer", "", auth.RoleViewer))

	failed, output := fixture.dequeue(t, ctx, "retried")
	require.True(t, failed)
	require.Equal(t, executeErrorUnauthorized, output["code"])
	status := fixture.runStatusOf(t, "retried")
	require.Equal(t, ir.Queued, status.Status)
	require.Equal(t, ir.NodeFailed, status.Nodes[0].Status)
}

// A status file that cannot be read is a storage failure, not a missing run.
func TestDequeueUnreadableStatus(t *testing.T) {
	t.Parallel()

	fixture := newDequeueFixture(t, ir.Queued)
	require.NoError(t, filepath.WalkDir(fixture.dataDir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Name() == "status.jsonl" {
			return os.WriteFile(path, []byte("{not json\n"), 0o600)
		}
		return err
	}))
	var logs bytes.Buffer
	ctx := logger.WithLogger(context.Background(), logger.NewLogger(logger.WithWriter(&logs)))

	failed, output := fixture.dequeue(t, ctx, dequeueDAGRunID)
	require.True(t, failed)
	require.Equal(t, executeErrorInternal, output["code"])
	require.NotContains(t, output["message"], fixture.dataDir)
	require.Contains(t, logs.String(), "Failed to dequeue DAG-run")
	require.Equal(t, 1, fixture.queueLen(t))
}
