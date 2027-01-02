// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec114_agent_conversations_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
)

const (
	agentFile = "agent.yaml"
	agentDAG  = "spec114_agent"
)

// An agent.run chat step holds a conversation of the fake claude: its
// first turn starts the session, and a message resumes it with the files of
// the turns before. A stopped turn keeps nothing, so the retry runs it again
// from the head. The messages of the step are the kept turns, and no file of the
// conversation stays where the CLI wrote it.
func TestAgentChatStep(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := agentEnv(t, dagu)
	marks := t.TempDir()
	dagu.WriteFile(agentFile, fmt.Sprintf(`name: %s
working_dir: .
llm: { connection: anthropic-main, model: claude-sonnet-4-6 }
env:
  - MARK_DIR=%s
steps:
  - id: plan
    action: agent.run
    output: PLAN
    with:
      provider: claude
      prompt: Propose a plan.
      chat: true
  - id: after
    depends: [plan]
    run: printf '%%s\n' "${PLAN}"
    stdout: after.txt
`, agentDAG, filepath.ToSlash(marks)))
	api := startServer(t, dagu, env)
	const runID = "spec114-agent"
	step := api.step(agentDAG, runID, "plan")

	dagu.RunWithEnv(env, "start", "--run-id="+runID, agentFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, agentFile, "Waiting")

	step.post(t, "messages", map[string]string{"message": "hang"}).expect(t, http.StatusOK)
	waitForFile(t, filepath.Join(marks, "hanging"))
	dagu.RunWithEnv(env, "stop", "--run-id="+runID, agentFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, agentFile, "Aborted")

	dagu.RunWithEnv(env, "retry", "--run-id="+runID, agentFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, agentFile, "Waiting")
	step.post(t, "messages", map[string]string{"message": "Ship it."}).expect(t, http.StatusOK)
	// The turn is kept before the step waits again.
	waitForMessages(t, step, 6)
	dagu.WaitForStatus(env, runID, agentFile, "Waiting")
	step.post(t, "end-chat", nil).expect(t, http.StatusOK)
	dagu.WaitForStatus(env, runID, agentFile, "Succeeded")
	dagu.ExpectTextFileContent("after.txt", "reply 3\n")

	require.Equal(t, []chatMessage{
		user("Propose a plan."), assistant("reply 1"),
		user("hang"), assistant("reply 2"),
		user("Ship it."), assistant("reply 3"),
	}, readMessages(t, step))
	expectNoConversationState(t, env)
}

// The process of a run that is killed during its turns leaves their files
// where the CLI reads them, in ~/.claude and in the private folder of an
// attempt. The next dagu start on the host removes them.
func TestKilledTurnFiles(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := agentEnv(t, dagu)
	own, attempt := t.TempDir(), t.TempDir()
	dagu.WriteFile(agentFile, fmt.Sprintf(`name: %s
type: graph
working_dir: .
llm: { connection: anthropic-main, model: claude-sonnet-4-6 }
steps:
  - id: own
    action: harness.run
    env: { MARK_DIR: %q }
    with: { provider: claude, prompt: hang, chat: true }
  - id: attempt
    action: agent.run
    env: { MARK_DIR: %q }
    with: { provider: claude, prompt: hang, chat: true }
`, agentDAG, filepath.ToSlash(own), filepath.ToSlash(attempt)))
	dagu.WriteFile("next.yaml", "steps:\n  - run: echo next\n")
	transcripts := func() []string {
		var paths []string
		for _, pattern := range []string{
			filepath.Join(envValue(env, "HOME"), ".claude", "projects", "*", "*.jsonl"),
			filepath.Join(envValue(env, "TMPDIR"), "*", "projects", "*", "*.jsonl"),
		} {
			found, err := filepath.Glob(pattern)
			require.NoError(t, err)
			paths = append(paths, found...)
		}
		return paths
	}

	run := dagu.StartWithEnv(env, "start", agentFile)
	waitForFile(t, filepath.Join(own, "hanging"))
	waitForFile(t, filepath.Join(attempt, "hanging"))
	run.Kill()
	require.Len(t, transcripts(), 2)

	// The CLIs end shortly after the process of their run. A start before
	// that leaves their files to the next one.
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		dagu.RunWithEnv(env, "start", "next.yaml").ExpectExitCode(0)
		if len(transcripts()) == 0 || time.Now().After(deadline) {
			break
		}
	}
	expectNoConversationState(t, env)
}

// Steps that name a conversation continue it: a harness.run step after the
// agent.run chat step plan, and an agent.run step of a child DAG-run, resume
// the session of claude with the transcript of the turns before, so the
// fake counts them. The messages of any of the steps, and dagu chat show,
// are the turns of the whole conversation, each with the step that ran it.
func TestConversationAcrossSteps(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := agentEnv(t, dagu)
	const connection = `llm: { connection: anthropic-main, model: claude-sonnet-4-6 }`
	dagu.WriteFile(agentFile, fmt.Sprintf(`name: %[1]s
working_dir: .
%[2]s
steps:
  - id: plan
    action: agent.run
    with: { provider: claude, prompt: Propose a plan., chat: true, conversation: main }
  - id: implement
    action: harness.run
    depends: [plan]
    with: { provider: claude, prompt: Implement the plan., conversation: main }
  - id: call
    action: dag.run
    depends: [implement]
    with: { dag: spec114_review }
---
name: spec114_review
%[2]s
steps:
  - id: review
    action: agent.run
    with: { provider: claude, prompt: Review the change., conversation: main }
`, agentDAG, connection))
	api := startServer(t, dagu, env)
	const runID = "spec114-across"

	dagu.RunWithEnv(env, "start", "--run-id="+runID, agentFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, agentFile, "Waiting")
	api.step(agentDAG, runID, "plan").post(t, "end-chat", nil).expect(t, http.StatusOK)
	dagu.WaitForStatus(env, runID, agentFile, "Succeeded")

	var read struct {
		Messages []struct {
			Role     string `json:"role"`
			Content  string `json:"content"`
			Metadata struct {
				Step string `json:"step"`
			} `json:"metadata"`
		} `json:"messages"`
	}
	api.step(agentDAG, runID, "implement").get(t, "messages").expect(t, http.StatusOK).decode(t, &read)
	var turns []string
	for _, message := range read.Messages {
		turns = append(turns, message.Metadata.Step+" "+message.Role)
	}
	require.Equal(t, []string{
		"plan user", "plan assistant", "implement user", "implement assistant", "review user", "review assistant",
	}, turns)
	require.Equal(t, "Implement the plan.", read.Messages[2].Content)
	// The reply of harness.run is the stdout of the step, line end included.
	require.Equal(t, "reply 2\n", read.Messages[3].Content)
	require.Equal(t, "reply 3", read.Messages[5].Content)
	show := dagu.RunWithEnv(env, "chat", "show", "--run-id="+runID, "--step=implement", agentFile)
	show.ExpectExitCode(0)
	show.ExpectStdout("user:\nPropose a plan.\n\nassistant:\nreply 1\n\nuser:\nImplement the plan.\n\nassistant:\n" +
		"reply 2\n\nuser:\nReview the change.\n\nassistant:\nreply 3\n\nStep implement is succeeded.\n")
	expectNoConversationState(t, env)
}

func TestRelativeClaudeConfig(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	env := agentEnv(t, dagu)
	dagu.WriteFile(agentFile, `name: relative_config
working_dir: work
env:
  - CLAUDE_CONFIG_DIR=conf
steps:
  - id: plan
    action: harness.run
    with: { provider: claude, prompt: Plan the work., conversation: main }
  - id: review
    action: harness.run
    depends: [plan]
    with: { provider: claude, prompt: Review the plan., conversation: main }
`)
	const runID = "spec114-relative"
	dagu.RunWithEnv(env, "start", "--run-id="+runID, agentFile).ExpectExitCode(0)
	show := dagu.RunWithEnv(env, "chat", "show", "--run-id="+runID, "--step=review", agentFile)
	show.ExpectExitCode(0)
	require.Contains(t, show.Stdout(), "reply 2")
	_, err := os.Stat(dagu.ProjectPath("work/conf/projects"))
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// The steps of one conversation share a provider and are ordered.
func TestConversationConfig(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		steps   string
		message string
	}{
		{"providers", `
  - id: plan
    action: agent.run
    with: { provider: claude, prompt: Plan., conversation: main }
  - id: implement
    action: agent.run
    depends: [plan]
    with: { provider: codex, prompt: Implement., conversation: main }
`, `name the conversation "main" with the providers "claude" and "codex"`},
		{"unordered", `
  - id: plan
    action: agent.run
    with: { provider: claude, prompt: Plan., conversation: main }
  - id: implement
    action: harness.run
    with: { provider: claude, prompt: Implement., conversation: main }
`, `steps "plan" and "implement" name the conversation "main" and could run at once`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			dagu.WriteFile(agentFile, "type: graph\nllm: { connection: anthropic-main, model: claude-sonnet-4-6 }\nsteps:"+tc.steps)
			result := dagu.Run("validate", agentFile)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.message)
		})
	}
}

// expectNoConversationState fails when an entry of a conversation stays
// where a CLI of the environment env wrote it: below projects, session-env,
// or file-history of its config directory, in the home or the temporary
// folder. Only the folders session-env and file-history of the user's own
// config directory of claude may stay, empty, since the CLI makes them for
// every session.
func expectNoConversationState(t *testing.T, env []string) {
	t.Helper()
	home := envValue(env, "HOME")
	cliOwn := map[string]bool{
		filepath.Join(home, ".claude", "session-env"):  true,
		filepath.Join(home, ".claude", "file-history"): true,
	}
	held := func(path string) bool {
		return slices.ContainsFunc(strings.Split(filepath.ToSlash(path), "/"), func(name string) bool {
			return slices.Contains([]string{"projects", "session-env", "file-history"}, name)
		})
	}
	for _, dir := range []string{home, envValue(env, "TMPDIR")} {
		require.NoError(t, filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
			if err == nil && held(path) && !cliOwn[path] {
				t.Errorf("the state of a conversation stays at %s", path)
			}
			return err
		}))
	}
}

// dagu chat talks with an agent.run chat step with no server: send prints
// the reply of the turn it ran, and show prints the kept turns.
func TestAgentChatCommand(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := agentEnv(t, dagu)
	dagu.WriteFile(agentFile, fmt.Sprintf(`name: %s
working_dir: .
llm: { connection: anthropic-main, model: claude-sonnet-4-6 }
steps:
  - id: plan
    action: agent.run
    with:
      provider: claude
      prompt: Propose a plan.
      chat: true
`, agentDAG))
	const runID = "spec114-agent-cli"
	chat := func(args ...string) *harness.Result {
		return dagu.RunWithEnv(env, append([]string{"chat"}, args...)...)
	}

	dagu.RunWithEnv(env, "start", "--run-id="+runID, agentFile).ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, agentFile, "Waiting")

	send := chat("send", "--run-id="+runID, "--step=plan", agentFile, "Ship it.")
	send.ExpectExitCode(0)
	send.ExpectStdout("assistant:\nreply 2\n\nStep plan waits for a message.\n")
	show := chat("show", "--run-id="+runID, "--step=plan", agentFile)
	show.ExpectExitCode(0)
	show.ExpectStdout("user:\nPropose a plan.\n\nassistant:\nreply 1\n\n" +
		"user:\nShip it.\n\nassistant:\nreply 2\n\nStep plan waits for a message.\n")
}

// agentEnv returns the environment of dagu for a project with the fake
// claude first in PATH and the model connection anthropic-main, which the
// fake never calls. HOME and the temporary folder are the test's own.
func agentEnv(t *testing.T, dagu *harness.Runner) []string {
	t.Helper()
	home, tmp := t.TempDir(), t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(home, "dagu", "data")}}
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	ctx := context.Background()
	endpoints := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: "http://127.0.0.1:9", Auth: connection.AuthXAPIKey},
	}
	conn, err := store.Create(ctx, &connection.Connection{
		Namespace: namespace.DefaultName, Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "custom", Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: "sk-ant-conformance-key", Endpoints: endpoints}
		return nil
	})
	require.NoError(t, err)

	bin := dagu.ProjectPath("bin")
	binary := filepath.Join(bin, "claude")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	output, err := exec.Command("go", "build", "-o", binary, "./testdata/claude").CombinedOutput()
	require.NoError(t, err, "build the fake claude: %s", output)
	return []string{
		"DAGU_HOME=" + filepath.Join(home, "dagu"), "DAGU_DATA_DIR=" + cfg.Paths.DataDir, "DAGU_EXPERIMENTAL_CONNECTIONS=true",
		"HOME=" + home, "USERPROFILE=" + home, "TMPDIR=" + tmp, "TEMP=" + tmp, "TMP=" + tmp,
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
}

func envValue(env []string, key string) string {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, key+"="); ok {
			return value
		}
	}
	return ""
}

// waitForFile waits until path exists.
func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		_, err := os.Stat(path)
		if err == nil {
			return
		}
		require.True(t, errors.Is(err, fs.ErrNotExist), "%v", err)
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear", path)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// readMessages returns the messages of the step.
func readMessages(t *testing.T, step stepAPI) []chatMessage {
	t.Helper()
	var read struct {
		Messages []chatMessage `json:"messages"`
	}
	step.get(t, "messages").expect(t, http.StatusOK).decode(t, &read)
	return read.Messages
}

// waitForMessages waits until the step has n messages.
func waitForMessages(t *testing.T, step stepAPI, n int) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for len(readMessages(t, step)) < n {
		if time.Now().After(deadline) {
			t.Fatalf("the step did not reach %d messages", n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
