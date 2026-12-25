// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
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
// the caller holds, and a turn that it starts, keeps, or releases belongs
// to the attempt of that lease or to a sub DAG-run that the caller's
// worker runs.

const (
	conversationDenied = "conversation access denied"
	// conversationChunkBytes is the largest part of a file in one message.
	conversationChunkBytes = 64 << 10
)

// FetchConversation starts a turn of a conversation of the root DAG-run of
// the caller's attempt, sends the head of the conversation, or sends its
// files and then the head.
func (h *Handler) FetchConversation(req *coordinatorv1.FetchConversationRequest, stream coordinatorv1.CoordinatorService_FetchConversationServer) error {
	call, err := h.authorizedConversation(stream.Context(), req.GetCaller())
	if err != nil {
		return err
	}
	ctx, conv := call.ctx, call.conv
	start := req.GetStart()
	if start != nil && req.GetFiles() {
		return status.Error(codes.InvalidArgument, "a start sends no files")
	}
	var head dagrun.ConversationHead
	switch {
	case start != nil:
		head, err = h.startTurn(call, start)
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

// startTurn starts a turn of the conversation of call as start names it,
// once the turn's DAG-run and attempt belong to the caller, its step holds
// a conversation in that DAG-run, the conversation is the one of the step,
// and a named conversation stays in the workspace of the root DAG-run. The
// coordinator, not the worker, decides by dagrun.StaleTurn whether an
// active turn is stale.
func (h *Handler) startTurn(call *conversationCall, start *coordinatorv1.ConversationTurnStart) (dagrun.ConversationHead, error) {
	dagRun := ir.NewDAGRunRef(start.GetDagRunName(), start.GetDagRunId())
	stepName := start.GetStep()
	if stepName == "" {
		return dagrun.ConversationHead{}, status.Error(codes.InvalidArgument, "the step of the turn is required")
	}
	attempt, runStatus, err := h.checkTurnOwner(call, dagRun, start.GetAttemptId())
	if err != nil {
		return dagrun.ConversationHead{}, err
	}
	step, err := conversationStep(call.ctx, attempt, runStatus, stepName)
	if err != nil {
		return dagrun.ConversationHead{}, err
	}
	if call.name != dagrun.StepConversation(dagRun, step) {
		return dagrun.ConversationHead{}, status.Errorf(codes.PermissionDenied, "%s: the conversation belongs to another step", conversationDenied)
	}
	if step.Conversation != "" && dagRun != call.root {
		if err := h.checkTurnWorkspace(call, step.Conversation, runStatus); err != nil {
			return dagrun.ConversationHead{}, err
		}
	}
	stale := dagrun.StaleTurn(coordinatorAttempts{h}, call.root, dagRun)
	return call.conv.StartTurn(call.ctx, dagrun.StartTurnRequest{
		DAGRun:    dagRun,
		AttemptID: start.GetAttemptId(),
		Step:      stepName,
		Stale: func(ctx context.Context, active dagrun.ActiveTurn) (bool, error) {
			// A retry may have replaced the attempt since the check above;
			// its turn must not be displaced by the replaced attempt.
			if _, _, err := h.checkTurnOwner(call, dagRun, start.GetAttemptId()); err != nil {
				return false, err
			}
			return stale(ctx, active)
		},
	})
}

// conversationStep returns the step called name of the DAG-run of attempt
// if it holds a conversation: a node of its latest status, or, before the
// run reports its nodes, a step of the DAG of the attempt. Any other step
// is refused.
func conversationStep(ctx context.Context, attempt dagrun.Attempt, runStatus *ir.DAGRunStatus, name string) (ir.Step, error) {
	for _, node := range runStatus.Nodes {
		if node != nil && node.Step.Name == name && node.Step.HoldsConversation() {
			return node.Step, nil
		}
	}
	if len(runStatus.Nodes) == 0 {
		dag, err := attempt.ReadDAG(ctx)
		if err != nil {
			return ir.Step{}, status.Error(codes.Unavailable, err.Error())
		}
		if dag != nil {
			for _, step := range dag.Steps {
				if step.Name == name && step.HoldsConversation() {
					return step, nil
				}
			}
		}
	}
	return ir.Step{}, status.Errorf(codes.PermissionDenied, "%s: the DAG-run has no step %q that holds a conversation", conversationDenied, name)
}

// checkTurnWorkspace applies dagrun.CheckTurnWorkspace to a turn of the
// named conversation conversation in the sub DAG-run whose latest status
// is runStatus.
func (h *Handler) checkTurnWorkspace(call *conversationCall, conversation string, runStatus *ir.DAGRunStatus) error {
	_, rootStatus, err := h.rootRunStatus(call.ctx, call.root, call.root)
	if err != nil || rootStatus == nil {
		return status.Errorf(codes.Unavailable, "the status of the root DAG-run cannot be read: %v", err)
	}
	if err := dagrun.CheckTurnWorkspace(conversation, rootStatus.Labels, runStatus.Labels); err != nil {
		return status.Errorf(codes.PermissionDenied, "%s: %v", conversationDenied, err)
	}
	return nil
}

// coordinatorAttempts tells, as the coordinator can, whether an attempt of
// a DAG-run of a root DAG-run still runs.
type coordinatorAttempts struct{ h *Handler }

// AttemptAlive reports whether attemptID is the latest attempt of dagRun,
// whose status is running and, when a worker runs it, whose worker holds a
// fresh lease of the claim the status names. The server's host judges a
// run on itself, so such a run counts as running while its status says so.
func (a coordinatorAttempts) AttemptAlive(ctx context.Context, root, dagRun ir.DAGRunRef, attemptID string) (bool, error) {
	h := a.h
	_, runStatus, err := h.rootRunStatus(ctx, root, dagRun)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return false, nil
	}
	if err != nil || runStatus == nil || runStatus.AttemptID != attemptID || runStatus.Status != ir.Running {
		return false, err
	}
	workerID := runStatus.WorkerID
	if !dispatch.IsRemoteWorkerID(workerID) || h.dagRunLeaseStore == nil {
		return true, nil
	}
	claimKey := runStatus.EffectiveClaimKey()
	if claimKey == "" {
		return false, nil
	}
	lease, err := h.dagRunLeaseStore.Get(ctx, claimKey)
	if errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return lease.MatchesClaim(claimKey, workerID) && lease.IsFresh(h.clock().UTC(), h.staleLeaseThreshold), nil
}

// checkTurnOwner refuses a turn of dagRun and its attempt attemptID that
// the caller does not run, and returns the latest attempt of dagRun and
// its status. The turn belongs to the attempt of the caller's lease, or to
// a sub DAG-run under the lease's root whose latest status names the
// caller's worker, and its attempt is the one that the latest status of
// dagRun names.
func (h *Handler) checkTurnOwner(call *conversationCall, dagRun ir.DAGRunRef, attemptID string) (dagrun.Attempt, *ir.DAGRunStatus, error) {
	lease := call.lease
	own := dagRun == lease.DAGRun
	if own && attemptID != lease.AttemptID {
		return nil, nil, status.Errorf(codes.PermissionDenied, "%s: the turn belongs to another attempt of the DAG-run", conversationDenied)
	}
	if dagRun.ID == "" || !own && dagRun == call.root {
		return nil, nil, status.Errorf(codes.PermissionDenied, "%s: the caller's lease does not cover the DAG-run of the turn", conversationDenied)
	}
	attempt, runStatus, err := h.rootRunStatus(call.ctx, call.root, dagRun)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return nil, nil, status.Errorf(codes.PermissionDenied, "%s: the root DAG-run holds no status of DAG-run %s", conversationDenied, dagRun)
	}
	if err != nil {
		return nil, nil, status.Error(codes.Unavailable, err.Error())
	}
	if runStatus == nil || runStatus.Name != dagRun.Name {
		return nil, nil, status.Errorf(codes.PermissionDenied, "%s: the root DAG-run holds no status of DAG-run %s", conversationDenied, dagRun)
	}
	// Only the latest attempt runs turns, so a call of an attempt that a
	// retry replaced cannot displace the turn of its successor.
	if runStatus.AttemptID != attemptID {
		return nil, nil, status.Errorf(codes.PermissionDenied, "%s: the turn's attempt is not the latest one of its DAG-run", conversationDenied)
	}
	if !own && runStatus.WorkerID != lease.WorkerID {
		return nil, nil, status.Errorf(codes.PermissionDenied, "%s: the caller's worker does not run the DAG-run of the turn", conversationDenied)
	}
	return attempt, runStatus, nil
}

// rootRunStatus returns the latest attempt of dagRun, root itself or a sub
// DAG-run under root, and its status.
func (h *Handler) rootRunStatus(ctx context.Context, root, dagRun ir.DAGRunRef) (dagrun.Attempt, *ir.DAGRunStatus, error) {
	var (
		attempt dagrun.Attempt
		err     error
	)
	repo := h.stores(ctx).DAGRunRepository
	if dagRun == root {
		attempt, err = repo.FindAttempt(ctx, dagRun)
	} else {
		attempt, err = repo.FindSubAttempt(ctx, root, dagRun.ID)
	}
	if err != nil {
		return nil, nil, err
	}
	runStatus, err := attempt.ReadStatus(ctx)
	return attempt, runStatus, err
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
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	call, err := h.authorizedConversation(stream.Context(), first.GetCaller())
	if err != nil {
		return err
	}
	ctx, conv := call.ctx, call.conv
	if first.GetTurnId() == "" {
		return status.Error(codes.InvalidArgument, "turn_id is required")
	}
	if err := h.checkActiveTurnOwner(call, first.GetTurnId()); err != nil {
		return err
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
	head, err := h.keepTurn(call, stream, first, turn)
	if err != nil {
		return conversationRPCError(err)
	}
	wire, err := convert.ConversationHeadToProto(head)
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	return stream.SendAndClose(&coordinatorv1.KeepConversationTurnResponse{Head: wire})
}

// checkActiveTurnOwner refuses a keep or a release of turnID, while it is
// the active turn, by a caller that does not run it. A turn that is not
// active is left to the store, which refuses it or, for the last kept
// turn, answers a repeated keep with the head.
func (h *Handler) checkActiveTurnOwner(call *conversationCall, turnID string) error {
	head, err := call.conv.Head(call.ctx)
	if err != nil {
		return conversationRPCError(err)
	}
	if head.Active == nil || head.Active.ID != turnID {
		return nil
	}
	_, _, err = h.checkTurnOwner(call, head.Active.DAGRun, head.Active.AttemptID)
	return err
}

// keepTurn keeps the turn whose record is turn and whose files the chunks
// of stream after first hold. While the upload runs, it checks the caller's
// lease again at each interval and ends the upload, keeping nothing, once
// the lease is no longer fresh. The lease is checked once more when the
// upload ends, before the store moves the head. It returns once the store
// is done with the turn.
func (h *Handler) keepTurn(call *conversationCall, stream coordinatorv1.CoordinatorService_KeepConversationTurnServer,
	first *coordinatorv1.KeepConversationTurnChunk, turn dagrun.ConversationTurn) (dagrun.ConversationHead, error) {
	ctx, cancel := context.WithCancel(call.ctx)
	defer cancel()
	recheck := func() error {
		_, err := h.dispatchLease(call.ctx, call.id, conversationDenied)
		return err
	}
	uploaded := make(chan struct{})
	files := &keptFiles{ctx: ctx, count: len(first.GetFiles()), atEnd: func() error {
		if err := recheck(); err != nil {
			return err
		}
		close(uploaded)
		return nil
	}}
	if files.count == 0 {
		files.ended = true
		if err := files.atEnd(); err != nil {
			return dagrun.ConversationHead{}, err
		}
	} else {
		files.chunks = receiveChunks(ctx, stream)
	}
	updates := make([]dagrun.ConversationFileUpdate, len(first.GetFiles()))
	for i, file := range first.GetFiles() {
		updates[i] = dagrun.ConversationFileUpdate{Name: file.GetName(), Append: file.GetAppend(), Data: files.reader(i)}
	}
	type kept struct {
		head dagrun.ConversationHead
		err  error
	}
	done := make(chan kept, 1)
	go func() {
		head, err := call.conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: first.GetTurnId(), Files: updates, Turn: turn})
		done <- kept{head, err}
	}()
	interval := h.relayRecheckInterval
	if interval <= 0 {
		interval = defaultRelayRecheckInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	ticks := ticker.C
	for {
		select {
		case result := <-done:
			return result.head, result.err
		case <-uploaded:
			// The lease held when the upload ended; the store commits now.
			ticks, uploaded = nil, nil
		case <-ticks:
			if err := recheck(); err != nil {
				// The cancel ends the read that the store waits on, so it
				// keeps nothing. A store that read every file under the
				// fresh lease may have kept the turn; its answer tells.
				cancel()
				if result := <-done; result.err == nil {
					return result.head, nil
				}
				return dagrun.ConversationHead{}, err
			}
		}
	}
}

// keptFiles reads the bytes of the files of a kept turn from the chunks of
// its stream: each chunk belongs to the file at its index, and the files
// come in order. A read ends with ctx.
type keptFiles struct {
	ctx    context.Context
	chunks <-chan receivedChunk
	count  int
	// atEnd runs when the stream ends, before the last file ends.
	atEnd func() error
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
		var received receivedChunk
		select {
		case received = <-k.chunks:
		case <-k.ctx.Done():
			return 0, k.ctx.Err()
		}
		chunk, err := received.chunk, received.err
		if errors.Is(err, io.EOF) {
			k.ended = true
			if err := k.atEnd(); err != nil {
				return 0, err
			}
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

// receivedChunk is a chunk of the stream of a kept turn, or the error that
// ended the stream.
type receivedChunk struct {
	chunk *coordinatorv1.KeepConversationTurnChunk
	err   error
}

// receiveChunks receives the chunks of stream until the stream ends or ctx
// is done. A read waits on the channel rather than on the stream, so that
// ctx ends it.
func receiveChunks(ctx context.Context, stream coordinatorv1.CoordinatorService_KeepConversationTurnServer) <-chan receivedChunk {
	chunks := make(chan receivedChunk)
	go func() {
		for {
			chunk, err := stream.Recv()
			select {
			case chunks <- receivedChunk{chunk, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return chunks
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// conversationCall is a call on a conversation of the root DAG-run of the
// caller's lease.
type conversationCall struct {
	// ctx is the call's context in the namespace of the lease.
	ctx   context.Context
	id    relayIdentity
	lease *dispatch.DAGRunLease
	root  ir.DAGRunRef
	name  string
	conv  dagrun.Conversation
}

// authorizedConversation runs the identity checks of the model relay that
// prove the dispatch of the caller's attempt and its fresh lease, and opens
// the conversation that caller names in the root DAG-run of the lease.
func (h *Handler) authorizedConversation(ctx context.Context, caller *coordinatorv1.ConversationCaller) (*conversationCall, error) {
	if caller.GetConversation() == "" {
		return nil, status.Error(codes.InvalidArgument, "conversation is required")
	}
	id := relayIdentity{
		workerID: caller.GetWorkerId(), attemptKey: caller.GetAttemptKey(), attemptID: caller.GetAttemptId(), claimToken: caller.GetClaimToken(),
	}
	lease, err := h.dispatchLease(ctx, id, conversationDenied)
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
	root := leaseRoot(lease)
	conv, err := repo.Conversations().Open(ctx, root, caller.GetConversation())
	if err != nil {
		return nil, conversationRPCError(err)
	}
	return &conversationCall{ctx: ctx, id: id, lease: lease, root: root, name: caller.GetConversation(), conv: conv}, nil
}

// authorizeChatMessages refuses a read of the messages of a DAG-run unless its
// caller may read the conversations of the DAG-run's root: it proves the
// dispatch of an attempt of that root and holds the attempt's fresh lease.
func (h *Handler) authorizeChatMessages(ctx context.Context, req *coordinatorv1.GetDAGRunStatusRequest) error {
	caller := req.GetCaller()
	lease, err := h.dispatchLease(ctx, relayIdentity{
		workerID: caller.GetWorkerId(), attemptKey: caller.GetAttemptKey(), attemptID: caller.GetAttemptId(), claimToken: caller.GetClaimToken(),
	}, conversationDenied)
	if err != nil {
		return err
	}
	if err := h.checkLeaseNamespace(ctx, lease); err != nil {
		return err
	}
	root := ir.NewDAGRunRef(req.GetRootDagRunName(), req.GetRootDagRunId())
	if root.Zero() {
		root = ir.NewDAGRunRef(req.GetDagName(), req.GetDagRunId())
	}
	if root != leaseRoot(lease) {
		return status.Errorf(codes.PermissionDenied, "%s: the DAG-run belongs to another root DAG-run", conversationDenied)
	}
	return nil
}

// leaseRoot returns the root DAG-run of the attempt of lease.
func leaseRoot(lease *dispatch.DAGRunLease) ir.DAGRunRef {
	if lease.Root.Zero() {
		return lease.DAGRun
	}
	return lease.Root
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
