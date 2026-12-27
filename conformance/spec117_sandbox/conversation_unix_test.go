// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// conversationStub is a CLI of the provider claude that keeps its sessions
// where claude does, and tells how many turns the session of its options had.
// It reads the skills that its prompt and its --add-dir name, connects to its
// MCP server, by which it asks the person when its prompt says so, and writes
// the event of a command. Its stdout starts with the event system/init, as the
// stream of claude does.
const conversationStub = `#!/bin/sh
prompt=$(cat)
while [ $# -gt 0 ]; do
	case "$1" in
	--session-id | --resume) id=$2 ;;
	--mcp-config) config=$2 ;;
	--add-dir) skills=$2 ;;
	esac
	shift
done
project=$HOME/.claude/projects/$(pwd | sed 's/[^A-Za-z0-9]/-/g')
state=$HOME/.claude/session-env/$id
mkdir -p "$project" "$state"
echo "{}" >> "$project/$id.jsonl"
touch "$state/hook"
echo '{"type":"system","subtype":"init","session_id":"s"}'
echo "turn $(grep -c . "$project/$id.jsonl")"
if [ -n "$skills" ]; then
	cat "$skills/.claude/skills/release-notes/SKILL.md"
	cat "$(printf '%s\n' "$prompt" | sed -n 's/.*release-notes at \(.*\)\.$/\1/p')"
fi
if [ -n "$config" ]; then
	url=$(sed 's/.*"url":"\([^"]*\)".*/\1/' "$config")
	auth=$(sed 's/.*"Authorization":"\([^"]*\)".*/\1/' "$config")
	method='"tools/list"'
	[ "$prompt" = "Ask the person." ] && method='"tools/call","params":{"name":"ask_user","arguments":{"question":"Ship it?"}}'
	wget -q -T 10 -O /dev/null --header "Authorization: $auth" --header "Content-Type: application/json" \
		--header "Accept: application/json, text/event-stream" \
		--post-data "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":$method}" "$url"
fi
echo '{"type":"assistant","session_id":"s","message":{"content":[{"type":"tool_use","id":"t","name":"Bash","input":{"command":"make test"}}]}}'
`

// Steps in a sandbox continue one conversation, and the agent of the second
// asks the person, whose answer is its next turn. The agent finds its skills
// at the folder that its prompt names, not in the project, and what it runs is
// in the step's stderr. Neither the project nor the sandbox keeps a file of the
// conversation or of the skills.
func TestSandboxConversation(t *testing.T) {
	t.Parallel()

	const (
		file  = "run_conversation.yaml"
		runID = "conversation"
	)
	h := newSandboxHost(t)
	h.dagu.WriteExecutable("stubs/claude", conversationStub)
	h.addReleaseNotes(t)

	h.dagu.RunWithEnv(h.env, "start", "--run-id="+runID, file, "--", "STUBS="+h.dagu.ProjectPath("stubs")).ExpectExitCode(0)
	steps := h.steps(t, file)
	require.Contains(t, steps["plan"].Stdout, "turn 1\n")
	require.Equal(t, 2, strings.Count(steps["plan"].Stdout, releaseNotes), steps["plan"].Stdout)
	require.Contains(t, steps["plan"].Stderr, "[Bash] make test\n")
	require.NotContains(t, steps["plan"].Stdout, "make test")
	require.Equal(t, "waiting", steps["implement"].Status, steps["implement"].Error)

	shown := h.dagu.RunWithEnv(h.env, "chat", "show", "--run-id="+runID, "--step=implement", file)
	require.Contains(t, shown.Stdout(), "Ship it?", shown.Stderr())
	h.dagu.RunWithEnv(h.env, "chat", "send", "--run-id="+runID, "--step=implement", file, "Yes.")
	steps = h.steps(t, file)
	require.Equal(t, "succeeded", steps["implement"].Status, "%+v", steps["implement"])
	require.Contains(t, steps["implement"].Stdout, "turn 3\n")
	require.Equal(t, "succeeded", steps["left"].Status, steps["left"].Error)
	require.Empty(t, steps["left"].Stdout)
	require.NoDirExists(t, h.dagu.ProjectPath(".claude"))
}

// releaseNotes is the text of the skill release-notes of these tests.
const releaseNotes = "Name the user-visible changes first."

// addReleaseNotes adds the skill release-notes to the skills of h.
func (h sandboxHost) addReleaseNotes(t *testing.T) {
	t.Helper()
	dir := filepath.Join(strings.TrimPrefix(h.env[0], "DAGU_HOME="), "dags", "skills", "release-notes")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"),
		[]byte("---\nname: release-notes\ndescription: Writes release notes.\n---\n"+releaseNotes+"\n"), 0o600))
}
