// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// The log factory that a worker task installs saves the stream file of an
// agent.run step at its coordinator, next to the step's stdout log, as it
// streams the stdout log: each save adds its record after the earlier ones,
// a stream cut in the middle or an acknowledgment lost after the write is
// sent again at the same offsets, so the record is in the file once, and a
// record larger than the buffer of a step log arrives whole. A coordinator
// that keeps no logs fails the save.
func TestRemoteReporterSavesAgentStream(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	coord := &handlerCoordinator{handler: coordinator.NewHandler(coordinator.HandlerConfig{LogDir: logDir})}
	var logs runtime.LogWriterFactory = newRemoteRunReporter(coord.client(), "worker-1", remoteRunMetadata{
		dagRunID: "run-1", dagName: "release", attemptID: "attempt-1",
	}, serviceregistry.HostInfo{})
	saver, ok := logs.(runtime.AgentStreamSaver)
	require.True(t, ok, "the factory of a worker task keeps stream files")
	file := filepath.Join(logDir, "release", "run-1", "attempt-1", "review.stdout.log.stream.jsonl")
	var want string
	save := func(record string) {
		t.Helper()
		require.NoError(t, saver.SaveAgentStream(context.Background(), "review", strings.NewReader(record)))
		want += record
		assert.Equal(t, want, readText(t, file))
	}

	save("{\"n\":1}\n")
	save("{\"n\":2}\n")
	coord.cutSends.Store(1)
	save("{\"n\":3}\n")
	coord.loseAcks.Store(1)
	save("{\"n\":4}\n")

	large := bytes.Repeat([]byte("x"), 17<<20)
	large[len(large)-1] = '\n'
	require.NoError(t, saver.SaveAgentStream(context.Background(), "review", bytes.NewReader(large)))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Len(t, data, len(want)+len(large))
	assert.True(t, bytes.Equal(large, data[len(want):]), "the large record arrives whole")

	noLogs := newRemoteRunReporter((&handlerCoordinator{handler: coordinator.NewHandler(coordinator.HandlerConfig{})}).client(),
		"worker-1", remoteRunMetadata{dagRunID: "run-1", dagName: "release", attemptID: "attempt-1"}, serviceregistry.HostInfo{})
	err = noLogs.SaveAgentStream(context.Background(), "review", strings.NewReader("{}\n"))
	require.ErrorContains(t, err, "the coordinator keeps no logs of this run")
}

// A record above the buffer of a step log whose acknowledgment is lost loses
// its oldest bytes, as stdout does in an outage, and fails its save. The
// saves of the step send no final chunk: the writer that the step's logs made
// sends one when they close, which ends the file at the last record, so no
// byte of the first stream stays after the short record that follows.
func TestRemoteReporterAgentStreamAfterLostAckAboveCap(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	coord := &handlerCoordinator{handler: coordinator.NewHandler(coordinator.HandlerConfig{LogDir: logDir})}
	reporter := newRemoteRunReporter(coord.client(), "worker-1", remoteRunMetadata{
		dagRunID: "run-1", dagName: "release", attemptID: "attempt-1",
	}, serviceregistry.HostInfo{})
	file := filepath.Join(logDir, "release", "run-1", "attempt-1", "review.stdout.log.stream.jsonl")
	// The step's logs make the writer when the step starts.
	writer := reporter.NewStepWriter(context.Background(), "review", runctx.StreamTypeAgentStream)

	large := bytes.Repeat([]byte("x"), 17<<20)
	large[len(large)-1] = '\n'
	coord.loseAcks.Store(1)
	err := reporter.SaveAgentStream(context.Background(), "review", bytes.NewReader(large))
	require.ErrorContains(t, err, "part of the stream was dropped")

	short := "{\"n\":2}\n"
	require.NoError(t, reporter.SaveAgentStream(context.Background(), "review", strings.NewReader(short)))
	// The step's logs close after its last execution.
	require.NoError(t, writer.Close())
	assert.Equal(t, string(large[1<<20:])+short, readText(t, file))
}

// A save of one step does not wait for a save of another step that its
// coordinator holds.
func TestRemoteReporterAgentStreamStepsApart(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	coord := &handlerCoordinator{handler: coordinator.NewHandler(coordinator.HandlerConfig{LogDir: logDir})}
	coord.hold = func(chunk *coordinatorv1.LogChunk) {
		if chunk.StepName == "slow" {
			once.Do(func() {
				close(held)
				<-release
			})
		}
	}
	reporter := newRemoteRunReporter(coord.client(), "worker-1", remoteRunMetadata{
		dagRunID: "run-1", dagName: "release", attemptID: "attempt-1",
	}, serviceregistry.HostInfo{})

	slow := make(chan error, 1)
	go func() { slow <- reporter.SaveAgentStream(context.Background(), "slow", strings.NewReader("{}\n")) }()
	<-held
	fast := make(chan error, 1)
	go func() { fast <- reporter.SaveAgentStream(context.Background(), "fast", strings.NewReader("{}\n")) }()
	select {
	case err := <-fast:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the save of one step waits for the save of another")
	}
	close(release)
	require.NoError(t, <-slow)
	assert.Equal(t, "{}\n", readText(t, filepath.Join(logDir, "release", "run-1", "attempt-1", "fast.stdout.log.stream.jsonl")))
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// handlerCoordinator serves the log streams of a worker with handler in this
// process. It can cut the next cutSends streams at a send, lose the
// acknowledgment of the next loseAcks streams after handler answered, and
// hold a chunk before handler gets it.
type handlerCoordinator struct {
	handler  *coordinator.Handler
	cutSends atomic.Int32
	loseAcks atomic.Int32
	hold     func(*coordinatorv1.LogChunk)
}

func (c *handlerCoordinator) client() *mockRemoteCoordinatorClient {
	client := newMockRemoteCoordinatorClient()
	client.StreamLogsFunc = func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
		return newHandlerStream(ctx, c), nil
	}
	return client
}

// handlerStream is one log stream to the handler of a handlerCoordinator. As
// on gRPC, a send is buffered and does not see the end of the stream, a cut
// ends the stream on both sides with io.EOF at the send, and CloseAndRecv
// gives the outcome.
type handlerStream struct {
	grpc.ClientStream
	coord     *handlerCoordinator
	ctx       context.Context
	cancel    context.CancelFunc
	chunks    chan *coordinatorv1.LogChunk
	closeOnce sync.Once
	done      chan struct{}
	resp      *coordinatorv1.StreamLogsResponse
	err       error
	cut       bool
}

func newHandlerStream(ctx context.Context, coord *handlerCoordinator) *handlerStream {
	ctx, cancel := context.WithCancel(ctx)
	s := &handlerStream{coord: coord, ctx: ctx, cancel: cancel, chunks: make(chan *coordinatorv1.LogChunk, 64), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		s.err = coord.handler.StreamLogs(handlerServer{s})
	}()
	return s
}

func (s *handlerStream) Send(chunk *coordinatorv1.LogChunk) error {
	if s.coord.cutSends.Add(-1) >= 0 {
		s.cut = true
		s.cancel()
		<-s.done
		return io.EOF
	}
	if s.coord.hold != nil {
		s.coord.hold(chunk)
	}
	select {
	case s.chunks <- proto.Clone(chunk).(*coordinatorv1.LogChunk):
	case <-s.done:
	}
	return nil
}

func (s *handlerStream) CloseAndRecv() (*coordinatorv1.StreamLogsResponse, error) {
	s.closeOnce.Do(func() { close(s.chunks) })
	<-s.done
	switch {
	case s.cut:
		return nil, status.Error(codes.Unavailable, "the stream was cut")
	case s.err == nil && s.coord.loseAcks.Add(-1) >= 0:
		return nil, status.Error(codes.Unavailable, "the acknowledgment was lost")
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

func (handlerServer) Context() context.Context     { return context.Background() }
func (handlerServer) SetHeader(metadata.MD) error  { return nil }
func (handlerServer) SendHeader(metadata.MD) error { return nil }
func (handlerServer) SetTrailer(metadata.MD)       {}
func (handlerServer) SendMsg(any) error            { return nil }
func (handlerServer) RecvMsg(any) error            { return nil }
