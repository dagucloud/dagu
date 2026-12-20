// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ExtensionURI names the Dagu workflow extension of the Agent Card.
const ExtensionURI = "urn:dagu:a2a:workflow:v1"

const securityScheme = "dagu"

// BuildCard returns the authenticated Agent Card of a published agent. url is
// the absolute JSON-RPC endpoint of the agent.
func BuildCard(entry a2apub.Entry, url string, maxWait time.Duration) *a2a.AgentCard {
	inputModes := []string{"application/json"}
	if entry.TextParam != "" {
		inputModes = append(inputModes, "text/plain")
	}
	outputModes := []string{"application/json"}
	if entry.TextOutput != "" {
		outputModes = append(outputModes, "text/plain")
	}
	schema := inputSchema(entry.Target)
	outputs := outputTypes(entry.Target)
	contract := map[string]any{
		"inputSchema":    schema,
		"outputs":        outputs,
		"maxWaitSeconds": int(maxWait / time.Second),
	}
	return &a2a.AgentCard{
		Name:        entry.Name,
		Description: entry.Description,
		Version:     digest(entry, schema, outputs),
		SupportedInterfaces: []*a2a.AgentInterface{
			a2a.NewAgentInterface(url, a2a.TransportProtocolJSONRPC),
		},
		Capabilities: a2a.AgentCapabilities{
			Streaming:  true,
			Extensions: []a2a.AgentExtension{{URI: ExtensionURI, Params: contract}},
		},
		DefaultInputModes:  inputModes,
		DefaultOutputModes: outputModes,
		Skills: []a2a.AgentSkill{{
			ID:          entry.ID,
			Name:        entry.Name,
			Description: entry.Description,
			Tags:        append([]string{}, entry.Tags...),
		}},
		SecuritySchemes: a2a.NamedSecuritySchemes{
			securityScheme: a2a.HTTPAuthSecurityScheme{Scheme: "Bearer"},
		},
		SecurityRequirements: a2a.SecurityRequirementsOptions{
			{securityScheme: a2a.SecuritySchemeScopes{}},
		},
	}
}

// inputSchema is the JSON Schema of the params: the DAG's own schema when it
// has one, otherwise one built from its parameter definitions.
func inputSchema(dag *ir.DAG) any {
	if dag != nil && len(dag.ParamSchema) > 0 {
		return json.RawMessage(dag.ParamSchema)
	}
	properties := map[string]any{}
	required := []string{}
	if dag != nil {
		for _, def := range dag.ParamDefs {
			if def.Name == "" {
				continue
			}
			property := map[string]any{"type": cmpType(def.Type)}
			if def.Description != "" {
				property["description"] = def.Description
			}
			if def.Default != nil {
				property["default"] = def.Default
			}
			if len(def.Enum) > 0 {
				property["enum"] = def.Enum
			}
			properties[def.Name] = property
			if def.Required {
				required = append(required, def.Name)
			}
		}
	}
	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func cmpType(t string) string {
	if t == "" {
		return "string"
	}
	return t
}

// outputTypes maps each declared output name to its type.
func outputTypes(dag *ir.DAG) map[string]string {
	types := map[string]string{}
	if dag == nil {
		return types
	}
	for name, out := range dag.Outputs {
		// An output with no declaration on a step keeps the JSON value its
		// source published, so it is advertised as json, not as a string.
		types[name] = "json"
		for _, step := range dag.Steps {
			if step.ID != out.Step {
				continue
			}
			for _, decl := range step.ValueOutputs() {
				if decl.Name != out.Output {
					continue
				}
				types[name] = "string"
				if decl.Type != "" {
					types[name] = decl.Type
				}
			}
		}
	}
	return types
}

// digest is a short hash of the publication and the DAG contract, so a client
// can tell when either changed.
func digest(entry a2apub.Entry, schema any, outputs map[string]string) string {
	tags := slices.Clone(entry.Tags)
	var yaml []byte
	if entry.Target != nil {
		yaml = entry.Target.YamlData
	}
	input := []any{entry.ID, entry.DAG, entry.Name, entry.Description, tags,
		entry.TextParam, entry.Retired, entry.StreamProgress, schema, outputs, strings.TrimSpace(string(yaml))}
	// Added only when set, so existing publications keep their card version.
	if entry.TextOutput != "" {
		input = append(input, entry.TextOutput)
	}
	data, _ := json.Marshal(input)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:4])
}
