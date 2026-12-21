// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec090_agent_tools_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// Spec 090, "Skill list": a step on a worker reads the skills of the run's
// namespace, which the coordinator sends; the worker here has no skills
// directory. Spec 090,
// "Record" and "Skill record": the step messages API returns the source of
// each offered tool and the name, the description and the hash of each
// skill, with no body.
func TestDispatchedRunUsesTheSkillsOfTheRun(t *testing.T) {
	l := newLLM(t, toolCall("load_skill", `{"name":"refund-policy"}`))
	dagu := harness.NewRunner(t)
	shared := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}

	serverPort, coordinatorPort := harness.FreePort(t), harness.FreePort(t)
	services := dagu.StartWithEnv(shared,
		"start-all",
		"--host=127.0.0.1",
		fmt.Sprintf("--port=%d", serverPort),
		"--dags="+dagu.ProjectPath("."),
		"--coordinator.host=127.0.0.1",
		"--coordinator.advertise=127.0.0.1",
		fmt.Sprintf("--coordinator.port=%d", coordinatorPort),
	)
	defer services.Stop()
	waitForListener(t, services, fmt.Sprintf("127.0.0.1:%d", coordinatorPort))

	dagu.Mkdir("worker-dags")
	worker := dagu.StartWithEnv(append(shared, "DAGU_DAGS_DIR="+dagu.ProjectPath("worker-dags")),
		"worker",
		"--worker.id=spec090-worker",
		"--worker.health-port=0",
		"--worker.labels=spec090=true",
		fmt.Sprintf("--worker.coordinators=127.0.0.1:%d", coordinatorPort),
	)
	defer worker.Stop()
	waitForWorkerNode(t, dagu, shared, "spec090-worker")

	const runID = "spec090-skills-on-worker"
	dagu.RunWithEnv(append(shared, "DAGU_DAGS_DIR="+dagu.ProjectPath(".")),
		"start", "--run-id="+runID, "skills_on_worker.yaml", "--", "LLM_BASE_URL="+l.srv.URL).ExpectExitCode(0)

	requests := l.captured()
	require.Len(t, requests, 2)
	require.Contains(t, requests[0].message("system"), "- refund-policy: Rules for a refund")
	role, content := requests[1].lastMessage(t)
	require.Equal(t, "tool", role)
	require.Contains(t, content, refundBody)

	url := fmt.Sprintf("http://127.0.0.1:%d/api/v1/dag-runs/skills_on_worker/%s/steps/ask/messages", serverPort, runID)
	var record struct {
		ToolDefinitions []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"toolDefinitions"`
		SkillDefinitions []map[string]string `json:"skillDefinitions"`
	}
	require.NoError(t, json.Unmarshal([]byte(getOK(t, url)), &record))
	sources := make(map[string]string, len(record.ToolDefinitions))
	for _, tool := range record.ToolDefinitions {
		sources[tool.Name] = tool.Source
	}
	require.Equal(t, map[string]string{"lookup": "dag:lookup", "load_skill": "skills"}, sources)
	require.Len(t, record.SkillDefinitions, 1)
	skill := record.SkillDefinitions[0]
	require.Equal(t, "refund-policy", skill["name"])
	require.Equal(t, "Rules for a refund", skill["description"])
	require.Len(t, skill["hash"], 64)
	require.NotContains(t, skill, "body")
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
		if connection, err := net.DialTimeout("tcp", address, 100*time.Millisecond); err == nil {
			require.NoError(t, connection.Close())
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("service did not listen on %s", address)
}

// waitForWorkerNode waits until the coordinator records the worker as an
// online node, so a dispatch finds it.
func waitForWorkerNode(t *testing.T, dagu *harness.Runner, env []string, name string) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	var last *harness.Result
	for time.Now().Before(deadline) {
		last = dagu.RunWithEnv(env, "nodes", "show", name)
		if last.ExitCode() == 0 && strings.Contains(last.Stdout(), "online") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("worker node %s was not recorded:\nstdout:\n%s\nstderr:\n%s", name, last.Stdout(), last.Stderr())
}

// getOK returns the body of a GET request that answers 200.
func getOK(t *testing.T, url string) string {
	t.Helper()
	response, err := http.Get(url) //nolint:gosec,noctx // A local test server.
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode, string(body))
	return string(body)
}
