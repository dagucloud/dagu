// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// An attempt records each connection of its step's mcp_servers in their
// order: its account, why it failed the start, and the outcome of its
// latest call. Every call counts, and a call that the gateway did not
// send counts as refused; a call that names no connection changes no
// outcome. The node keeps what the attempt recorded (Spec 107 §Run
// Records).
func TestMCPRecord(t *testing.T) {
	t.Parallel()

	step := mcpRecordStep("docs", "tracker", "files")
	ctx, recorded := watchMCP(context.Background(), step)
	record := MCPRecordFrom(ctx)
	require.NotNil(t, record)

	record.Started("docs", "ops@example.com", nil)
	attention := fmt.Errorf("%w: %w", broker.ErrReconnectRequired, broker.ErrNeedsAttention)
	record.Started("tracker", "", attention)
	record.Called("docs", "ok", true)
	record.Called("docs", "approval_required", false)
	record.Called("", "tool_not_offered", false)

	node := NewNode(step, NodeState{})
	node.SetMCPUse(recorded())
	state := node.State()
	assert.Equal(t, []ir.NodeMCPConnection{
		{Name: "docs", Account: "ops@example.com", LastOutcome: "approval_required"},
		{Name: "tracker", Failure: ir.ConnectionNeedsAttention},
		{Name: "files"},
	}, state.MCPConnections)
	assert.Equal(t, 3, state.MCPCalls)
	assert.Equal(t, 2, state.MCPRefused)
}

// A restarted record holds only what the new attempt records, and lists
// the connections of mcp_servers again without a connection past them
// that failed the start of the earlier attempt.
func TestMCPRecordRestart(t *testing.T) {
	t.Parallel()

	names := make([]string, maxMCPRecordConnections+1)
	for i := range names {
		names[i] = fmt.Sprintf("server%d", i)
	}
	ctx, recorded := watchMCP(context.Background(), mcpRecordStep(names...))
	record := MCPRecordFrom(ctx)
	record.Started("server0", "ops@example.com", nil)
	record.Called("server0", "rate_limited", true)
	record.Started("server32", "", fmt.Errorf("%w: %w", broker.ErrReconnectRequired, broker.ErrNeedsAttention))

	record.Restart()
	record.Called("server1", "approval_required", false)

	use := recorded()
	require.Len(t, use.connections, maxMCPRecordConnections)
	assert.Equal(t, ir.NodeMCPConnection{Name: "server0"}, use.connections[0])
	assert.Equal(t, ir.NodeMCPConnection{Name: "server1", LastOutcome: "approval_required"}, use.connections[1])
	assert.Equal(t, 1, use.calls)
	assert.Equal(t, 1, use.refused)
}

// The record lists the first 32 connections of mcp_servers, and keeps at
// most 256 bytes of an account, cut on a UTF-8 boundary, so that each
// write of the step's status stays small. A connection past them that
// fails the start is added with its failure, which then reaches the run's
// failure cause and its run event.
func TestMCPRecordBounds(t *testing.T) {
	t.Parallel()

	names := make([]string, maxMCPRecordConnections+8)
	for i := range names {
		names[i] = fmt.Sprintf("server%d", i)
	}
	ctx, recorded := watchMCP(context.Background(), mcpRecordStep(names...))
	account := strings.Repeat("a", maxMCPAccountBytes-1) + "é" + strings.Repeat("b", 64<<10)
	MCPRecordFrom(ctx).Started("server0", account, nil)

	MCPRecordFrom(ctx).Started("server33", "", nil)
	attention := fmt.Errorf("%w: %w", broker.ErrReconnectRequired, broker.ErrNeedsAttention)
	MCPRecordFrom(ctx).Started("server34", "", attention)

	use := recorded()
	require.Len(t, use.connections, maxMCPRecordConnections+1)
	assert.Equal(t, "server31", use.connections[maxMCPRecordConnections-1].Name)
	assert.Equal(t, ir.NodeMCPConnection{Name: "server34", Failure: ir.ConnectionNeedsAttention}, use.connections[maxMCPRecordConnections])
	assert.Equal(t, strings.Repeat("a", maxMCPAccountBytes-1), use.connections[0].Account)

	node := &ir.Node{Step: ir.Step{Name: "triage"}, Status: ir.NodeFailed, MCPConnections: use.connections}
	event := eventstore.NewDAGRunEvent(eventstore.Source{Service: eventstore.SourceServiceServer}, eventstore.TypeDAGRunFailed,
		&ir.DAGRunStatus{Name: "mcp", DAGRunID: "run-1", AttemptID: "attempt-1", Status: ir.Failed, Nodes: []*ir.Node{node}}, nil)
	require.NotNil(t, event)
	decoded, err := eventstore.DAGRunStatusFromEvent(event)
	require.NoError(t, err)
	assert.Equal(t, []string{"server34"}, decoded.ConnectionCause())
}

// A step without mcp_servers gets no record, and records nothing.
func TestMCPRecordWithoutServers(t *testing.T) {
	t.Parallel()

	ctx, recorded := watchMCP(context.Background(), ir.Step{Name: "plain"})
	record := MCPRecordFrom(ctx)
	assert.Nil(t, record)
	record.Started("docs", "ops@example.com", nil)
	record.Called("docs", "ok", true)
	assert.Equal(t, mcpUse{}, recorded())
}

// An agent.run step with mcp_servers gets a record of its connections, as
// a chat.completion step does.
func TestMCPRecordAgentRun(t *testing.T) {
	t.Parallel()

	step := ir.Step{Name: "review", AgentRun: &ir.AgentRun{Provider: "claude", MCPServers: []ir.MCPServer{{Connection: "docs"}}}}
	ctx, recorded := watchMCP(context.Background(), step)
	record := MCPRecordFrom(ctx)
	require.NotNil(t, record)
	record.Started("docs", "ops@example.com", nil)
	record.Called("docs", "ok", true)
	assert.Equal(t, []ir.NodeMCPConnection{{Name: "docs", Account: "ops@example.com", LastOutcome: "ok"}}, recorded().connections)
}

// mcpRecordStep returns a chat.completion step whose mcp_servers name
// connections.
func mcpRecordStep(connections ...string) ir.Step {
	step := ir.Step{Name: "triage", ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeChat}, LLM: &ir.LLMConfig{}}
	for _, name := range connections {
		step.LLM.MCPServers = append(step.LLM.MCPServers, ir.MCPServer{Connection: name})
	}
	return step
}
