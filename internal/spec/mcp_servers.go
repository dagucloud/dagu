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
	// mcpServerKeyName names and mcpServerKeyHeaders gives its headers.
	mcpServerKeyURL     = "url"
	mcpServerKeyName    = "name"
	mcpServerKeyHeaders = "headers"
	// mcpBridgeServer is the name of the tool bridge's server (Spec 091),
	// which no inline entry takes.
	mcpBridgeServer = "dagu"
)

// mcpServerKeys lists the keys of an entry that names a connection.
var mcpServerKeys = []string{mcpServerKeyConnection, mcpServerKeyTools, mcpServerKeyUnattended}

// mcpInlineKeys lists the keys of an inline entry.
var mcpInlineKeys = []string{mcpServerKeyName, mcpServerKeyURL, mcpServerKeyHeaders, mcpServerKeyTools, mcpServerKeyUnattended}

var errMCPServersChatOnly = errors.New("mcp_servers works only on a chat.completion step, under with")

// parseMCPServers reads the key mcp_servers at path: a list of entries, each
// a connection name, an object with connection and the optional tools and
// unattended (Spec 095 "One Key"), or an inline entry with name and url
// (Spec 090 "MCP servers"). Every name is a literal, and no two entries
// name one server. A Google preset is refused by name, as this release does
// not serve it yet. It reads no connection record.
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
		j := slices.IndexFunc(servers, func(s ir.MCPServer) bool { return s.ServerName() == server.ServerName() })
		switch {
		case j < 0:
		case !server.Inline() && !servers[j].Inline():
			return nil, ir.NewValidationError(entryPath, nil,
				fmt.Errorf("two entries name the connection %q; list its tools in one entry", server.Connection))
		default:
			return nil, ir.NewValidationError(entryPath, nil,
				fmt.Errorf("two entries name the server %q; give the inline entry a name that no other entry names", server.ServerName()))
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
			fmt.Errorf("an entry of mcp_servers must be a connection name or an object with the key connection or url, got %s", describeYAMLKind(item)))
	}
	name, _ := raw[mcpServerKeyConnection].(string)
	if _, inline := raw[mcpServerKeyURL]; inline {
		if _, both := raw[mcpServerKeyConnection]; both {
			return ir.MCPServer{}, ir.NewValidationError(path, nil,
				errors.New("an entry names a connection or a url, never both"))
		}
		return parseInlineMCPServer(raw, path)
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
	if err := parseMCPToolLists(raw, path, &server); err != nil {
		return ir.MCPServer{}, err
	}
	return server, nil
}

// parseInlineMCPServer reads the inline entry raw at path (Spec 090 "MCP
// servers"). A url and a header value can hold a reference, which the step
// resolves when it starts; the checks of a value apply as written. An error
// never shows the url or a header value, since either can hold a secret.
func parseInlineMCPServer(raw map[string]any, path string) (ir.MCPServer, error) {
	for _, key := range sortedKeys(raw) {
		if !slices.Contains(mcpInlineKeys, key) {
			return ir.MCPServer{}, unknownEntryKey(path, key, mcpInlineKeys)
		}
	}
	name, ok := raw[mcpServerKeyName].(string)
	if !ok || name == "" {
		return ir.MCPServer{}, ir.NewValidationError(path+"."+mcpServerKeyName, nil,
			errors.New("an inline entry needs a name"))
	}
	if err := validateLiteralName(name); err != nil {
		return ir.MCPServer{}, ir.NewValidationError(path+"."+mcpServerKeyName, nil, err)
	}
	if name == mcpBridgeServer {
		return ir.MCPServer{}, ir.NewValidationError(path+"."+mcpServerKeyName, nil,
			fmt.Errorf("the name %q belongs to the tool bridge; give the inline entry another name", mcpBridgeServer))
	}
	server := ir.MCPServer{Name: name}
	server.URL, _ = raw[mcpServerKeyURL].(string)
	if strings.TrimSpace(server.URL) == "" {
		return ir.MCPServer{}, ir.NewValidationError(path+"."+mcpServerKeyURL, nil,
			errors.New("url must be the URL of the MCP server"))
	}
	if !value.HasAnyReference(server.URL) {
		if err := connection.ValidateInlineURL(server.URL); err != nil {
			return ir.MCPServer{}, ir.NewValidationError(path+"."+mcpServerKeyURL, nil, err)
		}
	}
	if v, ok := raw[mcpServerKeyHeaders]; ok {
		headers, err := inlineHeaders(v, path+"."+mcpServerKeyHeaders)
		if err != nil {
			return ir.MCPServer{}, err
		}
		server.Headers = headers
	}
	if err := parseMCPToolLists(raw, path, &server); err != nil {
		return ir.MCPServer{}, err
	}
	return server, nil
}

// inlineHeaders reads the headers v of an inline entry at path: a map of
// string values, under the rules of the headers of a static connection
// (Spec 095 "Static Credentials"). It returns them keyed by lower-case name.
func inlineHeaders(v any, path string) (map[string]string, error) {
	raw, ok := v.(map[string]any)
	if !ok {
		return nil, ir.NewValidationError(path, nil, fmt.Errorf("headers must be a map of header names to values, got %s", describeYAMLKind(v)))
	}
	values := make(map[string]string, len(raw))
	for _, name := range sortedKeys(raw) {
		s, ok := raw[name].(string)
		if !ok {
			return nil, ir.NewValidationError(path+"."+name, nil, fmt.Errorf("a header value must be a string, got %s", describeYAMLKind(raw[name])))
		}
		values[name] = s
	}
	headers, err := connection.ValidateInlineHeaders(values)
	if err != nil {
		return nil, ir.NewValidationError(path, nil, err)
	}
	return headers, nil
}

// parseMCPToolLists reads tools and unattended of the entry raw at path
// into server.
func parseMCPToolLists(raw map[string]any, path string, server *ir.MCPServer) error {
	var err error
	if server.Tools, err = mcpToolNames(raw, mcpServerKeyTools, path); err != nil {
		return err
	}
	server.Unattended, err = mcpToolNames(raw, mcpServerKeyUnattended, path)
	return err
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
// mcp_servers, inline entries left out, each once with the consumer mcp_servers, in the order
// written.
func mcpServerConnections(dag *ir.DAG) []ir.ConnectionRef {
	var refs []ir.ConnectionRef
	walkSteps(dag, func(step ir.Step, _ string) {
		for _, server := range step.MCPServers() {
			if server.Inline() {
				continue
			}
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
		i := slices.IndexFunc(servers, func(server ir.MCPServer) bool { return !server.Inline() && server.Connection == conn })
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

// validateCLIMCPSecrets rejects a reference to a secret, by its name or by
// the process variable that an env secret reads, in the url or a header
// value of an inline entry of mcp_servers on a step that runs a CLI. The CLI
// would hold the secret, so a server that needs a key takes an mcp
// connection instead (Spec 090 "MCP servers").
func validateCLIMCPSecrets(dag *ir.DAG) ir.ErrorList {
	shared := sharedSecretNames(dag)
	if len(shared) == 0 {
		return nil
	}
	var errs ir.ErrorList
	for _, field := range ReferenceFields(dag) {
		if !field.cliMCPCredential {
			continue
		}
		for _, name := range referencedSecretNames(field.Value, shared) {
			errs = append(errs, ir.NewValidationError(field.Path, nil,
				fmt.Errorf("step %q: an inline entry of mcp_servers on a CLI step cannot refer to %s, because the CLI of the step would hold it; add an mcp connection for a server that needs a key",
					field.OwnerStepName, secretReference(name, shared[name]))))
		}
	}
	return errs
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
