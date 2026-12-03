// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import "strings"

// ToolEntryKind names the source of a tool entry.
type ToolEntryKind string

const (
	// ToolEntryDAG offers one DAG as a tool.
	ToolEntryDAG ToolEntryKind = "dag"
)

// ToolEntry is one tool entry of a chat step.
type ToolEntry struct {
	Kind ToolEntryKind `json:"kind"`
	// Name is the key name of the entry: the name of the DAG. The tool name
	// comes from it.
	Name string `json:"name,omitempty"`
	// DAG is the DAG that a ToolEntryDAG entry runs.
	DAG string `json:"dag,omitempty"`
	// NameFromDAG is set for an entry of the list form of tools. The tool
	// name is then the name of the loaded DAG, and the name of the entry only
	// when the DAG has no name.
	NameFromDAG bool `json:"nameFromDag,omitempty"`
	// Params maps an input name of the tool to a fixed value or to the model.
	Params map[string]ToolParam `json:"params,omitempty"`
}

// MaxToolNameLen is the longest tool name that a provider accepts.
const MaxToolNameLen = 64

// ToolName returns the tool name that the name of the entry gives: each
// character outside [A-Za-z0-9_-] becomes an underscore.
func (e ToolEntry) ToolName() string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		default:
			return '_'
		}
	}, e.Name)
}

// ToolParam is the value of one input of a tool entry.
type ToolParam struct {
	// Value is a fixed value. A fixed input is hidden from the model.
	Value any `json:"value,omitempty"`
	// FromAI leaves the input to the model.
	FromAI bool `json:"fromAI,omitempty"`
	// Description replaces the description of the input that the model sees.
	Description string `json:"description,omitempty"`
}
