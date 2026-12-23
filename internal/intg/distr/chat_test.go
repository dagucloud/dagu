// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// chatWorkerLabels are the labels of the workers that run chat steps.
var chatWorkerLabels = map[string]string{"type": "chat-worker"}

// The next turn of an agent CLI chat step runs on another worker after the
// worker of the first turn is gone: the conversation lives on the
// coordinator, so the fake claude resumes its session with the transcript
// of the first turn, which no worker keeps between turns.
func TestChatStep_NextTurnOnAnotherWorker(t *testing.T) {
	parallelUnlessWindows(t)

	bin := buildFakeClaude(t)
	configDir := t.TempDir()
	f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  type: chat-worker
env:
  - PATH=%s%c${PATH}
  - CLAUDE_CONFIG_DIR=%s
steps:
  - id: plan
    action: harness.run
    with:
      provider: claude
      prompt: Propose a plan.
      chat: true
`, filepath.ToSlash(bin), os.PathListSeparator, filepath.ToSlash(configDir)), withLabels(chatWorkerLabels), withCoordinatorEnabled())
	defer f.cleanup()

	waiting := f.firstChatTurn()
	assertNoConversationFiles(t, configDir)

	resumed := f.nextChatTurnOnWorker2(waiting, "Ship it.", ir.Waiting)
	require.Equal(t, ir.NodeWaiting, resumed.Nodes[0].Status)
	// The reply of harness.run is what the CLI prints; the fake claude
	// counts the turns of the transcript that it resumed.
	reply := func(n int) string {
		return `{"mcp_servers":[],"model":"sonnet","subtype":"init","type":"system"}` + "\n" +
			fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"reply %d"}`, n)
	}
	assert.Equal(t, "user:\nPropose a plan.\n\nassistant:\n"+reply(1)+"\n\n"+
		"user:\nShip it.\n\nassistant:\n"+reply(2)+"\n\nStep plan waits for a message.\n", f.runChatCommand("show", waiting.DAGRunID))
}

// The next turn of a chat.completion chat step on another worker sends the
// model the messages of the first turn, which the coordinator keeps from
// the status that the first worker pushed.
func TestChatCompletionStep_NextTurnOnAnotherWorker(t *testing.T) {
	parallelUnlessWindows(t)

	model := newChatModel(t)
	f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  type: chat-worker
steps:
  - id: plan
    action: chat.completion
    with:
      provider: local
      model: test-model
      base_url: %s
      prompt: Propose a plan.
      stream: false
      chat: true
`, model.url), withLabels(chatWorkerLabels), withCoordinatorEnabled())
	defer f.cleanup()

	waiting := f.firstChatTurn()
	resumed := f.nextChatTurnOnWorker2(waiting, "Ship it.", ir.Waiting)
	require.Equal(t, ir.NodeWaiting, resumed.Nodes[0].Status)
	require.Equal(t, [][]chatMessage{
		{{Role: "user", Content: "Propose a plan."}},
		{{Role: "user", Content: "Propose a plan."}, {Role: "assistant", Content: "reply 1"}, {Role: "user", Content: "Ship it."}},
	}, model.received())
}

// The answer to the question of a chat.completion ask_user step goes to the
// model on another worker after the question of the first turn, which the
// coordinator keeps from the status that the first worker pushed.
func TestAskUserStep_NextTurnOnAnotherWorker(t *testing.T) {
	parallelUnlessWindows(t)

	model := newChatModel(t)
	f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  type: chat-worker
steps:
  - id: plan
    action: chat.completion
    with:
      provider: local
      model: test-model
      base_url: %s
      prompt: "ask:Which database?"
      stream: false
      ask_user: true
`, model.url), withLabels(chatWorkerLabels), withCoordinatorEnabled())
	defer f.cleanup()

	waiting := f.firstChatTurn()
	f.nextChatTurnOnWorker2(waiting, "Postgres.", ir.Succeeded)
	requests := model.received()
	require.Len(t, requests, 2)
	second := requests[1]
	require.Equal(t, []chatMessage{
		{Role: "assistant", Content: "Which database?"}, {Role: "user", Content: "Postgres."},
	}, second[len(second)-2:])
}

// A step of a child DAG-run on another worker that names the conversation
// of its root DAG-run continues it: the fake claude resumes the transcript
// of the root's turn, which the coordinator keeps, and counts its turns.
func TestNamedConversation_ChildOnAnotherWorker(t *testing.T) {
	parallelUnlessWindows(t)

	bin := buildFakeClaude(t)
	configDir := t.TempDir()
	env := fmt.Sprintf("env:\n  - PATH=%s%c${PATH}\n  - CLAUDE_CONFIG_DIR=%s\n",
		filepath.ToSlash(bin), os.PathListSeparator, filepath.ToSlash(configDir))
	f := newTestFixture(t, `
worker_selector:
  type: chat-worker
`+env+`
steps:
  - id: plan
    action: harness.run
    with: { provider: claude, prompt: Propose a plan., conversation: main }
  - id: review
    depends: [plan]
    action: dag.run
    with:
      dag: conversation-child
`, withLabels(chatWorkerLabels), withCoordinatorEnabled())
	defer f.cleanup()
	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "conversation-child", []byte(`
name: conversation-child
worker_selector:
  type: review-worker
`+env+`
steps:
  - id: review
    action: harness.run
    with: { provider: claude, prompt: Review the plan., conversation: main }
`))
	f.setupWorker("worker-2", map[string]string{"type": "review-worker"}, "")

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(30 * time.Second)
	status := f.waitForStatus(ir.Succeeded, 30*time.Second)
	require.Equal(t, "worker-1", status.WorkerID)
	assertNoConversationFiles(t, configDir)

	shown := f.runChatCommand("show", status.DAGRunID)
	reply := func(n int) string {
		return `{"mcp_servers":[],"model":"sonnet","subtype":"init","type":"system"}` + "\n" +
			fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"reply %d"}`, n)
	}
	assert.Contains(t, shown, "user:\nPropose a plan.\n\nassistant:\n"+reply(1)+"\n\n"+
		"user:\nReview the plan.\n\nassistant:\n"+reply(2)+"\n\n")
}

// A sub DAG-run on a worker that waits for a message leaves its root waiting,
// so no process follows it. The next turn runs on another worker after the
// worker of the first turn is gone, and the root takes the outcome of the sub
// DAG-run.
func TestSubDAGChatStep_NextTurnOnAnotherWorker(t *testing.T) {
	parallelUnlessWindows(t)

	bin := buildFakeClaude(t)
	configDir := t.TempDir()
	f := newTestFixture(t, `
worker_selector: local
steps:
  - id: call
    action: dag.run
    with:
      dag: chat-child
`, withLabels(chatWorkerLabels), withCoordinatorEnabled())
	defer f.cleanup()
	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "chat-child", fmt.Appendf(nil, `
name: chat-child
worker_selector:
  type: chat-worker
env:
  - PATH=%s%c${PATH}
  - CLAUDE_CONFIG_DIR=%s
steps:
  - id: plan
    action: harness.run
    with: { provider: claude, prompt: Propose a plan., chat: true }
`, filepath.ToSlash(bin), os.PathListSeparator, filepath.ToSlash(configDir)))

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(30 * time.Second)
	waiting := f.waitForStatus(ir.Waiting, 20*time.Second)
	require.Len(t, waiting.Nodes[0].SubRuns, 1)
	subRun := "--sub-run-id=" + waiting.Nodes[0].SubRuns[0].DAGRunID
	f.stopWorker1()
	f.setupWorker("worker-2", chatWorkerLabels, "")

	f.runChatCommand("send", waiting.DAGRunID, subRun, "Ship it.")
	assert.Contains(t, f.runChatCommand("show", waiting.DAGRunID, subRun), `"result":"reply 2"`)
	f.waitForStatus(ir.Waiting, 20*time.Second)
	assertNoConversationFiles(t, configDir)
	f.runChatCommand("end", waiting.DAGRunID, subRun)
	f.waitForStatus(ir.Succeeded, 20*time.Second)
}

// firstChatTurn runs the run of the fixture until its chat step waits
// after its first turn on worker-1, and stops worker-1.
func (f *testFixture) firstChatTurn() ir.DAGRunStatus {
	f.t.Helper()
	require.NoError(f.t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(30 * time.Second)

	waiting := f.waitForStatus(ir.Waiting, 20*time.Second)
	require.Equal(f.t, "worker-1", waiting.WorkerID)
	f.stopWorker1()
	return waiting
}

func (f *testFixture) stopWorker1() {
	f.t.Helper()
	stopCtx, cancel := context.WithTimeout(f.coord.Context, distrTestTimeout(5*time.Second))
	defer cancel()
	require.NoError(f.t, f.workers[0].Stop(stopCtx))
}

// nextChatTurnOnWorker2 sends message to the waiting chat step with dagu
// chat, which queues the run for a worker, runs its next turn on worker-2,
// and returns the status of the run once it is want.
func (f *testFixture) nextChatTurnOnWorker2(waiting ir.DAGRunStatus, message string, want ir.Status) ir.DAGRunStatus {
	f.t.Helper()
	assert.Equal(f.t, "Sent the message to step plan; DAG-run queued for resume.\n",
		f.runChatCommand("send", waiting.DAGRunID, message))
	f.setupWorker("worker-2", chatWorkerLabels, "")

	resumed := f.waitForStatus(want, 20*time.Second)
	require.Equal(f.t, "worker-2", resumed.WorkerID)
	return resumed
}

// runChatCommand runs dagu chat with args for the step plan of the run
// runID, and returns what it prints.
func (f *testFixture) runChatCommand(action, runID string, args ...string) string {
	f.t.Helper()
	var out bytes.Buffer
	root := &cobra.Command{Use: "root"}
	root.AddCommand(cmd.Chat())
	root.SetOut(&out)
	root.SetArgs(test.WithConfigFlag(append([]string{"chat", action, "--run-id=" + runID, "--step=plan", f.dagWrapper.Name}, args...), f.coord.Config))
	require.NoError(f.t, root.ExecuteContext(f.coord.Context))
	return out.String()
}

// buildFakeClaude builds the fake claude of Spec 114's conformance tests
// into a folder of its own and returns the folder.
func buildFakeClaude(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	binary := filepath.Join(bin, "claude")
	if goruntime.GOOS == "windows" {
		binary += ".exe"
	}
	output, err := exec.Command("go", "build", "-o", binary,
		"github.com/dagucloud/dagu/v2/conformance/spec114_agent_conversations/testdata/claude").CombinedOutput()
	require.NoError(t, err, "build the fake claude: %s", output)
	return bin
}

// assertNoConversationFiles asserts that no file of a conversation stays in
// the config directory of claude after a turn.
func assertNoConversationFiles(t *testing.T, configDir string) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(configDir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			t.Errorf("the file %s of a conversation stays on the worker", path)
		}
		return err
	}))
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// chatModel is a local OpenAI-compatible endpoint whose n-th request gets
// the reply "reply n", or, when its last message is the user message
// "ask:<question>", a call of ask_user with the question.
type chatModel struct {
	url      string
	mu       sync.Mutex
	requests [][]chatMessage
}

func newChatModel(t *testing.T) *chatModel {
	t.Helper()
	m := &chatModel{}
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
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		last := req.Messages[len(req.Messages)-1]
		if question, ok := strings.CutPrefix(last.Content, "ask:"); ok && last.Role == "user" {
			args, _ := json.Marshal(map[string]string{"question": question})
			call, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("call-%d", n), "type": "function",
				"function": map[string]string{"name": "ask_user", "arguments": string(args)}})
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[%s]},"finish_reason":"tool_calls"}]}`, call)
			return
		}
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"reply %d"},"finish_reason":"stop"}]}`, n)
	}))
	t.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

func (m *chatModel) received() [][]chatMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]chatMessage(nil), m.requests...)
}
