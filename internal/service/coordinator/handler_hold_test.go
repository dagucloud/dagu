// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	persistestutil "github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/testutil"

	// The mcp.call and http.request steps of the definitions above declare
	// connections.
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin/http"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin/mcp"
)

// holdWait outlasts any test, so a held task stays claimable until a test
// runs the reaper past the deadline with an explicit clock. A short wait
// would let a slow runner pass the deadline before a worker polls.
const holdWait = time.Minute

// holdFixture wires a coordinator over the shared stores with one healthy
// worker, so a task whose selector that worker does not carry has nowhere to
// go until another worker registers.
type holdFixture struct {
	baseDir    string
	h          *Handler
	runs       *mockDAGRunStore
	heartbeats dispatch.WorkerHeartbeatStore
	dispatches dispatch.DispatchTaskStore
	leases     dispatch.DAGRunLeaseStore
}

func newHoldFixture(t *testing.T, wait time.Duration) *holdFixture {
	t.Helper()
	registerCommandExecutorCapsForCoordinatorTest()
	baseDir := t.TempDir()
	f := &holdFixture{
		baseDir:    baseDir,
		runs:       newMockDAGRunStore(),
		heartbeats: newTestWorkerHeartbeatStore(baseDir),
		dispatches: newTestDispatchTaskStore(baseDir),
		leases:     newTestDAGRunLeaseStore(baseDir),
	}
	f.heartbeat(t, "worker-gpu", map[string]string{"type": "gpu"})
	f.h = NewHandler(HandlerConfig{
		DAGRunRepository:     f.runs.repository,
		DispatchTaskStore:    f.dispatches,
		DAGRunLeaseStore:     f.leases,
		WorkerHeartbeatStore: f.heartbeats,
		WorkerWaitTimeout:    wait,
	})
	t.Cleanup(func() { f.h.Close(context.Background()) })
	return f
}

// heartbeat records a heartbeat of a worker of this release, as this
// coordinator records it.
func (f *holdFixture) heartbeat(t *testing.T, workerID string, labels map[string]string) {
	t.Helper()
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: workerID, Labels: labels, LastHeartbeatAt: time.Now().UnixMilli(),
		ConnectionTokens: true, ConnectionConsumers: spec.SupportedConnectionConsumers(),
	}))
}

// heartbeatOlder records a heartbeat of a worker of a release that reports
// no connection consumers.
func (f *holdFixture) heartbeatOlder(t *testing.T, workerID string, labels map[string]string) {
	t.Helper()
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: workerID, Labels: labels, LastHeartbeatAt: time.Now().UnixMilli(),
	}))
}

func cpuTask(runID string) *coordinatorv1.Task {
	return &coordinatorv1.Task{
		Operation:      coordinatorv1.Operation_OPERATION_START,
		DagRunId:       runID,
		Target:         "routed",
		Definition:     "steps:\n  - name: wait\n    run: sleep 1\n",
		WorkerSelector: map[string]string{"type": "cpu"},
	}
}

func (f *holdFixture) status(t *testing.T, runID string) *ir.DAGRunStatus {
	t.Helper()
	attempt := f.runs.attempts[runID]
	require.NotNil(t, attempt, "attempt %s", runID)
	runStatus, err := attempt.ReadStatus(t.Context())
	require.NoError(t, err)
	return runStatus
}

// pollNone asserts that a worker polling with labels is handed nothing. Poll
// long-polls until its context ends, so the wait is bounded here.
func (f *holdFixture) pollNone(t *testing.T, workerID string, labels map[string]string) {
	t.Helper()
	f.pollNoneWith(t, &coordinatorv1.PollRequest{WorkerId: workerID, PollerId: "p-none", Labels: labels})
}

// pollNoneWith asserts that req is handed nothing.
func (f *holdFixture) pollNoneWith(t *testing.T, req *coordinatorv1.PollRequest) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	polled, err := f.h.Poll(ctx, req)
	if err != nil {
		require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
		require.True(t, errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded, "unexpected poll error: %v", err)
		return
	}
	assert.Nil(t, polled.GetTask(), "worker %s must not be handed a task", req.WorkerId)
}

// ackFirstClaim has a matching worker poll for the held task and acknowledge
// its claim, as a worker does before it starts the run, and returns the
// coordinator's answer.
func (f *holdFixture) ackFirstClaim(t *testing.T, workerID string, labels map[string]string) *coordinatorv1.AckTaskClaimResponse {
	t.Helper()
	f.heartbeat(t, workerID, labels)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	polled, err := f.h.Poll(ctx, &coordinatorv1.PollRequest{WorkerId: workerID, PollerId: "p-ack", Labels: labels})
	require.NoError(t, err)
	require.NotNil(t, polled.Task)
	ack, err := f.h.AckTaskClaim(t.Context(), &coordinatorv1.AckTaskClaimRequest{
		ClaimToken: polled.Task.ClaimToken, WorkerId: workerID, AttemptKey: polled.Task.AttemptKey,
	})
	require.NoError(t, err)
	return ack
}

// A held run that was dequeued before a worker took it, which removes the
// run, or that has a stop request, is not started by a worker that registers
// later: the coordinator refuses the claim, and ends a stopped run.
func TestHeldRunThatNoLongerWaitsIsNotStarted(t *testing.T) {
	t.Parallel()

	cpu := map[string]string{"type": "cpu"}

	dequeued := newHoldFixture(t, time.Hour)
	_, err := dequeued.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: cpuTask("run-dequeued")})
	require.NoError(t, err)
	dequeued.runs.mu.Lock()
	delete(dequeued.runs.attempts, "run-dequeued")
	dequeued.runs.mu.Unlock()
	ack := dequeued.ackFirstClaim(t, "worker-cpu", cpu)
	assert.False(t, ack.Accepted)

	stopped := newHoldFixture(t, time.Hour)
	_, err = stopped.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: cpuTask("run-stopped")})
	require.NoError(t, err)
	require.NoError(t, stopped.runs.attempts["run-stopped"].Abort(t.Context()))
	ack = stopped.ackFirstClaim(t, "worker-cpu", cpu)
	assert.False(t, ack.Accepted)
	// The stop ends the run, which no longer waits for a worker.
	runStatus := stopped.status(t, "run-stopped")
	assert.Equal(t, ir.Aborted, runStatus.Status)
	assert.Equal(t, notStartedCancellationReason, runStatus.Error)
}

func conditionOf(conditions []ir.DAGRunCondition, conditionType string) (ir.DAGRunCondition, bool) {
	for _, condition := range conditions {
		if condition.Type == conditionType {
			return condition, true
		}
	}
	return ir.DAGRunCondition{}, false
}

// With no healthy worker matching the selector, the dispatch is accepted,
// the run waits as Queued under the queue's own conditions, and the first
// matching worker to poll takes it.
func TestDispatchHoldsUntilMatchingWorker(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, time.Hour)
	ctx := t.Context()

	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: cpuTask("run-held")})
	require.NoError(t, err)

	runStatus := f.status(t, "run-held")
	assert.Equal(t, ir.Queued, runStatus.Status)
	assert.NotEmpty(t, runStatus.QueuedAt)
	runnable, ok := conditionOf(runStatus.Conditions, ir.DAGRunConditionRunnable)
	require.True(t, ok)
	assert.Equal(t, ir.DAGRunConditionStatusFalse, runnable.Status)
	assert.Equal(t, ir.DAGRunReasonNoMatchingWorker, runnable.Reason)
	workerReady, ok := conditionOf(runStatus.Conditions, ir.DAGRunConditionWorkerReady)
	require.True(t, ok)
	assert.Equal(t, ir.DAGRunConditionStatusFalse, workerReady.Status)
	assert.Equal(t, ir.DAGRunReasonNoMatchingWorker, workerReady.Reason)

	// The worker that does not match is not handed it.
	f.pollNone(t, "worker-gpu", map[string]string{"type": "gpu"})

	// A matching worker takes it as soon as it registers.
	f.heartbeat(t, "worker-cpu", map[string]string{"type": "cpu"})
	polled, err := f.h.Poll(ctx, &coordinatorv1.PollRequest{
		WorkerId: "worker-cpu", PollerId: "p1", Labels: map[string]string{"type": "cpu"},
	})
	require.NoError(t, err)
	require.NotNil(t, polled.Task)
	assert.Equal(t, "run-held", polled.Task.DagRunId)
	assert.Equal(t, map[string]string{"type": "cpu"}, polled.Task.WorkerSelector)
}

func TestDispatchHoldsWhenNoWorkerIsAvailable(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, time.Hour)
	ctx := t.Context()
	// Make the only worker stale so none is healthy.
	require.NoError(t, f.heartbeats.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
		WorkerID: "worker-gpu", LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
	}))

	task := cpuTask("run-nobody")
	task.WorkerSelector = nil
	receipt, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)

	runStatus := f.status(t, "run-nobody")
	require.NotEmpty(t, receipt.GetAttemptId())
	assert.Equal(t, runStatus.AttemptID, receipt.GetAttemptId())
	assert.Equal(t, ir.Queued, runStatus.Status)
	workerReady, ok := conditionOf(runStatus.Conditions, ir.DAGRunConditionWorkerReady)
	require.True(t, ok)
	assert.Equal(t, ir.DAGRunReasonNoAvailableWorker, workerReady.Reason)
}

// Once the wait passes with no claim, the run fails naming the selector and
// the task is gone, so a worker arriving later does not start a run its
// owner already saw fail.
func TestDispatchHoldDeadlineFailsAttempt(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	ctx := t.Context()

	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: cpuTask("run-late")})
	require.NoError(t, err)
	assert.Equal(t, ir.Queued, f.status(t, "run-late").Status)

	// Too early: still held.
	ExpireHeldDispatchesForTest(f.h, time.Now())
	assert.Equal(t, ir.Queued, f.status(t, "run-late").Status)

	ExpireHeldDispatchesForTest(f.h, time.Now().Add(2*holdWait))
	runStatus := f.status(t, "run-late")
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Equal(t, "no worker matched the selector {type: cpu} within 1m0s", runStatus.Error)
	assert.NotEmpty(t, runStatus.FinishedAt)

	f.heartbeat(t, "worker-cpu", map[string]string{"type": "cpu"})
	f.pollNone(t, "worker-cpu", map[string]string{"type": "cpu"})
}

// The lease grace a starting coordinator gives running workers does not
// postpone a held dispatch's own deadline.
func TestDispatchHoldDeadlineEnforcedDuringLeaseGrace(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 50*time.Millisecond)
	ctx, cancel := context.WithCancel(t.Context())
	defer func() {
		cancel()
		f.h.WaitZombieDetector()
	}()

	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: cpuTask("run-grace")})
	require.NoError(t, err)
	attempt := f.runs.attempts["run-grace"]
	require.NotNil(t, attempt)

	f.h.StartZombieDetector(ctx, 20*time.Millisecond)
	require.Eventually(t, func() bool {
		runStatus, err := attempt.ReadStatus(ctx)
		return err == nil && runStatus.Status == ir.Failed
	}, coordinatorTestTimeout(5*time.Second), 20*time.Millisecond)
}

// A held task that a worker claims before the deadline is not touched by the
// reaper afterwards.
func TestDispatchHoldClaimedInTimeIsLeftAlone(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	ctx := t.Context()

	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: cpuTask("run-taken")})
	require.NoError(t, err)
	f.heartbeat(t, "worker-cpu", map[string]string{"type": "cpu"})
	polled, err := f.h.Poll(ctx, &coordinatorv1.PollRequest{
		WorkerId: "worker-cpu", PollerId: "p1", Labels: map[string]string{"type": "cpu"},
	})
	require.NoError(t, err)
	require.NotNil(t, polled.Task)

	ExpireHeldDispatchesForTest(f.h, time.Now().Add(2*holdWait))
	assert.Equal(t, ir.Queued, f.status(t, "run-taken").Status, "a claimed task is the worker's to report")
}

// A held task whose run cannot be read past the deadline is kept, so the next
// pass fails the run once the store answers again; dropping the task would
// leave the run queued with nothing behind it.
func TestDispatchHoldKeepsTaskWhenRunUnreadable(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	ctx := t.Context()

	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: cpuTask("run-unread")})
	require.NoError(t, err)

	f.runs.mu.Lock()
	f.runs.findAttemptErr = errors.New("storage unavailable")
	f.runs.mu.Unlock()
	ExpireHeldDispatchesForTest(f.h, time.Now().Add(2*holdWait))
	assert.Equal(t, ir.Queued, f.status(t, "run-unread").Status)

	f.runs.mu.Lock()
	f.runs.findAttemptErr = nil
	f.runs.mu.Unlock()
	ExpireHeldDispatchesForTest(f.h, time.Now().Add(2*holdWait))
	runStatus := f.status(t, "run-unread")
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Equal(t, "no worker matched the selector {type: cpu} within 1m0s", runStatus.Error)
}

// A held task whose run no longer exists is dropped, so the reaper does not
// report it on every pass.
func TestDispatchHoldDropsTaskOfMissingRun(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	ctx := t.Context()

	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: cpuTask("run-gone")})
	require.NoError(t, err)

	f.runs.mu.Lock()
	delete(f.runs.attempts, "run-gone")
	f.runs.mu.Unlock()
	ExpireHeldDispatchesForTest(f.h, time.Now().Add(2*holdWait))

	expired, err := f.dispatches.ListExpiredHeld(ctx, time.Now().Add(2*holdWait))
	require.NoError(t, err)
	assert.Empty(t, expired, "the task of a missing run is dropped")
}

// The scheduler re-dispatching a queued run keeps today's refusal: the queue
// already holds that run and reads the refusal to keep it queued.
func TestDispatchQueueRedispatchStillRefused(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, time.Hour)
	ctx := t.Context()

	f.runs.addAttempt(ir.DAGRunRef{Name: "routed", ID: "run-queued"}, &ir.DAGRunStatus{
		Name: "routed", DAGRunID: "run-queued", AttemptID: "queued-attempt", Status: ir.Queued,
	}).SetDAG(&ir.DAG{Name: "routed"})
	task := cpuTask("run-queued")
	task.Operation = coordinatorv1.Operation_OPERATION_RETRY
	previous, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
		Name: "routed", DAGRunID: "run-queued", AttemptID: "queued-attempt", Status: ir.Queued,
	})
	require.NoError(t, err)
	task.PreviousStatus = previous

	_, err = f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
	require.Error(t, err)
	st, ok := status.FromError(err)
	require.True(t, ok)
	assert.Equal(t, codes.FailedPrecondition, st.Code())
	assert.Contains(t, st.Message(), "no workers match the required selector")
}

func TestDispatchHoldDisabledRefuses(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)

	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: cpuTask("run-refused")})
	require.Error(t, err)
	st, ok := status.FromError(err)
	require.True(t, ok)
	assert.Equal(t, codes.FailedPrecondition, st.Code())
	assert.Nil(t, f.runs.attempts["run-refused"], "nothing is created when refused")
}

// A DAG that declares connections goes only to a worker that runs each of
// its connection consumers. A matching worker that runs fewer neither takes
// it nor counts as one that could, so the run waits for an upgraded worker.
// A worker that reports only that it asks for tokens runs none on the peer
// token, since it sends no claim token.
func TestDispatchConnectionTaskWaitsForTokenWorker(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, time.Hour)
	ctx := t.Context()
	gpu := map[string]string{"type": "gpu"}
	// worker-gpu runs an older release, which reports no connection consumer.
	f.heartbeatOlder(t, "worker-gpu", gpu)
	connectionTask := func() *coordinatorv1.Task {
		task := cpuTask("run-connection")
		task.WorkerSelector = gpu
		task.Definition = "steps:\n  - name: read\n    action: mcp.call\n    with: {connection: work, tool: search}\n" +
			"  - name: get\n    action: http.request\n    with: {connection: work, method: GET, url: \"https://api.example.com/v1\"}\n"
		return task
	}

	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: connectionTask()})
	require.NoError(t, err)
	held := f.status(t, "run-connection")
	assert.Equal(t, ir.Queued, held.Status)
	workerReady, ok := conditionOf(held.Conditions, ir.DAGRunConditionWorkerReady)
	require.True(t, ok)
	assert.Equal(t, ir.NoConnectionWorkerReadyMessage, workerReady.Message)
	f.pollNone(t, "worker-gpu", gpu)
	f.pollNoneWith(t, &coordinatorv1.PollRequest{WorkerId: "worker-old", PollerId: "p-old", Labels: gpu, ConnectionTokens: true})
	f.pollNoneWith(t, &coordinatorv1.PollRequest{
		WorkerId: "worker-mcp", PollerId: "p-mcp", Labels: gpu, ConnectionTokens: true,
		ConnectionConsumers: []string{spec.ConnectionConsumerMCP, spec.ConnectionConsumerSecret},
	})

	polled, err := f.h.Poll(ctx, &coordinatorv1.PollRequest{
		WorkerId: "worker-new", PollerId: "p1", Labels: gpu, ConnectionTokens: true,
		ConnectionConsumers: spec.SupportedConnectionConsumers(),
	})
	require.NoError(t, err)
	require.NotNil(t, polled.Task)
	assert.Equal(t, "run-connection", polled.Task.DagRunId)

	refused := newHoldFixture(t, 0)
	refused.heartbeatOlder(t, "worker-gpu", gpu)
	_, err = refused.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: connectionTask()})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.ErrorContains(t, err, "the DAG declares connections, which no matching worker supports; upgrade the matching workers")

	bound := connectionTask()
	bound.WorkerSelector = nil
	bound.TargetWorkerId, bound.BoundNode = "worker-gpu", "worker-gpu"
	_, err = f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: bound})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.ErrorContains(t, err, `worker node "worker-gpu": no workers match the required selector: the DAG declares connections`)
}

// agentRunDefinition is a definition with an agent.run step.
const agentRunDefinition = "steps:\n  - name: review\n    action: agent.run\n    with: {prompt: hello, provider: claude, connection: anthropic-main, model: claude-sonnet-4-6}\n"

// olderConsumers are the connection consumers that a worker of the release
// before agent.run on a worker reports.
func olderConsumers() []string {
	return slices.DeleteFunc(spec.SupportedConnectionConsumers(), func(consumer string) bool {
		return spec.IsAgentRunConsumer(consumer)
	})
}

// heartbeatWithoutAgentRun records a heartbeat of a worker that runs every
// connection consumer but agent.run.
func (f *holdFixture) heartbeatWithoutAgentRun(t *testing.T, workerID string, labels map[string]string) {
	t.Helper()
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: workerID, Labels: labels, LastHeartbeatAt: time.Now().UnixMilli(),
		ConnectionTokens: true, ConnectionConsumers: olderConsumers(),
	}))
}

// A run with an agent.run step goes only to a worker that runs agent.run.
// While the matching workers run every other consumer of the run but not
// agent.run, as workers of an older release do, the run waits under the
// agent.run conditions, or is refused with the hold off, and a run bound to
// such a worker node fails at once.
// The task that a worker gets states that the coordinator runs agent.run on
// a worker (Spec 091).
func TestDispatchAgentRunTaskWaitsForAgentRunWorker(t *testing.T) {
	t.Parallel()

	gpu := map[string]string{"type": "gpu"}
	agentTask := func(runID string) *coordinatorv1.Task {
		task := cpuTask(runID)
		task.WorkerSelector = gpu
		task.Definition = agentRunDefinition
		return task
	}

	f := newHoldFixture(t, time.Hour)
	ctx := t.Context()
	f.heartbeatWithoutAgentRun(t, "worker-gpu", gpu)
	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: agentTask("run-agent")})
	require.NoError(t, err)
	held := f.status(t, "run-agent")
	assert.Equal(t, ir.Queued, held.Status)
	workerReady, ok := conditionOf(held.Conditions, ir.DAGRunConditionWorkerReady)
	require.True(t, ok)
	assert.Equal(t, ir.NoAgentRunWorkerReadyMessage, workerReady.Message)
	f.pollNoneWith(t, &coordinatorv1.PollRequest{
		WorkerId: "worker-gpu", PollerId: "p-old", Labels: gpu, ConnectionTokens: true, ConnectionConsumers: olderConsumers(),
	})

	polled, err := f.h.Poll(ctx, &coordinatorv1.PollRequest{
		WorkerId: "worker-new", PollerId: "p1", Labels: gpu, ConnectionTokens: true,
		ConnectionConsumers: spec.SupportedConnectionConsumers(),
	})
	require.NoError(t, err)
	require.NotNil(t, polled.Task)
	assert.Equal(t, "run-agent", polled.Task.DagRunId)
	assert.True(t, polled.Task.AgentRun, "the coordinator states that it runs agent.run on a worker")
	assert.True(t, polled.Task.McpGateway, "the coordinator states that it serves the MCP gateway of steps on workers")

	refused := newHoldFixture(t, 0)
	refused.heartbeatWithoutAgentRun(t, "worker-gpu", gpu)
	_, err = refused.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: agentTask("run-refused")})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, "no worker runs agent.run: upgrade the matching workers", status.Convert(err).Message())

	bound := agentTask("run-bound")
	bound.WorkerSelector = nil
	bound.TargetWorkerId, bound.BoundNode = "worker-gpu", "worker-gpu"
	_, err = refused.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: bound})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, `worker node "worker-gpu": no worker runs agent.run: upgrade the matching workers`, status.Convert(err).Message())
}

// A run whose claude CLI has mcp_servers goes only to a worker that reports
// the consumer mcp_servers.claude, and not to one that serves the MCP gateway
// of chat.completion steps alone (Spec 095 "On a Worker").
func TestDispatchClaudeMCPServersTaskToAdapterWorker(t *testing.T) {
	t.Parallel()

	gpu := map[string]string{"type": "gpu"}
	task := cpuTask("run-mcp-claude")
	task.WorkerSelector = gpu
	task.Definition = "steps:\n  - name: review\n    action: harness.run\n    with: {prompt: hello, provider: claude, mcp_servers: [docs]}\n"

	f := newHoldFixture(t, time.Hour)
	ctx := t.Context()
	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)
	f.pollNoneWith(t, &coordinatorv1.PollRequest{
		WorkerId: "worker-chat", PollerId: "p-chat", Labels: gpu, ConnectionTokens: true,
		ConnectionConsumers: slices.DeleteFunc(spec.SupportedConnectionConsumers(), func(consumer string) bool {
			return consumer == "mcp_servers.claude"
		}),
	})

	polled, err := f.h.Poll(ctx, &coordinatorv1.PollRequest{
		WorkerId: "worker-new", PollerId: "p1", Labels: gpu, ConnectionTokens: true,
		ConnectionConsumers: spec.SupportedConnectionConsumers(),
	})
	require.NoError(t, err)
	require.NotNil(t, polled.Task)
	assert.Equal(t, "run-mcp-claude", polled.Task.DagRunId)
	assert.True(t, polled.Task.McpGateway, "the coordinator states that it serves the MCP gateway of steps on workers")
}

// A command step with nodes of a DAG that also has an agent.run step goes to
// its bound worker node though that worker does not run agent.run: the
// worker runs the step alone.
func TestDispatchNodeStepOfAgentRunDAGToOlderWorker(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	f.heartbeatWithoutAgentRun(t, "tokyo-gw", nil)
	task := boundTask("run-deploy")
	task.RootDagRunName, task.RootDagRunId = "rollout", "run-parent"
	task.ParentDagRunName, task.ParentDagRunId = "rollout", "run-parent"
	task.Target, task.NodeStep = "rollout", "deploy"
	task.Definition = "name: rollout\nsteps:\n  - name: review\n    action: agent.run\n    with: {prompt: hello, provider: claude, connection: anthropic-main, model: claude-sonnet-4-6}\n" +
		"  - name: deploy\n    run: echo deploy\n    nodes: web\n"
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)
}

// A held run with an agent.run step fails, once its wait passes, with the
// agent.run error while its matching workers still lack only agent.run.
func TestHeldAgentRunDispatchFailsWithSpecError(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	cpu := map[string]string{"type": "cpu"}
	task := cpuTask("run-agent")
	task.Definition = agentRunDefinition
	f.heartbeatWithoutAgentRun(t, "worker-cpu", cpu)
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)

	ExpireHeldDispatchesForTest(f.h, time.Now().Add(2*holdWait))
	runStatus := f.status(t, "run-agent")
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Equal(t, "no worker runs agent.run: upgrade the matching workers", runStatus.Error)
}

// A heartbeat record that a coordinator predating connection consumers
// wrote for a worker with a certificate counts as a worker that runs
// mcp.call, so a run that needs only mcp.call is not refused.
func TestDispatchCountsLegacyCertificateWorkerRecord(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	gpu := map[string]string{"type": "gpu"}
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "worker-cert", Labels: gpu, LastHeartbeatAt: time.Now().UnixMilli(),
		ConnectionTokens: true, CertificateID: "cert-a",
	}))
	task := cpuTask("run-legacy")
	task.WorkerSelector = gpu
	task.Definition = "steps:\n  - name: read\n    action: mcp.call\n    with: {connection: work, tool: search}\n"

	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)
}

// The declaration load runs no eval: this one fails when it runs, which
// would fail the load and hide the connection.
func TestTaskNeedsRunsNoEval(t *testing.T) {
	t.Parallel()

	task := &coordinatorv1.Task{
		Target:     "mail",
		Definition: "params:\n  - name: v\n    type: string\n    eval: \"`exit 3`\"\nsteps:\n  - name: read\n    action: mcp.call\n    with: {connection: work, tool: search}\n",
	}
	assert.Equal(t, []string{spec.ConnectionConsumerMCP}, loadTaskNeeds(t.Context(), task).connectionConsumers)
}

// The declaration load reads no skill, so a DAG whose steps use skills still
// declares its connections.
func TestTaskNeedsReadsNoSkill(t *testing.T) {
	t.Parallel()

	task := &coordinatorv1.Task{
		Target:     "mail",
		Definition: "steps:\n  - name: read\n    action: mcp.call\n    with: {connection: work, tool: search}\n  - name: ask\n    action: chat.completion\n    with: {provider: local, model: m, prompt: hi, skills: [tone]}\n",
	}
	assert.Equal(t, []string{spec.ConnectionConsumerMCP}, loadTaskNeeds(t.Context(), task).connectionConsumers)
}

// A held run whose wait passes says that the matching workers must support
// the DAG's connections.
func TestHeldDispatchFailureNamesConnections(t *testing.T) {
	t.Parallel()

	task := &dispatch.DispatchTask{WorkerSelector: map[string]string{"type": "gpu"}, NeedsConnectionTokens: true}
	assert.Equal(t,
		"no worker matched the selector {type: gpu} within 1m0s; the DAG declares connections, so the matching workers must support them: upgrade older ones",
		heldDispatchFailure(task, time.Minute))
}

// A held run of another project, or of a library DAG, whose only matching
// worker lacks projects fails saying the matching workers need them, not
// only that no worker matched its selector.
func TestHeldProjectDispatchFailsSayingWorkersLackProjects(t *testing.T) {
	t.Parallel()

	for _, scope := range []dispatch.ProjectScope{{ID: "weather-id"}, {Library: true}} {
		f := newHoldFixture(t, holdWait)
		f.h.projects = stubProjects{scope: scope, stores: &ProjectStores{DAGRunRepository: f.runs.repository}}
		require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
			WorkerID: "worker-old", Labels: map[string]string{"type": "cpu"}, Version: "2.28.0",
			LastHeartbeatAt: time.Now().UnixMilli(),
		}))
		task := cpuTask("run-project")
		task.Project = convert.ProjectScopeToProto(scope)
		_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
		require.NoError(t, err)

		ExpireHeldDispatchesForTest(f.h, time.Now().Add(2*holdWait))
		runStatus := f.status(t, "run-project")
		assert.Equal(t, ir.Failed, runStatus.Status)
		assert.Equal(t, "no worker matched the selector {type: cpu} within 1m0s; the run needs a worker that supports projects, and the matching workers do not: upgrade them", runStatus.Error)
	}
}

// A retry admitted to a queue that overrides a queue field naming an
// undeclared param is refused for want of a worker that runs agent.run, as
// its first admission is, not with an internal error.
func TestDispatchRetryKeepsQueueForAgentRunRefusal(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	f.heartbeatWithoutAgentRun(t, "worker-gpu", map[string]string{"type": "gpu"})
	task := cpuTask("run-retry")
	task.WorkerSelector = map[string]string{"type": "gpu"}
	task.AttemptId, task.QueueName = "attempt-1", "agents"
	task.Definition = "params:\n  - name: other\n    default: x\nqueue: ${params.lane}\n" +
		agentRunDefinition
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), err)
	assert.Equal(t, "no worker runs agent.run: upgrade the matching workers", status.Convert(err).Message())
}

// A run bound to a worker node fails at once while its worker is offline,
// even when dispatches are held for workers (RFC 013 §Matching).
func TestDispatchToOfflineWorkerNodeRefused(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, time.Hour)
	task := cpuTask("run-bound")
	task.WorkerSelector = nil
	task.TargetWorkerId, task.BoundNode = "tokyo-gw", "tokyo-gw"

	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.Error(t, err)
	st, ok := status.FromError(err)
	require.True(t, ok)
	assert.Equal(t, codes.FailedPrecondition, st.Code())
	assert.Equal(t, `worker node "tokyo-gw" is offline`, st.Message())
	assert.Nil(t, f.runs.attempts["run-bound"], "nothing is created when refused")

	f.heartbeat(t, "tokyo-gw", nil)
	_, err = f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err, "accepted once the worker is online")
}

// Cancelling a held run aborts it and drops the task.
func TestRequestCancelAbortsHeldDispatch(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, time.Hour)
	ctx := t.Context()

	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: cpuTask("run-cancel")})
	require.NoError(t, err)

	resp, err := f.h.RequestCancel(ctx, &coordinatorv1.RequestCancelRequest{DagName: "routed", DagRunId: "run-cancel"})
	require.NoError(t, err)
	assert.True(t, resp.Accepted, resp.Error)

	runStatus := f.status(t, "run-cancel")
	assert.Equal(t, ir.Aborted, runStatus.Status)
	assert.Equal(t, notStartedCancellationReason, runStatus.Error)
	f.h.attemptsMu.RLock()
	_, cached := f.h.openAttempts[f.h.runKey(ctx, "run-cancel")]
	f.h.attemptsMu.RUnlock()
	assert.False(t, cached, "the attempt held open since the dispatch is closed")

	f.heartbeat(t, "worker-cpu", map[string]string{"type": "cpu"})
	f.pollNone(t, "worker-cpu", map[string]string{"type": "cpu"})
}

// A task waiting for busy workers stays claimable however long it waits, so
// its run starts once a worker frees up.
func TestDropOrphanedDispatchesKeepsWaitingRun(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	ctx := t.Context()

	task := cpuTask("run-waiting")
	task.WorkerSelector = map[string]string{"type": "gpu"}
	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)

	DropOrphanedDispatchesForTest(f.h, time.Now().Add(time.Hour))

	polled, err := f.h.Poll(ctx, &coordinatorv1.PollRequest{
		WorkerId: "worker-gpu", PollerId: "p1", Labels: map[string]string{"type": "gpu"},
	})
	require.NoError(t, err)
	require.NotNil(t, polled.Task)
	assert.Equal(t, "run-waiting", polled.Task.DagRunId)
}

// A long-pending task is dropped once its run no longer awaits it, such as a
// run dequeued or deleted before any worker claimed it, so it neither starts
// later nor holds a queue slot. A run that cannot be read keeps its task for
// the next pass.
func TestDropOrphanedDispatchesChecksRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		moveOn  func(t *testing.T, f *holdFixture, runID string)
		dropped bool
	}{
		{
			name: "aborted",
			moveOn: func(t *testing.T, f *holdFixture, runID string) {
				attempt := f.runs.attempts[runID]
				runStatus := f.status(t, runID)
				runStatus.Status = ir.Aborted
				require.NoError(t, attempt.Write(t.Context(), *runStatus))
			},
			dropped: true,
		},
		{
			name: "missing",
			moveOn: func(_ *testing.T, f *holdFixture, runID string) {
				f.runs.mu.Lock()
				delete(f.runs.attempts, runID)
				f.runs.mu.Unlock()
			},
			dropped: true,
		},
		{
			name: "unreadable",
			moveOn: func(_ *testing.T, f *holdFixture, _ string) {
				f.runs.mu.Lock()
				f.runs.findAttemptErr = errors.New("storage unavailable")
				f.runs.mu.Unlock()
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHoldFixture(t, 0)
			ctx := t.Context()

			task := cpuTask("run-" + tt.name)
			task.WorkerSelector = map[string]string{"type": "gpu"}
			_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
			require.NoError(t, err)
			tt.moveOn(t, f, task.DagRunId)

			DropOrphanedDispatchesForTest(f.h, time.Now().Add(time.Hour))

			stale, err := f.dispatches.ListStalePending(ctx, time.Now().Add(time.Hour))
			require.NoError(t, err)
			if tt.dropped {
				assert.Empty(t, stale)
				return
			}
			require.Len(t, stale, 1)
		})
	}
}

// boundTask returns a task bound to the worker node tokyo-gw.
func boundTask(runID string) *coordinatorv1.Task {
	task := cpuTask(runID)
	task.WorkerSelector = nil
	task.TargetWorkerId, task.BoundNode = "tokyo-gw", "tokyo-gw"
	return task
}

// dispatchBound admits a run bound to tokyo-gw while its worker is online, as
// a run admitted before the worker went away.
func (f *holdFixture) dispatchBound(t *testing.T, runID string) {
	t.Helper()
	f.heartbeat(t, "tokyo-gw", nil)
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: boundTask(runID)})
	require.NoError(t, err)
	assert.Equal(t, ir.NotStarted, f.status(t, runID).Status)
}

// A bound run whose worker stopped heartbeating fails with the reason, and
// the task is gone, so a worker that returns later does not start it.
func TestBoundDispatchFailsWhenWorkerOffline(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	f.dispatchBound(t, "run-bound")
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
	}))

	f.h.expireGoneWorkerDispatches(t.Context(), time.Now().Add(2*holdWait))

	runStatus := f.status(t, "run-bound")
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Equal(t, `worker node "tokyo-gw" is offline and did not take the run within 1m0s`, runStatus.Error)
	assert.NotEmpty(t, runStatus.FinishedAt)

	f.heartbeat(t, "tokyo-gw", nil)
	f.pollNone(t, "tokyo-gw", nil)
}

// The run of a worker whose certificate was removed says so. A removal of a
// certificate the worker replaced by joining again does not count.
func TestBoundDispatchFailsWhenWorkerRemoved(t *testing.T) {
	t.Parallel()

	type cert struct {
		id      string
		age     time.Duration
		revoked bool
	}
	tests := []struct {
		name  string
		certs []cert
		want  string
	}{
		{
			name:  "Removed",
			certs: []cert{{id: "cert-1", age: time.Hour, revoked: true}},
			want:  `worker node "tokyo-gw" was removed before it took the run`,
		},
		{
			name:  "JoinedAgain",
			certs: []cert{{id: "cert-1", age: 2 * time.Hour, revoked: true}, {id: "cert-2", age: time.Hour}},
			want:  `worker node "tokyo-gw" is offline and did not take the run within 1m0s`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHoldFixture(t, holdWait)
			certs, err := store.NewWorkerCertificateStore(persistestutil.NewMemoryBackend().Collection(persis.CollectionWorkerCertificates))
			require.NoError(t, err)
			f.h.workerCertificates = certs
			for _, c := range tt.certs {
				require.NoError(t, certs.Create(t.Context(), persis.WorkerCertificate{
					ID: c.id, KeyFingerprint: make([]byte, 32), State: persis.WorkerCertificateActive,
					WorkerID: "tokyo-gw", CreatedAt: time.Now().Add(-c.age),
				}))
				if c.revoked {
					revoked, err := certs.SetState(t.Context(), c.id, persis.WorkerCertificateRevoked)
					require.NoError(t, err)
					f.h.removals.apply(removalOf(revoked))
				}
			}
			f.dispatchBound(t, "run-removed")
			require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
				WorkerID: "tokyo-gw", LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
			}))

			f.h.expireGoneWorkerDispatches(t.Context(), time.Now().Add(2*holdWait))

			runStatus := f.status(t, "run-removed")
			assert.Equal(t, ir.Failed, runStatus.Status)
			assert.Equal(t, tt.want, runStatus.Error)
		})
	}
}

// A worker that heartbeated within the grace is not gone, so a replacement
// under the same node ID still takes the run.
func TestBoundDispatchWaitsForReplacementWithinGrace(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	f.dispatchBound(t, "run-replaced")
	// The worker's last heartbeat is 45s before the pass, inside the 1m grace.
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: time.Now().Add(45 * time.Second).UnixMilli(),
	}))

	f.h.expireGoneWorkerDispatches(t.Context(), time.Now().Add(90*time.Second))
	assert.Equal(t, ir.NotStarted, f.status(t, "run-replaced").Status)

	polled, err := f.h.Poll(t.Context(), &coordinatorv1.PollRequest{WorkerId: "tokyo-gw", PollerId: "p1"})
	require.NoError(t, err)
	require.NotNil(t, polled.Task)
	assert.Equal(t, "run-replaced", polled.Task.DagRunId)
}

// A run of another project bound to a worker that restarts without
// projects fails, rather than waiting for a claim the worker never makes.
func TestBoundDispatchFailsWhenWorkerLosesProjects(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	weather := dispatch.ProjectScope{ID: "weather-id"}
	f.h.projects = stubProjects{scope: weather, stores: &ProjectStores{DAGRunRepository: f.runs.repository}}
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: time.Now().UnixMilli(), Projects: true,
	}))
	task := boundTask("run-bound")
	task.Project = convert.ProjectScopeToProto(weather)
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)

	now := time.Now().Add(2 * holdWait)
	f.h.startedAt = time.Now().Add(-2 * holdWait)
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: now.UnixMilli(),
	}))
	f.h.expireGoneWorkerDispatches(t.Context(), now)

	runStatus := f.status(t, "run-bound")
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Contains(t, runStatus.Error, "without projects")
}

// A bound run whose worker restarts without a connection consumer the run
// uses fails, rather than waiting for a claim the worker never makes. A
// certificate worker whose record an older coordinator wrote with only the
// token flag runs the consumers of an older worker, so its run waits.
func TestBoundDispatchFailsWhenWorkerLosesConsumer(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	f.heartbeat(t, "tokyo-gw", nil)
	task := boundTask("run-bound")
	task.Definition = "steps:\n  - name: read\n    action: mcp.call\n    with: {connection: work, tool: search}\n"
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)

	now := time.Now().Add(2 * holdWait)
	f.h.startedAt = time.Now().Add(-2 * holdWait)
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: now.UnixMilli(), ConnectionTokens: true, CertificateID: "cert-a",
	}))
	f.h.expireGoneWorkerDispatches(t.Context(), now)
	assert.Equal(t, ir.NotStarted, f.status(t, "run-bound").Status)

	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: now.UnixMilli(),
		ConnectionTokens: true, ConnectionConsumers: []string{spec.ConnectionConsumerSecret},
	}))
	f.h.expireGoneWorkerDispatches(t.Context(), now)

	runStatus := f.status(t, "run-bound")
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Contains(t, runStatus.Error, `worker node "tokyo-gw": no workers match the required selector: the DAG declares connections`)
}

// A run is not failed before its task has waited the grace, however long ago
// its worker was last seen.
func TestBoundDispatchGraceCountsFromEnqueue(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	f.dispatchBound(t, "run-new")
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
	}))
	// Past the start guard, so only the enqueue cutoff keeps the run.
	f.h.startedAt = time.Now().Add(-2 * holdWait)

	f.h.expireGoneWorkerDispatches(t.Context(), time.Now().Add(10*time.Second))
	assert.Equal(t, ir.NotStarted, f.status(t, "run-new").Status)
}

// Without a shared heartbeat store, a worker last heard from just inside the
// grace keeps its bound run, however the heartbeat time falls within its
// millisecond.
func TestBoundDispatchGraceUsesExactLocalHeartbeat(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	f.dispatchBound(t, "run-local")
	f.h.workerHeartbeatStore = nil
	f.h.startedAt = time.Now().Add(-2 * holdWait)
	// The heartbeat is 500µs after the cutoff, and 700µs into its
	// millisecond, so a time cut to the millisecond falls before the cutoff.
	now := time.UnixMilli(time.Now().Add(2 * holdWait).UnixMilli()).Add(200 * time.Microsecond)
	f.h.mu.Lock()
	f.h.heartbeats["tokyo-gw"] = &heartbeatInfo{workerID: "tokyo-gw", lastHeartbeatAt: now.Add(-holdWait + 500*time.Microsecond)}
	f.h.mu.Unlock()

	f.h.expireGoneWorkerDispatches(t.Context(), now)
	assert.Equal(t, ir.NotStarted, f.status(t, "run-local").Status)
}

// The stale heartbeat pass drops a heartbeat record well before the grace
// ends, and the worker node record then dates the worker's last heartbeat,
// so the run waits out the grace from then.
func TestBoundDispatchGraceCountsFromNodeLastSeen(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	nodes, err := store.NewWorkerNodeStore(persistestutil.NewMemoryBackend().Collection(persis.CollectionWorkerNodes), f.heartbeats)
	require.NoError(t, err)
	f.h.workerNodes = newWorkerNodeRecorder(nodes)
	enqueued := time.Now()
	f.dispatchBound(t, "run-dropped")

	// As the stale pass leaves a worker last seen 30s after the dispatch.
	lastSeen := enqueued.Add(30 * time.Second)
	require.NoError(t, nodes.Record(t.Context(), inventory.WorkerNode{Name: "tokyo-gw", LastSeenAt: lastSeen}))
	_, err = f.heartbeats.DeleteStale(t.Context(), lastSeen)
	require.NoError(t, err)
	_, err = f.heartbeats.Get(t.Context(), "tokyo-gw")
	require.ErrorIs(t, err, dispatch.ErrWorkerHeartbeatNotFound)

	// The task has waited the grace, but the worker has been silent 50s.
	f.h.expireGoneWorkerDispatches(t.Context(), enqueued.Add(80*time.Second))
	assert.Equal(t, ir.NotStarted, f.status(t, "run-dropped").Status)

	f.h.expireGoneWorkerDispatches(t.Context(), enqueued.Add(100*time.Second))
	runStatus := f.status(t, "run-dropped")
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Equal(t, `worker node "tokyo-gw" is offline and did not take the run within 1m0s`, runStatus.Error)
}

// A coordinator that just started has not heard its workers, so it fails no
// bound run before the grace has passed.
func TestBoundDispatchWaitsOutCoordinatorStart(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	f.dispatchBound(t, "run-restart")
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
	}))
	f.h.startedAt = time.Now().Add(90 * time.Second)

	f.h.expireGoneWorkerDispatches(t.Context(), time.Now().Add(2*holdWait))
	assert.Equal(t, ir.NotStarted, f.status(t, "run-restart").Status)
}

// A task a worker claimed in time is the worker's, not the pass's.
func TestBoundDispatchClaimedInTimeIsLeftAlone(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	f.dispatchBound(t, "run-claimed")
	polled, err := f.h.Poll(t.Context(), &coordinatorv1.PollRequest{WorkerId: "tokyo-gw", PollerId: "p1"})
	require.NoError(t, err)
	require.NotNil(t, polled.Task)
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
	}))

	f.h.expireGoneWorkerDispatches(t.Context(), time.Now().Add(2*holdWait))
	assert.Equal(t, ir.NotStarted, f.status(t, "run-claimed").Status)
}

// A task expired before a restart is failed by the held-dispatch pass, so
// the run does not stay queued when the coordinator stopped between the two.
func TestBoundDispatchExpiredTaskFailedByHeldPass(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	f.dispatchBound(t, "run-crash")
	now := time.Now().Add(2 * holdWait)
	tasks, err := f.dispatches.ListBoundPending(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	expired, err := f.dispatches.ExpirePending(t.Context(), tasks[0].RecordID, "worker node is gone", now, now)
	require.NoError(t, err)
	require.True(t, expired)
	assert.Equal(t, ir.NotStarted, f.status(t, "run-crash").Status)

	ExpireHeldDispatchesForTest(f.h, now)
	runStatus := f.status(t, "run-crash")
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Equal(t, "worker node is gone", runStatus.Error)
}

type competingRetryAdmission struct {
	persis.DAGRunStore
	reserveFirst bool
	enqueue      func()
}

func (s competingRetryAdmission) CreateAttempt(ctx context.Context, req persis.DAGRunCreateAttemptRequest) (dagrun.Attempt, error) {
	if !s.reserveFirst {
		s.enqueue()
		return s.DAGRunStore.CreateAttempt(ctx, req)
	}
	req.Timestamp = time.Now().Add(-filedagrun.LockStaleThreshold - time.Second)
	attempt, err := s.DAGRunStore.CreateAttempt(ctx, req)
	if err == nil {
		s.enqueue()
	}
	return attempt, err
}

// A whole-run retry can win before the direct reservation, or after the
// reservation expires but before the coordinator writes its initial status.
func TestStepDispatchLosesToQueueAdmission(t *testing.T) {
	t.Parallel()
	t.Run("queue first", func(t *testing.T) { stepDispatchLosesToQueue(t, false) })
	t.Run("expired direct reservation", func(t *testing.T) { stepDispatchLosesToQueue(t, true) })
}

func stepDispatchLosesToQueue(t *testing.T, reserveFirst bool) {
	ctx := t.Context()
	registerCommandExecutorCapsForCoordinatorTest()
	dir := t.TempDir()
	repo := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{})
	task := cpuTask("run")
	task.Definition = "queue: shared\n" + task.Definition
	dag, err := spec.LoadYAML(ctx, []byte(task.Definition), spec.WithName(task.Target))
	require.NoError(t, err)
	source := ir.DAGRunStatus{Name: dag.Name, DAGRunID: task.DagRunId, AttemptID: "source", Status: ir.Failed}
	attempt, err := repo.CreateAttempt(ctx, dag, time.Now().Add(-2*filedagrun.LockStaleThreshold), source.DAGRunID, persis.DAGRunCreateAttemptOptions{AttemptID: source.AttemptID})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, source))
	require.NoError(t, attempt.Close(ctx))

	var generation string
	competing := competingRetryAdmission{DAGRunStore: filedagrun.NewStore(dir), reserveFirst: reserveFirst, enqueue: func() {
		q := store.NewQueueStore(persistestutil.NewMemoryBackend().Collection(persis.CollectionQueue))
		var err error
		generation, err = queue.EnqueueRetryWithReceipt(ctx, repo, q, dag, &source, queue.EnqueueRetryOptions{})
		require.NoError(t, err)
	}}
	h := NewHandler(HandlerConfig{DAGRunRepository: persis.NewDAGRunRepository(competing, nil, persis.DAGRunRepositoryOptions{})})
	defer h.Close(ctx)
	task.Operation, task.AttemptId, task.Step = coordinatorv1.Operation_OPERATION_RETRY, "direct", "wait"
	task.PreviousStatus, err = convert.DAGRunStatusToProto(&source)
	require.NoError(t, err)
	_, err = h.createAttemptForTask(ctx, task)
	require.ErrorIs(t, err, dagrun.ErrRetrySourceChanged)
	require.NotEmpty(t, generation)
	latest, err := repo.FindAttempt(ctx, source.DAGRun())
	require.NoError(t, err)
	saved, err := latest.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Queued, saved.Status)
	require.Equal(t, generation, saved.RetryExecution().QueuedAt)
}

func TestHeldRetryReceiptOwnership(t *testing.T) {
	for _, test := range []struct {
		name         string
		stepA, stepB string
		pathA, pathB string
	}{
		{name: "step", stepA: "a", stepB: "b"},
		{
			name: "child path", stepA: "a", stepB: "a",
			pathA: (dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "a", RunID: "child-a"}}, Step: "build"}).Encode(),
			pathB: (dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "a", RunID: "child-b"}}, Step: "build"}).Encode(),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newHoldFixture(t, holdWait)
			ctx := t.Context()
			const id = "held-retry"
			definition := "steps:\n  - name: a\n    run: echo a\n  - name: b\n    run: echo b\n"
			dag, err := spec.LoadYAML(ctx, []byte(definition), spec.WithName("routed"))
			require.NoError(t, err)
			previous := &ir.DAGRunStatus{Name: "routed", DAGRunID: id, AttemptID: "source", Status: ir.Failed}
			f.runs.addAttempt(previous.DAGRun(), previous).SetDAG(dag)
			snapshot, err := convert.DAGRunStatusToProto(previous)
			require.NoError(t, err)
			request := func(idempotencyID, step, path string) (*coordinatorv1.DispatchResponse, error) {
				task := cpuTask(id)
				task.Definition = definition
				task.Operation = coordinatorv1.Operation_OPERATION_RETRY
				task.PreviousStatus = snapshot
				task.AttemptId = idempotencyID
				task.Step = step
				task.RetryPath = path
				return f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
			}

			first, err := request("request-a", test.stepA, test.pathA)
			require.NoError(t, err)
			require.Equal(t, "request-a", first.GetAttemptId())
			repeated, err := request("request-a", test.stepA, test.pathA)
			require.NoError(t, err)
			require.Equal(t, first.GetAttemptId(), repeated.GetAttemptId())
			conflict, err := request("request-b", test.stepB, test.pathB)
			require.Equal(t, codes.FailedPrecondition, status.Code(err))
			require.Nil(t, conflict)

			labels := map[string]string{"type": "cpu"}
			f.heartbeat(t, "worker-cpu", labels)
			pollCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			poll, err := f.h.Poll(pollCtx, &coordinatorv1.PollRequest{WorkerId: "worker-cpu", PollerId: "p-cpu", Labels: labels})
			require.NoError(t, err)
			require.Equal(t, first.GetAttemptId(), poll.GetTask().GetAttemptId())
			require.Equal(t, test.stepA, poll.GetTask().GetStep())
			require.Equal(t, test.pathA, poll.GetTask().GetRetryPath())
			f.pollNone(t, "worker-cpu", labels)
		})
	}
}

func TestLegacyWorkerCannotStartUnreportableTask(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, holdWait)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	labels := map[string]string{"type": "cpu"}
	f.heartbeat(t, "old", labels)
	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: cpuTask("mixed")})
	require.NoError(t, err)
	take := func(worker string, md metadata.MD) (*coordinatorv1.Task, *coordinatorv1.AckTaskClaimResponse) {
		t.Helper()
		call := metadata.NewIncomingContext(ctx, md)
		poll, err := f.h.Poll(call, &coordinatorv1.PollRequest{WorkerId: worker, PollerId: worker, Labels: labels})
		require.NoError(t, err)
		task := poll.GetTask()
		require.NotNil(t, task)
		ack, err := f.h.AckTaskClaim(call, &coordinatorv1.AckTaskClaimRequest{
			WorkerId: worker, AttemptKey: task.AttemptKey, ClaimToken: task.ClaimToken,
		})
		require.NoError(t, err)
		return task, ack
	}
	old, ack := take("old", metadata.MD{})
	require.False(t, ack.Accepted)
	require.Contains(t, ack.Error, "upgrade worker")
	_, err = f.leases.Get(ctx, old.AttemptKey)
	require.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
	f.heartbeat(t, "new", labels)
	current, ack := take("new", metadata.Pairs(reportClaimTokenHeader, "1"))
	require.True(t, ack.Accepted, ack.Error)
	require.Equal(t, old.AttemptKey, current.AttemptKey)
	require.NotEqual(t, old.ClaimToken, current.ClaimToken)
}

func TestQueuedRetryClaimGeneration(t *testing.T) {
	f := newHoldFixture(t, holdWait)
	ctx := t.Context()
	const id = "queued-retry"
	labels := map[string]string{"type": "cpu"}
	f.heartbeat(t, "worker-cpu", labels)
	queued := &ir.DAGRunStatus{Name: "routed", DAGRunID: id, Status: ir.Queued, AttemptID: "source", QueuedAt: "2026-12-17T01:00:00.1Z", TriggerType: ir.TriggerTypeRetry}
	attempt := f.runs.addAttempt(queued.DAGRun(), queued)
	attempt.SetDAG(&ir.DAG{Name: "routed"})
	dispatchQueued := func(requestID string, snapshot *ir.DAGRunStatus) (*coordinatorv1.DispatchResponse, error) {
		task := cpuTask(id)
		task.Operation = coordinatorv1.Operation_OPERATION_RETRY
		task.AttemptId = requestID
		var err error
		task.PreviousStatus, err = convert.DAGRunStatusToProto(snapshot)
		require.NoError(t, err)
		return f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
	}
	stale := *queued
	stale.QueuedAt = "2026-12-17T01:00:00.0Z"
	receipt, err := dispatchQueued("stale", &stale)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Nil(t, receipt)
	for _, idempotencyID := range []string{"scheduler-first", "scheduler-repeat"} {
		receipt, err := dispatchQueued(idempotencyID, queued)
		require.NoError(t, err)
		require.Equal(t, queued.AttemptID, receipt.GetAttemptId())
	}
	pollCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	poll, err := f.h.Poll(pollCtx, &coordinatorv1.PollRequest{WorkerId: "worker-cpu", PollerId: "p-cpu", Labels: labels})
	require.NoError(t, err)
	require.Equal(t, queued.AttemptID, poll.GetTask().GetAttemptId())
	claimed, err := convert.ProtoToDAGRunStatus(poll.GetTask().GetPreviousStatus())
	require.NoError(t, err)
	require.Equal(t, queued.QueuedAt, claimed.QueuedAt)
	// A legacy worker can report this exact generation. Its claim records
	// a lease under the run lock without reopening the unchanged status.
	attempt.openError = errors.New("unexpected status rewrite")
	task := poll.GetTask()
	ack, err := f.h.AckTaskClaim(metadata.NewIncomingContext(ctx, metadata.MD{}), &coordinatorv1.AckTaskClaimRequest{
		WorkerId: "worker-cpu", ClaimToken: task.ClaimToken, AttemptKey: task.AttemptKey,
	})
	require.NoError(t, err)
	require.True(t, ack.Accepted, ack.Error)
	f.pollNone(t, "worker-cpu", labels)
}

func TestLateDirectRetryCannotClaimNewQueueRound(t *testing.T) {
	for _, schedulerFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("scheduler first=%t", schedulerFirst), func(t *testing.T) {
			f := newHoldFixture(t, holdWait)
			ctx := t.Context()
			labels := map[string]string{"type": "cpu"}
			_, err := f.heartbeats.DeleteStale(ctx, time.Now().Add(time.Second))
			require.NoError(t, err)
			const id = "late"
			queued := ir.DAGRunStatus{Name: "routed", DAGRunID: id, Status: ir.Queued,
				AttemptID: "direct-a", QueuedAt: "2026-12-17T01:00:00.1Z", TriggerType: ir.TriggerTypeRetry}
			old := ir.DAGRunStatus{Name: queued.Name, DAGRunID: id, AttemptID: "original", Status: ir.Failed}
			dag, err := spec.LoadYAML(ctx, []byte(cpuTask(id).Definition), spec.WithName(queued.Name))
			require.NoError(t, err)
			f.runs.addAttempt(queued.DAGRun(), &queued).SetDAG(dag)

			send := func(requestID, step string, source ir.DAGRunStatus) (*coordinatorv1.DispatchResponse, error) {
				t.Helper()
				task := cpuTask(id)
				task.Operation = coordinatorv1.Operation_OPERATION_RETRY
				task.AttemptId, task.Step = requestID, step
				var err error
				task.PreviousStatus, err = convert.DAGRunStatusToProto(&source)
				require.NoError(t, err)
				return f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
			}
			assertLate := func() {
				t.Helper()
				reply, err := send(queued.AttemptID, "wait", old)
				require.Equal(t, codes.FailedPrecondition, status.Code(err))
				require.ErrorContains(t, err, "different execution")
				require.Nil(t, reply)
			}
			assertClaim := func(requestID string) {
				t.Helper()
				reply, err := send(requestID, "", queued)
				require.NoError(t, err)
				require.Equal(t, queued.AttemptID, reply.GetAttemptId())
			}
			assertLate()
			reply, err := send("scheduler", "", queued)
			require.Equal(t, codes.Unavailable, status.Code(err))
			require.Nil(t, reply)
			f.heartbeat(t, "worker-cpu", labels)
			if schedulerFirst {
				assertClaim("scheduler")
				assertLate()
			} else {
				assertLate()
				assertClaim("scheduler")
			}
			assertClaim(queued.AttemptID)

			pollCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			poll, err := f.h.Poll(pollCtx, &coordinatorv1.PollRequest{WorkerId: "worker-cpu", PollerId: "p", Labels: labels})
			require.NoError(t, err)
			task := poll.GetTask()
			require.Equal(t, queued.AttemptID, task.GetAttemptId())
			require.Empty(t, task.GetStep())
			got, err := convert.ProtoToDAGRunStatus(task.GetPreviousStatus())
			require.NoError(t, err)
			require.True(t, got.SameRetrySource(queued))
			f.pollNone(t, "worker-cpu", labels)
		})
	}
}

type pausedHoldReap struct {
	dispatch.DispatchTaskStore
	started      chan struct{}
	continueReap chan struct{}
}

func (s pausedHoldReap) ReapExpiredHeld(ctx context.Context, id, reason string, now time.Time, fail func(string) error) error {
	return s.DispatchTaskStore.ReapExpiredHeld(ctx, id, reason, now, func(reason string) error {
		close(s.started)
		<-s.continueReap
		return fail(reason)
	})
}

func TestLateHoldSweep(t *testing.T) {
	for _, sealed := range []bool{false, true} {
		t.Run(fmt.Sprintf("sealed=%t", sealed), func(t *testing.T) {
			testLateHoldSweep(t, sealed)
		})
	}
}

func testLateHoldSweep(t *testing.T, sealed bool) {
	ctx := t.Context()
	f := newHoldFixture(t, holdWait)
	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	create := func(dispatches dispatch.DispatchTaskStore) *Handler {
		h := NewHandler(HandlerConfig{
			DAGRunRepository: repo, DispatchTaskStore: dispatches, DAGRunLeaseStore: f.leases,
			WorkerHeartbeatStore: f.heartbeats, WorkerWaitTimeout: holdWait,
		})
		t.Cleanup(func() { h.Close(context.Background()) })
		return h
	}
	firstStore, secondStore := f.dispatches, newTestDispatchTaskStore(f.baseDir)
	pause := pausedHoldReap{DispatchTaskStore: secondStore, started: make(chan struct{}), continueReap: make(chan struct{})}
	release := sync.OnceFunc(func() { close(pause.continueReap) })
	defer release()
	first, second := create(firstStore), create(pause)
	const id = "expired-a"
	task := cpuTask(id)
	dag, err := spec.LoadYAML(ctx, []byte(task.Definition), spec.WithName("routed"))
	require.NoError(t, err)
	old := ir.DAGRunStatus{Name: "routed", DAGRunID: id, AttemptID: "source", Status: ir.Failed, Nodes: ir.NewNodesFromSteps(dag.Steps)}
	st, err := repo.CreateAttempt(ctx, dag, time.Now().Add(-time.Second), id, persis.DAGRunCreateAttemptOptions{AttemptID: old.AttemptID})
	require.NoError(t, err)
	require.NoError(t, st.Open(ctx))
	require.NoError(t, st.Write(ctx, old))
	require.NoError(t, st.Close(ctx))
	read := func() *ir.DAGRunStatus {
		attempt, err := repo.FindAttempt(ctx, old.DAGRun())
		require.NoError(t, err)
		status, err := attempt.ReadStatusUncached(ctx)
		require.NoError(t, err)
		return status
	}
	task.AttemptId = "direct-a"
	task.Operation = coordinatorv1.Operation_OPERATION_RETRY
	task.Step = "wait"
	task.PreviousStatus, err = convert.DAGRunStatusToProto(&old)
	require.NoError(t, err)
	res, err := first.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)
	require.Equal(t, "direct-a", res.GetAttemptId())
	require.True(t, read().DispatchHeld)
	if !sealed {
		_, changed, err := repo.CompareAndSwapLatestAttemptStatus(ctx, old.DAGRun(), res.GetAttemptId(), ir.Queued,
			func(saved *ir.DAGRunStatus) error {
				saved.DispatchHeld = false
				saved.TriggerType = ir.TriggerTypeUnknown
				return nil
			}, persis.DAGRunCompareAndSwapOptions{})
		require.NoError(t, err)
		require.True(t, changed)
	}
	future := time.Now().Add(2 * holdWait)
	pending, err := secondStore.ListExpiredHeld(ctx, future)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	var done chan struct{}
	if sealed {
		done = make(chan struct{})
		go func() {
			defer close(done)
			second.failHeldDispatch(ctx, pending[0], future)
		}()
		select {
		case <-pause.started:
		case <-time.After(3 * time.Second):
			t.Fatal("the second coordinator did not fence the expired dispatch")
		}
	}
	first.expireHeldDispatches(ctx, future)
	terminal := read()
	require.Equal(t, ir.Failed, terminal.Status)
	qs := store.NewQueueStore(persistestutil.NewMemoryBackend().Collection(persis.CollectionQueue))
	receipt, err := queue.EnqueueRetryWithReceipt(ctx, repo, qs, dag, terminal, queue.EnqueueRetryOptions{})
	require.NoError(t, err)
	b := read()
	require.Equal(t, receipt, b.QueuedAt)
	require.False(t, b.DispatchHeld)
	f.heartbeat(t, "worker-cpu", map[string]string{"type": "cpu"})
	scheduler := cpuTask(id)
	scheduler.Operation = coordinatorv1.Operation_OPERATION_RETRY
	scheduler.AttemptId = "scheduler"
	scheduler.PreviousStatus, err = convert.DAGRunStatusToProto(b)
	require.NoError(t, err)
	ack, err := first.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: scheduler})
	require.NoError(t, err)
	require.Equal(t, "direct-a", ack.GetAttemptId())
	if sealed {
		release()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("the second coordinator did not finish the sweep")
		}
	} else {
		release()
		second.failHeldDispatch(ctx, pending[0], future)
	}
	after := read()
	require.Equal(t, receipt, after.RetryExecution().QueuedAt)
	require.Equal(t, ir.Queued, after.Status)
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	poll, err := first.Poll(pctx, &coordinatorv1.PollRequest{WorkerId: "worker-cpu", PollerId: "p", Labels: map[string]string{"type": "cpu"}})
	require.NoError(t, err)
	claimed := poll.GetTask()
	require.NotNil(t, claimed)
	require.Empty(t, claimed.Step)
	require.Equal(t, b.AttemptID, claimed.AttemptId)
	previous, err := convert.ProtoToDAGRunStatus(claimed.PreviousStatus)
	require.NoError(t, err)
	require.Equal(t, receipt, previous.QueuedAt)
	accepted, err := first.AckTaskClaim(ctx, &coordinatorv1.AckTaskClaimRequest{
		WorkerId: "worker-cpu", ClaimToken: claimed.ClaimToken, AttemptKey: claimed.AttemptKey,
	})
	require.NoError(t, err)
	require.True(t, accepted.GetAccepted())
	// A legacy worker can fail to load the DAG without reporting the queue timestamp.
	report := *after
	report.Status, report.QueuedAt, report.ClaimKey = ir.Failed, "", claimed.AttemptKey
	report.ClaimToken = claimed.ClaimToken
	wire, err := convert.DAGRunStatusToProto(&report)
	require.NoError(t, err)
	result, err := second.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{WorkerId: "worker-cpu", Status: wire})
	require.NoError(t, err)
	require.True(t, result.GetAccepted(), result.GetError())
	failed := read()
	require.Equal(t, ir.Failed, failed.Status)
	require.True(t, (ir.RetryExecution{QueuedAt: receipt}).Matches(failed.RetryExecution()))
	require.False(t, (ir.RetryExecution{AttemptID: b.AttemptID}).Matches(failed.RetryExecution()))
}
