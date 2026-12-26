// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// agentRunStub is a CLI of the provider claude. Its answer lists what it
// sees: its folder, the sandbox, the project, the work folder of the run,
// the system settings of claude, the secret of the run, and its options. It asks its model, and
// calls the tool lookup of the bridge of its --mcp-config file. The prompt
// SLEEP makes it wait.
const agentRunStub = `#!/bin/sh
prompt=$(cat)
args=$*
while [ $# -gt 0 ]; do
	case "$1" in
	--mcp-config) config=$2 ;;
	esac
	shift
done
[ "$prompt" = SLEEP ] && exec sleep 60
post() { wget -q -T 10 -O - --header "Content-Type: application/json" "$@"; }
facts="dir $(pwd);"
[ -e /etc/alpine-release ] && facts="$facts in the sandbox;"
[ "$IS_SANDBOX" = 1 ] && facts="$facts IS_SANDBOX;"
[ -e "$PROJECT/marker" ] && facts="$facts sees the project;"
[ -e "$RUN_WORK/marker" ] && facts="$facts sees the run;"
ls -A /etc/claude-code 2>/dev/null | grep -q . && facts="$facts sees the system settings;"
[ -n "$TOKEN" ] && facts="$facts has the secret;"
case "$args" in *--dangerously-skip-permissions*) facts="$facts skips permissions;" ;; esac
case $(post --header "x-api-key: $ANTHROPIC_API_KEY" --post-data '{"model":"claude-sonnet-4-6","max_tokens":1,"messages":[]}' "$ANTHROPIC_BASE_URL/v1/messages") in
*'"text":"done"'*) facts="$facts the model answered;" ;;
esac
if grep -q '"dagu"' "$config"; then
	url=$(sed 's/.*"url":"\([^"]*\)".*/\1/' "$config")
	auth=$(sed 's/.*"Authorization":"\([^"]*\)".*/\1/' "$config")
	case $(post --header "Authorization: $auth" --header "Accept: application/json, text/event-stream" \
		--post-data '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"lookup","arguments":{}}}' "$url") in
	*"ticket t-42"*) facts="$facts the tool answered;" ;;
	esac
	echo '{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"connected"}]}'
fi
printf '{"type":"result","subtype":"success","is_error":false,"result":"%s"}\n' "$facts"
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
// and without the secrets of the run. With no built-in tool, it runs in an
// empty folder and sees neither the folders of the step nor the system
// settings of the CLI, which the other commands of the sandbox see. With
// one, it runs in the working directory and sees the folders of the step.
// It reaches its model through the relay, whose key stays on the host, and
// the tools of the bridge. A reply that does not match output_schema gets
// its correction there. A timeout stops the CLI. Dagu looks for a CLI that
// agent.run drives where the folders of the step are not seen.
func TestSandboxAgentRun(t *testing.T) {
	t.Parallel()

	keys := make(chan string, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get("X-Api-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":1,"output_tokens":2}}`)
	}))
	t.Cleanup(model.Close)

	h := newSandboxHost(t, "SPEC117_TOKEN=spec117-token-value")
	h.connectModel(t, "anthropic-main", model.URL)
	h.dagu.WriteExecutable("stubs/claude", agentRunStub)
	h.dagu.WriteExecutable("stubs/droid", typedStub)
	h.dagu.WriteExecutable("stubs/pi", "#!/bin/sh\n")
	h.dagu.WriteFile("marker", "")
	project := h.dagu.ProjectPath(".")
	steps := h.run(t, 1, "run_agent_run.yaml", "STUBS="+h.dagu.ProjectPath("stubs"), "PROJECT="+project)

	plain := steps["plain"]
	require.Equal(t, "succeeded", plain.Status, plain.Error)
	for _, fact := range []string{"in the sandbox;", "IS_SANDBOX;", "the model answered;"} {
		require.Contains(t, plain.Stdout, fact)
	}
	for _, fact := range []string{
		"dir " + project + ";", "sees the project;", "sees the run;", "sees the system settings;",
		"has the secret;", "skips permissions;", modelKey,
	} {
		require.NotContains(t, plain.Stdout, fact)
	}
	require.Equal(t, modelKey, <-keys)

	read := steps["read"]
	require.Equal(t, "succeeded", read.Status, read.Error)
	require.Contains(t, read.Stdout, "dir "+project+";")
	require.Contains(t, read.Stdout, "sees the project;")
	require.Contains(t, read.Stdout, "sees the run;")
	require.NotContains(t, read.Stdout, "sees the system settings;")

	bridge := steps["bridge"]
	require.Equal(t, "succeeded", bridge.Status, bridge.Error)
	require.Contains(t, bridge.Stdout, "the tool answered;")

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

	require.Equal(t, `{"env":{"SETTING":"system"}}`+"\n", steps["settings"].Stdout)
}
