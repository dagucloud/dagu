// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	persisttestutil "github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	pb "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/require"
)

func TestLateRetryAcknowledgement(t *testing.T) {
	ctx := t.Context()
	f := newHoldFixture(t, holdWait)
	repoDir := t.TempDir()
	repo := testutil.NewFileDAGRunRepository(repoDir, persis.DAGRunRepositoryOptions{})
	active := newTestActiveDistributedRunStore(f.baseDir)
	q := store.NewQueueStore(persisttestutil.NewMemoryBackend().Collection(persis.CollectionQueue))
	dispatches := f.dispatches
	barrier := &pauseClaimLease{DispatchTaskStore: newTestDispatchTaskStore(f.baseDir), entered: make(chan struct{}), resume: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(barrier.resume) })
	defer resume()
	first := NewHandler(HandlerConfig{
		DAGRunRepository: repo, DispatchTaskStore: dispatches, DAGRunLeaseStore: f.leases,
		WorkerHeartbeatStore: f.heartbeats, ActiveDistributedRunStore: active,
	})
	second := NewHandler(HandlerConfig{
		DAGRunRepository:  testutil.NewFileDAGRunRepository(repoDir, persis.DAGRunRepositoryOptions{}),
		DispatchTaskStore: barrier, DAGRunLeaseStore: newTestDAGRunLeaseStore(f.baseDir),
		WorkerHeartbeatStore: f.heartbeats, ActiveDistributedRunStore: newTestActiveDistributedRunStore(f.baseDir),
	})
	t.Cleanup(func() { first.Close(context.Background()); second.Close(context.Background()) })

	const id, workerID = "late-ack", "worker-cpu"
	task := cpuTask(id)
	dag, err := spec.LoadYAML(ctx, []byte(task.Definition), spec.WithName("routed"))
	require.NoError(t, err)
	ref := ir.NewDAGRunRef(dag.Name, id)
	seed := ir.DAGRunStatus{Name: ref.Name, DAGRunID: ref.ID, AttemptID: "source", Root: ref, Status: ir.Failed, Nodes: ir.NewNodesFromSteps(dag.Steps)}
	seed.AttemptKey = dispatch.AttemptKeyForStatus(&seed, seed.AttemptID)
	attempt, err := repo.CreateAttempt(ctx, dag, time.Now().Add(-time.Second), id, persis.DAGRunCreateAttemptOptions{AttemptID: seed.AttemptID})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, seed))
	require.NoError(t, attempt.Close(ctx))
	read := func() *ir.DAGRunStatus {
		t.Helper()
		a, err := repo.FindAttempt(ctx, ref)
		require.NoError(t, err)
		saved, err := a.ReadStatusUncached(ctx)
		require.NoError(t, err)
		return saved
	}
	labels := map[string]string{"type": "cpu"}
	f.heartbeat(t, workerID, labels)
	enqueue := func() string {
		t.Helper()
		receipt, err := queue.EnqueueRetryWithReceipt(ctx, repo, q, dag, read(), queue.EnqueueRetryOptions{Leases: f.leases})
		require.NoError(t, err)
		return receipt
	}
	poll := func() *pb.Task {
		t.Helper()
		pending := cpuTask(id)
		pending.Operation = pb.Operation_OPERATION_RETRY
		pending.AttemptId = "scheduler"
		pending.PreviousStatus, err = convert.DAGRunStatusToProto(read())
		require.NoError(t, err)
		reply, err := first.Dispatch(ctx, &pb.DispatchRequest{Task: pending})
		require.NoError(t, err)
		require.Equal(t, seed.AttemptID, reply.AttemptId)
		pollCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		polled, err := first.Poll(pollCtx, &pb.PollRequest{WorkerId: workerID, PollerId: "p", Labels: labels})
		require.NoError(t, err)
		require.NotNil(t, polled.Task)
		return polled.Task
	}
	report := func(claim *pb.Task, generation string, result ir.Status) {
		t.Helper()
		saved := read()
		saved.Status, saved.QueuedAt, saved.ClaimToken, saved.ClaimKey = result, generation, claim.ClaimToken, claim.AttemptKey
		wire, err := convert.DAGRunStatusToProto(saved)
		require.NoError(t, err)
		answer, err := first.ReportStatus(ctx, &pb.ReportStatusRequest{WorkerId: workerID, Status: wire})
		require.NoError(t, err)
		require.True(t, answer.Accepted, answer.Error)
	}

	generationA := enqueue()
	a := poll()
	req := &pb.AckTaskClaimRequest{WorkerId: workerID, ClaimToken: a.ClaimToken, AttemptKey: a.AttemptKey}
	type ackResult struct {
		response *pb.AckTaskClaimResponse
		err      error
	}
	slow := make(chan ackResult, 1)
	go func() {
		response, err := second.AckTaskClaim(ctx, req)
		slow <- ackResult{response, err}
	}()
	select {
	case <-barrier.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("acknowledgment did not reach the lease barrier")
	}
	ack, err := first.AckTaskClaim(ctx, req)
	require.NoError(t, err)
	require.True(t, ack.Accepted, ack.Error)
	report(a, generationA, ir.Failed)

	generationB := enqueue()
	require.NotEqual(t, generationA, generationB)
	resume()
	select {
	case old := <-slow:
		require.NoError(t, old.err)
		require.False(t, old.response.Accepted)
	case <-time.After(3 * time.Second):
		t.Fatal("old acknowledgment did not return")
	}
	require.Equal(t, generationB, read().QueuedAt)
	_, err = f.leases.Get(ctx, a.AttemptKey)
	require.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
	_, err = active.Get(ctx, a.AttemptKey)
	require.ErrorIs(t, err, dispatch.ErrActiveRunNotFound)

	b := poll()
	require.Equal(t, a.AttemptKey, b.AttemptKey)
	require.NotEqual(t, a.ClaimToken, b.ClaimToken)
	ack, err = first.AckTaskClaim(ctx, &pb.AckTaskClaimRequest{WorkerId: workerID, ClaimToken: b.ClaimToken, AttemptKey: b.AttemptKey})
	require.NoError(t, err)
	require.True(t, ack.Accepted, ack.Error)
	lease, err := f.leases.Get(ctx, b.AttemptKey)
	require.NoError(t, err)
	require.Equal(t, b.ClaimToken, lease.ClaimToken)
	require.Equal(t, generationB, lease.QueuedAt)
	indexed, err := active.Get(ctx, b.AttemptKey)
	require.NoError(t, err)
	require.Equal(t, b.ClaimToken, indexed.ClaimToken)
	report(b, generationB, ir.Succeeded)
	require.Equal(t, ir.Succeeded, read().Status)
	require.Equal(t, generationB, read().QueuedAt)
}

type pauseClaimLease struct {
	dispatch.DispatchTaskStore
	entered chan struct{}
	resume  chan struct{}
}

func (s *pauseClaimLease) MarkClaimLeasing(ctx context.Context, token string) error {
	if err := s.DispatchTaskStore.MarkClaimLeasing(ctx, token); err != nil {
		return err
	}
	close(s.entered)
	<-s.resume
	return nil
}
