// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
)

// Spec 095, "Loopback Listener": what an attempt of an agent.run or a
// harness.run step with mcp_servers builds around its CLI for the MCP gateway
// of the step.

// reasonGatewayUnavailable is the reason of an attempt whose CLI did not
// reach the MCP gateway, or whose gateway cannot start.
const reasonGatewayUnavailable = "gateway_unavailable"

// startGateway starts the MCP gateway of the attempt for the step's
// mcp_servers, whose secret the step's logs mask, and returns its listener
// with the func that ends both. registry is the catalog of the tool bridge,
// or nil, whose names no tool of the gateway may take, and stepLog takes a
// line for each call. It returns no listener when the step has no
// mcp_servers. A stop of the step ends the start as the end of ctx does,
// with the reason interrupted.
func (a *agentHarness) startGateway(ctx context.Context, registry *agenttools.ToolRegistry, stepLog io.Writer) (*agenttools.MCPListener, func(), error) {
	servers := a.step.AgentRun.MCPServers
	if servers == nil {
		return nil, func() {}, nil
	}
	if a.dialect.gatewayMissed == nil {
		return nil, nil, fmt.Errorf("agent.run: this version of Dagu gives the provider %q no MCP gateway", a.step.AgentRun.Provider)
	}
	sources := make(map[string]string)
	for _, tool := range registry.ToolDefinitions() {
		sources[tool.Name] = tool.Source
	}
	listener, closeGateway, err := a.openGateway(ctx, servers, sources, toolNaming(a.cli, agentcli.GatewayServer), stepLog)
	switch {
	case errors.Is(err, errGatewayStopped):
		return nil, nil, executor.NewAgentError(ir.AgentKindError, 1, reasonInterrupted, err)
	case errors.Is(err, agenttools.ErrNoMCPGateway), errors.Is(err, errGatewayListener), gatewayRefused(err):
		return nil, nil, executor.NewAgentError(ir.AgentKindError, 1, reasonGatewayUnavailable, err)
	}
	return listener, closeGateway, err
}

// gatewayRefused reports whether err is the refusal of a gateway that the run
// cannot use, such as one under a coordinator that does not serve it.
func gatewayRefused(err error) bool {
	var callErr *runctx.MCPCallError
	return errors.As(err, &callErr) && callErr.Outcome == runctx.MCPGatewayUnavailable
}

var (
	// errGatewayStopped is the error of a gateway whose start a stop of the
	// step ended.
	errGatewayStopped = errors.New("the step was stopped while its MCP gateway started")
	// errGatewayListener is the error of a gateway whose listener cannot
	// start.
	errGatewayListener = errors.New(reasonGatewayUnavailable)
)

// openGateway makes the start checks of servers and starts the listener of
// the gateway of the attempt, whose secret the step's logs mask. It returns
// the listener with the func that ends both. sources maps each other tool
// name of the step to its source, naming is how the CLI writes the name of
// a tool of the gateway, and stepLog takes a line for each call.
// The gateway keeps the hold of a 429 of each connection from the gateway
// of the step's previous attempt. A stop of the step ends the start with
// errGatewayStopped; the attempt then stops waiting for a catalog, whose
// shared read goes on.
func (e *harnessExecutor) openGateway(ctx context.Context, servers []ir.MCPServer, sources map[string]string, naming agenttools.ToolNaming, stepLog io.Writer) (*agenttools.MCPListener, func(), error) {
	e.mu.Lock()
	if e.stopRequested {
		e.mu.Unlock()
		return nil, nil, fmt.Errorf("%w: %w", errGatewayStopped, context.Canceled)
	}
	startCtx, cancel := context.WithCancel(ctx)
	e.gatewayCancel = cancel
	e.mu.Unlock()
	// The node records the last attempt, and the session of the attempt
	// keeps only the holds of the earlier ones.
	runtime.MCPRecordFrom(ctx).Restart()
	session, err := agenttools.StartMCP(startCtx, e.step.Name, servers, sources, naming, true, stepLog)
	stopped := err != nil && ctx.Err() == nil && startCtx.Err() != nil
	cancel()
	e.mu.Lock()
	e.gatewayCancel = nil
	e.mu.Unlock()
	if stopped {
		return nil, nil, fmt.Errorf("%w: %w", errGatewayStopped, err)
	}
	if err != nil {
		return nil, nil, err
	}
	if e.mcpSession != nil {
		session.KeepHolds(e.mcpSession)
	}
	e.mcpSession = session
	listener, err := agenttools.StartMCPListener(ctx, session, agenttools.ToolResultMaxBytes(ctx, nil))
	if err != nil {
		session.Close(ctx)
		return nil, nil, fmt.Errorf("%w: %w", errGatewayListener, err)
	}
	if e.maskSecrets != nil {
		e.maskSecrets(listener.Secret())
	}
	return listener, func() {
		_ = listener.Close()
		session.Close(ctx)
	}, nil
}

// toolNaming returns how cli writes the name of a tool of the loopback MCP
// server named server.
func toolNaming(cli *agentcli.CLI, server string) agenttools.ToolNaming {
	return agenttools.ToolNaming{Prefix: cli.MCP.Prefix(server), Max: cli.MCP.MaxToolName}
}

// loopbackListener is the listener of a loopback MCP server of an attempt:
// its tool bridge or its MCP gateway.
type loopbackListener interface {
	URL() string
	Secret() string
	ToolNames() []string
}

// mcpServer returns the loopback MCP server named name that listener serves.
func mcpServer(name string, listener loopbackListener) agentcli.Server {
	return agentcli.Server{Name: name, URL: listener.URL(), Secret: listener.Secret(), Tools: listener.ToolNames()}
}

// claudeGatewayMissed is the gatewayMissed of claude, which needs both its
// event system/init to give the gateway the status connected and the
// gateway to get a request with the secret of the attempt (Spec 091, "Stream
// of claude").
func claudeGatewayMissed(transcript agentTranscript, gateway *agenttools.MCPListener) string {
	switch {
	case !transcript.gatewayConnected:
		return "the CLI did not report the MCP gateway as connected"
	case !gateway.Reached():
		return "the MCP gateway got no request with the secret of the attempt"
	}
	return ""
}

// noFallbackError ends a harness.run step at the attempt that returned it,
// with no later fallback attempt.
type noFallbackError struct{ err error }

func (e noFallbackError) Error() string { return e.err.Error() }

func (e noFallbackError) Unwrap() error { return e.err }

// checkMCPServers fails a harness.run step with mcp_servers before its first
// attempt when it runs in a container, when an attempt of configs runs a CLI
// that does not reach the MCP gateway or has an option that can set the
// CLI's MCP servers or tool permissions, by its name or by a value that the
// CLI would read as an option, or when prompt, the resolved prompt, starts
// with "-" for the same reason (Spec 067 "MCP servers").
func checkMCPServers(step ir.Step, dag *ir.DAG, configs []providerConfig, prompt string) error {
	if step.HarnessMCPServers == nil {
		return nil
	}
	if step.Container != nil || (dag != nil && dag.Container != nil) {
		return fmt.Errorf("step %q: %w", step.Name, ir.ErrHarnessMCPContainer)
	}
	for _, cfg := range configs {
		harness, err := cfg.provider().HarnessMCP()
		if err != nil {
			return fmt.Errorf("step %q: %w", step.Name, err)
		}
		if keys := harness.RefusedOptions(cfg.flags); len(keys) > 0 {
			return fmt.Errorf("step %q: %w", step.Name, ir.HarnessMCPOptionConflict(keys[0]))
		}
		if keys := ir.HarnessMCPSwitchValues(cfg.flags); len(keys) > 0 {
			return fmt.Errorf("step %q: %w", step.Name, ir.HarnessMCPSwitchValue(keys[0]))
		}
	}
	if strings.HasPrefix(prompt, "-") {
		return fmt.Errorf("step %q: %w", step.Name, errMCPPromptSwitch)
	}
	return nil
}

// errMCPPromptSwitch refuses a prompt that the CLI would read as an option.
var errMCPPromptSwitch = errors.New(`option_conflict: the prompt starts with "-", which the CLI can read as an option that changes the MCP servers or the tool permissions, which mcp_servers decides`)

// attemptGateway is the MCP gateway of one attempt of a harness.run step,
// and what gives the CLI of the attempt the gateway as its only MCP server.
type attemptGateway struct {
	listener *agenttools.MCPListener
	// args go before every other argument of the CLI, so that no value of
	// the step and no "--" can take them or end the options before them.
	args []string
	// env holds the variables that the environment of the CLI gets.
	env   []string
	close func()
}

// startAttemptGateway starts the MCP gateway of an attempt of cfg in the
// harness.run step, whose calls write their lines to stepLog, and delivers
// it to the CLI of cfg, with the approval of each tool that the gateway
// offers. Its error ends the step with no fallback attempt.
func (e *harnessExecutor) startAttemptGateway(ctx context.Context, cfg providerConfig, stepLog io.Writer) (*attemptGateway, error) {
	listener, closeGateway, err := e.openGateway(ctx, e.step.HarnessMCPServers, nil, toolNaming(cfg.cli, agentcli.GatewayServer), stepLog)
	if err != nil {
		return nil, noFallbackError{fmt.Errorf("harness: %w", err)}
	}
	server := mcpServer(agentcli.GatewayServer, listener)
	delivery, removeDelivery, err := deliverMCP(sandbox.FromContext(ctx), cfg.cli, []agentcli.Server{server})
	if err != nil {
		closeGateway()
		return nil, noFallbackError{fmt.Errorf("harness: %s: write the MCP config: %w", reasonGatewayUnavailable, err)}
	}
	return &attemptGateway{
		listener: listener,
		args:     append(delivery.Args, cfg.cli.MCP.Harness.Approve(server)...),
		env:      delivery.Env,
		close: func() {
			removeDelivery()
			closeGateway()
		},
	}, nil
}

// missed closes the listener of an attempt whose CLI exited with 0, so that
// no later request counts, and returns gateway_unavailable when the gateway
// accepted no request with the secret of the attempt. The CLI may have had
// effects, so the error ends the step with no fallback attempt.
func (g *attemptGateway) missed() error {
	_ = g.listener.Close()
	if g.listener.Reached() {
		return nil
	}
	return noFallbackError{fmt.Errorf("harness: %s: the CLI exited without a request to the MCP gateway with the secret of the attempt", reasonGatewayUnavailable)}
}
