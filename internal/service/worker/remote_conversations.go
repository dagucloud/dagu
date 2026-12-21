// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// conversationChunkBytes is the largest part of a file in one message.
const conversationChunkBytes = 64 << 10

// errTurnsOnWorker refuses a read of the kept turns, which the server's host
// serves and no turn on a worker needs.
var errTurnsOnWorker = errors.New("the turns of a conversation are not read on a worker")

// remoteConversations keeps the conversations of the chat steps of one
// attempt on a worker through the coordinator (RFC 040 "Turns"), which
// applies each call to the store of the root DAG-run. Every run in the
// attempt's process, the attempt's own and its child DAG-runs, belongs to
// that root DAG-run, so each reaches the root's conversations alone. The
// worker keeps no file of a conversation.
type remoteConversations struct {
	client coordinator.ConversationClient
	owner  serviceregistry.HostInfo
	run    coordinator.WorkerAttempt
	// claimToken is the claim token of the run's task, which proves to the
	// coordinator that the attempt was dispatched to this worker.
	claimToken string
	root       ir.DAGRunRef
}

var _ dagrun.ConversationStore = (*remoteConversations)(nil)

// newRemoteConversations returns the conversations of the attempt run of
// the root DAG-run root, or nil when the coordinator client cannot reach
// them.
func newRemoteConversations(client coordinator.Client, owner serviceregistry.HostInfo, run coordinator.WorkerAttempt, claimToken string, root ir.DAGRunRef) dagrun.ConversationStore {
	conversationClient, ok := client.(coordinator.ConversationClient)
	if !ok {
		return nil
	}
	return &remoteConversations{client: conversationClient, owner: owner, run: run, claimToken: claimToken, root: root}
}

func (r *remoteConversations) Open(_ context.Context, root ir.DAGRunRef, name string) (dagrun.Conversation, error) {
	if root != r.root {
		return nil, fmt.Errorf("the attempt on this worker reaches the conversations of DAG-run %s alone, not of %s", r.root, root)
	}
	return r.open(name)
}

// Of returns the conversations of the root DAG-run of the attempt, which
// every attempt in its process shares.
func (r *remoteConversations) Of(string) (dagrun.RunConversations, error) {
	return runConversationsFunc(func(_ context.Context, name string) (dagrun.Conversation, error) {
		return r.open(name)
	}), nil
}

func (r *remoteConversations) open(name string) (dagrun.Conversation, error) {
	if name == "" {
		return nil, errors.New("a conversation needs a name")
	}
	return &remoteConversation{store: r, name: name}, nil
}

type runConversationsFunc func(context.Context, string) (dagrun.Conversation, error)

func (f runConversationsFunc) Open(ctx context.Context, name string) (dagrun.Conversation, error) {
	return f(ctx, name)
}

// remoteConversation is the conversation called name of the root DAG-run
// of the attempt.
type remoteConversation struct {
	store *remoteConversations
	name  string
}

func (c *remoteConversation) caller() *coordinatorv1.ConversationCaller {
	run := c.store.run
	return &coordinatorv1.ConversationCaller{
		WorkerId: run.WorkerID, AttemptKey: run.AttemptKey, AttemptId: run.AttemptID,
		ClaimToken: c.store.claimToken, Conversation: c.name,
	}
}

func (c *remoteConversation) Head(ctx context.Context) (dagrun.ConversationHead, error) {
	return c.fetchHead(ctx, nil)
}

// StartTurn starts the turn on the coordinator, which decides whether an
// active turn is stale by the rule of the server's host; req.Stale is not
// asked.
func (c *remoteConversation) StartTurn(ctx context.Context, req dagrun.StartTurnRequest) (dagrun.ConversationHead, error) {
	return c.fetchHead(ctx, &coordinatorv1.ConversationTurnStart{
		DagRunName: req.DAGRun.Name, DagRunId: req.DAGRun.ID, AttemptId: req.AttemptID, Step: req.Step,
	})
}

// fetchHead fetches the head, after it starts a turn when start is set.
func (c *remoteConversation) fetchHead(ctx context.Context, start *coordinatorv1.ConversationTurnStart) (dagrun.ConversationHead, error) {
	// The head is the only message read, so the cancel ends the stream.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.store.client.FetchConversation(ctx, c.store.owner, &coordinatorv1.FetchConversationRequest{Caller: c.caller(), Start: start})
	if err != nil {
		return dagrun.ConversationHead{}, conversationClientError(err)
	}
	chunk, err := stream.Recv()
	if err != nil {
		return dagrun.ConversationHead{}, conversationClientError(err)
	}
	if chunk.GetHead() == nil {
		return dagrun.ConversationHead{}, errors.New("the coordinator sent no head of the conversation")
	}
	return convert.ProtoToConversationHead(chunk.GetHead()), nil
}

// ReadFiles streams each file of the head to fn as the coordinator sends
// it, one chunk at a time, and checks each file against the head that the
// coordinator sends after the files.
func (c *remoteConversation) ReadFiles(ctx context.Context, fn func(dagrun.ConversationFile, io.Reader) error) (dagrun.ConversationHead, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.store.client.FetchConversation(ctx, c.store.owner, &coordinatorv1.FetchConversationRequest{Caller: c.caller(), Files: true})
	if err != nil {
		return dagrun.ConversationHead{}, conversationClientError(err)
	}
	var files []dagrun.ConversationFile
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return dagrun.ConversationHead{}, errors.New("the coordinator sent no head of the conversation")
		}
		if err != nil {
			return dagrun.ConversationHead{}, conversationClientError(err)
		}
		if wire := chunk.GetHead(); wire != nil {
			head := convert.ProtoToConversationHead(wire)
			if !slices.Equal(files, head.Files) {
				return dagrun.ConversationHead{}, errors.New("the coordinator sent other files than those of the head of the conversation")
			}
			return head, nil
		}
		info := chunk.GetFile()
		if info == nil || info.GetSize() < 0 {
			return dagrun.ConversationHead{}, errors.New("the coordinator sent bytes of no file of the conversation")
		}
		file := dagrun.ConversationFile{Name: info.GetName(), Size: info.GetSize(), SHA256: info.GetSha256()}
		r := &streamedFile{stream: stream, left: file.Size, data: chunk.GetData(), hash: sha256.New()}
		if err := fn(file, r); err != nil {
			return dagrun.ConversationHead{}, err
		}
		// What fn did not read is read and checked all the same.
		if _, err := io.Copy(io.Discard, r); err != nil {
			return dagrun.ConversationHead{}, err
		}
		if hex.EncodeToString(r.hash.Sum(nil)) != file.SHA256 {
			return dagrun.ConversationHead{}, fmt.Errorf("the file %q of the conversation changed on its way from the coordinator", file.Name)
		}
		files = append(files, file)
	}
}

// streamedFile reads the bytes of one file from the chunks of a stream: those
// of the chunk that started it, then those of the chunks that follow, until
// the file has its size.
type streamedFile struct {
	stream coordinatorv1.CoordinatorService_FetchConversationClient
	left   int64
	data   []byte
	hash   hash.Hash
}

func (f *streamedFile) Read(p []byte) (int, error) {
	for len(f.data) == 0 && f.left > 0 {
		chunk, err := f.stream.Recv()
		if errors.Is(err, io.EOF) {
			return 0, io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, conversationClientError(err)
		}
		if chunk.GetFile() != nil || chunk.GetHead() != nil {
			return 0, errors.New("a file of the conversation ended before its size")
		}
		f.data = chunk.GetData()
	}
	if int64(len(f.data)) > f.left {
		return 0, errors.New("a file of the conversation is longer than its size")
	}
	if f.left == 0 {
		return 0, io.EOF
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	f.left -= int64(n)
	f.hash.Write(p[:n])
	return n, nil
}

// KeepTurn sends the turn's record and then the bytes of its files, in
// chunks, as Data reads them. When the call fails, a head that names the
// turn as the last kept one tells that the coordinator kept it and only
// its answer was lost.
func (c *remoteConversation) KeepTurn(ctx context.Context, req dagrun.KeepTurnRequest) (dagrun.ConversationHead, error) {
	record, err := json.Marshal(req.Turn)
	if err != nil {
		return dagrun.ConversationHead{}, err
	}
	first := &coordinatorv1.KeepConversationTurnChunk{Caller: c.caller(), TurnId: req.TurnID, Turn: record}
	for _, file := range req.Files {
		first.Files = append(first.Files, &coordinatorv1.ConversationFileUpdate{Name: file.Name, Append: file.Append})
	}
	resp, err := c.keep(ctx, first, req.Files)
	if err != nil {
		if head, headErr := c.fetchHead(ctx, nil); headErr == nil && head.LastTurnID == req.TurnID {
			return head, nil
		}
		return dagrun.ConversationHead{}, err
	}
	return convert.ProtoToConversationHead(resp.GetHead()), nil
}

func (c *remoteConversation) ReleaseTurn(ctx context.Context, turnID string) error {
	_, err := c.keep(ctx, &coordinatorv1.KeepConversationTurnChunk{Caller: c.caller(), TurnId: turnID, Release: true}, nil)
	return err
}

func (c *remoteConversation) Turns(context.Context) ([]dagrun.ConversationTurn, error) {
	return nil, errTurnsOnWorker
}

// keep sends first and the bytes of files on a stream of a kept turn. A
// file that fails to read cancels the stream, so the coordinator keeps
// nothing.
func (c *remoteConversation) keep(ctx context.Context, first *coordinatorv1.KeepConversationTurnChunk, files []dagrun.ConversationFileUpdate) (*coordinatorv1.KeepConversationTurnResponse, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.store.client.KeepConversationTurn(ctx, c.store.owner)
	if err != nil {
		return nil, conversationClientError(err)
	}
	send := func(chunk *coordinatorv1.KeepConversationTurnChunk) error {
		err := stream.Send(chunk)
		if errors.Is(err, io.EOF) {
			// The coordinator ended the stream; its answer tells why.
			_, err = stream.CloseAndRecv()
		}
		return err
	}
	err = send(first)
	for i := 0; err == nil && i < len(files); i++ {
		err = sendFile(files[i].Data, func(data []byte) error {
			return send(&coordinatorv1.KeepConversationTurnChunk{File: int32(i), Data: data}) //nolint:gosec // A turn keeps far fewer files.
		})
	}
	if err != nil {
		return nil, conversationClientError(err)
	}
	resp, err := stream.CloseAndRecv()
	if err != nil {
		return nil, conversationClientError(err)
	}
	return resp, nil
}

// sendFile sends the bytes that data reads in chunks with send.
func sendFile(data io.Reader, send func([]byte) error) error {
	for {
		buf := make([]byte, conversationChunkBytes)
		n, err := io.ReadFull(data, buf)
		if n > 0 {
			if sendErr := send(buf[:n]); sendErr != nil {
				return sendErr
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// conversationClientError maps a status of the coordinator back to the
// error of the conversation store that it carries.
func conversationClientError(err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	for code, sentinel := range map[codes.Code]error{
		codes.Aborted:            dagrun.ErrConversationBusy,
		codes.FailedPrecondition: dagrun.ErrTurnNotActive,
		codes.ResourceExhausted:  dagrun.ErrConversationTooLarge,
	} {
		if st.Code() == code && strings.Contains(st.Message(), sentinel.Error()) {
			return fmt.Errorf("%w (from the coordinator: %s)", sentinel, st.Message())
		}
	}
	return fmt.Errorf("conversation: %w", err)
}
