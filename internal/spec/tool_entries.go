// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// toolCategoryDAGs is the key that lists the DAG tools.
const toolCategoryDAGs = "dags"

// toolEntryKeys lists the keys of an entry for each category.
var toolEntryKeys = map[string][]string{
	toolCategoryDAGs: {"name"},
}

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

// parseToolMapValue parses the keys dags and tools of a chat.completion step or
// of an llm block. prefix is the path of the block. It returns nil when no key
// is set. The key tools holds the deprecated list form.
func parseToolMapValue(rawDAGs, rawTools any, prefix string) (*toolMap, error) {
	if rawDAGs == nil && rawTools == nil {
		return nil, nil
	}
	dagsPath, toolsPath := prefix+"."+toolCategoryDAGs, prefix+".tools"
	if list, isList := rawTools.([]any); isList {
		if rawDAGs != nil {
			return nil, ir.NewValidationError(dagsPath, nil,
				fmt.Errorf("key %q and key %q contradict each other; the list form of tools already lists the DAG tools", "dags", "tools"))
		}
		return parseToolList(list, toolsPath)
	}
	if rawTools != nil {
		return nil, ir.NewValidationError(toolsPath, rawTools,
			fmt.Errorf("tools must be a list of DAG names, got %s; list the DAG tools in the key dags", describeYAMLKind(rawTools)))
	}
	tm := &toolMap{}
	if err := tm.addDAGs(rawDAGs, dagsPath); err != nil {
		return nil, err
	}
	return tm, nil
}

// parseToolList parses the list form of tools: a list of DAG names. The list
// form is DEPRECATED: use the key dags. Each name is an entry of dags with no
// params, and the tool name is the name of the loaded DAG.
func parseToolList(list []any, path string) (*toolMap, error) {
	tm := &toolMap{}
	for i, item := range list {
		entryPath := fmt.Sprintf("%s[%d]", path, i)
		name, ok := item.(string)
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, ir.NewValidationError(entryPath, item,
				fmt.Errorf("an entry of the list form of tools must be the name of a DAG, got %s; the list form is deprecated, use the key dags", describeYAMLKind(item)))
		}
		tm.entries = append(tm.entries, toolMapEntry{
			entry: ir.ToolEntry{Kind: ir.ToolEntryDAG, Name: name, DAG: name, NameFromDAG: true},
			path:  entryPath,
		})
	}
	return tm, nil
}

// addDAGs adds the entries of the key dags. The duplicate names are checked by
// check, once the map is complete.
func (tm *toolMap) addDAGs(raw any, path string) error {
	entries, err := parseEntryList(toolCategoryDAGs, raw, path)
	if err != nil {
		return err
	}
	tm.entries = append(tm.entries, entries...)
	return nil
}

// parseEntryList parses the list of entries of a category at path.
func parseEntryList(category string, raw any, path string) ([]toolMapEntry, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, ir.NewValidationError(path, raw,
			fmt.Errorf("%s must be a list of entries, got %s", category, describeYAMLKind(raw)))
	}
	entries := make([]toolMapEntry, 0, len(list))
	for i, item := range list {
		entryPath := fmt.Sprintf("%s[%d]", path, i)
		entry, err := parseToolMapEntry(category, item, entryPath)
		if err != nil {
			return nil, err
		}
		entries = append(entries, toolMapEntry{entry: *entry, path: entryPath})
	}
	return entries, nil
}

// checkClosedKeys checks the keys of a closed block at path. The error names the
// first unknown key in sorted order, the block and the valid keys.
func checkClosedKeys(path string, raw map[string]any, block string, valid []string) error {
	for _, key := range sortedKeys(raw) {
		if !slices.Contains(valid, key) {
			return ir.NewValidationError(path+"."+key, raw[key],
				fmt.Errorf("unknown key %q in %s; valid keys are %s", key, block, strings.Join(valid, ", ")))
		}
	}
	return nil
}

// describeYAMLKind names the kind of a YAML value for an error.
func describeYAMLKind(value any) string {
	switch value.(type) {
	case nil:
		return "no value"
	case string:
		return "a string"
	case []any:
		return "a list"
	case map[string]any:
		return "a map"
	case bool:
		return "a boolean"
	default:
		return fmt.Sprintf("%T", value)
	}
}

// parseToolMapEntry reads one entry of the key dags.
func parseToolMapEntry(category string, item any, path string) (*ir.ToolEntry, error) {
	raw, ok := item.(map[string]any)
	if !ok {
		return nil, ir.NewValidationError(path, item,
			fmt.Errorf("an entry of %s must be an object with the key name, got %s", category, describeYAMLKind(item)))
	}
	if err := checkClosedKeys(path, raw, "an entry of "+category, toolEntryKeys[category]); err != nil {
		return nil, err
	}

	rawName, present := raw["name"]
	name, isString := rawName.(string)
	name = strings.TrimSpace(name)
	if !present || !isString || name == "" {
		return nil, ir.NewValidationError(path+".name", rawName, fmt.Errorf("name is required and must be a non-empty string"))
	}
	return &ir.ToolEntry{Kind: ir.ToolEntryDAG, Name: name, DAG: name}, nil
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
