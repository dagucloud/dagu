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
	"regexp"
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

// stopDAG is a DAG whose step runs on the worker of TestSandboxOnWorker, in
// a sandbox of its run, until a stop ends it.
const stopDAG = `worker_selector:
  spec117: "true"
sandbox: { image: ` + alpine + ` }
steps:
  - id: wait
    run: echo started; sleep 600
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

// A DAG run of a namespace other than the default one runs its sandboxed
// steps on a worker that shares no files with the server, in the named
// sandbox of the namespace's ID on the worker's host. A later run uses the
// same sandbox, and a run of the default namespace a sandbox of the same name
// of its own. A CLI without a sign-in names the command that signs it in,
// with the ID of the namespace, and the worker on whose host it runs, where
// the command takes that ID, and the step then gets the sign-in of that
// namespace. The error of a sandbox made from another image names the
// worker too, and the command that deletes the sandbox with the same ID. A
// stop from the server ends the run and its sandbox on the worker's host.
// The commands on the worker's host reach the sandbox by the name of the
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
	work := t.TempDir()
	stubs := filepath.Join(work, "stubs")
	require.NoError(t, os.MkdirAll(stubs, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(stubs, "claude"), []byte(claudeSignInStub), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(namespaces, "team", "sign-in.yaml"), fmt.Appendf(nil, signInDAG, work, stubs), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(namespaces, "team", "other-image.yaml"), []byte(otherImageDAG), 0o600))
	workerEnv, workerHome := startSandboxWorker(t, server)

	look := filepath.Join(t.TempDir(), "look.yaml")
	require.NoError(t, os.WriteFile(look, fmt.Appendf(nil, workerDAG, "cat /opt/tool 2>/dev/null || echo none"), 0o600))
	// latest returns the one step of the latest run of a DAG, without the
	// log of its stderr, or false before the run of the DAG has its step.
	latest := func(dag ...string) (step, bool) {
		t.Helper()
		status := server.dagu.RunWithEnv(server.env, append([]string{"status", "--format", "json"}, dag...)...)
		if status.ExitCode() != 0 {
			return step{}, false
		}
		var run struct {
			Steps []struct{ Status, Error, Stdout string }
		}
		require.NoError(t, json.Unmarshal([]byte(status.Stdout()), &run))
		if len(run.Steps) != 1 {
			return step{}, false
		}
		return step{Status: run.Steps[0].Status, Error: run.Steps[0].Error, Stdout: readLog(t, run.Steps[0].Stdout)}, true
	}
	// run runs a DAG to its end, expects code as its exit code, and returns
	// its one step.
	run := func(code int, dag ...string) step {
		t.Helper()
		result := server.dagu.RunWithEnv(server.env, append([]string{"start"}, dag...)...)
		require.Equal(t, code, result.ExitCode(), "stdout:\n%s\nstderr:\n%s", result.Stdout(), result.Stderr())
		last, ok := latest(dag...)
		require.True(t, ok, "the run of the DAG has no step")
		return last
	}
	run(0, "--namespace", "team", "install")
	require.Equal(t, step{Status: "succeeded", Stdout: "tool-v1\n"}, run(0, "--namespace", "team", "use"))
	require.Equal(t, step{Status: "succeeded", Stdout: "none\n"}, run(0, look))
	signedOut := run(1, "--namespace", "team", "sign-in")
	require.Equal(t, "failed", signedOut.Status)
	command := regexp.MustCompile(`sign it in with "dagu sandbox sign-in --namespace ([0-9a-f-]{36}) claude" on the host of the worker spec117-worker`).
		FindStringSubmatch(signedOut.Error)
	require.NotNil(t, command, signedOut.Error)
	signIns := server.dagu.RunWithEnv(workerEnv, "sandbox", "sign-in", "--namespace", command[1])
	signIns.ExpectExitCode(0)
	signIns.ExpectStdout("CLI     SIGNED IN\nclaude  no\ncodex   no\n")
	signIn(t, filepath.Join(workerHome, "data"), command[1], "claude", ".credentials.json")
	signedIn := run(0, "--namespace", "team", "sign-in")
	require.Contains(t, signedIn.Stdout, "claude of the namespace\n", signedIn.Error)
	otherImage := run(1, "--namespace", "team", "other-image")
	require.Equal(t, "failed", otherImage.Status)
	require.Contains(t, otherImage.Error, "on the host of the worker spec117-worker: the sandbox tools was made from the image "+alpine)
	require.Contains(t, otherImage.Error, fmt.Sprintf(`"dagu sandbox rm --namespace %s tools" deletes it`, command[1]))

	stop := filepath.Join(t.TempDir(), "stop.yaml")
	require.NoError(t, os.WriteFile(stop, []byte(stopDAG), 0o600))
	const stopRunID = "stop-on-worker"
	stopped := server.dagu.StartWithEnv(server.env, "start", "--run-id", stopRunID, stop)
	awaitText(t, func() string {
		last, _ := latest(stop)
		return last.Stdout
	}, "started\n", stopped.Done())
	runSandboxes := filepath.Join(workerHome, "data", "sandboxes", "runs")
	running, err := os.ReadDir(runSandboxes)
	require.NoError(t, err)
	require.Len(t, running, 1, "the sandbox of the run is on the worker's host")
	server.dagu.RunWithEnv(server.env, "stop", "--run-id", stopRunID, stop).ExpectExitCode(0)
	select {
	case <-stopped.Done():
	case <-time.After(sandboxCommandTimeout):
		t.Fatal("the run did not end after the stop")
	}
	aborted, _ := latest(stop)
	require.Equal(t, "aborted", aborted.Status)
	require.Eventually(t, func() bool {
		left, err := os.ReadDir(runSandboxes)
		return err == nil && len(left) == 0
	}, ownerWait, 100*time.Millisecond, "the sandbox of the stopped run is gone from the worker's host")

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

// startSandboxWorker starts a coordinator in the home of server, and a
// worker with the label spec117=true and a home of its own, and returns the
// environment and the home of the worker.
func startSandboxWorker(t *testing.T, server sandboxHost) (env []string, home string) {
	t.Helper()
	const peerToken = "spec117-peer-token"
	port := harness.FreePort(t)
	coordinatorEnv := append(slices.Clone(server.env), "DAGU_PEER_TOKEN="+peerToken)
	coordinator := server.dagu.StartWithEnv(coordinatorEnv,
		"coordinator",
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", port),
		"--coordinator.health-port=0",
	)
	t.Cleanup(coordinator.Stop)
	waitForService(t, coordinator, fmt.Sprintf("127.0.0.1:%d", port))

	home = filepath.Join(t.TempDir(), "dagu")
	// Registered before the worker, so that it runs after the worker stops.
	t.Cleanup(func() { stopOwners(t, home) })
	env = []string{"DAGU_HOME=" + home, "DAGU_EXPERIMENTAL_NAMESPACES=true", "DAGU_PEER_TOKEN=" + peerToken}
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
	return env, home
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
