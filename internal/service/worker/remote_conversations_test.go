// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"bytes"
	"context"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/persis/testutil"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

// conversationMaxSize is the size limit of each conversation that the
// coordinator of a conversationCoordinator keeps.
const conversationMaxSize = 256 << 10

// conversationCoordinator is a coordinator over gRPC whose DAG-run store
// keeps conversations, with a running attempt of chat-dag per run that it
// dispatched to worker-1 with the claim token claim-<run>.
type conversationCoordinator struct {
	client coordinator.Client
	owner  serviceregistry.HostInfo
	runs   map[string]coordinator.WorkerAttempt
	repo   *persis.DAGRunRepository
	leases dispatch.DAGRunLeaseStore
}

func newConversationCoordinator(t *testing.T, runIDs ...string) *conversationCoordinator {
	t.Helper()
	ctx := t.Context()
	baseDir := filepath.Join(t.TempDir(), "dag-runs")
	runStore := filedagrun.NewStore(baseDir)
	repo := persis.NewDAGRunRepository(runStore, filedagrun.NewWorkDirStore(filepath.Join(baseDir, ".dag-run-work"), baseDir),
		persis.DAGRunRepositoryOptions{Conversations: filedagrun.NewConversationStore(runStore, conversationMaxSize)})
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	dag := &ir.DAG{Name: "chat-dag", Steps: []ir.Step{{Name: "plan", Chat: true}, {Name: "ask", AskUser: true}}}
	now := time.Now()
	runs := make(map[string]coordinator.WorkerAttempt)
	for _, runID := range runIDs {
		attempt, err := repo.CreateAttempt(ctx, dag, now, runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		ref := ir.NewDAGRunRef(dag.Name, runID)
		key := ir.GenerateAttemptKey(dag.Name, runID, dag.Name, runID, attempt.ID())
		writeRunStatus(t, attempt, ir.DAGRunStatus{
			Name: dag.Name, DAGRunID: runID, AttemptID: attempt.ID(), AttemptKey: key, WorkerID: "worker-1", Status: ir.Running,
			Nodes: planNodes(),
		})
		require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey: key, AttemptID: attempt.ID(), WorkerID: "worker-1", DAGRun: ref, Root: ref,
			ClaimToken: "claim-" + runID, ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
		}))
		runs[runID] = coordinator.WorkerAttempt{WorkerID: "worker-1", AttemptKey: key, AttemptID: attempt.ID()}
	}
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		DAGRunRepository: repo, DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute,
	})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer()
	coordinatorv1.RegisterCoordinatorServiceServer(server, handler)
	healthServer := health.NewServer()
	grpc_health_v1.RegisterHealthServer(server, healthServer)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	addr := listener.Addr().(*net.TCPAddr)
	owner := serviceregistry.HostInfo{ID: "coord-1", Host: addr.IP.String(), Port: addr.Port, Status: serviceregistry.ServiceStatusActive}
	client := coordinator.New(oneCoordinator{owner}, coordinator.DefaultConfig())
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })
	return &conversationCoordinator{client: client, owner: owner, runs: runs, repo: repo, leases: leases}
}

// writeRunStatus writes status as the latest status of attempt.
func writeRunStatus(t *testing.T, attempt dagrun.Attempt, status ir.DAGRunStatus) {
	t.Helper()
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), status))
	require.NoError(t, attempt.Close(t.Context()))
}

// oneCoordinator is a service registry with one coordinator.
type oneCoordinator struct{ host serviceregistry.HostInfo }

func (oneCoordinator) Register(context.Context, serviceregistry.ServiceName, serviceregistry.HostInfo) error {
	return nil
}

func (oneCoordinator) Unregister(context.Context) {}

func (r oneCoordinator) GetServiceMembers(context.Context, serviceregistry.ServiceName) ([]serviceregistry.HostInfo, error) {
	return []serviceregistry.HostInfo{r.host}, nil
}

func (oneCoordinator) UpdateStatus(context.Context, serviceregistry.ServiceName, serviceregistry.ServiceStatus) error {
	return nil
}

// conversation returns the conversation name of the run runID as its
// worker reaches it with claimToken.
func (c *conversationCoordinator) conversation(t *testing.T, runID, claimToken, name string) dagrun.Conversation {
	t.Helper()
	root := ir.NewDAGRunRef("chat-dag", runID)
	conversations := newRemoteConversations(c.client, c.owner, c.runs[runID], claimToken, root)
	require.NotNil(t, conversations)
	conv, err := conversations.Open(t.Context(), root, name)
	require.NoError(t, err)
	return conv
}

// planNodes are the nodes of a run whose step plan is its one chat step,
// beside the command step deploy.
func planNodes() []*ir.Node {
	return []*ir.Node{{Step: ir.Step{Name: "plan", Chat: true}}, {Step: ir.Step{Name: "ask", AskUser: true}}, {Step: ir.Step{Name: "deploy"}}}
}

// planConversation is the conversation of the step plan of the run runID.
func planConversation(runID string) string {
	return dagrun.StepConversation(ir.NewDAGRunRef("chat-dag", runID), ir.Step{Name: "plan"})
}

func readConversationFiles(t *testing.T, conv dagrun.Conversation) (dagrun.ConversationHead, map[string]string, error) {
	t.Helper()
	files := make(map[string]string)
	head, err := conv.ReadFiles(t.Context(), func(file dagrun.ConversationFile, data io.Reader) error {
		content, err := io.ReadAll(data)
		files[file.Name] = string(content)
		return err
	})
	return head, files, err
}

// keepTurn keeps the turn turnID with files, which it appends to those of
// the conversation when appendFiles is set and writes in full otherwise.
func keepTurn(t *testing.T, conv dagrun.Conversation, turnID string, appendFiles bool, files map[string]string) (dagrun.ConversationHead, error) {
	t.Helper()
	var updates []dagrun.ConversationFileUpdate
	for name, content := range files {
		updates = append(updates, dagrun.ConversationFileUpdate{Name: name, Append: appendFiles, Data: strings.NewReader(content)})
	}
	return conv.KeepTurn(t.Context(), dagrun.KeepTurnRequest{
		TurnID: turnID, Files: updates,
		Turn: dagrun.ConversationTurn{TurnID: turnID, Step: "plan", Prompt: "hi", Reply: "hello", Succeeded: true},
	})
}

// A turn on a worker starts, keeps its files, and reads them back through
// the coordinator. A file larger than one message arrives whole, and a turn
// that would grow the conversation above its size limit keeps nothing.
func TestRemoteConversationTurn(t *testing.T) {
	t.Parallel()

	coord := newConversationCoordinator(t, "run-1")
	conv := coord.conversation(t, "run-1", "claim-run-1", planConversation("run-1"))
	start := dagrun.StartTurnRequest{DAGRun: ir.NewDAGRunRef("chat-dag", "run-1"), AttemptID: coord.runs["run-1"].AttemptID, Step: "plan"}

	head, err := conv.StartTurn(t.Context(), start)
	require.NoError(t, err)
	require.NotNil(t, head.Active)
	large := strings.Repeat("transcript line\n", 10<<10)
	head, err = keepTurn(t, conv, head.Active.ID, false, map[string]string{"session.jsonl": large, "notes.md": "first\n"})
	require.NoError(t, err)
	assert.Equal(t, 1, head.Turns)
	assert.Nil(t, head.Active)

	head, files, err := readConversationFiles(t, conv)
	require.NoError(t, err)
	assert.Equal(t, 1, head.Turns)
	assert.Equal(t, map[string]string{"session.jsonl": large, "notes.md": "first\n"}, files)

	head, err = conv.StartTurn(t.Context(), start)
	require.NoError(t, err)
	_, err = keepTurn(t, conv, head.Active.ID, true, map[string]string{"session.jsonl": string(bytes.Repeat([]byte("x"), conversationMaxSize))})
	require.ErrorIs(t, err, dagrun.ErrConversationTooLarge)
	_, files, err = readConversationFiles(t, conv)
	require.NoError(t, err)
	assert.Equal(t, large, files["session.jsonl"], "a refused turn keeps nothing")
}

// No worker can continue the session of an agent, so the coordinator refuses
// the turn before the worker runs its CLI, and leaves the session as it was.
func TestRemoteConversationOfSession(t *testing.T) {
	t.Parallel()

	coord := newConversationCoordinator(t, "run-1")
	root := ir.NewDAGRunRef("chat-dag", "run-1")
	start := dagrun.StartTurnRequest{DAGRun: root, AttemptID: coord.runs["run-1"].AttemptID, Step: "plan"}
	local, err := coord.repo.Conversations().Open(t.Context(), root, planConversation("run-1"))
	require.NoError(t, err)
	head, err := local.StartTurn(t.Context(), start)
	require.NoError(t, err)
	session := dagrun.ConversationSession{Ref: "session-1"}
	require.NoError(t, local.(dagrun.SessionConversation).MarkPrompted(t.Context(), head.Active.ID, session))
	require.NoError(t, local.ReleaseTurn(t.Context(), head.Active.ID))

	conv := coord.conversation(t, "run-1", "claim-run-1", planConversation("run-1"))
	_, err = conv.StartTurn(t.Context(), start)
	require.ErrorContains(t, err, dagrun.ErrConversationAgentKind.Error())
	head, err = local.Head(t.Context())
	require.NoError(t, err)
	assert.Nil(t, head.Active)
	require.NotNil(t, head.Session)
	assert.True(t, head.Session.Prompted)
}

// The coordinator decides whether an active turn is stale, whatever the
// worker's Stale says: a turn that the same step of the same DAG-run left
// active ended with the process that ran it, and a new turn replaces it. A
// turn of another step cannot start in the step's conversation.
func TestRemoteConversationStaleTurn(t *testing.T) {
	t.Parallel()

	coord := newConversationCoordinator(t, "run-1")
	conv := coord.conversation(t, "run-1", "claim-run-1", planConversation("run-1"))
	start := dagrun.StartTurnRequest{
		DAGRun: ir.NewDAGRunRef("chat-dag", "run-1"), AttemptID: coord.runs["run-1"].AttemptID, Step: "plan",
		Stale: func(context.Context, dagrun.ActiveTurn) (bool, error) { return true, nil },
	}
	first, err := conv.StartTurn(t.Context(), start)
	require.NoError(t, err)

	other := start
	other.Step = "review"
	_, err = conv.StartTurn(t.Context(), other)
	require.ErrorContains(t, err, "conversation access denied")

	second, err := conv.StartTurn(t.Context(), start)
	require.NoError(t, err)
	require.NotNil(t, second.Active)
	assert.NotEqual(t, first.Active.ID, second.Active.ID)

	_, err = keepTurn(t, conv, first.Active.ID, false, nil)
	require.ErrorIs(t, err, dagrun.ErrTurnNotActive, "the replaced turn keeps nothing")
	require.NoError(t, conv.ReleaseTurn(t.Context(), second.Active.ID))
	head, err := conv.Head(t.Context())
	require.NoError(t, err)
	assert.Nil(t, head.Active)
}

// A worker reaches the conversations of the root DAG-run of its own
// attempt alone: a call without its claim token is refused, as is a call
// that names another run, and the name of another run's conversation
// opens no conversation of that run.
func TestRemoteConversationOfAnotherRun(t *testing.T) {
	t.Parallel()

	coord := newConversationCoordinator(t, "run-1", "run-2")
	other := coord.conversation(t, "run-2", "claim-run-2", planConversation("run-2"))
	head, err := other.StartTurn(t.Context(), dagrun.StartTurnRequest{
		DAGRun: ir.NewDAGRunRef("chat-dag", "run-2"), AttemptID: coord.runs["run-2"].AttemptID, Step: "plan",
	})
	require.NoError(t, err)
	_, err = keepTurn(t, other, head.Active.ID, false, map[string]string{"notes.md": "secret\n"})
	require.NoError(t, err)

	_, err = coord.conversation(t, "run-1", "claim-run-2", planConversation("run-2")).Head(t.Context())
	require.ErrorContains(t, err, "conversation access denied")

	own := newRemoteConversations(coord.client, coord.owner, coord.runs["run-1"], "claim-run-1", ir.NewDAGRunRef("chat-dag", "run-1"))
	_, err = own.Open(t.Context(), ir.NewDAGRunRef("chat-dag", "run-2"), planConversation("run-2"))
	require.Error(t, err)

	head, files, err := readConversationFiles(t, coord.conversation(t, "run-1", "claim-run-1", planConversation("run-2")))
	require.NoError(t, err)
	assert.Zero(t, head.Turns)
	assert.Empty(t, files)
}

// A turn on a worker belongs to the attempt of the worker's lease or to a
// sub DAG-run of the same root that the worker runs, and starts in the
// conversation of its step, a chat or ask_user step. A start that names
// another attempt, another root DAG-run, a sub DAG-run of another worker,
// the conversation of another step, a step that holds no conversation, or
// an attempt that a retry replaced is refused.
func TestRemoteConversationTurnOwner(t *testing.T) {
	t.Parallel()

	coord := newConversationCoordinator(t, "run-1", "run-2")
	root := ir.NewDAGRunRef("chat-dag", "run-1")
	child := &ir.DAG{Name: "child-dag", Steps: []ir.Step{{Name: "plan", Chat: true}}}
	subAttempts := make(map[string]string)
	for runID, workerID := range map[string]string{"sub-1": "worker-1", "sub-2": "worker-2"} {
		attempt, err := coord.repo.CreateAttempt(t.Context(), child, time.Now(), runID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
		require.NoError(t, err)
		writeRunStatus(t, attempt, ir.DAGRunStatus{
			Name: child.Name, DAGRunID: runID, AttemptID: attempt.ID(), Root: root, WorkerID: workerID, Status: ir.Running,
			Nodes: planNodes(),
		})
		subAttempts[runID] = attempt.ID()
	}
	// startStep starts and releases a turn of step in the conversation of
	// the step named conversation of dagRun.
	startStep := func(dagRun ir.DAGRunRef, attemptID, conversation, step string) error {
		conv := coord.conversation(t, "run-1", "claim-run-1", dagrun.StepConversation(dagRun, ir.Step{Name: conversation}))
		head, err := conv.StartTurn(t.Context(), dagrun.StartTurnRequest{DAGRun: dagRun, AttemptID: attemptID, Step: step})
		if err == nil {
			require.NoError(t, conv.ReleaseTurn(t.Context(), head.Active.ID))
		}
		return err
	}
	start := func(dagRun ir.DAGRunRef, attemptID string) error { return startStep(dagRun, attemptID, "plan", "plan") }

	require.NoError(t, start(root, coord.runs["run-1"].AttemptID))
	require.NoError(t, start(ir.NewDAGRunRef("child-dag", "sub-1"), subAttempts["sub-1"]))
	require.NoError(t, startStep(root, coord.runs["run-1"].AttemptID, "ask", "ask"), "an ask_user step")
	for name, denied := range map[string]error{
		"another attempt":             start(root, "attempt-0"),
		"another root DAG-run":        start(ir.NewDAGRunRef("chat-dag", "run-2"), coord.runs["run-2"].AttemptID),
		"a sub DAG-run of worker-2":   start(ir.NewDAGRunRef("child-dag", "sub-2"), subAttempts["sub-2"]),
		"another attempt of a child":  start(ir.NewDAGRunRef("child-dag", "sub-1"), "attempt-0"),
		"another step":                startStep(root, coord.runs["run-1"].AttemptID, "plan", "review"),
		"a step with no conversation": startStep(root, coord.runs["run-1"].AttemptID, "deploy", "deploy"),
	} {
		assert.ErrorContains(t, denied, "conversation access denied", name)
	}

	// The lease of a sub DAG-run that the worker runs reaches no turn of
	// its root.
	subLease, err := coord.repo.CreateAttempt(t.Context(), child, time.Now(), "sub-3", persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	subRef := ir.NewDAGRunRef(child.Name, "sub-3")
	subKey := ir.GenerateAttemptKey(root.Name, root.ID, subRef.Name, subRef.ID, subLease.ID())
	writeRunStatus(t, subLease, ir.DAGRunStatus{
		Name: child.Name, DAGRunID: subRef.ID, AttemptID: subLease.ID(), AttemptKey: subKey, Root: root, WorkerID: "worker-1", Status: ir.Running, Nodes: planNodes(),
	})
	now := time.Now().UnixMilli()
	require.NoError(t, coord.leases.Upsert(t.Context(), dispatch.DAGRunLease{
		AttemptKey: subKey, AttemptID: subLease.ID(), WorkerID: "worker-1", DAGRun: subRef, Root: root,
		ClaimToken: "claim-sub-3", ClaimedAt: now, LastHeartbeatAt: now,
	}))
	fromSub := newRemoteConversations(coord.client, coord.owner, coordinator.WorkerAttempt{WorkerID: "worker-1", AttemptKey: subKey, AttemptID: subLease.ID()}, "claim-sub-3", root)
	rootConv, err := fromSub.Open(t.Context(), root, planConversation("run-1"))
	require.NoError(t, err)
	_, err = rootConv.StartTurn(t.Context(), dagrun.StartTurnRequest{DAGRun: root, AttemptID: coord.runs["run-1"].AttemptID, Step: "plan"})
	assert.ErrorContains(t, err, "conversation access denied", "a sub DAG-run's lease")

	// A run that has not reported its nodes yet starts the turns of the
	// chat and ask_user steps of its DAG.
	attempt, err := coord.repo.FindAttempt(t.Context(), root)
	require.NoError(t, err)
	writeRunStatus(t, attempt, ir.DAGRunStatus{
		Name: root.Name, DAGRunID: root.ID, AttemptID: coord.runs["run-1"].AttemptID, WorkerID: "worker-1", Status: ir.NotStarted,
	})
	require.NoError(t, start(root, coord.runs["run-1"].AttemptID))
	require.NoError(t, startStep(root, coord.runs["run-1"].AttemptID, "ask", "ask"))

	// A retry that replaced the lease's attempt ends its turns.
	writeRunStatus(t, attempt, ir.DAGRunStatus{
		Name: root.Name, DAGRunID: root.ID, AttemptID: "attempt-retry", WorkerID: "worker-2", Status: ir.Running, Nodes: planNodes(),
	})
	assert.ErrorContains(t, start(root, coord.runs["run-1"].AttemptID), "conversation access denied")
}

// A step on a worker that names a conversation continues the one of the
// root DAG-run that steps of the root and of its sub DAG-runs share, whatever
// labels their DAGs have. An active turn of another DAG-run blocks a start
// while a worker holds a fresh lease of the claim that run's status names.
func TestRemoteNamedConversation(t *testing.T) {
	t.Parallel()

	coord := newConversationCoordinator(t, "run-1")
	root := ir.NewDAGRunRef("chat-dag", "run-1")
	rootAttempt := coord.runs["run-1"].AttemptID
	named := func(step string) []*ir.Node {
		return append(planNodes(), &ir.Node{Step: ir.Step{Name: step, Conversation: "main"}})
	}
	attempt, err := coord.repo.FindAttempt(t.Context(), root)
	require.NoError(t, err)
	writeRunStatus(t, attempt, ir.DAGRunStatus{
		Name: root.Name, DAGRunID: root.ID, AttemptID: rootAttempt, AttemptKey: coord.runs["run-1"].AttemptKey,
		WorkerID: "worker-1", Status: ir.Running, Nodes: named("implement"),
	})
	child := &ir.DAG{Name: "child-dag", Steps: []ir.Step{{Name: "review", Conversation: "main"}}}
	// subRun records a running sub DAG-run of root on workerID.
	subRun := func(runID, workerID string, status ir.DAGRunStatus) (ir.DAGRunRef, string) {
		sub, err := coord.repo.CreateAttempt(t.Context(), child, time.Now(), runID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
		require.NoError(t, err)
		status.Name, status.DAGRunID, status.AttemptID, status.Root = child.Name, runID, sub.ID(), root
		status.WorkerID, status.Status, status.Nodes = workerID, ir.Running, named("review")
		writeRunStatus(t, sub, status)
		return ir.NewDAGRunRef(child.Name, runID), sub.ID()
	}
	conv := coord.conversation(t, "run-1", "claim-run-1", "main")
	// start starts a turn of step in dagRun, and keeps it when keep is set
	// or releases it.
	start := func(dagRun ir.DAGRunRef, attemptID, step string, keep bool) (dagrun.ConversationHead, error) {
		head, err := conv.StartTurn(t.Context(), dagrun.StartTurnRequest{DAGRun: dagRun, AttemptID: attemptID, Step: step})
		if err != nil {
			return head, err
		}
		if keep {
			_, err = keepTurn(t, conv, head.Active.ID, false, map[string]string{"session.jsonl": step + "\n"})
			return head, err
		}
		return head, conv.ReleaseTurn(t.Context(), head.Active.ID)
	}

	_, err = start(root, rootAttempt, "implement", true)
	require.NoError(t, err)
	review, reviewAttempt := subRun("sub-1", "worker-1", ir.DAGRunStatus{})
	head, err := start(review, reviewAttempt, "review", false)
	require.NoError(t, err)
	assert.Equal(t, 1, head.Turns, "the sub DAG-run continues the root's turns")
	_, err = start(root, rootAttempt, "plan", false)
	assert.ErrorContains(t, err, "conversation access denied", "the conversation of another step")

	lab, labAttempt := subRun("sub-lab", "worker-1", ir.DAGRunStatus{Labels: []string{"workspace=lab"}})
	head, err = start(lab, labAttempt, "review", false)
	require.NoError(t, err)
	assert.Equal(t, 1, head.Turns)

	// sub-2 runs on worker-2 under its own lease, and sub-3 in its process
	// under the claim of sub-2.
	dispatched, dispatchedAttempt := subRun("sub-2", "worker-2", ir.DAGRunStatus{})
	key := ir.GenerateAttemptKey(root.Name, root.ID, dispatched.Name, dispatched.ID, dispatchedAttempt)
	sub2, err := coord.repo.FindSubAttempt(t.Context(), root, dispatched.ID)
	require.NoError(t, err)
	writeRunStatus(t, sub2, ir.DAGRunStatus{
		Name: dispatched.Name, DAGRunID: dispatched.ID, AttemptID: dispatchedAttempt, AttemptKey: key, Root: root,
		WorkerID: "worker-2", Status: ir.Running, Nodes: named("review"),
	})
	lease := dispatch.DAGRunLease{
		AttemptKey: key, AttemptID: dispatchedAttempt, WorkerID: "worker-2", DAGRun: dispatched, Root: root,
		ClaimToken: "claim-sub-2", ClaimedAt: time.Now().UnixMilli(), LastHeartbeatAt: time.Now().UnixMilli(),
	}
	require.NoError(t, coord.leases.Upsert(t.Context(), lease))
	inProcess, inProcessAttempt := subRun("sub-3", "worker-2", ir.DAGRunStatus{Parent: dispatched, ClaimKey: key})
	stored, err := coord.repo.Conversations().Open(t.Context(), root, "main")
	require.NoError(t, err)
	_, err = stored.StartTurn(t.Context(), dagrun.StartTurnRequest{DAGRun: inProcess, AttemptID: inProcessAttempt, Step: "review"})
	require.NoError(t, err)

	_, err = start(root, rootAttempt, "implement", false)
	require.ErrorIs(t, err, dagrun.ErrConversationBusy, "worker-2 holds a fresh lease of sub-2")
	require.NoError(t, coord.leases.Delete(t.Context(), key))
	_, err = start(root, rootAttempt, "implement", false)
	require.NoError(t, err, "the turn of sub-3 ended with worker-2's lease of sub-2")
}

// A keep whose answer is lost after the coordinator kept the turn reports
// the turn kept, and a repeated keep of that turn keeps nothing more.
func TestRemoteConversationKeepAnswerLost(t *testing.T) {
	t.Parallel()

	coord := newConversationCoordinator(t, "run-1")
	root := ir.NewDAGRunRef("chat-dag", "run-1")
	lossy := &lostKeepAnswers{ConversationClient: coord.client.(coordinator.ConversationClient)}
	conversations := &remoteConversations{client: lossy, owner: coord.owner, run: coord.runs["run-1"], claimToken: "claim-run-1", root: root}
	conv, err := conversations.Open(t.Context(), root, planConversation("run-1"))
	require.NoError(t, err)
	head, err := conv.StartTurn(t.Context(), dagrun.StartTurnRequest{DAGRun: root, AttemptID: coord.runs["run-1"].AttemptID, Step: "plan"})
	require.NoError(t, err)
	turnID := head.Active.ID

	head, err = keepTurn(t, conv, turnID, false, map[string]string{"notes.md": "plan\n"})
	require.NoError(t, err)
	assert.Equal(t, 1, head.Turns)
	assert.Equal(t, turnID, head.LastTurnID)

	head, err = keepTurn(t, coord.conversation(t, "run-1", "claim-run-1", planConversation("run-1")), turnID, true, map[string]string{"notes.md": "again\n"})
	require.NoError(t, err)
	assert.Equal(t, 1, head.Turns)
	_, files, err := readConversationFiles(t, conv)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"notes.md": "plan\n"}, files)
}

// lostKeepAnswers is a conversation client whose kept turns lose the
// coordinator's answer.
type lostKeepAnswers struct {
	coordinator.ConversationClient
}

func (c *lostKeepAnswers) KeepConversationTurn(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_KeepConversationTurnClient, error) {
	stream, err := c.ConversationClient.KeepConversationTurn(ctx, owner)
	return lostAnswerStream{stream}, err
}

type lostAnswerStream struct {
	coordinatorv1.CoordinatorService_KeepConversationTurnClient
}

func (s lostAnswerStream) CloseAndRecv() (*coordinatorv1.KeepConversationTurnResponse, error) {
	if _, err := s.CoordinatorService_KeepConversationTurnClient.CloseAndRecv(); err != nil {
		return nil, err
	}
	return nil, status.Error(codes.Unavailable, "connection reset")
}
