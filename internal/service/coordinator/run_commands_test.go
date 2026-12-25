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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/worker/coordreport"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// damageCommand makes the saved command id below baseDir unreadable until repair is called.
func damageCommand(t *testing.T, baseDir, id string) (repair func()) {
	t.Helper()
	var file string
	require.NoError(t, filepath.WalkDir(baseDir, func(path string, _ fs.DirEntry, err error) error {
		if strings.Contains(filepath.Base(path), id) {
			file = path
		}
		return err
	}))
	command, err := os.ReadFile(file)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, []byte("{"), 0600))
	return func() { require.NoError(t, os.WriteFile(file, command, 0600)) }
}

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
	repair := damageCommand(t, baseDir, cmd.ID)
	assert.Empty(t, heartbeat(dagrun.WorkerCommandOps()))
	repair()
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

// Only the worker that runs a DAG run changes the child run that waits below it, by a
// command that the coordinator recorded for that run and by the path that the stored
// statuses show. The call again gets the same answer and changes nothing. A scheduler
// continues the child run when the worker did not learn of the change.
func TestChangeChildRun(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	baseDir := filepath.Join(t.TempDir(), "dag-runs")
	repo := persis.NewDAGRunRepository(filedagrun.NewStore(baseDir), filedagrun.NewWorkDirStore(filepath.Join(baseDir, ".dag-run-work"), baseDir),
		persis.DAGRunRepositoryOptions{ResumeWatches: store.NewResumeWatchStore(testutil.NewMemoryBackend().Collection("resume-watches"))})
	root, child := ir.NewDAGRunRef("release", "run-1"), ir.NewDAGRunRef("service", "run-2")
	write := func(ref ir.DAGRunRef, status ir.DAGRunStatus) dagrun.Attempt {
		t.Helper()
		opts := persis.DAGRunCreateAttemptOptions{}
		if ref != root {
			opts.RootDAGRun = root
		}
		attempt, err := repo.CreateAttempt(ctx, &ir.DAG{Name: ref.Name, Steps: []ir.Step{status.Nodes[0].Step}}, time.Now(), ref.ID, opts)
		require.NoError(t, err)
		status.Name, status.DAGRunID, status.Root, status.AttemptID, status.WorkerID = ref.Name, ref.ID, root, attempt.ID(), "worker-1"
		status.AttemptKey = ir.GenerateAttemptKey(root.Name, root.ID, ref.Name, ref.ID, attempt.ID())
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, status))
		require.NoError(t, attempt.Close(ctx))
		return attempt
	}
	owner := write(root, ir.DAGRunStatus{Status: ir.Running, Nodes: []*ir.Node{{
		Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: child.Name}}, Status: ir.NodeWaiting, SubRuns: []ir.SubDAGRun{{DAGRunID: child.ID}},
	}}})
	waiting := write(child, ir.DAGRunStatus{Status: ir.Waiting, Parent: root, Nodes: []*ir.Node{{
		Step: ir.Step{Name: "deploy"}, Status: ir.NodeOnHold, Hold: &ir.StepHold{By: "alice"},
	}}})
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	now := time.Now().UnixMilli()
	attemptKey := ir.GenerateAttemptKey(root.Name, root.ID, root.Name, root.ID, owner.ID())
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, AttemptID: owner.ID(), WorkerID: "worker-1", DAGRun: root, Root: root,
		ClaimToken: "claim-1", ClaimedAt: now, LastHeartbeatAt: now,
	}))
	handler := coordinator.NewHandler(coordinator.HandlerConfig{DAGRunRepository: repo, DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute})

	release := func(callStep string) string {
		t.Helper()
		target := dagrun.Target{Path: []dagrun.RetryHop{{Step: callStep, RunID: child.ID}}, Step: "deploy"}
		cmd, err := dagrun.NewHoldCommand(target, false, "bob", time.Now())
		require.NoError(t, err)
		require.NoError(t, owner.(interface{ ControlLog() dagrun.ControlLog }).ControlLog().Append(cmd))
		return cmd.ID
	}
	commandID := release("call")
	change := func(mutate func(*coordinatorv1.ChangeChildRunRequest)) (*coordinatorv1.ChangeChildRunResponse, error) {
		req := &coordinatorv1.ChangeChildRunRequest{
			Caller:   &coordinatorv1.CallerAttempt{WorkerId: "worker-1", AttemptKey: attemptKey, AttemptId: owner.ID(), ClaimToken: "claim-1"},
			DagRunId: root.ID, CommandId: commandID,
		}
		if mutate != nil {
			mutate(req)
		}
		return handler.ChangeChildRun(ctx, req)
	}
	stored := func() *ir.DAGRunStatus {
		t.Helper()
		status, err := waiting.ReadStatusUncached(ctx)
		require.NoError(t, err)
		return status
	}
	before := stored()

	otherPath := release("other")
	retry := func(callStep string) *coordinatorv1.RunCommand {
		t.Helper()
		target := dagrun.Target{Path: []dagrun.RetryHop{{Step: callStep, RunID: child.ID}}, Step: "deploy", Failure: "failure-1"}
		cmd, err := dagrun.NewRerunCommand(target, dagrun.RerunOptions{}, "bob", time.Now())
		require.NoError(t, err)
		sent, err := convert.CommandsToProto("", []dagrun.Command{cmd})
		require.NoError(t, err)
		return sent[0]
	}
	for name, tc := range map[string]struct {
		mutate func(*coordinatorv1.ChangeChildRunRequest)
		want   codes.Code
	}{
		"OtherWorker": {func(req *coordinatorv1.ChangeChildRunRequest) { req.Caller.WorkerId = "worker-2" }, codes.PermissionDenied},
		"OtherClaim":  {func(req *coordinatorv1.ChangeChildRunRequest) { req.Caller.ClaimToken = "claim-2" }, codes.PermissionDenied},
		"OtherRun":    {func(req *coordinatorv1.ChangeChildRunRequest) { req.DagRunId = child.ID }, codes.PermissionDenied},
		"OtherPath":   {func(req *coordinatorv1.ChangeChildRunRequest) { req.CommandId = otherPath }, codes.FailedPrecondition},
		"RetryPath":   {func(req *coordinatorv1.ChangeChildRunRequest) { req.Retry = retry("other") }, codes.FailedPrecondition},
	} {
		_, err := change(tc.mutate)
		assert.Equal(t, tc.want, status.Code(err), "%s: %v", name, err)
	}
	resp, err := change(func(req *coordinatorv1.ChangeChildRunRequest) { req.CommandId = "withdrawn" })
	require.NoError(t, err)
	assert.Equal(t, dagrun.RefusedStale, resp.Refusal)
	repair := damageCommand(t, baseDir, commandID)
	_, err = change(nil)
	assert.Equal(t, codes.Unavailable, status.Code(err), "a command that cannot be read is not withdrawn: %v", err)
	repair()
	resp, err = change(func(req *coordinatorv1.ChangeChildRunRequest) { req.CheckOnly = true })
	require.NoError(t, err)
	assert.Empty(t, resp.Refusal)
	resp, err = change(func(req *coordinatorv1.ChangeChildRunRequest) { req.Retry = retry("call") })
	require.NoError(t, err)
	assert.Equal(t, dagrun.RefusedWaiting, resp.Refusal)
	assert.Equal(t, before, stored())

	var changed *ir.DAGRunStatus
	for range 2 {
		resp, err := change(nil)
		require.NoError(t, err)
		assert.Empty(t, resp.Refusal)
		assert.True(t, resp.GoesOn)
		if changed == nil {
			changed = stored()
			continue
		}
		assert.Equal(t, changed, stored())
	}
	assert.Equal(t, ir.Queued, changed.Status)
	assert.Equal(t, []ir.CommandAnswer{{ID: commandID, Verdict: ir.CommandApplied}}, changed.Answers)

	// The worker has got no response, and its run ends its steps.
	parked, err := owner.ReadStatusUncached(ctx)
	require.NoError(t, err)
	parked.Status = ir.Waiting
	require.NoError(t, coordreport.NewStatusPusher(directClient{handler: handler}, "worker-1", "").Push(ctx, *parked))
	watches, err := repo.ResumeWatches().List(ctx)
	require.NoError(t, err)
	require.Len(t, watches, 1)
	assert.Equal(t, child, watches[0].DAGRun)
	assert.Equal(t, "deploy", watches[0].Step)
}
