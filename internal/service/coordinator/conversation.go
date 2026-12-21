// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// RFC 040 "Turns": a turn on a worker reads its conversation and keeps it
// through the coordinator, which applies both to the store of the root
// DAG-run, so that head.json stays the one record of the head. A call
// reaches only the conversations of the root DAG-run of the lease that
// the caller holds, and reads no run history.

const (
	conversationDenied = "conversation access denied"
	// conversationChunkBytes is the largest part of a file in one message.
	conversationChunkBytes = 64 << 10
)

// FetchConversation starts a turn of a conversation of the root DAG-run of
// the caller's attempt, sends the head of the conversation, or sends its
// files and then the head.
func (h *Handler) FetchConversation(req *coordinatorv1.FetchConversationRequest, stream coordinatorv1.CoordinatorService_FetchConversationServer) error {
	ctx := stream.Context()
	conv, err := h.authorizedConversation(ctx, req.GetCaller())
	if err != nil {
		return err
	}
	start := req.GetStart()
	if start != nil && req.GetFiles() {
		return status.Error(codes.InvalidArgument, "a start sends no files")
	}
	var head dagrun.ConversationHead
	switch {
	case start != nil:
		head, err = startTurn(ctx, conv, start)
	case req.GetFiles():
		head, err = conv.ReadFiles(ctx, func(file dagrun.ConversationFile, data io.Reader) error {
			return sendConversationFile(stream, file, data)
		})
	default:
		head, err = conv.Head(ctx)
	}
	if err != nil {
		return conversationRPCError(err)
	}
	wire, err := convert.ConversationHeadToProto(head)
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	return stream.Send(&coordinatorv1.ConversationChunk{Head: wire})
}

// startTurn starts a turn of conv. The coordinator, not the worker, decides
// whether an active turn is stale, so that the rule is the same wherever a
// turn runs: the rule of a turn on the server's host.
func startTurn(ctx context.Context, conv dagrun.Conversation, start *coordinatorv1.ConversationTurnStart) (dagrun.ConversationHead, error) {
	dagRun := ir.NewDAGRunRef(start.GetDagRunName(), start.GetDagRunId())
	return conv.StartTurn(ctx, dagrun.StartTurnRequest{
		DAGRun:    dagRun,
		AttemptID: start.GetAttemptId(),
		Step:      start.GetStep(),
		// Only the step runs turns of its conversation, one at a time, in
		// the one attempt of its DAG-run that runs. A turn of the step that
		// is still active ended with the process that ran it.
		Stale: func(_ context.Context, active dagrun.ActiveTurn) (bool, error) {
			return active.DAGRun == dagRun && active.Step == start.GetStep(), nil
		},
	})
}

// sendConversationFile sends file, whose bytes data reads, in chunks.
func sendConversationFile(stream coordinatorv1.CoordinatorService_FetchConversationServer, file dagrun.ConversationFile, data io.Reader) error {
	chunk := &coordinatorv1.ConversationChunk{File: &coordinatorv1.ConversationFileInfo{Name: file.Name, Size: file.Size, Sha256: file.SHA256}}
	for {
		// Each message gets its own buffer: a sent message stays unchanged.
		buf := make([]byte, conversationChunkBytes)
		n, err := io.ReadFull(data, buf)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		}
		if n > 0 || chunk.File != nil {
			chunk.Data = buf[:n]
			if err := stream.Send(chunk); err != nil {
				return err
			}
		}
		if n < len(buf) {
			return nil
		}
		chunk = &coordinatorv1.ConversationChunk{}
	}
}

// KeepConversationTurn keeps the active turn of a conversation of the root
// DAG-run of the caller's attempt, or releases it.
func (h *Handler) KeepConversationTurn(stream coordinatorv1.CoordinatorService_KeepConversationTurnServer) error {
	ctx := stream.Context()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	conv, err := h.authorizedConversation(ctx, first.GetCaller())
	if err != nil {
		return err
	}
	if first.GetTurnId() == "" {
		return status.Error(codes.InvalidArgument, "turn_id is required")
	}
	if first.GetRelease() {
		if err := conv.ReleaseTurn(ctx, first.GetTurnId()); err != nil {
			return conversationRPCError(err)
		}
		return stream.SendAndClose(&coordinatorv1.KeepConversationTurnResponse{})
	}
	var turn dagrun.ConversationTurn
	if err := json.Unmarshal(first.GetTurn(), &turn); err != nil {
		return status.Errorf(codes.InvalidArgument, "the record of the turn: %v", err)
	}
	files := &keptFiles{stream: stream, count: len(first.GetFiles())}
	updates := make([]dagrun.ConversationFileUpdate, len(first.GetFiles()))
	for i, file := range first.GetFiles() {
		updates[i] = dagrun.ConversationFileUpdate{Name: file.GetName(), Append: file.GetAppend(), Data: files.reader(i)}
	}
	head, err := conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: first.GetTurnId(), Files: updates, Turn: turn})
	if err != nil {
		return conversationRPCError(err)
	}
	wire, err := convert.ConversationHeadToProto(head)
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	return stream.SendAndClose(&coordinatorv1.KeepConversationTurnResponse{Head: wire})
}

// keptFiles reads the bytes of the files of a kept turn from the chunks of
// its stream: each chunk belongs to the file at its index, and the files
// come in order.
type keptFiles struct {
	stream coordinatorv1.CoordinatorService_KeepConversationTurnServer
	count  int
	// current is the index of the file that pending belongs to, and pending
	// the bytes of the last chunk not yet read. ended tells that the stream
	// has no further chunk.
	current int
	pending []byte
	ended   bool
}

// reader returns the reader of the file at index i.
func (k *keptFiles) reader(i int) io.Reader {
	return readerFunc(func(p []byte) (int, error) { return k.read(i, p) })
}

func (k *keptFiles) read(i int, p []byte) (int, error) {
	for len(k.pending) == 0 || k.current < i {
		if k.current > i || k.ended {
			return 0, io.EOF
		}
		chunk, err := k.stream.Recv()
		if errors.Is(err, io.EOF) {
			k.ended = true
			return 0, io.EOF
		}
		if err != nil {
			return 0, err
		}
		next := int(chunk.GetFile())
		if next < k.current || next >= k.count {
			return 0, status.Errorf(codes.InvalidArgument, "a chunk of file %d follows file %d of %d", next, k.current, k.count)
		}
		k.current, k.pending = next, chunk.GetData()
	}
	if k.current > i {
		return 0, io.EOF
	}
	n := copy(p, k.pending)
	k.pending = k.pending[n:]
	return n, nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// authorizedConversation runs the identity checks of the model relay that
// prove the dispatch of the caller's attempt and its fresh lease, and opens
// the conversation that caller names in the root DAG-run of the lease.
func (h *Handler) authorizedConversation(ctx context.Context, caller *coordinatorv1.ConversationCaller) (dagrun.Conversation, error) {
	if caller.GetConversation() == "" {
		return nil, status.Error(codes.InvalidArgument, "conversation is required")
	}
	lease, err := h.dispatchLease(ctx, relayIdentity{
		workerID: caller.GetWorkerId(), attemptKey: caller.GetAttemptKey(), attemptID: caller.GetAttemptId(), claimToken: caller.GetClaimToken(),
	}, conversationDenied)
	if err != nil {
		return nil, err
	}
	if ctx, err = h.inNamespace(ctx, lease.Namespace); err != nil {
		return nil, err
	}
	repo := h.stores(ctx).DAGRunRepository
	if repo == nil {
		return nil, status.Error(codes.FailedPrecondition, "DAG-run repository is not configured")
	}
	root := lease.Root
	if root.Zero() {
		root = lease.DAGRun
	}
	conv, err := repo.Conversations().Open(ctx, root, caller.GetConversation())
	if err != nil {
		return nil, conversationRPCError(err)
	}
	return conv, nil
}

// conversationRPCError maps an error of the conversation store to its
// status, which conversationClientError maps back.
func conversationRPCError(err error) error {
	switch {
	case errors.Is(err, dagrun.ErrConversationBusy):
		return status.Error(codes.Aborted, err.Error())
	case errors.Is(err, dagrun.ErrTurnNotActive):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, dagrun.ErrConversationTooLarge):
		return status.Error(codes.ResourceExhausted, err.Error())
	case errors.Is(err, dagrun.ErrDAGRunIDNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	return status.Error(codes.Internal, fmt.Sprintf("conversation: %v", err))
}
