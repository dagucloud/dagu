// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

const (
	callPath   = "POST /connections/work/tools/send_message/call"
	answerPath = "POST /connections/work/calls/call-1/confirmation"
)

func callToolsReply(readOnly bool) api.ConnectionToolsResponse {
	return api.ConnectionToolsResponse{Servers: []api.ConnectionToolServer{{Server: "gmail", Tools: []api.ConnectionTool{
		{Name: "send_message", Annotations: &map[string]any{"readOnlyHint": readOnly}},
	}}}}
}

func confirmReply() api.ConnectionToolCallResponse {
	return api.ConnectionToolCallResponse{
		Status: api.ConnectionToolCallResponseStatusConfirm,
		Call:   new("call-1"),
		Confirmation: &api.ConnectionToolConfirmation{
			Message: "Send the draft?\x1b[2J",
			RequestedSchema: &map[string]any{
				"type": "object",
				"properties": map[string]any{
					"copies": map[string]any{"type": "integer"},
					"labels": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []any{"work", "home, office"}}},
					"note":   map[string]any{"type": "string"},
				},
				"required": []any{"note"},
			},
		},
	}
}

func doneReply(output map[string]any) api.ConnectionToolCallResponse {
	raw, _ := json.Marshal(output)
	out := json.RawMessage(raw)
	return api.ConnectionToolCallResponse{Status: api.ConnectionToolCallResponseStatusDone, Output: &out}
}

// On a terminal, call shows the server's form without control characters,
// asks again for a value a field cannot take, sends the answer, and prints
// the output with every control character escaped, so no value is lost.
// Arguments keep their numbers as written.
func TestConnectionCallConfirm(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/work/tools": callToolsReply(true),
		callPath:                      confirmReply(),
		answerPath: doneReply(map[string]any{
			"content":  []any{map[string]any{"type": "text", "text": "sent \x1b[31mred\x1b[0m\u009b"}},
			"is_error": false,
			"id\x1b":   "A",
			`id\u001b`: "B",
			"id\u009b": "C",
		}),
	})
	// Accept; copies: +2 and NaN are no JSON numbers; labels: 3 is no
	// choice, and the second choice holds a comma; note is required, and a
	// JSON string gives its exact text.
	input := "y\n+2\nNaN\n2\n3\n1,2\n\n\"\\\"\\\"\"\n"
	c, out := testConnectionCLI(client, strings.NewReader(input), nil)
	c.term.interactive = true

	require.NoError(t, c.call(context.Background(), "work", "gmail", "send_message", `{"to":"ops@example.com","id":9007199254740993}`, false))

	var sent struct {
		Server    string          `json:"server"`
		Arguments json.RawMessage `json:"arguments"`
	}
	fake.body(t, callPath, &sent)
	assert.Equal(t, "gmail", sent.Server)
	assert.JSONEq(t, `{"to":"ops@example.com","id":9007199254740993}`, string(sent.Arguments))
	assert.Contains(t, string(sent.Arguments), "9007199254740993")
	var answer struct {
		Action  string          `json:"action"`
		Content json.RawMessage `json:"content"`
	}
	fake.body(t, answerPath, &answer)
	assert.Equal(t, "accept", answer.Action)
	assert.JSONEq(t, `{"copies":2,"labels":["work","home, office"],"note":"\"\""}`, string(answer.Content))
	printed := out.String()
	assert.Contains(t, printed, "The server asks: Send the draft?[2J")
	assert.Equal(t, 2, strings.Count(printed, "answer a whole number"))
	assert.Contains(t, printed, "answer a number from 1 to 2")
	assert.Contains(t, printed, "  2) home, office")
	assert.Contains(t, printed, "note is required")
	assert.Contains(t, printed, `"text": "sent \u001b[31mred\u001b[0m\u009b"`)
	assert.Contains(t, printed, `"id\u001b": "A"`, "keys that differ in a control character stay apart")
	assert.Contains(t, printed, `"id\\u001b": "B"`)
	assert.Contains(t, printed, `"id\u009b": "C"`)
	assert.NotContains(t, printed, "\x1b")
	assert.NotContains(t, printed, "\u009b")
	assert.NotContains(t, printed, "may change data", "a read-only tool is called without asking")
}

// When the person stops answering, here at the end of the input, call
// cancels the form so that the server stops holding the call.
func TestConnectionCallCancels(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/work/tools": callToolsReply(true),
		callPath:                      confirmReply(),
		answerPath:                    doneReply(map[string]any{}),
	})
	c, _ := testConnectionCLI(client, strings.NewReader("y\n"), nil)
	c.term.interactive = true

	require.Error(t, c.call(context.Background(), "work", "gmail", "send_message", "", false))
	var answer api.ConnectionToolCallAnswer
	fake.body(t, answerPath, &answer)
	assert.Equal(t, api.ConnectionToolCallAnswerActionCancel, answer.Action)
}

// callChildEnv runs TestConnectionCallInterrupt as the CLI that the test
// interrupts. Its value says what the server does with the CLI's answer to
// the form: answer or hold.
const callChildEnv = "DAGU_CALL_INTERRUPT_CHILD"

// cancelHeld is what the child prints once the server holds its answer.
const cancelHeld = "cancel held"

// An interrupt at the server's form ends the call rather than the process,
// and cancels the form so that the server stops holding the call (Spec
// 107). A second interrupt, while the cancel still waits on the server,
// ends the process.
func TestConnectionCallInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot send an interrupt to a child process")
	}
	if mode := os.Getenv(callChildEnv); mode != "" {
		runCallChild(t, mode == "hold")
		return
	}
	t.Parallel()

	t.Run("Cancel", func(t *testing.T) {
		child, out := startCallChild(t, "answer")
		require.NoError(t, child.Process.Signal(os.Interrupt))
		rest, err := io.ReadAll(out)
		require.NoError(t, err)
		require.NoError(t, child.Wait(), "%s", rest)
		assert.Contains(t, string(rest), `"action":"cancel"`)
		assert.Contains(t, string(rest), "call interrupted")
	})
	t.Run("SecondInterrupt", func(t *testing.T) {
		child, out := startCallChild(t, "hold")
		require.NoError(t, child.Process.Signal(os.Interrupt))
		readUntil(t, out, cancelHeld)
		require.NoError(t, child.Process.Signal(os.Interrupt))
		var exitErr *exec.ExitError
		require.ErrorAs(t, child.Wait(), &exitErr)
		status, ok := exitErr.Sys().(syscall.WaitStatus)
		require.True(t, ok)
		assert.Equal(t, syscall.SIGINT, status.Signal())
	})
}

// startCallChild starts TestConnectionCallInterrupt as a child process in
// mode, and returns it once it shows the server's form, with its output.
func startCallChild(t *testing.T, mode string) (*exec.Cmd, *bufio.Reader) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConnectionCallInterrupt$")
	child.Env = append(os.Environ(), callChildEnv+"="+mode)
	child.Stderr = os.Stderr
	// A stdin left open keeps the form waiting for an answer.
	_, err := child.StdinPipe()
	require.NoError(t, err)
	stdout, err := child.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, child.Start())
	out := bufio.NewReader(stdout)
	readUntil(t, out, "The server asks:")
	return child, out
}

// readUntil reads lines from out until one holds want.
func readUntil(t *testing.T, out *bufio.Reader, want string) {
	t.Helper()
	for {
		line, err := out.ReadString('\n')
		if strings.Contains(line, want) {
			return
		}
		require.NoError(t, err, "the child printed no %q", want)
	}
}

// runCallChild calls a tool whose server asks to confirm, on a terminal
// made of this process's stdin and stdout, and then prints the answer the
// server got and the error of the call. With hold, the server holds the
// answer and prints cancelHeld.
func runCallChild(t *testing.T, hold bool) {
	var answer any = doneReply(map[string]any{})
	if hold {
		answer = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			fmt.Println(cancelHeld)
			<-r.Context().Done()
		})
	}
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/work/tools": callToolsReply(true),
		callPath:                      confirmReply(),
		answerPath:                    answer,
	})
	c, _ := testConnectionCLI(client, os.Stdin, nil)
	c.term.interactive = true
	c.term.out = os.Stdout
	err := c.call(context.Background(), "work", "gmail", "send_message", "", false)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fmt.Printf("%s\n%v\n", fake.bodies[answerPath], err)
}

// Without a terminal, a tool that is not read-only needs --yes, and each
// form the server sends is declined, since --yes never answers the server.
// The call then fails with confirmation_required.
func TestConnectionCallNoTerminal(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/work/tools": callToolsReply(false),
		callPath:                      confirmReply(),
		// The first decline gets a second form back.
		answerPath: &replySequence{replies: []any{confirmReply(), doneReply(map[string]any{})}},
	})
	c, _ := testConnectionCLI(client, strings.NewReader(""), nil)

	require.ErrorContains(t, c.call(context.Background(), "work", "gmail", "send_message", "", false), "pass --yes")
	assert.NotContains(t, fake.sent(), callPath+"?namespace=ops&project=ops")

	err := c.call(context.Background(), "work", "gmail", "send_message", "", true)
	require.ErrorContains(t, err, "confirmation_required")
	answers := 0
	for _, sent := range fake.sent() {
		if sent == answerPath+"?namespace=ops&project=ops" {
			answers++
		}
	}
	assert.Equal(t, 2, answers, "both forms are declined")
	var answer api.ConnectionToolCallAnswer
	fake.body(t, answerPath, &answer)
	assert.Equal(t, api.ConnectionToolCallAnswerActionDecline, answer.Action)
}

// replySequence is a reply that is each of replies in turn, then the last.
type replySequence struct {
	mu      sync.Mutex
	replies []any
}

func (r *replySequence) MarshalJSON() ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := r.replies[0]
	if len(r.replies) > 1 {
		r.replies = r.replies[1:]
	}
	return json.Marshal(next)
}

// An output that holds an error is printed, and fails the command with
// its kind.
func TestConnectionCallFailure(t *testing.T) {
	t.Parallel()
	_, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/work/tools": callToolsReply(true),
		callPath:                      doneReply(map[string]any{"error": map[string]any{"kind": "auth", "message": "reconnect required"}}),
	})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	require.ErrorContains(t, c.call(context.Background(), "work", "gmail", "send_message", "", false), "auth: reconnect required")
	assert.Contains(t, out.String(), `"kind": "auth"`)
	require.ErrorContains(t, c.call(context.Background(), "work", "gmail", "send_message", "[1]", false), "--args must be one JSON object")
}
