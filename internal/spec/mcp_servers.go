// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ConnectionConsumerMCPServers is a step that names an MCP server in
// mcp_servers, which it reaches through the MCP gateway (Spec 095).
const ConnectionConsumerMCPServers = connection.ConsumerMCPServers

const (
	// mcpServersKey is the key of the with of chat.completion and of
	// agent.run, and of a step's llm block.
	mcpServersKey          = "mcp_servers"
	mcpServerKeyConnection = "connection"
	mcpServerKeyTools      = "tools"
	mcpServerKeyUnattended = "unattended"
	// mcpServerKeyServer names a Google preset beside connection.
	mcpServerKeyServer = "server"
	// mcpServerKeyURL makes an entry the inline entry of Spec 090, which
	// mcpServerKeyName names.
	mcpServerKeyURL  = "url"
	mcpServerKeyName = "name"
)

// mcpServerKeys lists the keys of an entry that names a connection.
var mcpServerKeys = []string{mcpServerKeyConnection, mcpServerKeyTools, mcpServerKeyUnattended}

var errMCPServersChatOnly = errors.New("mcp_servers works only on a chat.completion step, under with")

// parseMCPServers reads the key mcp_servers at path: a list of entries, each
// a connection name or an object with connection and the optional tools and
// unattended (Spec 095 "One Key"). Every name is a literal, and no two
// entries name one connection. A Google preset and the inline entry of Spec
// 090 are refused by name, as this release does not serve them yet. It reads
// no connection record.
func parseMCPServers(raw any, path string) ([]ir.MCPServer, error) {
	if raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, ir.NewValidationError(path, nil,
			fmt.Errorf("mcp_servers must be a list of entries, got %s", describeYAMLKind(raw)))
	}
	servers := make([]ir.MCPServer, 0, len(list))
	for i, item := range list {
		entryPath := fmt.Sprintf("%s[%d]", path, i)
		server, err := parseMCPServer(item, entryPath)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(servers, func(s ir.MCPServer) bool { return s.Connection == server.Connection }) {
			return nil, ir.NewValidationError(entryPath, nil,
				fmt.Errorf("two entries name the connection %q; list its tools in one entry", server.Connection))
		}
		servers = append(servers, server)
	}
	return servers, nil
}

// parseMCPServer reads one entry of mcp_servers at path.
func parseMCPServer(item any, path string) (ir.MCPServer, error) {
	if name, ok := item.(string); ok {
		if strings.Contains(name, "/") {
			return ir.MCPServer{}, ir.NewValidationError(path, nil, presetUnsupported(name))
		}
		if err := validateLiteralName(name); err != nil {
			return ir.MCPServer{}, ir.NewValidationError(path, nil, err)
		}
		return ir.MCPServer{Connection: name}, nil
	}
	raw, ok := item.(map[string]any)
	if !ok {
		return ir.MCPServer{}, ir.NewValidationError(path, nil,
			fmt.Errorf("an entry of mcp_servers must be a connection name or an object with the key connection, got %s", describeYAMLKind(item)))
	}
	name, _ := raw[mcpServerKeyConnection].(string)
	if _, inline := raw[mcpServerKeyURL]; inline {
		return ir.MCPServer{}, ir.NewValidationError(path, nil, inlineUnsupported(raw))
	}
	if server, preset := raw[mcpServerKeyServer]; preset {
		return ir.MCPServer{}, ir.NewValidationError(path, nil, presetUnsupported(fmt.Sprintf("%s/%v", name, server)))
	}
	for _, key := range sortedKeys(raw) {
		if !slices.Contains(mcpServerKeys, key) {
			return ir.MCPServer{}, unknownEntryKey(path, key, mcpServerKeys)
		}
	}
	if name == "" {
		return ir.MCPServer{}, ir.NewValidationError(path+"."+mcpServerKeyConnection, nil,
			errors.New("connection must be the name of an mcp connection"))
	}
	if err := validateLiteralName(name); err != nil {
		return ir.MCPServer{}, ir.NewValidationError(path+"."+mcpServerKeyConnection, nil, err)
	}
	server := ir.MCPServer{Connection: name}
	var err error
	if server.Tools, err = mcpToolNames(raw, mcpServerKeyTools, path); err != nil {
		return ir.MCPServer{}, err
	}
	if server.Unattended, err = mcpToolNames(raw, mcpServerKeyUnattended, path); err != nil {
		return ir.MCPServer{}, err
	}
	return server, nil
}

// mcpToolNames reads the list of tool names under key of the entry raw at
// path. It returns nil when the key is absent and an empty list when the
// list is empty, since an absent tools offers every tool and an empty one
// none.
func mcpToolNames(raw map[string]any, key, path string) ([]string, error) {
	v, ok := raw[key]
	if !ok {
		return nil, nil
	}
	path += "." + key
	list, ok := v.([]any)
	if !ok {
		return nil, ir.NewValidationError(path, nil, fmt.Errorf("%s must be a list of tool names, got %s", key, describeYAMLKind(v)))
	}
	names := make([]string, 0, len(list))
	for i, item := range list {
		name, ok := item.(string)
		switch {
		case !ok || strings.TrimSpace(name) == "":
			return nil, ir.NewValidationError(fmt.Sprintf("%s[%d]", path, i), nil,
				fmt.Errorf("a tool name must be a non-empty string, got %s", describeYAMLKind(item)))
		case value.HasAnyReference(name):
			return nil, ir.NewValidationError(fmt.Sprintf("%s[%d]", path, i), nil,
				fmt.Errorf("%q must be a literal tool name, not a reference", name))
		}
		names = append(names, name)
	}
	return names, nil
}

func presetUnsupported(entry string) error {
	return fmt.Errorf("the entry %q names a Google preset, which mcp_servers does not support in this version of Dagu yet; name an mcp connection", entry)
}

// mcpServerConnections returns the connections that steps name in
// mcp_servers, each once with the consumer mcp_servers, in the order
// written.
func mcpServerConnections(dag *ir.DAG) []ir.ConnectionRef {
	var refs []ir.ConnectionRef
	walkSteps(dag, func(step ir.Step, _ string) {
		for _, server := range step.MCPServers() {
			if !slices.ContainsFunc(refs, func(ref ir.ConnectionRef) bool { return ref.Name == server.Connection }) {
				refs = append(refs, ir.ConnectionRef{Name: server.Connection, Consumers: []string{ConnectionConsumerMCPServers}})
			}
		}
	})
	return refs
}

// MCPServerSteps returns, for each step of dag named stepName, foreach
// bodies and handlers included, its entry of mcp_servers that names the
// connection conn. found reports whether dag has a step of that name, and
// entries is nil when one of them names no such entry.
func MCPServerSteps(dag *ir.DAG, stepName, conn string) (found bool, entries []ir.MCPServer) {
	names := true
	walkSteps(dag, func(step ir.Step, _ string) {
		if step.Name != stepName {
			return
		}
		found = true
		servers := step.MCPServers()
		i := slices.IndexFunc(servers, func(server ir.MCPServer) bool { return server.Connection == conn })
		if i < 0 {
			names = false
			return
		}
		entries = append(entries, servers[i])
	})
	if !names {
		return found, nil
	}
	return found, entries
}

// rejectNullMCPServers refuses a null mcp_servers in the llm block of raw,
// a step's normalized map, which is the only place where a null key still
// differs from a missing one.
func rejectNullMCPServers(raw map[string]any) error {
	llm, _ := raw["llm"].(map[string]any)
	if v, ok := llm[mcpServersKey]; ok && v == nil {
		return ir.NewValidationError("llm."+mcpServersKey, nil, fmt.Errorf("%s must be a list of entries, got null", mcpServersKey))
	}
	return nil
}

// inlineUnsupported refuses the inline entry raw by its name, and leaves out
// its URL and headers, which can hold a secret.
func inlineUnsupported(raw map[string]any) error {
	const text = "an inline entry, an entry with url, which this version of Dagu does not support yet; add an mcp connection and name it in connection"
	if name, ok := raw[mcpServerKeyName].(string); ok && name != "" {
		return fmt.Errorf("the entry %q is %s", name, text)
	}
	return errors.New("the entry is " + text)
}

// declareMCPConnections declares each connection of mcp_servers in refs:
// one that refs checks before the first step gains the consumer
// mcp_servers there, and any other is returned, for DAG.MCPConnections.
func declareMCPConnections(refs []ir.ConnectionRef, mcp []ir.ConnectionRef) []ir.ConnectionRef {
	var rest []ir.ConnectionRef
	for _, ref := range mcp {
		i := slices.IndexFunc(refs, func(r ir.ConnectionRef) bool { return r.Name == ref.Name && !r.CheckAtUse })
		if i < 0 {
			rest = append(rest, ref)
			continue
		}
		refs[i].Consumers = append(refs[i].Consumers, ConnectionConsumerMCPServers)
	}
	return rest
}
