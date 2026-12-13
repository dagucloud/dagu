// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

// An attempt records each connection of its step's mcp_servers in their
// order: its account, why it failed the start, and the outcome of its
// latest call. Every call counts, and a call that the gateway did not
// send counts as refused; a call that names no connection changes no
// outcome. The node keeps what the attempt recorded (Spec 107 §Run
// Records).
func TestMCPRecord(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Name:           "triage",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeChat},
		LLM: &ir.LLMConfig{MCPServers: []ir.MCPServer{
			{Connection: "docs"}, {Connection: "tracker"}, {Connection: "files"},
		}},
	}
	accounts := &accountConnections{accounts: map[string]string{"docs": "ops@example.com", "tracker": "bot@example.com"}}
	ctx := NewContext(context.Background(), &ir.DAG{Name: "mcp"}, "run-1", "dag.log", WithConnections(accounts))
	ctx, recorded := watchMCP(ctx, step)
	record := MCPRecordFrom(ctx)
	require.NotNil(t, record)

	record.Started(ctx, &connection.Connection{Name: "docs"}, nil)
	record.Started(ctx, &connection.Connection{Name: "docs"}, nil)
	attention := fmt.Errorf("%w: %w", broker.ErrReconnectRequired, broker.ErrNeedsAttention)
	record.Started(ctx, &connection.Connection{Name: "tracker"}, attention)
	record.Called("docs", "ok", true)
	record.Called("docs", "approval_required", false)
	record.Called("", "tool_not_offered", false)

	node := NewNode(step, NodeState{})
	node.SetMCPUse(recorded())
	state := node.State()
	assert.Equal(t, []ir.NodeMCPConnection{
		{Name: "docs", Account: "ops@example.com", LastOutcome: "approval_required"},
		{Name: "tracker", Account: "bot@example.com", Failure: ir.ConnectionNeedsAttention},
		{Name: "files"},
	}, state.MCPConnections)
	assert.Equal(t, 3, state.MCPCalls)
	assert.Equal(t, 2, state.MCPRefused)
	assert.Equal(t, 2, accounts.reads, "each account is read once")
}

// A step without mcp_servers gets no record, and records nothing.
func TestMCPRecordWithoutServers(t *testing.T) {
	t.Parallel()

	ctx, recorded := watchMCP(context.Background(), ir.Step{Name: "plain"})
	record := MCPRecordFrom(ctx)
	assert.Nil(t, record)
	record.Started(ctx, &connection.Connection{Name: "docs"}, nil)
	record.Called("docs", runctx.MCPOutcome("ok"), true)
	assert.Equal(t, mcpUse{}, recorded())
}

// accountConnections gives each connection the account of accounts.
type accountConnections struct {
	accounts map[string]string
	reads    int
}

func (c *accountConnections) Connection(_ context.Context, name string) (*connection.Connection, error) {
	return &connection.Connection{Name: name}, nil
}

func (c *accountConnections) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	return "", 0, broker.ErrReconnectRequired
}

func (c *accountConnections) Rejected(context.Context, *connection.Connection, string, string, time.Duration) (string, time.Duration, error) {
	return "", 0, broker.ErrReconnectRequired
}

func (c *accountConnections) Account(_ context.Context, conn *connection.Connection) (string, error) {
	c.reads++
	return c.accounts[conn.Name], nil
}
