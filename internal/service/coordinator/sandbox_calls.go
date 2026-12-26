// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// SandboxCallWait is how long a call of the server to the sandboxes of a
// worker waits for the worker to take it. A healthy worker sends a
// heartbeat each second.
const SandboxCallWait = 5 * time.Second

// sandboxCallGrace is how much longer than SandboxCallWait the server waits
// for a coordinator to tell whether the worker took a call there, so that a
// coordinator that does not answer holds no call long.
const sandboxCallGrace = 2 * time.Second

// sandboxCalls holds the calls of the server to the named sandboxes of
// workers until each worker takes its call, which the coordinator then
// relays both ways (Spec 117, "Workers"):
//
//	server ──CallSandbox──▶ waiting call ◀──AnswerSandbox── worker
//	                             │                            ▲
//	                             └── ticket ──▶ Heartbeat ────┘
//
// Nothing waits, and no heartbeat carries a ticket, while the server makes
// no call.
type sandboxCalls struct {
	mu sync.Mutex
	// waiting holds the calls by worker ID and then call ID.
	waiting map[string]map[string]waitingSandboxCall
}

// waitingSandboxCall is a call that waits for its worker.
type waitingSandboxCall struct {
	// hostID is the host that the worker must report. Its ID does not name
	// the worker alone, since workers of two hosts can have the same.
	hostID string
	// taken gets the answer of the worker that takes the call.
	taken chan *sandboxAnswer
}

// sandboxAnswer joins the stream of a call of the server to the stream of
// the worker that took it. Each stream sends only in the goroutine of its
// handler, and receives in one other goroutine, which hands each message
// over an unbuffered channel. So one message at most is between the two
// streams, and a side that reads slowly slows the other through the flow
// control of gRPC.
type sandboxAnswer struct {
	join     *coordinatorv1.SandboxReply
	toWorker chan *coordinatorv1.SandboxRequest
	toServer chan *coordinatorv1.SandboxReply
	// ended closes once the call ended, after serverErr and workerErr took
	// what the handler of each side returns.
	ended                chan struct{}
	once                 sync.Once
	serverErr, workerErr error
}

// errServerEnded is what the worker gets when the server ended a call.
var errServerEnded = status.Error(codes.Canceled, "the server ended the call")

func newSandboxCalls() *sandboxCalls {
	return &sandboxCalls{waiting: map[string]map[string]waitingSandboxCall{}}
}

// tickets returns the IDs of the calls that wait for the worker workerID of
// the host hostID.
func (c *sandboxCalls) tickets(workerID, hostID string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := make([]string, 0, len(c.waiting[workerID]))
	for id, call := range c.waiting[workerID] {
		if call.hostID == hostID {
			ids = append(ids, id)
		}
	}
	return ids
}

// await holds call until its worker takes it, ctx ends, or wait passed, and
// returns the answer of the worker.
func (c *sandboxCalls) await(ctx context.Context, call *coordinatorv1.SandboxCall, wait time.Duration) (*sandboxAnswer, error) {
	workerID, callID := call.GetWorkerId(), call.GetId()
	taken := make(chan *sandboxAnswer, 1)
	c.mu.Lock()
	calls := c.waiting[workerID]
	if calls == nil {
		calls = map[string]waitingSandboxCall{}
		c.waiting[workerID] = calls
	}
	if _, ok := calls[callID]; ok {
		c.mu.Unlock()
		return nil, status.Errorf(codes.AlreadyExists, "the call %s waits for the worker %s already", callID, workerID)
	}
	calls[callID] = waitingSandboxCall{hostID: call.GetHostId(), taken: taken}
	c.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	var err error
	select {
	case answer := <-taken:
		return answer, nil
	case <-timer.C:
		err = status.Errorf(codes.DeadlineExceeded, "the worker %s did not take the call within %s", workerID, wait)
	case <-ctx.Done():
		err = status.FromContextError(ctx.Err()).Err()
	}
	if c.remove(workerID, callID) != nil {
		return nil, err
	}
	// The worker took the call at the same moment; the call ends for it too.
	answer := <-taken
	answer.end(err, errServerEnded)
	return nil, err
}

// take gives answer to the waiting call callID of workerID, and reports
// whether the call waited.
func (c *sandboxCalls) take(workerID, callID string, answer *sandboxAnswer) bool {
	taken := c.remove(workerID, callID)
	if taken == nil {
		return false
	}
	taken <- answer
	return true
}

// remove removes the waiting call, and returns its channel taken, or nil when
// it waits no more.
func (c *sandboxCalls) remove(workerID, callID string) chan *sandboxAnswer {
	c.mu.Lock()
	defer c.mu.Unlock()
	calls := c.waiting[workerID]
	call, ok := calls[callID]
	if !ok {
		return nil
	}
	delete(calls, callID)
	if len(calls) == 0 {
		delete(c.waiting, workerID)
	}
	return call.taken
}

// end ends the call once, with what the handler of the server and that of
// the worker return.
func (a *sandboxAnswer) end(serverErr, workerErr error) {
	a.once.Do(func() {
		a.serverErr, a.workerErr = serverErr, workerErr
		close(a.ended)
	})
}

// serverEnded ends the call for the end of the stream of the server, which
// ends the part of the worker.
func (a *sandboxAnswer) serverEnded(err error) {
	if errors.Is(err, io.EOF) {
		err = nil
	}
	a.end(err, errServerEnded)
}

// workerEnded ends the call for the end of the stream of the worker. After
// its last reply, the worker closes its side, which ends the call for the
// server too; a worker that left before it fails the call.
func (a *sandboxAnswer) workerEnded(workerID string, err error) {
	if errors.Is(err, io.EOF) {
		a.end(nil, nil)
		return
	}
	a.end(status.Errorf(codes.Unavailable, "the worker %s left the call: %s", workerID, status.Convert(err).Message()), err)
}

// forward passes what recv receives to to, until recv fails or the call
// ends, and returns the failure of recv.
func forward[T any](recv func() (T, error), to chan<- T, ended <-chan struct{}) error {
	for {
		m, err := recv()
		if err != nil {
			return err
		}
		select {
		case to <- m:
		case <-ended:
			return nil
		}
	}
}

// sandboxTickets is what the answer of a heartbeat asks of the worker: the
// calls that wait for it on the sandbox host that it reports, if any.
func (h *Handler) sandboxTickets(req *coordinatorv1.HeartbeatRequest) []*coordinatorv1.SandboxTicket {
	if req.SandboxHost == nil {
		return nil
	}
	ids := h.sandboxCalls.tickets(req.WorkerId, req.SandboxHost.GetId())
	tickets := make([]*coordinatorv1.SandboxTicket, 0, len(ids))
	for _, id := range ids {
		tickets = append(tickets, &coordinatorv1.SandboxTicket{
			CallId:               id,
			OwnerCoordinatorId:   h.owner.ID,
			OwnerCoordinatorHost: h.owner.Host,
			OwnerCoordinatorPort: int32(h.owner.Port), //nolint:gosec // Configured network ports fit in int32.
		})
	}
	return tickets
}

// CallSandbox holds the call of the server until its worker takes it, and
// then relays the call between the server and the worker.
func (h *Handler) CallSandbox(stream coordinatorv1.CoordinatorService_CallSandboxServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	call := first.GetCall()
	if call.GetId() == "" || call.GetWorkerId() == "" || call.GetHostId() == "" {
		return status.Error(codes.InvalidArgument, "a sandbox call begins with the call, which names itself, its worker, and the host of the worker")
	}
	answer, err := h.sandboxCalls.await(stream.Context(), call, h.sandboxCallWait)
	if err != nil {
		return err
	}
	defer answer.serverEnded(errServerEnded)
	if err := stream.Send(answer.join); err != nil {
		return err
	}
	go func() { answer.serverEnded(forward(stream.Recv, answer.toWorker, answer.ended)) }()
	for {
		select {
		case reply := <-answer.toServer:
			if err := stream.Send(reply); err != nil {
				answer.serverEnded(err)
				return err
			}
		case <-answer.ended:
			return answer.serverErr
		}
	}
}

// AnswerSandbox joins the stream of the worker to the call that it takes,
// until the call ends.
func (h *Handler) AnswerSandbox(stream coordinatorv1.CoordinatorService_AnswerSandboxServer) error {
	ctx := stream.Context()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	join := first.GetJoin()
	workerID := join.GetWorkerId()
	if workerID == "" || join.GetCallId() == "" {
		return status.Error(codes.InvalidArgument, "a sandbox answer begins with the join, which names the worker and the call")
	}
	// The latest heartbeat of the worker that the join names must have come
	// with the certificate of the caller. A certificate binds no worker ID
	// (Spec 116): a worker that sends heartbeats under the ID of another
	// answers its calls too.
	h.mu.Lock()
	known := h.heartbeats[workerID]
	h.mu.Unlock()
	if known == nil || known.certificateID != h.callerCertificateID(ctx) {
		return status.Error(codes.PermissionDenied, "the call is not for the worker that answers it")
	}
	answer := &sandboxAnswer{
		join:     first,
		toWorker: make(chan *coordinatorv1.SandboxRequest),
		toServer: make(chan *coordinatorv1.SandboxReply),
		ended:    make(chan struct{}),
	}
	if !h.sandboxCalls.take(workerID, join.GetCallId(), answer) {
		return status.Errorf(codes.NotFound, "no call %s waits for the worker %s", join.GetCallId(), workerID)
	}
	go func() { answer.workerEnded(workerID, forward(stream.Recv, answer.toServer, answer.ended)) }()
	for {
		select {
		case request := <-answer.toWorker:
			if err := stream.Send(request); err != nil {
				answer.workerEnded(workerID, err)
				return err
			}
		case <-answer.ended:
			return answer.workerErr
		}
	}
}

// ErrSandboxCallNotTaken is the error of a call of the server to the
// sandboxes of a worker that the worker did not take in time.
var ErrSandboxCallNotTaken = errors.New("no answer from the worker")

// CallSandbox makes call to the worker that it names through every
// coordinator, since the worker takes it in the answer of a heartbeat to
// any of them, and returns the stream once the worker took it, after its
// join. The worker then waits for the action, so that it does nothing for
// a call that failed. The call ends with ctx. It fails with an error that
// wraps ErrSandboxCallNotTaken when the worker took it nowhere in time.
func (cli *clientImpl) CallSandbox(ctx context.Context, call *coordinatorv1.SandboxCall) (coordinatorv1.CoordinatorService_CallSandboxClient, error) {
	members, err := cli.getCoordinatorMembers(ctx)
	if err != nil {
		return nil, err
	}
	type attempt struct {
		stream coordinatorv1.CoordinatorService_CallSandboxClient
		member int
		err    error
	}
	// Buffered, so that no attempt waits on its send after a return.
	attempts := make(chan attempt, len(members))
	cancels := make([]context.CancelFunc, len(members))
	for i, member := range members {
		memberCtx, cancel := context.WithCancel(ctx)
		cancels[i] = cancel
		go func() {
			stream, err := cli.callSandboxAt(memberCtx, member, call)
			attempts <- attempt{stream: stream, member: i, err: err}
		}()
	}
	cancelBut := func(kept int) {
		for i, cancel := range cancels {
			if i != kept {
				cancel()
			}
		}
	}
	guard := time.NewTimer(SandboxCallWait + sandboxCallGrace)
	defer guard.Stop()
	var failure error
	notTaken := false
	older := 0
	for range members {
		var a attempt
		select {
		case a = <-attempts:
		case <-guard.C:
			cancelBut(-1)
			return nil, notTakenError(call)
		case <-ctx.Done():
			cancelBut(-1)
			return nil, ctx.Err()
		}
		switch code := status.Code(a.err); {
		case a.err == nil:
			// The other coordinators hold the call no more.
			cancelBut(a.member)
			return a.stream, nil
		case code == codes.DeadlineExceeded && ctx.Err() == nil:
			notTaken = true
		case code == codes.Unimplemented:
			older++
		default:
			failure = moreTelling(failure, a.err)
		}
	}
	cancelBut(-1)
	switch {
	case notTaken:
		return nil, notTakenError(call)
	case older == len(members):
		return nil, errors.New("the coordinators are of a release that cannot reach the sandboxes of workers; upgrade them")
	}
	return nil, failure
}

// notTakenError returns the error of call when its worker took it nowhere
// in time.
func notTakenError(call *coordinatorv1.SandboxCall) error {
	return fmt.Errorf("%w %s within %s", ErrSandboxCallNotTaken, call.WorkerId, SandboxCallWait)
}

// callSandboxAt makes call through the coordinator member, and returns once
// the worker took it there.
func (cli *clientImpl) callSandboxAt(ctx context.Context, member serviceregistry.HostInfo, call *coordinatorv1.SandboxCall) (coordinatorv1.CoordinatorService_CallSandboxClient, error) {
	c, err := cli.getOrCreateDiscoveredClient(member)
	if err != nil {
		return nil, err
	}
	stream, err := c.client.CallSandbox(ctx)
	if err != nil {
		return nil, err
	}
	// A failed send tells nothing; the receive that follows tells why the
	// stream ended.
	_ = stream.Send(&coordinatorv1.SandboxRequest{Kind: &coordinatorv1.SandboxRequest_Call{Call: call}})
	reply, err := stream.Recv()
	if err != nil {
		return nil, err
	}
	if reply.GetJoin() == nil {
		return nil, fmt.Errorf("the coordinator at %s passed on a reply before the worker took the call", coordinatorAddress(member))
	}
	return stream, nil
}

// AnswerSandboxTo opens the stream of the worker to the coordinator that
// holds the call of ticket.
func (cli *clientImpl) AnswerSandboxTo(ctx context.Context, ticket *coordinatorv1.SandboxTicket) (coordinatorv1.CoordinatorService_AnswerSandboxClient, error) {
	owner := serviceregistry.HostInfo{
		ID: ticket.OwnerCoordinatorId, Host: ticket.OwnerCoordinatorHost, Port: int(ticket.OwnerCoordinatorPort),
	}
	var stream coordinatorv1.CoordinatorService_AnswerSandboxClient
	err := cli.callOwner(ctx, owner, true, func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var callErr error
		stream, callErr = client.client.AnswerSandbox(ctx)
		return callErr
	})
	return stream, err
}
