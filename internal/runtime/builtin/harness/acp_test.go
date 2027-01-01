// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// acpTestStreamChunks is how many text chunks the stream fixture mode emits.
const acpTestStreamChunks = 50

// acpTestProcessWait bounds each wait on a test agent process, which can
// start or stop slowly on a busy runner.
const acpTestProcessWait = 30 * time.Second

// TestACPAgent provides an independent JSON-RPC peer to check SDK wire behavior.
func TestACPAgent(_ *testing.T) {
	marker := -1
	for i, arg := range os.Args {
		if arg == "--acp-test-agent" {
			marker = i
			break
		}
	}
	if marker < 0 {
		return
	}
	mode := os.Args[marker+1]
	// The arguments after the mode are those of the attempt.
	if args := os.Args[marker+2:]; len(args) > 0 {
		_ = os.WriteFile("argv", []byte(strings.Join(args, "\n")), 0o600)
	}
	// A +close or +closehang suffix advertises session/close; the latter never answers it.
	closeMode := ""
	for _, suffix := range []string{"+closehang", "+close"} {
		if before, ok := strings.CutSuffix(mode, suffix); ok {
			closeMode, mode = suffix, before
			break
		}
	}
	// config-quiet is config whose set_config_option responses carry no options.
	quiet, empty := mode == "config-quiet", mode == "config-empty"
	if quiet || empty {
		mode = "config"
	}
	send := func(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
	scanner := bufio.NewScanner(os.Stdin)
	var promptID any
	sid := "test-session"
	model, configLog := "small", ""
	// mcpURL and mcpAuth are the gateway that the session request named.
	mcpURL, mcpAuth := "", ""
	takeMCP := func(name string, params json.RawMessage) {
		if !strings.HasPrefix(mode, "mcp") {
			return
		}
		_ = os.WriteFile(name, params, 0o600)
		var request struct {
			McpServers []struct {
				URL     string
				Headers []struct{ Name, Value string }
			}
		}
		_ = json.Unmarshal(params, &request)
		if len(request.McpServers) > 0 {
			mcpURL = request.McpServers[0].URL
			mcpAuth = request.McpServers[0].Headers[0].Value
		}
	}
	configOptions := func() []any {
		options := []any{map[string]any{"type": "select", "id": "model", "name": "Model", "currentValue": model, "options": []any{
			map[string]any{"value": "small", "name": "Small"}, map[string]any{"value": "big", "name": "Big"},
		}}}
		options = append(options, map[string]any{"type": "select", "id": "budget", "name": "Budget", "currentValue": "8192", "options": []any{
			map[string]any{"value": "001", "name": "One"}, map[string]any{"value": "1.0", "name": "Float"}, map[string]any{"value": "8192", "name": "Big"},
		}})
		if model == "big" {
			options = append(options, map[string]any{"type": "select", "id": "thought_level", "name": "Thought", "currentValue": "low", "options": []any{
				map[string]any{"value": "low", "name": "Low"}, map[string]any{"value": "high", "name": "High"},
			}})
		}
		return options
	}
	for scanner.Scan() {
		var msg struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			os.Exit(2)
		}
		respond := func(result any) { send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result}) }
		finish := func(reason string) {
			send(map[string]any{"jsonrpc": "2.0", "id": promptID, "result": map[string]any{"stopReason": reason}})
		}
		chunk := func(text string) {
			send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
				"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}},
			}})
		}
		switch msg.Method {
		case "initialize":
			if mode == "resume-fail" {
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32603, "message": "cannot resume " + sid}})
				continue
			}
			version := 1
			if mode == "version" {
				version = 999
			}
			if mode == "noise" {
				_, _ = os.Stdout.WriteString("adapter banner\n")
			}
			caps := map[string]any{"loadSession": mode != "noload"}
			if closeMode != "" {
				caps["sessionCapabilities"] = map[string]any{"close": map[string]any{}}
			}
			if strings.HasPrefix(mode, "mcp") {
				caps["mcpCapabilities"] = map[string]any{"http": mode != "mcp-nohttp"}
			}
			respond(map[string]any{"protocolVersion": version, "agentCapabilities": caps})
		case "session/load":
			var params struct {
				SessionID string `json:"sessionId"`
				Cwd       string
			}
			_ = json.Unmarshal(msg.Params, &params)
			if params.SessionID == "missing" || !filepath.IsAbs(params.Cwd) {
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32602, "message": "unknown session " + params.SessionID}})
				continue
			}
			sid = params.SessionID
			_ = os.WriteFile("loaded", []byte(sid), 0o600)
			takeMCP("mcp-load.json", msg.Params)
			if mode == "slow-load" {
				_ = os.WriteFile("loading", nil, 0o600)
				time.Sleep(time.Minute)
			}
			chunk("history:old turn;")
			loaded := map[string]any{}
			if mode == "config" {
				loaded["configOptions"] = configOptions()
			}
			respond(loaded)
		case "session/new":
			var params struct{ Cwd string }
			_ = json.Unmarshal(msg.Params, &params)
			if !filepath.IsAbs(params.Cwd) {
				os.Exit(3)
			}
			// The correction runs in a separate process in the same step directory.
			if mode == "mcp-typed" && fileutil.FileExists("mcp-new.json") {
				sid = "correction-session"
			}
			takeMCP("mcp-new.json", msg.Params)
			created := map[string]any{"sessionId": sid}
			if mode == "config" || mode == "config-fail" {
				created["configOptions"] = configOptions()
			}
			respond(created)
			if mode == "blocked" {
				// Reads the start of the prompt and no more, so the rest of
				// its write blocks with the turn in flight.
				if n, _ := os.Stdin.Read(make([]byte, 4096)); n > 0 {
					_ = os.WriteFile("prompted", nil, 0o600)
				}
				time.Sleep(time.Minute)
			}
		case "session/prompt":
			promptID = msg.ID
			if mode == "crash" {
				_, _ = os.Stderr.WriteString("adapter authentication failed\n")
				os.Exit(7)
			}
			if mode == "crash-once" {
				if _, err := os.Stat("crashed"); err != nil {
					_ = os.WriteFile("crashed", nil, 0o600)
					os.Exit(7)
				}
			}
			if mode == "wait" || mode == "wait-ignore" || mode == "wait-endturn" {
				// Marks the turn as in flight for stop and deadline tests.
				_ = os.WriteFile("prompted", nil, 0o600)
				continue
			}
			if mode == "identity" {
				token, _ := os.ReadFile(os.Getenv("DAG_RUN_IDENTITY_TOKEN_FILE"))
				chunk(`{"status":"` + string(token) + `"}`)
				finish("end_turn")
				continue
			}
			if strings.HasPrefix(mode, "mcp") && mode != "mcp-ignore" && mode != "mcp-nohttp" && (mcpURL != "" || mode == "mcp-always") {
				if mcpURL != "" {
					request, _ := http.NewRequest(http.MethodPost, mcpURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set("Accept", "application/json, text/event-stream")
					request.Header.Set("Authorization", mcpAuth)
					if response, err := http.DefaultClient.Do(request); err == nil {
						_ = os.WriteFile("mcp-status", []byte(response.Status), 0o600)
						_ = response.Body.Close()
					}
				}
				// The metadata that claude-agent-acp sends: the server of the
				// tool and the source of its definition, "dynamic" for a server
				// of the session request and "project" for one of .mcp.json.
				server, source := "dagu_gateway", "dynamic"
				switch mode {
				case "mcp-spoof":
					server = "other"
				case "mcp-config":
					source = "project"
				}
				send(map[string]any{"jsonrpc": "2.0", "id": "permission-1", "method": "session/request_permission", "params": map[string]any{
					"sessionId": sid,
					"toolCall": map[string]any{"toolCallId": "tool-1", "title": "mcp__dagu_gateway__docs__search",
						"_meta": map[string]any{"claudeCode": map[string]any{"mcpServer": map[string]any{"name": server, "source": source}}}},
					"options": []any{
						map[string]any{"optionId": "once", "name": "Allow", "kind": "allow_once"},
						map[string]any{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
					},
				}})
				continue
			}
			if mode == "permission" {
				send(map[string]any{"jsonrpc": "2.0", "id": "permission-1", "method": "session/request_permission", "params": map[string]any{
					"sessionId": "test-session", "toolCall": map[string]any{"toolCallId": "tool-1"},
					"options": []any{
						map[string]any{"optionId": "once", "name": "Allow", "kind": "allow_once"},
						map[string]any{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
					},
				}})
				continue
			}
			if mode == "tool" {
				// Holds the tool call open until the test has read its progress.
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
					"sessionId": sid, "update": map[string]any{"sessionUpdate": "tool_call", "toolCallId": "agent-call-id",
						"title": "agent-title", "kind": "read", "status": "in_progress", "rawInput": map[string]any{"token": "agent-input"}},
				}})
				for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
					if _, err := os.Stat("released"); err == nil {
						break
					}
				}
				finish("end_turn")
				continue
			}
			var params struct {
				Prompt []struct{ Text string }
			}
			_ = json.Unmarshal(msg.Params, &params)
			if len(params.Prompt) == 0 {
				os.Exit(4)
			}
			if mode == "stream" {
				for range acpTestStreamChunks {
					chunk("x")
				}
				finish("end_turn")
				continue
			}
			if mode == "config" {
				params.Prompt[0].Text = configLog
			}
			if mode == "mcp-typed" && strings.Contains(params.Prompt[0].Text, "was rejected") {
				// A correction of a typed reply gets JSON.
				chunk(`{"verdict":"accept"}`)
				finish("end_turn")
				continue
			}
			for _, part := range []string{"reply:", params.Prompt[0].Text} {
				chunk(part)
			}
			reason := "end_turn"
			if mode == "refuse" {
				reason = "refusal"
			}
			finish(reason)
		case "session/set_config_option":
			if mode == "config-fail" {
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32000, "message": "cannot configure " + sid}})
				continue
			}
			var raw map[string]string
			_ = json.Unmarshal(msg.Params, &raw)
			configLog += raw["configId"] + "=" + raw["value"] + ";"
			if raw["configId"] == "model" {
				model = raw["value"]
			}
			if quiet {
				respond(map[string]any{})
				continue
			}
			if empty {
				respond(map[string]any{"configOptions": []any{}})
				continue
			}
			respond(map[string]any{"configOptions": configOptions()})
		case "session/close":
			// Tests end the run once "closed" exists, which can kill this
			// process, so the file must appear with its contents.
			_ = fileutil.WriteFileAtomic("closed", []byte(sid), 0o600)
			if closeMode == "+close" {
				respond(map[string]any{})
			}
		case "session/cancel":
			if mode == "wait-ignore" {
				continue
			}
			if mode == "wait-endturn" {
				finish("end_turn")
				continue
			}
			if mode == "wait" {
				// Cleanup that a forced kill would cut short.
				time.Sleep(100 * time.Millisecond)
				_ = os.WriteFile("cancelled", nil, 0o600)
			}
			finish("cancelled")
		default:
			if msg.ID == "permission-1" {
				// Without a session/cancel, every answer must select an offered option.
				if !strings.Contains(string(msg.Result), "selected") {
					os.Exit(4)
				}
				if strings.HasPrefix(mode, "mcp") {
					// The gateway tool gets allow_once; any other request is rejected.
					want := "reject"
					if mode == "mcp" || mode == "mcp-typed" || mode == "mcp-leak" {
						want = "once"
					}
					if !strings.Contains(string(msg.Result), `"optionId":"`+want+`"`) {
						os.Exit(5)
					}
					chunk("mcp-done")
					if mode == "mcp-leak" {
						chunk(" " + mcpAuth)
					}
				}
				finish("end_turn")
			}
		}
	}
	// os.Exit(0) of a race-enabled binary sleeps a second first.
	syscall.Exit(0)
}

// TestACPRun checks ACP output, permission decisions, failures, and cancellation.
// The deadline of a wait or blocked run passes once the prompt reached the
// agent, so it ends the turn in flight.
func TestACPRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode, policy, wantError, wantStderr string
	}{
		{mode: "echo"},
		// SDK diagnostics about adapter stdout belong in the step log.
		{mode: "noise", wantStderr: "failed to parse incoming message"},
		{mode: "permission", wantError: "permission request denied"},
		{mode: "permission", policy: "allow"},
		{mode: "echo", policy: "invalid", wantError: "acp_permission"},
		{mode: "version", wantError: "unsupported protocol version"},
		{mode: "crash", wantError: "recent stderr:\nadapter authentication failed"},
		{mode: "refuse", wantError: "refusal"},
		{mode: "wait", wantError: "deadline exceeded"},
		{mode: "blocked", wantError: "deadline exceeded"},
	} {
		t.Run(tc.mode+tc.policy, func(t *testing.T) {
			t.Parallel()
			binary, err := os.Executable()
			require.NoError(t, err)
			cfg := map[string]any{"provider": "test"}
			if tc.policy != "" {
				cfg["acp_permission"] = tc.policy
			}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: cfg}, Commands: []ir.CommandEntry{{Command: "hello"}}, Script: "context"}
			if tc.mode == "blocked" {
				step.Commands[0].Command = strings.Repeat("x", 2<<20)
			}
			dag := &ir.DAG{Harnesses: ir.HarnessDefinitions{"test": {Protocol: "acp", Binary: binary, PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", tc.mode}}}}
			ctx := newHarnessTestContext(t, dag, step)
			// Only a guard: a wait or blocked run ends when its prompt
			// arrives, and the agent process can start slowly on a busy
			// runner.
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			var out, stderr bytes.Buffer
			exec.SetStdout(&out)
			exec.SetStderr(&stderr)
			runCtx, prompted := context.Context(ctx), ""
			if tc.mode == "wait" || tc.mode == "blocked" {
				prompted = filepath.Join(exec.(*harnessExecutor).workDir, "prompted")
				runCtx = expireWhen(ctx, fileAppears(ctx, prompted))
			}
			err = exec.Run(runCtx)
			if prompted != "" {
				require.FileExists(t, prompted, "the deadline passed before the prompt reached the agent")
			}
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError, stderr.String())
				require.Empty(t, out.String())
				if tc.mode == "crash" {
					require.Equal(t, 7, exec.(*harnessExecutor).ExitCode())
				}
				return
			}
			require.NoError(t, err, stderr.String())
			require.Contains(t, stderr.String(), tc.wantStderr)
			if tc.mode == "echo" {
				require.Equal(t, "reply:hello\n\ncontext", out.String())
			}
		})
	}
}

// withOutputFile returns ctx whose step has its output file on the host at
// path.
func withOutputFile(ctx context.Context, path string) context.Context {
	env := runtime.GetEnv(ctx)
	env.OutputFile = path
	return runtime.WithEnv(ctx, env)
}

// acpSessionStep returns a step that runs prompt on the agent of mode, with
// the session option and the declared output session_id.
func acpSessionStep(mode, session string) (ir.Step, *ir.DAG) {
	binary, _ := os.Executable()
	cfg := map[string]any{"provider": "agent"}
	if session != "" {
		cfg["session"] = session
	}
	step := ir.Step{
		ExecutorConfig: ir.ExecutorConfig{Config: cfg},
		Commands:       []ir.CommandEntry{{Command: "hello"}},
		Outputs:        []ir.StepOutputDeclaration{{Name: "session_id"}},
	}
	dag := &ir.DAG{Harnesses: ir.HarnessDefinitions{"agent": {Protocol: "acp", Binary: binary, PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", mode}}}}
	return step, dag
}

// TestACPSession checks session continuation: a fresh session by default, a
// loaded one without its replayed history in stdout, and clear failures.
func TestACPSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode, session string
		wantOut, wantErr    string
		wantOutput          string
	}{
		{name: "fresh", mode: "echo", wantOut: "reply:hello", wantOutput: "session_id=test-session\n"},
		{name: "load", mode: "echo", session: "prev", wantOut: "reply:hello", wantOutput: "session_id=prev\n"},
		{name: "fresh with correction", mode: "mcp-typed", wantOut: `{"verdict":"accept"}` + "\n", wantOutput: "session_id=test-session\n"},
		{name: "load with correction", mode: "mcp-typed", session: "prev", wantOut: `{"verdict":"accept"}` + "\n", wantOutput: "session_id=prev\n"},
		{name: "unsupported", mode: "noload", session: "prev", wantErr: "does not support loading sessions"},
		{name: "unknown", mode: "echo", session: "missing", wantErr: "unknown session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			step, dag := acpSessionStep(tc.mode, tc.session)
			if tc.mode == "mcp-typed" {
				step.OutputSchema = map[string]any{
					"type": "object", "additionalProperties": false, "required": []any{"verdict"},
					"properties": map[string]any{"verdict": map[string]any{"type": "string"}},
				}
			}
			outputFile := filepath.Join(t.TempDir(), "output")
			require.NoError(t, os.WriteFile(outputFile, nil, 0o600))
			ctx := withOutputFile(newHarnessTestContext(t, dag, step), outputFile)
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			var out, stderr bytes.Buffer
			exec.SetStdout(&out)
			exec.SetStderr(&stderr)
			err = exec.Run(ctx)
			published, readErr := os.ReadFile(outputFile)
			require.NoError(t, readErr)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Empty(t, out.String())
				require.Empty(t, published, "a failed turn publishes no session ID")
				return
			}
			require.NoError(t, err, stderr.String())
			require.Equal(t, tc.wantOut, out.String())
			require.Equal(t, tc.wantOutput, string(published))
			if tc.session != "" {
				loaded, err := os.ReadFile(filepath.Join(exec.(*harnessExecutor).workDir, "loaded"))
				require.NoError(t, err)
				require.Equal(t, tc.session, string(loaded))
			}
		})
	}
}

// acpCloseRun is the outcome of one step and the session its agent saw closed ("" if none).
type acpCloseRun struct {
	out, stderr, closed string
	err                 error
}

// runACPClose runs one stdio step against the agent of mode.
func runACPClose(t *testing.T, mode, session string, ctxFor func(context.Context, string) context.Context) acpCloseRun {
	t.Helper()
	step, dag := acpSessionStep(mode, session)
	ctx := newHarnessTestContext(t, dag, step)
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	exec, newErr := newHarness(ctx, step)
	require.NoError(t, newErr)
	var o, e bytes.Buffer
	exec.SetStdout(&o)
	exec.SetStderr(&e)
	dir := exec.(*harnessExecutor).workDir
	runCtx := ctx
	if ctxFor != nil {
		runCtx = ctxFor(ctx, dir)
	}
	run := acpCloseRun{err: exec.Run(runCtx), out: o.String(), stderr: e.String()}
	if data, readErr := os.ReadFile(filepath.Join(dir, "closed")); readErr == nil {
		run.closed = string(data)
	}
	return run
}

// TestACPClose checks session/close over stdio: sent for an opened session when
// advertised, skipped otherwise and after cancellation, and never able to
// change the result.
func TestACPClose(t *testing.T) {
	t.Parallel()
	expireOnPrompt := func(ctx context.Context, dir string) context.Context {
		return expireWhen(ctx, fileAppears(ctx, filepath.Join(dir, "prompted")))
	}
	expireOnClose := func(ctx context.Context, dir string) context.Context {
		return expireWhen(ctx, fileAppears(ctx, filepath.Join(dir, "closed")))
	}
	for _, tc := range []struct {
		name, mode, session, wantClosed, wantError string
		wantWarning                                bool
		ctxFor                                     func(context.Context, string) context.Context
	}{
		{name: "unsupported", mode: "echo"},
		{name: "new", mode: "echo+close", wantClosed: "test-session"},
		{name: "loaded", mode: "echo+close", session: "prev", wantClosed: "prev"},
		{name: "failed turn", mode: "refuse+close", wantClosed: "test-session", wantError: "refusal"},
		{name: "failed load", mode: "echo+close", session: "missing", wantError: "unknown session"},
		{name: "cancelled", mode: "wait+close", wantError: "deadline exceeded", ctxFor: expireOnPrompt},
		// The deadline passes while close is pending; the finished turn stands.
		{name: "deadline during close", mode: "echo+closehang", wantClosed: "test-session", ctxFor: expireOnClose},
		{name: "failed turn, deadline during close", mode: "refuse+closehang", wantClosed: "test-session", wantError: "refusal", ctxFor: expireOnClose},
		{name: "no answer", mode: "echo+closehang", wantClosed: "test-session", wantWarning: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			run := runACPClose(t, tc.mode, tc.session, tc.ctxFor)
			if tc.wantError != "" {
				require.ErrorContains(t, run.err, tc.wantError, run.stderr)
				require.Empty(t, run.out)
			} else {
				require.NoError(t, run.err, run.stderr)
				require.Equal(t, "reply:hello", run.out)
			}
			assert.Equal(t, tc.wantClosed, run.closed)
			assert.Equal(t, tc.wantWarning, strings.Contains(run.stderr, "session/close failed"), run.stderr)
			if tc.wantWarning {
				require.Less(t, time.Since(start), acpCloseTimeout+20*time.Second, "an unanswered close must stay bounded")
			}
		})
	}
}

// TestACPCloseThenLoad checks that a closed session can be loaded by the next run.
func TestACPCloseThenLoad(t *testing.T) {
	t.Parallel()
	first := runACPClose(t, "echo+close", "", nil)
	require.NoError(t, first.err)
	require.Equal(t, "test-session", first.closed)
	second := runACPClose(t, "echo+close", first.closed, nil)
	require.NoError(t, second.err, second.stderr)
	require.Equal(t, "reply:hello", second.out, "replayed history must not reach stdout")
	require.Equal(t, "test-session", second.closed)
}

// A failed session load must not fall back to another agent or a new session.
func TestACPSessionNoFallback(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("echo", "missing")
	step.ExecutorConfig.Config["fallback"] = []any{map[string]any{"provider": "agent"}}
	ctx := newHarnessTestContext(t, dag, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out, stderr bytes.Buffer
	exec.SetStdout(&out)
	exec.SetStderr(&stderr)
	require.ErrorContains(t, exec.Run(ctx), "unknown session")
	require.Empty(t, out.String())
	require.NotContains(t, stderr.String(), "trying fallback")
}

// A completed turn whose session ID cannot be published must not be repeated
// by a fallback provider. A missing output file makes the publish fail.
func TestACPSessionPublishNoFallback(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("echo", "")
	step.ExecutorConfig.Config["fallback"] = []any{map[string]any{"provider": "agent"}}
	ctx := withOutputFile(newHarnessTestContext(t, dag, step), filepath.Join(t.TempDir(), "missing"))
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out, stderr bytes.Buffer
	exec.SetStdout(&out)
	exec.SetStderr(&stderr)
	require.ErrorContains(t, exec.Run(ctx), "publish session_id")
	require.Empty(t, out.String())
	require.NotContains(t, stderr.String(), "trying fallback")
}

// A numeric-looking session ID reaches the agent verbatim.
func TestACPSessionNumericID(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("echo", "001")
	ctx := newHarnessTestContext(t, dag, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out, stderr bytes.Buffer
	exec.SetStdout(&out)
	exec.SetStderr(&stderr)
	require.NoError(t, exec.Run(ctx), stderr.String())
	loaded, err := os.ReadFile(filepath.Join(exec.(*harnessExecutor).workDir, "loaded"))
	require.NoError(t, err)
	require.Equal(t, "001", string(loaded))
}

// A DAG-level session inherited by a step whose provider resolves to a local
// ACP agent is dropped; the explicit session of a step is loaded.
func TestACPInheritedSessionDropped(t *testing.T) {
	t.Parallel()
	for _, inherited := range []bool{true, false} {
		step, dag := acpSessionStep("echo", "prev")
		if inherited {
			step.ExecutorConfig.Metadata = map[string]any{ir.HarnessInheritedOptionsKey: []string{"session"}}
		}
		ctx := newHarnessTestContext(t, dag, step)
		exec, err := newHarness(ctx, step)
		require.NoError(t, err)
		var out, stderr bytes.Buffer
		exec.SetStdout(&out)
		exec.SetStderr(&stderr)
		require.NoError(t, exec.Run(ctx), stderr.String())
		loaded, err := os.ReadFile(filepath.Join(exec.(*harnessExecutor).workDir, "loaded"))
		if inherited {
			require.ErrorIs(t, err, os.ErrNotExist)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, "prev", string(loaded))
	}
}

// A session ID or option value that holds a secret never reaches the agent,
// and the error does not echo it.
func TestACPSessionSecret(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t-value"
	for _, tc := range []struct {
		name, session string
		config        any
	}{
		{name: "session", session: "id-" + secret},
		{name: "config", config: []any{map[string]any{"model": secret}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			step, dag := acpSessionStep("config", tc.session)
			if tc.config != nil {
				step.ExecutorConfig.Config["session_config"] = tc.config
			}
			step.ExecutorConfig.Config["fallback"] = []any{map[string]any{"provider": "agent"}}
			dag.WorkingDir = t.TempDir()
			dag.Name = "harness-test"
			ctx := runtime.NewContext(context.Background(), dag, "run-1", "", runtime.WithSecrets([]string{"TOKEN=" + secret}))
			ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			var out, stderr bytes.Buffer
			exec.SetStdout(&out)
			exec.SetStderr(&stderr)
			err = exec.Run(ctx)
			require.ErrorContains(t, err, "holds the value of a secret")
			require.NotContains(t, err.Error(), secret)
			require.NotContains(t, stderr.String(), "trying fallback")
			require.NoFileExists(t, filepath.Join(exec.(*harnessExecutor).workDir, "loaded"))
		})
	}
}

// ACP attempts keep a numeric-looking session verbatim, CLI attempts keep the coercion of their flags.
func TestSessionCoercionPerProtocol(t *testing.T) {
	t.Parallel()
	defs := ir.HarnessDefinitions{"acp": {Protocol: ir.HarnessProtocolACP, Binary: "adapter"}}
	cfg := map[string]any{"provider": "acp", "session": "001", "fallback": []any{map[string]any{"provider": "claude", "session": "false"}, map[string]any{"provider": "acp", "session": "1.0"}}}
	configs, err := buildProviderConfigs(cfg, defs)
	require.NoError(t, err)
	require.Equal(t, "001", configs[0].flags["session"])
	require.Equal(t, false, configs[1].flags["session"])
	require.Equal(t, "1.0", configs[2].flags["session"])
}

// An invalid session_config must not start a fallback provider.
func TestACPSessionConfigParseNoFallback(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("config", "")
	step.ExecutorConfig.Config["session_config"] = map[string]any{"model": "big"}
	step.ExecutorConfig.Config["fallback"] = []any{map[string]any{"provider": "agent"}}
	ctx := newHarnessTestContext(t, dag, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out, stderr bytes.Buffer
	exec.SetStdout(&out)
	exec.SetStderr(&stderr)
	require.ErrorContains(t, exec.Run(ctx), "session_config must be a list")
	require.NotContains(t, stderr.String(), "trying fallback")
}

// A stop during session setup cancels the setup, so no prompt is submitted.
func TestACPStopDuringSetup(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("slow-load", "prev")
	ctx := newHarnessTestContext(t, dag, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	e := exec.(*harnessExecutor)
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(e.workDir, "loading"))
		return err == nil
	}, acpTestProcessWait, 10*time.Millisecond)
	require.NoError(t, e.Stop(cmdutil.TerminationFromSignal(syscall.SIGTERM)))
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(acpTestProcessWait):
		t.Fatal("ACP setup did not stop")
	}
	require.NoFileExists(t, filepath.Join(e.workDir, "prompted"))
}

// A failed session_config must not start a fallback provider.
func TestACPSessionConfigNoFallback(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("config", "")
	step.ExecutorConfig.Config["session_config"] = []any{map[string]any{"color": "red"}}
	step.ExecutorConfig.Config["fallback"] = []any{map[string]any{"provider": "agent"}}
	ctx := newHarnessTestContext(t, dag, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out, stderr bytes.Buffer
	exec.SetStdout(&out)
	exec.SetStderr(&stderr)
	require.ErrorContains(t, exec.Run(ctx), `"color" is not advertised`)
	require.Empty(t, out.String())
	require.NotContains(t, stderr.String(), "trying fallback")
}

// A turn on a loaded session is cancelled by session/cancel as a fresh one is.
func TestACPSessionCancel(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("wait", "prev")
	ctx := newHarnessTestContext(t, dag, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	e := exec.(*harnessExecutor)
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(e.workDir, "prompted"))
		return err == nil
	}, acpTestProcessWait, 10*time.Millisecond)
	require.NoError(t, e.Stop(cmdutil.TerminationFromSignal(syscall.SIGTERM)))
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(acpTestProcessWait):
		t.Fatal("ACP process did not stop")
	}
	require.FileExists(t, filepath.Join(e.workDir, "loaded"))
	require.FileExists(t, filepath.Join(e.workDir, "cancelled"))
}

// The session option must be a string, and is no adapter flag.
func TestACPSessionType(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("echo", "")
	step.ExecutorConfig.Config["session"] = 7
	ctx := newHarnessTestContext(t, dag, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	require.ErrorContains(t, exec.Run(ctx), "session must be a string")
}

// TestACPSessionConfig checks that options are applied in order before the
// prompt, each against the options that the agent returned last.
func TestACPSessionConfig(t *testing.T) {
	t.Parallel()
	pair := func(id, value string) any { return map[string]any{id: value} }
	for _, tc := range []struct {
		name      string
		mode      string
		config    any
		want      string
		wantError string
	}{
		{name: "none", mode: "config", want: "reply:"},
		{name: "ordered", mode: "config", config: []any{pair("model", "big"), pair("thought_level", "high")}, want: "reply:model=big;thought_level=high;"},
		{name: "response without options keeps previous", mode: "config-quiet", config: []any{pair("model", "big"), pair("model", "small")}, want: "reply:model=big;model=small;"},
		{name: "empty response replaces previous", mode: "config-empty", config: []any{pair("model", "big"), pair("model", "small")}, wantError: `"model" is not advertised`},
		{name: "numeric-looking value verbatim", mode: "config", config: []any{pair("budget", "001"), pair("budget", "1.0")}, want: "reply:budget=001;budget=1.0;"},
		{name: "later option needs earlier", mode: "config", config: []any{pair("thought_level", "high"), pair("model", "big")}, wantError: `"thought_level" is not advertised`},
		{name: "unknown id", mode: "config", config: []any{pair("color", "red")}, wantError: `"color" is not advertised`},
		{name: "unknown value", mode: "config", config: []any{pair("model", "huge")}, wantError: `"model" does not offer value "huge"`},
		{name: "not advertised", mode: "echo", config: []any{pair("model", "big")}, wantError: `"model" is not advertised`},
		{name: "not a list", mode: "config", config: map[string]any{"model": "big"}, wantError: "session_config must be a list"},
		{name: "not a string", mode: "config", config: []any{map[string]any{"model": 1}}, wantError: "non-empty string value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			binary, err := os.Executable()
			require.NoError(t, err)
			cfg := map[string]any{"provider": "test"}
			if tc.config != nil {
				cfg["session_config"] = tc.config
			}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: cfg}, Commands: []ir.CommandEntry{{Command: "hello"}}}
			dag := &ir.DAG{Harnesses: ir.HarnessDefinitions{"test": {Protocol: "acp", Binary: binary, PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", tc.mode}}}}
			ctx, cancel := context.WithTimeout(newHarnessTestContext(t, dag, step), time.Minute)
			defer cancel()
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			var out, stderr bytes.Buffer
			exec.SetStdout(&out)
			exec.SetStderr(&stderr)
			err = exec.Run(ctx)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError, stderr.String())
				require.Empty(t, out.String())
				return
			}
			require.NoError(t, err, stderr.String())
			require.Equal(t, tc.want, out.String())
		})
	}
}

// A loaded session takes session_config too, after session/load returned and
// before the prompt; the replayed history stays out of stdout.
func TestACPSessionLoadConfig(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("config", "prev")
	step.ExecutorConfig.Config["session_config"] = []any{map[string]any{"model": "big"}, map[string]any{"thought_level": "high"}}
	outputFile := filepath.Join(t.TempDir(), "output")
	require.NoError(t, os.WriteFile(outputFile, nil, 0o600))
	ctx := withOutputFile(newHarnessTestContext(t, dag, step), outputFile)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out, stderr bytes.Buffer
	exec.SetStdout(&out)
	exec.SetStderr(&stderr)
	require.NoError(t, exec.Run(ctx), stderr.String())
	require.Equal(t, "reply:model=big;thought_level=high;", out.String())
	loaded, err := os.ReadFile(filepath.Join(exec.(*harnessExecutor).workDir, "loaded"))
	require.NoError(t, err)
	require.Equal(t, "prev", string(loaded))
}

// acpModelOptions returns the config options of a remote fake agent that offers
// the select option model.
func acpModelOptions(current string) []any {
	return []any{map[string]any{"type": "select", "id": "model", "name": "Model", "currentValue": current, "options": []any{
		map[string]any{"value": "small", "name": "Small"}, map[string]any{"value": "big", "name": "Big"},
	}}}
}

// TestACPContainer verifies that unsupported container execution fails explicitly.
func TestACPContainer(t *testing.T) {
	e := &harnessExecutor{step: ir.Step{Container: &ir.Container{}}}
	_, err := e.runACP(t.Context(), providerConfig{}, "")
	require.ErrorContains(t, err, "not supported inside containers")
}

// TestACPFallback ensures failed attempts do not leak text into successful output.
func TestACPFallback(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	require.NoError(t, err)
	dag := &ir.DAG{Harnesses: ir.HarnessDefinitions{}}
	for _, mode := range []string{"refuse", "echo"} {
		dag.Harnesses[mode] = &ir.HarnessDefinition{Protocol: "acp", Binary: binary, PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", mode}}
	}
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "refuse", "fallback": []any{map[string]any{"provider": "echo"}}}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
	exec, err := newHarness(newHarnessTestContext(t, dag, step), step)
	require.NoError(t, err)
	var out, stderr bytes.Buffer
	exec.SetStdout(&out)
	exec.SetStderr(&stderr)
	require.NoError(t, exec.Run(t.Context()))
	require.Equal(t, "reply:hello", out.String())
	require.Contains(t, stderr.String(), "trying fallback")
}

// TestACPStop verifies that an explicit stop ends the turn without trying a
// fallback. A graceful stop leaves the agent time to answer session/cancel.
func TestACPStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		intent   cmdutil.TerminationIntent
		exitCode int
		graceful bool
	}{
		{name: "graceful", intent: cmdutil.TerminationFromSignal(syscall.SIGTERM), exitCode: 143, graceful: true},
		{name: "force", intent: cmdutil.ForceTermination(), exitCode: 137},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			binary, err := os.Executable()
			require.NoError(t, err)
			dag := &ir.DAG{Harnesses: ir.HarnessDefinitions{"agent": {Protocol: "acp", Binary: binary, PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", "wait"}}}}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "agent", "fallback": []any{map[string]any{"provider": "agent"}}}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
			ctx := newHarnessTestContext(t, dag, step)
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			e := exec.(*harnessExecutor)
			done := make(chan error, 1)
			go func() { done <- e.Run(ctx) }()
			require.Eventually(t, func() bool {
				_, err := os.Stat(filepath.Join(e.workDir, "prompted"))
				return err == nil
			}, acpTestProcessWait, 10*time.Millisecond)
			require.NoError(t, e.Stop(tc.intent))
			select {
			case err := <-done:
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, tc.exitCode, e.ExitCode())
			case <-time.After(acpTestProcessWait):
				t.Fatal("ACP process did not stop")
			}
			if tc.graceful {
				require.FileExists(t, filepath.Join(e.workDir, "cancelled"))
			}
		})
	}
}

// TestACPStopEarly verifies that a stop requested before the agent starts is
// not lost and no attempt runs.
func TestACPStopEarly(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	require.NoError(t, err)
	dag := &ir.DAG{Harnesses: ir.HarnessDefinitions{"agent": {Protocol: "acp", Binary: binary, PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", "echo"}}}}
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "agent", "fallback": []any{map[string]any{"provider": "agent"}}}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
	ctx := newHarnessTestContext(t, dag, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	e := exec.(*harnessExecutor)
	var out bytes.Buffer
	e.SetStdout(&out)
	require.NoError(t, e.Stop(cmdutil.TerminationFromSignal(syscall.SIGTERM)))
	require.ErrorIs(t, e.Run(ctx), context.Canceled)
	require.Equal(t, 143, e.ExitCode())
	require.Empty(t, out.String())
}

// TestACPProgress checks that streamed chunks report progress without one
// run-status write per chunk: at most one per acpProgressInterval.
func TestACPProgress(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	require.NoError(t, err)
	dag := &ir.DAG{Harnesses: ir.HarnessDefinitions{"agent": {Protocol: "acp", Binary: binary, PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", "stream"}}}}
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "agent"}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
	ctx := newHarnessTestContext(t, dag, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out bytes.Buffer
	exec.SetStdout(&out)
	var progress atomic.Int32
	exec.(*harnessExecutor).SetProgressCallback(func() { progress.Add(1) })
	started := time.Now()
	require.NoError(t, exec.Run(ctx))
	elapsed := time.Since(started)
	require.Equal(t, strings.Repeat("x", acpTestStreamChunks), out.String())
	require.Positive(t, progress.Load())
	require.LessOrEqual(t, progress.Load(), int32(1+elapsed/acpProgressInterval))
}

// TestACPClientAfterTurn covers updates the SDK delivers after its connection is
// done: they must not touch the rewound stdout spool or report progress once the
// attempt has returned.
func TestACPClientAfterTurn(t *testing.T) {
	var progress atomic.Int32
	e := &harnessExecutor{}
	e.SetProgressCallback(func() { progress.Add(1) })
	var out bytes.Buffer
	client, release := e.newACPClient(&out, false)
	client.session = "test-session"
	update := acp.SessionNotification{SessionId: "test-session", Update: acp.UpdateAgentMessageText("late")}

	client.finished = true
	require.NoError(t, client.SessionUpdate(t.Context(), update))
	require.Empty(t, out.String())

	release()
	client.finished = false
	require.NoError(t, client.SessionUpdate(t.Context(), update))
	require.Zero(t, progress.Load())
}

// Unknown transports must fail instead of silently starting a stdio agent.
func TestACPTransport(t *testing.T) {
	e := &harnessExecutor{}
	_, err := e.runACP(t.Context(), providerConfig{definition: &ir.HarnessDefinition{Protocol: ir.HarnessProtocolACP, Transport: "unknown"}}, "")
	require.ErrorContains(t, err, "unsupported ACP transport")
}

// expiringContext is a context whose deadline passes when done is closed.
type expiringContext struct {
	context.Context
	done chan struct{}
}

func (c *expiringContext) Done() <-chan struct{} { return c.done }

func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// expireWhen returns a context whose deadline passes once ready yields or
// parent ends, so a run ends by its deadline at a point it reached rather
// than after a fixed time. It keeps the values of parent.
func expireWhen(parent context.Context, ready <-chan struct{}) context.Context {
	ctx := &expiringContext{Context: context.WithoutCancel(parent), done: make(chan struct{})}
	go func() {
		defer close(ctx.done)
		select {
		case <-ready:
		case <-parent.Done():
		}
	}()
	return ctx
}

// fileAppears returns a channel closed once path exists. It stops looking
// when ctx ends.
func fileAppears(ctx context.Context, path string) <-chan struct{} {
	appeared := make(chan struct{})
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			if _, err := os.Stat(path); err == nil {
				close(appeared)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return appeared
}

// A permission requested after the turn ended, such as while the session is
// being closed, is not granted even under acp_permission: allow.
func TestACPPermissionAfterTurn(t *testing.T) {
	t.Parallel()
	client := &acpHarnessClient{allow: true, session: "s", finished: true}
	response, err := client.RequestPermission(t.Context(), acp.RequestPermissionRequest{
		SessionId: "s",
		Options:   []acp.PermissionOption{{OptionId: "once", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce}},
	})
	require.NoError(t, err)
	require.NotNil(t, response.Outcome.Cancelled)
	require.Nil(t, response.Outcome.Selected)
	require.NoError(t, client.err)
}

// A close request whose write blocks is abandoned after acpCloseTimeout, and
// the writer exits once the transport is torn down.
func TestACPCloseBlockedWrite(t *testing.T) {
	t.Parallel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	conn := acp.NewClientSideConnection(&acpHarnessClient{}, inW, outR)
	init := acp.InitializeResponse{AgentCapabilities: acp.AgentCapabilities{SessionCapabilities: acp.SessionCapabilities{Close: &acp.SessionCloseCapabilities{}}}}
	start := time.Now()
	(&harnessExecutor{}).closeACPSession(t.Context(), conn, init, "s")
	require.Less(t, time.Since(start), acpCloseTimeout+10*time.Second)
	require.GreaterOrEqual(t, time.Since(start), acpCloseTimeout/2, "the blocked write must have been attempted")
	_ = inR.Close()
	_ = outW.Close()
	select {
	case <-conn.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("connection did not end after teardown")
	}
}

// A close that fails or times out as the step deadline passes logs no
// warning, even when the wait picks the close result over the step context.
func TestACPCloseAfterStepEnd(t *testing.T) {
	t.Parallel()
	init := acp.InitializeResponse{AgentCapabilities: acp.AgentCapabilities{SessionCapabilities: acp.SessionCapabilities{Close: &acp.SessionCloseCapabilities{}}}}
	for _, tc := range []struct {
		name      string
		failWrite bool
	}{
		{name: "fails", failWrite: true},
		{name: "times out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inR, inW := io.Pipe()
			outR, outW := io.Pipe()
			t.Cleanup(func() {
				_ = inR.Close()
				_ = outW.Close()
			})
			if tc.failWrite {
				_ = inR.Close()
			}
			conn := acp.NewClientSideConnection(&acpHarnessClient{}, inW, outR)
			var stderr bytes.Buffer
			ctx := &endsAfterFirstCheck{Context: t.Context(), done: make(chan struct{})}
			(&harnessExecutor{stderr: &stderr}).closeACPSession(ctx, conn, init, "s")
			require.Empty(t, stderr.String())
		})
	}
}

// endsAfterFirstCheck is a step context that is live when first checked and
// has passed its deadline from then on, so a wait on it cannot win the race
// against a close result that arrives in the meantime.
type endsAfterFirstCheck struct {
	context.Context
	checked atomic.Bool
	done    chan struct{}
}

func (c *endsAfterFirstCheck) Done() <-chan struct{} { return c.done }

func (c *endsAfterFirstCheck) Err() error {
	if c.checked.CompareAndSwap(false, true) {
		return nil
	}
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	return context.DeadlineExceeded
}
