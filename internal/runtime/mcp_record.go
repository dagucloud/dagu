// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

// Bounds of what a step's node status records of its mcp_servers, so that
// each status write of the step stays small.
const (
	// maxMCPRecordConnections is how many connections of mcp_servers the
	// record lists, the first ones in their order. A connection past them
	// that fails the start is added, so that it stays the run's failure
	// cause; a start stops at its first failure, so there is one at most.
	maxMCPRecordConnections = 32
	// maxMCPAccountBytes bounds the account recorded for a connection.
	maxMCPAccountBytes = 256
)

// MCPRecord records how one attempt of a step uses the connections of its
// mcp_servers, for the step's node status (Spec 107 §Run Records). The
// methods of a nil record do nothing.
type MCPRecord struct {
	mu  sync.Mutex
	use mcpUse
	// listed is how many connections of mcp_servers the record lists
	// before a connection past them fails the start.
	listed int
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
	record := &MCPRecord{}
	for _, server := range servers[:min(len(servers), maxMCPRecordConnections)] {
		record.use.connections = append(record.use.connections, ir.NodeMCPConnection{Name: server.ServerName()})
	}
	record.listed = len(record.use.connections)
	return context.WithValue(ctx, mcpRecordKey{}, record), record.snapshot
}

// Restart forgets what the record holds, for a new attempt of the step,
// such as the fallback provider of a harness.run step, so that the node
// records the last one.
func (r *MCPRecord) Restart() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	connections := r.use.connections[:r.listed]
	for i := range connections {
		connections[i] = ir.NodeMCPConnection{Name: connections[i].Name}
	}
	r.use = mcpUse{connections: connections}
}

// Started records the start of the server of the connection name in the
// attempt, which err failed when it is not nil: the account that the
// connection acts as under the credential that the attempt pinned, and the
// failure of a connection that could hand out no credential.
func (r *MCPRecord) Started(name, account string, err error) {
	if r == nil {
		return
	}
	var failure ir.ConnectionFailure
	switch {
	case errors.Is(err, broker.ErrNeedsAttention):
		failure = ir.ConnectionNeedsAttention
	case errors.Is(err, broker.ErrReconnectRequired):
		failure = ir.ConnectionReconnectRequired
	}
	if len(account) > maxMCPAccountBytes {
		account = strings.ToValidUTF8(account[:maxMCPAccountBytes], "")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch entry := r.entry(name); {
	case entry != nil:
		entry.Account, entry.Failure = account, failure
	case failure != "":
		r.use.connections = append(r.use.connections, ir.NodeMCPConnection{Name: name, Account: account, Failure: failure})
	}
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
