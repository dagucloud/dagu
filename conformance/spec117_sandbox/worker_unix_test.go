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

// workerDAG is a DAG whose step runs on the worker of TestSandboxOnWorker,
// in the named sandbox tools, the command %q.
const workerDAG = `worker_selector:
  spec117: "true"
sandbox: { name: tools, image: ` + alpine + ` }
steps:
  - id: use
    run: %q
`

// otherImageDAG is a DAG whose step runs on the worker of
// TestSandboxOnWorker in the named sandbox tools, which was made from
// another image.
const otherImageDAG = `worker_selector:
  spec117: "true"
sandbox: { name: tools, image: mirror.gcr.io/library/alpine:3.21 }
steps:
  - id: use
    run: "true"
`

// signInDAG is a DAG whose harness.run step runs on the worker of
// TestSandboxOnWorker, in the named sandbox tools and the working directory
// %q, the CLI of claude in the folder %q.
const signInDAG = `worker_selector:
  spec117: "true"
sandbox: { name: tools, image: ` + alpine + ` }
working_dir: %q
env:
  - PATH: %s:/usr/local/bin:/usr/bin:/bin
steps:
  - id: agent
    action: harness.run
    with: { provider: claude, prompt: Fix the tests. }
`

// signedOutClaude is a CLI of claude without a sign-in.
const signedOutClaude = `#!/bin/sh
echo "Not logged in · Please run /login"
exit 1
`

// A DAG run of a namespace other than the default one runs its sandboxed
// steps on a worker that shares no files with the server, in the named
// sandbox of the namespace's ID on the worker's host, also with
// experimental_sandbox off on the coordinator. A later run uses the same
// sandbox, and a run of the default namespace a sandbox of the same name
// of its own. A CLI without a sign-in names the shell that signs it in and
// the worker on whose host it runs, and so does the error of a sandbox made
// from another image. The commands on the worker's host reach the sandbox by
// the name of the namespace, which the worker's registry does not hold (Spec
// 117, "Workers").
func TestSandboxOnWorker(t *testing.T) {
	t.Parallel()

	namespaces := t.TempDir()
	server := newSandboxHost(t, "DAGU_EXPERIMENTAL_NAMESPACES=true", "DAGU_NAMESPACES_DIR="+namespaces)
	server.dagu.RunWithEnv(server.env, "namespace", "create", "team").ExpectExitCode(0)
	require.NoError(t, os.MkdirAll(filepath.Join(namespaces, "team"), 0o750))
	for name, command := range map[string]string{"install": "mkdir -p /opt && echo tool-v1 > /opt/tool", "use": "cat /opt/tool"} {
		require.NoError(t, os.WriteFile(filepath.Join(namespaces, "team", name+".yaml"), fmt.Appendf(nil, workerDAG, command), 0o600))
	}
	work := t.TempDir()
	stubs := filepath.Join(work, "stubs")
	require.NoError(t, os.MkdirAll(stubs, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(stubs, "claude"), []byte(signedOutClaude), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(namespaces, "team", "sign-in.yaml"), fmt.Appendf(nil, signInDAG, work, stubs), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(namespaces, "team", "other-image.yaml"), []byte(otherImageDAG), 0o600))
	workerEnv := startSandboxWorker(t, server)

	look := filepath.Join(t.TempDir(), "look.yaml")
	require.NoError(t, os.WriteFile(look, fmt.Appendf(nil, workerDAG, "cat /opt/tool 2>/dev/null || echo none"), 0o600))
	// run runs a DAG to its end, expects code as its exit code, and returns
	// its one step, without the log of its stderr.
	run := func(code int, dag ...string) step {
		t.Helper()
		result := server.dagu.RunWithEnv(server.env, append([]string{"start"}, dag...)...)
		require.Equal(t, code, result.ExitCode(), "stdout:\n%s\nstderr:\n%s", result.Stdout(), result.Stderr())
		status := server.dagu.RunWithEnv(server.env, append([]string{"status", "--format", "json"}, dag...)...)
		status.ExpectExitCode(0)
		var run struct {
			Steps []struct{ Status, Error, Stdout string }
		}
		require.NoError(t, json.Unmarshal([]byte(status.Stdout()), &run))
		require.Len(t, run.Steps, 1)
		return step{Status: run.Steps[0].Status, Error: run.Steps[0].Error, Stdout: readLog(t, run.Steps[0].Stdout)}
	}
	run(0, "--namespace", "team", "install")
	require.Equal(t, step{Status: "succeeded", Stdout: "tool-v1\n"}, run(0, "--namespace", "team", "use"))
	require.Equal(t, step{Status: "succeeded", Stdout: "none\n"}, run(0, look))
	signIn := run(1, "--namespace", "team", "sign-in")
	require.Equal(t, "failed", signIn.Status)
	require.Contains(t, signIn.Error, `sign it in with "dagu sandbox shell --namespace team tools -- claude" on the host of the worker spec117-worker`)
	otherImage := run(1, "--namespace", "team", "other-image")
	require.Equal(t, "failed", otherImage.Status)
	require.Contains(t, otherImage.Error, "on the host of the worker spec117-worker: the sandbox tools was made from the image "+alpine)
	require.Contains(t, otherImage.Error, `"dagu sandbox rm --namespace team tools" deletes it`)

	ls := server.dagu.RunWithEnv(workerEnv, "sandbox", "ls", "--json")
	ls.ExpectExitCode(0)
	var sandboxes []struct{ Namespace, DeletedNamespaceID, Name string }
	require.NoError(t, json.Unmarshal([]byte(ls.Stdout()), &sandboxes))
	require.Equal(t, []struct{ Namespace, DeletedNamespaceID, Name string }{{"default", "", "tools"}, {"team", "", "tools"}}, sandboxes)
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
