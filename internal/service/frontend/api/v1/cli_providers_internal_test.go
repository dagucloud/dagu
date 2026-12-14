// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
)

// GET /cli-providers describes each built-in CLI from its definition: a
// driven CLI with a model adapter, a text agent on its own sign-in, and
// built-in tools that turn on only together.
func TestListCliProviders(t *testing.T) {
	t.Parallel()

	resp, err := (&API{}).ListCliProviders(t.Context(), apigen.ListCliProvidersRequestObject{})
	require.NoError(t, err)
	providers := map[string]apigen.CliProvider{}
	for _, provider := range resp.(apigen.ListCliProviders200JSONResponse).Providers {
		providers[provider.Name] = provider
	}

	claude := providers["claude"]
	assert.Equal(t, apigen.CliAgentRunDriven, claude.AgentRun)
	assert.Equal(t, []apigen.ModelProtocolName{apigen.ModelProtocolNameAnthropicMessages}, claude.Protocols)
	assert.Contains(t, claude.Efforts, apigen.EffortLevelMax)
	assert.Contains(t, claude.AgentRunKeys, "mcp_servers")
	assert.Contains(t, claude.BuiltinTools, apigen.CliBuiltinTool{Name: apigen.BuiltinToolNameShell, Together: []apigen.BuiltinToolName{}})

	// amp takes no API key, so it runs on its own sign-in.
	assert.Equal(t, apigen.CliProvider{
		Name: "amp", Binary: "amp", AgentRun: apigen.CliAgentRunText,
		Protocols: []apigen.ModelProtocolName{}, Efforts: []apigen.EffortLevel{},
		AgentRunKeys: []string{}, BuiltinTools: []apigen.CliBuiltinTool{},
	}, providers["amp"])

	// opencode writes and edits files with one tool.
	assert.Contains(t, providers["opencode"].BuiltinTools,
		apigen.CliBuiltinTool{Name: apigen.BuiltinToolNameWrite, Together: []apigen.BuiltinToolName{apigen.BuiltinToolNameEdit}})
}
