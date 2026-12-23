// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// acpHTTPPeer is a fake ACP HTTP agent and the requests it has seen.
type acpHTTPPeer struct {
	server    *httptest.Server
	prompted  <-chan struct{}
	cancelled <-chan struct{}
	deleted   *atomic.Int32
	closed    <-chan string
	// hosts holds the distinct Host values of the requests received.
	hosts *sync.Map
}

// receivedHosts returns the distinct Host values of the requests received.
func (p acpHTTPPeer) receivedHosts() []string {
	var hosts []string
	p.hosts.Range(func(host, _ any) bool {
		hosts = append(hosts, host.(string))
		return true
	})
	return hosts
}

// acpHTTPCloseCapability advertises session/close in the "close" mode.
func acpHTTPCloseCapability(mode string) map[string]any {
	if mode != "close" {
		return map[string]any{}
	}
	return map[string]any{"close": map[string]any{}}
}

// newACPHTTPPeer checks ACP connection/session headers and independent SSE routing.
func newACPHTTPPeer(t *testing.T, mode string) acpHTTPPeer {
	t.Helper()
	connection, session := make(chan any, 10), make(chan any, 10)
	promptIDs := make(chan any, 1)
	prompted, cancelled, closed := make(chan struct{}, 1), make(chan struct{}, 1), make(chan string, 10)
	deleted := new(atomic.Int32)
	hosts := new(sync.Map)
	configLog := ""
	result := func(id, value any) any { return map[string]any{"jsonrpc": "2.0", "id": id, "result": value} }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		hosts.Store(r.Host, struct{}{})
		if mode == "unauthorized" {
			http.Error(w, "secret diagnostic", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Acp-Connection-Id") == "" {
			assert.Equal(t, http.MethodPost, r.Method)
			http.SetCookie(w, &http.Cookie{Name: "affinity", Value: "node1", Path: "/"})
			if mode != "missing-id" {
				w.Header().Set("Acp-Connection-Id", "connection")
			}
			w.Header().Set("Content-Type", "application/json")
			var request struct{ ID any }
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
			_ = json.NewEncoder(w).Encode(result(request.ID, map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"loadSession": mode != "noload", "sessionCapabilities": acpHTTPCloseCapability(mode)}}))
			return
		}
		assert.Equal(t, "connection", r.Header.Get("Acp-Connection-Id"))
		cookie, err := r.Cookie("affinity")
		if assert.NoError(t, err) {
			assert.Equal(t, "node1", cookie.Value)
		}
		switch r.Method {
		case http.MethodGet:
			assert.Equal(t, "text/event-stream", r.Header.Get("Accept"))
			queue := connection
			if r.Header.Get("Acp-Session-Id") != "" {
				assert.Equal(t, "session", r.Header.Get("Acp-Session-Id"))
				queue = session
			}
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, _ = fmt.Fprint(w, ": ready\n\n")
			w.(http.Flusher).Flush()
			if mode == "drop" && queue == session {
				return
			}
			for {
				select {
				case msg := <-queue:
					data, _ := json.MarshalIndent(msg, "", "  ")
					for line := range bytes.SplitSeq(data, []byte("\n")) {
						_, _ = fmt.Fprintf(w, "data: %s\n", line)
					}
					_, _ = fmt.Fprint(w, "\n")
					w.(http.Flusher).Flush()
				case <-r.Context().Done():
					return
				}
			}
		case http.MethodDelete:
			deleted.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case http.MethodPost:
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
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&msg)) {
				return
			}
			w.WriteHeader(http.StatusAccepted)
			switch msg.Method {
			case "session/load":
				assert.Equal(t, "session", r.Header.Get("Acp-Session-Id"))
				if mode == "badsession" {
					session <- map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32602, "message": "unknown session"}}
					return
				}
				session <- map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
					"sessionId": "session", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "history;"}},
				}}
				session <- result(msg.ID, map[string]any{})
			case "session/new":
				assert.Equal(t, "/remote/workspace", msg.Params.Cwd)
				created := map[string]any{"sessionId": "session"}
				if mode == "config" {
					created["configOptions"] = acpModelOptions("small")
				}
				connection <- result(msg.ID, created)
			case "session/set_config_option":
				assert.Equal(t, "session", r.Header.Get("Acp-Session-Id"))
				configLog += msg.Params.ConfigID + "=" + msg.Params.Value + ";"
				session <- result(msg.ID, map[string]any{"configOptions": acpModelOptions(msg.Params.Value)})
			case "session/prompt":
				assert.Equal(t, "session", r.Header.Get("Acp-Session-Id"))
				prompted <- struct{}{}
				if mode == "wait" {
					return
				}
				if mode == "permission" {
					promptIDs <- msg.ID
					session <- map[string]any{"jsonrpc": "2.0", "id": "permission", "method": "session/request_permission", "params": map[string]any{
						"sessionId": "session", "toolCall": map[string]any{"toolCallId": "tool"},
						"options": []any{map[string]any{"optionId": "once", "name": "Allow", "kind": "allow_once"}},
					}}
					// The prompt response is emitted after the callback POST below.
					return
				}
				if !assert.Len(t, msg.Params.Prompt, 1) {
					return
				}
				reply := msg.Params.Prompt[0].Text
				if mode == "config" {
					reply = configLog
				}
				session <- map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
					"sessionId": "session", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "http:" + reply}},
				}}
				session <- result(msg.ID, map[string]any{"stopReason": "end_turn"})
			case "session/close":
				closed <- r.Header.Get("Acp-Session-Id")
				session <- result(msg.ID, map[string]any{})
			case "session/cancel":
				assert.Equal(t, "session", r.Header.Get("Acp-Session-Id"))
				cancelled <- struct{}{}
			case "":
				assert.Equal(t, "session", r.Header.Get("Acp-Session-Id"))
				assert.True(t, strings.Contains(string(msg.Result), "selected") || strings.Contains(string(msg.Result), "cancelled"))
				session <- result(<-promptIDs, map[string]any{"stopReason": "end_turn"})
			}
		}
	}))
	t.Cleanup(server.Close)
	return acpHTTPPeer{server: server, prompted: prompted, cancelled: cancelled, deleted: deleted, closed: closed, hosts: hosts}
}

// TestACPHTTP checks real POST/SSE/DELETE exchanges, cookies, and permission callbacks.
func TestACPHTTP(t *testing.T) {
	for _, mode := range []string{"echo", "permission", "denied", "unauthorized", "missing-id", "drop"} {
		t.Run(mode, func(t *testing.T) {
			peerMode := mode
			if mode == "denied" {
				peerMode = "permission"
			}
			peer := newACPHTTPPeer(t, peerMode)
			headers := map[string]string{"Authorization": "Bearer ${ACP_TOKEN}"}
			if mode == "echo" {
				headers["Host"] = "acp.example.internal"
			}
			def := &ir.HarnessDefinition{Protocol: "acp", Transport: "http", URL: peer.server.URL, Cwd: "/remote/workspace", Headers: headers}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "remote", "acp_permission": "allow"}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
			if mode == "denied" {
				step.ExecutorConfig.Config["acp_permission"] = "deny"
			}
			ctx := newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step, "ACP_TOKEN=test-token")
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			var out bytes.Buffer
			exec.SetStdout(&out)
			err = exec.Run(ctx)
			if mode == "unauthorized" {
				require.ErrorContains(t, err, "HTTP 401")
				require.NotContains(t, err.Error(), "secret")
				require.Empty(t, out.String())
				return
			}
			if mode == "missing-id" {
				require.ErrorContains(t, err, "Acp-Connection-Id")
				return
			}
			if mode == "drop" || mode == "denied" {
				require.Error(t, err)
				require.Empty(t, out.String())
				require.EqualValues(t, 1, peer.deleted.Load())
				return
			}
			require.NoError(t, err)
			require.EqualValues(t, 1, peer.deleted.Load())
			if mode == "echo" {
				require.Equal(t, "http:hello", out.String())
				assert.Equal(t, []string{"acp.example.internal"}, peer.receivedHosts())
			}
		})
	}
}

// TestACPHTTPConfig checks that session_config is applied before the prompt
// and that an option the agent does not offer fails the attempt.
func TestACPHTTPConfig(t *testing.T) {
	for _, tc := range []struct {
		name, value, want, wantError string
	}{
		{name: "valid", value: "big", want: "http:model=big;"},
		{name: "invalid", value: "huge", wantError: `"model" does not offer value "huge"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := newACPHTTPPeer(t, "config")
			def := &ir.HarnessDefinition{Protocol: "acp", Transport: "http", URL: peer.server.URL, Cwd: "/remote/workspace", Headers: map[string]string{"Authorization": "Bearer ${ACP_TOKEN}"}}
			cfg := map[string]any{"provider": "remote", "session_config": []any{map[string]any{"model": tc.value}}}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: cfg}, Commands: []ir.CommandEntry{{Command: "hello"}}}
			ctx, cancel := context.WithTimeout(newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step, "ACP_TOKEN=test-token"), 5*time.Second)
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

// TestACPHTTPStop checks cancellation routing, DELETE cleanup, and bounded shutdown.
func TestACPHTTPStop(t *testing.T) {
	peer := newACPHTTPPeer(t, "wait")
	def := &ir.HarnessDefinition{Protocol: "acp", Transport: "http", URL: peer.server.URL, Cwd: "/remote/workspace", Headers: map[string]string{"Authorization": "Bearer test-token"}}
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "remote"}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
	ctx := newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- exec.Run(ctx) }()
	select {
	case <-peer.prompted:
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP agent did not receive prompt")
	}
	require.NoError(t, exec.(*harnessExecutor).Stop(cmdutil.ForceTermination()))
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP agent did not stop")
	}
	select {
	case <-peer.cancelled:
	case <-time.After(time.Second):
		t.Fatal("HTTP agent did not receive cancellation")
	}
	require.EqualValues(t, 1, peer.deleted.Load())
}

// TestACPWSS verifies a full executor turn over TLS using an explicit private CA.
func TestACPWSS(t *testing.T) {
	server, _, _ := newACPWebSocketPeer(t, true)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.TLS.Certificates[0].Certificate[0]}), 0o600))
	def := &ir.HarnessDefinition{Protocol: "acp", Transport: "websocket", URL: strings.Replace(server.URL, "https", "wss", 1), Cwd: "/remote/workspace", CAFile: caFile}
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "remote"}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
	ctx := newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out bytes.Buffer
	exec.SetStdout(&out)
	require.NoError(t, exec.Run(ctx))
	require.Equal(t, "remote:hello", out.String())
}

// TestACPHTTPS verifies TLS verification and HTTP/2 multiplexing of scoped SSE streams.
func TestACPHTTPS(t *testing.T) {
	peer := newACPHTTPPeer(t, "echo")
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, 2, r.ProtoMajor)
		peer.server.Config.Handler.ServeHTTP(w, r)
	}))
	server.EnableHTTP2 = true
	var connections atomic.Int32
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
		if state == http.StateClosed {
			connections.Add(-1)
		}
	}
	server.StartTLS()
	defer server.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.TLS.Certificates[0].Certificate[0]}), 0o600))
	def := &ir.HarnessDefinition{Protocol: "acp", Transport: "http", URL: server.URL, Cwd: "/remote/workspace", Headers: map[string]string{"Authorization": "Bearer test-token"}, CAFile: caFile}
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "remote"}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
	ctx := newHarnessTestContext(t, &ir.DAG{Harnesses: ir.HarnessDefinitions{"remote": def}}, step)
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	var out bytes.Buffer
	exec.SetStdout(&out)
	require.NoError(t, exec.Run(ctx))
	require.Equal(t, "http:hello", out.String())
	require.EqualValues(t, 1, peer.deleted.Load())
	require.Eventually(t, func() bool { return connections.Load() == 0 }, time.Second, 10*time.Millisecond, "private CA transport left an idle connection open")
}

// TestACPRemoteClientReleaseClosesBusyConnections verifies that releasing a
// private CA client closes a connection still carrying a request, which
// closing idle connections leaves open.
func TestACPRemoteClientReleaseClosesBusyConnections(t *testing.T) {
	streaming, stop := make(chan struct{}), make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(streaming)
		// The stream lasts until the client goes, or the test ends, so a
		// failure does not hold the server open.
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	server.EnableHTTP2 = true
	var open atomic.Int32
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed, http.StateHijacked:
			open.Add(-1)
		case http.StateActive, http.StateIdle:
			// An open connection changing state is already counted.
		}
	}
	server.StartTLS()
	defer server.Close()
	defer close(stop)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.TLS.Certificates[0].Certificate[0]}), 0o600))
	client, release, err := acpRemoteHTTPClient(caFile, t.TempDir())
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		response, err := client.Get(server.URL)
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		done <- err
	}()
	select {
	case <-streaming:
	case <-time.After(5 * time.Second):
		t.Fatal("the request did not reach the server")
	}
	release()
	select {
	case err := <-done:
		require.Error(t, err, "the busy connection was closed under the request")
	case <-time.After(5 * time.Second):
		t.Fatal("release left the busy connection open")
	}
	require.Eventually(t, func() bool { return open.Load() == 0 }, 5*time.Second, 10*time.Millisecond)

	response, err := client.Get(server.URL)
	if err == nil {
		_ = response.Body.Close()
	}
	require.Error(t, err, "a released client dials nothing new")
}

// TestACPHTTPSession checks session loading without replayed history, and its failures.
func TestACPHTTPSession(t *testing.T) {
	for _, tc := range []struct{ mode, session, wantError, wantClosed string }{
		{mode: "echo", session: "session"},
		{mode: "close", wantClosed: "session"},
		{mode: "close", session: "session", wantClosed: "session"},
		{mode: "noload", session: "session", wantError: "does not support loading sessions"},
		{mode: "badsession", session: "session", wantError: "unknown session"},
	} {
		t.Run(tc.mode+tc.session, func(t *testing.T) {
			peer := newACPHTTPPeer(t, tc.mode)
			def := &ir.HarnessDefinition{Protocol: "acp", Transport: "http", URL: peer.server.URL, Cwd: "/remote/workspace", Headers: map[string]string{"Authorization": "Bearer test-token"}}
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
			require.Equal(t, "http:hello", out.String())
			var closedID string
			select {
			case closedID = <-peer.closed:
			default:
			}
			require.Equal(t, tc.wantClosed, closedID)
		})
	}
}
