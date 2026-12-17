// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"context"
	"encoding/json"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/integrations/executor/a2aacp"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// maxReported bounds the tool calls a stream remembers; past it, no further
// progress is forwarded.
const maxReported = 512

// progressDiff finds the tool status changes of a run since the stream last
// looked. It turns each into a new snapshot built from allowed values only,
// converts it with the official SDK, and returns the SDK's parts unchanged.
type progressDiff struct {
	sent map[string]string
}

func (d *progressDiff) parts(ctx context.Context, status *ir.DAGRunStatus) [][]*a2a.Part {
	var out [][]*a2a.Part
	for _, node := range status.Nodes {
		for _, tool := range node.ToolProgress {
			if d.sent[tool.ID] == tool.Status || !ir.IsToolStatus(tool.Status) {
				continue
			}
			if d.sent == nil {
				d.sent = map[string]string{}
			}
			if len(d.sent) >= maxReported {
				return out
			}
			d.sent[tool.ID] = tool.Status
			kind := ir.NormalizeToolKind(tool.Kind)
			raw, err := json.Marshal(map[string]string{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    tool.ID,
				"kind":          kind,
				"title":         kind,
				"status":        tool.Status,
			})
			if err != nil {
				continue
			}
			res, err := a2aacp.ConvertUpdate(ctx, nil, a2aacp.Update{Type: "tool_call_update", Raw: raw})
			if err != nil || res == nil || res.Artifact != "" || len(res.Parts) == 0 {
				continue
			}
			out = append(out, res.Parts)
		}
	}
	return out
}
