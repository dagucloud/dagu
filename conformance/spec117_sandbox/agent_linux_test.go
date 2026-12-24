// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec117_sandbox_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	// downloadLine starts the line of a step's log about the download of a
	// build of a CLI.
	downloadLine = "Dagu downloads "
	// buildsTimeout is the budget of a run that pulls node:26 and downloads
	// four builds of CLIs, about 1.3 GB in all.
	buildsTimeout = 8 * time.Minute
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
// sandbox. A CLI without a sign-in names the command that opens a shell in
// the sandbox and the variable of its key. A CLI that is not in the
// sandbox, with no build that Dagu knows, fails the step and is named. A
// timeout stops the CLI. The CLI reads the output of a failed repeat check,
// which it cannot change. A new working directory is made, also without
// excluded folders, which would make it.
func TestSandboxAgent(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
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
	require.Contains(t, signedOut.Error, `"dagu sandbox shell agents"`)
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
// codex and goose, and the build for musl to an image with musl. Each
// starts. goose run takes no --version, so goose shows its help instead.
func TestSandboxAgentBuilds(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu = h.dagu.WithCommandTimeout(buildsTimeout)
	steps := h.run(t, 0, "run_agent_builds.yaml")

	for name, output := range map[string]string{
		"claude":       "2.1.353 (Claude Code)",
		"claude_again": "2.1.353 (Claude Code)",
		"claude_musl":  "2.1.353 (Claude Code)",
		"codex":        "codex-cli-exec 0.180.0",
		"goose":        "Usage: goose run",
	} {
		s := steps[name]
		require.Equal(t, "succeeded", s.Status, "%s: %s", name, s.Error)
		require.Contains(t, s.Stdout, output, name)
	}
	require.Contains(t, steps["claude"].Stderr, downloadLine+"claude 2.1.353")
	require.NotContains(t, steps["claude_again"].Stderr, downloadLine)
	require.Contains(t, steps["claude_musl"].Stderr, downloadLine+"claude 2.1.353")
}
