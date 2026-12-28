// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// MaxToolProgress bounds the tool snapshots a node keeps.
const MaxToolProgress = 8

// ToolProgress is the sanitized, live state of one ACP tool call: an opaque
// ID unique within the run, a known ACP kind, and a known ACP status. Nothing
// else of the call is kept, so the node status holds no tool data.
type ToolProgress struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
}

var toolKinds = map[string]bool{
	"read": true, "edit": true, "delete": true, "move": true, "search": true,
	"execute": true, "think": true, "fetch": true, "switch_mode": true, "other": true,
}

// NormalizeToolKind returns kind when ACP defines it, else "other".
func NormalizeToolKind(kind string) string {
	if toolKinds[kind] {
		return kind
	}
	return "other"
}

// IsToolStatus reports whether status is an ACP tool call status.
func IsToolStatus(status string) bool {
	switch status {
	case "pending", "in_progress", "completed", "failed":
		return true
	}
	return false
}
