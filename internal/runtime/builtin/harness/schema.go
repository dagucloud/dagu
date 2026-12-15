// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/google/jsonschema-go/jsonschema"
)

var configSchema = &jsonschema.Schema{
	Type: "object",
	Properties: map[string]*jsonschema.Schema{
		"provider": {Type: "string", Description: providerDescription()},
		"skills": {
			Type:        "array",
			Description: "Agent Skills to put in the working directory before each attempt: the name of a skill of the skills directory, or a skill from GitHub.",
			Items: &jsonschema.Schema{
				AnyOf: []*jsonschema.Schema{
					{Type: "string", Description: "Name of a skill of the skills directory (skills/<name>/SKILL.md)."},
					{
						Type: "object",
						Properties: map[string]*jsonschema.Schema{
							"source": {Type: "string", Description: "GitHub owner/repo (default branch), owner/repo@tag, or owner/repo@<full commit SHA>. Tags and default branches can change; use a full SHA for reproducibility."},
							"name":   {Type: "string", Description: "Exact Agent Skill name."},
						},
						Required: []string{"source", "name"},
					},
				},
			},
		},
		"fallback": {
			Type: "array",
			Items: &jsonschema.Schema{
				Type: "object",
			},
			Description: "Ordered alternative provider configs tried after the primary config fails",
		},
	},
	// provider is required (validated in Go).
	// CLI providers pass other keys through as CLI flags.
}

func init() {
	registry.RegisterExecutorConfigSchema("harness", configSchema)
}

// providerDescription describes the key provider with the name of each
// built-in CLI.
func providerDescription() string {
	names := agentcli.Names()
	last := len(names) - 1
	return fmt.Sprintf("Harness provider name. Use a built-in CLI provider (%s, or %s) or a custom top-level harnesses entry.",
		strings.Join(names[:last], ", "), names[last])
}
