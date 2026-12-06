// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// peerToken is the peer token of the coordinator and the worker, which have
// Dagu homes of their own.
const peerToken = "spec094-peer-token"

// A chat.completion step that names a model connection runs on a worker
// that has no key: its request goes over the coordinator's relay, the
// provider gets the key, the answer reaches the run with the key masked, and
// no file of the worker holds the key (Spec 094 §Where the Gateway Runs,
// §The RPC).
func TestWorkerChat(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	workerHome := startDistributed(t, dagu, env)

	const runID = "spec094-worker-chat"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "chat_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "chat_worker.yaml", "Succeeded")

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	require.True(t, holdsText(t, coordinatorHome, "done "+strings.Repeat("*", len(modelKey))),
		"the coordinator keeps the step's masked answer")
	expectNoKey(t, workerHome, coordinatorHome)
}

// A run on a worker fails admission with a connection whose base URL is
// local to the host that dials it, and the provider gets no request (Spec
// 093 §Binding).
func TestWorkerLoopback(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	startDistributed(t, dagu, env)

	const runID = "spec094-worker-loopback"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "chat_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "chat_worker.yaml", "Failed")
	require.True(t, holdsText(t, strings.TrimPrefix(env[0], "DAGU_HOME="), "is local to the host that dials it, so a run on a worker cannot use it"),
		"the run's log gives the reason")
	require.Empty(t, fake.requests())
}

// startDistributed starts the services with a coordinator in env's home and
// a worker with the label spec094=true in a Dagu home of its own, which it
// returns.
func startDistributed(t *testing.T, dagu *harness.Runner, env []string) string {
	t.Helper()
	env = append(env, "DAGU_PEER_TOKEN="+peerToken)
	coordinatorPort := harness.FreePort(t)
	services := dagu.StartWithEnv(env,
		"start-all",
		"--host=127.0.0.1",
		fmt.Sprintf("--port=%d", harness.FreePort(t)),
		"--dags="+dagu.ProjectPath("."),
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", coordinatorPort),
	)
	t.Cleanup(services.Stop)
	logOnFailure(t, "services", services)
	waitForListener(t, services, fmt.Sprintf("127.0.0.1:%d", coordinatorPort))

	workerHome := t.TempDir()
	worker := dagu.StartWithEnv([]string{
		"DAGU_HOME=" + workerHome, "DAGU_PEER_TOKEN=" + peerToken, "DAGU_EXPERIMENTAL_CONNECTIONS=true",
	},
		"worker",
		"--worker.id=spec094-worker",
		"--worker.health-port=0",
		"--worker.labels=spec094=true",
		fmt.Sprintf("--worker.coordinators=127.0.0.1:%d", coordinatorPort),
	)
	t.Cleanup(worker.Stop)
	logOnFailure(t, "worker", worker)
	return workerHome
}

// startOn serves p on ip, and returns its URL.
func startOn(t *testing.T, p *provider, ip net.IP) string {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	require.NoError(t, err)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(p.serve))
	_ = srv.Listener.Close()
	srv.Listener = listener
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.URL
}

// outboundIP returns an IPv4 address of this host that is not a loopback
// address, which a run on a worker may dial. The test is skipped on a host
// without one.
func outboundIP(t *testing.T) net.IP {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	require.NoError(t, err)
	for _, addr := range addrs {
		if ipNet, ok := addr.(*net.IPNet); ok && !ipNet.IP.IsLoopback() && ipNet.IP.To4() != nil && !ipNet.IP.IsLinkLocalUnicast() {
			return ipNet.IP
		}
	}
	t.Skip("the host has no IPv4 address other than a loopback one")
	return nil
}

// holdsText reports whether a file under dir holds text.
func holdsText(t *testing.T, dir, text string) bool {
	t.Helper()
	found := false
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || found {
			return err
		}
		data, err := fileutil.ReadFile(path)
		require.NoError(t, err)
		found = strings.Contains(string(data), text)
		return nil
	}))
	return found
}

// logOnFailure logs a process's output once a failed test ends.
func logOnFailure(t *testing.T, name string, process *harness.Process) {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			process.Stop()
			t.Logf("%s output:\n%s", name, process.FailureOutput())
		}
	})
}

func waitForListener(t *testing.T, process *harness.Process, address string) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for time.Now().Before(deadline) {
		select {
		case <-process.Done():
			t.Fatalf("service exited during startup: %s", process.FailureOutput())
		default:
		}
		if conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond); err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("service did not listen on %s", address)
}
