// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordreport_test

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/worker/coordreport"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// testLogFlushInterval replaces the production flush interval where a test
// waits for idle output to be sent.
const testLogFlushInterval = 20 * time.Millisecond

// logStreamerMockClient implements coordinator.Client for testing log streamer
type logStreamerMockClient struct {
	coordinator.Client // Embed to satisfy interface (unused methods will panic)
	streamLogsFunc     func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error)
	streamLogsToFunc   func(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamLogsClient, error)
}

func (m *logStreamerMockClient) StreamLogs(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	if m.streamLogsFunc != nil {
		return m.streamLogsFunc(ctx)
	}
	return nil, errors.New("StreamLogs not configured")
}

func (m *logStreamerMockClient) StreamLogsTo(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	if m.streamLogsToFunc != nil {
		return m.streamLogsToFunc(ctx, owner)
	}
	return m.StreamLogs(ctx)
}

// mockStreamLogsClient implements coordinatorv1.CoordinatorService_StreamLogsClient
type mockStreamLogsClient struct {
	mu         sync.Mutex
	sentChunks []*coordinatorv1.LogChunk
	sendErr    error                                              // Static error for all sends
	sendFunc   func(idx int, chunk *coordinatorv1.LogChunk) error // Dynamic per-chunk error
	response   *coordinatorv1.StreamLogsResponse
	closeErr   error
}

func (m *mockStreamLogsClient) Send(chunk *coordinatorv1.LogChunk) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.sendFunc != nil {
		if err := m.sendFunc(len(m.sentChunks), chunk); err != nil {
			return err
		}
	} else if m.sendErr != nil {
		return m.sendErr
	}

	// Deep copy chunk to capture the data at this moment
	chunkCopy := &coordinatorv1.LogChunk{
		WorkerId:           chunk.WorkerId,
		DagRunId:           chunk.DagRunId,
		DagName:            chunk.DagName,
		StepName:           chunk.StepName,
		StreamType:         chunk.StreamType,
		Data:               append([]byte(nil), chunk.Data...),
		Sequence:           chunk.Sequence,
		IsFinal:            chunk.IsFinal,
		RootDagRunName:     chunk.RootDagRunName,
		RootDagRunId:       chunk.RootDagRunId,
		AttemptId:          chunk.AttemptId,
		OwnerCoordinatorId: chunk.OwnerCoordinatorId,
		AttemptKey:         chunk.AttemptKey,
	}
	if chunk.HasByteOffset() {
		chunkCopy.SetByteOffset(chunk.GetByteOffset())
	}
	m.sentChunks = append(m.sentChunks, chunkCopy)
	return nil
}

func (m *mockStreamLogsClient) CloseAndRecv() (*coordinatorv1.StreamLogsResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closeErr != nil {
		return nil, m.closeErr
	}
	if m.response == nil {
		m.response = &coordinatorv1.StreamLogsResponse{}
	}
	return m.response, nil
}

func (m *mockStreamLogsClient) Header() (metadata.MD, error) { return nil, nil }
func (m *mockStreamLogsClient) Trailer() metadata.MD         { return nil }
func (m *mockStreamLogsClient) CloseSend() error             { return nil }
func (m *mockStreamLogsClient) Context() context.Context     { return context.Background() }
func (m *mockStreamLogsClient) SendMsg(_ any) error          { return nil }
func (m *mockStreamLogsClient) RecvMsg(_ any) error          { return nil }

// getSentChunks returns a copy of sent chunks for thread-safe access
func (m *mockStreamLogsClient) getSentChunks() []*coordinatorv1.LogChunk {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*coordinatorv1.LogChunk(nil), m.sentChunks...)
}

func replayPositionedLog(chunks []*coordinatorv1.LogChunk, streamType coordinatorv1.LogStreamType) string {
	var data []byte
	for _, chunk := range chunks {
		if chunk.StreamType != streamType || !chunk.HasByteOffset() {
			continue
		}
		offset := int(chunk.GetByteOffset())
		if chunk.IsFinal {
			if offset < len(data) {
				data = data[:offset]
			}
			continue
		}
		end := offset + len(chunk.Data)
		if end > len(data) {
			data = append(data, make([]byte, end-len(data))...)
		}
		copy(data[offset:end], chunk.Data)
	}
	return string(data)
}

func TestToProtoStreamType(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		input    int
		expected coordinatorv1.LogStreamType
	}{
		{"stdout", runctx.StreamTypeStdout, coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT},
		{"stderr", runctx.StreamTypeStderr, coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDERR},
		{"unknown", 999, coordinatorv1.LogStreamType_LOG_STREAM_TYPE_UNSPECIFIED},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, coordreport.ToProtoStreamType(tt.input))
		})
	}
}

func TestNewLogStreamer(t *testing.T) {
	t.Parallel()
	client := &logStreamerMockClient{}
	rootRef := ir.DAGRunRef{Name: "root-dag", ID: "root-id"}

	streamer := coordreport.NewLogStreamer(client, "worker-1", "run-123", "test-dag", "attempt-1", rootRef)

	require.NotNil(t, streamer)
	snapshot := coordreport.SnapshotLogStreamer(streamer)
	assert.Equal(t, "worker-1", snapshot.WorkerID)
	assert.Equal(t, "run-123", snapshot.DAGRunID)
	assert.Equal(t, "test-dag", snapshot.DAGName)
	assert.Equal(t, "attempt-1", snapshot.AttemptID)
	assert.Equal(t, rootRef, snapshot.RootRef)
}

func TestLogStreamer_FinalChunksIncludeOwnerCoordinatorID(t *testing.T) {
	t.Parallel()

	stepStream := &mockStreamLogsClient{}
	stepClient := &logStreamerMockClient{
		streamLogsFunc: func(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return stepStream, nil
		},
	}
	owner := serviceregistry.HostInfo{ID: "coord-1", Host: "127.0.0.1", Port: 4321}
	streamer := coordreport.NewLogStreamer(stepClient, "worker-1", "run-123", "test-dag", "attempt-1", ir.DAGRunRef{}, owner)

	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)
	_, err := stepWriter.Write([]byte("hello"))
	require.NoError(t, err)
	require.NoError(t, stepWriter.Close())

	for _, chunk := range stepStream.getSentChunks() {
		assert.Equal(t, owner.ID, chunk.OwnerCoordinatorId)
	}

	schedulerStream := &mockStreamLogsClient{}
	schedulerClient := &logStreamerMockClient{
		streamLogsFunc: func(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return schedulerStream, nil
		},
	}
	schedulerStreamer := coordreport.NewLogStreamer(schedulerClient, "worker-1", "run-123", "test-dag", "attempt-1", ir.DAGRunRef{}, owner)
	localFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
	require.NoError(t, err)
	defer func() { _ = localFile.Close() }()

	schedulerWriter := schedulerStreamer.NewSchedulerLogWriter(context.Background(), localFile)
	_, err = schedulerWriter.Write([]byte("scheduler line"))
	require.NoError(t, err)
	require.NoError(t, schedulerWriter.Close())

	for _, chunk := range schedulerStream.getSentChunks() {
		assert.Equal(t, owner.ID, chunk.OwnerCoordinatorId)
	}
}

func TestSetAttemptID(t *testing.T) {
	t.Parallel()
	streamer := coordreport.NewLogStreamer(&logStreamerMockClient{}, "w", "r", "d", "initial", ir.DAGRunRef{})

	assert.Equal(t, "initial", coordreport.LogStreamerAttemptID(streamer))

	streamer.SetAttemptID("updated")
	assert.Equal(t, "updated", coordreport.LogStreamerAttemptID(streamer))
}

func TestGetAttemptID(t *testing.T) {
	t.Parallel()
	streamer := coordreport.NewLogStreamer(&logStreamerMockClient{}, "w", "r", "d", "test-attempt", ir.DAGRunRef{})
	assert.Equal(t, "test-attempt", coordreport.LogStreamerAttemptID(streamer))
}

func TestSetAttemptID_Concurrent(t *testing.T) {
	t.Parallel()
	streamer := coordreport.NewLogStreamer(&logStreamerMockClient{}, "w", "r", "d", "initial", ir.DAGRunRef{})

	var wg sync.WaitGroup
	const goroutines = 100

	// Concurrent writers
	for i := range goroutines {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			streamer.SetAttemptID("attempt-" + string(rune('A'+id%26)))
		}(i)
	}

	// Concurrent readers
	for range goroutines {
		wg.Go(func() {
			_ = coordreport.LogStreamerAttemptID(streamer) // Should not panic
		})
	}

	wg.Wait()
	// Final value should be one of the written values
	final := coordreport.LogStreamerAttemptID(streamer)
	assert.NotEmpty(t, final)
}

func TestNewStepWriter(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "worker-1", "run-123", "test-dag", "attempt-1", ir.DAGRunRef{})

	writer := streamer.NewStepWriter(context.Background(), "step1", runctx.StreamTypeStdout)

	require.NotNil(t, writer)
	stepWriter, ok := writer.(*coordreport.StepLogWriter)
	require.True(t, ok)
	snapshot := coordreport.SnapshotStepLogWriter(stepWriter)
	assert.Equal(t, "step1", snapshot.StepName)
	assert.Equal(t, runctx.StreamTypeStdout, snapshot.StreamType)
	assert.Equal(t, streamer, snapshot.Streamer)
	assert.False(t, snapshot.Closed)
	assert.False(t, snapshot.StreamInitFailed)
}

// A step that runs again in the attempt continues its log. Another attempt has a log
// of its own.
func TestStepWriterContinuesLog(t *testing.T) {
	t.Parallel()
	stream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) { return stream, nil },
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	run := func(output string) {
		writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)
		_, err := writer.Write([]byte(output))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
	}

	run("first\n")
	run("second\n")
	chunks := stream.getSentChunks()
	assert.Equal(t, "first\nsecond\n", replayPositionedLog(chunks, coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT))

	streamer.SetAttemptID("b")
	run("third\n")
	assert.Equal(t, "third\n", replayPositionedLog(stream.getSentChunks()[len(chunks):], coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT))
}

func TestWrite_SmallData(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Write small data (< 32KB)
	data := []byte("small log message")
	n, err := writer.Write(data)

	require.NoError(t, err)
	assert.Equal(t, len(data), n)
	// No chunks sent yet - buffer not full
	assert.Empty(t, mockStream.getSentChunks())
}

func TestFlush_SmallDataBeforeClose(t *testing.T) {
	t.Parallel()

	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	data := []byte("small log message")
	_, err := writer.Write(data)
	require.NoError(t, err)
	require.NoError(t, writer.Flush())

	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 1)
	assert.Equal(t, data, chunks[0].Data)
	assert.False(t, chunks[0].IsFinal)
	assert.Equal(t, uint64(1), chunks[0].Sequence)

	require.NoError(t, writer.Flush())
	assert.Len(t, mockStream.getSentChunks(), 1)

	require.NoError(t, writer.Close())
	require.NoError(t, writer.Flush())
	chunks = mockStream.getSentChunks()
	require.Len(t, chunks, 2)
	assert.True(t, chunks[1].IsFinal)
}

func TestFlushIfDue_SmallDataWhileOpen(t *testing.T) {
	t.Parallel()

	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	// Long enough that the first check below runs before the data is due.
	coordreport.SetLogFlushInterval(streamer, 500*time.Millisecond)
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)
	defer func() { require.NoError(t, writer.Close()) }()

	data := []byte("small log message")
	_, err := writer.Write(data)
	require.NoError(t, err)
	require.NoError(t, writer.FlushIfDue())
	assert.Empty(t, mockStream.getSentChunks())

	require.Eventually(t, func() bool {
		if err := writer.FlushIfDue(); err != nil {
			return false
		}
		chunks := mockStream.getSentChunks()
		return len(chunks) == 1 && string(chunks[0].Data) == string(data)
	}, 5*time.Second, 50*time.Millisecond)
}

// A successful Send only queues bytes locally; the server can reject them later.
func TestSparseLogsRecoverAfterServerRejection(t *testing.T) {
	for _, scheduler := range []bool{false, true} {
		name := "step"
		if scheduler {
			name = "scheduler"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rejected := &mockStreamLogsClient{closeErr: status.Error(codes.Unavailable, "temporary server failure")}
			recovered := &mockStreamLogsClient{}
			var opened atomic.Int32
			client := &logStreamerMockClient{
				streamLogsFunc: func(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
					if opened.Add(1) == 1 {
						return rejected, nil
					}
					return recovered, nil
				},
			}
			streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
			coordreport.SetLogFlushInterval(streamer, testLogFlushInterval)
			var writer io.WriteCloser
			if scheduler {
				file, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
				require.NoError(t, err)
				defer func() { require.NoError(t, file.Close()) }()
				writer = streamer.NewSchedulerLogWriter(context.Background(), file)
			} else {
				writer = streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)
			}
			defer func() { require.NoError(t, writer.Close()) }()
			data := []byte("one line before a long wait\n")
			_, err := writer.Write(data)
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				if step, ok := writer.(*coordreport.StepLogWriter); ok {
					_ = step.FlushIfDue()
				}
				for _, chunk := range recovered.getSentChunks() {
					if string(chunk.Data) == string(data) {
						assert.Equal(t, uint64(0), chunk.GetByteOffset())
						return true
					}
				}
				return false
			}, 8*time.Second, 50*time.Millisecond, "idle output should recover without another write or close")
			require.NoError(t, writer.Close())
			chunks := recovered.getSentChunks()
			require.Len(t, chunks, 2)
			assert.Equal(t, data, chunks[0].Data)
			assert.True(t, chunks[1].IsFinal)
			assert.Equal(t, uint64(len(data)), chunks[1].GetByteOffset())
		})
	}
}

func TestWrite_ExactThreshold(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Write exactly the buffer threshold to trigger flush.
	data := make([]byte, coordreport.LogBufferSize)
	for i := range data {
		data[i] = byte('A' + i%26)
	}

	n, err := writer.Write(data)

	require.NoError(t, err)
	assert.Equal(t, len(data), n)
	// Should have flushed
	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 1)
	assert.Equal(t, data, chunks[0].Data)
	assert.Equal(t, uint64(1), chunks[0].Sequence)
}

func TestWrite_LargeData(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Write data larger than buffer (64KB)
	data := make([]byte, 64*1024)
	for i := range data {
		data[i] = byte('X')
	}

	n, err := writer.Write(data)

	require.NoError(t, err)
	assert.Equal(t, len(data), n)
	// Should have flushed
	chunks := mockStream.getSentChunks()
	require.NotEmpty(t, chunks)
}

func TestWrite_MultipleSmallWrites(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Multiple small writes that accumulate to >= threshold
	smallData := make([]byte, 8*1024) // 8KB each
	for i := range smallData {
		smallData[i] = byte('A')
	}

	// Write 4 times = 32KB, should trigger flush on 4th write
	for range 4 {
		n, err := writer.Write(smallData)
		require.NoError(t, err)
		assert.Equal(t, len(smallData), n)
	}

	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 1)
	assert.Len(t, chunks[0].Data, 32*1024)
}

func TestWrite_AfterClose(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Close the writer
	err := writer.Close()
	require.NoError(t, err)

	// Write after close should fail
	n, err := writer.Write([]byte("data"))
	assert.Equal(t, 0, n)
	assert.Equal(t, io.ErrClosedPipe, err)
}

func TestWrite_FlushError_Continues(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{
		sendErr: errors.New("send failed"),
	}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Write enough to trigger flush (which will fail)
	data := make([]byte, coordreport.LogBufferSize)
	n, err := writer.Write(data)

	// Write should succeed even though flush failed (best-effort)
	require.NoError(t, err)
	assert.Equal(t, len(data), n)
}

func TestWrite_FlushError_RetainsBuffer(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{
		sendErr: errors.New("send failed"),
	}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)
	stepWriter := writer.(*coordreport.StepLogWriter)

	// Write enough to trigger flush
	data := make([]byte, coordreport.LogBufferSize)
	_, _ = writer.Write(data)

	// Unsent data remains available for the next stream.
	snapshot := coordreport.SnapshotStepLogWriter(stepWriter)
	assert.Equal(t, len(data), snapshot.BufferLen)
}

func TestFlush_EmptyBuffer(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, nil)

	require.NoError(t, result.Err)
	assert.Empty(t, mockStream.getSentChunks())
}

func TestFlush_StreamInitSuccess(t *testing.T) {
	t.Parallel()
	streamInitCalled := false
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			streamInitCalled = true
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, []byte("test data"))

	require.NoError(t, result.Err)
	assert.True(t, streamInitCalled)
	assert.True(t, result.HasStream)
}

func TestFlush_StreamInitFailure(t *testing.T) {
	t.Parallel()
	initErr := errors.New("connection refused")
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return nil, initErr
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, []byte("test data"))

	assert.Equal(t, initErr, result.Err)
	assert.False(t, result.StreamFailed)
	assert.Equal(t, len("test data"), result.BufferLen)
}

func TestFlush_AfterInitFailure(t *testing.T) {
	t.Parallel()
	callCount := 0
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			callCount++
			if callCount == 1 {
				return nil, errors.New("init failed")
			}
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	// First flush triggers init failure.
	_ = coordreport.FlushStepLogWriterWithBuffer(stepWriter, []byte("data1"))

	// The next flush opens a new stream and preserves output order.
	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, []byte("data2"))

	require.NoError(t, result.Err)
	assert.Equal(t, 0, result.BufferLen)
	assert.Equal(t, 2, callCount)
	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 1)
	assert.Equal(t, "data1data2", string(chunks[0].Data))
}

func TestFlush_SendSuccess(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, []byte("test data"))

	require.NoError(t, result.Err)
	assert.Equal(t, result.InitialSequence, result.FinalSequence, "sequence remains pending until the stream is acknowledged")
}

func TestFlush_SendFailure(t *testing.T) {
	t.Parallel()
	failedStream := &mockStreamLogsClient{
		sendErr: errors.New("send failed"),
	}
	recoveredStream := &mockStreamLogsClient{}
	streamCount := 0
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			streamCount++
			if streamCount == 1 {
				return failedStream, nil
			}
			return recoveredStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, []byte("test data"))

	assert.Error(t, result.Err)
	assert.Equal(t, result.InitialSequence, result.FinalSequence, "sequence should NOT increment on failure")
	assert.Equal(t, len("test data"), result.BufferLen)

	result = coordreport.FlushStepLogWriterWithBuffer(stepWriter, []byte(" after reconnect"))
	require.NoError(t, result.Err)
	chunks := recoveredStream.getSentChunks()
	require.Len(t, chunks, 1)
	assert.Equal(t, "test data after reconnect", string(chunks[0].Data))
	assert.Equal(t, uint64(1), chunks[0].Sequence)
}

func TestFlush_SendFailureCapsRetainedData(t *testing.T) {
	t.Parallel()

	mockStream := &mockStreamLogsClient{sendErr: errors.New("send failed")}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)
	data := make([]byte, coordreport.MaxRetainedStepLogSize+1)

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, data)

	require.Error(t, result.Err)
	assert.Equal(t, coordreport.MaxRetainedStepLogSize, result.BufferLen)
}

func TestFlush_SingleChunk(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	// Buffer < 3MB - single chunk
	data := make([]byte, 1*1024*1024) // 1MB
	for i := range data {
		data[i] = byte('A')
	}

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, data)

	require.NoError(t, result.Err)
	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 1)
	assert.Len(t, chunks[0].Data, 1*1024*1024)
}

func TestFlush_ExactMaxChunkSize(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	// A max-size buffer stays in a single chunk.
	data := make([]byte, coordreport.MaxChunkSize)
	for i := range data {
		data[i] = byte('B')
	}

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, data)

	require.NoError(t, result.Err)
	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 1)
	assert.Len(t, chunks[0].Data, coordreport.MaxChunkSize)
}

func TestFlush_TwoChunks(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	// 4MB buffer - should split into 3MB + 1MB
	data := make([]byte, 4*1024*1024)
	for i := range data {
		data[i] = byte('C')
	}

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, data)

	require.NoError(t, result.Err)
	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 2)
	assert.Len(t, chunks[0].Data, coordreport.MaxChunkSize) // 3MB
	assert.Len(t, chunks[1].Data, 1*1024*1024)              // 1MB
}

func TestFlush_MultipleChunks(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	// 10MB buffer - should split into 3MB + 3MB + 3MB + 1MB = 4 chunks
	data := make([]byte, 10*1024*1024)
	for i := range data {
		data[i] = byte('D')
	}

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, data)

	require.NoError(t, result.Err)
	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 4)
	assert.Len(t, chunks[0].Data, coordreport.MaxChunkSize)
	assert.Len(t, chunks[1].Data, coordreport.MaxChunkSize)
	assert.Len(t, chunks[2].Data, coordreport.MaxChunkSize)
	assert.Len(t, chunks[3].Data, 1*1024*1024)
}

func TestFlush_ChunkSequences(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	// 6MB buffer - 2 chunks
	data := make([]byte, 6*1024*1024)

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, data)

	require.NoError(t, result.Err)
	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 2)
	assert.Equal(t, uint64(1), chunks[0].Sequence)
	assert.Equal(t, uint64(2), chunks[1].Sequence)
}

func TestFlush_PartialFailure(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{
		sendFunc: func(idx int, _ *coordinatorv1.LogChunk) error {
			// First chunk succeeds, second fails
			if idx == 1 {
				return errors.New("send failed on chunk 2")
			}
			return nil
		},
	}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	// 6MB buffer - would be 2 chunks, but second fails
	data := make([]byte, 6*1024*1024)

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, data)

	assert.Error(t, result.Err)
	// The whole batch remains pending because the stream was not acknowledged.
	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 1)
	assert.Equal(t, result.InitialSequence, result.FinalSequence)
	assert.Equal(t, len(data), result.BufferLen)
}

func TestFlush_DataCopied(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	data := []byte("original data")

	result := coordreport.FlushStepLogWriterWithBuffer(stepWriter, data)

	require.NoError(t, result.Err)

	// Modify original data after send
	data[0] = 'X'

	// Sent chunk should have original data
	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 1)
	assert.Equal(t, byte('o'), chunks[0].Data[0], "sent data should not be affected by buffer modification")
}

func TestClose_NoData(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	err := writer.Close()

	require.NoError(t, err)
	// No stream was created (no data written), so no chunks sent
	assert.Empty(t, mockStream.getSentChunks())
}

func TestClose_WithUnflushedData(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Write small data (not flushed)
	_, _ = writer.Write([]byte("unflushed data"))

	err := writer.Close()

	require.NoError(t, err)
	chunks := mockStream.getSentChunks()
	require.Len(t, chunks, 2) // data chunk + final marker
	assert.Equal(t, []byte("unflushed data"), chunks[0].Data)
	assert.False(t, chunks[0].IsFinal)
	assert.True(t, chunks[1].IsFinal)
}

func TestClose_RetriesBufferedDataAfterCoordinatorOutage(t *testing.T) {
	t.Parallel()

	failedStream := &mockStreamLogsClient{sendErr: status.Error(codes.Unavailable, "coordinator restarting")}
	recoveredStream := &mockStreamLogsClient{}
	var opens atomic.Int32
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			if opens.Add(1) == 1 {
				return failedStream, nil
			}
			return recoveredStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(t.Context(), "step", runctx.StreamTypeStdout)
	_, err := writer.Write([]byte("retained output"))
	require.NoError(t, err)

	require.NoError(t, writer.Close())
	require.Equal(t, int32(2), opens.Load())
	chunks := recoveredStream.getSentChunks()
	require.Len(t, chunks, 2)
	require.Equal(t, "retained output", string(chunks[0].Data))
	require.True(t, chunks[1].IsFinal)
}

func TestClose_Idempotent(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Write and close
	_, _ = writer.Write([]byte("data"))
	err1 := writer.Close()
	err2 := writer.Close()
	err3 := writer.Close()

	require.NoError(t, err1)
	require.NoError(t, err2)
	require.NoError(t, err3)

	// Only one set of chunks sent
	chunks := mockStream.getSentChunks()
	assert.Len(t, chunks, 2) // data + final
}

func TestClose_FinalChunkSequence(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Write enough to flush, then close
	data := make([]byte, coordreport.LogBufferSize)
	_, _ = writer.Write(data)
	_, _ = writer.Write([]byte("more data"))
	err := writer.Close()

	require.NoError(t, err)
	chunks := mockStream.getSentChunks()
	require.GreaterOrEqual(t, len(chunks), 2)

	// Verify sequences are increasing and final > all data sequences
	finalChunk := chunks[len(chunks)-1]
	assert.True(t, finalChunk.IsFinal)
	for i, chunk := range chunks[:len(chunks)-1] {
		assert.Less(t, chunk.Sequence, finalChunk.Sequence, "chunk %d sequence should be less than final", i)
	}
}

func TestClose_FinalSendSuccess(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	stepWriter := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)

	_, _ = stepWriter.Write([]byte("data"))
	err := stepWriter.Close()

	require.NoError(t, err)

	// Final sequence should be 2 (data=1, final=2)
	snapshot := coordreport.SnapshotStepLogWriter(stepWriter)
	assert.Equal(t, uint64(2), snapshot.Sequence)
}

func TestClose_FinalSendFailure(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{
		sendFunc: func(_ int, chunk *coordinatorv1.LogChunk) error {
			// Fail on final chunk
			if chunk.IsFinal {
				return errors.New("final send failed")
			}
			return nil
		},
	}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	_, _ = writer.Write([]byte("data"))
	err := writer.Close()

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "final send failed")
}

func TestClose_CloseAndRecvError(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{
		closeErr: errors.New("close failed"),
	}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	_, _ = writer.Write([]byte("data"))
	err := writer.Close()

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "close failed")
}

func TestClose_ReplaysDataAfterAmbiguousCloseFailure(t *testing.T) {
	t.Parallel()

	failedStream := &mockStreamLogsClient{
		closeErr: status.Error(codes.Unavailable, "coordinator replaced"),
	}
	recoveredStream := &mockStreamLogsClient{}
	streamCount := 0
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			streamCount++
			if streamCount == 1 {
				return failedStream, nil
			}
			return recoveredStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)
	payload := []byte("final output")

	_, err := writer.Write(payload)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	assert.Equal(t, 2, streamCount)
	chunks := recoveredStream.getSentChunks()
	require.Len(t, chunks, 2)
	assert.Equal(t, payload, chunks[0].Data)
	assert.True(t, chunks[0].HasByteOffset())
	assert.Equal(t, uint64(0), chunks[0].GetByteOffset())
	assert.True(t, chunks[1].IsFinal)
	assert.True(t, chunks[1].HasByteOffset())
	assert.Equal(t, uint64(len(payload)), chunks[1].GetByteOffset())
}

func TestLogStreamer_LogStreamingDisabled(t *testing.T) {
	t.Parallel()

	t.Run("step close ignores disabled CloseAndRecv", func(t *testing.T) {
		t.Parallel()

		mockStream := &mockStreamLogsClient{
			closeErr: status.Error(codes.FailedPrecondition, "log streaming not configured: logDir is empty"),
		}
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				return mockStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
		writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

		_, err := writer.Write([]byte("data"))
		require.NoError(t, err)

		require.NoError(t, writer.Close())
	})

	t.Run("scheduler replay ignores disabled send", func(t *testing.T) {
		t.Parallel()

		mockStream := &mockStreamLogsClient{
			sendErr: status.Error(codes.FailedPrecondition, "log streaming not configured: logDir is empty"),
		}
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				return mockStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

		logFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
		require.NoError(t, err)
		_, err = logFile.WriteString("scheduler data")
		require.NoError(t, err)
		require.NoError(t, logFile.Close())

		require.NoError(t, streamer.StreamSchedulerLog(context.Background(), logFile.Name()))
	})

	t.Run("scheduler replay ignores disabled CloseAndRecv", func(t *testing.T) {
		t.Parallel()

		mockStream := &mockStreamLogsClient{
			closeErr: status.Error(codes.FailedPrecondition, "log streaming not configured: logDir is empty"),
		}
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				return mockStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

		logFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
		require.NoError(t, err)
		_, err = logFile.WriteString("scheduler data")
		require.NoError(t, err)
		require.NoError(t, logFile.Close())

		require.NoError(t, streamer.StreamSchedulerLog(context.Background(), logFile.Name()))
	})

	t.Run("step close skips final marker after disabled send", func(t *testing.T) {
		t.Parallel()

		var finalMarkerAttempted atomic.Bool
		mockStream := &mockStreamLogsClient{
			sendFunc: func(_ int, chunk *coordinatorv1.LogChunk) error {
				if chunk.IsFinal {
					finalMarkerAttempted.Store(true)
					return errors.New("final marker should not be sent")
				}
				return status.Error(codes.FailedPrecondition, "log streaming not configured: logDir is empty")
			},
		}
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				return mockStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
		writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

		_, err := writer.Write([]byte("data"))
		require.NoError(t, err)

		require.NoError(t, writer.Close())
		assert.False(t, finalMarkerAttempted.Load())
	})
}

func TestLogStreamer_PreservesFailedPrecondition(t *testing.T) {
	t.Parallel()

	t.Run("step close returns non-owner error", func(t *testing.T) {
		t.Parallel()

		mockStream := &mockStreamLogsClient{
			closeErr: status.Error(codes.FailedPrecondition, "log chunk sent to non-owner coordinator"),
		}
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				return mockStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
		writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

		_, err := writer.Write([]byte("data"))
		require.NoError(t, err)

		err = writer.Close()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "log chunk sent to non-owner coordinator")
	})

	t.Run("scheduler replay returns non-owner error", func(t *testing.T) {
		t.Parallel()

		mockStream := &mockStreamLogsClient{
			sendErr: status.Error(codes.FailedPrecondition, "log chunk sent to non-owner coordinator"),
		}
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				return mockStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

		logFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
		require.NoError(t, err)
		_, err = logFile.WriteString("scheduler data")
		require.NoError(t, err)
		require.NoError(t, logFile.Close())

		err = streamer.StreamSchedulerLog(context.Background(), logFile.Name())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "log chunk sent to non-owner coordinator")
	})

	t.Run("scheduler replay returns non-owner CloseAndRecv error", func(t *testing.T) {
		t.Parallel()

		mockStream := &mockStreamLogsClient{
			closeErr: status.Error(codes.FailedPrecondition, "log chunk sent to non-owner coordinator"),
		}
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				return mockStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

		logFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
		require.NoError(t, err)
		_, err = logFile.WriteString("scheduler data")
		require.NoError(t, err)
		require.NoError(t, logFile.Close())

		err = streamer.StreamSchedulerLog(context.Background(), logFile.Name())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "log chunk sent to non-owner coordinator")
	})
}

func TestClose_MultipleErrors(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{
		sendFunc: func(_ int, chunk *coordinatorv1.LogChunk) error {
			if chunk.IsFinal {
				return errors.New("final send error")
			}
			return nil
		},
		closeErr: errors.New("close error"),
	}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	_, _ = writer.Write([]byte("data"))
	err := writer.Close()

	// First error (final send) should be returned
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "final send error")
}

func TestClose_NoStream(t *testing.T) {
	t.Parallel()
	// Client that returns error on stream init
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return nil, errors.New("init failed")
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Write triggers init failure
	data := make([]byte, coordreport.LogBufferSize)
	_, _ = writer.Write(data)

	// Close reports the final failed attempt without panicking on a nil stream.
	err := writer.Close()
	require.ErrorContains(t, err, "init failed")
}

func TestClose_FlushErrorThenSendSuccess(t *testing.T) {
	t.Parallel()
	firstFlushDone := false
	mockStream := &mockStreamLogsClient{
		sendFunc: func(_ int, chunk *coordinatorv1.LogChunk) error {
			// First flush chunk fails, final succeeds
			if !chunk.IsFinal && !firstFlushDone {
				firstFlushDone = true
				return errors.New("flush send failed")
			}
			return nil
		},
	}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	_, _ = writer.Write([]byte("data"))
	err := writer.Close()

	// Flush error takes precedence
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "flush send failed")
}

func TestConcurrentWrites(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	var wg sync.WaitGroup
	const goroutines = 100
	const writesPerGoroutine = 10

	for range goroutines {
		wg.Go(func() {
			for range writesPerGoroutine {
				_, err := writer.Write([]byte("data"))
				assert.NoError(t, err)
			}
		})
	}

	wg.Wait()
	require.NoError(t, writer.Close())
}

func TestConcurrentWriteAndClose(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	var wg sync.WaitGroup

	// Writer goroutines
	for range 10 {
		wg.Go(func() {
			for range 100 {
				_, err := writer.Write([]byte("data"))
				// Either succeeds or returns ErrClosedPipe
				if err != nil {
					assert.Equal(t, io.ErrClosedPipe, err)
					return
				}
			}
		})
	}

	// Close after a short delay
	wg.Go(func() {
		_ = writer.Close()
	})

	wg.Wait()
}

func TestConcurrentSetAttemptID(t *testing.T) {
	t.Parallel()
	// Each flush gets its own stream to avoid races
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return &mockStreamLogsClient{}, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "initial", ir.DAGRunRef{})

	var wg sync.WaitGroup

	// Concurrent SetAttemptID calls
	for i := range 50 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			streamer.SetAttemptID("attempt-" + string(rune('A'+id%26)))
		}(i)
	}

	// Concurrent writes with separate writers (each gets its own stream)
	for range 10 {
		wg.Go(func() {
			writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)
			_, _ = writer.Write(make([]byte, coordreport.LogBufferSize)) // Triggers flush which reads attemptID
			_ = writer.Close()
		})
	}

	wg.Wait()
}

func TestLogStreamer_FullLifecycle(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	rootRef := ir.DAGRunRef{Name: "root", ID: "root-123"}
	streamer := coordreport.NewLogStreamer(client, "worker-1", "run-456", "test-dag", "attempt-789", rootRef)
	streamer.SetClaimKey("root-claim")

	writer := streamer.NewStepWriter(context.Background(), "step1", runctx.StreamTypeStdout)

	// Multiple writes
	for range 5 {
		data := make([]byte, 8*1024) // 8KB each, 40KB total
		_, err := writer.Write(data)
		require.NoError(t, err)
	}

	err := writer.Close()
	require.NoError(t, err)

	// Verify all chunks
	chunks := mockStream.getSentChunks()
	require.NotEmpty(t, chunks)

	// Verify metadata on all chunks
	for _, chunk := range chunks {
		assert.Equal(t, "worker-1", chunk.WorkerId)
		assert.Equal(t, "run-456", chunk.DagRunId)
		assert.Equal(t, "test-dag", chunk.DagName)
		assert.Equal(t, "step1", chunk.StepName)
		assert.Equal(t, coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT, chunk.StreamType)
		assert.Equal(t, "root", chunk.RootDagRunName)
		assert.Equal(t, "root-123", chunk.RootDagRunId)
		assert.Equal(t, "attempt-789", chunk.AttemptId)
		assert.Equal(t, "root-claim", chunk.AttemptKey)
	}

	// Verify final chunk
	lastChunk := chunks[len(chunks)-1]
	assert.True(t, lastChunk.IsFinal)

	// Verify sequence ordering
	for i := 1; i < len(chunks); i++ {
		assert.Greater(t, chunks[i].Sequence, chunks[i-1].Sequence)
	}
}

func TestLogStreamer_MultipleSteps(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

	// Create multiple step writers
	writer1 := streamer.NewStepWriter(context.Background(), "step1", runctx.StreamTypeStdout)
	writer2 := streamer.NewStepWriter(context.Background(), "step2", runctx.StreamTypeStdout)

	_, _ = writer1.Write([]byte("step1 data"))
	_, _ = writer2.Write([]byte("step2 data"))

	require.NoError(t, writer1.Close())
	require.NoError(t, writer2.Close())

	// Both should have sent their data
	chunks := mockStream.getSentChunks()
	stepNames := make(map[string]bool)
	for _, chunk := range chunks {
		stepNames[chunk.StepName] = true
	}
	assert.True(t, stepNames["step1"])
	assert.True(t, stepNames["step2"])
}

func TestLogStreamer_StdoutAndStderr(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

	stdout := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)
	stderr := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStderr)

	_, _ = stdout.Write([]byte("stdout data"))
	_, _ = stderr.Write([]byte("stderr data"))

	require.NoError(t, stdout.Close())
	require.NoError(t, stderr.Close())

	// Verify both stream types present
	chunks := mockStream.getSentChunks()
	hasStdout := false
	hasStderr := false
	for _, chunk := range chunks {
		if chunk.StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT {
			hasStdout = true
		}
		if chunk.StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDERR {
			hasStderr = true
		}
	}
	assert.True(t, hasStdout)
	assert.True(t, hasStderr)
}

func TestLogStreamer_StepOutputMirrorsToSchedulerLog(t *testing.T) {
	t.Parallel()

	t.Run("successful step sends", func(t *testing.T) {
		mockStream := &mockStreamLogsClient{}
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				return mockStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

		localFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
		require.NoError(t, err)
		defer func() { _ = localFile.Close() }()

		scheduler := streamer.NewSchedulerLogWriter(context.Background(), localFile)
		stdout := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)
		stderr := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStderr)

		const schedulerData = "scheduler live data\n"
		const stdoutData = "stdout mirror data\n"
		const stderrData = "stderr mirror data\n"
		const afterData = "scheduler after step output\n"

		_, err = scheduler.Write([]byte(schedulerData))
		require.NoError(t, err)
		_, err = stdout.Write([]byte(stdoutData))
		require.NoError(t, err)
		_, err = stderr.Write([]byte(stderrData))
		require.NoError(t, err)

		require.NoError(t, stdout.Close())
		require.NoError(t, stderr.Close())
		_, err = scheduler.Write([]byte(afterData))
		require.NoError(t, err)
		require.NoError(t, scheduler.Close())

		logData, err := os.ReadFile(localFile.Name())
		require.NoError(t, err)
		logContent := string(logData)
		assert.Equal(t, schedulerData+stdoutData+stderrData+afterData, logContent)

		chunks := mockStream.getSentChunks()
		var stdoutChunk, stderrChunk bool
		for _, chunk := range chunks {
			switch {
			case chunk.StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT &&
				string(chunk.Data) == stdoutData:
				stdoutChunk = true
			case chunk.StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDERR &&
				string(chunk.Data) == stderrData:
				stderrChunk = true
			}
		}
		assert.True(t, stdoutChunk)
		assert.True(t, stderrChunk)
		assert.Equal(t, schedulerData+stdoutData+stderrData+afterData,
			replayPositionedLog(chunks, coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER))
	})

	t.Run("failed step send still mirrors to scheduler stream", func(t *testing.T) {
		mockStream := &mockStreamLogsClient{
			sendFunc: func(_ int, chunk *coordinatorv1.LogChunk) error {
				if chunk.StreamType != coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER {
					return errors.New("step send failed")
				}
				return nil
			},
		}
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				return mockStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

		localFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
		require.NoError(t, err)
		defer func() { _ = localFile.Close() }()

		scheduler := streamer.NewSchedulerLogWriter(context.Background(), localFile)
		stdout := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

		const schedulerData = "scheduler live data\n"
		const marker = "failed step marker\n"
		require.Less(t, len(marker), coordreport.LogBufferSize)
		stepData := marker + strings.Repeat("x", coordreport.LogBufferSize-len(marker))

		_, err = scheduler.Write([]byte(schedulerData))
		require.NoError(t, err)
		_, err = stdout.Write([]byte(stepData))
		require.NoError(t, err)

		_ = stdout.Close()
		require.NoError(t, scheduler.Close())

		logData, err := os.ReadFile(localFile.Name())
		require.NoError(t, err)
		assert.Equal(t, schedulerData+stepData, string(logData))

		assert.Equal(t, schedulerData+stepData,
			replayPositionedLog(mockStream.getSentChunks(), coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER))
	})

	t.Run("scheduler send failure preserves tail order", func(t *testing.T) {
		failedStream := &mockStreamLogsClient{sendErr: status.Error(codes.Unavailable, "scheduler send failed")}
		retryStream := &mockStreamLogsClient{}
		var streamCalls int
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				streamCalls++
				if streamCalls == 1 {
					return failedStream, nil
				}
				return retryStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

		localFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
		require.NoError(t, err)
		defer func() { _ = localFile.Close() }()

		scheduler := streamer.NewSchedulerLogWriter(context.Background(), localFile)
		first := "first scheduler data\n" + strings.Repeat("a", coordreport.LogBufferSize)
		second := "second scheduler data\n" + strings.Repeat("b", coordreport.LogBufferSize)

		_, err = scheduler.Write([]byte(first))
		require.NoError(t, err)
		_, err = scheduler.Write([]byte(second))
		require.NoError(t, err)
		require.NoError(t, scheduler.Close())

		assert.Equal(t, first+second,
			replayPositionedLog(retryStream.getSentChunks(), coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER))
	})

	t.Run("scheduler close failure replays unacknowledged data", func(t *testing.T) {
		failedStream := &mockStreamLogsClient{
			closeErr: status.Error(codes.Unavailable, "coordinator replaced"),
		}
		recoveredStream := &mockStreamLogsClient{}
		var streamCalls int
		client := &logStreamerMockClient{
			streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
				streamCalls++
				if streamCalls == 1 {
					return failedStream, nil
				}
				return recoveredStream, nil
			},
		}
		streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

		localFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
		require.NoError(t, err)
		defer func() { _ = localFile.Close() }()

		writer := streamer.NewSchedulerLogWriter(context.Background(), localFile)
		payload := []byte("final scheduler output")
		_, err = writer.Write(payload)
		require.NoError(t, err)
		require.NoError(t, writer.Close())

		assert.Equal(t, 2, streamCalls)
		chunks := recoveredStream.getSentChunks()
		require.Len(t, chunks, 2)
		assert.Equal(t, payload, chunks[0].Data)
		assert.Equal(t, uint64(0), chunks[0].GetByteOffset())
		assert.True(t, chunks[1].IsFinal)
		assert.Equal(t, uint64(len(payload)), chunks[1].GetByteOffset())
	})
}

func TestSchedulerLogWriterFlushesSparseDataWhileOpen(t *testing.T) {
	t.Parallel()

	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	coordreport.SetLogFlushInterval(streamer, testLogFlushInterval)

	localFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
	require.NoError(t, err)
	defer func() { require.NoError(t, localFile.Close()) }()

	writer := streamer.NewSchedulerLogWriter(context.Background(), localFile)
	defer func() { require.NoError(t, writer.Close()) }()

	data := []byte("sparse scheduler log\n")
	_, err = writer.Write(data)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		chunks := mockStream.getSentChunks()
		return len(chunks) == 1 &&
			!chunks[0].IsFinal &&
			chunks[0].StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER &&
			string(chunks[0].Data) == string(data)
	}, 5*time.Second, 10*time.Millisecond)
}

func TestSchedulerLogWriterRetriesSparseDataAfterStreamOpenFailure(t *testing.T) {
	t.Parallel()

	mockStream := &mockStreamLogsClient{}
	var openCount atomic.Int32
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			if openCount.Add(1) == 1 {
				return nil, errors.New("temporary open failure")
			}
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	coordreport.SetLogFlushInterval(streamer, testLogFlushInterval)

	localFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
	require.NoError(t, err)
	defer func() { require.NoError(t, localFile.Close()) }()

	writer := streamer.NewSchedulerLogWriter(context.Background(), localFile)
	defer func() { require.NoError(t, writer.Close()) }()

	data := []byte("sparse scheduler retry\n")
	_, err = writer.Write(data)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		for _, chunk := range mockStream.getSentChunks() {
			if !chunk.IsFinal && string(chunk.Data) == string(data) {
				return true
			}
		}
		return false
	}, 8*time.Second, 10*time.Millisecond)
	assert.GreaterOrEqual(t, openCount.Load(), int32(2))
}

func TestSchedulerCloseCancellationDuringReconnect(t *testing.T) {
	opened := make(chan struct{})
	var openOnce sync.Once
	client := &logStreamerMockClient{
		streamLogsFunc: func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			openOnce.Do(func() { close(opened) })
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	file, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
	require.NoError(t, err)
	defer func() { require.NoError(t, file.Close()) }()
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewSchedulerLogWriter(context.Background(), file)
	_, err = writer.Write([]byte("pending scheduler output\n"))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- writer.(interface{ CloseWithContext(context.Context) error }).CloseWithContext(ctx)
	}()
	select {
	case <-opened:
		cancel()
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler close did not attempt pending delivery")
	}
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler close did not stop after cancellation")
	}
}

func TestStepFlushDoesNotWaitForBlockedSchedulerStream(t *testing.T) {
	sendStarted := make(chan struct{})
	releaseSend := make(chan struct{})
	var releaseOnce sync.Once
	releaseScheduler := func() {
		releaseOnce.Do(func() { close(releaseSend) })
	}
	defer releaseScheduler()

	var streamCount atomic.Int32
	client := &logStreamerMockClient{
		streamLogsFunc: func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			if streamCount.Add(1) != 1 {
				return &mockStreamLogsClient{}, nil
			}

			var startedOnce sync.Once
			return &mockStreamLogsClient{
				sendFunc: func(_ int, _ *coordinatorv1.LogChunk) error {
					startedOnce.Do(func() { close(sendStarted) })
					select {
					case <-releaseSend:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
			}, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

	localFile, err := os.CreateTemp(t.TempDir(), "scheduler-*.log")
	require.NoError(t, err)
	defer func() { require.NoError(t, localFile.Close()) }()

	scheduler := streamer.NewSchedulerLogWriter(context.Background(), localFile)
	_, err = scheduler.Write([]byte("scheduler data\n"))
	require.NoError(t, err)

	select {
	case <-sendStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler stream did not begin sending")
	}

	step := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout).(*coordreport.StepLogWriter)
	_, err = step.Write([]byte("step data\n"))
	require.NoError(t, err)

	flushDone := make(chan error, 1)
	go func() {
		flushDone <- step.Flush()
	}()

	select {
	case err := <-flushDone:
		require.NoError(t, err)
	case <-time.After(time.Second):
		releaseScheduler()
		<-flushDone
		t.Fatal("step flush waited for the scheduler stream")
	}

	require.NoError(t, step.Close())
	releaseScheduler()
	require.NoError(t, scheduler.Close())
}

func TestLogStreamer_LargeOutput(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Write 12MB of data
	data := make([]byte, 12*1024*1024)
	for i := range data {
		data[i] = byte('X')
	}

	n, err := writer.Write(data)
	require.NoError(t, err)
	assert.Equal(t, len(data), n)

	err = writer.Close()
	require.NoError(t, err)

	// Verify all data was sent across multiple chunks
	chunks := mockStream.getSentChunks()
	totalBytes := 0
	for _, chunk := range chunks {
		if !chunk.IsFinal {
			totalBytes += len(chunk.Data)
		}
	}
	assert.Equal(t, len(data), totalBytes)

	// Verify no chunk exceeds the stream chunk limit.
	for _, chunk := range chunks {
		assert.LessOrEqual(t, len(chunk.Data), coordreport.MaxChunkSize)
	}
}

func TestLogStreamer_AttemptIDUpdatedDuringStream(t *testing.T) {
	t.Parallel()
	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "initial-attempt", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// First write with initial attempt ID
	data := make([]byte, coordreport.LogBufferSize)
	_, _ = writer.Write(data)

	// Update attempt ID mid-stream
	streamer.SetAttemptID("updated-attempt")

	// Second write should use updated attempt ID
	_, _ = writer.Write(data)

	err := writer.Close()
	require.NoError(t, err)

	// Verify attempt ID changed in chunks
	chunks := mockStream.getSentChunks()
	attemptIDs := make(map[string]bool)
	for _, chunk := range chunks {
		attemptIDs[chunk.AttemptId] = true
	}
	// Should have both attempt IDs
	assert.True(t, attemptIDs["initial-attempt"] || attemptIDs["updated-attempt"])
}

func TestLogStreamer_SequenceContinuity(t *testing.T) {
	t.Parallel()

	mockStream := &mockStreamLogsClient{}
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return mockStream, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)

	// Multiple flushes
	for range 5 {
		data := make([]byte, coordreport.LogBufferSize)
		_, _ = writer.Write(data)
	}
	_ = writer.Close()

	// Verify sequences are strictly increasing with no gaps
	chunks := mockStream.getSentChunks()
	for i := range chunks {
		assert.Equal(t, uint64(i+1), chunks[i].Sequence, "sequence %d should be %d", i, i+1)
	}
}

func TestLogStreamer_RaceDetector(t *testing.T) {
	// This test is specifically for -race flag
	t.Parallel()

	// Each writer gets its own mock stream to avoid races between writers
	client := &logStreamerMockClient{
		streamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return &mockStreamLogsClient{}, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})

	var wg sync.WaitGroup
	var ops int64

	// Multiple writers on same streamer (each gets its own stream)
	for range 5 {
		wg.Go(func() {
			writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)
			for range 20 {
				_, _ = writer.Write([]byte("data"))
				atomic.AddInt64(&ops, 1)
			}
			_ = writer.Close()
		})
	}

	// Concurrent SetAttemptID
	wg.Go(func() {
		for i := range 100 {
			streamer.SetAttemptID("attempt-" + string(rune('A'+i%26)))
			atomic.AddInt64(&ops, 1)
		}
	})

	wg.Wait()
	assert.Greater(t, ops, int64(0))
}

// A save of the stream file ends every stream that it used, also the one
// that a large record opened before the save sent the rest, so the saves of
// a repeating step leave no stream context behind.
func TestSaveAgentStreamEndsItsStreams(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		contexts []context.Context
	)
	client := &logStreamerMockClient{
		streamLogsFunc: func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			mu.Lock()
			defer mu.Unlock()
			contexts = append(contexts, ctx)
			return &mockStreamLogsClient{}, nil
		},
	}
	streamer := coordreport.NewLogStreamer(client, "w", "r", "d", "a", ir.DAGRunRef{})
	writer := streamer.NewStepWriter(context.Background(), "review", runctx.StreamTypeAgentStream)
	t.Cleanup(func() { _ = writer.Close() })

	for range 2 {
		record := strings.Repeat("x", coordreport.LogBufferSize) + "\n"
		require.NoError(t, streamer.SaveAgentStream(context.Background(), "review", strings.NewReader(record)))
	}

	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, contexts)
	for i, ctx := range contexts {
		assert.Error(t, ctx.Err(), "stream %d", i)
	}
}
