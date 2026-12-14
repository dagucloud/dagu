// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec092_agent_workers_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// The tests named TestRoot switch to restricted users. They run in the CI
// step "Test agent workers as root", as user ID 0 with no-new-privileges.

// sandboxDAG is an agent.run step of claude with sandbox: true and the
// prompt %q, which runs on a worker with the label spec092=true.
const sandboxDAG = `labels: [workspace=ops]
worker_selector:
  spec092: "true"
steps:
  - name: code
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: %q
      sandbox: true
`

// reviewPrompt is a prompt that asks the fake claude for nothing more than
// its answer.
const reviewPrompt = "Review the change."

// noSandboxError is the error of a dispatch that no worker with a sandbox
// can take (Spec 092, "No worker with a sandbox").
const noSandboxError = "no worker has a sandbox: set the block sandbox in the configuration of a worker that runs in a container"

// While the only matching worker has no sandbox, a queued run that needs one
// stays queued, with Runnable and WorkerReady false for the reason
// NoMatchingWorker and a message that names the sandbox. With
// coordinator.worker_wait_timeout 0, a direct dispatch fails at once with
// the error of the spec (Spec 092, "No worker with a sandbox").
func TestNoSandboxWorker(t *testing.T) {
	t.Parallel()
	// No run reaches a step, so the base URL is never dialed.
	env := append(modelHome(t, "http://192.0.2.1"),
		"DAGU_PEER_TOKEN="+peerToken, "DAGU_COORDINATOR_WORKER_WAIT_TIMEOUT=0s")
	dagu := harness.NewRunner(t)
	port := harness.FreePort(t)
	startWorker(t, dagu, startServices(t, dagu, env, port), "spec092-worker", t.TempDir())
	writeSandboxDAG(dagu, "sandbox_agent", reviewPrompt)

	enqueue(dagu, env, "spec092-queued", "sandbox_agent.yaml")
	waitForSandboxWait(t, port, "sandbox_agent", "spec092-queued")

	start := dagu.RunWithEnv(env, "start", "--run-id=spec092-direct", "sandbox_agent.yaml")
	start.ExpectNonZeroExitCode()
	start.ExpectStderrContains(noSandboxError)
}

// A worker whose sandbox fails the check at start (Spec 092, "Start"):
// dagu worker --check prints the range and the failed check, and exits with
// code 1 though its coordinator passed, and dagu worker stops with exit code
// 1 and names the failed check.
func TestWorkerSandboxCheck(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("the test needs a user that cannot switch to a restricted user, not user ID 0")
	}
	const failed = `sandbox.mode is "user", but a sandboxed agent step cannot run as the restricted user: `
	// The worker shares the home of its coordinator, so that it takes the
	// coordinator's CA and peer token from there.
	env := []string{"DAGU_HOME=" + sandboxHome(t, 64601, 2)}
	dagu := harness.NewRunner(t)
	port := harness.FreePort(t)
	coordinator := dagu.StartWithEnv(env,
		"coordinator",
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", port),
		"--coordinator.health-port=0",
	)
	t.Cleanup(coordinator.Stop)
	logOnFailure(t, "coordinator", coordinator)
	address := fmt.Sprintf("127.0.0.1:%d", port)
	waitForListener(t, coordinator, address)

	check := dagu.RunWithEnv(env, "worker", "--check", "--worker.coordinators="+address)
	check.ExpectExitCode(1)
	assert.Contains(t, check.Stdout(), "Sandbox: user, check failed for the restricted user IDs 64601-64602 (sandbox.uid 64601, sandbox.size 2) ("+failed)
	assert.Contains(t, check.Stdout(), "Every coordinator passed the check")
	check.ExpectStderrContains(failed)

	start := dagu.RunWithEnv(env, "worker", "--worker.health-port=0", "--worker.coordinators="+address)
	start.ExpectExitCode(1)
	start.ExpectStderrContains(failed)
}

// When a task returns and the worker cannot remove the work directory of
// its run, the worker logs it (Spec 092, "Status"). The step leaves a folder
// in the work directory whose files its user cannot remove.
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
	worker := startWorker(t, dagu, startServices(t, dagu, env, 0), "spec092-worker", t.TempDir(), "TMPDIR="+tmp)
	dagu.WriteFile("locked.yaml", `worker_selector:
  spec092: "true"
steps:
  - name: lock
    run: mkdir -p locked/sub && touch locked/sub/file && chmod 0500 locked/sub
`)

	enqueue(dagu, env, "spec092-locked", "locked.yaml")
	dagu.WaitForStatus(env, "spec092-locked", "locked.yaml", "Succeeded")
	require.Eventually(t, func() bool {
		return strings.Contains(worker.Output(), "Failed to remove temp work dir")
	}, harness.WaitTimeout(t), 50*time.Millisecond, "the worker logs the failed removal")
}

// A run that needs a sandbox waits while only a worker without one matches
// it, and goes to a worker with a sandbox once one polls, where its agent
// step runs as its restricted user (Spec 092, "Match").
func TestRootPlacement(t *testing.T) {
	t.Parallel()
	requireIsolation(t)
	const first = 64501
	fake := &provider{}
	env := modelHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	path := installClaude(t)
	port := harness.FreePort(t)
	coordinator := startServices(t, dagu, env, port)
	startWorker(t, dagu, coordinator, "spec092-plain", t.TempDir())
	writeSandboxDAG(dagu, "sandbox_agent", reviewPrompt)

	const runID = "spec092-placement"
	enqueue(dagu, env, runID, "sandbox_agent.yaml")
	waitForSandboxWait(t, port, "sandbox_agent", runID)
	startWorker(t, dagu, coordinator, "spec092-sandbox", sandboxHome(t, first, 1), path...)
	dagu.WaitForStatus(env, runID, "sandbox_agent.yaml", "Succeeded")

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	require.Equal(t, map[string]int{reviewPrompt: first}, cliUsers(t, env))
}

// Two runs with sandboxed agent steps on one worker run at the same time,
// each as its own restricted user: the CLI of each waits until the other
// marked its user (Spec 092, "Status").
func TestRootTwoRunsAtOnce(t *testing.T) {
	t.Parallel()
	requireIsolation(t)
	const first = 64511
	fake := &provider{}
	env := modelHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	path := installClaude(t)
	meet := openDir(t, os.ModeSticky|0o777)
	startWorker(t, dagu, startServices(t, dagu, env, 0), "spec092-sandbox", sandboxHome(t, first, 2), path...)
	// A CLI that waits for its peer ends before the worker stops.
	t.Cleanup(func() { release(meet) })

	// The runs of one DAG would take turns in its queue.
	names := []string{"meet_a", "meet_b"}
	for _, name := range names {
		writeSandboxDAG(dagu, name, "meet "+meet+" "+name)
		enqueue(dagu, env, "spec092-"+name, name+".yaml")
	}
	for _, name := range names {
		dagu.WaitForStatus(env, "spec092-"+name, name+".yaml", "Succeeded")
	}

	marks, err := os.ReadDir(meet)
	require.NoError(t, err)
	var users []string
	for _, mark := range marks {
		users = append(users, mark.Name())
	}
	assert.ElementsMatch(t, []string{strconv.Itoa(first), strconv.Itoa(first + 1)}, users)
}

// Isolation is lost for the restricted user of a step that leaves a tree in
// the work directory deeper than Dagu walks. Its step fails and its run
// stops as aborted, while another run that is active at the time goes on.
// The user stays out of use: the worker keeps polling, and its next
// sandboxed agent step runs as a user other than the lost one (Spec 092,
// "When isolation is lost").
func TestRootIsolationLost(t *testing.T) {
	t.Parallel()
	requireIsolation(t)
	const first = 64521
	fake := &provider{}
	env := modelHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	path := installClaude(t)
	held := openDir(t, os.ModeSticky|0o777)
	port := harness.FreePort(t)
	startWorker(t, dagu, startServices(t, dagu, env, port), "spec092-sandbox", sandboxHome(t, first, 3), path...)
	// The held CLI ends before the worker stops.
	t.Cleanup(func() { release(held) })
	writeSandboxDAG(dagu, "held", "hold "+held)
	writeSandboxDAG(dagu, "lost", "deep")
	writeSandboxDAG(dagu, "after", reviewPrompt)

	enqueue(dagu, env, "spec092-held", "held.yaml")
	require.Eventually(t, func() bool {
		marks, err := os.ReadDir(held)
		return err == nil && len(marks) == 1
	}, harness.WaitTimeout(t), 50*time.Millisecond, "the held CLI marks its user")
	enqueue(dagu, env, "spec092-lost", "lost.yaml")
	dagu.WaitForStatus(env, "spec092-lost", "lost.yaml", "Aborted")
	enqueue(dagu, env, "spec092-after", "after.yaml")
	dagu.WaitForStatus(env, "spec092-after", "after.yaml", "Succeeded")
	release(held)
	dagu.WaitForStatus(env, "spec092-held", "held.yaml", "Succeeded")

	lost, err := runDetails(port, "lost", "spec092-lost")
	require.NoError(t, err)
	require.Len(t, lost.Nodes, 1)
	step := lost.Nodes[0]
	require.Equal(t, "code", step.Step.Name)
	require.Equal(t, api.NodeStatusLabelFailed, step.StatusLabel)
	require.NotNil(t, step.Error)
	require.Contains(t, *step.Error, "the tree is deeper than 256 folders")

	// Three distinct users of the range: the step after the loss runs as
	// neither the lost user nor the held one.
	users := cliUsers(t, env)
	require.Len(t, users, 3)
	require.ElementsMatch(t, []int{first, first + 1, first + 2},
		[]int{users["hold "+held], users["deep"], users[reviewPrompt]})
}

// writeSandboxDAG writes sandboxDAG with prompt to the file <name>.yaml.
func writeSandboxDAG(dagu *harness.Runner, name, prompt string) {
	dagu.WriteFile(name+".yaml", fmt.Sprintf(sandboxDAG, prompt))
}

// enqueue enqueues a run of file with the run ID runID.
func enqueue(dagu *harness.Runner, env []string, runID, file string) {
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, file).ExpectExitCode(0)
}

// sandboxHome returns a new Dagu home whose configuration gives the sandbox
// of size restricted users from the user ID uid.
func sandboxHome(t *testing.T, uid, size int) string {
	t.Helper()
	home := t.TempDir()
	config := fmt.Sprintf("sandbox:\n  mode: user\n  uid: %d\n  size: %d\n", uid, size)
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.yaml"), []byte(config), 0o600))
	return home
}

// waitForSandboxWait waits until the server on port reports the run runID
// of dag as queued, with Runnable and WorkerReady false for the reason
// NoMatchingWorker and a message that names the sandbox.
func waitForSandboxWait(t *testing.T, port int, dag, runID string) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		run, err := runDetails(port, dag, runID)
		if !assert.NoError(c, err) {
			return
		}
		assert.Equal(c, api.StatusLabelQueued, run.StatusLabel)
		if !assert.NotNil(c, run.Conditions) {
			return
		}
		for _, kind := range []string{"Runnable", "WorkerReady"} {
			i := slices.IndexFunc(*run.Conditions, func(condition api.DAGRunCondition) bool { return condition.Type == kind })
			if !assert.GreaterOrEqual(c, i, 0, "condition %s", kind) {
				continue
			}
			condition := (*run.Conditions)[i]
			assert.Equal(c, api.DAGRunConditionStatusFalse, condition.Status, kind)
			assert.Equal(c, "NoMatchingWorker", condition.Reason, kind)
			assert.Contains(c, condition.Message, "sandbox", kind)
		}
	}, harness.WaitTimeout(t), 100*time.Millisecond)
}

// runDetails returns the details of the run runID of dag that the server on
// port reports.
func runDetails(port int, dag, runID string) (api.DAGRunDetails, error) {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/dag-runs/%s/%s", port, dag, runID))
	if err != nil {
		return api.DAGRunDetails{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return api.DAGRunDetails{}, fmt.Errorf("GET run %s of %s: %s", runID, dag, resp.Status)
	}
	var details api.GetDAGRunDetails200JSONResponse
	err = json.NewDecoder(resp.Body).Decode(&details)
	return details.DagRunDetails, err
}

// release ends the wait of a fake claude on dir: a CLI that holds sees the
// file release, and one that meets sees a second entry.
func release(dir string) {
	_ = os.WriteFile(filepath.Join(dir, "release"), nil, 0o600)
}

// ranAs matches the line of the fake claude that names its user and prompt.
var ranAs = regexp.MustCompile(`fake claude ran as user (\d+) for ("(?:[^"\\]|\\.)*")`)

// cliUsers returns, by prompt, the user that the fake claude ran as, from
// the step logs that the coordinator in env's home keeps.
func cliUsers(t *testing.T, env []string) map[string]int {
	t.Helper()
	users := map[string]int{}
	eachFile(t, strings.TrimPrefix(env[0], "DAGU_HOME="), func(_, text string) {
		for _, match := range ranAs.FindAllStringSubmatch(text, -1) {
			uid, err := strconv.Atoi(match[1])
			require.NoError(t, err)
			prompt, err := strconv.Unquote(match[2])
			require.NoError(t, err)
			users[prompt] = uid
		}
	})
	return users
}

// requireIsolation skips a test that switches to a restricted user on a host
// where Dagu cannot: it needs Linux, user ID 0 and the flag
// no-new-privileges (Spec 103, "Prerequisites"). With
// DAGU_TEST_REQUIRE_ISOLATION=1, as in CI, it fails the test instead.
func requireIsolation(t *testing.T) {
	t.Helper()
	var reason string
	switch {
	case runtime.GOOS != "linux":
		reason = "the test switches to a restricted user, which needs Linux"
	case os.Geteuid() != 0:
		reason = "the test switches to a restricted user, which needs user ID 0"
	case !noNewPrivs():
		reason = "the test switches to a restricted user, which needs the flag no-new-privileges"
	default:
		return
	}
	if os.Getenv("DAGU_TEST_REQUIRE_ISOLATION") == "1" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

// noNewPrivs reports whether the process has the flag no-new-privileges.
func noNewPrivs() bool {
	status, err := os.ReadFile("/proc/self/status")
	return err == nil && regexp.MustCompile(`(?m)^NoNewPrivs:\s*1$`).Match(status)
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
