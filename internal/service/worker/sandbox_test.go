// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/dagucloud/dagu/v3/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/proto/convert"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

// A worker reports the consumer of sandboxed steps only while the check of
// its host passes, so that a worker whose host cannot start a sandbox, or
// that checks none, as on a host where Dagu never starts one, gets no run
// with a sandboxed step and takes every other run.
func TestWorkerReportsSandboxes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		check func() error
		want  bool
	}{
		"no check":   {nil, false},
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

// A host that cannot start a sandbox is no fault of a worker whose DAGs use
// none, so the worker says so in one line of information, which points to
// dagu sandbox check. What the host lacks, with the commands that add it,
// shows only at debug, for a worker whose check fails where that command,
// another process, passes.
func TestWorkerLogsHostWithoutSandboxes(t *testing.T) {
	t.Parallel()
	const fix = "sudo sysctl -w kernel.unprivileged_userns_clone=1"
	type line struct{ Level, Msg, Err string }
	check := func(opts ...logger.Option) (string, []line) {
		var logs bytes.Buffer
		opts = append(opts, logger.WithWriter(&logs), logger.WithFormat("json"), logger.WithQuiet())
		ctx := logger.WithLogger(t.Context(), logger.NewLogger(opts...))
		w := NewWorker("worker-1", 1, newMockRemoteCoordinatorClient(), nil, &config.Config{}, nil)
		w.SetSandboxCheck(func() error {
			return &sandbox.HostError{Missing: []sandbox.Need{{What: "Unprivileged user namespaces are off.", Fix: fix}}}
		})
		require.False(t, w.checkSandboxes(ctx))
		raw := logs.String()
		var lines []line
		for dec := json.NewDecoder(&logs); dec.More(); {
			var l line
			require.NoError(t, dec.Decode(&l), raw)
			lines = append(lines, l)
		}
		return raw, lines
	}

	raw, info := check()
	require.Len(t, info, 1, raw)
	assert.Equal(t, "INFO", info[0].Level)
	assert.Contains(t, info[0].Msg, `"dagu sandbox check" on this host tells what it lacks`)
	assert.NotContains(t, raw, "sudo")

	raw, debug := check(logger.WithDebug())
	require.Len(t, debug, 2, raw)
	assert.Equal(t, "DEBUG", debug[1].Level)
	assert.Contains(t, debug[1].Err, fix)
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
	cfg := &config.Config{Paths: config.PathsConfig{DAGsDir: t.TempDir(), DataDir: t.TempDir()}}
	handler := NewRemoteTaskHandler(RemoteTaskHandlerConfig{
		WorkerID:          "test-worker",
		CoordinatorClient: client,
		Config:            cfg,
		NamespaceRegistry: namespaceregistry.New(cfg.Paths.DataDir),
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
