// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/aiendpoint"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The mcp entries of a step (Spec 090, "MCP servers"). The loader does not
// read them yet: the key mcp_servers of agent.run is refused at load.

// toolCategoryMCP is the category of the mcp entries.
const toolCategoryMCP = "mcp"

// mcpEntryKeys lists the keys of an mcp entry.
var mcpEntryKeys = []string{"name", "url", "headers", "allow"}

// mcpServerNameRegexp is the rule for the name of an mcp entry.
var mcpServerNameRegexp = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// namedMCPNameRegexp is the rule for the name of an mcp entry with no url: the
// rule of the name of a MCP server entry of the AI page.
var namedMCPNameRegexp = regexp.MustCompile(aiendpoint.MCPNamePattern)

// bridgeServerName is the name of the MCP server of the tool bridge in the
// config of the CLI (Spec 091, "Tool bridge"). An mcp entry cannot use it.
const bridgeServerName = aiendpoint.ReservedMCPName

// parseMCPEntries parses a list of mcp entries at path. Two entries cannot
// share a name, and no entry can take the name of the tool bridge.
func parseMCPEntries(raw any, path string) ([]ir.ToolEntry, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, ir.NewValidationError(path, nil,
			fmt.Errorf("%s must be a list of entries, got %s", toolCategoryMCP, describeYAMLKind(raw)))
	}
	entries := make([]ir.ToolEntry, 0, len(list))
	names := make(map[string]string, len(list))
	for i, item := range list {
		entryPath := fmt.Sprintf("%s[%d]", path, i)
		entry, err := parseMCPEntry(item, entryPath)
		if err != nil {
			return nil, err
		}
		if entry.Name == bridgeServerName {
			return nil, ir.NewValidationError(entryPath+".name", entry.Name,
				fmt.Errorf("the name %q is the name of the tool bridge, which serves the Dagu tools of an agent.run step; use another name", bridgeServerName))
		}
		if first, dup := names[entry.Name]; dup {
			return nil, ir.NewValidationError(entryPath+".name", entry.Name,
				fmt.Errorf("mcp name %q is also the name of %s; the names must be unique", entry.Name, first))
		}
		names[entry.Name] = entryPath
		entries = append(entries, entry)
	}
	return entries, nil
}

// parseMCPEntry reads one mcp entry. An entry with url is inline: the CLI or
// the step connects to the server. An entry with no url names a MCP server
// entry of the AI page (Spec 095). It has no headers, because the entry holds
// the credentials.
func parseMCPEntry(item any, path string) (ir.ToolEntry, error) {
	raw, ok := item.(map[string]any)
	if !ok {
		return ir.ToolEntry{}, ir.NewValidationError(path, nil,
			fmt.Errorf("an entry of %s must be an object with the key name, got %s", toolCategoryMCP, describeYAMLKind(item)))
	}
	if err := checkClosedKeys(path, raw, mcpEntryKeys); err != nil {
		return ir.ToolEntry{}, err
	}
	rawName, present := raw["name"]
	name, isString := rawName.(string)
	name = strings.TrimSpace(name)
	if !present || !isString || name == "" {
		return ir.ToolEntry{}, ir.NewValidationError(path+".name", nil, fmt.Errorf("name is required and must be a non-empty string"))
	}
	if !mcpServerNameRegexp.MatchString(name) {
		return ir.ToolEntry{}, ir.NewValidationError(path+".name", name,
			fmt.Errorf("name of an mcp entry must match %s", mcpServerNameRegexp.String()))
	}
	source := &ir.MCPToolSource{}

	if rawURL, present := raw["url"]; !present {
		if !namedMCPNameRegexp.MatchString(name) {
			return ir.ToolEntry{}, ir.NewValidationError(path+".name", name,
				fmt.Errorf("name of an mcp entry with no url must match %s, the rule of a MCP server entry of the AI page", aiendpoint.MCPNamePattern))
		}
		if _, hasHeaders := raw["headers"]; hasHeaders {
			return ir.ToolEntry{}, ir.NewValidationError(path+".headers", nil,
				fmt.Errorf("headers is not valid on an mcp entry with no url; the MCP server entry %q of the AI page holds its credentials, so remove headers, or write the key url for an inline entry", name))
		}
	} else {
		text, ok := rawURL.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return ir.ToolEntry{}, ir.NewValidationError(path+".url", nil,
				fmt.Errorf("url must be a non-empty string; omit it to use the MCP server entry %q of the AI page", name))
		}
		text = strings.TrimSpace(text)
		// A value reference only has a final value at run time.
		if !cmnvalue.HasAnyReference(text) && !strings.Contains(text, "`") {
			parsed, err := url.Parse(text)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return ir.ToolEntry{}, ir.NewValidationError(path+".url", nil,
					fmt.Errorf("url must be an http or https URL"))
			}
		}
		source.URL = text
	}

	if rawHeaders, present := raw["headers"]; present {
		headers, ok := rawHeaders.(map[string]any)
		if !ok {
			return ir.ToolEntry{}, ir.NewValidationError(path+".headers", nil, fmt.Errorf("headers must be a map of strings"))
		}
		source.Headers = make(map[string]string, len(headers))
		for _, key := range sortedKeys(headers) {
			text, ok := headers[key].(string)
			if !ok {
				return ir.ToolEntry{}, ir.NewValidationError(path+".headers."+key, nil, fmt.Errorf("a header value must be a string"))
			}
			source.Headers[key] = text
		}
	}

	allowRaw, ok := raw["allow"].([]any)
	if !ok || len(allowRaw) == 0 {
		return ir.ToolEntry{}, ir.NewValidationError(path+".allow", nil,
			fmt.Errorf("allow is required and lists the server tools to offer"))
	}
	for i, item := range allowRaw {
		tool, ok := item.(string)
		if !ok || strings.TrimSpace(tool) == "" {
			return ir.ToolEntry{}, ir.NewValidationError(fmt.Sprintf("%s.allow[%d]", path, i), nil,
				fmt.Errorf("a tool name must be a non-empty string"))
		}
		source.Allow = append(source.Allow, strings.TrimSpace(tool))
	}
	return ir.ToolEntry{Kind: ir.ToolEntryMCP, Name: name, MCP: source}, nil
}

// rejectNamedMCP refuses an mcp entry with no url in an llm block that does not
// belong to a chat.completion step: the llm block of the DAG, which an agent DAG
// uses for its decisions, or the llm block of another action.
func rejectNamedMCP(field string, cfg *llmConfig) error {
	if cfg.usesNamedMCP() {
		return ir.NewValidationError(field+".tools.mcp", nil,
			fmt.Errorf("an mcp entry with no url names a MCP server entry of the AI page; only the actions chat.completion and agent.run can use it, and the llm block of a DAG or of another action cannot"))
	}
	return nil
}

// usesNamedMCP reports whether the tool map of the llm block has an mcp entry with
// no url (Spec 095, "The key tools.mcp"). The tool map is checked later: this reads
// the raw value only.
func (c *llmConfig) usesNamedMCP() bool {
	tools, ok := c.Tools.(map[string]any)
	if !ok {
		return false
	}
	entries, _ := tools[toolCategoryMCP].([]any)
	for _, item := range entries {
		if entry, ok := item.(map[string]any); ok {
			if _, hasURL := entry["url"]; !hasURL {
				return true
			}
		}
	}
	return false
}
