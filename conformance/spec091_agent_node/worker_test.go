// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// peerToken is the peer token of the coordinator and the worker, which have
// Dagu homes of their own.
const peerToken = "spec091-peer-token"

// workerToolDAG is an agent.run step that runs on the worker of startWorker,
// in the directory %s, with the DAG tool ticket, which only the DAGs
// directory of the coordinator holds. The entry leaves the input TICKET to
// the agent, which a check of a tool DAG would also refuse.
const workerToolDAG = `working_dir: %q
labels: [workspace=ops]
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
// §Status, Spec 092 §The contract).
func TestWorkerToolDAGByName(t *testing.T) {
	t.Parallel()
	p := newProjectOn(t, outboundIP(t).String())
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

// startWorker starts the services of p with a coordinator, and a worker with
// the label spec091=true, the PATH of p, and a Dagu home of its own, whose
// DAGs directory is empty.
func startWorker(t *testing.T, p *project) {
	t.Helper()
	coordinatorPort := harness.FreePort(t)
	services := p.dagu.StartWithEnv(append(p.env, "DAGU_PEER_TOKEN="+peerToken),
		"start-all",
		"--host=127.0.0.1",
		// The test uses no HTTP endpoint. Port 0 lets the system choose one,
		// which a port from FreePort cannot share with the coordinator's.
		"--port=0",
		"--dags="+p.dagu.ProjectPath("."),
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", coordinatorPort),
	)
	t.Cleanup(services.Stop)
	logOnFailure(t, "services", services)
	waitForListener(t, services, fmt.Sprintf("127.0.0.1:%d", coordinatorPort))

	path := slices.IndexFunc(p.env, func(entry string) bool { return strings.HasPrefix(entry, "PATH=") })
	require.GreaterOrEqual(t, path, 0)
	worker := p.dagu.StartWithEnv([]string{
		"DAGU_HOME=" + t.TempDir(), "DAGU_PEER_TOKEN=" + peerToken, "DAGU_EXPERIMENTAL_CONNECTIONS=true", p.env[path],
	},
		"worker",
		"--worker.id=spec091-worker",
		"--worker.health-port=0",
		"--worker.labels=spec091=true",
		fmt.Sprintf("--worker.coordinators=127.0.0.1:%d", coordinatorPort),
	)
	t.Cleanup(worker.Stop)
	logOnFailure(t, "worker", worker)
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
