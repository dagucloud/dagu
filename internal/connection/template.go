// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import "strings"

// Template is a starter DAG that uses one connection. Templates are
// compiled into the binary.
type Template struct {
	// ID identifies the template, such as mcp-call.
	ID          string
	Description string
	// spec is the DAG's YAML, with templateConnection in place of the
	// connection's name.
	spec string
}

// templateConnection stands for the connection's name in a template's
// spec, inside double quotes, so a name such as 123 or true stays a
// string. Spec replaces it only after the name passes ValidateName, whose
// names hold no quote or backslash, so a name cannot change the YAML's
// structure.
const templateConnection = "<connection>"

// templates work with a connection of any provider.
var templates = []Template{
	{
		ID:          "mcp-call",
		Description: "Call one tool of an MCP server through a connection and print its result",
		spec: `type: graph
params:
  - name: URL
    type: string
    description: The MCP server's URL, on one of the connection's bound hosts
    required: true
  - name: TOOL
    type: string
    description: The tool to call. The connection page and dagu connection tools list them
    required: true
  - name: ARGUMENTS
    type: string
    description: The tool's arguments, as a JSON object
    required: true
    default: "{}"
steps:
  - id: call
    action: mcp.call
    with:
      connection: "<connection>"
      url: ${params.URL}
      tool: ${params.TOOL}
      arguments: ${params.ARGUMENTS}
`,
	},
}

// Templates returns the starter DAGs.
func Templates() []Template {
	return append([]Template(nil), templates...)
}

// Spec returns t's DAG YAML, which names the connection name. It fails
// with ErrInvalid when name is not a valid connection name.
func (t Template) Spec(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	return strings.ReplaceAll(t.spec, templateConnection, name), nil
}
