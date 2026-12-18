// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec111_a2a_agents_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// event is the JSON-RPC answer of one event of a stream.
type event struct {
	Result map[string]json.RawMessage `json:"result"`
	Error  *struct {
		Code int `json:"code"`
	} `json:"error"`
}

// events reads the events of a stream as the server sends them.
type events struct {
	scanner *bufio.Scanner
	// raw holds the events read so far, as sent.
	raw strings.Builder
}

// stream calls the streaming method of agent and returns the events of its
// answer. The server ends the stream.
func (in *instance) stream(t *testing.T, agent, key, method string, params any) *events {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(in.request(t, http.MethodPost, "/a2a/agents/"+agent, key, string(body)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)
	return &events{scanner: bufio.NewScanner(resp.Body)}
}

// next returns the next event, or false once the stream has ended.
func (e *events) next(t *testing.T) (event, bool) {
	t.Helper()
	for e.scanner.Scan() {
		data, ok := strings.CutPrefix(e.scanner.Text(), "data:")
		if !ok {
			continue
		}
		e.raw.WriteString(data)
		var ev event
		require.NoError(t, json.Unmarshal([]byte(data), &ev), data)
		return ev, true
	}
	require.NoError(t, e.scanner.Err())
	return event{}, false
}

// rest reads the events left until the stream ends.
func (e *events) rest(t *testing.T) []event {
	t.Helper()
	var out []event
	for ev, ok := e.next(t); ok; ev, ok = e.next(t) {
		out = append(out, ev)
	}
	return out
}

// TestStreamingMessage proves Spec 111 "SendStreamingMessage": the card
// advertises streaming, and a streaming message runs the DAG and streams the
// task, then the outputs artifact, then the completed status, with
// stream_progress off or on. The DAG has no ACP step, so no tool data appears.
func TestStreamingMessage(t *testing.T) {
	t.Parallel()
	publications := map[string]string{
		"progress off": "dag: hello\ntext_param: PROMPT\n",
		"progress on":  "dag: hello\ntext_param: PROMPT\nstream_progress: true\n",
	}
	for name, publication := range publications {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := newHome(t)
			writeFile(t, home, "dags/a2a/hello.yaml", publication)
			in := startIn(t, home, true)
			in.login(t)
			key := in.key(t, "agent", "a2a")

			code, card := in.do(t, http.MethodGet, "/a2a/agents/hello/.well-known/agent-card.json", key, "")
			require.Equal(t, http.StatusOK, code, card)
			require.Contains(t, card, `"streaming":true`)

			stream := in.stream(t, "hello", key, "SendStreamingMessage", message("s1", map[string]any{"PROMPT": "hi"}))
			frames := stream.rest(t)

			require.NotEmpty(t, frames)
			// The first event is the task, or the status of a task that already ended.
			_, isTask := frames[0].Result["task"]
			require.True(t, isTask, "the stream opens with the task")
			last, err := json.Marshal(frames[len(frames)-1].Result)
			require.NoError(t, err)
			require.Contains(t, string(last), "TASK_STATE_COMPLETED", "the stream ends with the completed status")
			artifact := -1
			for i, frame := range frames {
				if raw, ok := frame.Result["artifactUpdate"]; ok && strings.Contains(string(raw), `"outputs"`) && strings.Contains(string(raw), `"answer":"hi"`) {
					artifact = i
				}
			}
			if artifact < 0 { // a run that ended before the first read puts the artifact on the task
				require.Contains(t, string(last), `"answer":"hi"`)
			} else {
				require.Less(t, artifact, len(frames)-1, "the artifact precedes the terminal status")
			}
			require.NotContains(t, stream.raw.String(), "toolCall")
		})
	}
}

// TestSubscribeToTask proves Spec 111 "SubscribeToTask": the owner of a
// running task follows it to its end, another subject finds no task, and a
// terminal task has nothing to stream.
func TestSubscribeToTask(t *testing.T) {
	t.Parallel()
	in := start(t, true)
	in.login(t)
	install(t, "slow.yaml", filepath.Dir(in.publishing))
	install(t, "a2a/slow.yaml", in.publishing)
	key := in.key(t, "agent", "a2a")
	other := in.key(t, "other", "a2a")
	created, errCode := in.rpcTo(t, "slow", key, "SendMessage", message("m1", map[string]any{}))
	require.Zero(t, errCode)
	in.waitState(t, "slow", key, created.ID, "TASK_STATE_WORKING")
	subscribe := func(key string) *events {
		return in.stream(t, "slow", key, "SubscribeToTask", map[string]any{"id": created.ID})
	}

	foreign := subscribe(other).rest(t)
	require.Len(t, foreign, 1)
	require.NotNil(t, foreign[0].Error)
	require.Equal(t, -32001, foreign[0].Error.Code)

	stream := subscribe(key)
	first, ok := stream.next(t)
	require.True(t, ok)
	require.Contains(t, string(first.Result["task"]), "TASK_STATE_WORKING", "the stream opens with the task as it is")
	_, errCode = in.rpcTo(t, "slow", key, "CancelTask", map[string]any{"id": created.ID})
	require.Zero(t, errCode)
	rest := stream.rest(t)
	require.NotEmpty(t, rest)
	require.Contains(t, string(rest[len(rest)-1].Result["statusUpdate"]), "TASK_STATE_CANCELED")

	ended := subscribe(key).rest(t)
	require.Len(t, ended, 1)
	require.NotNil(t, ended[0].Error)
	require.Equal(t, -32004, ended[0].Error.Code)
}

// TestACPToolFixture serves the ACP agent of TestStreamingToolProgress. Its
// turn starts a tool call and keeps it running until the file named after the
// marker exists, or its directory is gone with the test, then completes the
// call and ends the turn.
func TestACPToolFixture(_ *testing.T) {
	marker := slices.Index(os.Args, "--acp-tool-fixture")
	if marker < 0 {
		return
	}
	release := os.Args[marker+1]
	send := func(v any) { _ = json.NewEncoder(os.Stdout).Encode(v) }
	update := func(u map[string]any) {
		send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "fixture", "update": u}})
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg struct {
			ID     any
			Method string
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			os.Exit(2)
		}
		result := map[string]any{}
		switch msg.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}}
		case "session/new":
			result["sessionId"] = "fixture"
		case "session/prompt":
			update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "agent-call-id", "title": "agent-title",
				"kind": "read", "status": "in_progress", "rawInput": map[string]any{"token": "agent-input"}})
			for deadline := time.Now().Add(5 * time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(release); err == nil {
					break
				}
				if _, err := os.Stat(filepath.Dir(release)); err != nil {
					break
				}
			}
			update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "agent-call-id",
				"status": "completed", "rawOutput": map[string]any{"text": "agent-output"}})
			update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "done"}})
			result["stopReason"] = "end_turn"
		}
		send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
	}
	os.Exit(0)
}

// TestStreamingToolProgress proves Spec 111 "Tool progress" with a real ACP
// agent: with stream_progress, the stream of an A2A run carries the status of
// the agent's running tool call as the SDK converts it, and nothing else of
// the call.
func TestStreamingToolProgress(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	require.NoError(t, err)
	release := filepath.Join(t.TempDir(), "release")
	home := newHome(t)
	writeFile(t, home, "dags/agent.yaml", fmt.Sprintf(`harnesses:
  fixture:
    protocol: acp
    binary: %q
    prefix_args: ["-test.run=^TestACPToolFixture$", "--", "--acp-tool-fixture", %q]
steps:
  - action: harness.run
    with:
      provider: fixture
      prompt: hello
`, binary, release))
	writeFile(t, home, "dags/a2a/agent.yaml", "dag: agent\nstream_progress: true\n")
	// The stream must outlast the start of the run and of its agent.
	in := startIn(t, home, true, "DAGU_A2A_MAX_WAIT="+harness.WaitTimeout(t).String())
	in.login(t)
	key := in.key(t, "agent", "a2a")

	stream := in.stream(t, "agent", key, "SendStreamingMessage", message("m1", map[string]any{}))
	var progress json.RawMessage
	for progress == nil {
		ev, ok := stream.next(t)
		require.True(t, ok, "the stream ended before the tool progress: %s", stream.raw.String())
		require.Nil(t, ev.Error, stream.raw.String())
		if raw := ev.Result["statusUpdate"]; strings.Contains(string(raw), "toolCall") {
			progress = raw
		}
	}
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	rest := stream.rest(t)

	var update struct {
		Status struct {
			State   string `json:"state"`
			Message struct {
				Parts []json.RawMessage `json:"parts"`
			} `json:"message"`
		} `json:"status"`
	}
	require.NoError(t, json.Unmarshal(progress, &update))
	require.Equal(t, "TASK_STATE_WORKING", update.Status.State)
	parts := update.Status.Message.Parts
	require.Len(t, parts, 2)
	require.JSONEq(t, `{"text":"Running read"}`, string(parts[0]))
	var call struct {
		Data struct {
			ToolCall struct {
				ID string `json:"id"`
			} `json:"toolCall"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(parts[1], &call))
	require.JSONEq(t, fmt.Sprintf(`{"data":{"toolCall":{"id":%q,"title":"read","kind":"read","status":"in_progress"}}}`, call.Data.ToolCall.ID), string(parts[1]))
	require.NotEmpty(t, rest)
	require.Contains(t, string(rest[len(rest)-1].Result["statusUpdate"]), "TASK_STATE_COMPLETED")
	for _, agentValue := range []string{"agent-call-id", "agent-title", "agent-input", "agent-output"} {
		require.NotContains(t, stream.raw.String(), agentValue)
	}
}
