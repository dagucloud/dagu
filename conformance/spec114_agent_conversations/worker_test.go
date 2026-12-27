// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec114_agent_conversations_test

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// A chat step of a sub DAG-run waits on workers wherever the run and its root
// run, and leaves no process of either behind. Each worker is killed and its
// home removed after a turn, and the next turn runs on another worker with
// the earlier conversation, which the fake claude needs to resume its
// session. The root takes the outcome of the sub DAG-run.
func TestSubDAGChatStepOnWorkers(t *testing.T) {
	const onWorker = "worker_selector: { spec114: 'true' }\n"
	// Where the root and the sub DAG-run run.
	placements := []struct{ name, root, child string }{
		{"host_worker", "", onWorker},
		{"worker_worker", onWorker, onWorker},
		{"one_process", onWorker, ""},
	}
	model := newFakeModel(t)
	turns := map[string]string{
		"claude":     "action: harness.run\n    with: { provider: claude, prompt: Propose a plan., chat: true }",
		"completion": fmt.Sprintf("action: chat.completion\n    with: { provider: local, model: test-model, base_url: %q, prompt: Propose a plan., stream: false, chat: true }", model.url),
	}

	services := startWorkerServices(t)
	dagu, env, api, startWorker := services.dagu, services.env, services.api, services.startWorker

	type run struct {
		dag   string
		child stepAPI
	}
	var runs []run
	loseWorker := startWorker("worker-1")
	for _, placement := range placements {
		for kind, turn := range turns {
			dag := "spec114_" + placement.name + "_" + kind
			dagu.WriteFile(dag+".yaml", fmt.Sprintf(`name: %[1]s
%[2]ssteps:
  - id: call
    action: dag.run
    with: { dag: %[1]s_child }
`, dag, placement.root))
			dagu.WriteFile(dag+"_child.yaml", fmt.Sprintf(`name: %s_child
%ssteps:
  - id: plan
    %s
`, dag, placement.child, turn))
			dagu.RunWithEnv(env, "enqueue", "--run-id="+dag, dag+".yaml").ExpectExitCode(0)
			runs = append(runs, run{dag: dag})
		}
	}
	for i, r := range runs {
		dagu.WaitForStatus(env, r.dag, r.dag+".yaml", "Waiting")
		child := api.waitForSubRun(t, r.dag, r.dag, "waiting")
		runs[i].child = stepAPI{path: fmt.Sprintf("%s/dag-runs/%s/%s/sub-dag-runs/%s/steps/plan/", api.base, r.dag, r.dag, child)}
	}

	loseWorker()
	loseWorker = startWorker("worker-2")
	for _, r := range runs {
		r.child.post(t, "messages", map[string]string{"message": "Ship it."}).expect(t, http.StatusOK)
	}
	for _, r := range runs {
		waitForMessages(t, r.child, 4)
		dagu.WaitForStatus(env, r.dag, r.dag+".yaml", "Waiting")
		messages := readMessages(t, r.child)
		require.Equal(t, user("Propose a plan."), messages[0], r.dag)
		require.Equal(t, user("Ship it."), messages[2], r.dag)
		if strings.HasSuffix(r.dag, "claude") {
			require.Contains(t, messages[3].Content, "reply 2", r.dag)
		}
	}
	for _, request := range model.received()[len(placements):] {
		require.Len(t, request, 3, "the second turn sends the messages of the first")
	}

	loseWorker()
	startWorker("worker-3")
	for _, r := range runs {
		r.child.post(t, "end-chat", nil).expect(t, http.StatusOK)
		dagu.WaitForStatus(env, r.dag, r.dag+".yaml", "Succeeded")
	}
}

// A message to a chat step of a sub DAG-run waits while no worker is up for the
// sub DAG-run, and its root, which runs elsewhere, does not run again: it would
// only tell anew that it waits. Once a worker is up, the turn runs once.
func TestSubDAGMessageWaitsForWorker(t *testing.T) {
	model := newFakeModel(t)
	services := startWorkerServices(t, "DAGU_COORDINATOR_WORKER_WAIT_TIMEOUT=2s", "DAGU_SCHEDULER_ZOMBIE_DETECTION_INTERVAL=1s")
	dagu, env, api := services.dagu, services.env, services.api
	loseWorker := services.startWorker("worker-1")
	const dag = "spec114_no_worker"
	dagu.WriteFile(dag+".yaml", fmt.Sprintf(`name: %[1]s
handler_on:
  wait:
    run: echo waits >> %[2]q
steps:
  - id: call
    action: dag.run
    with: { dag: %[1]s_child }
`, dag, dagu.ProjectPath("waits.txt")))
	dagu.WriteFile(dag+"_child.yaml", fmt.Sprintf(`name: %s_child
worker_selector: { spec114: 'true' }
steps:
  - id: plan
    action: chat.completion
    with: { provider: local, model: test-model, base_url: %q, prompt: Propose a plan., stream: false, chat: true }
`, dag, model.url))
	dagu.RunWithEnv(env, "enqueue", "--run-id="+dag, dag+".yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, dag, dag+".yaml", "Waiting")
	child := api.waitForSubRun(t, dag, dag, "waiting")
	step := stepAPI{path: fmt.Sprintf("%s/dag-runs/%s/%s/sub-dag-runs/%s/steps/plan/", api.base, dag, dag, child)}

	loseWorker()
	time.Sleep(6 * time.Second) // The worker's last heartbeat no longer counts.
	step.post(t, "messages", map[string]string{"message": "Ship it."}).expect(t, http.StatusOK)
	step.post(t, "messages", map[string]string{"message": "Wait."}).expect(t, http.StatusConflict)
	time.Sleep(5 * time.Second)
	require.Regexp(t, `(?m)^Result: Waiting\b`, dagu.RunWithEnv(env, "status", "--run-id="+dag, dag+".yaml").Stdout())
	dagu.ExpectTextFileContent("waits.txt", "waits\n")

	services.startWorker("worker-2")
	// The scheduler looks for a worker every 30 seconds.
	for start := time.Now(); len(readMessages(t, step)) < 4 && time.Since(start) < 30*time.Second; {
		time.Sleep(200 * time.Millisecond)
	}
	waitForMessages(t, step, 4)
	dagu.WaitForStatus(env, dag, dag+".yaml", "Waiting")
	require.Equal(t, user("Ship it."), readMessages(t, step)[2])
	require.Len(t, model.received(), 2)
	dagu.ExpectTextFileContent("waits.txt", "waits\nwaits\n")
}

// workerServices are the services of a host whose workers connect to it.
type workerServices struct {
	dagu        *harness.Runner
	env         []string
	api         apiServer
	coordinator string
	t           *testing.T
}

func startWorkerServices(t *testing.T, settings ...string) workerServices {
	t.Helper()
	dagu := harness.NewRunner(t)
	env := agentEnv(t, dagu)
	port, coordinatorPort := harness.FreePort(t), harness.FreePort(t)
	services := dagu.StartWithEnv(slices.Concat(env, settings, []string{"DAGU_AUTH_MODE=none"}),
		"start-all", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port), "--dags="+dagu.ProjectPath("."),
		"--coordinator.host=127.0.0.1", "--coordinator.advertise=127.0.0.1", fmt.Sprintf("--coordinator.port=%d", coordinatorPort),
	)
	t.Cleanup(services.Stop)
	coordinator := fmt.Sprintf("127.0.0.1:%d", coordinatorPort)
	waitForServer(t, services, fmt.Sprintf("127.0.0.1:%d", port))
	waitForAddress(t, services, coordinator)
	return workerServices{
		dagu: dagu, env: env, api: apiServer{base: fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)}, coordinator: coordinator, t: t,
	}
}

// waitForAddress waits until process listens on address.
func waitForAddress(t *testing.T, process *harness.Process, address string) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		select {
		case <-process.Done():
			t.Fatalf("server exited during startup: %s", process.FailureOutput())
		default:
		}
		if conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond); err == nil {
			require.NoError(t, conn.Close())
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not listen on %s", address)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// startWorker starts a worker with a home of its own, and returns the function
// that loses both.
func (s workerServices) startWorker(id string) func() {
	s.t.Helper()
	home := s.t.TempDir()
	worker := s.dagu.StartWithEnv([]string{
		"DAGU_HOME=" + filepath.Join(home, "dagu"), "HOME=" + home, "USERPROFILE=" + home, "PATH=" + envValue(s.env, "PATH"),
		"DAGU_EXPERIMENTAL_CONNECTIONS=true",
	}, "worker", "--worker.id="+id, "--worker.health-port=0", "--worker.labels=spec114=true", "--worker.coordinators="+s.coordinator)
	s.t.Cleanup(worker.Stop)
	return func() {
		s.t.Helper()
		worker.Kill()
		require.NoError(s.t, os.RemoveAll(home))
	}
}
