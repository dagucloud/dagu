// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"context"
	"io"
	"net/http"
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
// request ends. It records the key of each request.
type heldProvider struct {
	opened chan struct{} // Closed once the answer of the first request has started
	ended  chan struct{} // Closed once the first request has ended

	once sync.Once
	mu   sync.Mutex
	keys []string
}

func newHeldProvider() *heldProvider {
	return &heldProvider{opened: make(chan struct{}), ended: make(chan struct{})}
}

func (p *heldProvider) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.keys = append(p.keys, r.Header.Get("X-Api-Key"))
	p.mu.Unlock()
	first := false
	p.once.Do(func() { first = true })
	if !first {
		http.Error(w, "the fake provider holds one request only", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "event: content_block_delta\n"+
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}`+"\n\n")
	_ = http.NewResponseController(w).Flush()
	close(p.opened)
	<-r.Context().Done()
	close(p.ended)
}

func (p *heldProvider) requestKeys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.keys...)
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

// A lost lease cancels the open stream of its attempt: once the lease of a
// run on a worker is gone, while the worker still runs the step, the
// coordinator ends the call to the provider within its check of the lease,
// and the audit line gives connection_forbidden (Spec 094 §Identity Checks,
// §Stream, Cancel, and Backpressure).
func TestWorkerLeaseLost(t *testing.T) {
	t.Parallel()
	held := newHeldProvider()
	env, _, services := startHeldRun(t, held, "spec094-worker-lease-lost")
	select {
	case <-held.ended:
		t.Fatal("the call to the provider ended before the lease was lost")
	default:
	}

	// The coordinator removes the lease of an attempt that its worker no
	// longer renews. The test removes it while the worker still runs.
	ctx := context.Background()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: envValue(env, "DAGU_DATA_DIR")}}
	leases := file.NewServerStores(cfg).DAGRunLeaseStore
	all, err := leases.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.NoError(t, leases.Delete(ctx, all[0].AttemptKey))

	waitClosed(t, held.ended, "the call to the provider outlived the lease")
	waitForLine(t, services, "action=model_relay_request", "reason=connection_forbidden")
}

// A stop of the step cancels the call to the provider: dagu stop of a run on
// a worker whose step waits on an open stream ends the call, and the run is
// aborted (Spec 094 §Stream, Cancel, and Backpressure).
func TestWorkerStop(t *testing.T) {
	t.Parallel()
	held := newHeldProvider()
	const runID = "spec094-worker-stop"
	env, dagu, _ := startHeldRun(t, held, runID)

	dagu.RunWithEnv(env, "stop", "--run-id="+runID, "chat_worker.yaml").ExpectExitCode(0)
	waitClosed(t, held.ended, "the call to the provider outlived the stop")
	dagu.WaitForStatus(env, runID, "chat_worker.yaml", "Aborted")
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
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		for line := range strings.Lines(process.Output()) {
			if containsAll(line, parts) {
				return
			}
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("no line of the output holds %q", parts)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func containsAll(s string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(s, part) {
			return false
		}
	}
	return true
}

// envValue returns the value of key in env.
func envValue(env []string, key string) string {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, key+"="); ok {
			return value
		}
	}
	return ""
}
