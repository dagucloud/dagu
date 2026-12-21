// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// A kept turn whose lease ends while its worker sends nothing more fails
// with PermissionDenied only once the store is done with the turn: the turn
// keeps nothing and stays active, so its owner releases it at once.
func TestKeepConversationTurnLeaseEnds(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	baseDir := filepath.Join(t.TempDir(), "dag-runs")
	runs := filedagrun.NewStore(baseDir)
	repo := persis.NewDAGRunRepository(runs, filedagrun.NewWorkDirStore(filepath.Join(baseDir, ".dag-run-work"), baseDir),
		persis.DAGRunRepositoryOptions{Conversations: filedagrun.NewConversationStore(runs, 1<<20)})
	dag := &ir.DAG{Name: "chat-dag", Steps: []ir.Step{{Name: "plan", Chat: true}}}
	root := ir.NewDAGRunRef(dag.Name, "run-1")
	attempt, err := repo.CreateAttempt(ctx, dag, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(root.Name, root.ID, root.Name, root.ID, attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: root.Name, DAGRunID: root.ID, AttemptID: attempt.ID(), AttemptKey: attemptKey, Status: ir.Running,
		Nodes: []*ir.Node{{Step: dag.Steps[0], Status: ir.NodeRunning}},
	}))
	require.NoError(t, attempt.Close(ctx))
	leases := &revocableLeases{DAGRunLeaseStore: store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))}
	now := time.Now().UnixMilli()
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, AttemptID: attempt.ID(), WorkerID: "worker-1", DAGRun: root, Root: root,
		ClaimToken: "claim-1", ClaimedAt: now, LastHeartbeatAt: now,
	}))
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		DAGRunRepository: repo, DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute,
	})
	coordinator.SetRelayRecheckIntervalForTest(handler, 10*time.Millisecond)

	name := dagrun.StepConversation(root, ir.Step{Name: "plan"})
	conv, err := repo.Conversations().Open(ctx, root, name)
	require.NoError(t, err)
	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{DAGRun: root, AttemptID: attempt.ID(), Step: "plan"})
	require.NoError(t, err)
	turnID := head.Active.ID
	record, err := json.Marshal(dagrun.ConversationTurn{Prompt: "hi", Reply: "hello", Succeeded: true})
	require.NoError(t, err)
	stream := &stalledUpload{ctx: ctx, waiting: make(chan struct{}), chunks: []*coordinatorv1.KeepConversationTurnChunk{
		{
			Caller: &coordinatorv1.ConversationCaller{
				WorkerId: "worker-1", AttemptKey: attemptKey, AttemptId: attempt.ID(), ClaimToken: "claim-1", Conversation: name,
			},
			TurnId: turnID, Turn: record, Files: []*coordinatorv1.ConversationFileUpdate{{Name: "notes.md"}},
		},
		{File: 0, Data: []byte("plan\n")},
	}}

	ended := make(chan error, 1)
	go func() { ended <- handler.KeepConversationTurn(stream) }()
	select {
	case <-stream.waiting:
	case <-ctx.Done():
		t.Fatal("the upload did not wait for a chunk")
	}
	leases.revoked.Store(true)
	select {
	case err := <-ended:
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
	case <-ctx.Done():
		t.Fatal("the call did not end")
	}

	releaseCtx, cancelRelease := context.WithTimeout(ctx, time.Second)
	defer cancelRelease()
	require.NoError(t, conv.ReleaseTurn(releaseCtx, turnID), "the store still holds the turn")
	head, err = conv.Head(ctx)
	require.NoError(t, err)
	assert.Zero(t, head.Turns)
}

// stalledUpload is the stream of a kept turn whose worker sends chunks and
// then nothing more until ctx ends. waiting closes at the read that finds
// no chunk.
type stalledUpload struct {
	grpc.ServerStream
	ctx     context.Context
	chunks  []*coordinatorv1.KeepConversationTurnChunk
	waiting chan struct{}
	once    sync.Once
}

func (s *stalledUpload) Context() context.Context { return s.ctx }

func (s *stalledUpload) Recv() (*coordinatorv1.KeepConversationTurnChunk, error) {
	if len(s.chunks) > 0 {
		chunk := s.chunks[0]
		s.chunks = s.chunks[1:]
		return chunk, nil
	}
	s.once.Do(func() { close(s.waiting) })
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func (s *stalledUpload) SendAndClose(*coordinatorv1.KeepConversationTurnResponse) error { return nil }
