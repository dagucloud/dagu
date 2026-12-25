// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// A worker reports the consumer of sandboxed steps only while the check of
// its host passes, so that a worker whose host cannot start a sandbox, or
// that has sandboxes off, gets no run with a sandboxed step and takes every
// other run.
func TestWorkerReportsSandboxes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		check func() error
		want  bool
	}{
		"off":        {nil, false},
		"host lacks": {func() error { return errors.New("runsc is missing") }, false},
		"host can":   {func() error { return nil }, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			heartbeat, poll := reportedConsumers(t, func(w *Worker) {
				if tc.check != nil {
					w.SetSandboxCheck(tc.check)
				}
			})
			assert.Equal(t, tc.want, slices.Contains(heartbeat, spec.ConnectionConsumerSandbox), "heartbeat")
			assert.Equal(t, tc.want, slices.Contains(poll, spec.ConnectionConsumerSandbox), "poll")
		})
	}
}

// A worker whose host could not start a sandbox checks the host again, and
// takes runs with sandboxed steps once it can, without a restart: its
// heartbeats say so, and its polls that wait end and poll again with
// sandboxes.
func TestWorkerSandboxesAfterRepair(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	var repaired atomic.Bool
	var mu sync.Mutex
	var heartbeat, poll []string
	reports := func() (bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(heartbeat, spec.ConnectionConsumerSandbox), slices.Contains(poll, spec.ConnectionConsumerSandbox)
	}
	client := newMockRemoteCoordinatorClient()
	client.HeartbeatFunc = func(_ context.Context, req *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		heartbeat = req.GetConnectionConsumers()
		return &coordinatorv1.HeartbeatResponse{}, nil
	}
	// A poll waits until a task matches its consumers, as with a
	// coordinator that holds none for it.
	client.PollFunc = func(ctx context.Context, _ backoff.RetryPolicy, req *coordinatorv1.PollRequest) (*coordinatorv1.Task, error) {
		mu.Lock()
		poll = req.GetConnectionConsumers()
		mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	w := NewWorker("worker-1", 1, client, nil, &config.Config{}, nil)
	w.SetHandler(noopHealthTaskHandler{})
	w.SetSandboxCheck(func() error {
		if repaired.Load() {
			return nil
		}
		return errors.New("runsc is missing")
	})
	w.sandboxRecheck = 10 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- w.Start(ctx) }()

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return heartbeat != nil && poll != nil
	}, 5*time.Second, 10*time.Millisecond)
	inHeartbeat, inPoll := reports()
	require.False(t, inHeartbeat)
	require.False(t, inPoll)

	repaired.Store(true)
	require.Eventually(t, func() bool {
		inHeartbeat, inPoll := reports()
		return inHeartbeat && inPoll
	}, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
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
		Definition:   fmt.Sprintf("type: chain\nsteps:\n  - name: host\n    run: echo host\n  - name: boxed\n    sandbox: {image: alpine}\n    run: touch %q\n", marker),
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
	assert.Contains(t, final.Nodes[1].Error, "on the host of the worker test-worker: the coordinator did not name the namespace of this run")
}
