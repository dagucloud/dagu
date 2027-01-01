// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/connection"
	namespacepkg "github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
)

const (
	// peerToken is the peer token of the coordinator and the worker, which
	// have Dagu homes of their own.
	peerToken = "spec091-peer-token"
	// modelKey is the key of the model connection of modelHome, which only
	// the coordinator holds.
	modelKey = "sk-ant-conformance-spec091-worker-key"
)

// agentRunDAG is an agent.run step of claude that runs on the worker of
// startDistributed, in the directory %s.
const agentRunDAG = `working_dir: %q
worker_selector:
  spec091: "true"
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

// workerToolDAG is an agent.run step that runs on the worker of startWorker,
// in the directory %s, with the DAG tool ticket, which only the DAGs
// directory of the coordinator holds. The entry leaves the input TICKET to
// the agent, which a check of a tool DAG would also refuse.
const workerToolDAG = `working_dir: %q
worker_selector:
  spec091: "true"
steps:
  - id: review
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: quiet
      dags:
        - name: ticket
`

// ticketDAG is the DAG tool of workerToolDAG.
const ticketDAG = `params: [TICKET]
steps:
  - run: echo "ticket $TICKET"
    output: ANSWER
`

// On a worker, a step whose DAG tool the worker gets by name from the
// coordinator fails when it starts, before its CLI and before the other
// checks of a tool DAG, and the error tells where to put the DAG: the
// coordinator sends its text without its base config and its file (Spec 091
// §Status, §The contract).
func TestWorkerToolDAGByName(t *testing.T) {
	t.Parallel()
	p := newProjectOn(t, outboundIP(t).String(), "claude")
	p.dagu.WriteFile("ticket.yaml", ticketDAG)
	p.dagu.WriteFile("worker_tool.yaml", fmt.Sprintf(workerToolDAG, p.dagu.ProjectPath(".")))
	startWorker(t, p)

	const runID = "spec091-worker-tool-by-name"
	p.dagu.RunWithEnv(p.env, "enqueue", "--run-id="+runID, "worker_tool.yaml").ExpectExitCode(0)
	p.dagu.WaitForStatus(p.env, runID, "worker_tool.yaml", "Failed")

	node := p.node("worker_tool", "review")
	require.Contains(t, node.Error, `with.dags[0]: tool DAG "ticket": this worker got it by name from the coordinator`)
	require.Contains(t, node.Error, "on a worker, put a tool DAG of agent.run in the file of its step")
	require.NotContains(t, node.Error, "which the agent would set")
	require.Zero(t, p.attempts(), "the CLI did not start")
}

// An agent.run step of claude runs on a worker that has no key: the CLI
// talks to the relay of its attempt, the provider gets the key from the
// coordinator, the text of the result is the stdout of the step with the key
// masked, the coordinator keeps the stream file of the step next to its
// stdout log, and no file of the worker or of the coordinator holds the key
// (Spec 091 §agent.run on a worker).
func TestWorkerAgentRun(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env := modelHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	_, workerHome := startDistributed(t, dagu, env, installClaude(t))
	dagu.WriteFile("agent_worker.yaml", fmt.Sprintf(agentRunDAG, dagu.ProjectPath(".")))

	const runID = "spec091-worker-agent-run"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "agent_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "agent_worker.yaml", "Succeeded")

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	dagu.ExpectFileContains("answer.txt", `"text":"done `+strings.Repeat("*", len(modelKey))+`"`)

	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	var streams []string
	eachFile(t, coordinatorHome, func(path, text string) {
		if strings.HasSuffix(path, ".stream.jsonl") {
			streams = append(streams, text)
		}
	})
	require.Len(t, streams, 1, "the coordinator keeps the stream file of the step")
	require.Contains(t, streams[0], `"type":"result"`)
	expectNotInDirs(t, modelKey, workerHome, coordinatorHome, dagu.ProjectPath("."))
}

// When a task returns and the worker cannot remove the work directory of
// its run, the worker logs it (Spec 091 §agent.run on a worker). The step
// leaves a folder in the work directory whose files its user cannot remove.
func TestWorkDirCleanupFailure(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("the test needs a folder whose files its user cannot remove: a user other than user ID 0, not on Windows")
	}
	// The worker makes the work directory in its temp folder. The cleanup
	// lets the test remove it again.
	tmp := t.TempDir()
	t.Cleanup(func() { allowRemoval(tmp) })
	// Each command of the runner gets a new home without one of its own.
	env := []string{"DAGU_HOME=" + t.TempDir()}
	dagu := harness.NewRunner(t)
	worker, _ := startDistributed(t, dagu, env, "TMPDIR="+tmp)
	dagu.WriteFile("locked.yaml", `worker_selector:
  spec091: "true"
steps:
  - name: lock
    run: mkdir -p locked/sub && touch locked/sub/file && chmod 0500 locked/sub
`)

	dagu.RunWithEnv(env, "enqueue", "--run-id=spec091-locked", "locked.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, "spec091-locked", "locked.yaml", "Succeeded")
	require.Eventually(t, func() bool {
		return strings.Contains(worker.Output(), "Failed to remove temp work dir")
	}, harness.WaitTimeout(t), 50*time.Millisecond, "the worker logs the failed removal")
}

// startWorker starts the services of p with a coordinator, and a worker with
// the label spec091=true, the PATH of p, and a Dagu home of its own, whose
// DAGs directory is empty.
func startWorker(t *testing.T, p *project) {
	t.Helper()
	path := slices.IndexFunc(p.env, func(entry string) bool { return strings.HasPrefix(entry, "PATH=") })
	require.GreaterOrEqual(t, path, 0)
	startDistributed(t, p.dagu, p.env, p.env[path])
}

// startDistributed starts the services with a coordinator in the home of
// env, and a worker with the label spec091=true and workerEnv in a Dagu home
// of its own, whose DAGs directory is empty. It returns the worker and its
// home.
func startDistributed(t *testing.T, dagu *harness.Runner, env []string, workerEnv ...string) (*harness.Process, string) {
	t.Helper()
	coordinatorPort := harness.FreePort(t)
	services := dagu.StartWithEnv(append(env, "DAGU_PEER_TOKEN="+peerToken),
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

	home := t.TempDir()
	worker := dagu.StartWithEnv(append([]string{
		"DAGU_HOME=" + home, "DAGU_PEER_TOKEN=" + peerToken, "DAGU_EXPERIMENTAL_CONNECTIONS=true",
	}, workerEnv...),
		"worker",
		"--worker.id=spec091-worker",
		"--worker.health-port=0",
		"--worker.labels=spec091=true",
		fmt.Sprintf("--worker.coordinators=127.0.0.1:%d", coordinatorPort),
	)
	t.Cleanup(worker.Stop)
	logOnFailure(t, "worker", worker)
	return worker, home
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

// modelHome stores the model connection anthropic-main in the default
// namespace of a new home, connected with modelKey and served at baseURL, and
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
		Namespace: namespacepkg.DefaultName, Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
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

// workerClaude is the fake claude of TestWorkerAgentRun, which calls the
// model API through the relay of its attempt.
var workerClaude = fakeCLI("worker-claude", "worker_claude.go")

// installClaude puts workerClaude in a new folder, and returns the PATH that
// puts that folder first.
func installClaude(t *testing.T) string {
	t.Helper()
	data, err := workerClaude()
	require.NoError(t, err)
	name := "claude"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, name), data, 0o755)) //nolint:gosec // the fake CLI runs
	return "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")
}

// allowRemoval lets the owner remove each folder under dir again.
func allowRemoval(dir string) {
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
}

// outboundIP returns an IPv4 address of this host that is not a loopback
// address. The coordinator refuses a base URL that is local to its host for
// a run on a worker. The test is skipped on a host without one.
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

// logOnFailure logs the output of a process once a failed test ends.
func logOnFailure(t *testing.T, name string, process *harness.Process) {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			process.Stop()
			t.Logf("%s output:\n%s", name, process.FailureOutput())
		}
	})
}

// waitForListener waits until a process accepts TCP connections at address.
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
