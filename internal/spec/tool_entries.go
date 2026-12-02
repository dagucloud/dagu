// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// toolMapEntry is one tool entry with the path of the key as the author wrote
// it. An error names this path.
type toolMapEntry struct {
	entry ir.ToolEntry
	path  string
}

// toolMap holds the parsed tools of a step, in the order written.
type toolMap struct {
	entries []toolMapEntry
}

// isEmpty reports whether the map offers nothing.
func (tm *toolMap) isEmpty() bool {
	return tm == nil || len(tm.entries) == 0
}

// parseToolList parses the list form of tools: a list of DAG names. Each name
// is a DAG entry, and the tool name is the name of the loaded DAG.
func parseToolList(list []string, path string) (*toolMap, error) {
	tm := &toolMap{}
	for i, item := range list {
		entryPath := fmt.Sprintf("%s[%d]", path, i)
		name := strings.TrimSpace(item)
		if name == "" {
			return nil, ir.NewValidationError(entryPath, item,
				fmt.Errorf("an entry of tools must be the name of a DAG"))
		}
		tm.entries = append(tm.entries, toolMapEntry{
			entry: ir.ToolEntry{Kind: ir.ToolEntryDAG, Name: name, DAG: name, NameFromDAG: true},
			path:  entryPath,
		})
	}
	return tm, nil
}

// check applies the rules of the tool names to the map: a tool name above 64
// characters, and two entries with the same tool name. The error names the
// path of the entry that the author wrote.
func (tm *toolMap) check() error {
	if tm == nil {
		return nil
	}
	toolNames := make(map[string]string)
	for _, e := range tm.entries {
		name := e.entry.ToolName()
		if len(name) > ir.MaxToolNameLen {
			return ir.NewValidationError(e.path, e.entry.Name,
				fmt.Errorf("the tool name %q has %d characters, above the limit of %d", name, len(name), ir.MaxToolNameLen))
		}
		if first, dup := toolNames[name]; dup {
			return ir.NewValidationError(e.path, e.entry.Name,
				fmt.Errorf("tool name %q is also the tool name of %s", name, first))
		}
		toolNames[name] = e.path
	}
	return nil
}

// irEntries returns the entries as the IR keeps them.
func (tm *toolMap) irEntries() []ir.ToolEntry {
	if tm.isEmpty() {
		return nil
	}
	entries := make([]ir.ToolEntry, 0, len(tm.entries))
	for _, e := range tm.entries {
		entries = append(entries, e.entry)
	}
	return entries
}

// buildToolEntries returns the tool entries of a step or an llm block, checked.
func buildToolEntries(tools *toolMap) ([]ir.ToolEntry, error) {
	if err := tools.check(); err != nil {
		return nil, err
	}
	return tools.irEntries(), nil
}
