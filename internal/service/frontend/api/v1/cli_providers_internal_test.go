// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v3/api/v1"
)

// GET /cli-providers describes each built-in CLI from its definition: a
// driven CLI with a model adapter, the effort levels of each protocol, a
// text agent on its own sign-in, and built-in tools that turn on only
// together.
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
	assert.True(t, claude.AgentRunSignIn)
	require.Contains(t, providers, "gemini")
	assert.False(t, providers["gemini"].AgentRunSignIn)
	require.Len(t, claude.Protocols, 1)
	assert.Equal(t, apigen.ModelProtocolNameAnthropicMessages, claude.Protocols[0].Protocol)
	assert.Contains(t, claude.Protocols[0].Efforts, apigen.EffortLevelMax)
	assert.Contains(t, claude.AgentRunKeys, "mcp_servers")
	assert.Contains(t, claude.BuiltinTools, apigen.CliBuiltinTool{Name: apigen.BuiltinToolNameShell, Together: []apigen.BuiltinToolName{}})

	// amp takes no API key, so it runs on its own sign-in, and it gets
	// skills in its working directory and args on its command line.
	assert.Equal(t, apigen.CliProvider{
		Name: "amp", Binary: "amp", AgentRun: apigen.CliAgentRunText,
		Protocols: []apigen.CliProtocol{}, AgentRunKeys: []string{"skills", "args"}, BuiltinTools: []apigen.CliBuiltinTool{},
	}, providers["amp"])

	// kilo takes no level above high on the Gemini API, and every level on
	// its other protocols.
	kilo := map[apigen.ModelProtocolName][]apigen.EffortLevel{}
	for _, protocol := range providers["kilo"].Protocols {
		kilo[protocol.Protocol] = protocol.Efforts
	}
	assert.Contains(t, kilo[apigen.ModelProtocolNameGeminiGenerateContent], apigen.EffortLevelHigh)
	assert.NotContains(t, kilo[apigen.ModelProtocolNameGeminiGenerateContent], apigen.EffortLevelXhigh)
	assert.Contains(t, kilo[apigen.ModelProtocolNameOpenaiChat], apigen.EffortLevelMax)

	// opencode writes and edits files with one tool.
	assert.Contains(t, providers["opencode"].BuiltinTools,
		apigen.CliBuiltinTool{Name: apigen.BuiltinToolNameWrite, Together: []apigen.BuiltinToolName{apigen.BuiltinToolNameEdit}})
}
