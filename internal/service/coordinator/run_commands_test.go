// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/worker/coordreport"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// directClient reports statuses to a handler without a connection.
type directClient struct {
	coordinator.Client
	handler *coordinator.Handler
}

func (c directClient) ReportStatus(ctx context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	return c.handler.ReportStatus(ctx, req)
}

// A command goes only to a worker that holds the lease of the run and takes the
// command, and with each heartbeat until the stored status has the answer. The run
// does not park before that: its worker answers the command and reports again. That
// ends also when senders that raced left more commands than a status has answers.
func TestRunCommands(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	baseDir := filepath.Join(t.TempDir(), "dag-runs")
	repo := persis.NewDAGRunRepository(filedagrun.NewStore(baseDir), filedagrun.NewWorkDirStore(filepath.Join(baseDir, ".dag-run-work"), baseDir),
		persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "deploy", Steps: []ir.Step{{Name: "build"}}}
	root := ir.NewDAGRunRef(dag.Name, "run-1")
	attempt, err := repo.CreateAttempt(ctx, dag, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	running := ir.DAGRunStatus{
		Name: root.Name, DAGRunID: root.ID, Root: root, AttemptID: attempt.ID(), WorkerID: "worker-1",
		AttemptKey: ir.GenerateAttemptKey(root.Name, root.ID, root.Name, root.ID, attempt.ID()),
		Status:     ir.Running, Nodes: []*ir.Node{{Step: dag.Steps[0], Status: ir.NodeRunning}},
	}
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, running))
	require.NoError(t, attempt.Close(ctx))
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	handler := coordinator.NewHandler(coordinator.HandlerConfig{DAGRunRepository: repo, DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute})
	heartbeat := func(ops []string) []*coordinatorv1.RunCommand {
		t.Helper()
		resp, err := handler.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId: "worker-1", CommandOps: ops,
			RunningTasks: []*coordinatorv1.RunningTask{{AttemptKey: running.AttemptKey, DagName: root.Name, DagRunId: root.ID}},
		})
		require.NoError(t, err)
		require.Empty(t, resp.CancelledRuns)
		return resp.Commands
	}
	ring := func(op string) coordinatorv1.CommandSupport {
		t.Helper()
		resp, err := handler.GetDAGRunStatus(ctx, &coordinatorv1.GetDAGRunStatusRequest{DagName: root.Name, DagRunId: root.ID, CommandOp: op})
		require.NoError(t, err)
		return resp.CommandSupport
	}

	cmd, err := dagrun.NewHoldCommand(dagrun.Target{Step: "build"}, true, "alice", time.Now())
	require.NoError(t, err)
	log := attempt.(interface{ ControlLog() dagrun.ControlLog }).ControlLog()
	require.NoError(t, log.Append(cmd))
	assert.Empty(t, heartbeat(dagrun.WorkerCommandOps()))
	now := time.Now().UnixMilli()
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: running.AttemptKey, AttemptID: attempt.ID(), WorkerID: "worker-1", DAGRun: root, Root: root,
		ClaimedAt: now, LastHeartbeatAt: now,
	}))
	assert.Equal(t, coordinatorv1.CommandSupport_COMMAND_SUPPORT_UNKNOWN, ring(cmd.Op))
	assert.Empty(t, heartbeat(nil))
	assert.Equal(t, coordinatorv1.CommandSupport_COMMAND_SUPPORT_NOT_TAKEN, ring(cmd.Op))
	for range 2 {
		assert.Len(t, heartbeat(dagrun.WorkerCommandOps()), 1)
	}
	// A log that cannot be read is read again without a ring.
	var file string
	require.NoError(t, filepath.WalkDir(baseDir, func(path string, _ fs.DirEntry, err error) error {
		if strings.Contains(filepath.Base(path), cmd.ID) {
			file = path
		}
		return err
	}))
	command, err := os.ReadFile(file)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, []byte("{"), 0600))
	assert.Empty(t, heartbeat(dagrun.WorkerCommandOps()))
	require.NoError(t, os.WriteFile(file, command, 0600))
	assert.Len(t, heartbeat(dagrun.WorkerCommandOps()), 1)
	assert.Equal(t, coordinatorv1.CommandSupport_COMMAND_SUPPORT_TAKEN, ring(cmd.Op))

	for range dagrun.MaxAnswers {
		later, err := dagrun.NewHoldCommand(dagrun.Target{Step: "build"}, true, "alice", time.Now())
		require.NoError(t, err)
		require.NoError(t, log.Append(later))
	}
	client := directClient{handler: handler}
	ended := running
	ended.Status = ir.Succeeded
	require.NoError(t, coordreport.NewStatusPusher(client, "worker-1", "").Push(ctx, ended))

	stored, err := attempt.ReadStatusUncached(ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Succeeded, stored.Status)
	require.Len(t, stored.Answers, dagrun.MaxAnswers)
	assert.Equal(t, cmd.ID, stored.Answers[0].ID)
	assert.NotEmpty(t, stored.Answers[0].Reason)
	left, err := log.Commands()
	require.NoError(t, err)
	assert.Len(t, left, 1)
}
