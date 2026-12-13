// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

// MCPRecord records how one attempt of a step uses the connections of its
// mcp_servers, for the step's node status (Spec 107 §Run Records). The
// methods of a nil record do nothing.
type MCPRecord struct {
	conns Connections

	mu  sync.Mutex
	use mcpUse
	// accountRead holds the connections whose account was read.
	accountRead map[string]bool
}

// mcpUse is what an MCPRecord holds when its attempt ends.
type mcpUse struct {
	connections []ir.NodeMCPConnection
	calls       int
	refused     int
}

type mcpRecordKey struct{}

// MCPRecordFrom returns the record of the attempt that ctx runs, or nil.
func MCPRecordFrom(ctx context.Context) *MCPRecord {
	record, _ := ctx.Value(mcpRecordKey{}).(*MCPRecord)
	return record
}

// watchMCP returns ctx, which carries the record of one attempt of step,
// and a func that returns what the attempt recorded. A step without
// mcp_servers gets no record.
func watchMCP(ctx context.Context, step ir.Step) (context.Context, func() mcpUse) {
	servers := step.MCPServers()
	if servers == nil {
		return ctx, func() mcpUse { return mcpUse{} }
	}
	record := &MCPRecord{accountRead: make(map[string]bool)}
	if rCtx, ok := LookupDAGContext(ctx); ok {
		record.conns = rCtx.Connections
	}
	for _, server := range servers {
		record.use.connections = append(record.use.connections, ir.NodeMCPConnection{Name: server.Connection})
	}
	return context.WithValue(ctx, mcpRecordKey{}, record), record.snapshot
}

// Started records the start of conn's server in the attempt, which err
// failed when it is not nil: the account that conn acts as, and the
// failure of a connection that could hand out no credential. The account
// is read once, also after a failed start, so that the run shows which
// account to reconnect.
func (r *MCPRecord) Started(ctx context.Context, conn *connection.Connection, err error) {
	if r == nil || conn == nil {
		return
	}
	var failure ir.ConnectionFailure
	switch {
	case errors.Is(err, broker.ErrNeedsAttention):
		failure = ir.ConnectionNeedsAttention
	case errors.Is(err, broker.ErrReconnectRequired):
		failure = ir.ConnectionReconnectRequired
	}
	r.mu.Lock()
	entry := r.entry(conn.Name)
	if entry == nil {
		r.mu.Unlock()
		return
	}
	entry.Failure = failure
	readAccount := !r.accountRead[conn.Name] && r.conns != nil
	r.accountRead[conn.Name] = true
	r.mu.Unlock()
	if !readAccount {
		return
	}
	account, err := r.conns.Account(ctx, conn)
	if err != nil {
		logger.Debug(ctx, "Failed to read the account of a connection", tag.Name(conn.Name), tag.Error(err))
		return
	}
	r.mu.Lock()
	r.entry(conn.Name).Account = account
	r.mu.Unlock()
}

// Called records a call of the gateway to the server of the connection
// name with outcome. sent reports that the gateway sent the call to the
// server. A call that names no connection, of a tool that the gateway does
// not offer, changes no connection's last outcome.
func (r *MCPRecord) Called(name string, outcome runctx.MCPOutcome, sent bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.use.calls++
	if !sent {
		r.use.refused++
	}
	if entry := r.entry(name); entry != nil {
		entry.LastOutcome = string(outcome)
	}
}

// entry returns the connection name of the record, or nil. The caller
// holds mu.
func (r *MCPRecord) entry(name string) *ir.NodeMCPConnection {
	for i := range r.use.connections {
		if r.use.connections[i].Name == name {
			return &r.use.connections[i]
		}
	}
	return nil
}

func (r *MCPRecord) snapshot() mcpUse {
	r.mu.Lock()
	defer r.mu.Unlock()
	use := r.use
	use.connections = slices.Clone(use.connections)
	return use
}
