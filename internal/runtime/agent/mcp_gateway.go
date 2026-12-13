// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/runtime"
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
		c.catalog, c.catalogErr = toolcatalog.New(toolcatalog.Config{
			Store:           c.store,
			Locks:           c.catalogLocks,
			Lister:          toolcatalog.NewMCPLister(c.tokens, nil),
			Static:          toolcatalog.NewStaticMCPLister(c.liveTokens, mcpprobe.New(nil)),
			Gateway:         toolcatalog.NewGatewayMCPLister(c.liveTokens, mcpprobe.New(nil)),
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

// Tools checks that conn is connected and its app valid through a broker
// that reads the live status, as a token request without a kept token
// does, and then returns the catalog that the gateway reads.
func (g storeMCPGateway) Tools(ctx context.Context, conn *connection.Connection) (*connection.Catalog, error) {
	catalogs, tokens, err := g.checker.toolCatalog()
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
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
