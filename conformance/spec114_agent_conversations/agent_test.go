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

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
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
	// The CLI writes the conversation below projects of its config
	// directory, in the home or the temporary folder.
	for _, dir := range []string{envValue(env, "HOME"), envValue(env, "TMPDIR")} {
		require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err == nil && slices.Contains([]string{"projects", "session-env", "file-history"}, d.Name()) {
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
		Workspace: namespace.DefaultName, Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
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
