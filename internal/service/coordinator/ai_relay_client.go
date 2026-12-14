// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// relayCancelSendTimeout bounds the send of the cancel message of a client
// that went away.
const relayCancelSendTimeout = time.Second

// ModelRelayClient opens the stream of one model request of a step on a
// worker. The client that New returns implements it.
type ModelRelayClient interface {
	// RelayModelRequest opens the stream on owner, the coordinator that owns
	// the attempt, or on any healthy coordinator when owner is empty.
	RelayModelRequest(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_RelayModelRequestClient, error)
}

var _ ModelRelayClient = (*clientImpl)(nil)

func (cli *clientImpl) RelayModelRequest(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_RelayModelRequestClient, error) {
	if !completeCoordinatorOwner(owner) {
		return openStreamWithFailover(cli, ctx, "model relay", func(ctx context.Context, client *client) (coordinatorv1.CoordinatorService_RelayModelRequestClient, error) {
			return client.client.RelayModelRequest(ctx)
		})
	}
	var stream coordinatorv1.CoordinatorService_RelayModelRequestClient
	err := cli.callOwner(ctx, owner, true, func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var callErr error
		stream, callErr = client.client.RelayModelRequest(ctx)
		return callErr
	})
	if err != nil {
		return nil, err
	}
	return stream, nil
}

// NewModelRelay returns the gateway of the model requests of a run on a
// worker: each request goes over its own stream to the coordinator, which
// runs the gateway (Spec 094, "Where the Gateway Runs"). run and claimToken
// prove the attempt that sends the requests.
func NewModelRelay(client ModelRelayClient, owner serviceregistry.HostInfo, run WorkerAttempt, claimToken string) aigateway.Doer {
	return &modelRelay{client: client, owner: owner, run: run, claimToken: claimToken}
}

type modelRelay struct {
	client     ModelRelayClient
	owner      serviceregistry.HostInfo
	run        WorkerAttempt
	claimToken string
}

// Do sends req over one stream and gives the answer to the sink as it
// arrives.
func (c *modelRelay) Do(ctx context.Context, req aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
	// The stream outlives the context of the request by one message: the
	// RelayCancel that tells the coordinator that the client went away.
	streamCtx, cancelStream := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelStream()

	var (
		sendMu sync.Mutex
		stream coordinatorv1.CoordinatorService_RelayModelRequestClient
	)
	send := func(msg *coordinatorv1.RelayClientMessage) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return stream.Send(msg)
	}

	// A client that goes away makes the relay send RelayCancel and close the
	// stream. Before the stream is open, it ends the opening of the stream.
	// A send can hold the send lock in a send that the flow control blocks,
	// so the wait for the cancel message is bounded: the stream closes anyway.
	opened := make(chan struct{})
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-ctx.Done():
		case <-finished:
			return
		}
		select {
		case <-opened:
			sent := make(chan struct{})
			go func() {
				defer close(sent)
				_ = send(&coordinatorv1.RelayClientMessage{Kind: &coordinatorv1.RelayClientMessage_Cancel{Cancel: &coordinatorv1.RelayCancel{}}})
			}()
			select {
			case <-sent:
			case <-time.After(relayCancelSendTimeout):
			}
		default:
		}
		cancelStream()
	}()

	opening, err := c.client.RelayModelRequest(streamCtx, c.owner)
	if err != nil {
		if ctx.Err() != nil {
			return "", aigateway.Fail(aigateway.ReasonCanceled, "the request was canceled")
		}
		return "", relayStatusOf(err)
	}
	stream = opening
	close(opened)
	if err := send(&coordinatorv1.RelayClientMessage{Kind: &coordinatorv1.RelayClientMessage_Open{Open: c.openMessage(req)}}); err != nil && !errors.Is(err, io.EOF) {
		return "", aigateway.Fail(aigateway.ReasonRelayUnavailable, "the relay cannot send to the coordinator: %s", err.Error())
	}
	// A coordinator that refuses ends the stream at once. The send above then
	// returns io.EOF, and the receive below reads the status that tells why.
	first, err := stream.Recv()
	if err != nil {
		return "", recvFailure(ctx, err)
	}
	var maxRequest int64
	switch kind := first.GetKind().(type) {
	case *coordinatorv1.RelayServerMessage_Error:
		return "", relayErrorFailure(kind.Error)
	case *coordinatorv1.RelayServerMessage_Accepted:
		maxRequest = kind.Accepted.GetMaxRequestBytes()
	default:
		return "", aigateway.Fail(aigateway.ReasonRelayUnavailable, "the coordinator sent an unexpected first message")
	}
	if maxRequest > 0 && req.ContentLength > maxRequest {
		_ = send(&coordinatorv1.RelayClientMessage{Kind: &coordinatorv1.RelayClientMessage_Cancel{Cancel: &coordinatorv1.RelayCancel{}}})
		return "", aigateway.Fail(aigateway.ReasonRequestTooLarge, "the request body has more than %d bytes", maxRequest)
	}
	if req.Admit != nil && req.Body != nil {
		// The check of Admit takes the whole body under the request limit of
		// the gateway before any byte of it goes up, as the gateway does.
		body, failure := admitBody(req, maxRequest)
		if failure != nil {
			_ = send(&coordinatorv1.RelayClientMessage{Kind: &coordinatorv1.RelayClientMessage_Cancel{Cancel: &coordinatorv1.RelayCancel{}}})
			return "", failure
		}
		req.Body = bytes.NewReader(body)
	}

	// The body goes up while the loop below reads the answer. An error of the
	// upload ends the call. The call does not wait for the upload: a read of
	// the body can block until the client sends more, and a send after the
	// deferred cancelStream fails.
	var uploadErr atomic.Pointer[aigateway.Failure]
	go func() {
		if failure := uploadBody(req.Body, maxRequest, send); failure != nil {
			uploadErr.Store(failure)
			cancelStream()
		}
	}()

	for {
		msg, err := stream.Recv()
		if err != nil {
			if failure := uploadErr.Load(); failure != nil {
				return "", failure
			}
			return "", recvFailure(ctx, err)
		}
		if proto.Size(msg) > relayMaxMessageBytes {
			return "", aigateway.Fail(aigateway.ReasonResponseTooLarge, "a message of the answer has more than %d bytes", relayMaxMessageBytes)
		}
		switch kind := msg.GetKind().(type) {
		case *coordinatorv1.RelayServerMessage_Head:
			if err := sink.Head(ctx, int(kind.Head.GetStatus()), relayHeaders(kind.Head.GetHeaders())); err != nil {
				return "", aigateway.Fail(aigateway.ReasonCanceled, "the client went away")
			}
		case *coordinatorv1.RelayServerMessage_Body:
			if err := sink.Write(ctx, kind.Body.GetData()); err != nil {
				return "", aigateway.Fail(aigateway.ReasonCanceled, "the client went away")
			}
		case *coordinatorv1.RelayServerMessage_Error:
			return "", relayErrorFailure(kind.Error)
		case *coordinatorv1.RelayServerMessage_End:
			return aigateway.Reason(kind.End.GetReason()), nil
		default:
			return "", aigateway.Fail(aigateway.ReasonRelayUnavailable, "the coordinator sent an unexpected message")
		}
	}
}

// openMessage returns the first message of the stream of req.
func (c *modelRelay) openMessage(req aigateway.Request) *coordinatorv1.RelayOpen {
	open := &coordinatorv1.RelayOpen{
		WorkerId:      c.run.WorkerID,
		AttemptKey:    c.run.AttemptKey,
		AttemptId:     c.run.AttemptID,
		ClaimToken:    c.claimToken,
		DagName:       req.DAGName,
		StepName:      req.StepName,
		Connection:    req.Connection.Name,
		Protocol:      string(req.Protocol),
		Method:        req.Method,
		Path:          req.Path,
		Query:         req.RawQuery,
		ContentLength: req.ContentLength,
	}
	for name, values := range req.Header {
		for _, value := range values {
			open.Headers = append(open.Headers, &coordinatorv1.RelayHeader{Name: name, Value: value})
		}
	}
	return open
}

// admitBody reads the whole body of req, of at most limit bytes when limit is
// above 0, and returns it once req.Admit accepts it.
func admitBody(req aigateway.Request, limit int64) ([]byte, *aigateway.Failure) {
	reader := req.Body
	if limit > 0 {
		reader = io.LimitReader(reader, limit+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, aigateway.Fail(aigateway.ReasonCanceled, "the request body could not be read: %s", err.Error())
	}
	if limit > 0 && int64(len(body)) > limit {
		return nil, aigateway.Fail(aigateway.ReasonRequestTooLarge, "the request body has more than %d bytes", limit)
	}
	if failure := req.Admit(body); failure != nil {
		return nil, failure
	}
	return body, nil
}

// uploadBody sends the request body in chunks of at most relayChunkBytes,
// then the end of the body. A body of more than limit bytes gives
// request_too_large. It stops with no failure when the coordinator has ended
// the stream: the receive loop reads the coordinator's answer.
func uploadBody(body io.Reader, limit int64, send func(*coordinatorv1.RelayClientMessage) error) *aigateway.Failure {
	// sendBody reports whether the coordinator has ended the stream.
	sendBody := func(data []byte, end bool) (ended bool, failure *aigateway.Failure) {
		err := send(&coordinatorv1.RelayClientMessage{Kind: &coordinatorv1.RelayClientMessage_Body{Body: &coordinatorv1.RelayBody{Data: data, End: end}}})
		switch {
		case err == nil:
			return false, nil
		case errors.Is(err, io.EOF):
			return true, nil
		}
		return false, aigateway.Fail(aigateway.ReasonRelayUnavailable, "the relay cannot send to the coordinator: %s", err.Error())
	}
	if body == nil {
		_, failure := sendBody(nil, true)
		return failure
	}
	buf := make([]byte, relayChunkBytes)
	var total int64
	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			if total += int64(n); limit > 0 && total > limit {
				return aigateway.Fail(aigateway.ReasonRequestTooLarge, "the request body has more than %d bytes", limit)
			}
			// No read follows the end of the stream: the body may block.
			if ended, failure := sendBody(append([]byte(nil), buf[:n]...), false); ended || failure != nil {
				return failure
			}
		}
		if errors.Is(readErr, io.EOF) {
			_, failure := sendBody(nil, true)
			return failure
		}
		if readErr != nil {
			return aigateway.Fail(aigateway.ReasonCanceled, "the request body could not be read: %s", readErr.Error())
		}
	}
}

// recvFailure maps an error of the stream. A context that ended means that
// the client went away.
func recvFailure(ctx context.Context, err error) *aigateway.Failure {
	if ctx.Err() != nil {
		return aigateway.Fail(aigateway.ReasonCanceled, "the request was canceled")
	}
	if errors.Is(err, io.EOF) {
		return aigateway.Fail(aigateway.ReasonRelayUnavailable, "the coordinator closed the stream with no answer")
	}
	return relayStatusOf(err)
}

// relayStatusOf maps an error of the coordinator to a failure of Spec 094: a
// refusal of the identity checks 1 to 3 is connection_forbidden, a first
// message over the limit is request_too_large, and the rest means that the
// relay cannot reach the gateway.
func relayStatusOf(err error) *aigateway.Failure {
	st, ok := status.FromError(err)
	if !ok {
		return aigateway.Fail(aigateway.ReasonRelayUnavailable, "the relay cannot reach the coordinator: %s", err.Error())
	}
	switch st.Code() { //nolint:exhaustive // every other code means that the gateway is out of reach
	case codes.PermissionDenied:
		return aigateway.Fail(aigateway.ReasonConnectionForbidden, "%s", st.Message())
	case codes.ResourceExhausted:
		return aigateway.Fail(aigateway.ReasonRequestTooLarge, "%s", st.Message())
	case codes.Unimplemented:
		return aigateway.Fail(aigateway.ReasonRelayUnavailable, "the coordinator does not relay the model requests of workers; upgrade the coordinator")
	case codes.Canceled:
		return aigateway.Fail(aigateway.ReasonCanceled, "the request was canceled")
	}
	return aigateway.Fail(aigateway.ReasonRelayUnavailable, "the relay cannot reach the coordinator (%s): %s", st.Code(), st.Message())
}

// relayErrorFailure returns the failure of a RelayError, whose message
// starts with its reason.
func relayErrorFailure(e *coordinatorv1.RelayError) *aigateway.Failure {
	reason := aigateway.Reason(e.GetReason())
	return &aigateway.Failure{Reason: reason, Message: strings.TrimPrefix(e.GetMessage(), string(reason)+": ")}
}

func relayHeaders(in []*coordinatorv1.RelayHeader) http.Header {
	out := http.Header{}
	for _, header := range in {
		out.Add(header.GetName(), header.GetValue())
	}
	return out
}
