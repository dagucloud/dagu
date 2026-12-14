// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

// heldProvider is a fake provider that answers the first request with the
// head and the first event of a stream, then holds the stream open until the
// request ends or release is closed, which ends the answer whole. It answers
// each later request with a whole stream whose text echoes the key. It
// records the key of each request and counts the requests it is serving.
type heldProvider struct {
	opened  chan struct{} // Closed once the answer of the first request has started
	ended   chan struct{} // Closed once the first request has ended before its release
	release chan struct{} // Closing it ends the answer of the first request

	once   sync.Once
	mu     sync.Mutex
	keys   []string
	active int
}

func newHeldProvider() *heldProvider {
	return &heldProvider{opened: make(chan struct{}), ended: make(chan struct{}), release: make(chan struct{})}
}

func (p *heldProvider) serve(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("X-Api-Key")
	p.mu.Lock()
	p.keys = append(p.keys, key)
	p.active++
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.active--
		p.mu.Unlock()
	}()
	first := false
	p.once.Do(func() { first = true })
	w.Header().Set("Content-Type", "text/event-stream")
	if first {
		_, _ = io.WriteString(w, "event: content_block_delta\n"+
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial "}}`+"\n\n")
		_ = http.NewResponseController(w).Flush()
		close(p.opened)
		select {
		case <-r.Context().Done():
			close(p.ended)
			return
		case <-p.release:
		}
	}
	_, _ = io.WriteString(w, "event: content_block_delta\n"+
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done `+key+`"}}`+"\n\n"+
		"event: message_stop\n"+`data: {"type":"message_stop"}`+"\n\n")
}

func (p *heldProvider) requestKeys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.keys...)
}

func (p *heldProvider) activeRequests() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active
}

// expectOpen fails the test when the first request has ended.
func (p *heldProvider) expectOpen(t *testing.T) {
	t.Helper()
	select {
	case <-p.ended:
		t.Fatal("the call to the provider has ended")
	default:
	}
}

// startHeldRun starts the services, a worker, and a run of chat_worker.yaml
// whose step calls held through the coordinator, and returns once the
// provider's answer has started. It returns the environment of the
// coordinator's home and the services.
func startHeldRun(t *testing.T, held *heldProvider, runID string) ([]string, *harness.Runner, *harness.Process) {
	t.Helper()
	env, _, _ := gatewayHome(t, serveOn(t, http.HandlerFunc(held.serve), outboundIP(t)))
	dagu := harness.NewRunner(t)
	services, coordinatorPort := startServices(t, dagu, env)
	startWorker(t, dagu, coordinatorPort, []string{
		"DAGU_HOME=" + t.TempDir(), "DAGU_PEER_TOKEN=" + peerToken, "DAGU_EXPERIMENTAL_CONNECTIONS=true",
	})
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "chat_worker.yaml").ExpectExitCode(0)
	waitClosed(t, held.opened, "the provider got no request")
	require.Equal(t, []string{modelKey}, held.requestKeys())
	return env, dagu, services
}

// leaseCheckBudget is how long the coordinator may take to cancel a stream
// once its lease is gone: the 10-second cadence of its checks, and slack for
// a slow CI host.
const leaseCheckBudget = 10*time.Second + 20*time.Second

// runningReportWait outlasts the reports a worker may still be sending once
// the coordinator holds the report of a started step: the rest of that
// report, then the report the worker sends 100 ms after a run starts. The
// worker gives up on each report after 5 seconds.
const runningReportWait = 2*5*time.Second + time.Second

// A lost lease cancels the open stream of its attempt: once the lease of a
// run on a worker is gone, while the worker still runs the step, the
// coordinator ends the call to the provider at its next check of the lease,
// and the audit line of the request gives connection_forbidden (Spec 094
// §Identity Checks, §Stream, Cancel, and Backpressure).
func TestWorkerLeaseLost(t *testing.T) {
	t.Parallel()
	held := newHeldProvider()
	const runID = "spec094-worker-lease-lost"
	env, dagu, services := startHeldRun(t, held, runID)
	// The worker reports the run's status when the step starts and 100 ms
	// after the run starts, one report after the other, then not until the
	// step ends. A report that reaches the coordinator after the lease is gone
	// is refused, and the worker then stops the step itself, which would end
	// the call before the coordinator's check of the lease does.
	waitForStepStatus(t, dagu, env, runID, "chat_worker.yaml", "summarize", "running")
	time.Sleep(runningReportWait)

	// The coordinator removes the lease of an attempt that its worker no
	// longer renews. The test removes it while the worker still runs.
	ctx := context.Background()
	leases := coordinatorStores(env).DAGRunLeaseStore
	all, err := leases.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	held.expectOpen(t)
	require.NoError(t, leases.Delete(ctx, all[0].AttemptKey))

	select {
	case <-held.ended:
	case <-time.After(leaseCheckBudget):
		t.Fatalf("the call to the provider outlived the lease by %s", leaseCheckBudget)
	}
	waitForLine(t, services, "action=model_relay_request", "run_id="+runID, "reason=connection_forbidden")
}

// A stop of the step cancels the call to the provider: dagu stop of a run on
// a worker whose step waits on an open stream ends the call as canceled, not
// by a later check of the attempt, the run is aborted, and the provider
// then serves no request (Spec 094 §Stream, Cancel, and Backpressure).
func TestWorkerStop(t *testing.T) {
	t.Parallel()
	held := newHeldProvider()
	const runID = "spec094-worker-stop"
	env, dagu, services := startHeldRun(t, held, runID)

	held.expectOpen(t)
	dagu.RunWithEnv(env, "stop", "--run-id="+runID, "chat_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "chat_worker.yaml", "Aborted")
	// The provider sees the closed request a moment after the relay ends
	// it, well within the 10-second recheck that would also end it.
	require.Eventually(t, func() bool { return held.activeRequests() == 0 }, 5*time.Second, 20*time.Millisecond,
		"the provider still serves a request of the aborted run")
	waitClosed(t, held.ended, "the call to the provider outlived the stop")
	waitForLine(t, services, "action=model_relay_request", "run_id="+runID, "reason=canceled")
}

// waitForStepStatus waits until `dagu status`, run with env, gives step of
// the run status, and fails the test when it does not within the wait budget.
func waitForStepStatus(t *testing.T, dagu *harness.Runner, env []string, runID, dag, step, status string) {
	t.Helper()
	type stepStatus struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	want := stepStatus{Name: step, Status: status}
	waitFor(t, fmt.Sprintf("step %s of run %s did not reach %s", step, runID, status), func() bool {
		result := dagu.RunWithEnv(env, "status", "--format", "json", "--run-id="+runID, dag)
		var report struct {
			Steps []stepStatus `json:"steps"`
		}
		if result.ExitCode() != 0 || json.Unmarshal([]byte(result.Stdout()), &report) != nil {
			return false
		}
		return slices.Contains(report.Steps, want)
	})
}

// waitClosed waits until ch is closed, and fails the test with message when
// it is not within the wait budget.
func waitClosed(t *testing.T, ch <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(harness.WaitTimeout(t)):
		t.Fatal(message)
	}
}

// waitForLine waits until a line of the process's output holds every part,
// and fails the test when none does within the wait budget.
func waitForLine(t *testing.T, process *harness.Process, parts ...string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("no line of the output holds %q", parts), func() bool {
		for line := range strings.Lines(process.Output()) {
			if containsAll(line, parts) {
				return true
			}
		}
		return false
	})
}

func containsAll(s string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(s, part) {
			return false
		}
	}
	return true
}

// coordinatorStores returns the stores of the coordinator whose home env
// names.
func coordinatorStores(env []string) *file.ServerStores {
	var dataDir string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "DAGU_DATA_DIR="); ok {
			dataDir = value
		}
	}
	return file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: dataDir}})
}
