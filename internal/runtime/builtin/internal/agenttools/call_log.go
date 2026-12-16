// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"slices"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
)

// CallLog records the tool calls that the loopback MCP servers of one
// attempt admitted, in their order of arrival: a refused call, a failed one
// and one of an unknown tool included. A nil log records nothing. It is safe
// for concurrent use.
type CallLog struct {
	mu    sync.Mutex
	calls []agentcli.Call
}

// Calls returns the recorded calls, in their order.
func (l *CallLog) Calls() []agentcli.Call {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

// add records a call of the tool of the server named server.
func (l *CallLog) add(server, tool string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, agentcli.Call{Server: server, Tool: tool})
}
