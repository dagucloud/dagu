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
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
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
}

func newConversationCoordinator(t *testing.T, runIDs ...string) *conversationCoordinator {
	t.Helper()
	ctx := t.Context()
	baseDir := filepath.Join(t.TempDir(), "dag-runs")
	runStore := filedagrun.NewStore(baseDir)
	repo := persis.NewDAGRunRepository(runStore, filedagrun.NewWorkDirStore(filepath.Join(baseDir, ".dag-run-work"), baseDir),
		persis.DAGRunRepositoryOptions{Conversations: filedagrun.NewConversationStore(runStore, conversationMaxSize)})
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	dag := &ir.DAG{Name: "chat-dag", Steps: []ir.Step{{Name: "plan", Chat: true}}}
	now := time.Now()
	runs := make(map[string]coordinator.WorkerAttempt)
	for _, runID := range runIDs {
		attempt, err := repo.CreateAttempt(ctx, dag, now, runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		ref := ir.NewDAGRunRef(dag.Name, runID)
		key := ir.GenerateAttemptKey(dag.Name, runID, dag.Name, runID, attempt.ID())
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
	return &conversationCoordinator{client: client, owner: owner, runs: runs}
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
	conv := coord.conversation(t, "run-1", "claim-run-1", "planning")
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

// The coordinator decides whether an active turn is stale, whatever the
// worker's Stale says: a turn that the same step of the same DAG-run left
// active ended with the process that ran it, and a new turn replaces it; a
// turn of another step keeps the conversation busy.
func TestRemoteConversationBusy(t *testing.T) {
	t.Parallel()

	coord := newConversationCoordinator(t, "run-1")
	conv := coord.conversation(t, "run-1", "claim-run-1", "planning")
	start := dagrun.StartTurnRequest{
		DAGRun: ir.NewDAGRunRef("chat-dag", "run-1"), AttemptID: coord.runs["run-1"].AttemptID, Step: "plan",
		Stale: func(context.Context, dagrun.ActiveTurn) (bool, error) { return true, nil },
	}
	first, err := conv.StartTurn(t.Context(), start)
	require.NoError(t, err)

	other := start
	other.Step = "review"
	_, err = conv.StartTurn(t.Context(), other)
	require.ErrorIs(t, err, dagrun.ErrConversationBusy)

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
// that names another run, and the same name in another run is another
// conversation.
func TestRemoteConversationOfAnotherRun(t *testing.T) {
	t.Parallel()

	coord := newConversationCoordinator(t, "run-1", "run-2")
	other := coord.conversation(t, "run-2", "claim-run-2", "planning")
	head, err := other.StartTurn(t.Context(), dagrun.StartTurnRequest{
		DAGRun: ir.NewDAGRunRef("chat-dag", "run-2"), AttemptID: coord.runs["run-2"].AttemptID, Step: "plan",
	})
	require.NoError(t, err)
	_, err = keepTurn(t, other, head.Active.ID, false, map[string]string{"notes.md": "secret\n"})
	require.NoError(t, err)

	_, err = coord.conversation(t, "run-1", "claim-run-2", "planning").Head(t.Context())
	require.ErrorContains(t, err, "conversation access denied")

	own := newRemoteConversations(coord.client, coord.owner, coord.runs["run-1"], "claim-run-1", ir.NewDAGRunRef("chat-dag", "run-1"))
	_, err = own.Open(t.Context(), ir.NewDAGRunRef("chat-dag", "run-2"), "planning")
	require.Error(t, err)

	head, files, err := readConversationFiles(t, coord.conversation(t, "run-1", "claim-run-1", "planning"))
	require.NoError(t, err)
	assert.Zero(t, head.Turns)
	assert.Empty(t, files)
}
