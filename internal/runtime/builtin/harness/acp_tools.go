// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"strconv"
	"sync/atomic"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

var _ executor.ToolProgressHandler = (*harnessExecutor)(nil)

// toolSeq numbers tool calls within the process.
var (
	toolSeq atomic.Uint64
	// toolEpoch tells the processes of one run apart: a resumed run restarts
	// the sequence, and the stream must not mistake its calls for earlier ones.
	toolEpoch = strconv.FormatInt(time.Now().UnixNano(), 36)
)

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
		id := string(u.ToolCall.ToolCallId)
		call := t.find(id)
		if call == nil {
			if len(t.calls) == ir.MaxToolProgress {
				t.calls = t.calls[:copy(t.calls, t.calls[1:])]
			}
			t.calls = append(t.calls, trackedTool{source: id, ToolProgress: ir.ToolProgress{
				ID: "tool-" + toolEpoch + "-" + strconv.FormatUint(toolSeq.Add(1), 10), Kind: "other",
			}})
			call = &t.calls[len(t.calls)-1]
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
