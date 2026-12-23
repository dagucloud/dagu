// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec114_agent_conversations_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

	dagu := harness.NewRunner(t)
	env := agentEnv(t, dagu)
	port, coordinatorPort := harness.FreePort(t), harness.FreePort(t)
	services := dagu.StartWithEnv(append(env, "DAGU_AUTH_MODE=none"),
		"start-all", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port), "--dags="+dagu.ProjectPath("."),
		"--coordinator.host=127.0.0.1", "--coordinator.advertise=127.0.0.1", fmt.Sprintf("--coordinator.port=%d", coordinatorPort),
	)
	t.Cleanup(services.Stop)
	waitForAddress(t, services, fmt.Sprintf("127.0.0.1:%d", port))
	waitForAddress(t, services, fmt.Sprintf("127.0.0.1:%d", coordinatorPort))
	api := apiServer{base: fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)}

	// startWorker starts a worker with a home of its own, and returns the
	// function that loses both.
	startWorker := func(id string) func() {
		home := t.TempDir()
		worker := dagu.StartWithEnv([]string{
			"DAGU_HOME=" + filepath.Join(home, "dagu"), "HOME=" + home, "USERPROFILE=" + home, "PATH=" + envValue(env, "PATH"),
			"DAGU_EXPERIMENTAL_CONNECTIONS=true",
		}, "worker", "--worker.id="+id, "--worker.health-port=0", "--worker.labels=spec114=true",
			fmt.Sprintf("--worker.coordinators=127.0.0.1:%d", coordinatorPort))
		t.Cleanup(worker.Stop)
		return func() {
			worker.Kill()
			require.NoError(t, os.RemoveAll(home))
		}
	}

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
