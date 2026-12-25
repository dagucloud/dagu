// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/coder/websocket"
	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// acpWebSocketPeer is a fake ACP WebSocket agent and what it has seen.
type acpWebSocketPeer struct {
	server    *httptest.Server
	prompted  <-chan struct{}
	cancelled <-chan struct{}
	closed    <-chan string
}

// newACPWebSocketPeer serves independent JSON-RPC messages, including batched frames.
func newACPWebSocketPeer(t *testing.T, tls bool) (*httptest.Server, <-chan struct{}, <-chan struct{}) {
	peer := startACPWebSocketPeer(t, tls)
	return peer.server, peer.prompted, peer.cancelled
}

// startACPWebSocketPeer also exposes the sessions closed with session/close.
func startACPWebSocketPeer(t *testing.T, tls bool) acpWebSocketPeer {
	t.Helper()
	prompted, cancelled, closed := make(chan struct{}, 10), make(chan struct{}, 10), make(chan string, 10)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("authenticate") {
			assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
			assert.Equal(t, "test-value", r.Header.Get("X-Agent"))
			assert.Equal(t, "acp-ws.internal", r.Host)
			assert.NotContains(t, r.Header.Get("Sec-WebSocket-Protocol"), "bearer.test-token")
		}
		socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"acp.v1"}})
		if !assert.NoError(t, err) {
			return
		}
		defer func() { _ = socket.CloseNow() }()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		var promptID any
		sid, configLog := "remote", ""
		send := func(messages ...any) {
			var frame bytes.Buffer
			for _, message := range messages {
				_ = json.NewEncoder(&frame).Encode(message)
			}
			assert.NoError(t, socket.Write(ctx, websocket.MessageText, bytes.TrimSuffix(frame.Bytes(), []byte("\n"))))
		}
		result := func(id, value any) any {
			return map[string]any{"jsonrpc": "2.0", "id": id, "result": value}
		}
		for {
			kind, data, err := socket.Read(ctx)
			if err != nil {
				return
			}
			assert.Equal(t, websocket.MessageText, kind)
			assert.True(t, bytes.HasSuffix(data, []byte("\n")), "stdio bridges need the NDJSON delimiter in outgoing frames")
			var msg struct {
				ID     any
				Method string
				Params struct {
					Cwd       string
					SessionID string `json:"sessionId"`
					Prompt    []struct{ Text string }
					ConfigID  string `json:"configId"`
					Value     string
				}
				Result json.RawMessage
			}
			if !assert.NoError(t, json.Unmarshal(data, &msg)) {
				return
			}
			switch msg.Method {
			case "initialize":
				send(result(msg.ID, map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"loadSession": r.URL.Path != "/noload", "sessionCapabilities": acpCloseCapability(r.URL.Path)}}))
			case "session/load":
				if msg.Params.SessionID == "missing" {
					send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32602, "message": "unknown session"}})
					continue
				}
				sid = msg.Params.SessionID
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
					"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "history;"}},
				}}, result(msg.ID, map[string]any{}))
			case "session/new":
				assert.Equal(t, "/remote/workspace", msg.Params.Cwd)
				created := map[string]any{"sessionId": "remote"}
				if r.URL.Path == "/config" {
					created["configOptions"] = acpModelOptions("small")
				}
				send(result(msg.ID, created))
			case "session/set_config_option":
				configLog += msg.Params.ConfigID + "=" + msg.Params.Value + ";"
				send(result(msg.ID, map[string]any{"configOptions": acpModelOptions(msg.Params.Value)}))
			case "session/prompt":
				prompted <- struct{}{}
				promptID = msg.ID
				switch r.URL.Path {
				case "/wait", "/cancel", "/closewait":
					continue
				case "/closerefuse":
					send(result(msg.ID, map[string]any{"stopReason": "refusal"}))
					continue
				case "/drop":
					return
				case "/binary":
					_ = socket.Write(ctx, websocket.MessageBinary, []byte(`{}`))
					continue
				case "/permission":
					send(map[string]any{"jsonrpc": "2.0", "id": "permission", "method": "session/request_permission", "params": map[string]any{
						"sessionId": "remote", "toolCall": map[string]any{"toolCallId": "tool"},
						"options": []any{map[string]any{"optionId": "once", "name": "Allow", "kind": "allow_once"}},
					}})
					continue
				}
				if len(msg.Params.Prompt) == 0 {
					t.Error("missing prompt")
					return
				}
				update := func(text string) any {
					return map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
						"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}},
					}}
				}
				if r.URL.Path == "/config" {
					msg.Params.Prompt[0].Text = configLog
				}
				send(update("remote:"), update(msg.Params.Prompt[0].Text), result(msg.ID, map[string]any{"stopReason": "end_turn"}))
			case "session/close":
				closed <- msg.Params.SessionID
				switch r.URL.Path {
				case "/closehang":
					continue
				case "/closefail":
					send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32603, "message": "close broke"}})
				case "/closemissing":
					send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32002, "message": "unknown session"}})
				default:
					send(result(msg.ID, map[string]any{}))
				}
			case "session/cancel":
				cancelled <- struct{}{}
				if r.URL.Path == "/cancel" {
					send(result(promptID, map[string]any{"stopReason": "cancelled"}))
				}
			default:
				if msg.ID == "permission" {
					assert.True(t, strings.Contains(string(msg.Result), "selected") || strings.Contains(string(msg.Result), "cancelled"))
					send(result(promptID, map[string]any{"stopReason": "end_turn"}))
				}
			}
		}
	})
	var server *httptest.Server
	if tls {
		server = httptest.NewTLSServer(handler)
	} else {
		server = httptest.NewServer(handler)
	}
	t.Cleanup(server.Close)
	return acpWebSocketPeer{server: server, prompted: prompted, cancelled: cancelled, closed: closed}
}

// acpCloseCapability advertises session/close on the /close* peer paths.
func acpCloseCapability(path string) map[string]any {
	if !strings.HasPrefix(path, "/close") {
		return map[string]any{}
	}
	return map[string]any{"close": map[string]any{}}
}

// runACPWebSocketClose runs one step against the /path peer and returns the
// outcome and the session closed by the peer ("" if none).
func runACPWebSocketClose(t *testing.T, path, session string, expireOnClose bool) acpCloseRun {
	t.Helper()
	peer := startACPWebSocketPeer(t, false)
	server := peer.server
	def := &ir.HarnessDefinition{Protocol: "acp", Transport: "websocket", URL: strings.Replace(server.URL, "http", "ws", 1) + path, Cwd: "/remote/workspace"}
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "remote", "session": session}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
	ctx := newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	exec, newErr := newHarness(ctx, step)
	require.NoError(t, newErr)
	var o, e bytes.Buffer
	exec.SetStdout(&o)
	exec.SetStderr(&e)
	runCtx, seen := context.Context(ctx), make(chan string, 1)
	if expireOnClose {
		// The deadline passes while the peer holds the close request.
		ready := make(chan struct{})
		go func() {
			select {
			case id := <-peer.closed:
				seen <- id
				close(ready)
			case <-ctx.Done():
			}
		}()
		runCtx = expireWhen(ctx, ready)
	}
	run := acpCloseRun{err: exec.Run(runCtx), out: o.String(), stderr: e.String()}
	select {
	case run.closed = <-peer.closed:
	case run.closed = <-seen:
	default:
	}
	return run
}

// TestACPWebSocketClose checks that an opened session is closed when the agent
// advertises session/close, and that close problems never change the result.
func TestACPWebSocketClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, session string
		wantClosed          string
		wantError           string
		wantWarning         bool
		expireOnClose       bool
	}{
		{name: "unsupported", path: "/echo"},
		// The deadline passes while close is pending; the finished turn stands.
		{name: "deadline during close", path: "/closehang", wantClosed: "remote", expireOnClose: true},
		{name: "new", path: "/close", wantClosed: "remote"},
		{name: "loaded", path: "/close", session: "prev", wantClosed: "prev"},
		{name: "unknown", path: "/closemissing", wantClosed: "remote"},
		{name: "fails", path: "/closefail", wantClosed: "remote", wantWarning: true},
		{name: "hangs", path: "/closehang", wantClosed: "remote", wantWarning: true},
		{name: "failed turn", path: "/closerefuse", wantClosed: "remote", wantError: "refusal"},
		{name: "failed load", path: "/close", session: "missing", wantError: "unknown session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := runACPWebSocketClose(t, tc.path, tc.session, tc.expireOnClose)
			if tc.wantError != "" {
				require.ErrorContains(t, run.err, tc.wantError)
				require.Empty(t, run.out)
			} else {
				require.NoError(t, run.err, run.stderr)
				require.Equal(t, "remote:hello", run.out)
			}
			assert.Equal(t, tc.wantClosed, run.closed)
			assert.Equal(t, tc.wantWarning, strings.Contains(run.stderr, "session/close failed"), run.stderr)
		})
	}
}

// TestACPWebSocketCloseThenLoad checks that closing releases active resources
// only: the closed session can be loaded by the next run.
func TestACPWebSocketCloseThenLoad(t *testing.T) {
	t.Parallel()
	first := runACPWebSocketClose(t, "/close", "", false)
	require.NoError(t, first.err)
	require.Equal(t, "remote", first.closed)
	second := runACPWebSocketClose(t, "/close", first.closed, false)
	require.NoError(t, second.err, second.stderr)
	require.Equal(t, "remote:hello", second.out, "replayed history must not reach stdout")
	require.Equal(t, "remote", second.closed)
}

// TestACPWebSocketConfig checks that session_config is applied before the
// prompt and that an option the agent does not offer fails the attempt.
func TestACPWebSocketConfig(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, value, want, wantError string
	}{
		{name: "valid", value: "big", want: "remote:model=big;"},
		{name: "invalid", value: "huge", wantError: `"model" does not offer value "huge"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server, _, _ := newACPWebSocketPeer(t, false)
			def := &ir.HarnessDefinition{Protocol: "acp", Transport: "websocket", URL: strings.Replace(server.URL, "http", "ws", 1) + "/config", Cwd: "/remote/workspace"}
			cfg := map[string]any{"provider": "remote", "session_config": []any{map[string]any{"model": tc.value}}}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: cfg}, Commands: []ir.CommandEntry{{Command: "hello"}}}
			ctx, cancel := context.WithTimeout(newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step), 5*time.Second)
			defer cancel()
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			var out bytes.Buffer
			exec.SetStdout(&out)
			err = exec.Run(ctx)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.Empty(t, out.String())
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, out.String())
		})
	}
}

// Heartbeats must be WebSocket control frames, not invented ACP methods.
func TestACPHeartbeat(t *testing.T) {
	pinged, text := make(chan struct{}, 1), make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OnPingReceived: func(context.Context, []byte) bool {
			select {
			case pinged <- struct{}{}:
			default:
			}
			return true
		}})
		if !assert.NoError(t, err) {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		if _, _, err := conn.Read(r.Context()); err == nil {
			text <- struct{}{}
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	conn, response, err := websocket.Dial(ctx, strings.Replace(server.URL, "http", "ws", 1), nil)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	readerDone := make(chan struct{})
	go func() { defer close(readerDone); _, _, _ = conn.Read(ctx) }()
	beatDone := make(chan struct{})
	go func() { defer close(beatDone); keepACPWebSocketAlive(ctx, conn, 10*time.Millisecond) }()
	defer func() { cancel(); _ = conn.CloseNow(); <-readerDone; <-beatDone }()
	select {
	case <-pinged:
	case <-text:
		t.Fatal("heartbeat sent an ACP application message")
	case <-ctx.Done():
		t.Fatal("no WebSocket ping received")
	}
}

func TestACPBearerSubprotocol(t *testing.T) {
	for _, token := range []string{"test.jwt.signature", "base64-secret==", "slash/secret"} {
		for _, enabled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", token, enabled), func(t *testing.T) {
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					assert.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
					if enabled {
						assert.Contains(t, r.Header.Get("Sec-WebSocket-Protocol"), "bearer."+token)
					} else {
						assert.NotContains(t, r.Header.Get("Sec-WebSocket-Protocol"), token)
					}
					conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"acp.v1"}})
					if assert.NoError(t, err) {
						_ = conn.CloseNow()
					}
				}))
				defer server.Close()
				def := &ir.HarnessDefinition{URL: strings.Replace(server.URL, "http", "ws", 1), BearerSubprotocol: enabled, Headers: map[string]string{"Authorization": "Bearer " + token}}
				conn, err := dialACPWebSocket(t.Context(), def, acpRemoteDefaultHTTPClient)
				if enabled && token != "test.jwt.signature" {
					require.Error(t, err)
					require.NotContains(t, err.Error(), token)
					require.Zero(t, requests.Load())
					return
				}
				require.NoError(t, err)
				_ = conn.CloseNow()
			})
		}
	}
}

// TestACPWebSocket checks remote framing, authentication, permissions, and failures.
// The deadline of the wait run passes once its prompt reached the peer.
func TestACPWebSocket(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path, policy, wantError string
		container               bool
	}{
		{path: "/echo?authenticate=1"},
		// A DAG-level container applies to local steps, not to remote agents.
		{path: "/echo?container=1", container: true},
		{path: "/permission", policy: "allow"},
		{path: "/permission", wantError: "permission request denied"},
		{path: "/drop", wantError: "remote ACP"},
		{path: "/binary", wantError: "remote ACP"},
		{path: "/wait", wantError: "deadline exceeded"},
	} {
		t.Run(tc.path+tc.policy, func(t *testing.T) {
			t.Parallel()
			server, prompted, cancelled := newACPWebSocketPeer(t, false)
			def := &ir.HarnessDefinition{Protocol: "acp", Transport: "websocket", URL: strings.Replace(server.URL, "http", "ws", 1) + tc.path, Cwd: "/remote/workspace",
				Headers: map[string]string{"Authorization": "Bearer ${ACP_TOKEN}", "X-Agent": "test-value", "Host": "acp-ws.internal"}}
			cfg := map[string]any{"provider": "remote"}
			if tc.policy != "" {
				cfg["acp_permission"] = tc.policy
			}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: cfg}, Commands: []ir.CommandEntry{{Command: "hello"}}, Script: "context"}
			dag := &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}
			if tc.container {
				dag.Container = &ir.Container{Image: "alpine"}
			}
			ctx := newHarnessTestContext(t, dag, step, "ACP_TOKEN=test-token")
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			var out, stderr bytes.Buffer
			exec.SetStdout(&out)
			exec.SetStderr(&stderr)
			runCtx := context.Context(ctx)
			if tc.path == "/wait" {
				runCtx = expireWhen(ctx, prompted)
			}
			err = exec.Run(runCtx)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.Empty(t, out.String())
			} else {
				require.NoError(t, err)
				if strings.HasPrefix(tc.path, "/echo") {
					require.Equal(t, "remote:hello\n\ncontext", out.String())
				}
			}
			require.Equal(t, "Bearer ${ACP_TOKEN}", def.Headers["Authorization"])
			require.NotContains(t, stderr.String(), "unencrypted", "loopback endpoints need no cleartext warning")
			if tc.path == "/wait" {
				select {
				case <-cancelled:
				case <-time.After(time.Second):
					t.Fatal("agent did not receive session/cancel")
				}
			}
		})
	}
}

// TestACPWebSocketTLS checks certificate verification and trusted wss connections.
func TestACPWebSocketTLS(t *testing.T) {
	server, _, _ := newACPWebSocketPeer(t, true)
	def := &ir.HarnessDefinition{Protocol: "acp", Transport: "websocket", URL: strings.Replace(server.URL, "https", "wss", 1), Cwd: "/remote/workspace"}
	_, err := dialACPWebSocket(t.Context(), def, acpRemoteDefaultHTTPClient)
	require.ErrorContains(t, err, "connection failed")
	require.ErrorContains(t, err, "x509", "the certificate failure should be reported")
	socket, err := dialACPWebSocket(t.Context(), def, server.Client())
	require.NoError(t, err)
	defer func() { _ = socket.CloseNow() }()
	var out bytes.Buffer
	stream := &acpWebSocketStream{ctx: t.Context(), conn: socket}
	client := &acpHarnessClient{out: &out}
	conn := acp.NewClientSideConnection(client, stream, stream)
	defer func() { _ = socket.CloseNow(); <-conn.Done() }()
	e := &harnessExecutor{}
	require.NoError(t, e.acpTurn(t.Context(), conn, client, def.Cwd, "hello"))
	require.Equal(t, "remote:hello", out.String())
}

// TestACPWebSocketStop verifies explicit cancellation without remote fallback.
func TestACPWebSocketStop(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		intent     cmdutil.TerminationIntent
		exitCode   int
	}{
		// The /cancel peer ends the turn itself after session/cancel.
		{name: "graceful", path: "/cancel", intent: cmdutil.TerminationFromSignal(syscall.SIGTERM), exitCode: 143},
		{name: "force", path: "/wait", intent: cmdutil.ForceTermination(), exitCode: 137},
		// An agent that supports session/close gets none after a Stop.
		{name: "no close", path: "/closewait", intent: cmdutil.ForceTermination(), exitCode: 137},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := startACPWebSocketPeer(t, false)
			server, prompted, cancelled, closed := peer.server, peer.prompted, peer.cancelled, peer.closed
			def := &ir.HarnessDefinition{Protocol: "acp", Transport: "websocket", URL: strings.Replace(server.URL, "http", "ws", 1) + tc.path, Cwd: "/remote/workspace"}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "remote", "fallback": []any{map[string]any{"provider": "remote"}}}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
			ctx := newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step)
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			e := exec.(*harnessExecutor)
			done := make(chan error, 1)
			go func() { done <- e.Run(ctx) }()
			select {
			case <-prompted:
			case <-time.After(5 * time.Second):
				t.Fatal("agent did not receive prompt")
			}
			require.NoError(t, e.Stop(tc.intent))
			select {
			case err := <-done:
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, tc.exitCode, e.ExitCode())
			case <-time.After(5 * time.Second):
				t.Fatal("remote ACP did not stop")
			}
			require.Empty(t, prompted)
			require.Empty(t, closed, "a stopped step sends no session/close")
			select {
			case <-cancelled:
			case <-time.After(time.Second):
				t.Fatal("agent did not receive session/cancel")
			}
		})
	}
}

// TestACPRemoteInheritedOptions covers a provider chosen by a variable that
// resolves to a remote agent: DAG-level options it inherited are dropped, while
// options set on the step itself are still rejected.
func TestACPRemoteInheritedOptions(t *testing.T) {
	t.Parallel()
	server, _, _ := newACPWebSocketPeer(t, false)
	def := &ir.HarnessDefinition{Protocol: "acp", Transport: "websocket", URL: strings.Replace(server.URL, "http", "ws", 1) + "/echo", Cwd: "/remote/workspace"}
	for _, tc := range []struct {
		name      string
		inherited any
		wantError string
	}{
		{name: "inherited", inherited: []string{"model"}},
		{name: "persisted", inherited: []any{"model"}},
		{name: "explicit", wantError: `does not accept CLI option "model"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "remote", "model": "sonnet"}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
			if tc.inherited != nil {
				step.ExecutorConfig.Metadata = map[string]any{ir.HarnessInheritedOptionsKey: tc.inherited}
			}
			ctx := newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step)
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			var out bytes.Buffer
			exec.SetStdout(&out)
			err = exec.Run(ctx)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "remote:hello", out.String())
		})
	}
}

// TestACPCleartextWarning flags credentials sent unencrypted beyond the local host.
func TestACPCleartextWarning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		url  string
		warn bool
	}{
		{url: "ws://192.0.2.1:9/acp", warn: true},
		{url: "wss://192.0.2.1:9/acp"},
		{url: "ws://127.0.0.1:9/acp"},
	} {
		t.Run(tc.url, func(t *testing.T) {
			t.Parallel()
			def := &ir.HarnessDefinition{Protocol: "acp", Transport: "websocket", URL: tc.url, Cwd: "/remote/workspace", Headers: map[string]string{"Authorization": "Bearer token"}}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "remote"}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
			ctx := newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step)
			ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
			defer cancel()
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			var stderr bytes.Buffer
			exec.SetStderr(&stderr)
			require.Error(t, exec.Run(ctx))
			require.Equal(t, tc.warn, strings.Contains(stderr.String(), "unencrypted"), stderr.String())
		})
	}
}

// TestACPWebSocketDialFailure protects credentials and rejects handshake redirects.
func TestACPWebSocketDialFailure(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer server.Close()
	def := &ir.HarnessDefinition{URL: strings.Replace(server.URL, "http", "ws", 1) + "?token=secret", Headers: map[string]string{"Authorization": "Bearer secret"}}
	_, err := dialACPWebSocket(t.Context(), def, acpRemoteDefaultHTTPClient)
	require.ErrorContains(t, err, "HTTP 302")
	require.NotContains(t, err.Error(), "secret")
	require.False(t, redirected.Load())
}

// TestACPWebSocketFallback verifies that a disconnected remote can use another provider.
func TestACPWebSocketFallback(t *testing.T) {
	server, _, _ := newACPWebSocketPeer(t, false)
	dag := &ir.DAG{Harnesses: ir.HarnessDefinitions{}}
	for _, name := range []string{"drop", "echo"} {
		dag.Harnesses[name] = &ir.HarnessDefinition{Protocol: "acp", Transport: "websocket", URL: strings.Replace(server.URL, "http", "ws", 1) + "/" + name, Cwd: "/remote/workspace"}
	}
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "drop", "fallback": []any{map[string]any{"provider": "echo"}}}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
	ctx := newHarnessTestContext(t, dag, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out, stderr bytes.Buffer
	exec.SetStdout(&out)
	exec.SetStderr(&stderr)
	require.NoError(t, exec.Run(ctx))
	require.Equal(t, "remote:hello", out.String())
	require.Contains(t, stderr.String(), "trying fallback")
}

// TestACPWebSocketSession checks session loading without replayed history, and its failures.
func TestACPWebSocketSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ path, session, wantError string }{
		{path: "/echo", session: "prev"},
		{path: "/noload", session: "prev", wantError: "does not support loading sessions"},
		{path: "/echo", session: "missing", wantError: "unknown session"},
	} {
		t.Run(tc.path+tc.session, func(t *testing.T) {
			t.Parallel()
			server, _, _ := newACPWebSocketPeer(t, false)
			def := &ir.HarnessDefinition{Protocol: "acp", Transport: "websocket", URL: strings.Replace(server.URL, "http", "ws", 1) + tc.path, Cwd: "/remote/workspace"}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "remote", "session": tc.session, "fallback": []any{map[string]any{"provider": "remote"}}}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
			ctx := newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step)
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			var out bytes.Buffer
			exec.SetStdout(&out)
			err = exec.Run(ctx)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.Empty(t, out.String())
				return
			}
			require.NoError(t, err)
			require.Equal(t, "remote:hello", out.String())
		})
	}
}
