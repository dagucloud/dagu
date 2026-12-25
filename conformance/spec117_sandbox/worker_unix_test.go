// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// workerDAG is a DAG of the namespace team whose step runs on the worker of
// TestSandboxOnWorker, in the named sandbox tools, the command %q.
const workerDAG = `worker_selector:
  spec117: "true"
sandbox: { name: tools, image: ` + alpine + ` }
steps:
  - id: use
    run: %q
`

// A DAG run of a namespace other than the default one runs its sandboxed
// steps on a worker that shares no files with the server, in the named
// sandbox of the namespace's ID on the worker's host, also with
// experimental_sandbox off on the coordinator. A later run uses the same
// sandbox. The commands on the worker's host reach it by the name of the
// namespace, which the worker's registry does not hold (Spec 117,
// "Workers").
func TestSandboxOnWorker(t *testing.T) {
	t.Parallel()

	namespaces := t.TempDir()
	server := newSandboxHost(t, "DAGU_EXPERIMENTAL_NAMESPACES=true", "DAGU_NAMESPACES_DIR="+namespaces)
	server.dagu.RunWithEnv(server.env, "namespace", "create", "team").ExpectExitCode(0)
	require.NoError(t, os.MkdirAll(filepath.Join(namespaces, "team"), 0o750))
	for name, command := range map[string]string{"install": "mkdir -p /opt && echo tool-v1 > /opt/tool", "use": "cat /opt/tool"} {
		require.NoError(t, os.WriteFile(filepath.Join(namespaces, "team", name+".yaml"), fmt.Appendf(nil, workerDAG, command), 0o600))
	}
	workerEnv := startSandboxWorker(t, server)

	for _, name := range []string{"install", "use"} {
		result := server.dagu.RunWithEnv(server.env, "start", "--namespace", "team", name)
		require.Equal(t, 0, result.ExitCode(), "stdout:\n%s\nstderr:\n%s", result.Stdout(), result.Stderr())
	}
	status := server.dagu.RunWithEnv(server.env, "status", "--namespace", "team", "--format", "json", "use")
	status.ExpectExitCode(0)
	var run struct {
		Steps []struct{ Status, Stdout string }
	}
	require.NoError(t, json.Unmarshal([]byte(status.Stdout()), &run))
	require.Len(t, run.Steps, 1)
	require.Equal(t, "succeeded", run.Steps[0].Status)
	require.Equal(t, "tool-v1\n", readLog(t, run.Steps[0].Stdout))

	ls := server.dagu.RunWithEnv(workerEnv, "sandbox", "ls", "--json")
	ls.ExpectExitCode(0)
	var sandboxes []struct{ Namespace, DeletedNamespaceID, Name string }
	require.NoError(t, json.Unmarshal([]byte(ls.Stdout()), &sandboxes))
	require.Equal(t, []struct{ Namespace, DeletedNamespaceID, Name string }{{"team", "", "tools"}}, sandboxes)
	shell := server.dagu.RunWithEnv(workerEnv, "sandbox", "shell", "--namespace", "team", "tools", "--", "cat", "/opt/tool")
	shell.ExpectExitCode(0)
	shell.ExpectStdout("tool-v1\n")
	server.dagu.RunWithEnv(server.env, "sandbox", "ls", "--json").ExpectStdout("[]\n")
}

// startSandboxWorker starts a coordinator in the home of server, with
// experimental_sandbox off, and a worker with the label spec117=true and a
// home of its own, and returns the environment of the worker.
func startSandboxWorker(t *testing.T, server sandboxHost) []string {
	t.Helper()
	const peerToken = "spec117-peer-token"
	port := harness.FreePort(t)
	coordinatorEnv := append(slices.DeleteFunc(slices.Clone(server.env), func(entry string) bool { return entry == switchOn }),
		"DAGU_PEER_TOKEN="+peerToken)
	coordinator := server.dagu.StartWithEnv(coordinatorEnv,
		"coordinator",
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", port),
		"--coordinator.health-port=0",
	)
	t.Cleanup(coordinator.Stop)
	waitForService(t, coordinator, fmt.Sprintf("127.0.0.1:%d", port))

	home := filepath.Join(t.TempDir(), "dagu")
	// Registered before the worker, so that it runs after the worker stops.
	t.Cleanup(func() { stopOwners(t, home) })
	env := []string{switchOn, "DAGU_HOME=" + home, "DAGU_EXPERIMENTAL_NAMESPACES=true", "DAGU_PEER_TOKEN=" + peerToken}
	worker := server.dagu.StartWithEnv(env,
		"worker",
		"--worker.id=spec117-worker",
		"--worker.health-port=0",
		"--worker.labels=spec117=true",
		fmt.Sprintf("--worker.coordinators=127.0.0.1:%d", port),
	)
	t.Cleanup(worker.Stop)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("coordinator output:\n%s\nworker output:\n%s", coordinator.FailureOutput(), worker.FailureOutput())
		}
	})
	return env
}

// waitForService waits until process accepts TCP connections at address.
func waitForService(t *testing.T, process *harness.Process, address string) {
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
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("service did not listen on %s", address)
}
