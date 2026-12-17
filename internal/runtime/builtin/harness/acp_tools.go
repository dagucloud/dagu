// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"slices"
	"strconv"
	"sync/atomic"

	acp "github.com/coder/acp-go-sdk"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

var _ executor.ToolProgressHandler = (*harnessExecutor)(nil)

// toolSeq numbers tool calls so that an ID is unique within the run's process.
var toolSeq atomic.Uint64

// toolTracker keeps the sanitized state of the latest tool calls of one ACP
// attempt, for the A2A stream (Spec 111). Only the allowlisted tool_call and
// tool_call_update notifications are read, and only a known kind and status
// are kept; the agent's IDs, titles, inputs, and results are discarded.
type toolTracker struct {
	calls []trackedTool
}

type trackedTool struct {
	source string
	ir.ToolProgress
}

func (t *toolTracker) update(u acp.SessionUpdate) {
	switch {
	case u.ToolCall != nil:
		kind, status := string(u.ToolCall.Kind), string(u.ToolCall.Status)
		call := t.find(string(u.ToolCall.ToolCallId))
		if call == nil {
			t.calls = append(t.calls, trackedTool{source: string(u.ToolCall.ToolCallId)})
			call = &t.calls[len(t.calls)-1]
			call.ID = "tool-" + strconv.FormatUint(toolSeq.Add(1), 10)
			call.Kind = "other"
			if len(t.calls) > ir.MaxToolProgress {
				t.calls = slices.Clone(t.calls[len(t.calls)-ir.MaxToolProgress:])
				call = &t.calls[len(t.calls)-1]
			}
		}
		call.set(kind, status)
	case u.ToolCallUpdate != nil:
		call := t.find(string(u.ToolCallUpdate.ToolCallId))
		if call == nil {
			return
		}
		var kind, status string
		if u.ToolCallUpdate.Kind != nil {
			kind = string(*u.ToolCallUpdate.Kind)
		}
		if u.ToolCallUpdate.Status != nil {
			status = string(*u.ToolCallUpdate.Status)
		}
		call.set(kind, status)
	}
}

func (c *trackedTool) set(kind, status string) {
	if kind != "" {
		c.Kind = ir.NormalizeToolKind(kind)
	}
	if ir.IsToolStatus(status) {
		c.Status = status
	}
}

func (t *toolTracker) find(source string) *trackedTool {
	for i := range t.calls {
		if t.calls[i].source == source {
			return &t.calls[i]
		}
	}
	return nil
}

func (t *toolTracker) snapshot() []ir.ToolProgress {
	out := make([]ir.ToolProgress, 0, len(t.calls))
	for _, c := range t.calls {
		if c.Status != "" {
			out = append(out, c.ToolProgress)
		}
	}
	return out
}

// GetToolProgress reports the live tool state of the running ACP attempt, and
// nothing once the attempt has ended.
func (e *harnessExecutor) GetToolProgress() []ir.ToolProgress {
	e.mu.Lock()
	client := e.acpClient
	e.mu.Unlock()
	if client == nil {
		return nil
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.tools == nil {
		return nil
	}
	return client.tools.snapshot()
}
