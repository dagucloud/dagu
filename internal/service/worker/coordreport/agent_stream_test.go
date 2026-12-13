// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordreport_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/worker/coordreport"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// The stream file of an agent.run step on a worker reaches the coordinator's
// handler next to the step's stdout log. Each record follows the earlier ones
// of the attempt; a send that the coordinator drops starts over; a record
// that fails leaves the file as the earlier records left it, and the next
// record follows them; a coordinator that keeps no logs fails the save.
func TestSaveAgentStream(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	handler := coordinator.NewHandler(coordinator.HandlerConfig{LogDir: logDir})
	// The coordinator ends the stream of a record at its final chunk with
	// failCode, for the next failLeft records. A final chunk alone, with
	// sequence 1, always passes.
	var failCode, failLeft atomic.Int32
	streamer := newHandlerStreamer(handler, func(chunk *coordinatorv1.LogChunk) error {
		if chunk.IsFinal && chunk.Sequence > 1 && failLeft.Add(-1) >= 0 {
			return status.Error(codes.Code(failCode.Load()), "the coordinator ended the stream")
		}
		return nil
	})
	file := filepath.Join(logDir, "release", "run-1", "attempt-1", "review.stdout.log.stream.jsonl")
	save := func(record string) error {
		return streamer.SaveAgentStream(context.Background(), "review", strings.NewReader(record))
	}

	require.NoError(t, save("{\"n\":1}\n"))
	require.NoError(t, save("{\"n\":2}\n"))
	assert.Equal(t, "{\"n\":1}\n{\"n\":2}\n", readFile(t, file))

	// The send starts over after the coordinator dropped it once.
	failCode.Store(int32(codes.Unavailable))
	failLeft.Store(1)
	require.NoError(t, save("{\"n\":3}\n"))
	assert.Equal(t, "{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n", readFile(t, file))

	// The data of the record reaches the file before its final chunk fails.
	failCode.Store(int32(codes.Internal))
	failLeft.Store(1)
	require.Error(t, save("{\"n\":4,\"partial\":true}\n"))
	assert.Equal(t, "{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n", readFile(t, file), "a failed record leaves the file as it was")

	require.NoError(t, save("{\"n\":5}\n"))
	assert.Equal(t, "{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n{\"n\":5}\n", readFile(t, file))

	noLogs := newHandlerStreamer(coordinator.NewHandler(coordinator.HandlerConfig{}), nil)
	err := noLogs.SaveAgentStream(context.Background(), "review", strings.NewReader("{}\n"))
	require.ErrorContains(t, err, "the coordinator keeps no logs of this run")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// newHandlerStreamer returns the log streamer of the attempt attempt-1 of the
// run run-1 of release, whose streams reach handler. fail, when set, can
// refuse each chunk that the worker sends.
func newHandlerStreamer(handler *coordinator.Handler, fail func(*coordinatorv1.LogChunk) error) *coordreport.LogStreamer {
	client := &logStreamerMockClient{
		streamLogsFunc: func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return newHandlerStream(ctx, handler, fail), nil
		},
	}
	return coordreport.NewLogStreamer(client, "worker-1", "run-1", "release", "attempt-1", ir.DAGRunRef{})
}

// handlerStream is a log stream from a worker to handler in this process. A
// refused chunk ends the stream on both sides, as gRPC ends it: the send gets
// io.EOF and CloseAndRecv the error.
type handlerStream struct {
	grpc.ClientStream
	ctx    context.Context
	cancel context.CancelFunc
	fail   func(*coordinatorv1.LogChunk) error
	// failed is the error of the refused chunk that ended the stream.
	failed error
	chunks chan *coordinatorv1.LogChunk
	done   chan struct{}
	resp   *coordinatorv1.StreamLogsResponse
	err    error
}

func newHandlerStream(ctx context.Context, handler *coordinator.Handler, fail func(*coordinatorv1.LogChunk) error) *handlerStream {
	ctx, cancel := context.WithCancel(ctx)
	s := &handlerStream{ctx: ctx, cancel: cancel, fail: fail, chunks: make(chan *coordinatorv1.LogChunk), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		s.err = handler.StreamLogs(handlerServer{s})
	}()
	return s
}

func (s *handlerStream) Send(chunk *coordinatorv1.LogChunk) error {
	if s.fail != nil {
		if err := s.fail(chunk); err != nil {
			s.failed = err
			s.cancel()
			<-s.done
			return io.EOF
		}
	}
	select {
	case s.chunks <- proto.Clone(chunk).(*coordinatorv1.LogChunk):
		return nil
	case <-s.done:
		return io.EOF
	}
}

func (s *handlerStream) CloseAndRecv() (*coordinatorv1.StreamLogsResponse, error) {
	select {
	case <-s.done:
	default:
		close(s.chunks)
		<-s.done
	}
	if s.failed != nil {
		return nil, s.failed
	}
	return s.resp, s.err
}

// handlerServer is the coordinator's side of a handlerStream.
type handlerServer struct{ s *handlerStream }

func (h handlerServer) Recv() (*coordinatorv1.LogChunk, error) {
	select {
	case chunk, ok := <-h.s.chunks:
		if !ok {
			return nil, io.EOF
		}
		return chunk, nil
	case <-h.s.ctx.Done():
		return nil, h.s.ctx.Err()
	}
}

func (h handlerServer) SendAndClose(resp *coordinatorv1.StreamLogsResponse) error {
	h.s.resp = resp
	return nil
}

func (h handlerServer) Context() context.Context   { return context.Background() }
func (handlerServer) SetHeader(metadata.MD) error  { return nil }
func (handlerServer) SendHeader(metadata.MD) error { return nil }
func (handlerServer) SetTrailer(metadata.MD)       {}
func (handlerServer) SendMsg(any) error            { return nil }
func (handlerServer) RecvMsg(any) error            { return nil }
