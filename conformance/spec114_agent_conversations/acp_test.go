// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec114_agent_conversations_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/require"
)

const acpHarnesses = `working_dir: .
harnesses:
  opencode:
    protocol: acp
    binary: opencode
    prefix_args: ["acp"]
`

// An ACP agent holds a chat and a named conversation in both actions, and
// the combinations that it cannot hold fail before any prompt.
func TestACPConversationValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, steps, wantError string
	}{
		{"example", `
steps:
  - id: plan
    action: harness.run
    with: { provider: opencode, prompt: Plan., chat: true, conversation: main }
  - id: implement
    action: agent.run
    depends: [plan]
    with: { provider: opencode, prompt: Implement., conversation: main }
`, ""},
		{"session", `
steps:
  - action: harness.run
    with: { provider: opencode, prompt: Hi., chat: true, session: abc }
`, "session is not valid"},
		{"ask_user", `
steps:
  - action: harness.run
    with: { provider: opencode, prompt: Hi., ask_user: true }
`, "ask_user is not valid"},
		{"unordered", `
steps:
  - { id: a, action: harness.run, with: { provider: opencode, prompt: A., conversation: main } }
  - { id: b, action: harness.run, with: { provider: opencode, prompt: B., conversation: main } }
`, "could run at once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			dagu.WriteFile("acp.yaml", acpHarnesses+tc.steps)
			result := dagu.Run("validate", "acp.yaml")
			if tc.wantError == "" {
				result.ExpectExitCode(0)
				return
			}
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.wantError)
		})
	}
}

// fakeACPAgent is an ACP agent that keeps its sessions in the files of its
// working directory, so a fresh process loads what an earlier one created.
// With the argument crash-once it dies on its first prompt, and while the file
// dying exists, on each one. While the file hanging exists, it does not answer a
// prompt, and while the file broken exists, it does not speak the protocol of Dagu.
const fakeACPAgent = `#!/usr/bin/env python3
import json, os, sys, time

crash = len(sys.argv) > 1 and sys.argv[1] == "crash-once"

def log(name, text):
    with open(name, "a", newline="\n") as f:
        f.write(text + "\n")

def send(value):
    sys.stdout.write(json.dumps(value) + "\n")
    sys.stdout.flush()

sid = "conformance-session"
for line in sys.stdin:
    msg = json.loads(line)
    method, ident, params = msg.get("method"), msg.get("id"), msg.get("params", {})
    if method == "initialize":
        version = 999 if os.path.exists("broken") else 1
        send({"jsonrpc": "2.0", "id": ident, "result": {"protocolVersion": version, "agentCapabilities": {"loadSession": True}}})
    elif method == "session/new":
        log("new.log", "new")
        open("session", "w").write(sid)
        send({"jsonrpc": "2.0", "id": ident, "result": {"sessionId": sid}})
    elif method == "session/load":
        log("load.log", params.get("sessionId", ""))
        if not os.path.exists("session"):
            send({"jsonrpc": "2.0", "id": ident, "error": {"code": -32002, "message": "no session"}})
            continue
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "replayed history"}}}})
        send({"jsonrpc": "2.0", "id": ident, "result": {}})
    elif method == "session/prompt":
        text = params["prompt"][0]["text"]
        log("prompts.log", text)
        if os.path.exists("dying") or crash and not os.path.exists("crashed"):
            open("crashed", "w").close()
            os._exit(7)
        while os.path.exists("hanging"):
            time.sleep(0.05)
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "answer to " + text}}}})
        send({"jsonrpc": "2.0", "id": ident, "result": {"stopReason": "end_turn"}})
`

// fakeACPPython returns the interpreter that runs the fake agent, or skips the
// test; the script is no executable that every system starts.
func fakeACPPython(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"python3", "python"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		// A "python" can be Python 2, which the fake agent does not run on.
		if exec.Command(path, "-c", "import sys; sys.exit(sys.version_info[0] != 3)").Run() == nil {
			return path
		}
	}
	t.Skip("the fake ACP agent needs python3")
	return ""
}

func acpConversationDAG(python, args string) string {
	if args != "" {
		args = ", " + args
	}
	return fmt.Sprintf(`working_dir: .
harnesses:
  fake:
    protocol: acp
    binary: %q
    prefix_args: ["fake-acp.py"%s]
steps:
  - id: first
    action: harness.run
    output: FIRST
    with: { provider: fake, prompt: one, conversation: main }
  - id: second
    action: harness.run
    depends: [first]
    output: SECOND
    with: { provider: fake, prompt: two, conversation: main }
  - id: check
    depends: [second]
    command: printf '%%s' "$SECOND" > second.out
`, python, args)
}

// Two ordered steps of one conversation use fresh agent processes: the first
// creates the session and the second loads it, and its output holds none of
// the replayed history.
func TestACPConversationContinues(t *testing.T) {
	t.Parallel()
	python := fakeACPPython(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("fake-acp.py", fakeACPAgent)
	dagu.WriteFile("acp.yaml", acpConversationDAG(python, ""))
	dagu.Run("start", "--run-id=spec114-acp", "acp.yaml").ExpectExitCode(0)

	dagu.ExpectFileContent("new.log", "new\n")
	dagu.ExpectFileContent("load.log", "conformance-session\n")
	dagu.ExpectFileContent("prompts.log", "one\ntwo\n")
	dagu.ExpectFileContent("second.out", "answer to two")
}

// A step whose agent died after its prompt marker fails, and its retry policy
// does not send the prompt again. A person who retries the run does.
func TestACPConversationCrashNoReplay(t *testing.T) {
	t.Parallel()
	python := fakeACPPython(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("fake-acp.py", fakeACPAgent)
	dag := strings.Replace(acpConversationDAG(python, `"crash-once"`), "steps:\n  - id: first", "steps:\n  - id: first\n    retry_policy: { limit: 2, interval_sec: 0 }", 1)
	dagu.WriteFile("acp.yaml", dag)
	env := sharedEnv(t)

	dagu.RunWithEnv(env, "start", "--run-id=spec114-acp-crash", "acp.yaml").ExpectNonZeroExitCode()
	dagu.ExpectFileContent("prompts.log", "one\n")

	dagu.RunWithEnv(env, "retry", "--run-id=spec114-acp-crash", "acp.yaml").ExpectExitCode(0)
	dagu.ExpectFileContent("new.log", "new\n")
	dagu.ExpectFileContent("prompts.log", "one\none\ntwo\n")
}

// A person who retries a run whose process died during the prompt of a
// conversation, here in a child run, decides to send the prompt again: the first
// retry does.
func TestACPConversationProcessDied(t *testing.T) {
	t.Parallel()
	python := fakeACPPython(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("fake-acp.py", fakeACPAgent)
	dagu.WriteFile("acp.yaml", "steps:\n  - action: dag.run\n    with: { dag: child }\n---\nname: child\n"+acpConversationDAG(python, ""))
	env := append(sharedEnv(t), "DAGU_PROC_HEARTBEAT_INTERVAL=1s", "DAGU_PROC_STALE_THRESHOLD=4s",
		"DAGU_SCHEDULER_ZOMBIE_DETECTION_INTERVAL=1s", "DAGU_SCHEDULER_PORT=0")
	const runID = "spec114-acp-died"

	dagu.WriteFile("hanging", "")
	run := dagu.StartWithEnv(env, "start", "--run-id="+runID, "acp.yaml")
	waitForFile(t, dagu.ProjectPath("prompts.log"))
	run.Kill()
	require.NoError(t, os.Remove(dagu.ProjectPath("hanging")))

	// The scheduler finds that the process is gone.
	scheduler := dagu.StartWithEnv(env, "scheduler", "--dags="+dagu.ProjectPath("."))
	dagu.WaitForStatus(env, runID, "acp.yaml", "Failed")
	scheduler.Kill()

	dagu.RunWithEnv(env, "retry", "--run-id="+runID, "acp.yaml").ExpectExitCode(0)
	dagu.ExpectFileContent("prompts.log", "one\none\ntwo\n")
}

// acpChatDAG has a chat step of the agent that binary runs with args, and a
// step that writes the output and the stdout of the chat to after.out.
func acpChatDAG(binary, args string) string {
	return fmt.Sprintf(`working_dir: .
harnesses:
  fake: { protocol: acp, binary: %q, prefix_args: [%s] }
steps:
  - id: plan
    action: harness.run
    output: RESULT
    with: { provider: fake, prompt: one, chat: true }
  - id: after
    depends: [plan]
    command: printf '%%s|%%s' "$RESULT" "$(cat "${plan.stdout}")" > after.out
`, binary, args)
}

// A message that the agent cannot answer leaves the chat waiting: send fails
// with the reason in place of an earlier reply, show repeats it, and the next
// message goes through.
func TestACPChatFailedMessage(t *testing.T) {
	t.Parallel()
	python := fakeACPPython(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("fake-acp.py", fakeACPAgent)
	dagu.WriteFile("acp.yaml", acpChatDAG(python, `"fake-acp.py"`))
	env := sharedEnv(t)
	chat := func(action string, args ...string) *harness.Result {
		return dagu.RunWithEnv(env, append([]string{"chat", action, "--run-id=spec114-acp-chat", "--step=plan", "acp.yaml"}, args...)...)
	}
	dagu.RunWithEnv(env, "start", "--run-id=spec114-acp-chat", "acp.yaml").ExpectExitCode(0)

	dagu.WriteFile("broken", "")
	sent := chat("send", "two")
	sent.ExpectNonZeroExitCode()
	sent.ExpectStdout("Step plan waits for a message.\n")
	sent.ExpectStderrContains("unsupported protocol version 999")
	shown := chat("show")
	shown.ExpectExitCode(0)
	shown.ExpectStdout("user:\none\n\nassistant:\nanswer to one\n\nThe last turn failed: harness: ACP: unsupported protocol version 999\nStep plan waits for a message.\n")

	if err := os.Remove(dagu.ProjectPath("broken")); err != nil {
		t.Fatal(err)
	}
	sent = chat("send", "two")
	sent.ExpectExitCode(0)
	sent.ExpectStdout("assistant:\nanswer to two\n\nStep plan waits for a message.\n")
	dagu.ExpectFileContent("prompts.log", "one\ntwo\n")
}

// A run that is stopped while its chat waits, after a reply or after a failed
// message, waits again when a person retries it. The agent gets no prompt again,
// and the next message goes through.
func TestACPChatStoppedWhileWaiting(t *testing.T) {
	t.Parallel()
	python := fakeACPPython(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("fake-acp.py", fakeACPAgent)
	dagu.WriteFile("acp.yaml", acpChatDAG(python, `"fake-acp.py"`))
	env := sharedEnv(t)
	const runID = "--run-id=spec114-acp-stop"
	stopAndRetry := func() {
		dagu.RunWithEnv(env, "stop", runID, "acp.yaml").ExpectExitCode(0)
		dagu.RunWithEnv(env, "retry", runID, "acp.yaml").ExpectExitCode(0)
		dagu.ExpectFileContent("prompts.log", "one\n")
	}
	dagu.RunWithEnv(env, "start", runID, "acp.yaml").ExpectExitCode(0)
	stopAndRetry()

	dagu.WriteFile("broken", "")
	dagu.RunWithEnv(env, "chat", "send", runID, "--step=plan", "acp.yaml", "two").ExpectNonZeroExitCode()
	stopAndRetry()
	shown := dagu.RunWithEnv(env, "chat", "show", runID, "--step=plan", "acp.yaml")
	shown.ExpectStdout("user:\none\n\nassistant:\nanswer to one\n\nThe last turn failed: harness: ACP: unsupported protocol version 999\nStep plan waits for a message.\n")

	if err := os.Remove(dagu.ProjectPath("broken")); err != nil {
		t.Fatal(err)
	}
	dagu.RunWithEnv(env, "chat", "send", runID, "--step=plan", "acp.yaml", "two").ExpectExitCode(0)
	dagu.ExpectFileContent("prompts.log", "one\ntwo\n")
	dagu.RunWithEnv(env, "chat", "end", runID, "--step=plan", "acp.yaml").ExpectExitCode(0)
	dagu.ExpectFileContent("after.out", "answer to two|answer to two")
}

// An agent that is gone when a message arrives does not cost the chat: it
// waits, and ends with the result of its last reply.
func TestACPChatAgentGone(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the agent is a script that its first line runs")
	}
	fakeACPPython(t)

	dagu := harness.NewRunner(t)
	dagu.WriteExecutable("agent", fakeACPAgent)
	agent := dagu.ProjectPath("agent")
	dagu.WriteFile("acp.yaml", acpChatDAG(agent, ""))
	env := sharedEnv(t)
	dagu.RunWithEnv(env, "start", "--run-id=spec114-acp-gone", "acp.yaml").ExpectExitCode(0)

	if err := os.Remove(agent); err != nil {
		t.Fatal(err)
	}
	dagu.RunWithEnv(env, "chat", "send", "--run-id=spec114-acp-gone", "--step=plan", "acp.yaml", "two").ExpectNonZeroExitCode()
	dagu.RunWithEnv(env, "chat", "end", "--run-id=spec114-acp-gone", "--step=plan", "acp.yaml").ExpectExitCode(0)
	dagu.ExpectFileContent("after.out", "answer to one|answer to one")
}

// A person can end a chat whose last message the agent may have seen, and a
// later step of the conversation then sends its own prompt.
func TestACPChatEndAfterUncertainMessage(t *testing.T) {
	t.Parallel()
	python := fakeACPPython(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("fake-acp.py", fakeACPAgent)
	dagu.WriteFile("acp.yaml", fmt.Sprintf(`working_dir: .
harnesses:
  fake: { protocol: acp, binary: %q, prefix_args: ["fake-acp.py"] }
steps:
  - id: plan
    action: harness.run
    with: { provider: fake, prompt: one, chat: true, conversation: main }
  - id: implement
    depends: [plan]
    action: harness.run
    with: { provider: fake, prompt: three, conversation: main }
`, python))
	env := sharedEnv(t)
	dagu.RunWithEnv(env, "start", "--run-id=spec114-acp-end", "acp.yaml").ExpectExitCode(0)

	dagu.WriteFile("dying", "")
	dagu.RunWithEnv(env, "chat", "send", "--run-id=spec114-acp-end", "--step=plan", "acp.yaml", "two").ExpectNonZeroExitCode()
	if err := os.Remove(dagu.ProjectPath("dying")); err != nil {
		t.Fatal(err)
	}
	dagu.RunWithEnv(env, "chat", "end", "--run-id=spec114-acp-end", "--step=plan", "acp.yaml").ExpectExitCode(0)
	dagu.ExpectFileContent("prompts.log", "one\ntwo\nthree\n")
}

// A push-back after a message that the agent may have seen reaches the agent.
func TestACPChatPushBackAfterUncertainMessage(t *testing.T) {
	t.Parallel()
	python := fakeACPPython(t)

	const dag, file, runID = "spec114_acp_push_back", "spec114_acp_push_back.yaml", "spec114-acp-push-back"
	dagu := harness.NewRunner(t)
	dagu.WriteFile("fake-acp.py", fakeACPAgent)
	dagu.WriteFile(file, fmt.Sprintf(`name: %s
working_dir: .
harnesses:
  fake: { protocol: acp, binary: %q, prefix_args: ["fake-acp.py"] }
steps:
  - id: plan
    action: harness.run
    with: { provider: fake, prompt: one, chat: true }
    approval: { prompt: Proceed?, input: [FEEDBACK] }
`, dag, python))
	env := sharedEnv(t)
	step := startServer(t, dagu, env).step(dag, runID, "plan")
	dagu.RunWithEnv(env, "start", "--run-id="+runID, file).ExpectExitCode(0)

	dagu.WriteFile("dying", "")
	dagu.RunWithEnv(env, "chat", "send", "--run-id="+runID, "--step=plan", file, "two").ExpectNonZeroExitCode()
	if err := os.Remove(dagu.ProjectPath("dying")); err != nil {
		t.Fatal(err)
	}
	step.post(t, "end-chat", nil).expect(t, http.StatusOK)
	step.post(t, "push-back", map[string]any{"inputs": map[string]string{"FEEDBACK": "cheaper"}}).expect(t, http.StatusOK)
	harness.WaitForFileContent(t, dagu.ProjectPath("prompts.log"),
		"one\ntwo\none\n\n## Push-back Context\n\nPush-back iteration: 1\n\nReviewer feedback:\n- FEEDBACK: cheaper\n")
	dagu.WaitForStatus(env, runID, file, "Waiting")
}

// The first turn of a chat fails its step as any step, also in a conversation
// that an earlier step started, and a retry sends its prompt.
func TestACPChatFirstTurnInUsedConversation(t *testing.T) {
	t.Parallel()
	python := fakeACPPython(t)

	dagu := harness.NewRunner(t)
	dagu.WriteFile("fake-acp.py", fakeACPAgent)
	dagu.WriteFile("acp.yaml", fmt.Sprintf(`working_dir: .
harnesses:
  fake: { protocol: acp, binary: %q, prefix_args: ["fake-acp.py"] }
steps:
  - id: implement
    action: harness.run
    with: { provider: fake, prompt: one, conversation: main }
  - id: break
    depends: [implement]
    command: printf '' > broken
  - id: review
    depends: [break]
    action: harness.run
    with: { provider: fake, prompt: two, chat: true, conversation: main }
`, python))
	env := sharedEnv(t)

	dagu.RunWithEnv(env, "start", "--run-id=spec114-acp-first", "acp.yaml").ExpectNonZeroExitCode()
	dagu.ExpectFileContent("prompts.log", "one\n")

	if err := os.Remove(dagu.ProjectPath("broken")); err != nil {
		t.Fatal(err)
	}
	dagu.RunWithEnv(env, "retry", "--run-id=spec114-acp-first", "acp.yaml").ExpectExitCode(0)
	dagu.ExpectFileContent("prompts.log", "one\ntwo\n")
}
