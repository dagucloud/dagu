// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	mcpKeyEnv  = "DAGU_MCP_API_KEY"
	notRunning = "Dagu is not running"
	// mcpRevision is a protocol revision with sessions, which a restarted
	// server loses.
	mcpRevision = "2025-11-25"
)

// builtinAuthEnv makes a server use builtin authentication with an
// administrator.
var builtinAuthEnv = []string{
	"DAGU_AUTH_MODE=builtin",
	"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
	"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=" + adminPassword,
}

// TestMCPBridgeRelays shows an MCP client calling Dagu through dagu mcp on
// the local socket, as its API key. While the server is stopped, a call
// gets `Dagu is not running`, and calls work again once a server is back,
// in a session that the bridge opens without the client seeing it.
func TestMCPBridgeRelays(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.writeServerProfile(t)
	install.launch(t)
	port := harness.FreePort(t)
	first := install.startSocketServer(t, "start-all", port, builtinAuthEnv...)
	waitForOutput(t, first, serverListening)
	key := createMCPKey(t, port)
	client := startBridge(t, install, key)

	client.callUntilResult("initialize", map[string]any{
		"protocolVersion": mcpRevision,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "conformance", "version": "0"},
	})
	client.notify("notifications/initialized")
	assert.Contains(t, client.call("tools/list", nil), `"dagu_read"`)

	first.Stop()
	reply := client.call("tools/list", nil)
	assert.JSONEq(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":%q}}`, client.lastID, notRunning), reply)

	second := install.startSocketServer(t, "start-all", harness.FreePort(t), builtinAuthEnv...)
	waitForOutput(t, second, serverListening)
	assert.Contains(t, client.callUntilResult("tools/list", nil), `"dagu_read"`)

	require.Equal(t, 0, client.close())
	assert.Equal(t, 1, strings.Count(client.process.Stdout(), `"serverInfo"`))
	assert.NotContains(t, client.process.Output(), key)
}

// TestMCPBridgeNeedsKey shows dagu mcp exiting before it reads input when
// DAGU_MCP_API_KEY is not set.
func TestMCPBridgeNeedsKey(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.writeServerProfile(t)

	result := install.dagu.RunWithStdin(install.env, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), "mcp")

	result.ExpectExitCode(1)
	result.ExpectStderrContains(mcpKeyEnv + " is not set")
	assert.Empty(t, result.Stdout())
}

// TestMCPBridgeCreatesNoFolder shows dagu mcp of a binary without the marker
// answering that Dagu is not running while no runtime folder exists, and
// creating none, so later servers of the install take no start lock.
func TestMCPBridgeCreatesNoFolder(t *testing.T) {
	t.Parallel()
	install := newInstall(t, harness.Binary(t))
	client := startBridge(t, install, "dagu_unused")

	reply := client.call("ping", nil)

	assert.JSONEq(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":%q}}`, client.lastID, notRunning), reply)
	require.Equal(t, 0, client.close())
	assert.NoDirExists(t, filepath.Join(install.folder, runtimeFolder))
}

// TestMCPBridgeRuntimeFolderNotPrivate shows dagu mcp refusing a runtime
// folder that other accounts may use, before it connects.
func TestMCPBridgeRuntimeFolderNotPrivate(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	install.writeServerProfile(t)
	run := filepath.Join(install.folder, runtimeFolder)
	require.NoError(t, os.Mkdir(run, 0o750))
	require.NoError(t, os.Chmod(run, 0o750))

	result := install.run(t, []string{mcpKeyEnv + "=dagu_unused"}, "mcp")

	result.ExpectExitCode(1)
	result.ExpectStderrContains("Runtime folder " + run + " must be private to this account")
}

// createMCPKey creates, over TCP as the administrator, an API key for the
// MCP endpoint, and returns it.
func createMCPKey(t *testing.T, port int) string {
	t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	require.Equal(t, http.StatusCreated, send(t, http.DefaultClient, http.MethodPost, apiURL(port)+"/api-keys", adminToken(t, port), map[string]any{
		"name":             "mcp-client",
		"role":             "viewer",
		"allowedSurfaces":  []string{"mcp"},
		"attributionClass": "service_account",
	}, &created))
	require.NotEmpty(t, created.Key)
	return created.Key
}

// bridgeClient is an MCP client of dagu mcp that sends one line at a time.
type bridgeClient struct {
	t       *testing.T
	process *harness.Process
	input   io.WriteCloser
	// lastID is the ID of the last request.
	lastID int
	// read is the number of lines of the bridge that the client has read.
	read int
}

// startBridge starts dagu mcp of the install with key.
func startBridge(t *testing.T, install *desktopInstall, key string) *bridgeClient {
	t.Helper()
	stdin, input, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = input.Close() })
	env := append([]string{mcpKeyEnv + "=" + key}, install.env...)
	process := install.dagu.StartWithStdin(env, stdin, "mcp")
	// The command holds its own end.
	require.NoError(t, stdin.Close())
	t.Cleanup(func() {
		if t.Failed() {
			process.Stop()
			t.Logf("dagu mcp output:\n%s", process.FailureOutput())
		}
	})
	return &bridgeClient{t: t, process: process, input: input}
}

// call sends a request and returns the reply of the bridge.
func (c *bridgeClient) call(method string, params any) string {
	c.t.Helper()
	c.lastID++
	request := map[string]any{"jsonrpc": "2.0", "id": c.lastID, "method": method}
	if params != nil {
		request["params"] = params
	}
	c.write(request)
	return c.reply(c.lastID)
}

// callUntilResult sends a request until the reply is a result, while the
// server is not yet discoverable.
func (c *bridgeClient) callUntilResult(method string, params any) string {
	c.t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(c.t))
	for {
		reply := c.call(method, params)
		if strings.Contains(reply, `"result"`) {
			return reply
		}
		require.Contains(c.t, reply, notRunning)
		require.True(c.t, time.Now().Before(deadline), "no result for %s: %s", method, reply)
		time.Sleep(100 * time.Millisecond)
	}
}

func (c *bridgeClient) notify(method string) {
	c.t.Helper()
	c.write(map[string]any{"jsonrpc": "2.0", "method": method})
}

func (c *bridgeClient) write(message map[string]any) {
	c.t.Helper()
	data, err := json.Marshal(message)
	require.NoError(c.t, err)
	_, err = c.input.Write(append(data, '\n'))
	require.NoError(c.t, err)
}

// reply waits for the line of the bridge that replies to the request id,
// skipping notifications.
func (c *bridgeClient) reply(id int) string {
	c.t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(c.t))
	for time.Now().Before(deadline) {
		lines := strings.Split(c.process.Stdout(), "\n")
		// The last element is a line the bridge is still writing.
		for ; c.read < len(lines)-1; c.read++ {
			var reply struct {
				ID *int `json:"id"`
			}
			require.NoError(c.t, json.Unmarshal([]byte(lines[c.read]), &reply), lines[c.read])
			if reply.ID != nil && *reply.ID == id {
				c.read++
				return lines[c.read-1]
			}
		}
		select {
		case <-c.process.Done():
			c.t.Fatalf("dagu mcp exited before replying to %d: %s", id, c.process.FailureOutput())
		case <-time.After(50 * time.Millisecond):
		}
	}
	c.t.Fatalf("dagu mcp did not reply to %d; stdout:\n%s", id, c.process.Stdout())
	return ""
}

// close closes the input of the bridge and returns its exit code.
func (c *bridgeClient) close() int {
	c.t.Helper()
	require.NoError(c.t, c.input.Close())
	select {
	case <-c.process.Done():
	case <-time.After(harness.WaitTimeout(c.t)):
		c.t.Fatal("dagu mcp did not exit when its input closed")
	}
	return c.process.ExitCode()
}
