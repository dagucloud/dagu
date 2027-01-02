// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// agentRunStub is a CLI of the provider claude. Its answer lists what it
// sees: its folder, the sandbox, the project, the work folder of the run,
// the system settings of claude, the secret of the run, a variable of Dagu,
// the model key in its variables, its options or the files of its folders,
// and its options. It asks its model, calls the tool lookup of the bridge of
// its --mcp-config file, and lists the tools of the MCP gateway there. The
// prompt SLEEP makes it wait. It spells the model key in two parts, so that
// no file of the project holds the key.
var agentRunStub = `#!/bin/sh
prompt=$(cat)
args=$*
key='` + modelKey[:7] + `''` + modelKey[7:] + `'
while [ $# -gt 0 ]; do
	case "$1" in
	--mcp-config) config=$2 ;;
	esac
	shift
done
[ "$prompt" = SLEEP ] && exec sleep 60
post() { wget -q -T 10 -O - --header "Content-Type: application/json" "$@"; }
# mcp posts the request $2 to the server $1 of the MCP config.
mcp() {
	entry=$(sed "s/.*\"$1\":{//" "$config")
	url=$(echo "$entry" | sed 's/[^}]*"url":"\([^"]*\)".*/\1/')
	auth=$(echo "$entry" | sed 's/[^}]*"Authorization":"\([^"]*\)".*/\1/')
	post --header "Authorization: $auth" --header "Accept: application/json, text/event-stream" --post-data "$2" "$url"
}
facts="dir $(pwd);"
[ -e /etc/alpine-release ] && facts="$facts in the sandbox;"
[ "$IS_SANDBOX" = 1 ] && facts="$facts IS_SANDBOX;"
[ -e "$PROJECT/marker" ] && facts="$facts sees the project;"
[ -e "$RUN_WORK/marker" ] && facts="$facts sees the run;"
ls -A /etc/claude-code 2>/dev/null | grep -q . && facts="$facts sees the system settings;"
[ -n "$TOKEN" ] && facts="$facts has the secret;"
env | grep '^DAGU_' | grep -qv '^DAGU_OUTPUT_FILE=' && facts="$facts has a variable of Dagu;"
if { env; echo "$args"; } | grep -qF "$key" || grep -rqsF "$key" . "$CLAUDE_CONFIG_DIR" "${config%/*}"; then
	facts="$facts sees the model key;"
fi
case "$args" in *--dangerously-skip-permissions*) facts="$facts skips permissions;" ;; esac
case $(post --header "x-api-key: $ANTHROPIC_API_KEY" --post-data '{"model":"claude-sonnet-4-6","max_tokens":1,"messages":[]}' "$ANTHROPIC_BASE_URL/v1/messages") in
*'"text":"done"'*) facts="$facts the model answered;" ;;
esac
servers=
if grep -q '"dagu":' "$config"; then
	case $(mcp dagu '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"lookup","arguments":{}}}') in
	*"ticket t-42"*) facts="$facts the tool answered;" ;;
	esac
	servers='{"name":"dagu","status":"connected"}'
fi
if grep -q '"dagu_gateway":' "$config"; then
	case $(mcp dagu_gateway '{"jsonrpc":"2.0","id":1,"method":"tools/list"}') in
	*'"docs__search"'*) facts="$facts the gateway answered;" ;;
	esac
	servers="${servers:+$servers,}"'{"name":"dagu_gateway","status":"connected"}'
fi
[ -n "$servers" ] && echo '{"type":"system","subtype":"init","mcp_servers":['"$servers"']}'
echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"Bash","input":{"command":"make test"}}]}}'
printf '{"type":"result","subtype":"success","is_error":false,"result":"%s"}\n' "$facts"
`

// projectStub is a CLI of the provider claude in the project, which a step
// with a built-in tool sees first in its PATH.
const projectStub = `#!/bin/sh
echo '{"type":"result","subtype":"success","is_error":false,"result":"the CLI of the project ran"}'
`

// typedStub is a CLI of the provider droid, whose first reply does not
// match the output_schema of its step. Its correction tells its folder.
const typedStub = `#!/bin/sh
case $(cat) in
*"first draft"*) reply='{\"verdict\":\"accept\",\"dir\":\"'"$(pwd)"'\"}' ;;
*) reply="first draft: accept" ;;
esac
printf '{"type":"completion","finalText":"%s"}\n' "$reply"
`

// The sandbox of the DAG is the default of its agent.run steps. The CLI
// runs there without the options with which it would work without asking,
// without the secrets of the run, and without the variables of Dagu, which
// the other commands of the sandbox get. A variable that the CLI needs and
// that holds a secret keeps the CLI from starting. With no built-in tool,
// the CLI runs in an empty folder and sees neither the folders of the step
// nor the system settings of the CLI, which the other commands of the
// sandbox see. With one, it runs in the working directory and sees the
// folders of the step, and the CLI that Dagu found runs, not one of the
// project. It reaches its model through the relay, whose key stays on the
// host, the tools of the bridge, and the MCP gateway. A reply that does not
// match output_schema gets its correction there. A timeout stops the CLI.
// Dagu looks for a CLI that agent.run drives where the folders of the step
// are not seen. A file at the system folder of the CLI keeps the CLI from
// starting, and the error of the step says why.
func TestSandboxAgentRun(t *testing.T) {
	t.Parallel()

	model, keys := modelServer(t)
	h := newSandboxHost(t, "SPEC117_TOKEN=spec117-token-value")
	h.connectModel(t, "anthropic-main", model)
	h.dagu.WriteExecutable("stubs/claude", agentRunStub)
	h.dagu.WriteExecutable("stubs/droid", typedStub)
	h.dagu.WriteExecutable("stubs/pi", "#!/bin/sh\n")
	h.dagu.WriteExecutable("bin/claude", projectStub)
	h.dagu.WriteFile("marker", "")
	project := h.dagu.ProjectPath(".")
	steps := h.run(t, 1, "run_agent_run.yaml",
		"STUBS="+h.dagu.ProjectPath("stubs"), "PROJECT="+project, "MCP_URL="+docsServer(t))

	// Facts that no CLI of Dagu sees.
	unseen := []string{"has the secret;", "has a variable of Dagu;", "sees the model key;", "skips permissions;"}

	plain := steps["plain"]
	require.Equal(t, "succeeded", plain.Status, plain.Error)
	for _, fact := range []string{"in the sandbox;", "IS_SANDBOX;", "the model answered;"} {
		require.Contains(t, plain.Stdout, fact)
	}
	for _, fact := range append([]string{"dir " + project + ";", "sees the project;", "sees the run;", "sees the system settings;"}, unseen...) {
		require.NotContains(t, plain.Stdout, fact)
	}
	require.Equal(t, []string{modelKey}, slices.Compact(keys()))
	require.Contains(t, plain.Stderr, "[Bash] make test\n")

	read := steps["read"]
	require.Equal(t, "succeeded", read.Status, read.Error)
	require.Contains(t, read.Stdout, "dir "+project+";")
	require.Contains(t, read.Stdout, "sees the project;")
	require.Contains(t, read.Stdout, "sees the run;")
	for _, fact := range append([]string{"sees the system settings;"}, unseen...) {
		require.NotContains(t, read.Stdout, fact)
	}

	bridge := steps["bridge"]
	require.Equal(t, "succeeded", bridge.Status, bridge.Error)
	require.Contains(t, bridge.Stdout, "the tool answered;")
	for _, fact := range unseen {
		require.NotContains(t, bridge.Stdout, fact)
	}

	gateway := steps["gateway"]
	require.Equal(t, "succeeded", gateway.Status, gateway.Error)
	require.Contains(t, gateway.Stdout, "the gateway answered;")

	secretTmpdir := steps["secret_tmpdir"]
	require.Equal(t, "failed", secretTmpdir.Status)
	require.Contains(t, secretTmpdir.Error, "the variable TMPDIR that the process needs holds the value of a secret of the run")

	typed := steps["typed"]
	require.Equal(t, "succeeded", typed.Status, typed.Error)
	require.Contains(t, typed.Stderr, "asking for a correction")
	require.Contains(t, typed.Stdout, `"verdict":"accept"`)
	require.NotContains(t, typed.Stdout, `"dir":"`+project+`"`)

	timeout := steps["timeout"]
	require.Equal(t, "failed", timeout.Status)
	require.Contains(t, timeout.Error, "timed out")

	projectCLI := steps["project_cli"]
	require.Equal(t, "failed", projectCLI.Status)
	require.Contains(t, projectCLI.Error, `the CLI "pi" is not in the sandbox`, projectCLI.Stderr)

	require.Equal(t, `{"env":{"SETTING":"system"}}`+"\nmarker 1\n", steps["settings"].Stdout)

	steps = h.run(t, 1, "run_agent_run_in_the_way.yaml")
	inTheWay := steps["in_the_way"]
	require.Equal(t, "failed", inTheWay.Status)
	require.Contains(t, inTheWay.Error, "/etc/claude-code is in the way")
	require.NotContains(t, inTheWay.Stderr, "attempt ended")
}

// agentConversationStub is a CLI of the provider claude that keeps its
// sessions where claude does, and tells how many turns the session of its
// options had, and whether it found the skill release-notes in its config
// directory.
var agentConversationStub = `#!/bin/sh
cat >/dev/null
while [ $# -gt 0 ]; do
	case "$1" in
	--session-id | --resume) id=$2 ;;
	esac
	shift
done
project=$CLAUDE_CONFIG_DIR/projects/$(pwd -P | sed 's/[^A-Za-z0-9]/-/g')
mkdir -p "$project"
echo "{}" >> "$project/$id.jsonl"
facts="turn $(grep -c . "$project/$id.jsonl");"
grep -qsF '` + releaseNotes + `' "$CLAUDE_CONFIG_DIR/skills/release-notes/SKILL.md" && facts="$facts reads the skill;"
printf '{"type":"result","subtype":"success","is_error":false,"result":"%s"}\n' "$facts"
`

// agent.run steps in a sandbox continue one conversation, the second as a
// chat step, whose message is its next turn. The CLI finds the skills of
// its step in its config directory.
func TestSandboxAgentRunConversation(t *testing.T) {
	t.Parallel()

	const (
		file  = "run_agent_run_conversation.yaml"
		runID = "agent-run-conversation"
	)
	model, _ := modelServer(t)
	h := newSandboxHost(t)
	h.connectModel(t, "anthropic-main", model)
	h.dagu.WriteExecutable("stubs/claude", agentConversationStub)
	h.addReleaseNotes(t)
	chat := func(args ...string) {
		t.Helper()
		h.dagu.RunWithEnv(h.env, append([]string{"chat", args[0], "--run-id=" + runID, "--step=implement", file}, args[1:]...)...).ExpectExitCode(0)
	}

	h.dagu.RunWithEnv(h.env, "start", "--run-id="+runID, file, "--", "STUBS="+h.dagu.ProjectPath("stubs")).ExpectExitCode(0)
	steps := h.steps(t, file)
	require.Equal(t, "succeeded", steps["plan"].Status, steps["plan"].Error)
	require.Contains(t, steps["plan"].Stdout, "turn 1; reads the skill;")
	require.Equal(t, "waiting", steps["implement"].Status, steps["implement"].Error)
	require.Contains(t, steps["implement"].Stdout, "turn 2;")
	require.NotContains(t, steps["implement"].Stdout, "reads the skill;")

	chat("send", "Ship it.")
	steps = h.steps(t, file)
	require.Equal(t, "waiting", steps["implement"].Status, steps["implement"].Error)
	require.Contains(t, steps["implement"].Stdout, "turn 3;")

	chat("end")
	require.Equal(t, "succeeded", h.steps(t, file)["implement"].Status)
}
