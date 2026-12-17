// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import "strings"

// ToolEntryKind names the source of a tool entry.
type ToolEntryKind string

const (
	// ToolEntryDAG offers one DAG as a tool.
	ToolEntryDAG ToolEntryKind = "dag"
)

// ToolEntry is one tool entry of a chat or agent.run step.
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
	return toolName(e.Name)
}

// toolName returns name with each character outside [A-Za-z0-9_-] replaced
// by an underscore.
func toolName(name string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		default:
			return '_'
		}
	}, name)
}

// BuiltinTools is the neutral choice of the built-in tools of an agent.run
// step (Spec 090, "The builtin category"). The CLI runs these tools itself.
type BuiltinTools struct {
	Read   bool `json:"read,omitempty"`
	Write  bool `json:"write,omitempty"`
	Edit   bool `json:"edit,omitempty"`
	Search bool `json:"search,omitempty"`
	// Shell is nil when the shell tool is not selected.
	Shell *BuiltinShell `json:"shell,omitempty"`
}

// Names returns the names of the built-in tools that b turns on, in the
// order read, write, edit, search, shell. A nil b turns on none.
func (b *BuiltinTools) Names() []string {
	if b == nil {
		return nil
	}
	var names []string
	for _, tool := range []struct {
		name string
		on   bool
	}{{"read", b.Read}, {"write", b.Write}, {"edit", b.Edit}, {"search", b.Search}, {"shell", b.Shell != nil}} {
		if tool.on {
			names = append(names, tool.name)
		}
	}
	return names
}

// BuiltinShell holds the command patterns of the shell tool. A pattern is a
// command prefix. A final " *" means any arguments.
type BuiltinShell struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny,omitempty"`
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
