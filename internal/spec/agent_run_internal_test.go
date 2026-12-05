// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"encoding/json"
	"slices"
	"testing"

	dagschema "github.com/dagucloud/dagu/v2/internal/cmn/schema"
	"github.com/stretchr/testify/require"
)

// The schema refuses a connection on the built-in CLI providers that have no
// adapter, so its list must name the providers that the loader refuses.
func TestAgentRunSchemaNamesTheProvidersWithNoAdapter(t *testing.T) {
	t.Parallel()

	var doc struct {
		Definitions struct {
			AgentRun struct {
				AllOf []struct {
					If struct {
						Properties struct {
							Provider struct {
								Enum []string `json:"enum"`
							} `json:"provider"`
						} `json:"properties"`
					} `json:"if"`
				} `json:"allOf"`
			} `json:"agentRunActionConfig"`
		} `json:"definitions"`
	}
	require.NoError(t, json.Unmarshal(dagschema.DAGSchemaJSON, &doc))

	var schema []string
	for _, rule := range doc.Definitions.AgentRun.AllOf {
		schema = append(schema, rule.If.Properties.Provider.Enum...)
	}
	var loader []string
	for _, name := range agentRunCLIProviderNames() {
		if !slices.Contains(agentRunAdapterProviders, name) {
			loader = append(loader, name)
		}
	}
	require.Equal(t, loader, schema)
}
