// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/mcp"
)

// MCPGatewaySource is the part of a ConnectionChecker that gives a run the
// MCP gateway of its steps (Spec 095 "Where It Runs"). A checker without
// it gives its runs no gateway, so a step with mcp_servers fails when it
// starts.
type MCPGatewaySource interface {
	// MCPGateway returns the gateway of a local run, or nil when the
	// checker has none.
	MCPGateway() runtime.MCPGateway
}

var _ MCPGatewaySource = (*storeConnectionChecker)(nil)

// MCPGateway returns the gateway of a local run, in its own process. The
// runs of the checker share its tool catalogs, so one listing serves them.
func (c *storeConnectionChecker) MCPGateway() runtime.MCPGateway {
	if c.catalogLocks == nil {
		return nil
	}
	return storeMCPGateway{checker: c}
}

// NewMCPGateway returns an MCP gateway that reads the connections of every
// workspace and namespace from the store open returns, as the gateway of a
// local run of a checker of NewStoreConnectionChecker does, and opens each
// connection to a server with dial. A coordinator serves the steps on
// workers with it (Spec 095 "On a Worker").
func NewMCPGateway(
	open func() (connection.Store, error),
	locks connection.Locks,
	catalogLocks connection.CatalogLocks,
	onStatusChange func(context.Context, broker.StatusChange),
	dial func(ctx context.Context, network, addr string) (net.Conn, error),
) runtime.MCPGateway {
	c := &storeConnectionChecker{open: open, locks: locks, catalogLocks: catalogLocks, onStatusChange: onStatusChange, dial: dial}
	return c.MCPGateway()
}

// toolCatalog returns the reader of the tool catalogs, made on first use.
func (c *storeConnectionChecker) toolCatalog() (*toolcatalog.Reader, *broker.Broker, error) {
	if err := c.load(); err != nil {
		return nil, nil, err
	}
	if c.tokens == nil {
		return nil, nil, errNoConnectionTokens
	}
	c.catalogOnce.Do(func() {
		c.liveTokens, c.catalogErr = broker.New(broker.Config{
			Store: c.store, Locks: c.locks, OnStatusChange: c.onStatusChange,
		})
		if c.catalogErr != nil {
			return
		}
		probe := mcpprobe.New(nil)
		if c.dial != nil {
			probe = probe.WithDial(c.dial)
		}
		c.staticMCP = toolcatalog.NewStaticMCPLister(c.liveTokens, probe)
		c.gatewayMCP = toolcatalog.NewGatewayMCPLister(c.liveTokens, probe)
		c.catalog, c.catalogErr = toolcatalog.New(toolcatalog.Config{
			Store:           c.store,
			Locks:           c.catalogLocks,
			Lister:          toolcatalog.NewMCPLister(c.tokens, nil),
			Static:          c.staticMCP,
			Gateway:         c.gatewayMCP,
			ConnectionLocks: c.locks,
		})
	})
	return c.catalog, c.liveTokens, c.catalogErr
}

// storeMCPGateway is the MCP gateway of a local run, which reads the
// connections and their catalogs from the checker's store.
type storeMCPGateway struct {
	checker *storeConnectionChecker
}

// Admit lets every step of a local run use the gateway.
func (storeMCPGateway) Admit(context.Context) error { return nil }

// Attempt starts the gateway of one attempt of a step.
func (g storeMCPGateway) Attempt(string) runtime.MCPAttempt {
	return &storeMCPAttempt{checker: g.checker, released: make(map[string]func())}
}

// storeMCPAttempt is the gateway of one attempt of a step. It holds each
// OAuth connection that it reaches on the gateway lister, so that every
// token sent to the connection stays masked until the attempt ends.
type storeMCPAttempt struct {
	checker *storeConnectionChecker

	mu sync.Mutex
	// released maps the ID of each held connection to its release.
	released map[string]func()
}

// hold holds conn for the attempt, once.
func (a *storeMCPAttempt) hold(conn *connection.Connection) {
	if conn.Grant == connection.GrantStatic || a.checker.gatewayMCP == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, held := a.released[conn.ID]; !held {
		a.released[conn.ID] = a.checker.gatewayMCP.Hold(conn)
	}
}

// End releases the connections that the attempt held.
func (a *storeMCPAttempt) End() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, release := range a.released {
		release()
		delete(a.released, id)
	}
}

// Tools checks that conn is connected and its app valid through a broker
// that reads the live status, as a token request without a kept token
// does, and then returns the catalog that the gateway reads.
func (a *storeMCPAttempt) Tools(ctx context.Context, conn *connection.Connection) (*connection.Catalog, error) {
	catalogs, tokens, err := a.checker.toolCatalog()
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	a.hold(conn)
	if conn.Grant == connection.GrantStatic {
		_, err = tokens.StaticCredential(ctx, conn)
	} else {
		_, _, err = tokens.Token(ctx, conn, "", broker.StepMinTTL)
	}
	if err != nil {
		return nil, toolcatalog.CredentialFailure(conn, err)
	}
	return catalogs.GatewayCatalog(ctx, conn)
}

// Check reports whether conn still holds the credential of generation and
// is connected, with a valid app, reading the stored state and sending
// nothing.
func (a *storeMCPAttempt) Check(ctx context.Context, conn *connection.Connection, generation int64) error {
	catalogs, tokens, err := a.checker.toolCatalog()
	if err != nil {
		return fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	if err := catalogs.Current(ctx, conn, generation); err != nil {
		return callFailure(conn, err)
	}
	if conn.Grant == connection.GrantStatic {
		_, err = tokens.StaticCredential(ctx, conn)
	} else {
		// A call gets its token when it is sent, so a check refreshes none.
		err = tokens.Connected(ctx, conn)
	}
	if err != nil {
		return callFailure(conn, toolcatalog.CredentialFailure(conn, err))
	}
	return nil
}

// Call sends one tools/call to conn's server with the credential of
// generation, and returns the server's answer with the stored values and
// the tokens of the attempt removed. A credential is used only while conn
// and generation are still stored after it was read, and the call is sent
// only while they still are once its session opened, so no credential of
// a rotated, reconnected, or replaced connection is sent.
func (a *storeMCPAttempt) Call(ctx context.Context, conn *connection.Connection, generation int64, tool string, args json.RawMessage) (*runtime.MCPResult, error) {
	catalogs, _, err := a.checker.toolCatalog()
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	a.hold(conn)
	current := func(ctx context.Context) error {
		if err := catalogs.Current(ctx, conn, generation); err != nil {
			return callFailure(conn, err)
		}
		return nil
	}
	call := mcp.GatewayCall{Current: current, Connection: conn.Name, Tool: tool, Arguments: args}
	if conn.Grant == connection.GrantStatic {
		access, err := a.checker.staticMCP.Call(ctx, conn)
		if err != nil {
			return nil, callFailure(conn, toolcatalog.CredentialFailure(conn, err))
		}
		if access.Generation() != generation {
			return nil, connectionChanged(conn)
		}
		call.Access = access
	} else {
		access, err := a.checker.gatewayMCP.Call(ctx, conn, current)
		if err != nil {
			return nil, callFailure(conn, err)
		}
		call.Access, call.Refresh = access, true
	}
	res, err := call.Run(ctx)
	// A credential that failed gets connection_changed or
	// reconnect_required when either holds now.
	var cerr *runctx.MCPCallError
	if errors.As(err, &cerr) && (cerr.Outcome == runctx.MCPAuthRejected || cerr.Outcome == runctx.MCPReconnectRequired) {
		var now *runctx.MCPCallError
		if errors.As(a.Check(ctx, conn, generation), &now) && ctx.Err() == nil {
			failed := *now
			failed.Dispatched = cerr.Dispatched
			return nil, &failed
		}
	}
	return res, err
}

// Account returns the account of conn under the credential of generation,
// read with the connection's stored state.
func (a *storeMCPAttempt) Account(ctx context.Context, conn *connection.Connection, generation int64) (string, error) {
	catalogs, _, err := a.checker.toolCatalog()
	if err != nil {
		return "", fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	return catalogs.Account(ctx, conn, generation)
}

// callFailure returns the outcome of a call of conn that err, a failure of
// a check or of a token source, refuses. An outcome passes as it is.
func callFailure(conn *connection.Connection, err error) error {
	var cerr *runctx.MCPCallError
	switch {
	case errors.As(err, &cerr):
		return cerr
	case toolcatalog.ConnectionChanged(err):
		return connectionChanged(conn)
	case errors.Is(err, broker.ErrReconnectRequired):
		return &runctx.MCPCallError{Outcome: runctx.MCPReconnectRequired,
			Text: fmt.Sprintf("connection %q is not connected, needs a reconnect, or its OAuth app is invalid", conn.Name)}
	}
	return &runctx.MCPCallError{Outcome: runctx.MCPUpstreamUnavailable,
		Text: fmt.Sprintf("connection %q could not refresh its token; try again later", conn.Name)}
}

func connectionChanged(conn *connection.Connection) *runctx.MCPCallError {
	return &runctx.MCPCallError{Outcome: runctx.MCPConnectionChanged,
		Text: fmt.Sprintf("connection %q was rotated, reconnected, removed, or replaced since the attempt started", conn.Name)}
}

// newMCPGateway returns the MCP gateway of the run's steps, or nil when its
// checker has none or the run is a workflow test case.
func (a *Agent) newMCPGateway() runtime.MCPGateway {
	if a.testSideEffects != nil {
		return nil
	}
	source, ok := a.connectionChecker.(MCPGatewaySource)
	if !ok {
		return nil
	}
	return source.MCPGateway()
}
