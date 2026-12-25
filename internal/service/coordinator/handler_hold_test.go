// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	persistestutil "github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/rerun"
	"github.com/dagucloud/dagu/v2/internal/spec"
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
	if err == nil {
		assert.Nil(t, polled.Task, "worker %s must not be handed a task", req.WorkerId)
	}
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
	assert.Equal(t, map[string]string{"type": "cpu"}, workerReady.WorkerSelector)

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
	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)

	runStatus := f.status(t, "run-nobody")
	assert.Equal(t, ir.Queued, runStatus.Status)
	workerReady, ok := conditionOf(runStatus.Conditions, ir.DAGRunConditionWorkerReady)
	require.True(t, ok)
	assert.Equal(t, ir.DAGRunReasonNoAvailableWorker, workerReady.Reason)
}

// Once the wait passes with no claim, the run fails naming the selector and
// the task is gone, so a worker arriving later does not start a run its
// owner already saw fail. Neither does retry_policy, whose retry would wait in
// the queue without a limit.
func TestDispatchHoldDeadlineFailsAttempt(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	ctx := t.Context()

	task := cpuTask("run-late")
	task.Definition = "retry_policy: {limit: 3, interval_sec: 1}\n" + task.Definition
	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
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
	assert.False(t, runStatus.AwaitsAutoRetry())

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

// A run with a chat step goes only to a worker that runs chat steps. A
// worker of an older release reports every other consumer but not chat, so
// it gets no such run: the run waits under the chat conditions, or is
// refused with the hold off.
func TestDispatchChatTaskWaitsForChatWorker(t *testing.T) {
	t.Parallel()

	cpu := map[string]string{"type": "cpu"}
	older := slices.DeleteFunc(spec.SupportedConnectionConsumers(), func(consumer string) bool {
		return consumer == spec.ConnectionConsumerChat
	})
	chatTask := func(runID string) *coordinatorv1.Task {
		task := cpuTask(runID)
		task.Definition = "steps:\n  - name: plan\n    action: chat.completion\n" +
			"    with: {provider: local, model: m, base_url: 'http://localhost:1', prompt: hi, chat: true}\n"
		return task
	}
	heartbeatOlder := func(f *holdFixture) {
		require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
			WorkerID: "worker-old", Labels: cpu, LastHeartbeatAt: time.Now().UnixMilli(),
			ConnectionTokens: true, ConnectionConsumers: older,
		}))
	}

	f := newHoldFixture(t, time.Hour)
	ctx := t.Context()
	heartbeatOlder(f)
	_, err := f.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: chatTask("run-chat")})
	require.NoError(t, err)
	workerReady, ok := conditionOf(f.status(t, "run-chat").Conditions, ir.DAGRunConditionWorkerReady)
	require.True(t, ok)
	assert.Equal(t, ir.NoChatWorkerReadyMessage, workerReady.Message)
	f.pollNoneWith(t, &coordinatorv1.PollRequest{
		WorkerId: "worker-old", PollerId: "p-old", Labels: cpu, ConnectionTokens: true, ConnectionConsumers: older,
	})

	polled, err := f.h.Poll(ctx, &coordinatorv1.PollRequest{
		WorkerId: "worker-new", PollerId: "p1", Labels: cpu, ConnectionTokens: true,
		ConnectionConsumers: spec.SupportedConnectionConsumers(),
	})
	require.NoError(t, err)
	require.NotNil(t, polled.Task)
	assert.Equal(t, "run-chat", polled.Task.DagRunId)

	refused := newHoldFixture(t, 0)
	heartbeatOlder(refused)
	_, err = refused.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: chatTask("run-refused")})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, "no worker runs chat steps: upgrade the matching workers", status.Convert(err).Message())
}

// The waiting run, its error once the wait passes, and a refusal name the same
// thing that the matching workers lack. They speak of connections only when the
// workers lack a consumer that needs one, which an inline identity does not.
func TestDispatchNamesWhatWorkersLack(t *testing.T) {
	t.Parallel()

	const (
		identity = "identity:\n  aws: arn:aws:iam::111122223333:role/dagu-etl\n"
		chat     = "steps:\n  - name: plan\n    action: chat.completion\n    with: {provider: local, model: m, base_url: 'http://localhost:1', prompt: hi, chat: true}\n"
		mcp      = "steps:\n  - name: read\n    action: mcp.call\n    with: {connection: work, tool: search}\n"

		noMatch = "no worker matched the selector {type: cpu} within 1m0s; "
		refused = "no workers match the required selector: "

		lacksSandbox = `no matching worker can run a sandbox; "dagu sandbox check" on the host of a worker tells what it lacks`
	)
	lacksIdentity := [3]string{
		"No healthy matching worker supports identities. Upgrade the matching workers.",
		refused + "the DAG uses an identity, which no matching worker supports; upgrade the matching workers",
		noMatch + "the DAG uses an identity, so the matching workers must support it: upgrade older ones",
	}
	withoutChat := func(consumers []string) []string {
		return slices.DeleteFunc(consumers, func(consumer string) bool { return consumer == spec.ConnectionConsumerChat })
	}
	ctx := t.Context()
	for name, tc := range map[string]struct {
		definition string
		runs       []string
		// The condition of the waiting run, the refusal, and the error of the
		// run once its wait passed.
		want [3]string
	}{
		"Identity": {identity + "steps:\n  - name: load\n    run: ./load.sh\n", spec.SupportedConnectionConsumers(), lacksIdentity},
		// As a worker of v2.31.1, which runs neither.
		"IdentityAndChat":          {identity + chat, withoutChat(spec.SupportedConnectionConsumers()), lacksIdentity},
		"IdentityBesideConnection": {identity + mcp, spec.SupportedConnectionConsumers(), lacksIdentity},
		"IdentityAndConnection": {identity + mcp, nil, [3]string{
			ir.NoConnectionWorkerReadyMessage,
			refused + "the DAG declares connections, which no matching worker supports; upgrade the matching workers",
			noMatch + "the DAG declares connections, so the matching workers must support them: upgrade older ones",
		}},
		"AgentRunAndChat": {chat + strings.TrimPrefix(agentRunDefinition, "steps:\n"), withoutChat(olderConsumers()), [3]string{
			ir.NoAgentRunWorkerReadyMessage,
			"no worker runs agent.run: upgrade the matching workers",
			"no worker runs agent.run: upgrade the matching workers",
		}},
		// As a worker whose host cannot start a sandbox, or of an older
		// release.
		"Sandbox": {"steps:\n  - name: build\n    sandbox: true\n    run: make\n", spec.SupportedConnectionConsumers(), [3]string{
			ir.NoSandboxWorkerReadyMessage,
			lacksSandbox,
			lacksSandbox,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := func(wait time.Duration) *holdFixture {
				f := newHoldFixture(t, wait)
				require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
					WorkerID: "worker-old", Labels: map[string]string{"type": "cpu"}, LastHeartbeatAt: time.Now().UnixMilli(),
					ConnectionTokens: true, ConnectionConsumers: tc.runs,
				}))
				return f
			}
			task := func(runID string) *coordinatorv1.Task {
				task := cpuTask(runID)
				task.Definition = tc.definition
				return task
			}

			held := fixture(holdWait)
			_, err := held.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task("run-held")})
			require.NoError(t, err)
			workerReady, ok := conditionOf(held.status(t, "run-held").Conditions, ir.DAGRunConditionWorkerReady)
			require.True(t, ok)
			assert.Equal(t, tc.want[0], workerReady.Message)
			ExpireHeldDispatchesForTest(held.h, time.Now().Add(2*holdWait))
			assert.Equal(t, tc.want[2], held.status(t, "run-held").Error)

			refusing := fixture(0)
			_, err = refusing.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task("run-refused")})
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			assert.Equal(t, tc.want[1], status.Convert(err).Message())

			bound := task("run-bound")
			bound.WorkerSelector = nil
			bound.TargetWorkerId, bound.BoundNode = "worker-old", "worker-old"
			_, err = refusing.h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: bound})
			assert.Equal(t, `worker node "worker-old": `+tc.want[1], status.Convert(err).Message())
		})
	}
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

// A command step with nodes of a DAG that also has a chat step goes to its
// bound worker node though that worker does not run chat steps.
func TestDispatchNodeStepOfChatDAGToOlderWorker(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, 0)
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: time.Now().UnixMilli(), ConnectionTokens: true,
		ConnectionConsumers: slices.DeleteFunc(spec.SupportedConnectionConsumers(), func(consumer string) bool {
			return consumer == spec.ConnectionConsumerChat
		}),
	}))
	task := boundTask("run-deploy")
	task.RootDagRunName, task.RootDagRunId = "rollout", "run-parent"
	task.ParentDagRunName, task.ParentDagRunId = "rollout", "run-parent"
	task.Target, task.NodeStep = "rollout", "deploy"
	task.Definition = "name: rollout\nsteps:\n  - name: plan\n    action: chat.completion\n" +
		"    with: {provider: local, model: m, base_url: 'http://localhost:1', prompt: hi, chat: true}\n" +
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

// A held run whose wait passes while no worker matches says what a matching
// one must support, also for a task without consumers, which an older
// coordinator wrote.
func TestHeldDispatchFailureNamesConnections(t *testing.T) {
	t.Parallel()

	h := &Handler{workerWaitTimeout: time.Minute}
	none := func() ([]dispatch.WorkerHeartbeatRecord, error) { return nil, nil }
	task := &dispatch.DispatchTask{WorkerSelector: map[string]string{"type": "gpu"}, NeedsConnectionTokens: true}
	assert.Equal(t,
		"no worker matched the selector {type: gpu} within 1m0s; the DAG declares connections, so the matching workers must support them: upgrade older ones",
		h.heldDispatchError(task, none))

	task.ConnectionConsumers = []string{connection.ConsumerIdentity, spec.ConnectionConsumerChat}
	assert.Equal(t,
		"no worker matched the selector {type: gpu} within 1m0s; the DAG uses an identity, so the matching workers must support it: upgrade older ones",
		h.heldDispatchError(task, none))
}

// A held run of another namespace, or of a library DAG, whose only matching
// worker lacks namespaces fails saying the matching workers need them, not
// only that no worker matched its selector.
func TestHeldNamespaceDispatchFailsSayingWorkersLackNamespaces(t *testing.T) {
	t.Parallel()

	for _, scope := range []dispatch.NamespaceScope{{ID: "weather-id"}, {Library: true}} {
		f := newHoldFixture(t, holdWait)
		f.h.namespaces = stubNamespaces{scope: scope, stores: &NamespaceStores{DAGRunRepository: f.runs.repository}}
		require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
			WorkerID: "worker-old", Labels: map[string]string{"type": "cpu"}, Version: "2.28.0",
			LastHeartbeatAt: time.Now().UnixMilli(),
		}))
		task := cpuTask("run-namespace")
		task.Namespace = convert.NamespaceScopeToProto(scope)
		_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
		require.NoError(t, err)

		ExpireHeldDispatchesForTest(f.h, time.Now().Add(2*holdWait))
		runStatus := f.status(t, "run-namespace")
		assert.Equal(t, ir.Failed, runStatus.Status)
		assert.Equal(t, "no worker matched the selector {type: cpu} within 1m0s; the run needs a worker that supports namespaces, and the matching workers do not: upgrade them", runStatus.Error)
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

// A sub DAG-run that resumes goes on from a queued status but is in no queue,
// so its dispatch is held for a worker. When none comes in time it waits
// again, with its caller, and a scheduler resumes both later. Its other waiting
// steps and the person's action stay as they are.
func TestHeldSubRunResumeWaitsAgain(t *testing.T) {
	t.Parallel()

	rootRef := ir.NewDAGRunRef("routed", "root-run")
	checkpoint := &ir.DAGRunStatus{
		Name: "routed", DAGRunID: "child-run", AttemptID: "first", Status: ir.Queued, Resume: true,
		Root: rootRef, Parent: rootRef, Params: "TOPIC=plans",
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "gate"}, Status: ir.NodeWaiting},
			{Step: ir.Step{Name: "plan"}, Status: ir.NodeNotStarted},
		},
	}
	hold := func(t *testing.T, targetWorker string) *holdFixture {
		t.Helper()
		f := newHoldFixture(t, time.Minute)
		f.dispatchResume(t, rootRef, checkpoint, targetWorker)
		return f
	}
	read := func(t *testing.T, f *holdFixture) *ir.DAGRunStatus {
		t.Helper()
		attempt, err := f.runs.repository.FindSubAttempt(t.Context(), rootRef, checkpoint.DAGRunID)
		require.NoError(t, err)
		runStatus, err := attempt.ReadStatus(t.Context())
		require.NoError(t, err)
		return runStatus
	}

	t.Run("AnyWorker", func(t *testing.T) {
		f := hold(t, "")
		held := read(t, f)
		assert.Equal(t, ir.Queued, held.Status)
		assert.NotEmpty(t, held.Conditions)

		now := time.Now().Add(2 * time.Minute)
		f.h.expireHeldDispatches(t.Context(), now)

		waiting := read(t, f)
		assert.Equal(t, ir.Waiting, waiting.Status)
		assert.False(t, waiting.Resume)
		assert.Equal(t, held.AttemptID, waiting.AttemptID)
		assert.Equal(t, held.AttemptKey, waiting.AttemptKey)
		assert.Equal(t, rootRef, waiting.Parent)
		assert.Equal(t, checkpoint.Params, waiting.Params)
		require.Len(t, waiting.Nodes, 2)
		assert.Equal(t, ir.NodeWaiting, waiting.Nodes[0].Status)
		assert.Equal(t, ir.NodeNotStarted, waiting.Nodes[1].Status)
		watches, err := f.runs.repository.ResumeWatches().List(t.Context())
		require.NoError(t, err)
		require.Len(t, watches, 1)
		assert.Equal(t, dagrun.ResumeWatch{
			ID: watches[0].ID, DAGRun: waiting.DAGRun(), Root: rootRef, AttemptID: waiting.AttemptID, Step: "plan", Due: watches[0].Due,
		}, watches[0])
		assert.False(t, watches[0].Due.After(now))

		f.heartbeat(t, "worker-cpu", map[string]string{"type": "cpu"})
		f.pollNone(t, "worker-cpu", map[string]string{"type": "cpu"})
	})

	// A worker that stops right after the dispatch leaves the task pending
	// without a deadline. One that is only busy keeps the task.
	t.Run("WorkerStops", func(t *testing.T) {
		labels := map[string]string{"type": "cpu"}
		f := newHoldFixture(t, holdWait)
		f.heartbeat(t, "worker-cpu", labels)
		f.dispatchResume(t, rootRef, checkpoint, "")
		later := time.Now().Add(2 * holdWait)

		f.h.expireGoneWorkerDispatches(t.Context(), later)
		assert.Equal(t, ir.NotStarted, read(t, f).Status)

		require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
			WorkerID: "worker-cpu", Labels: labels, LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
		}))
		f.h.expireGoneWorkerDispatches(t.Context(), later)
		assert.Equal(t, ir.Waiting, read(t, f).Status)
		watches, err := f.runs.repository.ResumeWatches().List(t.Context())
		require.NoError(t, err)
		require.Len(t, watches, 1)

		f.heartbeat(t, "worker-cpu", labels)
		f.pollNone(t, "worker-cpu", labels)
	})

	// The session that the resume continues may be gone with its worker.
	t.Run("OneWorker", func(t *testing.T) {
		f := hold(t, "worker-cpu")
		f.h.expireHeldDispatches(t.Context(), time.Now().Add(2*time.Minute))
		assert.Equal(t, ir.Failed, read(t, f).Status)
	})
}

// A sub DAG-run on the way to the one that a person acted on is retried along
// the path to that one. When no worker takes it, it waits again too, instead of
// failing its root, and the watch lets a scheduler resume the run acted on.
func TestCallerOfResumedSubRunWaitsAgain(t *testing.T) {
	t.Parallel()

	labels := map[string]string{"type": "cpu"}
	rootRef := ir.NewDAGRunRef("routed", "root-run")
	for _, tc := range []struct {
		name string
		// started tells that a worker was up at the dispatch and stopped after.
		started bool
		leaf    dagrun.RetryLeaf
		status  ir.Status
		node    ir.NodeStatus
	}{
		{name: "Held", leaf: dagrun.RetryLeafResume, status: ir.Queued, node: ir.NodeNotStarted},
		{name: "WorkerStops", started: true, leaf: dagrun.RetryLeafResume, status: ir.Queued, node: ir.NodeNotStarted},
		{name: "Rejected", leaf: dagrun.RetryLeafReuse, status: ir.Rejected, node: ir.NodeRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newHoldFixture(t, holdWait)
			if tc.started {
				f.heartbeat(t, "worker-cpu", labels)
			}
			acted := &ir.DAGRunStatus{
				Name: "acted", DAGRunID: "acted-run", AttemptID: "acted-attempt", Root: rootRef, Parent: ir.NewDAGRunRef("routed", "caller-run"),
				Status: tc.status, Resume: tc.status == ir.Queued,
				Nodes: []*ir.Node{{Step: ir.Step{Name: "gate"}, Status: ir.NodeWaiting}, {Step: ir.Step{Name: "plan"}, Status: tc.node}},
			}
			f.runs.addSubAttempt(rootRef, acted.DAGRunID, acted)
			f.dispatchRetry(t, rootRef, &ir.DAGRunStatus{
				Name: "routed", DAGRunID: "caller-run", AttemptID: "first", Root: rootRef, Parent: rootRef, Status: ir.Waiting, ClaimKey: "caller-claim",
				Nodes: []*ir.Node{{
					Step: ir.Step{Name: "call"}, Status: ir.NodeWaiting,
					SubRuns: []ir.SubDAGRun{{DAGRunID: acted.DAGRunID, DAGName: acted.Name}},
				}},
			}, func(task *coordinatorv1.Task) {
				task.Definition = "steps:\n  - name: call\n    action: dag.run\n    with: {dag: acted}\n"
				task.Step = "call"
				task.RetryPath = dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "call", RunID: acted.DAGRunID}}, Leaf: tc.leaf}.Encode()
			})
			if tc.started {
				require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
					WorkerID: "worker-cpu", Labels: labels, LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
				}))
			}

			later := time.Now().Add(2 * holdWait)
			f.h.expireGoneWorkerDispatches(t.Context(), later)
			f.h.expireHeldDispatches(t.Context(), later)

			attempt, err := f.runs.repository.FindSubAttempt(t.Context(), rootRef, "caller-run")
			require.NoError(t, err)
			caller, err := attempt.ReadStatus(t.Context())
			require.NoError(t, err)
			assert.Equal(t, ir.Waiting, caller.Status, caller.Error)
			assert.Equal(t, "caller-claim", caller.ClaimKey)
			require.Len(t, caller.Nodes, 1)
			assert.Equal(t, ir.NodeWaiting, caller.Nodes[0].Status)
			watches, err := f.runs.repository.ResumeWatches().List(t.Context())
			require.NoError(t, err)
			require.Len(t, watches, 1)
			assert.Equal(t, dagrun.ResumeWatch{
				ID: watches[0].ID, DAGRun: acted.DAGRun(), Root: rootRef, AttemptID: acted.AttemptID, Step: "plan",
				WhenReady: tc.status == ir.Rejected, Due: watches[0].Due,
			}, watches[0])
			f.pollNone(t, "worker-cpu", labels)
		})
	}
}

// A pass over the pending resumes of sub DAG-runs lists the heartbeats once,
// however many there are.
func TestGoneWorkerPassListsHeartbeatsOnce(t *testing.T) {
	t.Parallel()
	f := newHoldFixture(t, holdWait)
	labels := map[string]string{"type": "cpu"}
	f.heartbeat(t, "worker-cpu", labels)
	rootRef := ir.NewDAGRunRef("routed", "root-run")
	children := []string{"child-1", "child-2"}
	for _, id := range children {
		f.dispatchResume(t, rootRef, &ir.DAGRunStatus{
			Name: "routed", DAGRunID: id, AttemptID: "attempt-" + id, Root: rootRef, Parent: rootRef, Status: ir.Queued, Resume: true,
			Nodes: []*ir.Node{{Step: ir.Step{Name: "plan"}, Status: ir.NodeNotStarted}},
		}, "")
	}
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "worker-cpu", Labels: labels, LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
	}))
	heartbeats := &countingHeartbeatStore{WorkerHeartbeatStore: f.heartbeats}
	f.h.workerHeartbeatStore = heartbeats

	f.h.expireGoneWorkerDispatches(t.Context(), time.Now().Add(2*holdWait))

	for _, id := range children {
		attempt, err := f.runs.repository.FindSubAttempt(t.Context(), rootRef, id)
		require.NoError(t, err)
		runStatus, err := attempt.ReadStatus(t.Context())
		require.NoError(t, err)
		assert.Equal(t, ir.Waiting, runStatus.Status)
	}
	assert.EqualValues(t, 1, heartbeats.lists.Load())
}

// countingHeartbeatStore counts the listings of heartbeats.
type countingHeartbeatStore struct {
	dispatch.WorkerHeartbeatStore
	lists atomic.Int32
}

func (s *countingHeartbeatStore) List(ctx context.Context) ([]dispatch.WorkerHeartbeatRecord, error) {
	s.lists.Add(1)
	return s.WorkerHeartbeatStore.List(ctx)
}

// dispatchResume dispatches the resume of the sub DAG-run of checkpoint, whose
// root runs.
func (f *holdFixture) dispatchResume(t *testing.T, root ir.DAGRunRef, checkpoint *ir.DAGRunStatus, targetWorker string) {
	t.Helper()
	f.dispatchRetry(t, root, checkpoint, func(task *coordinatorv1.Task) { task.TargetWorkerId = targetWorker })
}

// dispatchRetry dispatches the retry of the sub DAG-run of status, as set
// changes it, whose root runs.
func (f *holdFixture) dispatchRetry(t *testing.T, root ir.DAGRunRef, status *ir.DAGRunStatus, set func(*coordinatorv1.Task)) {
	t.Helper()
	f.runs.addAttempt(root, &ir.DAGRunStatus{Name: root.Name, DAGRunID: root.ID, Status: ir.Running})
	f.runs.addSubAttempt(root, status.DAGRunID, status)
	task := resumeTask(t, status)
	task.RootDagRunName, task.RootDagRunId = root.Name, root.ID
	task.ParentDagRunName, task.ParentDagRunId = root.Name, root.ID
	set(task)
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)
}

// A root that resumes through a sub DAG-run with no worker for it is refused,
// so that the process that resumes it restores both runs.
func TestRootResumeWithoutWorkerRefused(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, time.Minute)
	rootRef := ir.NewDAGRunRef("routed", "root-run")
	checkpoint := &ir.DAGRunStatus{Name: rootRef.Name, DAGRunID: rootRef.ID, AttemptID: "first", Status: ir.Queued, Resume: true}
	f.runs.addAttempt(rootRef, checkpoint)
	task := resumeTask(t, checkpoint)
	task.RetryPath = `{"hops":[{"step":"call","runId":"child-run"}],"leaf":"resume"}`

	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})

	require.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
	assert.Equal(t, checkpoint, f.status(t, rootRef.ID))
}

// resumeTask returns the task that continues checkpoint.
func resumeTask(t *testing.T, checkpoint *ir.DAGRunStatus) *coordinatorv1.Task {
	t.Helper()
	previous, err := convert.DAGRunStatusToProto(checkpoint)
	require.NoError(t, err)
	task := cpuTask(checkpoint.DAGRunID)
	task.Operation = coordinatorv1.Operation_OPERATION_RETRY
	task.PreviousStatus = previous
	return task
}

// A resume that never reaches a worker fails with the steps it was to go on
// with, so that a retry runs them again. The completed steps keep their results.
func TestUndeliveredResumeFailsUnfinishedSteps(t *testing.T) {
	t.Parallel()

	previous, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{Name: "routed", DAGRunID: "run-resumed", Nodes: []*ir.Node{
		{Step: ir.Step{Name: "build"}, Status: ir.NodeSucceeded},
		{Step: ir.Step{Name: "call"}, Status: ir.NodeWaiting},
	}})
	require.NoError(t, err)
	resume := func() *coordinatorv1.DispatchRequest {
		task := cpuTask("run-resumed")
		task.Operation = coordinatorv1.Operation_OPERATION_RETRY
		task.PreviousStatus = previous
		return &coordinatorv1.DispatchRequest{Task: task}
	}
	assertFailed := func(t *testing.T, runStatus *ir.DAGRunStatus) {
		t.Helper()
		assert.Equal(t, ir.Failed, runStatus.Status)
		require.Len(t, runStatus.Nodes, 2)
		assert.Equal(t, ir.NodeSucceeded, runStatus.Nodes[0].Status)
		assert.Equal(t, ir.NodeFailed, runStatus.Nodes[1].Status)
	}

	t.Run("NoWorkerInTime", func(t *testing.T) {
		f := newHoldFixture(t, time.Minute)
		_, err := f.h.Dispatch(t.Context(), resume())
		require.NoError(t, err)
		require.Equal(t, ir.NodeWaiting, f.status(t, "run-resumed").Nodes[1].Status)

		f.h.expireHeldDispatches(t.Context(), time.Now().Add(2*time.Minute))
		assertFailed(t, f.status(t, "run-resumed"))
	})

	t.Run("HandoffFails", func(t *testing.T) {
		f := newHoldFixture(t, 0)
		f.heartbeat(t, "worker-cpu", map[string]string{"type": "cpu"})
		h := NewHandler(HandlerConfig{
			DAGRunRepository:     f.runs.repository,
			DispatchTaskStore:    &failingDispatchTaskStore{enqueueErr: errors.New("disk full")},
			WorkerHeartbeatStore: f.heartbeats,
		})
		t.Cleanup(func() { h.Close(context.Background()) })
		_, err := h.Dispatch(t.Context(), resume())
		require.Error(t, err)
		assertFailed(t, f.status(t, "run-resumed"))
	})
}

// When a retry of a step in an ended sub DAG-run gets no worker in time, or loses it,
// the step can be retried again while the root runs. The step after it has never run, so
// it has not used the result, and it is not offered for a retry itself.
func TestRetryAfterLostRetry(t *testing.T) {
	t.Parallel()

	rootRef := ir.NewDAGRunRef("routed", "root-run")
	work := ir.Step{Name: "work", ID: "work"}
	for shape, tc := range map[string]struct {
		definition string
		nodes      []ir.Node
	}{
		"Depends": {`
  - id: work
    run: make
  - id: verify
    depends: work
    run: make check
`, []ir.Node{
			{Step: work, Status: ir.NodeFailed},
			{Step: ir.Step{Name: "verify", Depends: []string{"work"}}, Status: ir.NodeAborted},
		}},
		"InferredDepends": {`
  - id: work
    run: make
    outputs:
      - name: image
  - id: verify
    run: echo ${steps.work.outputs.image}
`, []ir.Node{
			{Step: work, Status: ir.NodeFailed},
			{Step: ir.Step{Name: "verify", InferredDepends: []ir.InferredDependency{{Step: "work"}}}, Status: ir.NodeAborted},
		}},
		"ContinueOn": {`
  - id: lint
    run: make lint
    continue_on: failed
  - id: work
    depends: lint
    run: make
  - id: verify
    depends: work
    run: make check
`, []ir.Node{
			{Step: ir.Step{Name: "lint", ContinueOn: ir.ContinueOn{Failure: true}}, Status: ir.NodeFailed},
			{Step: ir.Step{Name: "work", Depends: []string{"lint"}}, Status: ir.NodeFailed},
			{Step: ir.Step{Name: "verify", Depends: []string{"work"}}, Status: ir.NodeAborted},
		}},
	} {
		for name, end := range lostRetries() {
			t.Run(shape+name, func(t *testing.T) {
				t.Parallel()
				f := newHoldFixture(t, holdWait)
				var nodes []*ir.Node
				for _, node := range tc.nodes {
					nodes = append(nodes, &node)
				}
				f.dispatchRetry(t, rootRef, &ir.DAGRunStatus{
					Name: "child", DAGRunID: "child-run", AttemptID: "first", Root: rootRef, Parent: rootRef, Status: ir.Failed, Nodes: nodes,
				}, func(task *coordinatorv1.Task) {
					task.Definition = "type: graph\nsteps:" + tc.definition
					task.Step, task.LiveRetry = "work", true
				})

				end(f)

				attempt, err := f.runs.repository.FindSubAttempt(t.Context(), rootRef, "child-run")
				require.NoError(t, err)
				child, err := attempt.ReadStatus(t.Context())
				require.NoError(t, err)
				require.Equal(t, ir.Failed, child.Status)
				refusals, err := rerun.ChildRefusals(t.Context(), f.runs.repository, &ir.DAGRunStatus{
					Name: rootRef.Name, DAGRunID: rootRef.ID, Status: ir.Running,
					Nodes: []*ir.Node{
						{Step: ir.Step{Name: "build"}, Status: ir.NodeRunning},
						{
							Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: "child"}}, Status: ir.NodeFailed,
							SubRuns: []ir.SubDAGRun{{DAGRunID: child.DAGRunID, DAGName: child.Name}},
						},
					},
				}, child)
				require.NoError(t, err)
				assert.NotContains(t, refusals, "work")
				for step, want := range map[string]ir.NodeStatus{"work": ir.NodeFailed, "verify": ir.NodeAborted} {
					node, err := child.NodeByName(step)
					require.NoError(t, err)
					assert.Equal(t, want, node.Status, step)
				}
			})
		}
	}
}

// lostRetries returns the ways in which a dispatched retry of child-run never runs.
func lostRetries() map[string]func(f *holdFixture) {
	return map[string]func(f *holdFixture){
		"NoWorkerInTime": func(f *holdFixture) {
			f.h.expireHeldDispatches(context.Background(), time.Now().Add(2*holdWait))
		},
		"WorkerLost": func(f *holdFixture) {
			f.h.markRunFailed(context.Background(), "child", "child-run", "worker lost")
		},
	}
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

// A run of another namespace bound to a worker that restarts without
// namespaces fails, rather than waiting for a claim the worker never makes.
func TestBoundDispatchFailsWhenWorkerLosesNamespaces(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	weather := dispatch.NamespaceScope{ID: "weather-id"}
	f.h.namespaces = stubNamespaces{scope: weather, stores: &NamespaceStores{DAGRunRepository: f.runs.repository}}
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "tokyo-gw", LastHeartbeatAt: time.Now().UnixMilli(), Namespaces: true,
	}))
	task := boundTask("run-bound")
	task.Namespace = convert.NamespaceScopeToProto(weather)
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
	assert.Contains(t, runStatus.Error, "without namespaces")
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

// Without a shared heartbeat store, a bound run still names what its worker
// lacks.
func TestBoundDispatchNamesLackOfLocalWorker(t *testing.T) {
	t.Parallel()

	f := newHoldFixture(t, holdWait)
	f.heartbeat(t, "tokyo-gw", nil)
	task := boundTask("run-chat")
	task.Definition = "steps:\n  - name: plan\n    action: chat.completion\n    with: {provider: local, model: m, base_url: 'http://localhost:1', prompt: hi, chat: true}\n"
	_, err := f.h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.NoError(t, err)

	f.h.workerHeartbeatStore = nil
	f.h.startedAt = time.Now().Add(-2 * holdWait)
	now := time.Now().Add(2 * holdWait)
	f.h.mu.Lock()
	f.h.heartbeats["tokyo-gw"] = &heartbeatInfo{workerID: "tokyo-gw", lastHeartbeatAt: now}
	f.h.mu.Unlock()

	f.h.expireGoneWorkerDispatches(t.Context(), now)
	assert.Equal(t, `worker node "tokyo-gw": no worker runs chat steps: upgrade the matching workers`, f.status(t, "run-chat").Error)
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
	expired, err := f.dispatches.ExpirePending(t.Context(), tasks[0].AttemptKey, "worker node is gone", now, now)
	require.NoError(t, err)
	require.True(t, expired)
	assert.Equal(t, ir.NotStarted, f.status(t, "run-crash").Status)

	ExpireHeldDispatchesForTest(f.h, now)
	runStatus := f.status(t, "run-crash")
	assert.Equal(t, ir.Failed, runStatus.Status)
	assert.Equal(t, "worker node is gone", runStatus.Error)
}
