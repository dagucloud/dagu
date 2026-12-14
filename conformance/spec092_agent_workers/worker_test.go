// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec092_agent_workers holds black-box conformance tests for
// agent.run on a worker.
package spec092_agent_workers_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/project"
)

const (
	// modelKey is the key of the model connection, which only the
	// coordinator holds.
	modelKey = "sk-ant-conformance-spec092-key"
	// peerToken is the peer token of the coordinator and the worker, which
	// have Dagu homes of their own.
	peerToken = "spec092-peer-token"
)

// agentRunDAG is an agent.run step of claude that runs on the worker of
// startDistributed, in the directory %s.
const agentRunDAG = `working_dir: %q
worker_selector:
  spec092: "true"
steps:
  - name: review
    action: agent.run
    stdout: answer.txt
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Review the change.
`

// An agent.run step of claude runs on a worker that has no key: the CLI
// talks to the relay of its attempt, the provider gets the key from the
// coordinator, the text of the result is the stdout of the step with the key
// masked, the coordinator keeps the stream file of the step next to its
// stdout log, and no file of the worker or of the coordinator holds the key
// (Spec 092 "agent.run on a worker").
func TestWorkerAgentRun(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env := modelHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	workerHome := startDistributed(t, dagu, env, installClaude(t)...)
	dagu.WriteFile("agent_worker.yaml", fmt.Sprintf(agentRunDAG, dagu.ProjectPath(".")))

	const runID = "spec092-worker-agent-run"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "agent_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "agent_worker.yaml", "Succeeded")

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	dagu.ExpectFileContains("answer.txt", `"text":"done `+strings.Repeat("*", len(modelKey))+`"`)
	dagu.ExpectFileContains("cli.txt", "--output-format stream-json")

	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	var streams []string
	eachFile(t, coordinatorHome, func(path, text string) {
		if strings.HasSuffix(path, ".stream.jsonl") {
			streams = append(streams, text)
		}
	})
	require.Len(t, streams, 1, "the coordinator keeps the stream file of the step")
	require.Contains(t, streams[0], `"type":"result"`)
	expectNoKey(t, workerHome, coordinatorHome, dagu.ProjectPath("."))
}

// provider is a fake provider that records the key of each request and
// answers with a stream whose text echoes the key.
type provider struct {
	mu   sync.Mutex
	keys []string
}

func (p *provider) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.keys = append(p.keys, r.Method+" "+r.URL.Path+" "+r.Header.Get("X-Api-Key"))
	p.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "event: content_block_delta\n"+
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done `+r.Header.Get("X-Api-Key")+`"}}`+"\n\n"+
		"event: message_stop\n"+`data: {"type":"message_stop"}`+"\n\n")
}

func (p *provider) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.keys...)
}

// startOn serves p on ip, and returns its URL. The coordinator refuses a
// base URL that is local to its host for a run on a worker.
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
// address. The test is skipped on a host without one.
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

// modelHome stores the model connection anthropic-main in the default
// project of a new home, connected with modelKey and served at baseURL, and
// returns the environment that points dagu at that home with connections on.
func modelHome(t *testing.T, baseURL string) []string {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(home, "data")}}
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	endpoints := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: baseURL, Auth: connection.AuthXAPIKey},
	}
	conn, err := store.Create(ctx, &connection.Connection{
		Workspace: project.DefaultName, Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "custom", Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: modelKey, Endpoints: endpoints}
		return nil
	})
	require.NoError(t, err)
	return []string{"DAGU_HOME=" + home, "DAGU_DATA_DIR=" + cfg.Paths.DataDir, "DAGU_EXPERIMENTAL_CONNECTIONS=true"}
}

// fakeClaude builds testdata/claude.go once for every test that uses it. A
// run as root reads the build that DAGU_TEST_FAKE_CLAUDE names instead, so
// that root builds nothing.
var fakeClaude = sync.OnceValues(func() ([]byte, error) {
	if path := os.Getenv("DAGU_TEST_FAKE_CLAUDE"); path != "" {
		return fileutil.ReadFile(path)
	}
	dir, err := os.MkdirTemp("", "spec092-claude-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = fileutil.RemoveAll(dir) }()
	path := filepath.Join(dir, "claude")
	output, err := exec.Command("go", "build", "-o", path, "testdata/claude.go").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("build the fake claude: %w\n%s", err, output)
	}
	return fileutil.ReadFile(path)
})

// installClaude puts the fake claude in a folder that every user can pass,
// as a restricted user must to run it, and returns the PATH that puts it
// first.
func installClaude(t *testing.T) []string {
	t.Helper()
	data, err := fakeClaude()
	require.NoError(t, err)
	name := "claude"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := openDir(t, 0o755)
	require.NoError(t, os.WriteFile(filepath.Join(bin, name), data, 0o755)) //nolint:gosec // the fake CLI runs
	return []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
}

// openDir makes a folder with mode in the temp folder of the host. A
// restricted user can reach it, unlike a folder of t.TempDir.
func openDir(t *testing.T, mode fs.FileMode) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "spec092-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = fileutil.RemoveAll(dir) })
	require.NoError(t, os.Chmod(dir, mode)) //nolint:gosec // restricted users pass or write the folder
	return dir
}

// startDistributed starts the services with a coordinator in env's home and
// a worker with the label spec092=true and workerEnv in a Dagu home of its
// own, which it returns.
func startDistributed(t *testing.T, dagu *harness.Runner, env []string, workerEnv ...string) string {
	t.Helper()
	workerHome := t.TempDir()
	startWorker(t, dagu, startServices(t, dagu, env, 0), "spec092-worker", workerHome, workerEnv...)
	return workerHome
}

// startServices starts the services with a coordinator in env's home and
// the web server on port, and returns the address of the coordinator.
// Port 0 lets the system choose one for a test that uses no HTTP endpoint,
// which a port from FreePort cannot share with the coordinator's.
func startServices(t *testing.T, dagu *harness.Runner, env []string, port int) string {
	t.Helper()
	env = append(env, "DAGU_PEER_TOKEN="+peerToken)
	coordinatorPort := harness.FreePort(t)
	services := dagu.StartWithEnv(env,
		"start-all",
		"--host=127.0.0.1",
		fmt.Sprintf("--port=%d", port),
		"--dags="+dagu.ProjectPath("."),
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", coordinatorPort),
	)
	t.Cleanup(services.Stop)
	logOnFailure(t, "services", services)
	coordinator := fmt.Sprintf("127.0.0.1:%d", coordinatorPort)
	waitForListener(t, services, coordinator)
	return coordinator
}

// startWorker starts the worker id with the label spec092=true and env in
// the Dagu home home, which polls the coordinator at address coordinator.
func startWorker(t *testing.T, dagu *harness.Runner, coordinator, id, home string, env ...string) *harness.Process {
	t.Helper()
	worker := dagu.StartWithEnv(append([]string{
		"DAGU_HOME=" + home, "DAGU_PEER_TOKEN=" + peerToken, "DAGU_EXPERIMENTAL_CONNECTIONS=true",
	}, env...),
		"worker",
		"--worker.id="+id,
		"--worker.health-port=0",
		"--worker.labels=spec092=true",
		"--worker.coordinators="+coordinator,
	)
	t.Cleanup(worker.Stop)
	logOnFailure(t, id, worker)
	return worker
}

// expectNoKey fails when a file under one of dirs holds modelKey.
func expectNoKey(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		eachFile(t, dir, func(path, text string) {
			require.NotContains(t, text, modelKey, path)
		})
	}
}

// eachFile calls visit with each file under dir and its text. It passes over
// a file that a running service removes during the walk, and lock files,
// which Windows does not let others read while a service holds the lock.
func eachFile(t *testing.T, dir string, visit func(path, text string)) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() || strings.HasSuffix(path, ".flock") {
			return err
		}
		data, err := fileutil.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		require.NoError(t, err)
		visit(path, string(data))
		return nil
	}))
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
