// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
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

// The same chat.completion step in a DAG of the namespace eng runs on the
// worker with the model connection of eng. The default namespace has a
// connection and a DAG of the same names, and the provider never gets the
// key of that connection (Spec 094 §Identity Checks).
func TestWorkerChatNamespace(t *testing.T) {
	t.Parallel()
	const engKey = "sk-ant-conformance-eng-key"
	fake := &provider{}
	baseURL := startOn(t, fake, outboundIP(t))
	env, store, _ := gatewayHome(t, baseURL)
	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	_, err := namespaceregistry.New(strings.TrimPrefix(env[1], "DAGU_DATA_DIR=")).Create(context.Background(), namespace.CreateInput{Name: "eng"})
	require.NoError(t, err)
	addModelConnection(t, store, "eng", "anthropic-main", engKey, map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: baseURL, Auth: connection.AuthXAPIKey},
	}, nil)
	dagu := harness.NewRunner(t)
	dag, err := os.ReadFile(dagu.ProjectPath("chat_worker.yaml"))
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(coordinatorHome, "namespaces", "eng"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(coordinatorHome, "namespaces", "eng", "chat_worker.yaml"), dag, 0o600))
	startDistributed(t, dagu, env)

	const runID = "spec094-worker-chat-namespace"
	engEnv := append(slices.Clone(env), "DAGU_NAMESPACE=eng")
	dagu.RunWithEnv(engEnv, "enqueue", "--run-id="+runID, "chat_worker").ExpectExitCode(0)
	dagu.WaitForStatus(engEnv, runID, "chat_worker", "Succeeded")

	require.Equal(t, []string{"POST /v1/messages " + engKey}, fake.requests())
	require.True(t, holdsText(t, coordinatorHome, "done "+strings.Repeat("*", len(engKey))),
		"the coordinator keeps the step's masked answer")
}

// cliWorkerDAG is a harness.run step that runs on the worker of
// startDistributed, in the directory %s, with the CLI %s on the model
// connection %s and the model %s.
const cliWorkerDAG = `working_dir: %q
worker_selector:
  spec094: "true"
steps:
  - name: review
    action: harness.run
    with:
      provider: %s
      connection: %s
      model: %s
      effort: high
      prompt: Review the change.
`

// A harness.run step of claude on a model connection runs on a worker that
// has no key: the CLI talks to the relay of its attempt with the relay
// secret, the relay sends each request over the coordinator's relay, the
// provider gets the key, and neither the CLI nor any file of the worker or
// of the run holds it (Spec 094 §The Relay, §The RPC).
func TestWorkerClaude(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	workerHome := startDistributed(t, dagu, env, claudeEnv(t, dagu, nil)...)
	dagu.WriteFile("claude_worker.yaml", fmt.Sprintf(cliWorkerDAG, dagu.ProjectPath("."), "claude", "anthropic-main", "claude-sonnet-4-6"))

	const runID = "spec094-worker-claude"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "claude_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "claude_worker.yaml", "Succeeded")

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	cli := cliValues(t, dagu)
	require.True(t, strings.HasPrefix(cli["ANTHROPIC_BASE_URL"], "http://127.0.0.1:"), cli["ANTHROPIC_BASE_URL"])
	require.Len(t, cli["ANTHROPIC_API_KEY"], 43, "the relay secret, not a key of the environment")
	require.Empty(t, cli["CLAUDE_CODE_OAUTH_TOKEN"])
	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	require.True(t, holdsText(t, coordinatorHome, "done "+strings.Repeat("*", len(modelKey))),
		"the coordinator keeps the step's masked answer")
	expectNoKey(t, workerHome, coordinatorHome, dagu.ProjectPath("."))
}

// A harness.run step of codex on a model connection runs on a worker that
// has no key: codex sends its Responses request to the relay of its
// attempt, the relay sends it over the coordinator's relay, the provider
// gets the key, and neither the CLI nor any file of the worker or of the
// run holds it (Spec 094 §The Relay, §The RPC).
func TestWorkerCodex(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env := codexHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	workerHome := startDistributed(t, dagu, env, codexEnv(t, dagu, nil)...)
	dagu.WriteFile("codex_worker.yaml", fmt.Sprintf(cliWorkerDAG, dagu.ProjectPath("."), "codex", "openai-team", "gpt-5"))

	const runID = "spec094-worker-codex"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "codex_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "codex_worker.yaml", "Succeeded")

	require.Equal(t, []string{"POST /responses " + modelKey}, fake.requests())
	expectCodexCLI(t, dagu)
	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	require.True(t, holdsText(t, coordinatorHome, "done "+strings.Repeat("*", len(modelKey))),
		"the coordinator keeps the step's masked answer")
	expectNoKey(t, workerHome, coordinatorHome, dagu.ProjectPath("."))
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
// a worker with the label spec094=true and workerEnv in a Dagu home of its
// own, which it returns.
func startDistributed(t *testing.T, dagu *harness.Runner, env []string, workerEnv ...string) string {
	t.Helper()
	_, coordinatorPort := startServices(t, dagu, env)
	workerHome := t.TempDir()
	startWorker(t, dagu, coordinatorPort, append([]string{
		"DAGU_HOME=" + workerHome, "DAGU_PEER_TOKEN=" + peerToken, "DAGU_EXPERIMENTAL_CONNECTIONS=true",
	}, workerEnv...))
	return workerHome
}

// startServices starts the services with a coordinator in env's home and the
// peer token, and returns them and the coordinator's port once it listens.
func startServices(t *testing.T, dagu *harness.Runner, env []string) (*harness.Process, int) {
	t.Helper()
	// No update check: a test reaches no service outside the host.
	env = append(env, "DAGU_PEER_TOKEN="+peerToken, "DAGU_CHECK_UPDATES=false")
	coordinatorPort := harness.FreePort(t)
	services := dagu.StartWithEnv(env,
		"start-all",
		"--host=127.0.0.1",
		// The migration gate opens the port before the server does, so one
		// that the system chooses could be taken in between.
		fmt.Sprintf("--port=%d", harness.FreePort(t)),
		"--dags="+dagu.ProjectPath("."),
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", coordinatorPort),
	)
	t.Cleanup(services.Stop)
	logOnFailure(t, "services", services)
	waitForListener(t, services, fmt.Sprintf("127.0.0.1:%d", coordinatorPort))
	return services, coordinatorPort
}

// startWorker starts the worker spec094-worker with the label spec094=true
// and env, under the coordinator at coordinatorPort, and returns it.
func startWorker(t *testing.T, dagu *harness.Runner, coordinatorPort int, env []string) *harness.Process {
	t.Helper()
	worker := dagu.StartWithEnv(env,
		"worker",
		"--worker.id=spec094-worker",
		"--worker.health-port=0",
		"--worker.labels=spec094=true",
		fmt.Sprintf("--worker.coordinators=127.0.0.1:%d", coordinatorPort),
	)
	t.Cleanup(worker.Stop)
	logOnFailure(t, "worker", worker)
	return worker
}

// startOn serves p on ip, and returns its URL.
func startOn(t *testing.T, p *provider, ip net.IP) string {
	t.Helper()
	return serveOn(t, http.HandlerFunc(p.serve), ip)
}

// serveOn serves handler on ip, and returns its URL.
func serveOn(t *testing.T, handler http.Handler, ip net.IP) string {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	require.NoError(t, err)
	srv := httptest.NewUnstartedServer(handler)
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
	eachFile(t, dir, func(_, content string) {
		found = found || strings.Contains(content, text)
	})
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
