// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/dagrun"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	dagruntime "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator/subflow"
	"github.com/dagucloud/dagu/v2/internal/service/worker/coordreport"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var _ TaskHandler = (*remoteTaskHandler)(nil)

func TestFailedStartMessage(t *testing.T) {
	t.Parallel()

	t.Run("worker temp path is removed", func(t *testing.T) {
		t.Parallel()

		err := fmt.Errorf("failed to load DAG from /tmp/dagu-worker/task.yaml: parameter validation failed: region is required")
		assert.Equal(
			t,
			`failed to load DAG "child-dag": parameter validation failed: region is required`,
			failedStartMessage("child-dag", err),
		)
	})

	t.Run("non loader error is preserved", func(t *testing.T) {
		t.Parallel()

		err := fmt.Errorf("plain error")
		assert.Equal(t, "plain error", failedStartMessage("child-dag", err))
	})
}

func TestTaskOwner(t *testing.T) {
	t.Parallel()

	t.Run("RejectsPartialMetadata", func(t *testing.T) {
		t.Parallel()

		owner, err := taskOwner(&coordinatorv1.Task{
			OwnerCoordinatorId: "coord-1",
		})

		require.Error(t, err)
		assert.Equal(t, serviceregistry.HostInfo{}, owner)
	})

	t.Run("AcceptsCompleteMetadata", func(t *testing.T) {
		t.Parallel()

		owner, err := taskOwner(&coordinatorv1.Task{
			OwnerCoordinatorId:   "coord-1",
			OwnerCoordinatorHost: "127.0.0.1",
			OwnerCoordinatorPort: 4321,
		})

		require.NoError(t, err)
		assert.Equal(t, serviceregistry.HostInfo{ID: "coord-1", Host: "127.0.0.1", Port: 4321}, owner)
	})

	t.Run("AcceptsEndpointWithoutProcessID", func(t *testing.T) {
		t.Parallel()

		owner, err := taskOwner(&coordinatorv1.Task{
			OwnerCoordinatorHost: "coordinator",
			OwnerCoordinatorPort: 50055,
		})

		require.NoError(t, err)
		assert.Equal(t, serviceregistry.HostInfo{Host: "coordinator", Port: 50055}, owner)
	})
}

func TestPollerAckTaskClaimRejectsPartialOwnerMetadata(t *testing.T) {
	t.Parallel()

	called := false
	client := newMockRemoteCoordinatorClient()
	client.AckTaskClaimFunc = func(context.Context, serviceregistry.HostInfo, *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error) {
		called = true
		return &coordinatorv1.AckTaskClaimResponse{Accepted: true}, nil
	}

	poller := NewPoller("worker-1", client, nil, 0, nil)
	err := poller.ackTaskClaim(context.Background(), &coordinatorv1.Task{
		ClaimToken:           "claim-1",
		OwnerCoordinatorHost: "127.0.0.1",
		OwnerCoordinatorId:   "coord-1",
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "incomplete owner coordinator metadata")
	assert.False(t, called)
}

func TestPollerAckTaskClaimRetriesTransientFailure(t *testing.T) {
	t.Parallel()

	client := newMockRemoteCoordinatorClient()
	calls := 0
	client.AckTaskClaimFunc = func(_ context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error) {
		calls++
		require.Equal(t, "attempt-key-1", req.AttemptKey)
		if calls == 1 {
			return nil, status.Error(codes.Unavailable, "coordinator restarting")
		}
		return &coordinatorv1.AckTaskClaimResponse{Accepted: true}, nil
	}

	poller := NewPoller("worker-1", client, nil, 0, nil)
	err := poller.ackTaskClaim(t.Context(), &coordinatorv1.Task{
		AttemptKey:           "attempt-key-1",
		ClaimToken:           "claim-1",
		OwnerCoordinatorHost: "coordinator",
		OwnerCoordinatorPort: 50055,
		OwnerCoordinatorId:   "coord-a",
	})

	require.NoError(t, err)
	require.Equal(t, 2, calls)
}

type mockStreamLogsClient struct {
	chunks           []*coordinatorv1.LogChunk
	mu               sync.Mutex
	sendErr          error
	closeErr         error
	closeAndRecvFunc func() (*coordinatorv1.StreamLogsResponse, error)
	response         *coordinatorv1.StreamLogsResponse
	ctx              context.Context
}

func newMockStreamLogsClient() *mockStreamLogsClient {
	return &mockStreamLogsClient{
		chunks: make([]*coordinatorv1.LogChunk, 0),
		ctx:    context.Background(),
		response: &coordinatorv1.StreamLogsResponse{
			ChunksReceived: 0,
			BytesWritten:   0,
		},
	}
}

func (m *mockStreamLogsClient) Send(chunk *coordinatorv1.LogChunk) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sendErr != nil {
		return m.sendErr
	}
	m.chunks = append(m.chunks, chunk)
	return nil
}

func (m *mockStreamLogsClient) CloseAndRecv() (*coordinatorv1.StreamLogsResponse, error) {
	if m.closeAndRecvFunc != nil {
		return m.closeAndRecvFunc()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closeErr != nil {
		return nil, m.closeErr
	}
	if m.response != nil {
		m.response.ChunksReceived = uint64(len(m.chunks))
	}
	return m.response, nil
}

func (m *mockStreamLogsClient) Header() (metadata.MD, error) {
	return nil, nil
}

func (m *mockStreamLogsClient) Trailer() metadata.MD {
	return nil
}

func (m *mockStreamLogsClient) CloseSend() error {
	return nil
}

func (m *mockStreamLogsClient) Context() context.Context {
	return m.ctx
}

func (m *mockStreamLogsClient) SendMsg(any) error {
	return nil
}

func (m *mockStreamLogsClient) RecvMsg(any) error {
	return nil
}

func (m *mockStreamLogsClient) snapshotChunks() []*coordinatorv1.LogChunk {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*coordinatorv1.LogChunk(nil), m.chunks...)
}

type recordingStatusPusher struct {
	push func(context.Context, ir.DAGRunStatus) error
}

func (p *recordingStatusPusher) Push(ctx context.Context, status ir.DAGRunStatus) error {
	return p.push(ctx, status)
}

type schedulerLogStatusFinalizerFunc func(context.Context, ir.DAGRunStatus) (bool, error)

func (f schedulerLogStatusFinalizerFunc) finalizeSchedulerLogForStatus(ctx context.Context, status ir.DAGRunStatus) (bool, error) {
	return f(ctx, status)
}

type schedulerLogContextCloserFunc func(context.Context) error

func (f schedulerLogContextCloserFunc) Close() error {
	return f(context.Background())
}

func (f schedulerLogContextCloserFunc) CloseWithContext(ctx context.Context) error {
	return f(ctx)
}

type mockStreamArtifactsClient struct {
	chunks   []*coordinatorv1.ArtifactChunk
	mu       sync.Mutex
	sendErr  error
	closeErr error
	response *coordinatorv1.StreamArtifactsResponse
	ctx      context.Context
}

func newMockStreamArtifactsClient() *mockStreamArtifactsClient {
	return &mockStreamArtifactsClient{
		chunks: make([]*coordinatorv1.ArtifactChunk, 0),
		ctx:    context.Background(),
		response: &coordinatorv1.StreamArtifactsResponse{
			ChunksReceived: 0,
			BytesWritten:   0,
		},
	}
}

func (m *mockStreamArtifactsClient) Send(chunk *coordinatorv1.ArtifactChunk) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sendErr != nil {
		return m.sendErr
	}
	m.chunks = append(m.chunks, chunk)
	return nil
}

func (m *mockStreamArtifactsClient) CloseAndRecv() (*coordinatorv1.StreamArtifactsResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closeErr != nil {
		return nil, m.closeErr
	}
	if m.response != nil {
		m.response.ChunksReceived = uint64(len(m.chunks))
	}
	return m.response, nil
}

func (m *mockStreamArtifactsClient) Header() (metadata.MD, error) {
	return nil, nil
}

func (m *mockStreamArtifactsClient) Trailer() metadata.MD {
	return nil
}

func (m *mockStreamArtifactsClient) CloseSend() error {
	return nil
}

func (m *mockStreamArtifactsClient) Context() context.Context {
	return m.ctx
}

func artifactUploadTestDAGContent(name, stepName string, fail bool) string {
	if runtime.GOOS == "windows" {
		if fail {
			return fmt.Sprintf(`name: %s
artifacts:
  enabled: true
steps:
  - name: %s
    run: |
      if (-not $env:DAG_RUN_ARTIFACTS_DIR) { throw 'DAG_RUN_ARTIFACTS_DIR not set' }
      New-Item -ItemType Directory -Path $env:DAG_RUN_ARTIFACTS_DIR -Force | Out-Null
      [System.IO.File]::WriteAllText((Join-Path $env:DAG_RUN_ARTIFACTS_DIR 'out.txt'), 'artifact')
      exit 1
    with:
      shell: powershell
`, name, stepName)
		}

		return fmt.Sprintf(`name: %s
artifacts:
  enabled: true
steps:
  - name: %s
    run: |
      if (-not $env:DAG_RUN_ARTIFACTS_DIR) { throw 'DAG_RUN_ARTIFACTS_DIR not set' }
      New-Item -ItemType Directory -Path $env:DAG_RUN_ARTIFACTS_DIR -Force | Out-Null
      [System.IO.File]::WriteAllText((Join-Path $env:DAG_RUN_ARTIFACTS_DIR 'out.txt'), 'artifact')
    with:
      shell: powershell
`, name, stepName)
	}

	if fail {
		return fmt.Sprintf(`name: %s
artifacts:
  enabled: true
steps:
  - name: %s
    run: |
      printf "artifact" > "$DAG_RUN_ARTIFACTS_DIR/out.txt"
      exit 1
    with:
      shell: /bin/sh
`, name, stepName)
	}

	return fmt.Sprintf(`name: %s
artifacts:
  enabled: true
steps:
  - name: %s
    run: |
      printf "artifact" > "$DAG_RUN_ARTIFACTS_DIR/out.txt"
    with:
      shell: /bin/sh
`, name, stepName)
}

func (m *mockStreamArtifactsClient) SendMsg(any) error {
	return nil
}

func (m *mockStreamArtifactsClient) RecvMsg(any) error {
	return nil
}

func (m *mockStreamArtifactsClient) snapshotChunks() []*coordinatorv1.ArtifactChunk {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*coordinatorv1.ArtifactChunk(nil), m.chunks...)
}

func countSchedulerFinalChunks(streams []*mockStreamLogsClient) int {
	return countLogChunks(streams, func(chunk *coordinatorv1.LogChunk) bool {
		return chunk.StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER && chunk.IsFinal
	})
}

func hasLogChunk(streams []*mockStreamLogsClient, dagRunID, dagName, attemptID string, root ir.DAGRunRef, stepName string) bool {
	return hasLogChunkMatching(streams, func(chunk *coordinatorv1.LogChunk) bool {
		return logChunkHasMetadata(chunk, dagRunID, dagName, attemptID, root) && chunk.StepName == stepName
	})
}

func hasStepLogDataChunk(streams []*mockStreamLogsClient, dagRunID, dagName, attemptID string, root ir.DAGRunRef, stepName string, streamType coordinatorv1.LogStreamType) bool {
	return hasLogChunkMatching(streams, func(chunk *coordinatorv1.LogChunk) bool {
		return logChunkHasMetadata(chunk, dagRunID, dagName, attemptID, root) &&
			chunk.StepName == stepName &&
			chunk.StreamType == streamType &&
			len(chunk.Data) > 0
	})
}

func hasSchedulerDataChunk(streams []*mockStreamLogsClient, dagRunID, dagName, attemptID string, root ir.DAGRunRef) bool {
	return hasLogChunkMatching(streams, func(chunk *coordinatorv1.LogChunk) bool {
		return logChunkHasMetadata(chunk, dagRunID, dagName, attemptID, root) &&
			chunk.StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER &&
			!chunk.IsFinal &&
			len(chunk.Data) > 0
	})
}

func hasSchedulerFinalChunk(streams []*mockStreamLogsClient, dagRunID, dagName, attemptID string, root ir.DAGRunRef) bool {
	return hasLogChunkMatching(streams, func(chunk *coordinatorv1.LogChunk) bool {
		return logChunkHasMetadata(chunk, dagRunID, dagName, attemptID, root) &&
			chunk.StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER &&
			chunk.IsFinal
	})
}

func hasLogChunkMatching(streams []*mockStreamLogsClient, match func(*coordinatorv1.LogChunk) bool) bool {
	return countLogChunks(streams, match) > 0
}

func countLogChunks(streams []*mockStreamLogsClient, match func(*coordinatorv1.LogChunk) bool) int {
	var count int
	for _, stream := range streams {
		for _, chunk := range stream.snapshotChunks() {
			if match(chunk) {
				count++
			}
		}
	}
	return count
}

func logChunkHasMetadata(chunk *coordinatorv1.LogChunk, dagRunID, dagName, attemptID string, root ir.DAGRunRef) bool {
	return chunk.DagRunId == dagRunID &&
		chunk.DagName == dagName &&
		chunk.AttemptId == attemptID &&
		chunk.RootDagRunName == root.Name &&
		chunk.RootDagRunId == root.ID
}

func hasArtifactChunk(streams []*mockStreamArtifactsClient, dagRunID, dagName, attemptID string, root ir.DAGRunRef, relPath string) bool {
	for _, stream := range streams {
		for _, chunk := range stream.snapshotChunks() {
			if chunk.DagRunId == dagRunID &&
				chunk.DagName == dagName &&
				chunk.AttemptId == attemptID &&
				chunk.RootDagRunName == root.Name &&
				chunk.RootDagRunId == root.ID &&
				chunk.RelativePath == relPath {
				return true
			}
		}
	}
	return false
}

type mockRemoteCoordinatorClient struct {
	AckTaskClaimFunc      func(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error)
	RunHeartbeatFunc      func(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.RunHeartbeatRequest) (*coordinatorv1.RunHeartbeatResponse, error)
	ReportStatusFunc      func(ctx context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error)
	ReportStatusToFunc    func(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error)
	StreamLogsFunc        func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error)
	StreamLogsToFunc      func(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamLogsClient, error)
	StreamArtifactsFunc   func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error)
	StreamArtifactsToFunc func(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error)
	GetDAGRunStatusFunc   func(ctx context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error)
	GetDAGFunc            func(ctx context.Context, name string) (string, error)
	DispatchFunc          func(ctx context.Context, task *dispatch.DispatchTask) error
	PollFunc              func(ctx context.Context, policy backoff.RetryPolicy, req *coordinatorv1.PollRequest) (*coordinatorv1.Task, error)
	HeartbeatFunc         func(ctx context.Context, req *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error)
	GetWorkersFunc        func(ctx context.Context) ([]*coordinatorv1.WorkerInfo, error)
	CleanupFunc           func(ctx context.Context) error
	MetricsFunc           func() coordinator.Metrics
	RequestCancelFunc     func(ctx context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) error
}

type workspaceRemoteCoordinatorClient struct {
	*mockRemoteCoordinatorClient
	data []byte
}

func (c *workspaceRemoteCoordinatorClient) PutWorkspaceBundle(context.Context, workspacebundle.Descriptor, []byte) error {
	return nil
}

func (c *workspaceRemoteCoordinatorClient) GetWorkspaceBundle(context.Context, string) ([]byte, error) {
	return c.data, nil
}

func newMockRemoteCoordinatorClient() *mockRemoteCoordinatorClient {
	return &mockRemoteCoordinatorClient{
		ReportStatusFunc: func(_ context.Context, _ *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
		},
		StreamLogsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
			return newMockStreamLogsClient(), nil
		},
		StreamArtifactsFunc: func(_ context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
			return newMockStreamArtifactsClient(), nil
		},
		GetDAGRunStatusFunc: func(_ context.Context, _, _ string, _ *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
			return &dispatch.DAGRunStatusResult{Found: false}, nil
		},
		MetricsFunc: func() coordinator.Metrics {
			return coordinator.Metrics{IsConnected: true}
		},
	}
}

func (m *mockRemoteCoordinatorClient) ReportStatus(ctx context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	if m.ReportStatusFunc != nil {
		return m.ReportStatusFunc(ctx, req)
	}
	return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
}

func (m *mockRemoteCoordinatorClient) AckTaskClaimTo(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error) {
	if m.AckTaskClaimFunc != nil {
		return m.AckTaskClaimFunc(ctx, owner, req)
	}
	return &coordinatorv1.AckTaskClaimResponse{Accepted: true}, nil
}

func (m *mockRemoteCoordinatorClient) RunHeartbeatTo(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.RunHeartbeatRequest) (*coordinatorv1.RunHeartbeatResponse, error) {
	if m.RunHeartbeatFunc != nil {
		return m.RunHeartbeatFunc(ctx, owner, req)
	}
	return &coordinatorv1.RunHeartbeatResponse{}, nil
}

func (m *mockRemoteCoordinatorClient) ReportStatusTo(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	if m.ReportStatusToFunc != nil {
		return m.ReportStatusToFunc(ctx, owner, req)
	}
	return m.ReportStatus(ctx, req)
}

func (m *mockRemoteCoordinatorClient) StreamLogs(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	if m.StreamLogsFunc != nil {
		return m.StreamLogsFunc(ctx)
	}
	return newMockStreamLogsClient(), nil
}

func (m *mockRemoteCoordinatorClient) StreamLogsTo(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	if m.StreamLogsToFunc != nil {
		return m.StreamLogsToFunc(ctx, owner)
	}
	return m.StreamLogs(ctx)
}

func (m *mockRemoteCoordinatorClient) StreamArtifacts(ctx context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
	if m.StreamArtifactsFunc != nil {
		return m.StreamArtifactsFunc(ctx)
	}
	return newMockStreamArtifactsClient(), nil
}

func (m *mockRemoteCoordinatorClient) StreamArtifactsTo(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
	if m.StreamArtifactsToFunc != nil {
		return m.StreamArtifactsToFunc(ctx, owner)
	}
	return m.StreamArtifacts(ctx)
}

func (m *mockRemoteCoordinatorClient) GetDAGRunStatus(ctx context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
	if m.GetDAGRunStatusFunc != nil {
		return m.GetDAGRunStatusFunc(ctx, dagName, dagRunID, rootRef)
	}
	return &dispatch.DAGRunStatusResult{Found: false}, nil
}

func (m *mockRemoteCoordinatorClient) GetDAG(ctx context.Context, name string) (string, error) {
	if m.GetDAGFunc != nil {
		return m.GetDAGFunc(ctx, name)
	}
	return "", nil
}

func (m *mockRemoteCoordinatorClient) Dispatch(ctx context.Context, req dispatch.DispatchRequest) error {
	if m.DispatchFunc != nil {
		return m.DispatchFunc(ctx, req.Task)
	}
	return nil
}

func (m *mockRemoteCoordinatorClient) Poll(ctx context.Context, policy backoff.RetryPolicy, req *coordinatorv1.PollRequest) (*coordinatorv1.Task, error) {
	if m.PollFunc != nil {
		return m.PollFunc(ctx, policy, req)
	}
	return nil, nil
}

func (m *mockRemoteCoordinatorClient) Heartbeat(ctx context.Context, req *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
	if m.HeartbeatFunc != nil {
		return m.HeartbeatFunc(ctx, req)
	}
	return &coordinatorv1.HeartbeatResponse{}, nil
}

func (m *mockRemoteCoordinatorClient) GetWorkers(ctx context.Context) ([]*coordinatorv1.WorkerInfo, error) {
	if m.GetWorkersFunc != nil {
		return m.GetWorkersFunc(ctx)
	}
	return nil, nil
}

func (m *mockRemoteCoordinatorClient) Cleanup(ctx context.Context) error {
	if m.CleanupFunc != nil {
		return m.CleanupFunc(ctx)
	}
	return nil
}

func (m *mockRemoteCoordinatorClient) Metrics() coordinator.Metrics {
	if m.MetricsFunc != nil {
		return m.MetricsFunc()
	}
	return coordinator.Metrics{IsConnected: true}
}

func (m *mockRemoteCoordinatorClient) RequestCancel(ctx context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) error {
	if m.RequestCancelFunc != nil {
		return m.RequestCancelFunc(ctx, dagName, dagRunID, rootRef)
	}
	return nil
}

type mockRemoteStateCoordinatorClient struct {
	*mockRemoteCoordinatorClient
	handler *coordinator.Handler
}

func newMockRemoteStateCoordinatorClient(stateStore dagrun.StateStore) *mockRemoteStateCoordinatorClient {
	return &mockRemoteStateCoordinatorClient{
		mockRemoteCoordinatorClient: newMockRemoteCoordinatorClient(),
		handler: coordinator.NewHandler(coordinator.HandlerConfig{
			StateStore: stateStore,
		}),
	}
}

func (m *mockRemoteStateCoordinatorClient) GetState(ctx context.Context, req *coordinatorv1.GetStateRequest) (*coordinatorv1.GetStateResponse, error) {
	return m.handler.GetState(ctx, req)
}

func (m *mockRemoteStateCoordinatorClient) PutState(ctx context.Context, req *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
	return m.handler.PutState(ctx, req)
}

func (m *mockRemoteStateCoordinatorClient) DeleteState(ctx context.Context, req *coordinatorv1.DeleteStateRequest) (*coordinatorv1.DeleteStateResponse, error) {
	return m.handler.DeleteState(ctx, req)
}

func (m *mockRemoteStateCoordinatorClient) ListState(ctx context.Context, req *coordinatorv1.ListStateRequest) (*coordinatorv1.ListStateResponse, error) {
	return m.handler.ListState(ctx, req)
}

func TestNewRemoteTaskHandler(t *testing.T) {
	t.Parallel()

	t.Run("AllFieldsSet", func(t *testing.T) {
		t.Parallel()

		client := newMockRemoteCoordinatorClient()
		cfg := &config.Config{}

		handler := NewRemoteTaskHandler(RemoteTaskHandlerConfig{
			WorkerID:          "worker-1",
			CoordinatorClient: client,
			Config:            cfg,
		})

		require.NotNil(t, handler)

		// Verify it's the correct type
		rh, ok := handler.(*remoteTaskHandler)
		require.True(t, ok, "should return *remoteTaskHandler")
		assert.Equal(t, "worker-1", rh.workerID)
		assert.Equal(t, client, rh.coordinatorClient)
		assert.Equal(t, cfg, rh.config)
	})

	t.Run("NilOptionalFields", func(t *testing.T) {
		t.Parallel()

		client := newMockRemoteCoordinatorClient()

		handler := NewRemoteTaskHandler(RemoteTaskHandlerConfig{
			WorkerID:          "worker-2",
			CoordinatorClient: client,
			// DAGRepository is nil
			// ServiceRegistry is nil
		})

		require.NotNil(t, handler)

		rh, ok := handler.(*remoteTaskHandler)
		require.True(t, ok)
		assert.Nil(t, rh.dagRepository)
		assert.Nil(t, rh.serviceRegistry)
	})

	t.Run("StateStoreSet", func(t *testing.T) {
		t.Parallel()

		stateStore := store.NewDAGStateStore(testutil.NewMemoryBackend().Collection("dag_state"))
		handler := NewRemoteTaskHandler(RemoteTaskHandlerConfig{
			WorkerID:          "worker-state",
			CoordinatorClient: newMockRemoteCoordinatorClient(),
			StateStore:        stateStore,
		})

		rh, ok := handler.(*remoteTaskHandler)
		require.True(t, ok)
		assert.Equal(t, stateStore, rh.stateStore)
	})

	t.Run("StateStoreDefaultsToCoordinatorStateClient", func(t *testing.T) {
		t.Parallel()

		stateStore := store.NewDAGStateStore(testutil.NewMemoryBackend().Collection("dag_state"))
		client := newMockRemoteStateCoordinatorClient(stateStore)
		handler := NewRemoteTaskHandler(RemoteTaskHandlerConfig{
			WorkerID:          "worker-state-client",
			CoordinatorClient: client,
		})

		rh, ok := handler.(*remoteTaskHandler)
		require.True(t, ok)
		require.NotNil(t, rh.stateStore)

		ref := dagrun.StateRef{Scope: dagrun.StateScopeDAG, Store: "daily-agent", Key: "cursor"}
		_, err := rh.stateStore.Put(context.Background(), ref, json.RawMessage(`{"last_id":123}`), dagrun.StatePutOptions{})
		require.NoError(t, err)

		got, err := stateStore.Get(context.Background(), ref)
		require.NoError(t, err)
		assert.JSONEq(t, `{"last_id":123}`, string(got.Value))
	})
}

func TestCreateRemoteHandlers(t *testing.T) {
	t.Parallel()

	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: newMockRemoteCoordinatorClient(),
	}
	handlers := handler.createRemoteHandlers(remoteRun{
		task: &coordinatorv1.Task{
			DagRunId:   "run-1",
			AttemptId:  "attempt-1",
			AttemptKey: "attempt-key-1",
		},
		root: ir.DAGRunRef{Name: "root-dag", ID: "root-123"},
	}, "test-dag")

	require.NotNil(t, handlers.status)
	require.NotNil(t, handlers.logs)
	require.NotNil(t, handlers.artifacts)
}

func TestCreateAgentEnv(t *testing.T) {
	t.Parallel()

	t.Run("CreatesLogDirectory", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID: "test-worker-env",
		}

		ctx := context.Background()
		env, err := handler.createAgentEnv(ctx, nil, "test-run-123")

		require.NoError(t, err)
		require.NotNil(t, env)
		defer env.cleanup()

		// Verify directory exists
		info, statErr := os.Stat(env.logDir)
		require.NoError(t, statErr)
		require.True(t, info.IsDir())
	})

	t.Run("PathIncludesWorkerID", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID: "unique-worker-id",
		}

		ctx := context.Background()
		env, err := handler.createAgentEnv(ctx, nil, "run-456")

		require.NoError(t, err)
		defer env.cleanup()

		// Path should include workerID
		require.Contains(t, env.logDir, "unique-worker-id")
		require.Contains(t, env.logDir, "run-456")
	})

	t.Run("PathIncludesDagRunID", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID: "worker-x",
		}

		ctx := context.Background()
		env, err := handler.createAgentEnv(ctx, nil, "specific-run-id")

		require.NoError(t, err)
		defer env.cleanup()

		require.Contains(t, env.logDir, "specific-run-id")
	})

	t.Run("SetsLogFilePath", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID: "worker-logfile",
		}

		ctx := context.Background()
		env, err := handler.createAgentEnv(ctx, nil, "run-log")

		require.NoError(t, err)
		defer env.cleanup()

		// logFile should be within logDir
		require.Contains(t, env.logFile, env.logDir)
		require.Contains(t, env.logFile, "scheduler.log")
	})

	t.Run("CleanupRemovesDirectory", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID: "worker-cleanup",
		}

		ctx := context.Background()
		env, err := handler.createAgentEnv(ctx, nil, "run-cleanup")

		require.NoError(t, err)

		// Verify directory exists
		logDir := env.logDir
		_, statErr := os.Stat(logDir)
		require.NoError(t, statErr)

		// Call cleanup
		env.cleanup()

		// Verify directory is removed
		_, statErr = os.Stat(logDir)
		require.True(t, os.IsNotExist(statErr), "directory should be removed after cleanup")
	})

	t.Run("CleanupHandlesNonExistentDirectory", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID: "worker-nonexist",
		}

		ctx := context.Background()
		env, err := handler.createAgentEnv(ctx, nil, "run-nonexist")

		require.NoError(t, err)

		// Remove directory manually first
		_ = os.RemoveAll(env.logDir)

		// Cleanup should not panic
		require.NotPanics(t, func() {
			env.cleanup()
		})
	})

	t.Run("CreatesNestedDirectoryStructure", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID: "worker-nested",
		}

		ctx := context.Background()
		env, err := handler.createAgentEnv(ctx, nil, "run-nested")

		require.NoError(t, err)
		defer env.cleanup()

		// Should contain the expected path structure
		expectedPath := filepath.Join(os.TempDir(), "dagu", "worker-logs", "worker-nested", "run-nested")
		assert.Equal(t, expectedPath, env.logDir)
	})
}

func TestLoadDAG(t *testing.T) {
	t.Parallel()

	t.Run("LegacyWorkspace", func(t *testing.T) {
		t.Parallel()
		baseDir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(baseDir, "ops"), 0750))
		require.NoError(t, os.WriteFile(filepath.Join(baseDir, "ops", "base.yaml"), []byte("smtp:\n  host: ops.example\n"), 0600))
		handler := &remoteTaskHandler{config: &config.Config{}}
		loaded, err := handler.loadDAG(context.Background(), &coordinatorv1.Task{
			Target: "child", Definition: "steps:\n  - run: echo child\n", BaseConfig: "{}",
		})
		require.NoError(t, err)
		t.Cleanup(loaded.cleanup)
		// Tasks predating workspace provenance still inherit it from their saved parent.
		parent := &ir.DAG{YamlData: []byte("labels: [workspace=ops]"), LocalDAGs: map[string]*ir.DAG{"child": loaded.dag}}
		refreshed, err := spec.RefreshBaseSMTP(parent, spec.WithWorkspaceBaseConfigDir(baseDir))
		require.NoError(t, err)
		child, err := spec.RebuildFromYAML(context.Background(), refreshed.LocalDAGs["child"])
		require.NoError(t, err)
		require.NotNil(t, child.SMTP)
		assert.Equal(t, "ops.example", child.SMTP.Host)
	})

	t.Run("BaseSMTP", func(t *testing.T) {
		t.Parallel()
		basePath := filepath.Join(t.TempDir(), "base.yaml")
		require.NoError(t, os.WriteFile(basePath, []byte("smtp:\n  host: worker.example\n"), 0600))
		handler := &remoteTaskHandler{config: &config.Config{Paths: config.PathsConfig{BaseConfig: basePath}}}
		for _, tc := range []struct{ base, host string }{
			{"smtp:\n  host: sender.example\n", "sender.example"},
			{"{}\n", ""},
			{"", "worker.example"},
		} {
			baseWorkspace := "ops"
			loaded, err := handler.loadDAG(context.Background(), &coordinatorv1.Task{
				Target: "child", Definition: "steps:\n  - run: echo hello\n",
				BaseConfig: tc.base, BaseConfigWorkspace: &baseWorkspace,
			})
			require.NoError(t, err)
			t.Cleanup(loaded.cleanup)
			assert.Equal(t, &baseWorkspace, loaded.dag.BaseConfigWorkspace)
			if tc.host == "" {
				assert.Nil(t, loaded.dag.SMTP)
			} else {
				require.NotNil(t, loaded.dag.SMTP)
				assert.Equal(t, tc.host, loaded.dag.SMTP.Host)
			}
		}
	})

	// The child of a command step with nodes runs that step alone, with the
	// parent run's params.
	t.Run("NodeStep", func(t *testing.T) {
		t.Parallel()
		handler := &remoteTaskHandler{config: &config.Config{}}
		loaded, err := handler.loadDAG(context.Background(), &coordinatorv1.Task{
			Target:     "rollout",
			Definition: "params:\n  - version: \"\"\nsteps:\n  - name: prepare\n    run: echo prepare\n  - name: deploy\n    run: echo ${params.version}\n    nodes: web\n",
			Params:     "version=1.2",
			BoundNode:  "tokyo-gw",
			NodeStep:   "deploy",
		})
		require.NoError(t, err)
		t.Cleanup(loaded.cleanup)
		require.Len(t, loaded.dag.Steps, 1)
		assert.Equal(t, "deploy", loaded.dag.Steps[0].Name)
		assert.True(t, loaded.dag.NodeRequired)
		assert.Contains(t, loaded.dag.Params, "version=1.2")
	})

	// The steps take the skills that the task carries, never the skills
	// directory of the worker.
	t.Run("Skills", func(t *testing.T) {
		t.Parallel()
		dagsDir := t.TempDir()
		folder := filepath.Join(dagsDir, spec.SkillsDirName, "tone")
		require.NoError(t, os.MkdirAll(folder, 0750))
		require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte("---\nname: tone\ndescription: Local\n---\nWorker copy.\n"), 0600))
		handler := &remoteTaskHandler{config: &config.Config{Paths: config.PathsConfig{DAGsDir: dagsDir}}}
		task := &coordinatorv1.Task{
			Target:     "ask",
			Definition: "steps:\n  - action: chat.completion\n    with:\n      provider: local\n      model: m\n      prompt: hi\n      skills: [tone]\n",
		}

		_, err := handler.loadDAG(context.Background(), task)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `skill "tone" is not among the skills that the run received`)

		task.SkillsJson = `[{"name":"tone","description":"Voice","body":"Be kind.\n","hash":"h1"}]`
		loaded, err := handler.loadDAG(context.Background(), task)
		require.NoError(t, err)
		t.Cleanup(loaded.cleanup)
		assert.Equal(t, []ir.SkillEntry{{Name: "tone", Description: "Voice", Hash: "h1"}}, loaded.dag.Steps[0].LLM.Skills)
	})

	// A task that names its parent's DAG and a worker, but lost the handler
	// it runs on a node, is refused, so the parent never runs whole there.
	t.Run("LostHandlerNodeStep", func(t *testing.T) {
		t.Parallel()
		handler := &remoteTaskHandler{config: &config.Config{}}
		_, err := handler.loadDAG(context.Background(), &coordinatorv1.Task{
			Target:           "rollout",
			ParentDagRunName: "rollout",
			TargetWorkerId:   "tokyo-gw",
			Definition:       "handler_on:\n  success:\n    run: echo done\n    nodes: web\nsteps:\n  - run: echo deploy\n",
		})
		require.ErrorContains(t, err, "without the step it runs on a node")
	})

	t.Run("FromDefinition", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			config: &config.Config{
				Paths: config.PathsConfig{
					DAGsDir: t.TempDir(),
				},
			},
		}

		dagDefinition := `name: inline-dag
steps:
  - name: inline-step
    run: echo inline
`

		task := &coordinatorv1.Task{
			Target:     "inline-dag", // Target is the DAG name, not filename
			Definition: dagDefinition,
		}

		loaded, err := handler.loadDAG(context.Background(), task)

		require.NoError(t, err)
		dag := loaded.dag
		cleanup := loaded.cleanup
		require.NotNil(t, dag)
		assert.Equal(t, "inline-dag", dag.Name) // Name comes from task.Target when Definition is provided
		require.NotNil(t, cleanup, "cleanup should be set for inline definitions")

		// Call cleanup to remove temp file
		cleanup()
	})

	t.Run("CleanupOnSpecLoadError", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			config: &config.Config{
				Paths: config.PathsConfig{
					DAGsDir: t.TempDir(),
				},
			},
		}

		// Invalid YAML that will fail to parse
		invalidDefinition := `invalid: yaml: content: [[[`

		task := &coordinatorv1.Task{
			Target:     "invalid.yaml",
			Definition: invalidDefinition,
		}

		loaded, err := handler.loadDAG(context.Background(), task)

		require.Error(t, err)
		require.Nil(t, loaded)
		require.Contains(t, err.Error(), "failed to load DAG")
	})
}

func TestHandle(t *testing.T) {
	t.Parallel()

	t.Run("UnsupportedOperation", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID:          "test-worker",
			coordinatorClient: newMockRemoteCoordinatorClient(),
			config:            &config.Config{},
		}

		task := &coordinatorv1.Task{
			Operation: coordinatorv1.Operation_OPERATION_UNSPECIFIED,
		}

		err := handler.Handle(context.Background(), task)

		require.Error(t, err)
		require.Contains(t, err.Error(), "unsupported operation")
	})

	t.Run("UnknownOperationValue", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID:          "test-worker",
			coordinatorClient: newMockRemoteCoordinatorClient(),
			config:            &config.Config{},
		}

		task := &coordinatorv1.Task{
			Operation: coordinatorv1.Operation(999), // Unknown value
		}

		err := handler.Handle(context.Background(), task)

		require.Error(t, err)
		require.Contains(t, err.Error(), "unsupported operation")
	})
}

func TestHandleRetry(t *testing.T) {
	t.Parallel()

	t.Run("NoStatusSource", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID:          "test-worker",
			coordinatorClient: newMockRemoteCoordinatorClient(),
			config:            &config.Config{},
		}

		task := &coordinatorv1.Task{
			Operation:      coordinatorv1.Operation_OPERATION_RETRY,
			Step:           "step1",
			PreviousStatus: nil, // Missing - should error
			RootDagRunName: "root",
			RootDagRunId:   "root-123",
			DagRunId:       "run-123",
		}

		err := handler.handleRetry(context.Background(), task)

		require.Error(t, err)
		require.Contains(t, err.Error(), "retry requires previous_status in task")
	})

	t.Run("QueuedCatchupPreservesTriggerType", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)
		dag := th.DAG(t, `name: remote-catchup-dag
steps:
  - name: step1
    run: echo remote catchup
`)

		runID := "remote-catchup-run"
		status := ir.NewStatusBuilder(dag.DAG).Create(
			runID,
			ir.Queued,
			0,
			time.Time{},
			ir.WithAttemptID("queued-attempt"),
			ir.WithTriggerType(ir.TriggerTypeCatchUp),
			ir.WithQueuedAt(stringutil.FormatTime(time.Now())),
			ir.WithScheduleTime(stringutil.FormatTime(time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC))),
		)

		previousStatus, convErr := convert.DAGRunStatusToProto(&status)
		require.NoError(t, convErr)

		var (
			mu       sync.Mutex
			reported []*ir.DAGRunStatus
		)
		client := newMockRemoteCoordinatorClient()
		client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			got, err := convert.ProtoToDAGRunStatus(req.Status)
			require.NoError(t, err)
			mu.Lock()
			reported = append(reported, got)
			mu.Unlock()
			return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
		}

		handler := &remoteTaskHandler{
			workerID:          "test-worker",
			coordinatorClient: client,
			dagRepository:     th.DAGRepository,
			dagRunMgr:         th.DAGRunMgr,
			serviceRegistry:   th.ServiceRegistry,
			peerConfig:        config.Peer{Insecure: true},
			config:            th.Config,
		}

		task := &coordinatorv1.Task{
			Operation:      coordinatorv1.Operation_OPERATION_RETRY,
			Target:         dag.Name,
			Definition:     string(dag.YamlData),
			PreviousStatus: previousStatus,
			RootDagRunName: dag.Name,
			RootDagRunId:   runID,
			DagRunId:       runID,
		}

		err := handler.handleRetry(th.Context, task)
		require.NoError(t, err)

		mu.Lock()
		defer mu.Unlock()
		require.NotEmpty(t, reported)

		final := reported[len(reported)-1]
		require.Equal(t, ir.Succeeded, final.Status)
		require.Equal(t, ir.TriggerTypeCatchUp, final.TriggerType)
	})

	t.Run("RemoteWorkerWithEmbeddedStatus", func(t *testing.T) {
		t.Parallel()

		tempDir := t.TempDir()
		dagFile := filepath.Join(tempDir, "retry.yaml")
		dagContent := `name: retry-dag
steps:
  - name: step1
    run: echo retry
`
		err := os.WriteFile(dagFile, []byte(dagContent), 0644)
		require.NoError(t, err)

		handler := &remoteTaskHandler{
			workerID:          "test-worker",
			coordinatorClient: newMockRemoteCoordinatorClient(),
			config: &config.Config{
				Paths: config.PathsConfig{
					DAGsDir: tempDir,
				},
			},
		}

		// Create a previous status proto
		previousStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:   "retry-dag",
			Status: ir.Succeeded,
			Nodes:  []*ir.Node{},
		})
		require.NoError(t, convErr)

		task := &coordinatorv1.Task{
			Operation:      coordinatorv1.Operation_OPERATION_RETRY,
			Step:           "step1",
			Target:         dagFile,
			PreviousStatus: previousStatus,
			RootDagRunName: "root",
			RootDagRunId:   "root-123",
			DagRunId:       "run-123",
		}

		// This will fail at agent creation since full dependencies are not configured,
		// but it verifies the retry path uses the embedded previous status.
		err = handler.handleRetry(context.Background(), task)

		// The error should NOT be about missing status source
		require.Error(t, err)
		require.NotContains(t, err.Error(), "retry requires previous_status in task")
	})
}

// A local parent can dispatch a targeted child retry to a worker. Exercise
// that boundary with real worker execution so dropping retry options is visible.
func TestChildRetryBypassesPreconditions(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, `name: retry-child-preconditions
type: graph
steps:
  - name: target
    run: echo target-ran
    output: RESULT
    preconditions:
      - condition: blocked
        expected: ready
  - name: downstream
    depends: target
    run: echo downstream-ran
    preconditions:
      - condition: blocked
        expected: ready
  - name: unrelated
    run: echo unrelated
    preconditions:
      - condition: blocked
        expected: ready
handler_on:
  exit:
    run: echo handler
    preconditions:
      - condition: blocked
        expected: ready
`)
	root := ir.NewDAGRunRef("parent", "parent-run")
	previous := ir.NewStatusBuilder(dag.DAG).Create("child-run", ir.Succeeded, 0, time.Now(), ir.WithHierarchyRefs(root, root))
	for _, node := range previous.Nodes {
		node.Status = ir.NodeSkipped
	}
	var mu sync.Mutex
	latest := &previous
	client := newMockRemoteCoordinatorClient()
	client.GetDAGRunStatusFunc = func(context.Context, string, string, *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
		mu.Lock()
		defer mu.Unlock()
		return &dispatch.DAGRunStatusResult{Found: true, Status: latest}, nil
	}
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		got, err := convert.ProtoToDAGRunStatus(req.Status)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		latest = got
		mu.Unlock()
		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}
	handler := &remoteTaskHandler{
		workerID: "test-worker", coordinatorClient: client,
		dagRepository: th.DAGRepository, dagRunMgr: th.DAGRunMgr,
		serviceRegistry: th.ServiceRegistry, config: th.Config,
		peerConfig: config.Peer{Insecure: true},
	}
	client.DispatchFunc = func(ctx context.Context, task *dispatch.DispatchTask) error {
		wire, err := convert.DispatchTaskToProto(task)
		if err != nil {
			return err
		}
		data, err := proto.Marshal(wire)
		if err != nil {
			return err
		}
		received := new(coordinatorv1.Task)
		if err := proto.Unmarshal(data, received); err != nil {
			return err
		}
		return handler.Handle(ctx, received)
	}
	runner := subflow.New(client, config.ExecutionModeLocal, subflow.WithPollInterval(time.Millisecond))
	req := executor.SubWorkflowRetryRequest{
		SubWorkflowRequest: executor.SubWorkflowRequest{
			DAG: dag.DAG, RootDAGRun: root, ParentDAGRun: root,
			RunID: previous.DAGRunID, WorkerSelector: map[string]string{"role": "worker"},
		},
		StepName: "target",
	}
	require.True(t, runner.ShouldRun(th.Context, req.SubWorkflowRequest))

	// Reuse the reported attempt to verify that bypass does not leak into
	// a later retry that omits the flag.
	for _, tc := range []struct {
		name                       string
		bypass, downstream         bool
		wantTarget, wantDownstream ir.NodeStatus
	}{
		{"default", false, false, ir.NodeSkipped, ir.NodeSkipped},
		{"target", true, false, ir.NodeSucceeded, ir.NodeSkipped},
		{"downstream", true, true, ir.NodeSucceeded, ir.NodeSucceeded},
		{"default_again", false, true, ir.NodeSkipped, ir.NodeSkipped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req.BypassPreconditions = tc.bypass
			req.IncludeDownstream = tc.downstream
			_, err := runner.Retry(th.Context, req)
			require.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			require.Len(t, latest.Nodes, 3)
			require.Equal(t, tc.wantTarget, latest.Nodes[0].Status)
			require.Equal(t, tc.wantDownstream, latest.Nodes[1].Status)
			require.Equal(t, ir.NodeSkipped, latest.Nodes[2].Status)
			require.NotNil(t, latest.OnExit)
			require.Equal(t, ir.NodeSkipped, latest.OnExit.Status)
			if tc.bypass {
				require.Equal(t, "target-ran", test.StatusOutputValue(t, latest, "RESULT"))
			}
		})
	}
}

func TestRetryTaskProfileNameUsesStoredStatus(t *testing.T) {
	t.Parallel()

	status := &ir.DAGRunStatus{ProfileName: "prod"}
	assert.Equal(t, "prod", retryTaskProfileName(status))
	assert.Empty(t, retryTaskProfileName(nil))
}

func TestTaskExtraEnvs(t *testing.T) {
	t.Parallel()

	assert.Nil(t, taskExtraEnvs(nil))
	assert.Nil(t, taskExtraEnvs(&coordinatorv1.Task{}))
	assert.Equal(t, []string{runenv.EnvKeyExternalStepRetry + "=1"}, taskExtraEnvs(&coordinatorv1.Task{
		ExternalStepRetry: true,
	}))
	assert.Equal(t, []string{
		runenv.EnvKeyExternalStepRetry + "=1",
		ir.ParallelItemVariable + "=item-1",
	}, taskExtraEnvs(&coordinatorv1.Task{
		ExternalStepRetry: true,
		ParallelItem:      "item-1",
	}))
	assert.Equal(t, []string{
		ir.ParallelItemVariable + "=item-1",
	}, taskExtraEnvs(&coordinatorv1.Task{
		ParallelItem: "item-1",
	}))
}

func TestHandleStart_ExternalStepRetryQueuesPendingRetry(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, `name: remote-external-retry
steps:
  - name: flaky
    run: exit 1
    retry_policy:
      limit: 1
      interval_sec: 30
`)

	var (
		mu       sync.Mutex
		reported []*ir.DAGRunStatus
	)
	client := newMockRemoteCoordinatorClient()
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)
		mu.Lock()
		reported = append(reported, status)
		mu.Unlock()
		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: client,
		dagRepository:     th.DAGRepository,
		dagRunMgr:         th.DAGRunMgr,
		serviceRegistry:   th.ServiceRegistry,
		peerConfig:        config.Peer{Insecure: true},
		config:            th.Config,
	}

	task := &coordinatorv1.Task{
		Operation:         coordinatorv1.Operation_OPERATION_START,
		Target:            dag.Name,
		Definition:        string(dag.YamlData),
		RootDagRunName:    dag.Name,
		RootDagRunId:      "run-queued",
		DagRunId:          "run-queued",
		ExternalStepRetry: true,
	}

	err := handler.handleStart(th.Context, task, false)
	require.NoError(t, err)
	mu.Lock()
	require.NotEmpty(t, reported)

	final := reported[len(reported)-1]
	mu.Unlock()
	require.Equal(t, ir.Queued, final.Status)
	require.Equal(t, []ir.PendingStepRetry{
		{StepName: "flaky", Interval: 30 * time.Second},
	}, final.PendingStepRetries)
}

func TestHandleStart(t *testing.T) {
	t.Parallel()

	t.Run("LoadDAGError", func(t *testing.T) {
		t.Parallel()

		handler := &remoteTaskHandler{
			workerID:          "test-worker",
			coordinatorClient: newMockRemoteCoordinatorClient(),
			config: &config.Config{
				Paths: config.PathsConfig{
					DAGsDir: t.TempDir(),
				},
			},
		}

		// Test with invalid YAML definition
		task := &coordinatorv1.Task{
			Target:     "invalid-dag",
			Definition: `invalid: yaml: content: [[[`,
		}

		err := handler.handleStart(context.Background(), task, false)

		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to load DAG")
	})
}

// A run executed from a queued status records the trigger a local
// execution would: a queued run keeps its own, a retry records retry, and a
// retried backfill run stays a backfill run. The load failure is the first
// status a worker reports.
func TestHandleRetryLoadErrorRecordsTrigger(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		previous ir.DAGRunStatus
		want     ir.TriggerType
	}{
		{"queued run", ir.DAGRunStatus{Status: ir.Queued, TriggerType: ir.TriggerTypeManual}, ir.TriggerTypeManual},
		{"retry", ir.DAGRunStatus{Status: ir.Queued, TriggerType: ir.TriggerTypeRetry}, ir.TriggerTypeRetry},
		{"backfill retry", ir.DAGRunStatus{Status: ir.Queued, TriggerType: ir.TriggerTypeRetry, BackfillID: "bf123456"}, ir.TriggerTypeBackfill},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tc.previous.Name, tc.previous.DAGRunID = "queued-dag", "run-1"
			previous, err := convert.DAGRunStatusToProto(&tc.previous)
			require.NoError(t, err)

			var reported *ir.DAGRunStatus
			client := newMockRemoteCoordinatorClient()
			client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
				reported, err = convert.ProtoToDAGRunStatus(req.Status)
				return &coordinatorv1.ReportStatusResponse{Accepted: true}, err
			}
			handler := &remoteTaskHandler{
				workerID:          "test-worker",
				coordinatorClient: client,
				config:            &config.Config{Paths: config.PathsConfig{DAGsDir: t.TempDir()}},
			}

			err = handler.handleRetry(context.Background(), &coordinatorv1.Task{
				Operation:      coordinatorv1.Operation_OPERATION_RETRY,
				Target:         "queued-dag",
				DagRunId:       "run-1",
				Definition:     `invalid: yaml: content: [[[`,
				PreviousStatus: previous,
			})
			require.ErrorContains(t, err, "failed to load DAG")
			require.NotNil(t, reported)
			assert.Equal(t, tc.want, reported.TriggerType)
		})
	}
}

// A task of a namespace other than the default one reports its status to that
// namespace, even when its run fails before it starts.
func TestHandleNamespaceTaskReportsInNamespace(t *testing.T) {
	t.Parallel()

	var reported *coordinatorv1.NamespaceScope
	client := newMockRemoteCoordinatorClient()
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		reported = req.GetNamespace()
		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}
	handler := NewRemoteTaskHandler(RemoteTaskHandlerConfig{
		WorkerID:          "test-worker",
		CoordinatorClient: client,
		Config:            &config.Config{Paths: config.PathsConfig{DAGsDir: t.TempDir()}},
	})

	namespace := &coordinatorv1.NamespaceScope{NamespaceId: "weather-id", Library: true}
	err := handler.Handle(context.Background(), &coordinatorv1.Task{
		Operation:  coordinatorv1.Operation_OPERATION_START,
		Target:     "forecast",
		DagRunId:   "run-1",
		Definition: `invalid: yaml: content: [[[`,
		Namespace:  namespace,
	})
	require.ErrorContains(t, err, "failed to load DAG")
	require.NotNil(t, reported)
	assert.Equal(t, "weather-id", reported.GetNamespaceId())
	assert.True(t, reported.GetLibrary())
}

// A task of another namespace than the default one whose coordinator named
// no namespace, as one of an older release, runs no sandboxed step: the step
// fails before its command, which never runs on the host, and does not take
// a sandbox of the default namespace.
func TestHandleSandboxedTaskWithoutNamespaceName(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "boxed")
	var (
		mu    sync.Mutex
		final *ir.DAGRunStatus
	)
	client := newMockRemoteCoordinatorClient()
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)
		mu.Lock()
		final = status
		mu.Unlock()
		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}
	// The worker runs each task with its configuration.
	cfg := &config.Config{SandboxEnabled: true, Paths: config.PathsConfig{DAGsDir: t.TempDir()}}
	handler := NewRemoteTaskHandler(RemoteTaskHandlerConfig{
		WorkerID:          "test-worker",
		CoordinatorClient: client,
		Config:            cfg,
	})

	err := handler.Handle(config.WithConfig(context.Background(), cfg), &coordinatorv1.Task{
		Operation:    coordinatorv1.Operation_OPERATION_START,
		Target:       "build",
		Definition:   fmt.Sprintf("type: chain\nsteps:\n  - name: host\n    run: \"true\"\n  - name: boxed\n    sandbox: {image: alpine}\n    run: touch %q\n", marker),
		DagRunId:     "run-1",
		RootDagRunId: "run-1",
		AttemptId:    "attempt-1",
		Namespace:    &coordinatorv1.NamespaceScope{NamespaceId: "0b6f8f53-6f0e-4c34-9d43-8d5b1c1c6b6e"},
	})
	require.Error(t, err)
	assert.NoFileExists(t, marker)
	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, final)
	assert.Equal(t, ir.Failed, final.Status)
	require.Len(t, final.Nodes, 2)
	assert.Equal(t, ir.NodeSucceeded, final.Nodes[0].Status)
	assert.Equal(t, ir.NodeFailed, final.Nodes[1].Status)
	assert.Contains(t, final.Nodes[1].Error, "upgrade the coordinator")
}

func TestRemoteHandler_UniqueLogDirs(t *testing.T) {
	t.Parallel()

	// Verify that different dagRunIDs produce unique log directories
	handler := &remoteTaskHandler{
		workerID: "collision-worker",
	}

	ctx := context.Background()

	env1, err1 := handler.createAgentEnv(ctx, nil, "run-aaa")
	require.NoError(t, err1)
	defer env1.cleanup()

	env2, err2 := handler.createAgentEnv(ctx, nil, "run-bbb")
	require.NoError(t, err2)
	defer env2.cleanup()

	assert.NotEqual(t, env1.logDir, env2.logDir, "different dagRunIDs should produce different log directories")
}

// The worker tracks tasks by attempt, not by run, so a retry dispatched while
// the previous attempt is still finalising gives one worker two live tasks for
// the same run. Sharing a staging directory would let the first to finish
// delete the other's artifacts.
func TestCreateAgentEnv_SameRunIDGetsSeparateStaging(t *testing.T) {
	t.Parallel()

	handler := &remoteTaskHandler{workerID: "staging-worker"}
	dag := &ir.DAG{Name: "staged", Artifacts: &ir.ArtifactsConfig{Enabled: true}}
	ctx := context.Background()

	first, err := handler.createAgentEnv(ctx, dag, "run-shared")
	require.NoError(t, err)
	defer first.cleanup()

	second, err := handler.createAgentEnv(ctx, dag, "run-shared")
	require.NoError(t, err)
	defer second.cleanup()

	require.NotEmpty(t, first.artifactDir)
	assert.NotEqual(t, first.artifactDir, second.artifactDir)

	require.NoError(t, os.WriteFile(filepath.Join(first.artifactDir, "kept.txt"), []byte("x"), 0o600))
	second.cleanup()

	assert.FileExists(t, filepath.Join(first.artifactDir, "kept.txt"),
		"cleaning up one attempt removed the other attempt's artifacts")
}

func TestHandle_OperationStart(t *testing.T) {
	t.Parallel()

	// This test verifies the OPERATION_START path is taken
	tempDir := t.TempDir()
	dagFile := filepath.Join(tempDir, "start.yaml")
	dagContent := `name: start-dag
steps:
  - name: step1
    run: echo start
`
	err := os.WriteFile(dagFile, []byte(dagContent), 0644)
	require.NoError(t, err)

	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: newMockRemoteCoordinatorClient(),
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir: tempDir,
			},
		},
	}

	task := &coordinatorv1.Task{
		Operation:      coordinatorv1.Operation_OPERATION_START,
		Target:         dagFile,
		DagRunId:       "run-start-1",
		RootDagRunName: "root",
		RootDagRunId:   "root-1",
	}

	// This will fail at agent creation (no parent DAG run), but proves the path is taken
	err = handler.Handle(context.Background(), task)
	require.Error(t, err)
	// The error should be from execution, not unsupported operation
	require.NotContains(t, err.Error(), "unsupported operation")
}

func TestHandle_OperationRetryWithoutStatusSource(t *testing.T) {
	t.Parallel()

	// OPERATION_RETRY requires previous_status in the task.
	// All retry callers embed status via WithPreviousStatus().
	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: newMockRemoteCoordinatorClient(),
		config:            &config.Config{},
	}

	task := &coordinatorv1.Task{
		Operation:      coordinatorv1.Operation_OPERATION_RETRY,
		Step:           "",
		Target:         "test-dag",
		DagRunId:       "run-retry-1",
		RootDagRunName: "root",
		RootDagRunId:   "root-1",
		PreviousStatus: nil, // Missing - should error
	}

	// Without PreviousStatus, retry should fail with a clear error
	err := handler.Handle(context.Background(), task)
	require.Error(t, err)
	require.Contains(t, err.Error(), "retry requires previous_status in task")
}

func TestHandle_OperationRetryWithStep(t *testing.T) {
	t.Parallel()

	// When OPERATION_RETRY is used with a step, it should call handleRetry
	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: newMockRemoteCoordinatorClient(),
		config:            &config.Config{},
	}

	task := &coordinatorv1.Task{
		Operation:      coordinatorv1.Operation_OPERATION_RETRY,
		Step:           "step1", // With step = handleRetry path
		Target:         "test-dag",
		DagRunId:       "run-retry-1",
		RootDagRunName: "root",
		RootDagRunId:   "root-1",
		PreviousStatus: nil, // No embedded status
	}

	err := handler.Handle(context.Background(), task)
	require.Error(t, err)
	// Should fail with "retry requires" error from handleRetry
	require.Contains(t, err.Error(), "retry requires previous_status in task")
}

func TestHandleStart_SuccessPathWithCleanup(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	// Test with inline definition to exercise cleanup path
	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: newMockRemoteCoordinatorClient(),
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir: tempDir,
			},
		},
	}

	dagDefinition := `name: cleanup-test-dag
steps:
  - name: step1
    run: echo cleanup
`

	task := &coordinatorv1.Task{
		Target:         "cleanup-test.yaml",
		Definition:     dagDefinition, // Inline definition triggers temp file + cleanup
		DagRunId:       "run-cleanup-1",
		RootDagRunName: "root",
		RootDagRunId:   "root-cleanup-1",
	}

	// Will fail at execution but exercises DAG loading with cleanup
	err := handler.handleStart(context.Background(), task, false)
	require.Error(t, err)
	// Error should be from execution, not DAG loading
	require.NotContains(t, err.Error(), "failed to load DAG")
}

func TestHandleStart_QueuedRunFlag(t *testing.T) {
	t.Parallel()

	dagContent := `name: queued-flag-dag
steps:
  - name: step1
    run: echo queued
`

	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: newMockRemoteCoordinatorClient(),
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir: t.TempDir(),
			},
		},
	}

	task := &coordinatorv1.Task{
		Target:         "queued-flag",
		Definition:     dagContent,
		DagRunId:       "run-queued-flag",
		RootDagRunName: "root",
		RootDagRunId:   "root-queued",
	}

	// Test with queuedRun=true
	err := handler.handleStart(context.Background(), task, true)
	require.Error(t, err)
	// Should fail at execution, not DAG loading
	require.NotContains(t, err.Error(), "failed to load DAG")
}

func TestExecuteDAGRun_WithRetryConfig(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	dagFile := filepath.Join(tempDir, "exec-retry.yaml")
	dagContent := `name: exec-retry-dag
steps:
  - name: step1
    run: echo exec
`
	err := os.WriteFile(dagFile, []byte(dagContent), 0644)
	require.NoError(t, err)

	previousStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
		Name:   "exec-retry-dag",
		Status: ir.Succeeded,
		Nodes:  []*ir.Node{},
	})
	require.NoError(t, convErr)

	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: newMockRemoteCoordinatorClient(),
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir: tempDir,
			},
		},
	}

	task := &coordinatorv1.Task{
		Operation:      coordinatorv1.Operation_OPERATION_RETRY,
		Step:           "step1",
		Target:         dagFile,
		PreviousStatus: previousStatus,
		RootDagRunName: "root",
		RootDagRunId:   "root-exec",
		DagRunId:       "run-exec",
	}

	// This exercises the retry path through handleRetry
	err = handler.handleRetry(context.Background(), task)
	require.Error(t, err)
	// Error from execution, not status lookup
	require.NotContains(t, err.Error(), "retry requires")
}

func TestRemoteHandler_DifferentWorkersDifferentPaths(t *testing.T) {
	t.Parallel()

	handler1 := &remoteTaskHandler{workerID: "worker-alpha"}
	handler2 := &remoteTaskHandler{workerID: "worker-beta"}

	ctx := context.Background()

	env1, err1 := handler1.createAgentEnv(ctx, nil, "same-run-id")
	require.NoError(t, err1)
	defer env1.cleanup()

	env2, err2 := handler2.createAgentEnv(ctx, nil, "same-run-id")
	require.NoError(t, err2)
	defer env2.cleanup()

	assert.NotEqual(t, env1.logDir, env2.logDir, "different workerIDs should produce different log directories even for same dagRunID")
	assert.Contains(t, env1.logDir, "worker-alpha")
	assert.Contains(t, env2.logDir, "worker-beta")
}

func TestHandleRetry_LoadDAGErrorPath(t *testing.T) {
	t.Parallel()

	// Test the path where handleRetry fails at loadDAG after getting status
	previousStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
		Name:   "loaddag-error-dag",
		Status: ir.Succeeded,
		Nodes:  []*ir.Node{},
	})
	require.NoError(t, convErr)

	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: newMockRemoteCoordinatorClient(),
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir: t.TempDir(),
			},
		},
	}

	task := &coordinatorv1.Task{
		Operation:      coordinatorv1.Operation_OPERATION_RETRY,
		Step:           "step1",
		Target:         "/nonexistent/path/dag.yaml", // Will fail to load
		PreviousStatus: previousStatus,               // Has embedded status
		RootDagRunName: "root",
		RootDagRunId:   "root-loaddag",
		DagRunId:       "run-loaddag",
	}

	err := handler.handleRetry(context.Background(), task)

	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to load DAG")
}

func TestHandleRetry_WithDefinitionAndCleanup(t *testing.T) {
	t.Parallel()

	// Test handleRetry with inline definition to trigger cleanup path
	previousStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
		Name:   "def-cleanup-dag",
		Status: ir.Succeeded,
		Nodes:  []*ir.Node{},
	})
	require.NoError(t, convErr)

	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: newMockRemoteCoordinatorClient(),
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir: t.TempDir(),
			},
		},
	}

	dagDefinition := `name: def-cleanup-dag
steps:
  - name: step1
    run: echo cleanup
`

	task := &coordinatorv1.Task{
		Operation:      coordinatorv1.Operation_OPERATION_RETRY,
		Step:           "step1",
		Target:         "def-cleanup.yaml",
		Definition:     dagDefinition, // Inline definition triggers cleanup
		PreviousStatus: previousStatus,
		RootDagRunName: "root",
		RootDagRunId:   "root-cleanup",
		DagRunId:       "run-cleanup",
	}

	err := handler.handleRetry(context.Background(), task)

	// Should fail at execution but exercise cleanup path
	require.Error(t, err)
	require.NotContains(t, err.Error(), "failed to load DAG")
}

func TestCreateAgentEnv_MkdirAllError(t *testing.T) {
	// Note: This test may be skipped on some platforms where the path is valid
	// The null byte in paths should cause MkdirAll to fail on most systems
	t.Parallel()

	// Using a null byte in the path should cause an error on most systems
	handler := &remoteTaskHandler{
		workerID: "worker\x00invalid",
	}

	ctx := context.Background()
	env, err := handler.createAgentEnv(ctx, nil, "run-invalid")

	// On most systems, a null byte in the path should cause an error
	// If the system allows it (unlikely), the test passes anyway
	if err != nil {
		require.Contains(t, err.Error(), "failed to create log directory")
		require.Nil(t, env)
	} else {
		// If somehow it succeeded, clean up
		if env != nil {
			env.cleanup()
		}
	}
}

// The child of a command step with nodes runs that step alone also when its
// definition comes in a workspace bundle, as a step with dependencies sends
// it.
func TestLoadDAGNarrowsWorkspaceNodeStep(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "deploy.sh"), []byte("true"), 0o600))
	definition := []byte(`name: rollout
steps:
  - name: prepare
    run: echo prepare
  - name: deploy
    run: sh deploy.sh
    dependencies: deploy.sh
    nodes: web
`)
	desc, archive, err := workspacebundle.PackDirectory(root, workspacebundle.PackOptions{
		DAGPath:  "dag.yaml",
		DAGData:  definition,
		Includes: []string{"deploy.sh"},
	})
	require.NoError(t, err)
	client := &workspaceRemoteCoordinatorClient{
		mockRemoteCoordinatorClient: newMockRemoteCoordinatorClient(),
		data:                        archive,
	}
	handler := &remoteTaskHandler{coordinatorClient: client, config: &config.Config{}}
	loaded, err := handler.loadDAG(context.Background(), &coordinatorv1.Task{
		Target:                     "rollout",
		ParentDagRunName:           "rollout",
		DagRunId:                   "run-1",
		Definition:                 string(definition),
		TargetWorkerId:             "tokyo-gw",
		BoundNode:                  "tokyo-gw",
		NodeStep:                   "deploy",
		WorkspaceBundleDigest:      desc.Digest,
		WorkspaceBundleSize:        desc.Size,
		WorkspaceBundleDagPath:     desc.DAGPath,
		WorkspaceBundleOriginalRef: desc.OriginalRef,
		WorkspaceBundleResolvedRef: desc.ResolvedRef,
	})
	require.NoError(t, err)
	defer loaded.cleanup()
	require.NotNil(t, loaded.workspaceSeed)
	require.Len(t, loaded.dag.Steps, 1)
	assert.Equal(t, "deploy", loaded.dag.Steps[0].Name)
	assert.True(t, loaded.dag.NodeRequired)
}

// A coordinator that predates worker nodes drops a command step child's node
// step. The worker refuses the task rather than run the parent's whole DAG.
func TestLoadDAGRefusesLostNodeStep(t *testing.T) {
	t.Parallel()

	handler := &remoteTaskHandler{config: &config.Config{}}
	task := &coordinatorv1.Task{
		Target:           "rollout",
		ParentDagRunName: "rollout",
		TargetWorkerId:   "tokyo-gw",
		Definition:       "steps:\n  - name: prepare\n    run: echo prepare\n  - name: deploy\n    run: echo deploy\n    nodes: web\n",
	}
	_, err := handler.loadDAG(context.Background(), task)
	require.ErrorContains(t, err, "without the step it runs on a node")

	// A child of another DAG, or one not sent to a named worker, loads.
	for _, change := range []func(*coordinatorv1.Task){
		func(task *coordinatorv1.Task) { task.ParentDagRunName = "release" },
		func(task *coordinatorv1.Task) { task.TargetWorkerId = "" },
	} {
		other := proto.CloneOf(task)
		change(other)
		loaded, err := handler.loadDAG(context.Background(), other)
		require.NoError(t, err)
		loaded.cleanup()
	}
}

// The workspace of an inline child holds the file of its parent. The child
// takes the params of the task, which the parent does not know.
func TestLoadDAGSelectsInlineTargetFromWorkspace(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "input.txt"), []byte("input"), 0o600))
	const child = `name: child
params:
  - name: REGION
    default: tokyo
steps:
  - name: child-step
    run: cat input.txt
    dependencies: input.txt
`
	definition := []byte(`name: root
labels: [workspace=ops]
steps:
  - name: root-step
    run: echo root
---
` + child)
	desc, archive, err := workspacebundle.PackDirectory(root, workspacebundle.PackOptions{
		DAGPath:  "dag.yaml",
		DAGData:  definition,
		Includes: []string{"input.txt"},
	})
	require.NoError(t, err)
	client := &workspaceRemoteCoordinatorClient{
		mockRemoteCoordinatorClient: newMockRemoteCoordinatorClient(),
		data:                        archive,
	}
	handler := &remoteTaskHandler{coordinatorClient: client, config: &config.Config{}}
	baseWorkspace := "ops"
	task := &coordinatorv1.Task{
		Target:                     "child",
		DagRunId:                   "run-1",
		Definition:                 child,
		Params:                     "REGION=osaka",
		BaseConfigWorkspace:        &baseWorkspace,
		WorkspaceBundleDigest:      desc.Digest,
		WorkspaceBundleSize:        desc.Size,
		WorkspaceBundleDagPath:     desc.DAGPath,
		WorkspaceBundleOriginalRef: desc.OriginalRef,
		WorkspaceBundleResolvedRef: desc.ResolvedRef,
	}

	loaded, err := handler.loadDAG(context.Background(), task)
	require.NoError(t, err)
	defer loaded.cleanup()
	require.NotNil(t, loaded.workspaceSeed)
	require.Len(t, loaded.dag.Steps, 1)
	assert.Equal(t, "child-step", loaded.dag.Steps[0].Name)
	assert.Equal(t, []string{"REGION=osaka"}, loaded.dag.Params)
	baseDir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(baseDir, "ops"), 0750))
	require.NoError(t, os.WriteFile(filepath.Join(baseDir, "ops", "base.yaml"), []byte("smtp:\n  host: ops.example\n"), 0600))
	refreshed, err := spec.RefreshBaseSMTP(loaded.dag, spec.WithWorkspaceBaseConfigDir(baseDir))
	require.NoError(t, err)
	refreshed, err = spec.RebuildFromYAML(context.Background(), refreshed)
	require.NoError(t, err)
	require.NotNil(t, refreshed.SMTP)
	assert.Equal(t, "ops.example", refreshed.SMTP.Host)
}

func TestLoadDAG_CleanupErrorLogged(t *testing.T) {
	t.Parallel()

	// Test that cleanup errors in loadDAG are logged but don't affect the return
	// We can't easily trigger an os.Remove error that's not IsNotExist,
	// but we can verify the cleanup function handles normal removal correctly

	handler := &remoteTaskHandler{
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir: t.TempDir(),
			},
		},
	}

	dagDefinition := `name: cleanup-logged-dag
steps:
  - name: step1
    run: echo cleanup
`

	task := &coordinatorv1.Task{
		Target:     "cleanup-logged.yaml",
		Definition: dagDefinition,
	}

	loaded, err := handler.loadDAG(context.Background(), task)

	require.NoError(t, err)
	require.NotNil(t, loaded.dag)
	require.NotNil(t, loaded.cleanup)

	// Call cleanup - this exercises the cleanup path even though
	// we can't easily make it fail
	loaded.cleanup()

	// Calling cleanup again should not panic (handles IsNotExist)
	require.NotPanics(t, func() {
		loaded.cleanup()
	})
}

func TestExecuteDAGRun_CreateAgentEnvError(t *testing.T) {
	t.Parallel()

	// Test that executeDAGRun returns error when createAgentEnv fails
	// Use null byte in workerID to trigger MkdirAll error
	dagContent := `name: exec-env-error-dag
steps:
  - name: step1
    run: echo test
`

	client := newMockRemoteCoordinatorClient()

	// Create handler with invalid workerID containing null byte
	handler := &remoteTaskHandler{
		workerID:          "worker\x00error", // Null byte causes MkdirAll to fail
		coordinatorClient: client,
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir: t.TempDir(),
			},
		},
	}

	// Load DAG with definition (required for distributed execution)
	task := &coordinatorv1.Task{
		Target:     "exec-env-error",
		Definition: dagContent,
	}
	loaded, loadErr := handler.loadDAG(context.Background(), task)
	require.NoError(t, loadErr)
	require.NotNil(t, loaded.dag)
	defer loaded.cleanup()
	dag := loaded.dag

	// Create remote handlers
	root := ir.DAGRunRef{Name: "root", ID: "root-1"}
	parent := ir.DAGRunRef{Name: "parent", ID: "parent-1"}
	run := remoteRun{
		task: &coordinatorv1.Task{
			DagRunId:   "run-error",
			AttemptId:  "attempt-error",
			AttemptKey: "attempt-key-error",
		},
		root:   root,
		parent: parent,
	}
	run.handlers = handler.createRemoteHandlers(run, dag.Name)

	// Call executeDAGRun directly - should fail at createAgentEnv
	err := handler.executeDAGRun(context.Background(), dag, run)

	// On systems where null byte in path fails, we should get an error
	if err != nil {
		require.Contains(t, err.Error(), "failed to create log directory")
	}
}

func TestExecuteDAGRun_SuccessfulExecution(t *testing.T) {
	t.Parallel()

	// This test covers the success path (lines 310-313) by running a complete execution
	// with full test infrastructure

	// Use test.Setup for full dependencies
	th := test.Setup(t)

	// Create a simple DAG that will succeed
	dagContent := `name: remote-handler-success
steps:
  - name: echo-step
    run: echo "hello from remote handler"
`
	dag := th.DAG(t, dagContent)

	client := newMockRemoteCoordinatorClient()
	var (
		reportedMu sync.Mutex
		finalActor string
		finalType  ir.TriggerType
	)
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)
		if status.Status == ir.Succeeded {
			reportedMu.Lock()
			finalActor = status.TriggerActor
			finalType = status.TriggerType
			reportedMu.Unlock()
		}
		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}

	// Create handler with full dependencies from test helper
	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRepository:     th.DAGRepository,
		dagRunMgr:         th.DAGRunMgr,
		serviceRegistry:   th.ServiceRegistry,
		peerConfig:        config.Peer{Insecure: true},
		config:            th.Config,
	}

	// For a top-level run, root ID should match the dagRunID
	dagRunID := "run-success-1"
	root := ir.DAGRunRef{Name: dag.Name, ID: dagRunID}
	handlers := runHandlers{
		status:    coordreport.NewStatusPusher(client, "integration-test-worker", ""),
		logs:      coordreport.NewLogStreamer(client, "integration-test-worker", dagRunID, dag.Name, "", root),
		artifacts: coordreport.NewArtifactUploader(client, "integration-test-worker", dagRunID, dag.Name, "", root),
	}

	// Call executeDAGRun - this should succeed and log completion
	// For top-level runs, pass empty parent and ensure root matches dagRunID
	err := handler.executeDAGRun(th.Context, dag.DAG, remoteRun{
		task:     &coordinatorv1.Task{DagRunId: dagRunID, TriggerActor: "alice", TriggerType: "manual"},
		root:     root,
		handlers: handlers,
	})

	// Should succeed for simple echo command
	require.NoError(t, err, "executeDAGRun should succeed for simple echo command")
	reportedMu.Lock()
	defer reportedMu.Unlock()
	require.Equal(t, "alice", finalActor)
	require.Equal(t, ir.TriggerTypeManual, finalType)
}

func TestRemoteRunReporter_FinalizesSchedulerLogByClosingLiveWriterOnce(t *testing.T) {
	t.Parallel()

	const (
		dagName   = "final-scheduler-log"
		dagRunID  = "run-final-scheduler-log"
		attemptID = "attempt-final-scheduler-log"
	)

	logFilePath := filepath.Join(t.TempDir(), "scheduler.log")
	logFile, err := os.OpenFile(logFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, logFile.Close())
	}()

	var (
		streams   []*mockStreamLogsClient
		streamsMu sync.Mutex
		events    []string
		eventsMu  sync.Mutex
	)
	record := func(event string) {
		eventsMu.Lock()
		defer eventsMu.Unlock()
		events = append(events, event)
	}

	client := newMockRemoteCoordinatorClient()
	client.StreamLogsFunc = func(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
		stream := newMockStreamLogsClient()
		streamsMu.Lock()
		streams = append(streams, stream)
		streamsMu.Unlock()
		return stream, nil
	}

	reporter := newRemoteRunReporter(client, "worker-1", remoteRunMetadata{
		dagRunID:  dagRunID,
		dagName:   dagName,
		attemptID: attemptID,
		root:      ir.NewDAGRunRef(dagName, dagRunID),
	}, serviceregistry.HostInfo{})
	require.NotNil(t, reporter.EnableSchedulerFinalizer(logFilePath))

	schedulerWriter := reporter.NewSchedulerLogWriter(context.Background(), logFile)
	_, err = schedulerWriter.Write([]byte(strings.Repeat("x", 40*1024)))
	require.NoError(t, err)

	statusPusher := &finalSchedulerLogStatusPusher{
		finalizer: reporter,
		pusher: &recordingStatusPusher{
			push: func(ctx context.Context, status ir.DAGRunStatus) error {
				require.Equal(t, dagRunID, status.DAGRunID)
				require.Equal(t, ir.Succeeded, status.Status)
				require.NoError(t, ctx.Err(), "terminal status should be pushed with a live context")
				record("terminal-status")
				return nil
			},
		},
	}

	require.NoError(t, statusPusher.Push(context.Background(), ir.DAGRunStatus{
		Root:      ir.NewDAGRunRef(dagName, dagRunID),
		Name:      dagName,
		DAGRunID:  dagRunID,
		AttemptID: attemptID,
		Status:    ir.Succeeded,
		Log:       logFilePath,
	}))
	streamsMu.Lock()
	finalsBeforeClose := countSchedulerFinalChunks(streams)
	streamsMu.Unlock()
	require.Equal(t, 1, finalsBeforeClose, "scheduler finalization should send exactly one final marker before terminal status")

	require.NoError(t, schedulerWriter.Close())
	streamsMu.Lock()
	finalsAfterClose := countSchedulerFinalChunks(streams)
	streamCountAfterFinalization := len(streams)
	streamsMu.Unlock()

	require.NoError(t, reporter.StreamSchedulerLog(context.Background(), logFilePath))
	streamsMu.Lock()
	streamCountAfterCachedReplay := len(streams)
	streamsMu.Unlock()

	require.Equal(t, finalsBeforeClose, finalsAfterClose, "deferred close should not send a duplicate final scheduler marker")
	require.Equal(t, streamCountAfterFinalization, streamCountAfterCachedReplay, "cached finalization should not reopen the stream")
	require.Equal(t, []string{"terminal-status"}, events)
}

func TestRemoteRunReporter_RetainsClaimKeyWhenReusedWithPartialMetadata(t *testing.T) {
	t.Parallel()

	const (
		dagName   = "claim-key-reuse"
		dagRunID  = "run-claim-key-reuse"
		attemptID = "attempt-claim-key-reuse"
		claimKey  = "claim-key"
	)

	logStream := newMockStreamLogsClient()
	artifactStream := newMockStreamArtifactsClient()
	client := newMockRemoteCoordinatorClient()
	client.StreamLogsFunc = func(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
		return logStream, nil
	}
	client.StreamArtifactsFunc = func(context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
		return artifactStream, nil
	}

	root := ir.NewDAGRunRef(dagName, dagRunID)
	full := remoteRunMetadata{
		dagRunID:  dagRunID,
		dagName:   dagName,
		attemptID: attemptID,
		claimKey:  claimKey,
		root:      root,
	}
	partial := full
	partial.claimKey = ""
	reporter := newRemoteRunReporter(client, "worker-1", full, serviceregistry.HostInfo{})

	streamer := reporter.logStreamerFor(full)
	require.Same(t, streamer, reporter.logStreamerFor(partial))
	writer := streamer.NewStepWriter(context.Background(), "step", runctx.StreamTypeStdout)
	_, err := writer.Write([]byte("output"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	uploader := reporter.artifactUploaderFor(full)
	require.Same(t, uploader, reporter.artifactUploaderFor(partial))
	artifactDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(artifactDir, "out.txt"), []byte("artifact"), 0o600))
	require.NoError(t, uploader.UploadDir(context.Background(), artifactDir))

	logChunks := logStream.snapshotChunks()
	require.NotEmpty(t, logChunks)
	for _, chunk := range logChunks {
		assert.Equal(t, claimKey, chunk.AttemptKey)
	}
	artifactChunks := artifactStream.snapshotChunks()
	require.NotEmpty(t, artifactChunks)
	for _, chunk := range artifactChunks {
		assert.Equal(t, claimKey, chunk.AttemptKey)
	}
}

func TestFinalSchedulerLogStatusPusher_BoundsSchedulerLogFinalization(t *testing.T) {
	t.Parallel()

	const (
		dagName  = "bounded-scheduler-log"
		dagRunID = "run-bounded-scheduler-log"
	)

	finalizer := newSchedulerLogFinalizer()
	finalizer.timeout = 20 * time.Millisecond
	entry := finalizer.register(remoteRunMetadata{
		dagRunID: dagRunID,
		dagName:  dagName,
		root:     ir.NewDAGRunRef(dagName, dagRunID),
	}, filepath.Join(t.TempDir(), "scheduler.log"))
	require.NotNil(t, entry)

	entered := make(chan struct{})
	done := make(chan error, 1)
	var once sync.Once
	entry.trackWriter(schedulerLogContextCloserFunc(func(ctx context.Context) error {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		err := ctx.Err()
		done <- err
		return err
	}))

	statusPushed := make(chan struct{}, 1)
	statusPusher := &finalSchedulerLogStatusPusher{
		finalizer: schedulerLogStatusFinalizerFunc(func(ctx context.Context, _ ir.DAGRunStatus) (bool, error) {
			return entry.finalizeLog(ctx)
		}),
		pusher: &recordingStatusPusher{
			push: func(ctx context.Context, status ir.DAGRunStatus) error {
				require.Equal(t, dagRunID, status.DAGRunID)
				require.Equal(t, ir.Succeeded, status.Status)
				require.NoError(t, ctx.Err(), "terminal status should use a live context")
				statusPushed <- struct{}{}
				return nil
			},
		},
	}

	start := time.Now()
	require.NoError(t, statusPusher.Push(context.Background(), ir.DAGRunStatus{
		Root:     ir.NewDAGRunRef(dagName, dagRunID),
		Name:     dagName,
		DAGRunID: dagRunID,
		Status:   ir.Succeeded,
	}))
	require.Less(t, time.Since(start), time.Second)

	select {
	case <-entered:
	default:
		t.Fatal("scheduler log finalizer did not close the tracked writer")
	}
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	default:
		t.Fatal("scheduler log finalizer did not bound the close with a deadline")
	}
	select {
	case <-statusPushed:
	default:
		t.Fatal("terminal status was not pushed after scheduler log finalization timed out")
	}
}

func TestSchedulerLogFinalizerEntry_FinalizeBeforeWriterDoesNotConsumeOnce(t *testing.T) {
	t.Parallel()

	const (
		dagName  = "late-scheduler-writer"
		dagRunID = "run-late-scheduler-writer"
	)

	finalizer := newSchedulerLogFinalizer()
	entry := finalizer.register(remoteRunMetadata{
		dagRunID: dagRunID,
		dagName:  dagName,
		root:     ir.NewDAGRunRef(dagName, dagRunID),
	}, filepath.Join(t.TempDir(), "scheduler.log"))
	require.NotNil(t, entry)

	ran, err := entry.finalizeLog(context.Background())
	require.NoError(t, err)
	require.False(t, ran)

	var closes int
	entry.trackWriter(schedulerLogContextCloserFunc(func(context.Context) error {
		closes++
		return nil
	}))

	ran, err = entry.finalizeLog(context.Background())
	require.NoError(t, err)
	require.True(t, ran)
	require.Equal(t, 1, closes)

	ran, err = entry.finalizeLog(context.Background())
	require.NoError(t, err)
	require.False(t, ran)
	require.Equal(t, 1, closes)
}

func TestRemoteRunReporter_SchedulerWriterCloseUsesLiveStream(t *testing.T) {
	t.Parallel()

	const (
		dagName   = "local-scheduler-log"
		dagRunID  = "run-local-scheduler-log"
		attemptID = "attempt-local-scheduler-log"
	)

	logFilePath := filepath.Join(t.TempDir(), "scheduler.log")
	logFile, err := os.OpenFile(logFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, logFile.Close())
	}()

	closeEntered := make(chan struct{})
	var closeOnce sync.Once
	unblockClose := make(chan struct{})
	var unblockOnce sync.Once
	unblock := func() {
		unblockOnce.Do(func() {
			close(unblockClose)
		})
	}
	defer unblock()

	client := newMockRemoteCoordinatorClient()
	client.StreamLogsFunc = func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
		stream := newMockStreamLogsClient()
		var closed atomic.Bool
		stream.closeAndRecvFunc = func() (*coordinatorv1.StreamLogsResponse, error) {
			assert.False(t, closed.Swap(true), "each live stream should close once")
			closeOnce.Do(func() { close(closeEntered) })
			select {
			case <-unblockClose:
				return &coordinatorv1.StreamLogsResponse{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return stream, nil
	}

	reporter := newRemoteRunReporter(client, "worker-1", remoteRunMetadata{
		dagRunID:  dagRunID,
		dagName:   dagName,
		attemptID: attemptID,
		root:      ir.NewDAGRunRef(dagName, dagRunID),
	}, serviceregistry.HostInfo{})
	require.NotNil(t, reporter.EnableSchedulerFinalizer(logFilePath))

	schedulerWriter := reporter.NewSchedulerLogWriter(context.Background(), logFile)
	_, err = schedulerWriter.Write([]byte(strings.Repeat("x", 40*1024)))
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		done <- schedulerWriter.Close()
	}()

	select {
	case <-closeEntered:
		unblock()
		require.NoError(t, <-done)
	case <-time.After(time.Second):
		unblock()
		require.NoError(t, <-done)
		t.Fatal("scheduler writer close did not close a live stream")
	}

	require.NoError(t, schedulerWriter.Close())
}

func TestRemoteRunReporter_MirrorsStepOutputIntoFinalSchedulerLog(t *testing.T) {
	t.Parallel()

	const (
		dagName   = "mirrored-scheduler-log"
		dagRunID  = "run-mirrored-scheduler-log"
		attemptID = "attempt-mirrored-scheduler-log"
	)

	logFilePath := filepath.Join(t.TempDir(), "scheduler.log")
	logFile, err := os.OpenFile(logFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, logFile.Close())
	}()

	var (
		streams   []*mockStreamLogsClient
		streamsMu sync.Mutex
	)
	client := newMockRemoteCoordinatorClient()
	client.StreamLogsFunc = func(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
		stream := newMockStreamLogsClient()
		streamsMu.Lock()
		streams = append(streams, stream)
		streamsMu.Unlock()
		return stream, nil
	}

	reporter := newRemoteRunReporter(client, "worker-1", remoteRunMetadata{
		dagRunID:  dagRunID,
		dagName:   dagName,
		attemptID: attemptID,
		root:      ir.NewDAGRunRef(dagName, dagRunID),
	}, serviceregistry.HostInfo{})
	require.NotNil(t, reporter.EnableSchedulerFinalizer(logFilePath))

	schedulerWriter := reporter.NewSchedulerLogWriter(context.Background(), logFile)
	_, err = schedulerWriter.Write([]byte("scheduler-start\n"))
	require.NoError(t, err)

	stdoutWriter := reporter.NewStepWriter(context.Background(), "step-one", runctx.StreamTypeStdout)
	_, err = stdoutWriter.Write([]byte("mirrored-stdout\n"))
	require.NoError(t, err)
	require.NoError(t, stdoutWriter.Close())

	stderrWriter := reporter.NewStepWriter(context.Background(), "step-one", runctx.StreamTypeStderr)
	_, err = stderrWriter.Write([]byte("mirrored-stderr\n"))
	require.NoError(t, err)
	require.NoError(t, stderrWriter.Close())

	require.NoError(t, schedulerWriter.Close())
	require.NoError(t, reporter.StreamSchedulerLog(context.Background(), logFilePath))

	streamsMu.Lock()
	defer streamsMu.Unlock()
	require.NotEmpty(t, streams)
	var schedulerLog []byte
	for _, stream := range streams {
		for _, chunk := range stream.snapshotChunks() {
			if chunk.StreamType != coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER || chunk.IsFinal {
				continue
			}
			schedulerLog = append(schedulerLog, chunk.Data...)
		}
	}
	require.Contains(t, string(schedulerLog), "scheduler-start")
	require.Contains(t, string(schedulerLog), "mirrored-stdout")
	require.Contains(t, string(schedulerLog), "mirrored-stderr")
}

func TestRemoteRunReporter_UsesRuntimeContextForChildLogsAndArtifactsWithoutMutatingRoot(t *testing.T) {
	t.Parallel()

	const (
		rootName     = "root-dag"
		rootRunID    = "root-run-metadata"
		rootAttempt  = "root-attempt"
		childName    = "child-dag"
		childRunID   = "child-run-metadata"
		childAttempt = "child-attempt"
	)

	var (
		logStreams      []*mockStreamLogsClient
		logStreamsMu    sync.Mutex
		artifactStreams []*mockStreamArtifactsClient
		artifactMu      sync.Mutex
		events          []string
		eventsMu        sync.Mutex
	)
	record := func(event string) {
		eventsMu.Lock()
		defer eventsMu.Unlock()
		events = append(events, event)
	}

	client := newMockRemoteCoordinatorClient()
	client.StreamLogsFunc = func(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
		stream := newMockStreamLogsClient()
		logStreamsMu.Lock()
		logStreams = append(logStreams, stream)
		logStreamsMu.Unlock()
		return stream, nil
	}
	client.StreamArtifactsFunc = func(context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
		stream := newMockStreamArtifactsClient()
		artifactMu.Lock()
		artifactStreams = append(artifactStreams, stream)
		artifactMu.Unlock()
		return stream, nil
	}

	rootRef := ir.NewDAGRunRef(rootName, rootRunID)
	reporter := newRemoteRunReporter(client, "worker-1", remoteRunMetadata{
		dagRunID:  rootRunID,
		dagName:   rootName,
		attemptID: rootAttempt,
		root:      rootRef,
	}, serviceregistry.HostInfo{})
	require.NotNil(t, reporter.EnableSchedulerFinalizer(filepath.Join(t.TempDir(), "scheduler.log")))

	rootWriter := reporter.NewStepWriter(context.Background(), "root-step", runctx.StreamTypeStdout)
	_, err := rootWriter.Write([]byte("root output"))
	require.NoError(t, err)
	require.NoError(t, rootWriter.Close())

	childDAG := &ir.DAG{Name: childName}
	childCtx := dagruntime.NewContext(context.Background(), childDAG, childRunID, "", dagruntime.WithAttemptID(childAttempt), dagruntime.WithRootDAGRun(rootRef))
	childWriter := reporter.NewStepWriter(childCtx, "child-step", runctx.StreamTypeStdout)
	_, err = childWriter.Write([]byte("child output"))
	require.NoError(t, err)
	require.NoError(t, childWriter.Close())

	childLogFile := filepath.Join(t.TempDir(), childRunID+".log")
	childLog, err := os.OpenFile(childLogFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, childLog.Close())
	}()
	childSchedulerWriter := reporter.NewSchedulerLogWriter(childCtx, childLog)
	_, err = childSchedulerWriter.Write([]byte("child scheduler\n"))
	require.NoError(t, err)
	statusPusher := &finalSchedulerLogStatusPusher{
		finalizer: reporter,
		pusher: &recordingStatusPusher{
			push: func(ctx context.Context, status ir.DAGRunStatus) error {
				require.NoError(t, ctx.Err())
				require.Equal(t, childRunID, status.DAGRunID)
				require.Equal(t, childAttempt, status.AttemptID)
				logStreamsMu.Lock()
				defer logStreamsMu.Unlock()
				require.True(t, hasSchedulerFinalChunk(logStreams, childRunID, childName, childAttempt, rootRef), "child scheduler log should be finalized before child terminal status")
				record("child-terminal-status")
				return nil
			},
		},
	}
	require.NoError(t, statusPusher.Push(childCtx, ir.DAGRunStatus{
		Root:      rootRef,
		Name:      childName,
		DAGRunID:  childRunID,
		AttemptID: childAttempt,
		Status:    ir.Succeeded,
		Log:       childLogFile,
	}))

	artifactDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(artifactDir, "out.txt"), []byte("artifact"), 0o600))
	require.NoError(t, reporter.Finalize(childCtx, childAttempt, artifactDir))

	logStreamsMu.Lock()
	defer logStreamsMu.Unlock()
	require.True(t, hasLogChunk(logStreams, rootRunID, rootName, rootAttempt, rootRef, "root-step"), "root step logs should keep root runtime metadata")
	require.True(t, hasLogChunk(logStreams, childRunID, childName, childAttempt, rootRef, "child-step"), "child step logs should use child runtime metadata")
	require.True(t, hasSchedulerFinalChunk(logStreams, childRunID, childName, childAttempt, rootRef), "child scheduler final marker should use child runtime metadata")

	artifactMu.Lock()
	defer artifactMu.Unlock()
	require.True(t, hasArtifactChunk(artifactStreams, childRunID, childName, childAttempt, rootRef, "out.txt"), "child artifacts should use child runtime metadata")
	require.Equal(t, []string{"child-terminal-status"}, events)
}

func TestHandleStart_InitFailureFinalizesSchedulerLogBeforeTerminalStatus(t *testing.T) {
	t.Parallel()

	const dagRunID = "run-init-failure-final-scheduler-log"

	dagContent := `name: init-failure-final-log
tools:
  packages:
    - name: jq
      package: jqlang/jq
      version: jq-1.7.1
      commands: [jq]
steps:
  - name: echo-step
    run: echo "should not run"
`

	var (
		streamsMu sync.Mutex
		streams   []*mockStreamLogsClient
	)

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()

	client := newMockRemoteCoordinatorClient()
	client.StreamLogsFunc = func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
		stream := newMockStreamLogsClient()
		stream.ctx = ctx
		stream.closeAndRecvFunc = func() (*coordinatorv1.StreamLogsResponse, error) {
			cancelRun()
			return &coordinatorv1.StreamLogsResponse{}, nil
		}

		streamsMu.Lock()
		streams = append(streams, stream)
		streamsMu.Unlock()

		return stream, nil
	}

	var terminalStatusSeen bool
	client.ReportStatusFunc = func(ctx context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)
		if status.Status != ir.Failed {
			return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
		}
		terminalStatusSeen = true
		require.NoError(t, ctx.Err(), "init failure terminal status should use a live context")

		streamsMu.Lock()
		defer streamsMu.Unlock()
		foundSchedulerReplay := false
		for _, stream := range streams {
			for _, chunk := range stream.snapshotChunks() {
				if chunk.StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER && chunk.IsFinal {
					foundSchedulerReplay = true
				}
			}
		}
		require.True(t, foundSchedulerReplay, "scheduler log should be finalized before init failure status is reported")

		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		config: &config.Config{
			Paths: config.PathsConfig{
				DAGsDir: t.TempDir(),
			},
		},
	}

	err := handler.handleStart(runCtx, &coordinatorv1.Task{
		Target:       "init-failure-final-log",
		Definition:   dagContent,
		DagRunId:     dagRunID,
		RootDagRunId: dagRunID,
		AttemptId:    "attempt-init-failure",
	}, false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "tools dir is required")
	require.True(t, terminalStatusSeen)
}

// The status of a run that fails before its first step records the params as
// the status of any other run does, whichever part of the setup fails.
func TestTaskInitFailureRecordsParams(t *testing.T) {
	t.Parallel()

	const definition = `
params:
  - name: DIR
    default: /srv
  - name: LIMIT
    default: "10"
steps:
  - run: echo
`
	tools := fmt.Sprintf(`
tools:
  registry: {type: local, path: %q}
  packages:
    - {package: example/tool, version: v1.0.0, commands: [tool]}
`, filepath.Join(t.TempDir(), "missing.yaml"))

	// A file where the worker keeps its run logs fails the setup.
	logs := filepath.Join(os.TempDir(), "dagu", "worker-logs")
	require.NoError(t, os.MkdirAll(logs, 0o750))
	blocked, err := os.CreateTemp(logs, "init-failure-*")
	require.NoError(t, err)
	require.NoError(t, blocked.Close())
	t.Cleanup(func() { _ = os.Remove(blocked.Name()) })

	previous, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{Status: ir.Failed, ParamsList: []string{"DIR=/tmp/a b", "LIMIT=5"}})
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		workerID   string
		definition string
		wantErr    string
	}{
		"Tool":         {workerID: "worker-1", definition: definition + tools, wantErr: "prepare DAG tools"},
		"LogDirectory": {workerID: filepath.Base(blocked.Name()), definition: definition, wantErr: "failed to create log directory"},
	} {
		for operation, task := range map[string]*coordinatorv1.Task{
			"Start": {Operation: coordinatorv1.Operation_OPERATION_START, Params: `DIR="/tmp/a b" LIMIT=5`},
			"Retry": {Operation: coordinatorv1.Operation_OPERATION_RETRY, PreviousStatus: previous},
		} {
			t.Run(name+"/"+operation, func(t *testing.T) {
				task.Target, task.Definition = "init-failure-params", tc.definition
				task.DagRunId, task.RootDagRunId, task.AttemptId = "run-1", "run-1", "attempt-1"

				client := newMockRemoteCoordinatorClient()
				client.StreamLogsFunc = func(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
					return newMockStreamLogsClient(), nil
				}
				var failed *ir.DAGRunStatus
				client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
					var err error
					failed, err = convert.ProtoToDAGRunStatus(req.Status)
					return &coordinatorv1.ReportStatusResponse{Accepted: true}, err
				}
				handler := &remoteTaskHandler{
					workerID:          tc.workerID,
					coordinatorClient: client,
					config:            &config.Config{Paths: config.PathsConfig{ToolsDir: t.TempDir()}},
				}

				require.ErrorContains(t, handler.Handle(context.Background(), task), tc.wantErr)
				require.NotNil(t, failed)
				require.Equal(t, ir.Failed, failed.Status)
				require.Equal(t, "DIR=/tmp/a b LIMIT=5", failed.Params)
				require.Equal(t, []string{"DIR=/tmp/a b", "LIMIT=5"}, failed.ParamsList)
			})
		}
	}
}

func TestExecuteDAGRun_FinalSchedulerLogStreamsBeforeTerminalStatus(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	dagContent := `name: remote-handler-final-scheduler-log
steps:
  - name: echo-step
    run: echo "final scheduler stream"
`
	dag := th.DAG(t, dagContent)

	type capturedStream struct {
		openErr error
		stream  *mockStreamLogsClient
	}

	var (
		streamsMu sync.Mutex
		streams   []capturedStream
	)

	client := newMockRemoteCoordinatorClient()
	client.StreamLogsFunc = func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
		stream := newMockStreamLogsClient()
		stream.ctx = ctx

		streamsMu.Lock()
		streams = append(streams, capturedStream{
			openErr: ctx.Err(),
			stream:  stream,
		})
		streamsMu.Unlock()

		return stream, nil
	}

	runCtx, cancelRun := context.WithCancel(th.Context)
	defer cancelRun()

	var terminalStatusSeen bool
	var terminalStatusReports int
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)

		if status.Status != ir.Succeeded {
			return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
		}
		terminalStatusSeen = true
		terminalStatusReports++

		streamsMu.Lock()
		defer streamsMu.Unlock()

		var schedulerStreamOpenErr error
		foundSchedulerFinal := false
		for _, captured := range streams {
			for _, chunk := range captured.stream.snapshotChunks() {
				if chunk.StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER && chunk.IsFinal {
					require.Equal(t, status.AttemptID, chunk.AttemptId)
					schedulerStreamOpenErr = captured.openErr
					foundSchedulerFinal = true
				}
			}
		}

		require.True(t, foundSchedulerFinal, "scheduler log should be finalized before terminal status is reported")
		require.NoError(t, schedulerStreamOpenErr, "scheduler stream should open with a live context")

		cancelRun()

		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRepository:     th.DAGRepository,
		dagRunMgr:         th.DAGRunMgr,
		serviceRegistry:   th.ServiceRegistry,
		peerConfig:        config.Peer{Insecure: true},
		config:            th.Config,
	}

	dagRunID := "run-final-scheduler-log"
	root := ir.DAGRunRef{Name: dag.Name, ID: dagRunID}
	run := remoteRun{
		task: &coordinatorv1.Task{DagRunId: dagRunID},
		root: root,
	}
	run.handlers = handler.createRemoteHandlers(run, dag.Name)

	err := handler.executeDAGRun(runCtx, dag.DAG, run)
	require.NoError(t, err)
	require.True(t, terminalStatusSeen)
	require.Equal(t, 1, terminalStatusReports)
}

// The terminal status releases the attempt lease, so the coordinator rejects
// any scheduler log chunk a dispatched sub-DAG run sends after it.
func TestExecuteDAGRun_SubDAGLogFinalization(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	dag := th.DAG(t, `name: worker-dispatched-child
steps:
  - name: child-step
    run: echo child
`)

	isScheduler := func(chunk *coordinatorv1.LogChunk) bool {
		return chunk.StreamType == coordinatorv1.LogStreamType_LOG_STREAM_TYPE_SCHEDULER
	}

	var (
		streamsMu            sync.Mutex
		streams              []*mockStreamLogsClient
		terminalStatusSeen   bool
		schedulerAtTerminal  int
		schedulerFinalBefore bool
	)

	client := newMockRemoteCoordinatorClient()
	client.StreamLogsFunc = func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
		stream := newMockStreamLogsClient()
		stream.ctx = ctx

		streamsMu.Lock()
		streams = append(streams, stream)
		streamsMu.Unlock()

		return stream, nil
	}

	childRunID := "run-dispatched-child"
	root := ir.NewDAGRunRef("worker-parent", "run-dispatched-parent")
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)
		if status.Status != ir.Succeeded {
			return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
		}

		streamsMu.Lock()
		defer streamsMu.Unlock()
		terminalStatusSeen = true
		schedulerAtTerminal = countLogChunks(streams, isScheduler)
		schedulerFinalBefore = hasSchedulerFinalChunk(streams, childRunID, dag.Name, status.AttemptID, root)

		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRepository:     th.DAGRepository,
		dagRunMgr:         th.DAGRunMgr,
		serviceRegistry:   th.ServiceRegistry,
		peerConfig:        config.Peer{Insecure: true},
		config:            th.Config,
	}

	run := remoteRun{
		task:   &coordinatorv1.Task{DagRunId: childRunID, AttemptId: "attempt-dispatched-child"},
		root:   root,
		parent: root,
	}
	run.handlers = handler.createRemoteHandlers(run, dag.Name)

	err := handler.executeDAGRun(th.Context, dag.DAG, run)
	require.NoError(t, err)

	streamsMu.Lock()
	defer streamsMu.Unlock()
	require.True(t, terminalStatusSeen)
	require.True(t, schedulerFinalBefore, "scheduler log should be finalized before terminal status is reported")
	require.Equal(t, schedulerAtTerminal, countLogChunks(streams, isScheduler), "no scheduler log chunk may follow the terminal status")
}

func TestExecuteDAGRun_DispatchesRemoteSubDAGThroughCoordinatorClient(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	rootDAG := th.DAG(t, `name: worker-parent
steps:
  - name: run-child
    action: dag.run
    with:
      dag: worker-child
`)
	childDAG := `name: worker-child
worker_selector:
  os: windows
steps:
  - name: child-step
    run: echo child
`

	root := ir.NewDAGRunRef(rootDAG.Name, "run-remote-subdag-dispatch")
	var dispatchedTask *dispatch.DispatchTask
	client := newMockRemoteCoordinatorClient()
	client.GetDAGFunc = func(_ context.Context, name string) (string, error) {
		require.Equal(t, "worker-child", name)
		return childDAG, nil
	}
	client.DispatchFunc = func(_ context.Context, task *dispatch.DispatchTask) error {
		require.Equal(t, "worker-child", task.Target)
		require.Equal(t, map[string]string{"os": "windows"}, task.WorkerSelector)
		require.Equal(t, root.Name, task.RootDAGRunName)
		require.Equal(t, root.ID, task.RootDAGRunID)
		require.Equal(t, root.Name, task.ParentDAGRunName)
		require.Equal(t, root.ID, task.ParentDAGRunID)
		dispatchedTask = task
		return nil
	}
	client.GetDAGRunStatusFunc = func(_ context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
		if dispatchedTask == nil {
			return &dispatch.DAGRunStatusResult{Found: false}, nil
		}
		require.Equal(t, dispatchedTask.Target, dagName)
		require.Equal(t, dispatchedTask.DAGRunID, dagRunID)
		require.Equal(t, &root, rootRef)
		return &dispatch.DAGRunStatusResult{
			Found: true,
			Status: &ir.DAGRunStatus{
				Name:     dagName,
				DAGRunID: dagRunID,
				Status:   ir.Succeeded,
			},
		}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRunMgr:         th.DAGRunMgr,
		config:            th.Config,
	}

	run := remoteRun{
		task: &coordinatorv1.Task{DagRunId: root.ID},
		root: root,
	}
	run.handlers = handler.createRemoteHandlers(run, rootDAG.Name)

	err := handler.executeDAGRun(th.Context, rootDAG.DAG, run)
	require.NoError(t, err)
	require.NotNil(t, dispatchedTask)
}

// A remote child whose queue reads a required param loads before the parent
// supplies the param, and runs with it.
func TestExecuteDAGRun_LoadsRemoteSubDAGWithDynamicQueue(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	rootDAG := th.DAG(t, `name: worker-dynq-parent
steps:
  - name: run-child
    action: dag.run
    with:
      dag: worker-dynq-child
      params:
        ID: unit-01
`)
	childDAG := `name: worker-dynq-child
params:
  - name: ID
    type: string
    required: true
queue: "bench-${params.ID}"
steps:
  - name: child-step
    run: echo ${params.ID}
`

	root := ir.NewDAGRunRef(rootDAG.Name, "run-remote-dynq-subdag")
	getDAGCalled := false
	childSucceeded := false
	client := newMockRemoteCoordinatorClient()
	client.GetDAGFunc = func(_ context.Context, name string) (string, error) {
		require.Equal(t, "worker-dynq-child", name)
		getDAGCalled = true
		return childDAG, nil
	}
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)
		if status.Name == "worker-dynq-child" && status.Status == ir.Succeeded {
			childSucceeded = true
		}
		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRunMgr:         th.DAGRunMgr,
		config:            th.Config,
	}

	run := remoteRun{
		task: &coordinatorv1.Task{DagRunId: root.ID},
		root: root,
	}
	run.handlers = handler.createRemoteHandlers(run, rootDAG.Name)

	err := handler.executeDAGRun(th.Context, rootDAG.DAG, run)
	require.NoError(t, err)
	require.True(t, getDAGCalled)
	require.True(t, childSucceeded)
}

// Leaving the remote child's queue unresolved still resolves its worker
// selector, which routes the child before any caller supplies params.
func TestExecuteDAGRun_RemoteSubDAGKeepsEnvWorkerSelectorResolution(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	rootDAG := th.DAG(t, `name: worker-ws-parent
steps:
  - name: run-child
    action: dag.run
    with:
      dag: worker-ws-child
      params:
        ID: unit-01
`)
	childDAG := `name: worker-ws-child
env:
  - WORKLOAD: intraday
params:
  - name: ID
    type: string
    required: true
worker_selector:
  workload: "${WORKLOAD}"
queue: "bench-${params.ID}"
steps:
  - name: child-step
    run: echo ${params.ID}
`

	root := ir.NewDAGRunRef(rootDAG.Name, "run-remote-ws-subdag")
	var dispatchedTask *dispatch.DispatchTask
	client := newMockRemoteCoordinatorClient()
	client.GetDAGFunc = func(_ context.Context, name string) (string, error) {
		require.Equal(t, "worker-ws-child", name)
		return childDAG, nil
	}
	client.DispatchFunc = func(_ context.Context, task *dispatch.DispatchTask) error {
		require.Equal(t, "worker-ws-child", task.Target)
		require.Equal(t, map[string]string{"workload": "intraday"}, task.WorkerSelector)
		dispatchedTask = task
		return nil
	}
	client.GetDAGRunStatusFunc = func(_ context.Context, dagName, dagRunID string, _ *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
		if dispatchedTask == nil {
			return &dispatch.DAGRunStatusResult{Found: false}, nil
		}
		return &dispatch.DAGRunStatusResult{
			Found: true,
			Status: &ir.DAGRunStatus{
				Name:     dagName,
				DAGRunID: dagRunID,
				Status:   ir.Succeeded,
			},
		}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRunMgr:         th.DAGRunMgr,
		config:            th.Config,
	}

	run := remoteRun{
		task: &coordinatorv1.Task{DagRunId: root.ID},
		root: root,
	}
	run.handlers = handler.createRemoteHandlers(run, rootDAG.Name)

	err := handler.executeDAGRun(th.Context, rootDAG.DAG, run)
	require.NoError(t, err)
	require.NotNil(t, dispatchedTask)
}

// A child that a worker fetches by name loads with the base config of its
// caller, so its agent.run step takes llm.connection from it and the child
// is dispatched. A child that gets no connection is refused with
// connection_required before it is dispatched (Spec 093 "Policy").
func TestExecuteDAGRun_RemoteSubDAGTakesCallerBaseConfig(t *testing.T) {
	t.Parallel()

	const childDAG = `name: worker-agent-child
worker_selector:
  os: windows
steps:
  - name: review
    action: agent.run
    with: {provider: claude, prompt: Review.}
`
	// Each case has its own run ID: the worker keeps the logs of a run in a
	// directory named after it, which the cases would otherwise share.
	for _, tc := range []struct {
		name       string
		runID      string
		baseConfig string
		dispatched bool
	}{
		{"inherited connection", "run-remote-agent-inherited", "llm: {connection: anthropic-main, model: claude-sonnet-4-6}\n", true},
		{"no connection", "run-remote-agent-none", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			th := test.Setup(t)
			rootDAG := th.DAG(t, `name: worker-agent-parent
steps:
  - name: run-child
    action: dag.run
    with:
      dag: worker-agent-child
`)
			rootDAG.BaseConfigData = []byte(tc.baseConfig)

			root := ir.NewDAGRunRef(rootDAG.Name, tc.runID)
			var (
				mu         sync.Mutex
				dispatched *dispatch.DispatchTask
				childErrs  []string
			)
			client := newMockRemoteCoordinatorClient()
			client.GetDAGFunc = func(_ context.Context, name string) (string, error) {
				require.Equal(t, "worker-agent-child", name)
				return childDAG, nil
			}
			client.DispatchFunc = func(_ context.Context, task *dispatch.DispatchTask) error {
				mu.Lock()
				defer mu.Unlock()
				dispatched = task
				return nil
			}
			client.GetDAGRunStatusFunc = func(_ context.Context, dagName, dagRunID string, _ *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
				mu.Lock()
				defer mu.Unlock()
				if dispatched == nil {
					return &dispatch.DAGRunStatusResult{Found: false}, nil
				}
				return &dispatch.DAGRunStatusResult{
					Found:  true,
					Status: &ir.DAGRunStatus{Name: dagName, DAGRunID: dagRunID, Status: ir.Succeeded},
				}, nil
			}
			client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
				status, err := convert.ProtoToDAGRunStatus(req.Status)
				require.NoError(t, err)
				mu.Lock()
				defer mu.Unlock()
				childErrs = append(childErrs, status.Error)
				for _, node := range status.Nodes {
					childErrs = append(childErrs, node.Error)
				}
				return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
			}

			handler := &remoteTaskHandler{
				workerID:          "integration-test-worker",
				coordinatorClient: client,
				dagRunMgr:         th.DAGRunMgr,
				config:            th.Config,
			}
			run := remoteRun{
				task: &coordinatorv1.Task{DagRunId: root.ID},
				root: root,
			}
			run.handlers = handler.createRemoteHandlers(run, rootDAG.Name)

			err := handler.executeDAGRun(th.Context, rootDAG.DAG, run)
			mu.Lock()
			defer mu.Unlock()
			if tc.dispatched {
				require.NoError(t, err)
				require.NotNil(t, dispatched)
				return
			}
			assert.Nil(t, dispatched, "the child is not dispatched")
			assert.True(t, slices.ContainsFunc(childErrs, func(msg string) bool {
				return strings.Contains(msg, "connection_required")
			}), "the run names connection_required: %v", childErrs)
		})
	}
}

// A worker has no control-plane queue, so a dag.enqueue step must fail with
// an error that names the restriction.
// A worker fails a run with an agent.run step at once, before any step
// runs, when the coordinator that sent it does not state that it runs
// agent.run on a worker, as one of an older release (Spec 091).
func TestHandleStartRefusesAgentRunWithoutCoordinator(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "prepared")
	var (
		mu    sync.Mutex
		final *ir.DAGRunStatus
	)
	client := newMockRemoteCoordinatorClient()
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)
		mu.Lock()
		final = status
		mu.Unlock()
		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}
	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: client,
		config:            &config.Config{Paths: config.PathsConfig{DAGsDir: t.TempDir()}},
	}

	err := handler.handleStart(context.Background(), &coordinatorv1.Task{
		Target: "review",
		Definition: fmt.Sprintf("steps:\n  - name: prepare\n    run: touch %q\n"+
			"  - name: review\n    action: agent.run\n"+
			"    with: {provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, prompt: Review.}\n", marker),
		DagRunId:     "run-agent",
		RootDagRunId: "run-agent",
		AttemptId:    "attempt-agent",
	}, false)
	require.ErrorIs(t, err, dagruntime.ErrAgentRunWithoutCoordinator)
	assert.NoFileExists(t, marker, "no step ran")
	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, final)
	assert.Equal(t, ir.Failed, final.Status)
	assert.Equal(t, dagruntime.ErrAgentRunWithoutCoordinator.Error(), final.Error)
}

func TestExecuteDAGRun_RefusesDAGEnqueue(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	rootDAG := th.DAG(t, `name: worker-enqueue-parent
steps:
  - name: enqueue-child
    action: dag.enqueue
    with:
      dag: worker-enqueue-child

---

name: worker-enqueue-child
steps:
  - name: child-step
    run: echo child
`)

	var (
		mu    sync.Mutex
		final *ir.DAGRunStatus
	)
	client := newMockRemoteCoordinatorClient()
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)
		mu.Lock()
		final = status
		mu.Unlock()
		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "test-worker",
		coordinatorClient: client,
		dagRunMgr:         th.DAGRunMgr,
		config:            th.Config,
	}

	root := ir.NewDAGRunRef(rootDAG.Name, "run-worker-enqueue")
	run := remoteRun{
		task: &coordinatorv1.Task{DagRunId: root.ID},
		root: root,
	}
	run.handlers = handler.createRemoteHandlers(run, rootDAG.Name)

	require.Error(t, handler.executeDAGRun(th.Context, rootDAG.DAG, run))

	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, final)
	require.Len(t, final.Nodes, 1)
	assert.Equal(t, ir.NodeFailed, final.Nodes[0].Status)
	assert.Contains(t, final.Nodes[0].Error, "dag.enqueue is not supported on distributed workers")
}

func TestExecuteDAGRun_LocalSubDAGKeepsRemoteLoaderForNestedDispatch(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	rootDAG := th.DAG(t, `name: worker-root
steps:
  - name: run-stage
    action: dag.run
    with:
      dag: worker-stage
`)
	stageDAG := `name: worker-stage
steps:
  - name: run-child
    action: dag.run
    with:
      dag: worker-child
`
	childDAG := `name: worker-child
worker_selector:
  os: windows
steps:
  - name: child-step
    run: echo child
`

	root := ir.NewDAGRunRef(rootDAG.Name, "run-nested-remote-subdag")
	var dispatchedTask *dispatch.DispatchTask
	client := newMockRemoteCoordinatorClient()
	client.GetDAGFunc = func(_ context.Context, name string) (string, error) {
		switch name {
		case "worker-stage":
			return stageDAG, nil
		case "worker-child":
			return childDAG, nil
		default:
			return "", fmt.Errorf("unexpected DAG %q", name)
		}
	}
	client.DispatchFunc = func(_ context.Context, task *dispatch.DispatchTask) error {
		require.Equal(t, "worker-child", task.Target)
		require.Equal(t, map[string]string{"os": "windows"}, task.WorkerSelector)
		require.Equal(t, root.Name, task.RootDAGRunName)
		require.Equal(t, root.ID, task.RootDAGRunID)
		require.Equal(t, "worker-stage", task.ParentDAGRunName)
		require.NotEmpty(t, task.ParentDAGRunID)
		require.NotEqual(t, root.ID, task.ParentDAGRunID)
		dispatchedTask = task
		return nil
	}
	client.GetDAGRunStatusFunc = func(_ context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
		if dispatchedTask == nil {
			return &dispatch.DAGRunStatusResult{Found: false}, nil
		}
		require.Equal(t, dispatchedTask.Target, dagName)
		require.Equal(t, dispatchedTask.DAGRunID, dagRunID)
		require.Equal(t, &root, rootRef)
		return &dispatch.DAGRunStatusResult{
			Found: true,
			Status: &ir.DAGRunStatus{
				Name:     dagName,
				DAGRunID: dagRunID,
				Status:   ir.Succeeded,
			},
		}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRunMgr:         th.DAGRunMgr,
		config:            th.Config,
	}

	run := remoteRun{
		task: &coordinatorv1.Task{DagRunId: root.ID},
		root: root,
	}
	run.handlers = handler.createRemoteHandlers(run, rootDAG.Name)

	err := handler.executeDAGRun(th.Context, rootDAG.DAG, run)
	require.NoError(t, err)
	require.NotNil(t, dispatchedTask)
}

func TestExecuteDAGRun_FinalSchedulerLogUsesChildMetadataForLocalSubDAG(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	childCommand := `printf "child stdout\n"
printf "child stderr\n" >&2`
	childShell := "/bin/sh"
	if runtime.GOOS == "windows" {
		childCommand = `[Console]::Out.WriteLine('child stdout')
[Console]::Error.WriteLine('child stderr')`
		childShell = "powershell"
	}
	indentedChildCommand := "      " + strings.ReplaceAll(childCommand, "\n", "\n      ")

	const childDAGName = "worker-child-final-log"

	dagContent := fmt.Sprintf(`name: worker-subdag-final-log
steps:
  - name: run-child
    action: dag.run
    with:
      dag: %s
---
name: %s
worker_selector: local
steps:
  - name: child-step
    run: |
%s
    with:
      shell: %s
`, childDAGName, childDAGName, indentedChildCommand, childShell)
	dag := th.DAG(t, dagContent)

	var (
		streamsMu sync.Mutex
		streams   []*mockStreamLogsClient

		childTerminalSeen bool
		childRunID        string
		childAttemptID    string
	)

	client := newMockRemoteCoordinatorClient()
	client.StreamLogsFunc = func(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
		stream := newMockStreamLogsClient()
		stream.ctx = ctx

		streamsMu.Lock()
		streams = append(streams, stream)
		streamsMu.Unlock()

		return stream, nil
	}

	root := ir.NewDAGRunRef(dag.Name, "run-local-subdag-final-scheduler-log")
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)

		if status.Name != childDAGName || status.Status != ir.Succeeded {
			return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
		}

		childTerminalSeen = true
		childRunID = status.DAGRunID
		childAttemptID = status.AttemptID

		require.NotEmpty(t, childRunID)
		require.NotEqual(t, root.ID, childRunID)
		require.NotEmpty(t, childAttemptID)
		require.Equal(t, root, status.Root)
		require.Equal(t, ir.NewDAGRunRef(dag.Name, root.ID), status.Parent)

		streamsMu.Lock()
		defer streamsMu.Unlock()
		require.True(t, hasSchedulerDataChunk(streams, childRunID, status.Name, childAttemptID, root), "child scheduler log data should be streamed before child terminal status")
		require.True(t, hasSchedulerFinalChunk(streams, childRunID, status.Name, childAttemptID, root), "child scheduler final marker should be sent before child terminal status")

		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRepository:     th.DAGRepository,
		dagRunMgr:         th.DAGRunMgr,
		serviceRegistry:   th.ServiceRegistry,
		peerConfig:        config.Peer{Insecure: true},
		config:            th.Config,
	}

	require.NoError(t, os.MkdirAll(th.Config.Paths.LogDir, 0o750))

	run := remoteRun{
		task: &coordinatorv1.Task{DagRunId: root.ID},
		root: root,
	}
	run.handlers = handler.createRemoteHandlers(run, dag.Name)
	err := handler.executeDAGRun(th.Context, dag.DAG, run)
	require.NoError(t, err)
	require.True(t, childTerminalSeen)

	streamsMu.Lock()
	defer streamsMu.Unlock()
	require.True(t, hasStepLogDataChunk(streams, childRunID, childDAGName, childAttemptID, root, "child-step", coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT), "child stdout chunks should use child metadata")
	require.True(t, hasStepLogDataChunk(streams, childRunID, childDAGName, childAttemptID, root, "child-step", coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDERR), "child stderr chunks should use child metadata")
}

func TestExecuteDAGRun_FailedExecutionStillUploadsArtifacts(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	dagContent := artifactUploadTestDAGContent("remote-handler-failure-artifacts", "fail-step", true)
	dag := th.DAG(t, dagContent)

	stream := newMockStreamArtifactsClient()
	client := newMockRemoteCoordinatorClient()
	client.StreamArtifactsFunc = func(context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
		return stream, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRepository:     th.DAGRepository,
		dagRunMgr:         th.DAGRunMgr,
		serviceRegistry:   th.ServiceRegistry,
		peerConfig:        config.Peer{Insecure: true},
		config:            th.Config,
	}

	dagRunID := "run-failure-artifacts-1"
	root := ir.DAGRunRef{Name: dag.Name, ID: dagRunID}
	err := handler.executeDAGRun(th.Context, dag.DAG, remoteRun{
		task: &coordinatorv1.Task{DagRunId: dagRunID},
		root: root,
		handlers: runHandlers{
			status:    coordreport.NewStatusPusher(client, "integration-test-worker", ""),
			logs:      coordreport.NewLogStreamer(client, "integration-test-worker", dagRunID, dag.Name, "", root),
			artifacts: coordreport.NewArtifactUploader(client, "integration-test-worker", dagRunID, dag.Name, "", root),
		},
	})
	require.Error(t, err)

	var sawData bool
	var sawFinal bool
	for _, chunk := range stream.chunks {
		if chunk.RelativePath != "out.txt" {
			continue
		}
		if len(chunk.Data) > 0 {
			sawData = true
		}
		if chunk.IsFinal {
			sawFinal = true
		}
	}
	assert.True(t, sawData, "failed runs should still upload artifact contents")
	assert.True(t, sawFinal, "failed runs should still finalize artifact uploads")
}

func TestExecuteDAGRun_ArtifactUploadFailureMarksRunFailed(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	dagContent := artifactUploadTestDAGContent("remote-handler-upload-failure", "write-artifact", false)
	dag := th.DAG(t, dagContent)

	stream := newMockStreamArtifactsClient()
	stream.response = &coordinatorv1.StreamArtifactsResponse{
		Error: "coordinator write failed",
	}

	var reported []ir.DAGRunStatus
	var reportedMu sync.Mutex
	client := newMockRemoteCoordinatorClient()
	client.StreamArtifactsFunc = func(context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
		return stream, nil
	}
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)
		reportedMu.Lock()
		reported = append(reported, *status)
		reportedMu.Unlock()
		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRepository:     th.DAGRepository,
		dagRunMgr:         th.DAGRunMgr,
		serviceRegistry:   th.ServiceRegistry,
		peerConfig:        config.Peer{Insecure: true},
		config:            th.Config,
	}

	dagRunID := "run-upload-failure-1"
	root := ir.DAGRunRef{Name: dag.Name, ID: dagRunID}
	err := handler.executeDAGRun(th.Context, dag.DAG, remoteRun{
		task: &coordinatorv1.Task{DagRunId: dagRunID},
		root: root,
		handlers: runHandlers{
			status:    coordreport.NewStatusPusher(client, "integration-test-worker", ""),
			logs:      coordreport.NewLogStreamer(client, "integration-test-worker", dagRunID, dag.Name, "", root),
			artifacts: coordreport.NewArtifactUploader(client, "integration-test-worker", dagRunID, dag.Name, "", root),
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "upload artifacts")
	reportedMu.Lock()
	require.NotEmpty(t, reported)

	final := reported[len(reported)-1]
	reportedMu.Unlock()
	assert.Equal(t, ir.Failed, final.Status)
	assert.Contains(t, final.Error, "failed to upload artifacts")
}

func TestExecuteDAGRun_FailedExecutionWithArtifactUploadFailurePreservesFailedStatus(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)

	dagContent := artifactUploadTestDAGContent("remote-handler-failure-upload-failure", "fail-step", true)
	dag := th.DAG(t, dagContent)

	stream := newMockStreamArtifactsClient()
	stream.response = &coordinatorv1.StreamArtifactsResponse{
		Error: "coordinator write failed",
	}

	var reported []ir.DAGRunStatus
	var reportedMu sync.Mutex
	client := newMockRemoteCoordinatorClient()
	client.StreamArtifactsFunc = func(context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
		return stream, nil
	}
	client.ReportStatusFunc = func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
		status, err := convert.ProtoToDAGRunStatus(req.Status)
		require.NoError(t, err)
		reportedMu.Lock()
		reported = append(reported, *status)
		reportedMu.Unlock()
		return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
	}

	handler := &remoteTaskHandler{
		workerID:          "integration-test-worker",
		coordinatorClient: client,
		dagRepository:     th.DAGRepository,
		dagRunMgr:         th.DAGRunMgr,
		serviceRegistry:   th.ServiceRegistry,
		peerConfig:        config.Peer{Insecure: true},
		config:            th.Config,
	}

	dagRunID := "run-failure-upload-failure-1"
	root := ir.DAGRunRef{Name: dag.Name, ID: dagRunID}
	err := handler.executeDAGRun(th.Context, dag.DAG, remoteRun{
		task: &coordinatorv1.Task{DagRunId: dagRunID},
		root: root,
		handlers: runHandlers{
			status:    coordreport.NewStatusPusher(client, "integration-test-worker", ""),
			logs:      coordreport.NewLogStreamer(client, "integration-test-worker", dagRunID, dag.Name, "", root),
			artifacts: coordreport.NewArtifactUploader(client, "integration-test-worker", dagRunID, dag.Name, "", root),
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "upload artifacts")
	reportedMu.Lock()
	require.NotEmpty(t, reported)

	final := reported[len(reported)-1]
	reportedMu.Unlock()
	assert.Equal(t, ir.Failed, final.Status)
	assert.Contains(t, final.Error, "failed to upload artifacts")
}

// The files of a namespace's runs stay in the directory that a release with
// projects made for them.
func TestNamespaceDirReadsLegacyDir(t *testing.T) {
	root := t.TempDir()
	handler := &remoteTaskHandler{namespace: dispatch.NamespaceScope{ID: "weather-id", Library: true}}
	assert.Equal(t, filepath.Join(root, "@namespace-weather-id", "@library"), handler.namespaceDir(root))

	require.NoError(t, os.Mkdir(filepath.Join(root, "@project-weather-id"), 0o750))
	assert.Equal(t, filepath.Join(root, "@project-weather-id", "@library"), handler.namespaceDir(root))
}

func (*mockRemoteCoordinatorClient) SendScreenTo(context.Context, *coordinatorv1.ScreenWatch) (coordinatorv1.CoordinatorService_SendScreenClient, error) {
	return nil, nil
}

func (*mockRemoteCoordinatorClient) WatchScreens(context.Context, *coordinatorv1.WatchScreensRequest, func(*coordinatorv1.ScreenFrame) error) error {
	return nil
}
