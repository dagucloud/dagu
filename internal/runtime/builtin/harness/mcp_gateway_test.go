// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/modelusage"
)

// gatewayConnection is the mcp connection of the steps with mcp_servers.
const gatewayConnection = "docs"

// fakeMCPGateway is the MCP gateway of a run whose connection docs lists
// tools, and of each of its attempts. A call answers with the tool and its
// arguments, or with rate_limited until limitUntil when it is set. With
// listing set, the catalog is cold: a read closes listing and waits for the
// end of its context. attempted, when set, runs at the start of attempt n.
// refused, when set, is the refusal of every step, as the gateway of a run
// on a worker under a coordinator that does not serve it gives.
type fakeMCPGateway struct {
	tools []string
	// schema, when set, is the input schema of each tool.
	schema     json.RawMessage
	refused    error
	listing    chan struct{}
	limitUntil time.Time
	attempted  func(n int)
	mu         sync.Mutex
	started    int
	ended      int
}

func (g *fakeMCPGateway) Admit(context.Context) error { return g.refused }

func (g *fakeMCPGateway) Attempt(string) runtime.MCPAttempt {
	g.mu.Lock()
	g.started++
	n := g.started
	g.mu.Unlock()
	if g.attempted != nil {
		g.attempted(n)
	}
	return g
}

func (g *fakeMCPGateway) End() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ended++
}

func (g *fakeMCPGateway) attemptsEnded() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ended
}

func (g *fakeMCPGateway) Tools(ctx context.Context, _ *connection.Connection) (*connection.Catalog, error) {
	if g.listing != nil {
		close(g.listing)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	catalog := &connection.Catalog{Service: "mcp", Generation: 1, ListedAt: time.Now()}
	schema := g.schema
	if schema == nil {
		schema = json.RawMessage(`{"type":"object"}`)
	}
	for _, name := range g.tools {
		catalog.Tools = append(catalog.Tools, connection.Tool{Name: name, Hash: "h-" + name, InputSchema: schema})
	}
	return catalog, nil
}

func (g *fakeMCPGateway) Account(context.Context, *connection.Connection, int64) (string, error) {
	return "ops@example.com", nil
}

func (g *fakeMCPGateway) Check(context.Context, *connection.Connection, int64) error { return nil }

func (g *fakeMCPGateway) Call(_ context.Context, _ *connection.Connection, _ int64, tool string, args json.RawMessage) (*runtime.MCPResult, error) {
	if !g.limitUntil.IsZero() {
		return nil, &runctx.MCPCallError{Outcome: runctx.MCPRateLimited, Text: "slow down", RetryAfter: "600", RetryAt: g.limitUntil, Dispatched: true}
	}
	return &runtime.MCPResult{Text: tool + " answered " + string(args)}, nil
}

// newGatewayAgentRun prepares an agent.run step of the fake claude whose
// mcp_servers name docs, with search in unattended, in a run whose gateway is
// gateway.
func newGatewayAgentRun(t *testing.T, gateway *fakeMCPGateway, opts ...runtime.ContextOption) *cliRun {
	t.Helper()
	return newAgentRun(t, ir.AgentRun{
		Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review.",
		MCPServers: []ir.MCPServer{{Connection: gatewayConnection, Unattended: []string{"search"}}},
	}, nil, append([]runtime.ContextOption{runtime.WithMCPGateway(gateway)}, opts...)...)
}

// gatewayServer returns the server dagu_gateway of the MCP config that the
// fake CLI copied, with its secret.
func gatewayServer(t *testing.T, run *cliRun) (url, secret string) {
	t.Helper()
	var config struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal([]byte(run.file(t, "mcp.json")), &config))
	server, ok := config.MCPServers[agentcli.GatewayServer]
	require.True(t, ok, "the MCP config has the server dagu_gateway")
	assert.Equal(t, "http", server.Type)
	secret, ok = strings.CutPrefix(server.Headers["Authorization"], "Bearer ")
	require.True(t, ok)
	return server.URL, secret
}

// connectGateway opens an MCP session with the gateway at url as the CLI
// does.
func connectGateway(t *testing.T, url, secret string) (context.Context, *mcpsdk.ClientSession) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "fake", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint: url, HTTPClient: &http.Client{Transport: bearerTransport{token: secret}},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return ctx, session
}

// A step with mcp_servers reaches the MCP gateway of its attempt through the
// server dagu_gateway of its MCP config, on 127.0.0.1 with a secret of the
// attempt that no argument or variable of the CLI holds and the step's logs
// mask. Each offered tool is the allow rule mcp__dagu_gateway__<name>, a call
// goes through the policy of the gateway, and the config, the listener and
// the gateway's attempt end with the attempt (Spec 095 "Loopback Listener",
// Spec 091 "Flags of the claude provider").
func TestAgentRunClaudeMCPGateway(t *testing.T) {
	t.Parallel()
	gateway := &fakeMCPGateway{tools: []string{"search", "delete"}}
	run := newGatewayAgentRun(t, gateway)
	env, done := run.start(t, run.ctx)

	args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
	tools := slices.Index(args, "--tools")
	require.GreaterOrEqual(t, tools, 0)
	assert.Equal(t, []string{"--tools", "", "--allowedTools", "mcp__dagu_gateway__docs__search", "mcp__dagu_gateway__docs__delete", "--strict-mcp-config"},
		args[tools:tools+6])
	mcpConfig := args[slices.Index(args, "--mcp-config")+1]
	url, secret := gatewayServer(t, run)
	assert.True(t, strings.HasPrefix(url, "http://127.0.0.1:"), url)
	require.Len(t, secret, 43, "32 random bytes")
	assert.NotContains(t, strings.Join(args, "\n"), secret, "the secret is in no argument")
	for name, value := range env {
		assert.NotContains(t, value, secret, "the variable %s", name)
	}
	run.maskMu.Lock()
	assert.Contains(t, run.masked, secret, "the step's logs mask the secret")
	run.maskMu.Unlock()

	ctx, session := connectGateway(t, url, secret)
	listed, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, listed.Tools, 2)
	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "docs__search", Arguments: map[string]any{"q": "notes"}})
	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Equal(t, `search answered {"q":"notes"}`, result.Content[0].(*mcpsdk.TextContent).Text)
	result, err = session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "docs__delete"})
	require.NoError(t, err)
	assert.True(t, result.IsError, "a write tool outside unattended")
	assert.Contains(t, run.stderr.String(), "mcp call docs search: ok in ")
	assert.Contains(t, run.stderr.String(), "mcp call docs delete: approval_required in ")

	run.finish(t, `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu_gateway","status":"connected"}]}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__dagu_gateway__docs__search"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"done"}`, "0")
	require.NoError(t, <-done)
	assert.Equal(t, map[string]any{"tool_calls": []string{"docs__search"}}, run.exec.(executor.OutputsProvider).GetOutputs())
	assert.NoFileExists(t, mcpConfig, "the MCP config ends with the attempt")
	requireBridgeClosed(t, url, secret)
	assert.Equal(t, 1, gateway.attemptsEnded())
}

// An attempt whose CLI did not reach the MCP gateway fails with
// gateway_unavailable: its event system/init does not give dagu_gateway the
// status connected, and the CLI is stopped there, or a successful attempt
// lacks that event or sent the gateway no MCP request with the secret; a
// request that the gateway refused, for another path, does not count. A failure
// of the kind auth_required keeps its kind. The listener ends with the
// attempt (Spec 091 "Stream of claude").
func TestAgentRunClaudeGatewayUnreached(t *testing.T) {
	t.Parallel()
	const success = `{"type":"result","subtype":"success","is_error":false,"result":"done"}`
	for name, tc := range map[string]struct {
		// init is printed when the CLI starts, and stream when it exits
		// with code.
		init, stream, code string
		// call makes a request to the gateway before the CLI exits, and
		// refused one that the gateway refuses.
		call, refused bool
		kind          ir.AgentFailureKind
		reason        string
		exitCode      int
	}{
		"failed at start": {
			init: `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu_gateway","status":"failed"}]}` + "\n",
			kind: ir.AgentKindError, reason: "gateway_unavailable", exitCode: 1,
		},
		"connected with no request": {
			stream: `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu_gateway","status":"connected"}]}` + "\n" + success, code: "0",
			kind: ir.AgentKindError, reason: "gateway_unavailable", exitCode: 1,
		},
		"a refused request": {
			stream: `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu_gateway","status":"connected"}]}` + "\n" + success, code: "0", refused: true,
			kind: ir.AgentKindError, reason: "gateway_unavailable", exitCode: 1,
		},
		"a request with no system/init": {
			stream: success, code: "0", call: true,
			kind: ir.AgentKindError, reason: "gateway_unavailable", exitCode: 1,
		},
		"auth_required keeps its kind": {
			stream: `{"type":"result","subtype":"success","is_error":true,"api_error_status":401}`, code: "1",
			kind: ir.AgentKindAuthRequired, reason: "auth_required", exitCode: 77,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newGatewayAgentRun(t, &fakeMCPGateway{tools: []string{"search"}})
			var err error
			if tc.init != "" {
				// The step returns only once Dagu stopped the CLI.
				require.NoError(t, os.WriteFile(filepath.Join(run.out, "init"), []byte(tc.init), 0o600))
				err = run.exec.Run(run.ctx)
			} else {
				_, done := run.start(t, run.ctx)
				if tc.refused {
					url, secret := gatewayServer(t, run)
					assert.Equal(t, http.StatusNotFound, postGateway(t, strings.TrimSuffix(url, "/mcp")+"/other", secret))
				}
				if tc.call {
					url, secret := gatewayServer(t, run)
					ctx, session := connectGateway(t, url, secret)
					_, listErr := session.ListTools(ctx, nil)
					require.NoError(t, listErr)
				}
				run.finish(t, tc.stream, tc.code)
				err = <-done
			}
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.kind, agentErr.Kind)
			assert.Equal(t, tc.reason, agentErr.Reason)
			assert.Equal(t, tc.exitCode, run.exec.(executor.ExitCoder).ExitCode())
			assert.Nil(t, run.exec.(executor.OutputsProvider).GetOutputs())
			url, secret := gatewayServer(t, run)
			requireBridgeClosed(t, url, secret)
		})
	}
}

// The gateway takes no request once the CLI exited, before Dagu reads what
// the CLI wrote: a process that the CLI left cannot reach it.
func TestAgentRunClaudeGatewayClosesAtExit(t *testing.T) {
	t.Parallel()
	run := newGatewayAgentRun(t, &fakeMCPGateway{tools: []string{"search"}})
	var status atomic.Int32
	run.exec.SetStdout(probeWriter{probe: func() {
		url, secret := gatewayServer(t, run)
		status.Store(int32(postGateway(t, url, secret)))
	}, once: &sync.Once{}})
	_, done := run.start(t, run.ctx)
	url, secret := gatewayServer(t, run)
	assert.Equal(t, http.StatusOK, postGateway(t, url, secret))
	run.finish(t, `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu_gateway","status":"connected"}]}
{"type":"result","subtype":"success","is_error":false,"result":"done"}`, "0")
	require.NoError(t, <-done)
	assert.NotEqual(t, int32(http.StatusOK), status.Load(), "a request after the CLI exited")
	assert.NotZero(t, status.Load(), "the step wrote its result")
}

// probeWriter runs probe at its first write.
type probeWriter struct {
	probe func()
	once  *sync.Once
}

func (w probeWriter) Write(p []byte) (int, error) {
	w.once.Do(w.probe)
	return len(p), nil
}

// postGateway sends an MCP initialize to url with secret, and returns the
// status of the answer, or -1 when the gateway takes no request.
func postGateway(t *testing.T, url, secret string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return -1
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// A stop of the step ends its CLI, the listener of the gateway, and the
// gateway's attempt, and removes the MCP config.
func TestAgentRunClaudeGatewayStop(t *testing.T) {
	t.Parallel()
	gateway := &fakeMCPGateway{tools: []string{"search"}}
	run := newGatewayAgentRun(t, gateway)
	ctx, cancel := context.WithCancel(run.ctx)
	defer cancel()
	_, done := run.start(t, ctx)
	args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
	url, secret := gatewayServer(t, run)

	cancel()
	agentErr, ok := executor.AsAgentError(<-done)
	require.True(t, ok)
	assert.Equal(t, "interrupted", agentErr.Reason)
	assert.NoFileExists(t, args[slices.Index(args, "--mcp-config")+1])
	requireBridgeClosed(t, url, secret)
	assert.Equal(t, 1, gateway.attemptsEnded())
}

// A graceful stop ends the start of the gateway: the attempt stops waiting
// for a cold catalog, ends with the reason interrupted, and starts no CLI.
func TestAgentRunClaudeGatewayStopAtStart(t *testing.T) {
	t.Parallel()
	gateway := &fakeMCPGateway{tools: []string{"search"}, listing: make(chan struct{})}
	run := newGatewayAgentRun(t, gateway)
	done := make(chan error, 1)
	go func() { done <- run.exec.Run(run.ctx) }()
	select {
	case <-gateway.listing:
	case <-time.After(10 * time.Second):
		t.Fatal("the step did not read the catalog")
	}
	require.NoError(t, run.exec.Kill(syscall.SIGTERM))
	select {
	case err := <-done:
		agentErr, ok := executor.AsAgentError(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, "interrupted", agentErr.Reason)
	case <-time.After(10 * time.Second):
		t.Fatal("the stop did not end the wait for the catalog")
	}
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
	assert.Equal(t, 1, gateway.attemptsEnded())
}

// The gateway fails the step before its CLI starts: with gateway_unavailable
// in a run without the gateway, such as a workflow test case, and on a worker
// under a coordinator that does not serve it, and when the name that the CLI
// gives a tool, mcp__dagu_gateway__<name>, is over 64 characters, naming the
// tool.
func TestAgentRunClaudeGatewayStartFailures(t *testing.T) {
	t.Parallel()
	step := ir.AgentRun{
		Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review.",
		MCPServers: []ir.MCPServer{{Connection: gatewayConnection}},
	}
	run := newAgentRun(t, step, nil)
	err := run.exec.Run(run.ctx)
	agentErr, ok := executor.AsAgentError(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "gateway_unavailable", agentErr.Reason)
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")

	run = newAgentRun(t, step, nil, runtime.WithMCPGateway(&fakeMCPGateway{refused: errOlderCoordinator}))
	err = run.exec.Run(run.ctx)
	agentErr, ok = executor.AsAgentError(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "gateway_unavailable", agentErr.Reason)
	assert.ErrorContains(t, err, "upgrade the coordinator")
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")

	long := strings.Repeat("a", 40)
	gateway := &fakeMCPGateway{tools: []string{long}}
	run = newAgentRun(t, step, nil, runtime.WithMCPGateway(gateway))
	err = run.exec.Run(run.ctx)
	require.ErrorContains(t, err, `the tool "`+long+`" of mcp:docs gets the name "mcp__dagu_gateway__docs__`+long+`", of 65 characters, above the limit of 64`)
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
	assert.Equal(t, 1, gateway.attemptsEnded())
}

// A tool that declares an input that the CLI adds to each tool for its own
// use, such as wait_for_previous of gemini, as a property or only in its
// required list, fails the step before the CLI starts, with an error that
// names the tool and the input: a DAG tool of the tool bridge and a tool of
// the MCP gateway alike.
func TestAgentRunAddedInput(t *testing.T) {
	t.Parallel()
	step := ir.AgentRun{Connection: "anthropic-main", Model: "gemini-2.5-pro", Prompt: "Review.",
		CLI: &ir.AgentCLIConfig{Tools: []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup"}}}}
	run, err := setUpStep(t, "gemini", agentRunStepOf("gemini", step), nil,
		runtime.WithDAGLoader(toolDAGs{"lookup": {Name: "lookup", Description: "Look up a ticket",
			ParamDefs: []ir.ParamDef{{Name: "wait_for_previous", Type: ir.ParamDefTypeString}},
			YamlData:  []byte("name: lookup\nparams: [wait_for_previous]\nsteps:\n  - run: echo\n")}}))
	require.NoError(t, err)
	require.ErrorContains(t, run.exec.Run(run.ctx), `the tool "lookup" declares the input "wait_for_previous", which the CLI adds to each tool for its own use`)
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")

	step.CLI, step.MCPServers = nil, []ir.MCPServer{{Connection: gatewayConnection}}
	gateway := &fakeMCPGateway{tools: []string{"search"}, schema: json.RawMessage(`{"type":"object","required":["wait_for_previous"]}`)}
	run, err = setUpStep(t, "gemini", agentRunStepOf("gemini", step), nil, runtime.WithMCPGateway(gateway))
	require.NoError(t, err)
	require.ErrorContains(t, run.exec.Run(run.ctx), `the tool "search" of mcp:docs declares the input "wait_for_previous", which the CLI adds to each tool for its own use`)
	assert.NoFileExists(t, filepath.Join(run.out, "args"), "the CLI did not start")
}

// errOlderCoordinator is the refusal of the gateway of a run on a worker under
// a coordinator that does not serve it.
var errOlderCoordinator = &runctx.MCPCallError{Outcome: runctx.MCPGatewayUnavailable, Text: "upgrade the coordinator"}

// newGatewayHarnessRun prepares a harness.run step of the fake claude with
// config, whose mcp_servers name docs with search in unattended, in a run
// whose MCP gateway is gateway, or that has none when gateway is nil.
func newGatewayHarnessRun(t *testing.T, gateway *fakeMCPGateway, config map[string]any) (*cliRun, error) {
	t.Helper()
	var opts []runtime.ContextOption
	if gateway != nil {
		opts = append(opts, runtime.WithMCPGateway(gateway))
	}
	return setUpStep(t, "claude", gatewayHarnessStep(config), nil, opts...)
}

// gatewayHarnessStep returns the step of newGatewayHarnessRun.
func gatewayHarnessStep(config map[string]any) ir.Step {
	return ir.Step{
		Name:              "review",
		Commands:          []ir.CommandEntry{{Command: "Review."}},
		ExecutorConfig:    ir.ExecutorConfig{Type: "harness", Config: config},
		HarnessMCPServers: []ir.MCPServer{{Connection: gatewayConnection, Unattended: []string{"search"}}},
	}
}

// A harness.run attempt of claude gets the gateway as its only MCP server, in
// an MCP config with a secret of the attempt that no argument or variable of
// the CLI holds and the step's logs mask, and the allow rule of each offered
// tool. A call goes through the policy of the gateway, and the config, the
// listener and the gateway's attempt end with the attempt (Spec 067 "MCP
// servers").
func TestHarnessRunClaudeMCPGateway(t *testing.T) {
	t.Parallel()
	gateway := &fakeMCPGateway{tools: []string{"search", "delete"}}
	run, err := newGatewayHarnessRun(t, gateway, map[string]any{"provider": "claude"})
	require.NoError(t, err)
	env, done := run.start(t, run.ctx)

	args := strings.Split(strings.TrimSuffix(run.file(t, "args"), "\n"), "\n")
	require.GreaterOrEqual(t, len(args), 6, "%q", args)
	mcpConfig := args[2]
	assert.Equal(t, []string{"--strict-mcp-config", "--mcp-config", mcpConfig, "--allowedTools",
		"mcp__dagu_gateway__docs__search", "mcp__dagu_gateway__docs__delete", "--output-format"}, args[:7],
		"the gateway flags go before every other argument")
	url, secret := gatewayServer(t, run)
	assert.NotContains(t, strings.Join(args, "\n"), secret, "the secret is in no argument")
	for name, value := range env {
		assert.NotContains(t, value, secret, "the variable %s", name)
	}
	assert.Contains(t, env["NO_PROXY"], "127.0.0.1")
	run.maskMu.Lock()
	assert.Contains(t, run.masked, secret, "the step's logs mask the secret")
	run.maskMu.Unlock()

	ctx, session := connectGateway(t, url, secret)
	result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "docs__search", Arguments: map[string]any{"q": "notes"}})
	require.NoError(t, err)
	assert.Equal(t, `search answered {"q":"notes"}`, result.Content[0].(*mcpsdk.TextContent).Text)
	result, err = session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "docs__delete"})
	require.NoError(t, err)
	assert.True(t, result.IsError, "a write tool outside unattended")
	assert.Contains(t, run.stderr.String(), "mcp call docs search: ok in ")

	run.exit(t, "0")
	require.NoError(t, <-done)
	assert.NoFileExists(t, mcpConfig, "the MCP config ends with the attempt")
	requireBridgeClosed(t, url, secret)
	assert.Equal(t, 1, gateway.attemptsEnded())
}

// An attempt whose CLI exits with 0 without a request to the gateway, such as
// a turn that only writes text, fails the step with gateway_unavailable and
// starts no fallback attempt, since it may have had effects. A CLI that exits
// non-zero falls back, and the fallback attempt gets a gateway of its own.
func TestHarnessRunClaudeGatewayUnreached(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		code         string
		want         string
		fallback     bool
		wantAttempts int
	}{
		"text only": {code: "0", want: "gateway_unavailable", wantAttempts: 1},
		"failed":    {code: "3", want: "exit status 3", fallback: true, wantAttempts: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gateway := &fakeMCPGateway{tools: []string{"search"}}
			run, err := newGatewayHarnessRun(t, gateway, map[string]any{
				"provider": "claude", "fallback": []any{map[string]any{"provider": "claude"}},
			})
			require.NoError(t, err)
			_, done := run.start(t, run.ctx)
			run.exit(t, tc.code)
			err = <-done
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, tc.fallback, strings.Contains(run.stderr.String(), "trying fallback 2/2"))
			assert.Equal(t, tc.wantAttempts, gateway.attemptsEnded())
			assert.Empty(t, run.stdout.String())
		})
	}
}

// An attempt on a model connection whose CLI exits without reaching the
// gateway still names its CLI as not reported when the relay read no usage.
func TestHarnessRunGatewayUnreachedUsage(t *testing.T) {
	t.Parallel()
	gateway := &fakeMCPGateway{tools: []string{"search"}}
	run, err := newGatewayHarnessRun(t, gateway, map[string]any{"provider": "claude", "connection": "anthropic-main"})
	require.NoError(t, err)
	meter := modelusage.NewMeter(nil)
	_, done := run.start(t, modelusage.WithMeter(run.ctx, meter))
	run.exit(t, "0")
	require.ErrorContains(t, <-done, "gateway_unavailable")
	assert.Equal(t, &ir.StepModelUsage{NotReported: "claude"}, meter.Snapshot())
}

// The node records the use of mcp_servers of the last attempt of a
// harness.run step, and the fallback attempt keeps only the holds of a 429
// of the primary: the primary's call gets rate_limited from the server and
// the primary fails, and the fallback's call is refused before it is sent,
// as the server is still held (Spec 107 "Run Records").
func TestHarnessRunMCPRecordPerAttempt(t *testing.T) {
	t.Parallel()
	config := map[string]any{"provider": "claude", "fallback": []any{map[string]any{"provider": "claude"}}}
	gateway := &fakeMCPGateway{tools: []string{"search"}, limitUntil: time.Now().Add(10 * time.Minute)}
	run, err := newGatewayHarnessRun(t, gateway, config)
	require.NoError(t, err)
	// The fallback's CLI waits for an exit code of its own, and writes its
	// MCP config and env again when it starts; the copy of the config is
	// read-only.
	fallback := make(chan struct{})
	gateway.attempted = func(n int) {
		if n == 2 {
			for _, name := range []string{"exit", "env", "mcp.json"} {
				assert.NoError(t, os.Remove(filepath.Join(run.out, name)))
			}
			close(fallback)
		}
	}
	node := runtime.NewNode(gatewayHarnessStep(config), runtime.NodeState{})
	require.NoError(t, node.Prepare(run.ctx, t.TempDir(), "run-1"))
	ctx, cancel := context.WithCancel(run.ctx)
	var runErr error
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		runErr = runtime.NewStepExecutor().Execute(ctx, node)
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
	})
	callSearch := func() string {
		require.Eventually(t, func() bool {
			_, err := os.Stat(filepath.Join(run.out, "env"))
			return err == nil
		}, 20*time.Second, 20*time.Millisecond, "the CLI of the attempt starts")
		url, secret := gatewayServer(t, run)
		callCtx, session := connectGateway(t, url, secret)
		result, err := session.CallTool(callCtx, &mcpsdk.CallToolParams{Name: "docs__search"})
		require.NoError(t, err)
		require.True(t, result.IsError)
		return result.Content[0].(*mcpsdk.TextContent).Text
	}

	assert.Contains(t, callSearch(), "slow down")
	run.exit(t, "3")
	<-fallback
	assert.Contains(t, callSearch(), "wait before the next call")
	run.exit(t, "0")
	<-finished
	require.NoError(t, runErr)

	state := node.State()
	assert.Equal(t, []ir.NodeMCPConnection{
		{Name: gatewayConnection, Account: "ops@example.com", LastOutcome: string(runctx.MCPRateLimited)},
	}, state.MCPConnections)
	assert.Equal(t, 1, state.MCPCalls)
	assert.Equal(t, 1, state.MCPRefused)
}

// The step fails before any CLI starts when an attempt has an option that
// can set the MCP servers or tool permissions of claude, by its name, as a
// bare "--", or by a value that claude would read as an option,
// runs a provider without an MCP adapter, or the step runs in a container,
// and when the run has no MCP gateway or its coordinator does not serve it,
// with no fallback attempt (Spec 067 "MCP servers").
func TestHarnessRunMCPRefusedBeforeLaunch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config map[string]any
		want   string
	}{
		"allowed_tools":         {config: map[string]any{"allowed_tools": "Bash"}, want: `option "allowed_tools"`},
		"allowedTools":          {config: map[string]any{"allowedTools": "Bash"}, want: `option "allowedTools"`},
		"mcp-config with value": {config: map[string]any{"--mcp-config=x": true}, want: `option "--mcp-config=x"`},
		"end of options":        {config: map[string]any{"--": true}, want: `option "--"`},
		"switch value":          {config: map[string]any{"verbose": "--dangerously-skip-permissions"}, want: `option "verbose" starts with "-"`},
		"switch in list":        {config: map[string]any{"add-dir": []any{"src", "--mcp-config"}}, want: `option "add-dir" starts with "-"`},
		"fallback option": {
			config: map[string]any{"fallback": []any{map[string]any{"provider": "claude", "disallowed-tools": "Bash"}}},
			want:   `option "disallowed-tools"`,
		},
		"unsupported fallback": {
			config: map[string]any{"fallback": []any{map[string]any{"provider": "pi"}}},
			want:   `harness provider "pi" cannot use mcp_servers`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			config := map[string]any{"provider": "claude"}
			maps.Copy(config, tc.config)
			_, err := newGatewayHarnessRun(t, &fakeMCPGateway{tools: []string{"search"}}, config)
			require.ErrorContains(t, err, tc.want)
		})
	}

	// claude reads the prompt from stdin, where it is never an option.
	t.Run("prompt on stdin", func(t *testing.T) {
		t.Parallel()
		_, err := setUpStep(t, "claude", ir.Step{
			Name: "review", Commands: []ir.CommandEntry{{Command: "--mcp-config=evil.json"}},
			ExecutorConfig:    ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude"}},
			HarnessMCPServers: []ir.MCPServer{{Connection: gatewayConnection}},
		}, nil, runtime.WithMCPGateway(&fakeMCPGateway{}))
		require.NoError(t, err)
	})

	// With stream-json input, the prompt is an argument, which claude can
	// read as an option.
	t.Run("switch prompt with stream-json input", func(t *testing.T) {
		t.Parallel()
		_, err := setUpStep(t, "claude", ir.Step{
			Name: "review", Commands: []ir.CommandEntry{{Command: "--mcp-config=evil.json"}},
			ExecutorConfig:    ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude", "input_format": "stream-json"}},
			HarnessMCPServers: []ir.MCPServer{{Connection: gatewayConnection}},
		}, nil, runtime.WithMCPGateway(&fakeMCPGateway{}))
		require.ErrorContains(t, err, `the prompt starts with "-"`)
	})

	t.Run("container", func(t *testing.T) {
		t.Parallel()
		_, err := setUpStep(t, "claude", ir.Step{
			Name: "review", Commands: []ir.CommandEntry{{Command: "Review."}},
			ExecutorConfig:    ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude"}},
			Container:         &ir.Container{Image: "alpine"},
			HarnessMCPServers: []ir.MCPServer{{Connection: gatewayConnection}},
		}, nil, runtime.WithMCPGateway(&fakeMCPGateway{}))
		require.ErrorIs(t, err, ir.ErrHarnessMCPContainer)
	})

	t.Run("no gateway", func(t *testing.T) {
		t.Parallel()
		run, err := newGatewayHarnessRun(t, nil, map[string]any{
			"provider": "claude", "fallback": []any{map[string]any{"provider": "claude"}},
		})
		require.NoError(t, err)
		require.ErrorContains(t, run.exec.Run(run.ctx), "gateway_unavailable")
		assert.NoFileExists(t, filepath.Join(run.out, "args"), "no CLI started")
	})

	t.Run("older coordinator", func(t *testing.T) {
		t.Parallel()
		run, err := newGatewayHarnessRun(t, &fakeMCPGateway{refused: errOlderCoordinator}, map[string]any{
			"provider": "claude", "fallback": []any{map[string]any{"provider": "claude"}},
		})
		require.NoError(t, err)
		require.ErrorContains(t, run.exec.Run(run.ctx), "gateway_unavailable: upgrade the coordinator")
		assert.NoFileExists(t, filepath.Join(run.out, "args"), "no CLI started")
		assert.NotContains(t, run.stderr.String(), "trying fallback")
	})
}
