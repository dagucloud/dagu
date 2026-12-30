// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"

	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/llm"
)

// localWorkerID is the worker ID of the audit line of a local run.
const localWorkerID = "local"

// errStreamEnded ends the body of an answer whose call the gateway ended. The
// transport's Failure gives the reason.
var errStreamEnded = errors.New("the model gateway ended the answer")

// answerText is the message of each reason that a provider's answer gives.
var answerText = map[Reason]string{
	ReasonKeyRejected:   "the provider rejected the key; a manager can rotate it on the Connections page",
	ReasonModelUnknown:  "the provider does not know the model (404)",
	ReasonRateLimited:   "the provider limited the rate of requests (429)",
	ReasonProviderError: "the provider answered with an error status",
}

// Doer carries one request of a step to a gateway and streams its answer to
// sink, with the results of Gateway.Do. *Gateway serves it in the process;
// a worker serves it over the coordinator's relay stream.
type Doer interface {
	Do(ctx context.Context, req Request, sink ResponseSink) (answer Reason, failure *Failure)
}

var _ Doer = (*Gateway)(nil)

// admitKey is the key of the context value that holds the Admit of a
// request.
type admitKey struct{}

// withAdmit returns ctx with admit as the Admit of the request it carries.
func withAdmit(ctx context.Context, admit func(body []byte) *Failure) context.Context {
	return context.WithValue(ctx, admitKey{}, admit)
}

// admitOf returns the Admit that ctx carries, or nil.
func admitOf(ctx context.Context) func(body []byte) *Failure {
	admit, _ := ctx.Value(admitKey{}).(func(body []byte) *Failure)
	return admit
}

// Local is the gateway of a local run (Spec 094, "Local Mode"): the process
// of the run is the gateway, and its steps send their requests to it with no
// relay.
type Local struct {
	gateway *Gateway
	runID   string
	dagName string
}

// NewLocal returns the gateway of the run runID of the DAG dagName.
func NewLocal(gateway *Gateway, runID, dagName string) *Local {
	return &Local{gateway: gateway, runID: runID, dagName: dagName}
}

// Transport returns the transport of the requests that step sends to conn
// in protocol. The host of a request's URL is ignored: the gateway sends it
// to the base URL of the protocol. Each refused request, and each answer that
// gives the attempt a reason, writes one line to stepLog.
func (l *Local) Transport(step string, conn *connection.Connection, protocol connection.Protocol, stepLog io.Writer) *Transport {
	return NewTransport(l.gateway, Subject{
		RunID: l.runID, DAGName: l.dagName, StepName: step,
		WorkerID: localWorkerID, AttemptKey: l.runID,
	}, conn, protocol, stepLog)
}

// NewTransport returns the transport of the requests that the step of
// subject sends to conn in protocol through gateway. Each refused request,
// and each answer that gives the attempt a reason, writes one line to
// stepLog.
func NewTransport(gateway Doer, subject Subject, conn *connection.Connection, protocol connection.Protocol, stepLog io.Writer) *Transport {
	return &Transport{gateway: gateway, subject: subject, conn: conn, protocol: protocol, stepLog: stepLog}
}

// Transport is an http.RoundTripper that hands each request of a step to the
// gateway in the process. The step's requests carry no key, and its answers
// hold none.
type Transport struct {
	gateway  Doer
	subject  Subject
	conn     *connection.Connection
	protocol connection.Protocol
	stepLog  io.Writer
	// last is the reason of the latest request, or nil.
	last atomic.Pointer[Failure]
}

var _ http.RoundTripper = (*Transport)(nil)

// Failure returns the refusal or the failure of the latest request, or the
// reason that its answer gave the attempt, or nil.
func (t *Transport) Failure() error {
	f := t.last.Load()
	if f == nil {
		// A nil *Failure would be a non-nil error.
		return nil
	}
	return f
}

// RoundTrip returns the answer once its head arrives, and streams its body.
// A refusal before the head is an answer in the error format of the
// protocol. Closing the body ends the call to the provider.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	var body io.Reader
	contentLength := req.ContentLength
	if req.Body != nil {
		body = req.Body
		// A body of length 0 is one of unknown length.
		if contentLength == 0 {
			contentLength = -1
		}
	}
	reader, writer := io.Pipe()
	sink := &pipeSink{writer: writer, head: make(chan responseHead, 1)}
	done := make(chan *Failure, 1)
	// recorded closes once Failure gives this request's reason.
	recorded := make(chan struct{})
	go func() {
		if req.Body != nil {
			defer func() { _ = req.Body.Close() }()
		}
		answer, failure := t.gateway.Do(ctx, Request{
			Subject: t.subject, Connection: t.conn, Protocol: t.protocol,
			Method: req.Method, Path: req.URL.Path, RawQuery: req.URL.RawQuery,
			Header: req.Header, ContentLength: contentLength, Body: body,
			Admit: admitOf(req.Context()),
		}, sink)
		t.record(req, answer, failure)
		close(recorded)
		switch {
		case failure == nil:
			_ = writer.Close()
		case retryable[failure.Reason]:
			_ = writer.CloseWithError(errStreamEnded)
		default:
			// As x-should-retry: false does for a refusal, the error tells the
			// client that no later request can pass.
			_ = writer.CloseWithError(fmt.Errorf("%w: %w", errStreamEnded, llm.ErrNoRetry))
		}
		done <- failure
	}()

	select {
	case head := <-sink.head:
		return t.response(req, head, &streamBody{reader: reader, cancel: cancel, recorded: recorded}), nil
	case failure := <-done:
		// The head goes to its channel before Do returns.
		select {
		case head := <-sink.head:
			return t.response(req, head, &streamBody{reader: reader, cancel: cancel, recorded: recorded}), nil
		default:
		}
		cancel()
		if failure == nil || failure.Reason == ReasonCanceled {
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			return nil, errStreamEnded
		}
		status, header, data := refusal(t.protocol, failure)
		resp := t.response(req, responseHead{status: status, header: header}, io.NopCloser(bytes.NewReader(data)))
		resp.ContentLength = int64(len(data))
		return resp, nil
	}
}

func (t *Transport) response(req *http.Request, head responseHead, body io.ReadCloser) *http.Response {
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", head.status, http.StatusText(head.status)),
		StatusCode:    head.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        head.header,
		Body:          body,
		ContentLength: -1,
		Request:       req,
	}
}

// record keeps the reason of a request, and writes it to the step log.
func (t *Transport) record(req *http.Request, answer Reason, failure *Failure) {
	// A client that stops reading an answer keeps the answer's reason.
	if answer != "" && (failure == nil || failure.Reason == ReasonCanceled) {
		failure = &Failure{Reason: answer, Message: answerText[answer]}
	}
	if failure == nil || failure.Reason == ReasonCanceled {
		t.last.Store(nil)
		return
	}
	t.last.Store(failure)
	writeRefusalLine(t.stepLog, req.Method, req.URL.Path, failure)
}

// responseHead is the status and the headers of an answer.
type responseHead struct {
	status int
	header http.Header
}

// pipeSink passes an answer to the reader of a pipe. A write waits for the
// reader, so a client that reads slowly makes the gateway read the provider
// slowly.
type pipeSink struct {
	writer *io.PipeWriter
	head   chan responseHead
}

func (s *pipeSink) Head(_ context.Context, status int, header http.Header) error {
	s.head <- responseHead{status: status, header: header}
	return nil
}

func (s *pipeSink) Write(ctx context.Context, chunk []byte) error {
	stop := context.AfterFunc(ctx, func() { _ = s.writer.CloseWithError(errStreamEnded) })
	_, err := s.writer.Write(chunk)
	if !stop() {
		return ctx.Err()
	}
	return err
}

// streamBody is the body of an answer. Closing it ends the call to the
// provider. A read that ends the body waits until the request's reason is
// recorded, so a client that reads Failure after the error gets this
// request's reason.
type streamBody struct {
	reader   *io.PipeReader
	cancel   context.CancelFunc
	recorded <-chan struct{}
}

func (b *streamBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if err != nil {
		<-b.recorded
	}
	return n, err
}

func (b *streamBody) Close() error {
	b.cancel()
	return b.reader.Close()
}
