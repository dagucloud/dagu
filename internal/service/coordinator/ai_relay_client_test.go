// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var testRelayRun = coordinator.WorkerAttempt{WorkerID: "worker-1", AttemptKey: "attempt-key-1", AttemptID: "attempt-1"}

// relayChunk is the largest chunk of a body in one message of the stream.
const relayChunk = 64 << 10

// A request goes up as an open message that names the attempt, the claim
// token, the step, the connection, and the protocol, with its head, then the
// body in chunks of at most 64 KiB and the end of the body. The answer comes
// down to the sink as it streams, with the reason that it gives the attempt.
func TestModelRelayClient(t *testing.T) {
	t.Parallel()

	body := bytes.Repeat([]byte("x"), 2*relayChunk+10)
	type received struct {
		open    *coordinatorv1.RelayOpen
		body    []byte
		largest int
	}
	got := make(chan received, 1)
	relays := newRelayClients(t, &relayCoordinator{
		relay: func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
			first, err := stream.Recv()
			if err != nil {
				return err
			}
			if err := stream.Send(acceptedMessage(int64(len(body)))); err != nil {
				return err
			}
			data, largest, err := receiveBody(stream)
			if err != nil {
				return err
			}
			got <- received{open: first.GetOpen(), body: data, largest: largest}
			return sendAll(stream,
				headMessage(http.StatusTooManyRequests, "Content-Type", "text/event-stream"),
				bodyMessage("event: one\n"),
				bodyMessage("event: two\n"),
				endMessage(aigateway.ReasonRateLimited),
			)
		},
	})
	for route, relay := range relays {
		req := relayRequest(int64(len(body)), body)
		req.RawQuery = "beta=true"
		req.Header.Set("Anthropic-Version", "2023-06-01")
		sink := &responseRecorder{}
		answer, failure := relay.Do(t.Context(), req, sink)
		require.Nil(t, failure, route)
		assert.Equal(t, aigateway.ReasonRateLimited, answer, route)
		assert.Equal(t, http.StatusTooManyRequests, sink.status, route)
		assert.Equal(t, "text/event-stream", sink.header.Get("Content-Type"), route)
		assert.Equal(t, "event: one\nevent: two\n", sink.body.String(), route)

		seen := <-got
		assert.Equal(t, body, seen.body, route)
		assert.Equal(t, relayChunk, seen.largest, route)
		open := seen.open
		assert.Equal(t, testRelayRun.WorkerID, open.GetWorkerId(), route)
		assert.Equal(t, testRelayRun.AttemptKey, open.GetAttemptKey(), route)
		assert.Equal(t, testRelayRun.AttemptID, open.GetAttemptId(), route)
		assert.Equal(t, "claim-1", open.GetClaimToken(), route)
		assert.Equal(t, "chat-dag", open.GetDagName(), route)
		assert.Equal(t, "ask", open.GetStepName(), route)
		assert.Equal(t, "anthropic-main", open.GetConnection(), route)
		assert.Equal(t, string(connection.ProtocolAnthropicMessages), open.GetProtocol(), route)
		assert.Equal(t, http.MethodPost, open.GetMethod(), route)
		assert.Equal(t, "/v1/messages", open.GetPath(), route)
		assert.Equal(t, "beta=true", open.GetQuery(), route)
		assert.Equal(t, int64(len(body)), open.GetContentLength(), route)
		var headers []string
		for _, h := range open.GetHeaders() {
			headers = append(headers, h.GetName()+": "+h.GetValue())
		}
		assert.ElementsMatch(t, []string{"Content-Type: application/json", "Anthropic-Version: 2023-06-01"}, headers, route)
	}
}

// A refusal or a failure of the coordinator ends the call with its reason, at
// the start or while the answer streams. A coordinator without the call, and
// one out of reach, give relay_unavailable.
func TestModelRelayClientFailures(t *testing.T) {
	t.Parallel()

	refuse := func(msg *coordinatorv1.RelayServerMessage) func(coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
		return func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
			if _, err := stream.Recv(); err != nil {
				return err
			}
			return stream.Send(msg)
		}
	}
	tests := map[string]struct {
		relay   func(coordinatorv1.CoordinatorService_RelayModelRequestServer) error // nil leaves the call unimplemented
		reason  aigateway.Reason
		message string
	}{
		"refusal": {
			relay:   refuse(errorMessage(aigateway.ReasonProtocolMismatch, `protocol_mismatch: the step "ask" does not use connection "anthropic-main" in openai-chat`)),
			reason:  aigateway.ReasonProtocolMismatch,
			message: `the step "ask" does not use connection "anthropic-main" in openai-chat`,
		},
		"identity refusal": {
			relay: func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
				if _, err := stream.Recv(); err != nil {
					return err
				}
				return status.Error(codes.PermissionDenied, "model relay access denied")
			},
			reason:  aigateway.ReasonConnectionForbidden,
			message: "model relay access denied",
		},
		"open message too large": {
			relay: func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
				if _, err := stream.Recv(); err != nil {
					return err
				}
				return status.Error(codes.ResourceExhausted, "the open message is too large")
			},
			reason:  aigateway.ReasonRequestTooLarge,
			message: "the open message is too large",
		},
		"no answer": {
			relay: func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
				_, err := stream.Recv()
				return err
			},
			reason:  aigateway.ReasonRelayUnavailable,
			message: "no answer",
		},
		"coordinator without the relay": {
			reason:  aigateway.ReasonRelayUnavailable,
			message: "upgrade the coordinator",
		},
		"failure after the head": {
			relay: func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
				if _, err := stream.Recv(); err != nil {
					return err
				}
				if err := stream.Send(acceptedMessage(1024)); err != nil {
					return err
				}
				if _, _, err := receiveBody(stream); err != nil {
					return err
				}
				return sendAll(stream,
					headMessage(http.StatusOK),
					bodyMessage("data: {}\n"),
					errorMessage(aigateway.ReasonUpstreamTimeout, "upstream_timeout: no byte moved for 1m0s"),
				)
			},
			reason:  aigateway.ReasonUpstreamTimeout,
			message: "no byte moved for 1m0s",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			relay := newRelayClients(t, &relayCoordinator{relay: tt.relay})["any coordinator"]
			_, failure := relay.Do(t.Context(), relayRequest(2, []byte("{}")), &responseRecorder{})
			requireRelayFailure(t, failure, tt.reason, tt.message)
		})
	}
}

// A worker that cannot reach any coordinator fails the request with
// relay_unavailable.
func TestModelRelayClientUnreachable(t *testing.T) {
	t.Parallel()

	server, addr := startMockServer(t, &relayCoordinator{})
	server.Stop()
	host, port := parseHostPort(addr)
	member := serviceregistry.HostInfo{ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}
	cfg := coordinator.DefaultConfig()
	cfg.MaxRetries = 0
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{member}}, cfg)
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })
	relay := coordinator.NewModelRelay(client.(coordinator.ModelRelayClient), serviceregistry.HostInfo{}, testRelayRun, "claim-1")
	_, failure := relay.Do(t.Context(), relayRequest(2, []byte("{}")), &responseRecorder{})
	requireRelayFailure(t, failure, aigateway.ReasonRelayUnavailable, "")
}

// A body larger than the coordinator's limit gives request_too_large, for a
// declared length and for a streamed body, and no byte of it goes up. The
// coordinator sees the end of the call.
func TestModelRelayClientRequestTooLarge(t *testing.T) {
	t.Parallel()

	for name, contentLength := range map[string]int64{"declared length": 16, "streamed body": -1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			next := make(chan clientMessage, 1)
			relay := newRelayClients(t, &relayCoordinator{
				relay: func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
					if _, err := stream.Recv(); err != nil {
						return err
					}
					if err := stream.Send(acceptedMessage(8)); err != nil {
						return err
					}
					return receiveNext(stream, next)
				},
			})["any coordinator"]
			_, failure := relay.Do(t.Context(), relayRequest(contentLength, bytes.Repeat([]byte("x"), 16)), &responseRecorder{})
			requireRelayFailure(t, failure, aigateway.ReasonRequestTooLarge, "more than 8 bytes")
			requireCallEnd(t, next)
		})
	}
}

// A request whose Admit refuses its body ends the call with that failure,
// and no byte of the body goes up.
func TestModelRelayClientAdmit(t *testing.T) {
	t.Parallel()

	next := make(chan clientMessage, 1)
	relay := newRelayClients(t, &relayCoordinator{
		relay: func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
			if _, err := stream.Recv(); err != nil {
				return err
			}
			if err := stream.Send(acceptedMessage(64)); err != nil {
				return err
			}
			return receiveNext(stream, next)
		},
	})["any coordinator"]
	req := relayRequest(-1, []byte(`{"turn":2}`))
	var admitted []byte
	req.Admit = func(body []byte) *aigateway.Failure {
		admitted = body
		return aigateway.Fail(aigateway.ReasonTurnLimit, "the attempt reached its limit of 1 model turns")
	}
	_, failure := relay.Do(t.Context(), req, &responseRecorder{})
	requireRelayFailure(t, failure, aigateway.ReasonTurnLimit, "limit of 1 model turns")
	assert.Equal(t, `{"turn":2}`, string(admitted), "Admit takes the whole body")
	requireCallEnd(t, next)
}

// A client that goes away ends the call with canceled, and the coordinator
// sees the end of the call, so that it stops the call to the provider.
func TestModelRelayClientCancel(t *testing.T) {
	t.Parallel()

	uploaded := make(chan struct{})
	next := make(chan clientMessage, 1)
	relay := newRelayClients(t, &relayCoordinator{
		relay: func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
			if _, err := stream.Recv(); err != nil {
				return err
			}
			if err := stream.Send(acceptedMessage(1024)); err != nil {
				return err
			}
			if _, _, err := receiveBody(stream); err != nil {
				return err
			}
			close(uploaded)
			return receiveNext(stream, next)
		},
	})["any coordinator"]

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan *aigateway.Failure, 1)
	go func() {
		_, failure := relay.Do(ctx, relayRequest(2, []byte("{}")), &responseRecorder{})
		result <- failure
	}()
	<-uploaded
	cancel()
	requireRelayFailure(t, <-result, aigateway.ReasonCanceled, "canceled")
	requireCallEnd(t, next)
}

// A client that goes away while the stream opens ends the opening, which can
// wait for a coordinator that does not answer its health check.
func TestModelRelayClientCancelWhileOpening(t *testing.T) {
	t.Parallel()

	opener := &stalledOpener{opening: make(chan struct{})}
	relay := coordinator.NewModelRelay(opener, serviceregistry.HostInfo{}, testRelayRun, "claim-1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan *aigateway.Failure, 1)
	go func() {
		_, failure := relay.Do(ctx, relayRequest(2, []byte("{}")), &responseRecorder{})
		result <- failure
	}()
	<-opener.opening
	cancel()
	select {
	case failure := <-result:
		requireRelayFailure(t, failure, aigateway.ReasonCanceled, "canceled")
	case <-time.After(5 * time.Second):
		t.Fatal("the opening of the stream outlived the request")
	}
}

// A message of the answer larger than 1 MiB ends the call with
// response_too_large.
func TestModelRelayClientMessageTooLarge(t *testing.T) {
	t.Parallel()

	relay := newRelayClients(t, &relayCoordinator{
		relay: func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
			if _, err := stream.Recv(); err != nil {
				return err
			}
			if err := stream.Send(acceptedMessage(1024)); err != nil {
				return err
			}
			if _, _, err := receiveBody(stream); err != nil {
				return err
			}
			return sendAll(stream, headMessage(http.StatusOK), bodyMessage(string(bytes.Repeat([]byte("x"), 1<<20))))
		},
	})["any coordinator"]
	_, failure := relay.Do(t.Context(), relayRequest(2, []byte("{}")), &responseRecorder{})
	requireRelayFailure(t, failure, aigateway.ReasonResponseTooLarge, "more than 1048576 bytes")
}

// A client that stops in the middle of its body still gets the coordinator's
// answer: the call does not wait for a read of the body that only the client
// can end.
func TestModelRelayClientBodyStalls(t *testing.T) {
	t.Parallel()

	relay := newRelayClients(t, &relayCoordinator{
		relay: func(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
			if _, err := stream.Recv(); err != nil {
				return err
			}
			if err := stream.Send(acceptedMessage(1024)); err != nil {
				return err
			}
			return stream.Send(errorMessage(aigateway.ReasonUpstreamTimeout, "upstream_timeout: no byte of the request body came for 1m0s"))
		},
	})["any coordinator"]
	release := make(chan struct{})
	defer close(release)
	req := relayRequest(-1, nil)
	req.Body = stalledBody(release)
	result := make(chan *aigateway.Failure, 1)
	go func() {
		_, failure := relay.Do(t.Context(), req, &responseRecorder{})
		result <- failure
	}()
	select {
	case failure := <-result:
		requireRelayFailure(t, failure, aigateway.ReasonUpstreamTimeout, "no byte of the request body came")
	case <-time.After(10 * time.Second):
		t.Fatal("the call waits for a body that does not move")
	}
}

// stalledBody is a body whose read blocks until release is closed.
type stalledBody chan struct{}

func (b stalledBody) Read([]byte) (int, error) {
	<-b
	return 0, io.EOF
}

// A send returns io.EOF when the coordinator has already ended the stream
// (see grpc.ClientStream.SendMsg). The call then reads the coordinator's
// answer instead of reporting the failed send, before the open message and
// during the upload of the body.
func TestModelRelayClientEndedStream(t *testing.T) {
	t.Parallel()

	t.Run("before the open", func(t *testing.T) {
		t.Parallel()

		stream := &endedStream{answers: make(chan *coordinatorv1.RelayServerMessage), status: status.Error(codes.Unimplemented, "unknown method")}
		close(stream.answers)
		relay := coordinator.NewModelRelay(streamOpener{stream: stream}, serviceregistry.HostInfo{}, testRelayRun, "claim-1")
		_, failure := relay.Do(t.Context(), relayRequest(2, []byte("{}")), &responseRecorder{})
		requireRelayFailure(t, failure, aigateway.ReasonRelayUnavailable, "upgrade the coordinator")
	})

	t.Run("during the upload", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			stream := &endedStream{sends: 1, answers: make(chan *coordinatorv1.RelayServerMessage, 2)}
			stream.answers <- acceptedMessage(1024)
			relay := coordinator.NewModelRelay(streamOpener{stream: stream}, serviceregistry.HostInfo{}, testRelayRun, "claim-1")
			result := make(chan *aigateway.Failure, 1)
			go func() {
				_, failure := relay.Do(t.Context(), relayRequest(2, []byte("{}")), &responseRecorder{})
				result <- failure
			}()
			// The upload has met the end of the stream. The coordinator's
			// answer comes after it.
			synctest.Wait()
			stream.answers <- errorMessage(aigateway.ReasonKeyMissing, "key_missing: the connection has no key")
			requireRelayFailure(t, <-result, aigateway.ReasonKeyMissing, "the connection has no key")
		})
	})
}

// relayCoordinator answers the relay call with the function of a test. A nil
// function leaves the call unimplemented, as on an older coordinator.
type relayCoordinator struct {
	coordinatorv1.UnimplementedCoordinatorServiceServer

	relay func(coordinatorv1.CoordinatorService_RelayModelRequestServer) error
}

func (c *relayCoordinator) RelayModelRequest(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) error {
	if c.relay == nil {
		return c.UnimplementedCoordinatorServiceServer.RelayModelRequest(stream)
	}
	return c.relay(stream)
}

// newRelayClients starts the coordinator and returns a worker's relays by
// route: one names the coordinator as the owner of the attempt, the other
// finds it through discovery.
func newRelayClients(t *testing.T, service *relayCoordinator) map[string]aigateway.Doer {
	t.Helper()

	server, addr := startMockServer(t, service)
	t.Cleanup(server.Stop)
	host, port := parseHostPort(addr)
	member := serviceregistry.HostInfo{ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{member}}, coordinator.DefaultConfig())
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })
	relays := client.(coordinator.ModelRelayClient)
	return map[string]aigateway.Doer{
		"owner":           coordinator.NewModelRelay(relays, member, testRelayRun, "claim-1"),
		"any coordinator": coordinator.NewModelRelay(relays, serviceregistry.HostInfo{}, testRelayRun, "claim-1"),
	}
}

func requireRelayFailure(t *testing.T, failure *aigateway.Failure, reason aigateway.Reason, message string) {
	t.Helper()

	require.NotNil(t, failure)
	assert.Equal(t, reason, failure.Reason, failure.Error())
	assert.Contains(t, failure.Message, message)
}

// clientMessage is what the coordinator receives after the open message: a
// message or the end of the stream.
type clientMessage struct {
	msg *coordinatorv1.RelayClientMessage
	err error
}

func receiveNext(stream coordinatorv1.CoordinatorService_RelayModelRequestServer, next chan<- clientMessage) error {
	msg, err := stream.Recv()
	next <- clientMessage{msg: msg, err: err}
	return err
}

// requireCallEnd checks that the coordinator saw the end of the call and no
// body. The client sends a cancel and then ends the stream. On the
// coordinator, the stream can end before the cancel is read: either one ends
// the call.
func requireCallEnd(t *testing.T, next <-chan clientMessage) {
	t.Helper()

	select {
	case got := <-next:
		assert.Nil(t, got.msg.GetBody(), "no body goes up")
		assert.True(t, got.err != nil || got.msg.GetCancel() != nil, "the coordinator sees the end of the call")
	case <-time.After(10 * time.Second):
		t.Fatal("the coordinator did not see the end of the call")
	}
}

// relayRequest returns a request of the step ask of chat-dag to the
// connection anthropic-main, with body.
func relayRequest(contentLength int64, body []byte) aigateway.Request {
	req := aigateway.Request{
		Subject:       aigateway.Subject{DAGName: "chat-dag", StepName: "ask"},
		Connection:    &connection.Connection{Name: "anthropic-main"},
		Protocol:      connection.ProtocolAnthropicMessages,
		Method:        http.MethodPost,
		Path:          "/v1/messages",
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		ContentLength: contentLength,
	}
	if body != nil {
		req.Body = bytes.NewReader(body)
	}
	return req
}

// receiveBody reads the chunks of a request body up to the end flag. It
// returns the body and the size of its largest chunk.
func receiveBody(stream coordinatorv1.CoordinatorService_RelayModelRequestServer) ([]byte, int, error) {
	var body []byte
	largest := 0
	for {
		msg, err := stream.Recv()
		if err != nil {
			return nil, 0, err
		}
		chunk := msg.GetBody()
		if chunk == nil {
			return nil, 0, fmt.Errorf("expected a body chunk, got %v", msg)
		}
		body = append(body, chunk.GetData()...)
		largest = max(largest, len(chunk.GetData()))
		if chunk.GetEnd() {
			return body, largest, nil
		}
	}
}

func sendAll(stream coordinatorv1.CoordinatorService_RelayModelRequestServer, msgs ...*coordinatorv1.RelayServerMessage) error {
	for _, msg := range msgs {
		if err := stream.Send(msg); err != nil {
			return err
		}
	}
	return nil
}

func acceptedMessage(maxRequest int64) *coordinatorv1.RelayServerMessage {
	return &coordinatorv1.RelayServerMessage{Kind: &coordinatorv1.RelayServerMessage_Accepted{
		Accepted: &coordinatorv1.RelayAccepted{MaxRequestBytes: maxRequest},
	}}
}

// headMessage returns the head of an answer with the header pairs.
func headMessage(code int, pairs ...string) *coordinatorv1.RelayServerMessage {
	head := &coordinatorv1.RelayResponseHead{Status: int32(code)} //nolint:gosec // an HTTP status
	for i := 0; i+1 < len(pairs); i += 2 {
		head.Headers = append(head.Headers, &coordinatorv1.RelayHeader{Name: pairs[i], Value: pairs[i+1]})
	}
	return &coordinatorv1.RelayServerMessage{Kind: &coordinatorv1.RelayServerMessage_Head{Head: head}}
}

func bodyMessage(data string) *coordinatorv1.RelayServerMessage {
	return &coordinatorv1.RelayServerMessage{Kind: &coordinatorv1.RelayServerMessage_Body{
		Body: &coordinatorv1.RelayBody{Data: []byte(data)},
	}}
}

func endMessage(reason aigateway.Reason) *coordinatorv1.RelayServerMessage {
	return &coordinatorv1.RelayServerMessage{Kind: &coordinatorv1.RelayServerMessage_End{End: &coordinatorv1.RelayEnd{Reason: string(reason)}}}
}

func errorMessage(reason aigateway.Reason, message string) *coordinatorv1.RelayServerMessage {
	return &coordinatorv1.RelayServerMessage{Kind: &coordinatorv1.RelayServerMessage_Error{
		Error: &coordinatorv1.RelayError{Reason: string(reason), Message: message},
	}}
}

// responseRecorder keeps the answer that the relay gives to the client.
type responseRecorder struct {
	status int
	header http.Header
	body   bytes.Buffer
}

func (r *responseRecorder) Head(_ context.Context, status int, header http.Header) error {
	r.status, r.header = status, header
	return nil
}

func (r *responseRecorder) Write(_ context.Context, chunk []byte) error {
	r.body.Write(chunk)
	return nil
}

// streamOpener opens the same relay stream for each call.
type streamOpener struct {
	stream *endedStream
}

func (o streamOpener) RelayModelRequest(ctx context.Context, _ serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_RelayModelRequestClient, error) {
	o.stream.ctx = ctx
	return o.stream, nil
}

// stalledOpener opens no stream: the opening waits until its context ends.
type stalledOpener struct {
	opening chan struct{}
}

func (o *stalledOpener) RelayModelRequest(ctx context.Context, _ serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_RelayModelRequestClient, error) {
	close(o.opening)
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

// endedStream is a relay stream that the coordinator ends after the first
// sends sends: each later send returns io.EOF, as gRPC does. Recv gives the
// coordinator's answers, then its status once answers is closed, and ends
// with the context of the stream.
type endedStream struct {
	grpc.ClientStream

	ctx     context.Context
	sends   int
	answers chan *coordinatorv1.RelayServerMessage
	status  error
}

func (s *endedStream) Send(*coordinatorv1.RelayClientMessage) error {
	if s.sends == 0 {
		return io.EOF
	}
	s.sends--
	return nil
}

func (s *endedStream) Recv() (*coordinatorv1.RelayServerMessage, error) {
	select {
	case <-s.ctx.Done():
		return nil, status.FromContextError(s.ctx.Err()).Err()
	case msg, ok := <-s.answers:
		if !ok {
			return nil, s.status
		}
		return msg, nil
	}
}
