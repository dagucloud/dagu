// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Spec 094, "The RPC" and "Identity Checks". The coordinator is the model
// gateway of a step on a worker. It checks the caller, the lease of the
// attempt, and the step's connection before it passes the request to the
// gateway. No message carries a key.

const (
	// defaultRelayRecheckInterval is how often an open stream checks its
	// lease again.
	defaultRelayRecheckInterval = 10 * time.Second
	// relayFinalSendTimeout bounds the last message of a stream, which a
	// client that does not read can block.
	relayFinalSendTimeout = 5 * time.Second
	// relayBodyBuffer is the number of body chunks that the stream holds. The
	// flow control of gRPC slows the client when the buffer is full.
	relayBodyBuffer = 4
	// relayTransientChecks is the number of checks in a row that an open
	// stream lets fail with an error of the storage before it ends. A denial
	// ends it at once.
	relayTransientChecks = 3
	// relayChunkBytes is the largest chunk of a body in one message.
	relayChunkBytes = 64 << 10
	// relayMaxMessageBytes is the largest message that either side accepts.
	relayMaxMessageBytes = 1 << 20
	// defaultRelayOpenTimeout is how long a new stream may take to send its
	// open message.
	defaultRelayOpenTimeout = 10 * time.Second
)

const relayDenied = "model relay access denied"

// relayIdentity is what a call of the relay names.
type relayIdentity struct {
	workerID   string
	attemptKey string
	attemptID  string
	claimToken string
	dagName    string
	stepName   string
}

// relayAuth is the result of the identity checks of one call.
type relayAuth struct {
	subject  aigateway.Subject
	conn     *connection.Connection
	protocol connection.Protocol
	// attempt and dag are what the open stream checks again.
	attempt dagrun.Attempt
	dag     *ir.DAG
}

// relayRefusal is a refusal of the checks 4 to 7, which the stream sends as
// a RelayError. It names the run that the checks 1 to 3 identified, and the
// project of the connection once the check 6 has resolved it.
type relayRefusal struct {
	runID   string
	project string
	failure *aigateway.Failure
}

func (e *relayRefusal) Error() string { return e.failure.Error() }

// authorizeRelay runs the identity checks of Spec 094 in their order. A
// refusal of the checks 1 to 3 is a gRPC error with PermissionDenied; a
// refusal of the checks 4 to 7 is a *relayRefusal. The gateway runs the
// check 8 when it reads the key.
func (h *Handler) authorizeRelay(ctx context.Context, id relayIdentity, connName, protocol string) (*relayAuth, error) {
	if id.stepName == "" || connName == "" {
		return nil, status.Error(codes.InvalidArgument, "step_name and connection are required")
	}
	lease, err := h.relayLease(ctx, id, relayDenied, "model connections")
	if err != nil {
		return nil, err
	}
	var project string
	refuse := func(reason aigateway.Reason, format string, args ...any) error {
		return &relayRefusal{runID: lease.DAGRun.ID, project: project, failure: aigateway.Fail(reason, format, args...)}
	}
	attempt, err := h.authorizedAttempt(ctx, lease, relayDenied)
	if err != nil {
		return nil, err
	}
	runStatus, err := relayAttemptStatus(ctx, attempt, relayDenied)
	if err != nil {
		return nil, err
	}

	// 4. The DAG of the attempt, or a child DAG that it names as written,
	// and a step of that DAG.
	dag, err := h.authorizedDAG(ctx, attempt, id.dagName, relayDenied)
	if status.Code(err) == codes.PermissionDenied {
		return nil, refuse(aigateway.ReasonConnectionForbidden,
			"DAG %q is not the DAG of the attempt or a child DAG that it names as written", id.dagName)
	}
	if err != nil {
		return nil, err
	}
	// 3, for the step: it has no final status. The check reads the DAG, which
	// tells an action that an agent may run again.
	if err := relayStepLive(dag, runStatus, id.stepName, relayDenied); err != nil {
		return nil, err
	}
	// 5. The step names the connection. Its name comes from the DAG that the
	// coordinator holds, never from the request.
	found, steps := spec.ModelConnectionStep(dag, id.stepName, connName)
	if !found {
		return nil, refuse(aigateway.ReasonConnectionForbidden, "the DAG %q has no step %q", dag.Name, id.stepName)
	}
	if len(steps) == 0 {
		return nil, refuse(aigateway.ReasonConnectionForbidden, "the step %q does not name the connection %q", id.stepName, connName)
	}

	// 6. The connection resolves in the run's project and is a model
	// connection.
	owner, ok := h.connectionOwner(ctx, dag)
	if !ok {
		return nil, refuse(aigateway.ReasonConnectionUnknown, "connection %q: the DAG's workspace labels name no single valid workspace", connName)
	}
	conn, err := h.connectionStore.Get(ctx, connection.Key{Workspace: owner, Name: connName})
	switch {
	case errors.Is(err, connection.ErrNotFound):
		return nil, refuse(aigateway.ReasonConnectionUnknown, "connection %q does not resolve in the run's project", connName)
	case err != nil:
		return nil, refuse(aigateway.ReasonConnectionUnavailable, "connection %q cannot be read", connName)
	case !conn.Provider.HoldsModelKey():
		project = conn.Workspace
		return nil, refuse(aigateway.ReasonConnectionUnknown, "connection %q is not a model connection", connName)
	}
	project = conn.Workspace

	// The coordinator dials the provider, so a base URL that is local to its
	// host is refused here too, whatever the worker checked before.
	if !h.relayLocalURLs {
		if err := conn.AdmitOnWorker(); err != nil {
			return nil, refuse(aigateway.ReasonConnectionForbidden, "%s", err.Error())
		}
	}

	// 7. The protocol is the one that the step chose for the connection, by
	// one of its consumers. Each step of that name chose it, as the request
	// cannot tell which one sent it.
	chosen := connection.Protocol(protocol)
	stepChose := func(consumers []string) bool {
		return slices.ContainsFunc(consumers, func(consumer string) bool { return choosesProtocol(conn, consumer, chosen) })
	}
	if slices.ContainsFunc(steps, func(consumers []string) bool { return !stepChose(consumers) }) {
		return nil, refuse(aigateway.ReasonProtocolMismatch, "the step %q does not use connection %q in %s", id.stepName, connName, protocol)
	}
	return &relayAuth{
		subject: aigateway.Subject{
			RunID: lease.DAGRun.ID, DAGName: dag.Name, StepName: id.stepName,
			WorkerID: id.workerID, AttemptKey: id.attemptKey,
		},
		conn:     conn,
		protocol: chosen,
		attempt:  attempt,
		dag:      dag,
	}, nil
}

// choosesProtocol reports whether consumer chooses protocol on the model
// connection conn. An attempt whose provider is a reference, the consumer
// "", takes any protocol that conn serves: its worker checks the protocol
// of its CLI once the reference resolves (Spec 094 "Open Items").
func choosesProtocol(conn *connection.Connection, consumer string, protocol connection.Protocol) bool {
	if consumer == "" {
		if conn.Model == nil {
			return false
		}
		_, served := conn.Model.Protocols[protocol]
		return served
	}
	chosen, err := conn.ProtocolFor(consumer)
	return err == nil && chosen == protocol
}

// relayLease runs the identity checks 1 and 2, as the connection token call
// does: the caller proves the dispatch of the attempt and holds its fresh
// lease. A failure is a gRPC error, whose refusals carry denied and name
// feature as what a run of another project cannot use yet; a storage error
// is Internal.
func (h *Handler) relayLease(ctx context.Context, id relayIdentity, denied, feature string) (*dispatch.DAGRunLease, error) {
	// Such a call is refused whatever the lease holds, so it is refused
	// before the lease is read and tells nothing about the attempt.
	if id.claimToken == "" && h.callerCertificate(ctx) == nil {
		return nil, status.Errorf(codes.PermissionDenied,
			"%s: a worker on the peer token must send the attempt's claim token", denied)
	}
	lease, err := h.heldLease(ctx, id.workerID, id.attemptKey, id.attemptID, denied)
	if err != nil {
		return nil, err
	}
	if !h.dispatchedToCaller(ctx, lease, id.claimToken) {
		return nil, status.Error(codes.PermissionDenied, denied)
	}
	// The call names no project, so the run of a lease that names one is out
	// of its reach (Spec 094, "Open Items").
	if lease.Project != (dispatch.ProjectScope{}) {
		return nil, status.Errorf(codes.PermissionDenied,
			"%s: %s are not supported yet on workers for runs of a project other than the default one or of library DAGs", denied, feature)
	}
	return lease, nil
}

// relayAttemptStatus runs the identity check 3 for the attempt: it returns
// its status when that is not final.
func relayAttemptStatus(ctx context.Context, attempt dagrun.Attempt, denied string) (*ir.DAGRunStatus, error) {
	runStatus, err := attempt.ReadStatusUncached(ctx)
	if err != nil {
		// A read can fail while a writer replaces the file: the error is
		// transient.
		return nil, status.Errorf(codes.Unavailable, "%s: the status of the attempt cannot be read", denied)
	}
	if runStatus == nil {
		return nil, status.Errorf(codes.PermissionDenied, "%s: the status of the attempt is not available", denied)
	}
	if !attemptMayFetchSecret(runStatus.Status) {
		return nil, status.Errorf(codes.PermissionDenied, "%s: the attempt has the final status %s", denied, runStatus.Status)
	}
	return runStatus, nil
}

// relayStepLive runs the identity check 3 for the step, by the rule of a
// step secret.
func relayStepLive(dag *ir.DAG, runStatus *ir.DAGRunStatus, stepName, denied string) error {
	if final, ended := stepFinalStatus(dag, runStatus, stepName); ended {
		return status.Errorf(codes.PermissionDenied, "%s: the step %q has the final status %s", denied, stepName, final)
	}
	return nil
}

// recheckRelay runs the identity checks 1 to 3 again for an open stream. It
// reads the lease and the status of the attempt that the stream opened with,
// and looks up no run. A failure is of the attempt, or of the stream's step
// alone when stepOnly is true.
func (h *Handler) recheckRelay(ctx context.Context, id relayIdentity, auth *relayAuth) (stepOnly bool, err error) {
	if _, err := h.relayLease(ctx, id, relayDenied, "model connections"); err != nil {
		return false, err
	}
	runStatus, err := relayAttemptStatus(ctx, auth.attempt, relayDenied)
	if err != nil {
		return false, err
	}
	return true, relayStepLive(auth.dag, runStatus, id.stepName, relayDenied)
}

// RelayModelRequest carries one model request of a step on a worker to the
// gateway, and its answer.
func (h *Handler) RelayModelRequest(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
	first, err := h.recvRelayOpen(stream)
	if err != nil {
		return err
	}
	if proto.Size(first) > relayMaxMessageBytes {
		return status.Error(codes.ResourceExhausted, "the open message is too large")
	}
	open := first.GetOpen()
	if open == nil {
		return status.Error(codes.InvalidArgument, "the first message must be an open message")
	}
	if !h.connectionsEnabled {
		return status.Errorf(codes.PermissionDenied,
			"connection %q: connections are not enabled on the coordinator; set experimental_connections: true on it to use them", open.GetConnection())
	}
	if h.modelGateway == nil || h.connectionStore == nil {
		return h.refuseRelay(stream, aigateway.Fail(aigateway.ReasonConnectionUnavailable, "the coordinator has no model gateway"))
	}

	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	id := relayIdentity{
		workerID: open.GetWorkerId(), attemptKey: open.GetAttemptKey(), attemptID: open.GetAttemptId(),
		claimToken: open.GetClaimToken(), dagName: open.GetDagName(), stepName: open.GetStepName(),
	}
	// The stream is kept before its lease is read, so a check of another
	// stream that refuses the attempt meanwhile ends this one too.
	var leaseLost atomic.Bool
	end := &relayEnd{lost: &leaseLost, cancel: cancel}
	defer h.relayStreams.add(id.attemptKey, end)()

	// Each refusal has an audit line. A refusal of the checks 1 to 3 has no
	// run ID: they did not give one. It names the project of a connection
	// that the checks resolved before.
	var auth *relayAuth
	refused := func(err error) error {
		subject := aigateway.Subject{DAGName: id.dagName, StepName: id.stepName, WorkerID: id.workerID}
		if refusal, ok := errors.AsType[*relayRefusal](err); ok {
			subject.RunID = refusal.runID
			h.modelGateway.AuditRefusal(ctx, subject, open.GetConnection(), refusal.project, open.GetMethod(), refusal.failure)
			return h.refuseRelay(stream, refusal.failure)
		}
		var project string
		if auth != nil {
			project = auth.conn.Workspace
		}
		h.modelGateway.AuditRefusal(ctx, subject, open.GetConnection(), project, open.GetMethod(), relayStatusFailure(err))
		return err
	}
	// A lease that another stream found ended meanwhile refuses the check 1.
	errLeaseEnded := status.Errorf(codes.PermissionDenied, "%s: the lease of the attempt ended", relayDenied)

	auth, err = h.authorizeRelay(ctx, id, open.GetConnection(), open.GetProtocol())
	if leaseLost.Load() {
		err = errLeaseEnded
	}
	if err != nil {
		return refused(err)
	}

	s := &relayStream{stream: stream}
	limits := h.modelGateway.Limits()
	if err := s.send(ctx, &coordinatorv1.RelayServerMessage{Kind: &coordinatorv1.RelayServerMessage_Accepted{
		Accepted: &coordinatorv1.RelayAccepted{
			MaxRequestBytes:  limits.MaxRequestBytes,
			MaxResponseBytes: limits.MaxResponseBytes,
			IdleTimeoutSec:   int32(min(limits.IdleTimeout/time.Second, 1<<30)), //nolint:gosec // bounded above
		},
	}}); err != nil {
		if leaseLost.Load() {
			return refused(errLeaseEnded)
		}
		return nil
	}

	// The lease is checked again while the stream is open. A lease that ends
	// cancels the call to the provider, on each stream of the attempt.
	go h.watchRelayLease(ctx, id, auth, end)

	body := newRelayBody(ctx, cancel)
	go body.receive(stream)

	header := http.Header{}
	for _, h := range open.GetHeaders() {
		header.Add(h.GetName(), h.GetValue())
	}
	answer, failure := h.modelGateway.Do(ctx, aigateway.Request{
		Subject:       auth.subject,
		Connection:    auth.conn,
		Protocol:      auth.protocol,
		Method:        open.GetMethod(),
		Path:          open.GetPath(),
		RawQuery:      open.GetQuery(),
		Header:        header,
		ContentLength: open.GetContentLength(),
		Body:          body,
		// A lease that ended is why the call was canceled, and the audit
		// line says what the worker reads.
		CancelReason: func() aigateway.Reason {
			if leaseLost.Load() {
				return aigateway.ReasonConnectionForbidden
			}
			return ""
		},
	}, &relaySink{stream: s})

	final, cancelFinal := context.WithTimeout(context.WithoutCancel(stream.Context()), relayFinalSendTimeout)
	defer cancelFinal()
	switch {
	case failure == nil:
		_ = s.send(final, &coordinatorv1.RelayServerMessage{Kind: &coordinatorv1.RelayServerMessage_End{
			End: &coordinatorv1.RelayEnd{Reason: string(answer)},
		}})
	case failure.Reason == aigateway.ReasonCanceled:
		// A request on an ended lease gets connection_forbidden; one whose
		// answer has started ends early with it. A client that went away
		// reads nothing.
		if leaseLost.Load() {
			logger.Warn(ctx, "Model relay stream canceled: the lease of the attempt ended", tag.AttemptKey(id.attemptKey))
			_ = s.send(final, relayErrorMessage(aigateway.Fail(aigateway.ReasonConnectionForbidden, "the lease of the attempt ended")))
		}
	default:
		_ = s.send(final, relayErrorMessage(failure))
	}
	return nil
}

// recvRelayOpen reads the first message of a stream. A client that opens a
// stream and sends nothing holds it only for the open timeout.
func (h *Handler) recvRelayOpen(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) (*coordinatorv1.RelayClientMessage, error) {
	timeout := h.relayOpenTimeout
	if timeout <= 0 {
		timeout = defaultRelayOpenTimeout
	}
	type received struct {
		msg *coordinatorv1.RelayClientMessage
		err error
	}
	// The read ends when the handler returns and gRPC closes the stream.
	done := make(chan received, 1)
	go func() {
		msg, err := stream.Recv()
		done <- received{msg: msg, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case got := <-done:
		return got.msg, got.err
	case <-timer.C:
		return nil, status.Error(codes.DeadlineExceeded, "the stream sent no open message in time")
	case <-stream.Context().Done():
		return nil, status.FromContextError(stream.Context().Err()).Err()
	}
}

// relayStatusFailure returns the failure that the worker reads from a gRPC
// error of the checks 1 to 3, for the audit line.
func relayStatusFailure(err error) *aigateway.Failure {
	if status.Code(err) == codes.PermissionDenied {
		return aigateway.Fail(aigateway.ReasonConnectionForbidden, "%s", status.Convert(err).Message())
	}
	return aigateway.Fail(aigateway.ReasonRelayUnavailable, "%s", status.Convert(err).Message())
}

// refuseRelay sends the failure as the last message of the stream.
func (h *Handler) refuseRelay(stream coordinatorv1.CoordinatorService_RelayModelRequestServer, failure *aigateway.Failure) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(stream.Context()), relayFinalSendTimeout)
	defer cancel()
	s := &relayStream{stream: stream}
	_ = s.send(ctx, relayErrorMessage(failure))
	return nil
}

// relayErrorMessage returns the RelayError of failure. Its message starts
// with the reason and a colon.
func relayErrorMessage(failure *aigateway.Failure) *coordinatorv1.RelayServerMessage {
	return &coordinatorv1.RelayServerMessage{Kind: &coordinatorv1.RelayServerMessage_Error{
		Error: &coordinatorv1.RelayError{Reason: string(failure.Reason), Message: failure.Error()},
	}}
}

// relayEnd ends one open stream whose lease is lost.
type relayEnd struct {
	lost   *atomic.Bool
	cancel context.CancelFunc
}

func (e *relayEnd) end() {
	e.lost.Store(true)
	e.cancel()
}

// relayStreams holds the open streams of each attempt, so the check of one
// stream that refuses the attempt ends them all (Spec 094 "Identity
// Checks").
type relayStreams struct {
	mu        sync.Mutex
	byAttempt map[string]map[*relayEnd]struct{}
}

// add keeps an open stream of the attempt until the returned func is called.
func (s *relayStreams) add(attemptKey string, end *relayEnd) (remove func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byAttempt == nil {
		s.byAttempt = make(map[string]map[*relayEnd]struct{})
	}
	if s.byAttempt[attemptKey] == nil {
		s.byAttempt[attemptKey] = make(map[*relayEnd]struct{})
	}
	s.byAttempt[attemptKey][end] = struct{}{}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.byAttempt[attemptKey], end)
		if len(s.byAttempt[attemptKey]) == 0 {
			delete(s.byAttempt, attemptKey)
		}
	}
}

// end cancels each open stream of the attempt as one whose lease is lost.
func (s *relayStreams) end(attemptKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for end := range s.byAttempt[attemptKey] {
		end.end()
	}
}

// watchRelayLease runs the checks 1 to 3 again once every interval. It
// cancels the streams of the attempt when a check denies the attempt, or when
// relayTransientChecks checks in a row fail with an error of the storage, so
// one slow read of a shared file system does not cut a long stream. A step
// that has ended cancels its own stream only.
func (h *Handler) watchRelayLease(ctx context.Context, id relayIdentity, auth *relayAuth, own *relayEnd) {
	interval := h.relayRecheckInterval
	if interval <= 0 {
		interval = defaultRelayRecheckInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			stepOnly, err := h.recheckRelay(ctx, id, auth)
			if err == nil {
				failures = 0
				continue
			}
			// A stream that ends during its check still reports a denial of
			// the attempt, which the other streams have not read yet.
			if ctx.Err() != nil && (stepOnly || status.Code(err) != codes.PermissionDenied) {
				return
			}
			if transientRelayCheck(err) {
				if failures++; failures < relayTransientChecks {
					logger.Warn(ctx, "Model relay: the check of the lease failed; the stream stays open",
						tag.AttemptKey(id.attemptKey), tag.Error(err))
					continue
				}
			}
			if stepOnly {
				own.end()
			} else {
				h.relayStreams.end(id.attemptKey)
			}
			return
		}
	}
}

// transientRelayCheck reports whether a failed check of the lease comes from
// the storage, not from a denial.
func transientRelayCheck(err error) bool {
	switch status.Code(err) { //nolint:exhaustive // each other code is a denial
	case codes.Internal, codes.Unavailable:
		return true
	}
	return false
}

// relayStream serializes the sends of one stream. A send waits for the flow
// control of gRPC and ends with the context.
type relayStream struct {
	stream coordinatorv1.CoordinatorService_RelayModelRequestServer
	mu     sync.Mutex
}

func (s *relayStream) send(ctx context.Context, msg *coordinatorv1.RelayServerMessage) error {
	done := make(chan error, 1)
	go func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		done <- s.stream.Send(msg)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// The goroutine ends when the handler returns and gRPC closes the
		// stream.
		return ctx.Err()
	}
}

// relaySink writes the answer of the gateway to the stream.
type relaySink struct {
	stream *relayStream
}

func (s *relaySink) Head(ctx context.Context, statusCode int, header http.Header) error {
	head := &coordinatorv1.RelayResponseHead{Status: int32(statusCode)} //nolint:gosec // an HTTP status
	for name, values := range header {
		for _, value := range values {
			head.Headers = append(head.Headers, &coordinatorv1.RelayHeader{Name: name, Value: value})
		}
	}
	return s.stream.send(ctx, &coordinatorv1.RelayServerMessage{Kind: &coordinatorv1.RelayServerMessage_Head{Head: head}})
}

func (s *relaySink) Write(ctx context.Context, chunk []byte) error {
	for len(chunk) > 0 {
		n := min(len(chunk), relayChunkBytes)
		// The gateway reuses its buffer, and a send may outlive the call.
		data := append([]byte(nil), chunk[:n]...)
		if err := s.stream.send(ctx, &coordinatorv1.RelayServerMessage{Kind: &coordinatorv1.RelayServerMessage_Body{
			Body: &coordinatorv1.RelayBody{Data: data},
		}}); err != nil {
			return err
		}
		chunk = chunk[n:]
	}
	return nil
}

// relayBody is the request body that the client sends in chunks. The channel
// is small, so a slow reader slows the client through the flow control of
// gRPC.
type relayBody struct {
	ctx    context.Context
	cancel context.CancelFunc
	ch     chan []byte
	rest   []byte
	done   bool
}

func newRelayBody(ctx context.Context, cancel context.CancelFunc) *relayBody {
	return &relayBody{ctx: ctx, cancel: cancel, ch: make(chan []byte, relayBodyBuffer)}
}

// receive reads the messages of the client until a cancel or an error. The
// reader sees the end of the body at the first message with the end flag,
// but the loop goes on: a cancel can come while the answer streams. A
// cancel, an error, and a message that breaks the protocol cancel the call.
func (b *relayBody) receive(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) {
	var closeOnce sync.Once
	endBody := func() { closeOnce.Do(func() { close(b.ch) }) }
	defer endBody()
	ended := false
	for {
		msg, err := stream.Recv()
		if err != nil {
			// A client that closes its side before the end of the body sent a
			// truncated body: the call does not go on with it.
			if !errors.Is(err, io.EOF) || !ended {
				b.cancel()
			}
			return
		}
		if proto.Size(msg) > relayMaxMessageBytes {
			b.cancel()
			return
		}
		switch kind := msg.GetKind().(type) {
		case *coordinatorv1.RelayClientMessage_Cancel:
			b.cancel()
			return
		case *coordinatorv1.RelayClientMessage_Body:
			data := kind.Body.GetData()
			// No data follows the end of the body.
			if len(data) > relayChunkBytes || ended {
				b.cancel()
				return
			}
			if len(data) > 0 {
				select {
				case b.ch <- data:
				case <-b.ctx.Done():
					return
				}
			}
			if kind.Body.GetEnd() {
				ended = true
				endBody()
			}
		default:
			// A second open message is not valid.
			b.cancel()
			return
		}
	}
}

// Read implements io.Reader. It ends with the context.
func (b *relayBody) Read(p []byte) (int, error) {
	if len(b.rest) == 0 {
		if b.done {
			return 0, io.EOF
		}
		select {
		case chunk, ok := <-b.ch:
			if !ok {
				b.done = true
				if err := b.ctx.Err(); err != nil {
					return 0, err
				}
				return 0, io.EOF
			}
			b.rest = chunk
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
	}
	n := copy(p, b.rest)
	b.rest = b.rest[n:]
	return n, nil
}
