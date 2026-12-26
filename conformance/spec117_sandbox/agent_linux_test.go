// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec117_sandbox_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

const (
	// downloadLine starts the line of a step's log about the download of a
	// build of a CLI.
	downloadLine = "Dagu downloads "
	// buildsTimeout is the budget of a run that pulls node:26 and downloads
	// the builds of CLIs of run_agent_builds.yaml, about 2 GB in all.
	buildsTimeout = 8 * time.Minute
	// node is the image with glibc of the run with the builds of CLIs.
	node = "mirror.gcr.io/library/node:26"
	// adminPassword is the password of the administrator of the server
	// whose terminal these tests open.
	adminPassword = "adminpass"
	// claudeSignInLink starts the link that the sign-in of claude shows.
	claudeSignInLink = "https://claude.ai/oauth/authorize?"
)

// claudeStub is a CLI of the provider claude: it tells how it ran, or fails
// as a CLI without a sign-in, or waits, or reads the output of the repeat
// check that the prompt names and tries to change it, by the prompt.
const claudeStub = `#!/bin/sh
prompt=$(cat)
case "$prompt" in
SIGNED_OUT) echo "Not logged in · Please run /login"; exit 1 ;;
SLEEP) exec sleep 60 ;;
REPEAT*)
	check=$(printf '%s\n' "$prompt" | sed -n 's/^.*Last output: //p')
	if [ -n "$check" ]; then
		echo "check: $(cat "$check")"
		{ true >> "$check"; } 2>/dev/null || echo "the check is read-only"
	fi
	exit 0 ;;
esac
echo "args: $*"
echo "IS_SANDBOX=$IS_SANDBOX"
echo "prompt: $prompt"
[ -e /etc/alpine-release ] && echo "in the sandbox"
[ -e /tmp/codex-ran ] && echo "after codex"
exit 0
`

// codexStub is a CLI of the provider codex that fails, and leaves a mark in
// the files of the sandbox.
const codexStub = `#!/bin/sh
touch /tmp/codex-ran
echo "codex failed" >&2
exit 3
`

// A harness.run step runs the CLI of its provider in its sandbox, with
// IS_SANDBOX and the option with which the CLI works without asking, unless
// the step sets an option of its own about it. A fallback runs in the same
// sandbox. A CLI without a sign-in names the command that signs it in for
// the namespace on this host, and the variable of its key. A CLI
// that is not in the sandbox, with no build that Dagu knows, fails the step
// and is named. A timeout stops the CLI. The CLI reads the output of a
// failed repeat check, which it cannot change. A new working directory is
// made, also without excluded folders, which would make it.
func TestSandboxAgent(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t, smallSandboxes)
	h.dagu.WriteExecutable("stubs/claude", claudeStub)
	h.dagu.WriteExecutable("stubs/codex", codexStub)

	steps := h.run(t, 1, "run_agent.yaml", "STUBS="+h.dagu.ProjectPath("stubs"))

	agent := steps["agent"]
	require.Equal(t, "succeeded", agent.Status, agent.Error)
	require.Contains(t, agent.Stdout, "--dangerously-skip-permissions")
	require.Contains(t, agent.Stdout, "IS_SANDBOX=1\n")
	require.Contains(t, agent.Stdout, "prompt: Fix the tests.\n")
	require.Contains(t, agent.Stdout, "in the sandbox\n")

	fallback := steps["fallback"]
	require.Equal(t, "succeeded", fallback.Status, fallback.Error)
	require.Contains(t, fallback.Stderr, "codex failed")
	require.Contains(t, fallback.Stdout, "after codex\n")

	own := steps["own_option"]
	require.Equal(t, "succeeded", own.Status, own.Error)
	require.Contains(t, own.Stdout, "--permission-mode plan")
	require.NotContains(t, own.Stdout, "--dangerously-skip-permissions")

	signedOut := steps["signed_out"]
	require.Equal(t, "failed", signedOut.Status)
	require.Contains(t, signedOut.Error, `sign it in with "dagu sandbox sign-in claude", or give the step its API key in ANTHROPIC_API_KEY`)
	require.Contains(t, signedOut.Error, "ANTHROPIC_API_KEY")

	missing := steps["missing"]
	require.Equal(t, "failed", missing.Status)
	require.Contains(t, missing.Error, `the CLI "omp" is not in the sandbox, and Dagu knows no Linux build of it`)

	timeout := steps["timeout"]
	require.Equal(t, "failed", timeout.Status)
	require.Contains(t, timeout.Error, "timed out")

	repeat := steps["repeat"]
	require.Equal(t, "succeeded", repeat.Status, repeat.Error)
	require.Contains(t, repeat.Stdout, "check: check-said-no\n")
	require.Contains(t, repeat.Stdout, "the check is read-only\n")

	newDir := steps["new_dir"]
	require.Equal(t, "succeeded", newDir.Status, newDir.Error)
	require.Contains(t, newDir.Stdout, "/new/dir\n")
}

// Dagu adds the vendor's build of a CLI that a sandbox lacks, once for the
// host: the build for glibc to an image with glibc, the static builds of
// codex and goose, and the build for musl to an image with musl. An entry of
// harnesses that names the program of such a CLI gets the build too. Each
// starts. goose run takes no --version, so goose shows its help instead.
// A shell of dagu sandbox shell, and one of the terminal of the UI, then
// finds the builds that fit its sandbox by their names, as a person who
// signs a CLI in types them, and downloads nothing. So does the sign-in of
// claude, with dagu sandbox sign-in and in the terminal of the UI, which
// shows the link of its page, ends with the person gone, and leaves no
// sandbox.
func TestSandboxAgentBuilds(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t, smallSandboxes)
	h.dagu = h.dagu.WithCommandTimeout(buildsTimeout)
	steps := h.run(t, 0, "run_agent_builds.yaml")

	for name, output := range map[string]string{
		"claude":        "2.1.353 (Claude Code)",
		"claude_again":  "2.1.353 (Claude Code)",
		"claude_custom": "2.1.353 (Claude Code)",
		"claude_musl":   "2.1.353 (Claude Code)",
		"codex":         "codex-cli-exec 0.180.0",
		"copilot":       "GitHub Copilot CLI 1.0.129",
		"goose":         "Usage: goose run",
		"opencode":      "2.6.7",
	} {
		s := steps[name]
		require.Equal(t, "succeeded", s.Status, "%s: %s", name, s.Error)
		require.Contains(t, s.Stdout, output, name)
	}
	require.Contains(t, steps["claude"].Stderr, downloadLine+"claude 2.1.353")
	require.NotContains(t, steps["claude_again"].Stderr, downloadLine)
	require.Contains(t, steps["claude_musl"].Stderr, downloadLine+"claude 2.1.353")

	for name, image := range map[string]string{"sign-in": node, "sign-in-musl": alpine} {
		shell := h.dagu.RunWithEnv(h.env, "sandbox", "shell", name, "--image", image, "--", "sh", "-c", "claude --version; codex --version")
		shell.ExpectExitCode(0)
		require.Contains(t, shell.Stdout(), "2.1.353 (Claude Code)", image)
		require.Contains(t, shell.Stdout(), "codex-cli 0.180.0", image)
		require.NotContains(t, shell.Stderr(), downloadLine, image)
	}
	shown := h.terminal(t, url.Values{"sandbox": {"sign-in-ui"}, "image": {node}}, "claude --version; codex --version; exit\r", "")
	require.Contains(t, shown, "2.1.353 (Claude Code)")
	require.Contains(t, shown, "codex-cli 0.180.0")
	require.NotContains(t, shown, downloadLine)

	signIn := h.dagu.StartWithEnv(h.env, "sandbox", "sign-in", "claude")
	awaitStdout(t, signIn, claudeSignInLink)
	signIn.Stop()
	require.NotContains(t, signIn.Output(), downloadLine)
	h.requireNoRunSandbox(t)
	shown = h.terminal(t, url.Values{"signIn": {"claude"}}, "", claudeSignInLink)
	require.NotContains(t, shown, downloadLine)
	h.requireNoRunSandbox(t)
}

// dagu sandbox shell downloads the build of a CLI that its sandbox lacks
// when its command is the program of the CLI, says so, and runs it, once for
// the host. Another command that runs the CLI, as a shell does, gets no
// build.
func TestSandboxShellBuild(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu = h.dagu.WithCommandTimeout(buildsTimeout)

	other := h.dagu.RunWithEnv(h.env, "sandbox", "shell", "sign-in", "--image", alpine, "--", "sh", "-c", "claude --version")
	other.ExpectExitCode(127)
	require.NotContains(t, other.Stderr(), downloadLine)

	first := h.dagu.RunWithEnv(h.env, "sandbox", "shell", "sign-in", "--", "claude", "--version")
	first.ExpectExitCode(0)
	require.Contains(t, first.Stdout(), "2.1.353 (Claude Code)")
	require.Contains(t, first.Stderr(), downloadLine+"claude 2.1.353")

	again := h.dagu.RunWithEnv(h.env, "sandbox", "shell", "sign-in", "--", "claude", "--version")
	again.ExpectExitCode(0)
	require.Contains(t, again.Stdout(), "2.1.353 (Claude Code)")
	require.NotContains(t, again.Stderr(), downloadLine)
}

// A build of a CLI counts in sandbox.max_disk. To make room, Dagu deletes
// no build that a shell holds, and deletes it as an image that no sandbox
// needs once the shell ended.
func TestSandboxBuildSpace(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu = h.dagu.WithCommandTimeout(buildsTimeout)
	// full is the environment of a command for which the host is full:
	// Dagu deletes all that it may, and still makes no sandbox.
	full := append(slices.Clone(h.env), "DAGU_SANDBOX_MAX_DISK=1MiB")

	first := h.dagu.RunWithEnv(h.env, "sandbox", "shell", "sign-in", "--image", alpine, "--", "claude", "--version")
	first.ExpectExitCode(0)
	require.Contains(t, first.Stderr(), downloadLine+"claude 2.1.353")

	held := h.dagu.StartWithEnv(h.env, "sandbox", "shell", "sign-in", "--", "sh", "-c", "echo ready; sleep 600")
	awaitStdout(t, held, "ready\n")
	other := h.dagu.RunWithEnv(full, "sandbox", "shell", "other", "--image", alpine, "--", "true")
	other.ExpectExitCode(1)
	other.ExpectStderrContains("sandbox.max_disk is 1MiB")
	kept := h.dagu.RunWithEnv(h.env, "sandbox", "shell", "sign-in", "--", "claude", "--version")
	kept.ExpectExitCode(0)
	require.NotContains(t, kept.Stderr(), downloadLine)
	held.Stop()

	h.dagu.RunWithEnv(full, "sandbox", "shell", "other", "--image", alpine, "--", "true").ExpectExitCode(1)
	gone := h.dagu.RunWithEnv(h.env, "sandbox", "shell", "sign-in", "--", "sh", "-c", "claude --version")
	gone.ExpectExitCode(127)
}

// terminal opens the terminal of the UI of a server of h with the
// parameters of query, such as the sandbox and the image of a shell, types
// input at the prompt of a shell unless it is empty, and returns what the
// terminal shows until it ends, or until it shows want unless want is
// empty. The server runs no shell on its host, which needs
// terminal.enabled.
func (h sandboxHost) terminal(t *testing.T, query url.Values, input, want string) string {
	t.Helper()
	port := harness.FreePort(t)
	server := h.dagu.StartWithEnv(append(slices.Clone(h.env),
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD="+adminPassword,
	), "server", "--host=127.0.0.1", "--port="+strconv.Itoa(port))
	defer server.Stop()
	api := fmt.Sprintf("127.0.0.1:%d/api/v1", port)
	ctx, cancel := context.WithTimeout(t.Context(), sandboxCommandTimeout)
	defer cancel()

	query.Set("token", login(ctx, t, server, "http://"+api))
	conn, resp, err := websocket.Dial(ctx, "ws://"+api+"/terminal/ws?"+query.Encode(), nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	var shown strings.Builder
	typed := input == ""
	for want == "" || !strings.Contains(shown.String(), want) {
		_, data, err := conn.Read(ctx)
		if err != nil {
			// The server closes the terminal once its command exited.
			require.NoError(t, ctx.Err(), shown.String())
			require.Empty(t, want, "the terminal ended before it showed it:\n%s", shown.String())
			return shown.String()
		}
		var msg struct{ Type, Data string }
		require.NoError(t, json.Unmarshal(data, &msg))
		require.Equal(t, "output", msg.Type, msg.Data)
		text, err := base64.StdEncoding.DecodeString(msg.Data)
		require.NoError(t, err)
		shown.Write(text)
		// Input before the prompt of the shell of root reaches no shell.
		if !typed && strings.HasSuffix(shown.String(), "# ") {
			payload, err := json.Marshal(map[string]string{"type": "input", "data": base64.StdEncoding.EncodeToString([]byte(input))})
			require.NoError(t, err)
			require.NoError(t, conn.Write(ctx, websocket.MessageText, payload))
			typed = true
		}
	}
	return shown.String()
}

// login returns a session token of the administrator of server, whose API
// is at api, once it answers.
func login(ctx context.Context, t *testing.T, server *harness.Process, api string) string {
	t.Helper()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, api+"/auth/login",
			strings.NewReader(`{"username":"admin","password":"`+adminPassword+`"}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			defer func() { _ = resp.Body.Close() }()
			require.Equal(t, http.StatusOK, resp.StatusCode)
			var answer struct{ Token string }
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&answer))
			return answer.Token
		}
		select {
		case <-server.Done():
			require.FailNow(t, "the server exited", server.FailureOutput())
		case <-ctx.Done():
			require.FailNow(t, "the server did not answer", "%v\n%s", err, server.Output())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// requireNoRunSandbox waits until the host of h holds no sandbox of a run,
// such as that of a sign-in, which Dagu deletes once its CLI ended.
func (h sandboxHost) requireNoRunSandbox(t *testing.T) {
	t.Helper()
	runs := filepath.Join(h.dataDir(), "sandboxes", "runs")
	require.Eventually(t, func() bool {
		left, err := os.ReadDir(runs)
		return err == nil && len(left) == 0
	}, ownerWait, 100*time.Millisecond, "a sandbox of a run is left on the host")
}
