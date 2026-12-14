// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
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
	"github.com/dagucloud/dagu/v2/internal/dispatch"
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
// release, gets no run whose step uses a model connection. The run waits,
// saying that the matching workers must be upgraded. Once a worker that
// reports model registers, the run's task is pending: the older worker,
// polling first, still does not get it, and the worker that reports model
// does (Spec 094 §Version Check).
func TestWorkerWithoutModel(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	services, coordinatorPort := startServices(t, dagu, env)
	client := coordinatorClient(t, coordinatorPort, insecure.NewCredentials())
	older := fakeWorker{client: client, id: "spec094-older-worker", consumers: olderConsumers}
	older.heartbeat(t)

	const runID = "spec094-worker-without-model"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "chat_worker.yaml").ExpectExitCode(0)
	server := serverAddr(t, services)
	waitFor(t, "the run does not say that the matching workers must be upgraded", func() bool {
		return slices.ContainsFunc(runConditions(t, server, "chat_worker", runID), func(message string) bool {
			return strings.Contains(message, "Upgrade the matching workers.")
		})
	})

	current := fakeWorker{client: client, id: "spec094-current-worker", consumers: append(slices.Clone(olderConsumers), "model")}
	current.heartbeat(t)
	waitFor(t, "the run's task is not pending", func() bool {
		pending, err := coordinatorStores(env).DispatchTaskStore.ListStalePending(context.Background(), time.Now().Add(time.Hour))
		require.NoError(t, err)
		return slices.ContainsFunc(pending, func(task *dispatch.DispatchTask) bool { return task.DAGRunID == runID })
	})
	require.Nil(t, older.poll(t, 5*time.Second), "the older worker gets the run")
	var task *coordinatorv1.Task
	waitFor(t, "the worker that reports model gets no run", func() bool {
		task = current.poll(t, 5*time.Second)
		return task != nil
	})
	require.Equal(t, runID, task.DagRunId)
	require.Empty(t, fake.requests())
}

// serverAddr returns the address of the HTTP server of the services once
// they have logged it.
func serverAddr(t *testing.T, services *harness.Process) string {
	t.Helper()
	var addr string
	waitFor(t, "the server did not start", func() bool {
		for line := range strings.Lines(services.Output()) {
			if !strings.Contains(line, `msg="Server is starting"`) {
				continue
			}
			for field := range strings.FieldsSeq(line) {
				if value, ok := strings.CutPrefix(field, "addr="); ok {
					addr = value
					return true
				}
			}
		}
		return false
	})
	return addr
}

// runConditions returns the messages of the conditions of the run that the
// run-details API of the server at addr gives.
func runConditions(t *testing.T, addr, dagName, runID string) []string {
	t.Helper()
	req, err := http.NewRequestWithContext(callContext(t), http.MethodGet, "http://"+addr+"/api/v1/dag-runs/"+dagName+"/"+runID, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var details struct {
		DAGRunDetails struct {
			Conditions []struct {
				Message string `json:"message"`
			} `json:"conditions"`
		} `json:"dagRunDetails"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&details))
	messages := make([]string, 0, len(details.DAGRunDetails.Conditions))
	for _, condition := range details.DAGRunDetails.Conditions {
		messages = append(messages, condition.Message)
	}
	return messages
}

// waitFor waits until done reports true, and fails the test with message
// when it does not within the wait budget.
func waitFor(t *testing.T, message string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for !done() {
		if !time.Now().Before(deadline) {
			t.Fatal(message)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
