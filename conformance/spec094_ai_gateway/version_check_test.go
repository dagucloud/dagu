// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// olderConsumers are the connection consumers that a worker of a release
// before the model gateway reports.
var olderConsumers = []string{"http.request", "mail", "mcp.call", "secret"}

// fakeWorker is a worker on the peer token, played by the test, that
// reports consumers with the label spec094=true.
type fakeWorker struct {
	client    coordinatorv1.CoordinatorServiceClient
	id        string
	consumers []string
}

// heartbeat sends the worker's heartbeats until the test ends.
func (w fakeWorker) heartbeat(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(metadata.AppendToOutgoingContext(t.Context(), "dagu-peer-token", peerToken))
	timeout := harness.WaitTimeout(t)
	send := func() error {
		callCtx, cancelCall := context.WithTimeout(ctx, timeout)
		defer cancelCall()
		_, err := w.client.Heartbeat(callCtx, &coordinatorv1.HeartbeatRequest{
			WorkerId: w.id, Host: w.id, Labels: map[string]string{"spec094": "true"},
			Stats:            &coordinatorv1.WorkerStats{TotalPollers: 1},
			ConnectionTokens: true, ConnectionConsumers: w.consumers,
		})
		return err
	}
	t.Cleanup(cancel)
	require.NoError(t, send())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = send()
			}
		}
	}()
}

// poll asks the coordinator for a task for at most wait, and returns the
// task, or nil when none came.
func (w fakeWorker) poll(t *testing.T, wait time.Duration) *coordinatorv1.Task {
	t.Helper()
	ctx, cancel := context.WithTimeout(peerContext(t), wait)
	defer cancel()
	resp, err := w.client.Poll(ctx, &coordinatorv1.PollRequest{
		WorkerId: w.id, PollerId: w.id + "-poller", Labels: map[string]string{"spec094": "true"},
		ConnectionTokens: true, ConnectionConsumers: w.consumers,
	})
	if status.Code(err) == codes.DeadlineExceeded {
		return nil
	}
	require.NoError(t, err)
	return resp.Task
}

// A worker that does not report the consumer model, as a worker of an older
// release, gets no run whose step uses a model connection: the run waits,
// saying that the matching workers must be upgraded, and a worker that
// reports model takes it (Spec 094 §Version Check).
func TestWorkerWithoutModel(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	_, coordinatorPort := startServices(t, dagu, env)
	client := coordinatorClient(t, coordinatorPort, insecure.NewCredentials())
	older := fakeWorker{client: client, id: "spec094-older-worker", consumers: olderConsumers}
	older.heartbeat(t)

	const runID = "spec094-worker-without-model"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "chat_worker.yaml").ExpectExitCode(0)
	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for !holdsText(t, coordinatorHome, "Upgrade the matching workers.") {
		require.True(t, time.Now().Before(deadline), "the run does not say why it waits")
		time.Sleep(100 * time.Millisecond)
	}
	require.Nil(t, older.poll(t, 5*time.Second), "the older worker gets the run")
	dagu.WaitForStatus(env, runID, "chat_worker.yaml", "Queued")

	current := fakeWorker{client: client, id: "spec094-current-worker", consumers: append(slices.Clone(olderConsumers), "model")}
	current.heartbeat(t)
	var task *coordinatorv1.Task
	for deadline := time.Now().Add(harness.WaitTimeout(t)); task == nil; {
		require.True(t, time.Now().Before(deadline), "a worker that reports model gets no run")
		task = current.poll(t, 5*time.Second)
	}
	require.Equal(t, runID, task.DagRunId)
	require.Empty(t, fake.requests())
}
