// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec114_agent_conversations_test holds black-box conformance tests
// for chat steps (Spec 114).
package spec114_agent_conversations_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/require"
)

const (
	chatFile  = "chat.yaml"
	chatDAG   = "spec114_chat"
	gatedFile = "gated.yaml"
	gatedDAG  = "spec114_gated"
	subFile   = "parent.yaml"
	subDAG    = "spec114_parent"
	cliFile   = "cli.yaml"
	cliDAG    = "spec114_cli"
)

// A chat step runs a turn on its prompt and waits with no process. A message
// runs the next turn with the earlier messages, and is refused while that
// turn runs. Ending the chat succeeds the step with the outputs of its last
// turn, after which a message and an end are refused.
func TestChatStep(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	model := newFakeModel(t)
	dagu.WriteFile(chatFile, chatWorkflow(chatDAG, model.url, ""))
	env := sharedEnv(t)
	api := startServer(t, dagu, env)
	const runID = "spec114-chat"
	step := api.step(chatDAG, runID, "plan")

	dagu.RunWithEnv(env, "start", "--run-id="+runID, chatFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, chatFile, "Waiting")
	require.Equal(t, [][]chatMessage{{user("Propose a plan.")}}, model.received())

	release := model.hold(2)
	step.post(t, "messages", map[string]string{"message": "Take plan B."}).expect(t, http.StatusOK)
	model.waitFor(t, 2)
	step.post(t, "messages", map[string]string{"message": "Too early."}).expect(t, http.StatusConflict)
	step.post(t, "end-chat", nil).expect(t, http.StatusConflict)
	release()
	dagu.WaitForStatus(env, runID, chatFile, "Waiting")
	require.Equal(t, []chatMessage{user("Propose a plan."), assistant("reply 1"), user("Take plan B.")}, model.received()[1])

	var ended struct {
		Resumed bool `json:"resumed"`
	}
	step.post(t, "end-chat", nil).expect(t, http.StatusOK).decode(t, &ended)
	require.True(t, ended.Resumed)
	dagu.WaitForStatus(env, runID, chatFile, "Succeeded")
	dagu.ExpectTextFileContent("after.txt", "reply 2\n")

	step.post(t, "messages", map[string]string{"message": "Too late."}).expect(t, http.StatusConflict)
	step.post(t, "end-chat", nil).expect(t, http.StatusConflict)
	require.Len(t, model.received(), 2)

	var read struct {
		Messages []chatMessage `json:"messages"`
	}
	step.get(t, "messages").expect(t, http.StatusOK).decode(t, &read)
	require.Equal(t, []chatMessage{
		user("Propose a plan."), assistant("reply 1"), user("Take plan B."), assistant("reply 2"),
	}, read.Messages)
}

// A message that the model cannot answer leaves the chat waiting with the error,
// also after a stop and a retry of the run. The next message continues without
// it, and the chat can end with its last reply.
func TestChatFailedMessage(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	model := newFakeModel(t)
	dagu.WriteFile(chatFile, chatWorkflow(chatDAG, model.url, ""))
	env := sharedEnv(t)
	const runID = "--run-id=spec114-chat-failed"
	chat := func(action string, args ...string) *harness.Result {
		return dagu.RunWithEnv(env, append([]string{"chat", action, runID, "--step=plan", chatFile}, args...)...)
	}
	dagu.RunWithEnv(env, "start", runID, chatFile).ExpectExitCode(0)

	sent := chat("send", "fail")
	sent.ExpectNonZeroExitCode()
	sent.ExpectStdout("Step plan waits for a message.\n")
	sent.ExpectStderrContains("the model refused")
	dagu.RunWithEnv(env, "stop", runID, chatFile).ExpectExitCode(0)
	dagu.RunWithEnv(env, "retry", runID, chatFile).ExpectExitCode(0)
	require.Len(t, model.received(), 2)

	sent = chat("send", "Take plan B.")
	sent.ExpectExitCode(0)
	sent.ExpectStdout("assistant:\nreply 3\n\nStep plan waits for a message.\n")
	require.Equal(t, []chatMessage{user("Propose a plan."), assistant("reply 1"), user("Take plan B.")}, model.received()[2])

	chat("send", "fail").ExpectNonZeroExitCode()
	chat("end").ExpectExitCode(0)
	dagu.ExpectTextFileContent("after.txt", "reply 3\n")
}

// The approval gate of a chat step opens when its chat ends. A message sent
// while the gate waits opens the chat again. A push-back runs a turn with the
// step's prompt and the feedback in the same messages, and the chat waits
// again.
func TestChatStepApproval(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	model := newFakeModel(t)
	dagu.WriteFile(gatedFile, chatWorkflow(gatedDAG, model.url, `
    approval:
      prompt: Proceed with this plan?
      input: [FEEDBACK]`))
	env := sharedEnv(t)
	api := startServer(t, dagu, env)
	const runID = "spec114-gated"
	step := api.step(gatedDAG, runID, "plan")

	dagu.RunWithEnv(env, "start", "--run-id="+runID, gatedFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, gatedFile, "Waiting")
	step.post(t, "approve", map[string]any{}).expect(t, http.StatusBadRequest)

	var ended struct {
		Resumed bool `json:"resumed"`
	}
	step.post(t, "end-chat", nil).expect(t, http.StatusOK).decode(t, &ended)
	require.False(t, ended.Resumed)
	step.post(t, "messages", map[string]string{"message": "One more thing."}).expect(t, http.StatusOK)
	model.waitFor(t, 2)
	dagu.WaitForStatus(env, runID, gatedFile, "Waiting")
	step.post(t, "approve", map[string]any{}).expect(t, http.StatusBadRequest)
	step.post(t, "end-chat", nil).expect(t, http.StatusOK)

	step.post(t, "push-back", map[string]any{"inputs": map[string]string{"FEEDBACK": "cheaper"}}).expect(t, http.StatusOK)
	model.waitFor(t, 3)
	dagu.WaitForStatus(env, runID, gatedFile, "Waiting")
	third := model.received()[2]
	require.Len(t, third, 6)
	require.Equal(t, []chatMessage{
		user("Propose a plan."), assistant("reply 1"),
		user("One more thing."), assistant("reply 2"),
		user("Propose a plan."),
	}, third[:5])
	require.Equal(t, "user", third[5].Role)
	require.Contains(t, third[5].Content, "FEEDBACK: cheaper")

	step.post(t, "end-chat", nil).expect(t, http.StatusOK)
	step.post(t, "approve", map[string]any{}).expect(t, http.StatusOK)
	dagu.WaitForStatus(env, runID, gatedFile, "Succeeded")
	dagu.ExpectTextFileContent("after.txt", "reply 3\n")
}

// A chat step of a sub DAG-run takes a message and an end through the
// endpoints of the sub DAG-run, and its parent then finishes.
func TestSubDAGChatStep(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	model := newFakeModel(t)
	dagu.WriteFile(subFile, fmt.Sprintf(`name: %s
working_dir: .
steps:
  - id: call
    action: dag.run
    with:
      dag: spec114_child
  - id: done
    depends: [call]
    run: printf 'done\n'
    stdout: done.txt
---
%s`, subDAG, chatWorkflow("spec114_child", model.url, "")))
	env := sharedEnv(t)
	api := startServer(t, dagu, env)
	const runID = "spec114-sub"

	dagu.RunWithEnv(env, "start", "--run-id="+runID, subFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, subFile, "Waiting")
	child := api.waitForSubRun(t, subDAG, runID, "waiting")
	step := stepAPI{path: fmt.Sprintf("%s/dag-runs/%s/%s/sub-dag-runs/%s/steps/plan/", api.base, subDAG, runID, child)}

	step.post(t, "messages", map[string]string{"message": "Take plan B."}).expect(t, http.StatusOK)
	// The model's second request started the turn, and the child waits again
	// once it has ended. The end of the chat does not race the parent, which
	// starts to wait a moment later.
	model.waitFor(t, 2)
	api.waitForSubRun(t, subDAG, runID, "waiting")
	require.Equal(t, []chatMessage{user("Propose a plan."), assistant("reply 1"), user("Take plan B.")}, model.received()[1])

	step.post(t, "end-chat", nil).expect(t, http.StatusOK)
	dagu.WaitForStatus(env, runID, subFile, "Succeeded")
	dagu.ExpectTextFileContent("after.txt", "reply 2\n")
	dagu.ExpectTextFileContent("done.txt", "done\n")
	step.post(t, "messages", map[string]string{"message": "Too late."}).expect(t, http.StatusConflict)
}

// dagu chat talks with a chat step of a local run, with no server: send runs
// the next turn and prints its reply, show prints the conversation, and end
// lets the run go on. A message after the end is refused.
func TestChatCommand(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	model := newFakeModel(t)
	dagu.WriteFile(cliFile, chatWorkflow(cliDAG, model.url, ""))
	env := sharedEnv(t)
	const runID = "spec114-cli"
	chat := func(args ...string) *harness.Result {
		return dagu.RunWithEnv(env, append([]string{"chat"}, args...)...)
	}

	dagu.RunWithEnv(env, "start", "--run-id="+runID, cliFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, cliFile, "Waiting")

	send := chat("send", "--run-id="+runID, "--step=plan", cliDAG, "Take plan B.")
	send.ExpectExitCode(0)
	send.ExpectStdout("assistant:\nreply 2\n\nStep plan waits for a message.\n")
	require.Equal(t, []chatMessage{user("Propose a plan."), assistant("reply 1"), user("Take plan B.")}, model.received()[1])

	show := chat("show", "--run-id="+runID, "--step=plan", cliFile)
	show.ExpectExitCode(0)
	show.ExpectStdout("user:\nPropose a plan.\n\nassistant:\nreply 1\n\nuser:\nTake plan B.\n\n" +
		"assistant:\nreply 2\n\nStep plan waits for a message.\n")

	end := chat("end", "--run-id="+runID, "--step=plan", cliDAG)
	end.ExpectExitCode(0)
	end.ExpectStdout("Ended the chat of step plan; DAG-run resumed.\n")
	dagu.WaitForStatus(env, runID, cliFile, "Succeeded")
	dagu.ExpectTextFileContent("after.txt", "reply 2\n")

	late := chat("send", "--run-id="+runID, "--step=plan", cliDAG, "Too late.")
	late.ExpectNonZeroExitCode()
	late.ExpectStderrContains("not waiting")
	require.Len(t, model.received(), 2)
}

// dagu chat acts on the run of a library DAG, which the path of its file
// names, in the library's stores. A resume that its queue would hold is
// refused, as no scheduler reads the queues of library DAGs.
func TestChatCommandLibraryRun(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	model := newFakeModel(t)
	home := filepath.Join(t.TempDir(), "dagu")
	library := filepath.Join(home, "library")
	require.NoError(t, os.MkdirAll(library, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.yaml"),
		[]byte("queues:\n  enabled: true\n  config:\n    - name: shared\n      max_active_runs: 1\n"), 0o600))
	direct := filepath.Join(library, "direct.yaml")
	require.NoError(t, os.WriteFile(direct, []byte(chatWorkflow("spec114_library", model.url, "")), 0o600))
	queued := filepath.Join(library, "queued.yaml")
	require.NoError(t, os.WriteFile(queued,
		[]byte("queue: shared\n"+chatWorkflow("spec114_library_queued", model.url, "")), 0o600))
	env := []string{
		"DAGU_HOME=" + home,
		"DAGU_ALT_DAGS_DIR=" + library,
	}
	chat := func(args ...string) *harness.Result {
		return dagu.RunWithEnv(env, append([]string{"chat"}, args...)...)
	}

	dagu.RunWithEnv(env, "start", "--run-id=lib-direct", direct).ExpectExitCode(0)
	dagu.WaitForStatus(env, "lib-direct", direct, "Waiting")
	send := chat("send", "--run-id=lib-direct", "--step=plan", direct, "Take plan B.")
	send.ExpectExitCode(0)
	send.ExpectStdout("assistant:\nreply 2\n\nStep plan waits for a message.\n")
	end := chat("end", "--run-id=lib-direct", "--step=plan", direct)
	end.ExpectExitCode(0)
	end.ExpectStdout("Ended the chat of step plan; DAG-run resumed.\n")
	dagu.WaitForStatus(env, "lib-direct", direct, "Succeeded")

	dagu.RunWithEnv(env, "start", "--run-id=lib-queued", queued).ExpectExitCode(0)
	dagu.WaitForStatus(env, "lib-queued", queued, "Waiting")
	refused := chat("send", "--run-id=lib-queued", "--step=plan", queued, "Take plan B.")
	refused.ExpectNonZeroExitCode()
	refused.ExpectStderrContains("library DAGs cannot be queued")
	show := chat("show", "--run-id=lib-queued", "--step=plan", queued)
	show.ExpectExitCode(0)
	show.ExpectStdout("user:\nPropose a plan.\n\nassistant:\nreply 3\n\nStep plan waits for a message.\n")
	require.Len(t, model.received(), 3)
}

// A chat step's keys are refused where they cannot apply.
func TestChatConfig(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture string
		message string
	}{
		{"chat_dag_level.yaml", "chat is not valid in a DAG-level llm block"},
		{"chat_conversation.yaml", "conversation is not valid in a chat.completion step"},
		{"chat_output_schema.yaml", "output_schema is not valid in a chat step"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("validate", tc.fixture)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.message)
		})
	}
}

// chatWorkflow is a DAG whose chat step plan publishes its reply as PLAN,
// which the step after it writes to after.txt. gate holds more keys of plan.
func chatWorkflow(name, modelURL, gate string) string {
	return fmt.Sprintf(`name: %s
working_dir: .
steps:
  - id: plan
    action: chat.completion
    output: PLAN
    with:
      provider: local
      model: test-model
      base_url: %s
      prompt: Propose a plan.
      stream: false
      chat: true%s
  - id: after
    depends: [plan]
    run: printf '%%s\n' "${PLAN}"
    stdout: after.txt
`, name, modelURL, gate)
}

func sharedEnv(t *testing.T) []string {
	t.Helper()
	return []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func user(content string) chatMessage      { return chatMessage{Role: "user", Content: content} }
func assistant(content string) chatMessage { return chatMessage{Role: "assistant", Content: content} }

// fakeModel is a local OpenAI-compatible endpoint. Its n-th request gets the
// reply "reply n", or, when its last message is the user message
// "ask:<question>", a call of ask_user with the question, and when it is "fail",
// an error.
type fakeModel struct {
	url      string
	mu       sync.Mutex
	requests [][]chatMessage
	holds    map[int]chan struct{}
}

func newFakeModel(t *testing.T) *fakeModel {
	t.Helper()
	m := &fakeModel{holds: map[int]chan struct{}{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []chatMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		m.requests = append(m.requests, req.Messages)
		n := len(m.requests)
		hold := m.holds[n]
		m.mu.Unlock()
		if hold != nil {
			<-hold
		}
		w.Header().Set("Content-Type", "application/json")
		last := req.Messages[len(req.Messages)-1]
		if last == user("fail") {
			http.Error(w, `{"error":{"message":"the model refused"}}`, http.StatusBadRequest)
			return
		}
		if question, ok := strings.CutPrefix(last.Content, "ask:"); ok && last.Role == "user" {
			args, _ := json.Marshal(map[string]string{"question": question})
			call, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("call-%d", n), "type": "function",
				"function": map[string]string{"name": "ask_user", "arguments": string(args)}})
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[%s]},"finish_reason":"tool_calls"}]}`, call)
			return
		}
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"reply %d"},"finish_reason":"stop"}]}`, n)
	}))
	t.Cleanup(func() {
		m.mu.Lock()
		for n, hold := range m.holds {
			close(hold)
			delete(m.holds, n)
		}
		m.mu.Unlock()
		srv.Close()
	})
	m.url = srv.URL
	return m
}

// hold makes the n-th request wait until the returned function is called.
func (m *fakeModel) hold(n int) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	hold := make(chan struct{})
	m.holds[n] = hold
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if _, ok := m.holds[n]; ok {
			close(hold)
			delete(m.holds, n)
		}
	}
}

func (m *fakeModel) received() [][]chatMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]chatMessage(nil), m.requests...)
}

func (m *fakeModel) waitFor(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for len(m.received()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("the model got %d requests, not %d", len(m.received()), n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type apiServer struct {
	base string
}

// startServer starts dagu server on the home of env, which resumes runs in
// processes of its own.
func startServer(t *testing.T, dagu *harness.Runner, env []string) apiServer {
	t.Helper()
	port := harness.FreePort(t)
	address := fmt.Sprintf("127.0.0.1:%d", port)
	server := dagu.StartWithEnv(append(env, "DAGU_HOST=127.0.0.1", fmt.Sprintf("DAGU_PORT=%d", port)), "server")
	t.Cleanup(server.Stop)
	waitForServer(t, server, address)
	return apiServer{base: "http://" + address + "/api/v1"}
}

// waitForServer waits until the server process serves on address reports
// itself healthy, which it does once it has migrated a fresh home.
func waitForServer(t *testing.T, process *harness.Process, address string) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		select {
		case <-process.Done():
			t.Fatalf("server exited during startup: %s", process.FailureOutput())
		default:
		}
		if resp, err := http.Get("http://" + address + "/api/v1/health"); err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && bytes.Contains(body, []byte(`"status":"healthy"`)) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("server on %s did not become healthy", address)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitForSubRun waits until the one sub DAG-run of a run has the status
// label, and returns its ID.
func (s apiServer) waitForSubRun(t *testing.T, dag, runID, label string) string {
	t.Helper()
	var subRuns struct {
		SubRuns []struct {
			DAGRunID    string `json:"dagRunId"`
			StatusLabel string `json:"statusLabel"`
		} `json:"subRuns"`
	}
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		send(t, http.MethodGet, fmt.Sprintf("%s/dag-runs/%s/%s/sub-dag-runs", s.base, dag, runID), nil).
			expect(t, http.StatusOK).decode(t, &subRuns)
		if len(subRuns.SubRuns) == 1 && subRuns.SubRuns[0].StatusLabel == label {
			return subRuns.SubRuns[0].DAGRunID
		}
		if time.Now().After(deadline) {
			t.Fatalf("the sub DAG-runs of %s did not reach %s: %+v", runID, label, subRuns.SubRuns)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type stepAPI struct {
	path string
}

func (s apiServer) step(dag, runID, step string) stepAPI {
	return stepAPI{path: fmt.Sprintf("%s/dag-runs/%s/%s/steps/%s/", s.base, dag, runID, step)}
}

type response struct {
	status int
	body   []byte
}

func (s stepAPI) post(t *testing.T, action string, body any) response {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		require.NoError(t, err)
	}
	return send(t, http.MethodPost, s.path+action, data)
}

func (s stepAPI) get(t *testing.T, action string) response {
	t.Helper()
	return send(t, http.MethodGet, s.path+action, nil)
}

func send(t *testing.T, method, url string, data []byte) response {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(data))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return response{status: resp.StatusCode, body: body}
}

func (r response) expect(t *testing.T, status int) response {
	t.Helper()
	require.Equal(t, status, r.status, string(r.body))
	return r
}

func (r response) decode(t *testing.T, target any) {
	t.Helper()
	require.NoError(t, json.Unmarshal(r.body, target))
}
