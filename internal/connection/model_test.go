// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

func TestValidateKey(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"sk-ant-api03-abc", "key with spaces", "ключ", strings.Repeat("k", 8192)} {
		assert.NoError(t, connection.ValidateKey(key), key)
	}
	for _, key := range []string{"", "line\nbreak", "tab\tkey", "\xff\xfe", strings.Repeat("k", 8193)} {
		assert.ErrorIs(t, connection.ValidateKey(key), connection.ErrInvalid, "%.20q", key)
	}
}

func TestPresetEndpoints(t *testing.T) {
	t.Parallel()
	type endpoints = map[connection.Protocol]connection.ModelEndpoint
	t.Run("PresetDefaults", func(t *testing.T) {
		t.Parallel()
		got, err := connection.PresetEndpoints("openai", nil)
		require.NoError(t, err)
		assert.Equal(t, endpoints{
			connection.ProtocolOpenAIResponses: {BaseURL: "https://api.openai.com/v1", Auth: connection.AuthBearer},
			connection.ProtocolOpenAIChat:      {BaseURL: "https://api.openai.com/v1", Auth: connection.AuthBearer},
		}, got)
	})
	// A person may remove a protocol, and change a base URL or auth form;
	// what an entry leaves empty comes from the preset.
	t.Run("Overrides", func(t *testing.T) {
		t.Parallel()
		got, err := connection.PresetEndpoints("openrouter", endpoints{
			connection.ProtocolAnthropicMessages: {Auth: connection.AuthXAPIKey},
			connection.ProtocolOpenAIChat:        {BaseURL: "https://proxy.example.com/v1"},
		})
		require.NoError(t, err)
		assert.Equal(t, endpoints{
			connection.ProtocolAnthropicMessages: {BaseURL: "https://openrouter.ai/api", Auth: connection.AuthXAPIKey},
			connection.ProtocolOpenAIChat:        {BaseURL: "https://proxy.example.com/v1", Auth: connection.AuthBearer},
		}, got)
	})
	t.Run("Invalid", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name   string
			preset string
			given  endpoints
			want   string
		}{
			{"UnknownPreset", "acme", nil, `unknown model preset "acme"`},
			{"ProtocolNotInPreset", "anthropic", endpoints{connection.ProtocolOpenAIChat: {}}, `preset "anthropic" does not serve protocol "openai-chat"`},
			{"UnknownProtocol", "custom", endpoints{"gemini": {BaseURL: "https://example.com", Auth: connection.AuthBearer}}, `does not serve protocol "gemini"`},
			{"CustomWithoutProtocols", "custom", nil, "a custom connection needs protocols"},
			{"NoDefaultBaseURL", "vllm", nil, `needs a base URL, which preset "vllm" does not give`},
			{"CustomWithoutAuth", "custom", endpoints{connection.ProtocolOpenAIChat: {BaseURL: "https://example.com/v1"}}, "auth must be x-api-key or bearer"},
			{"HTTPOnCloudPreset", "anthropic", endpoints{connection.ProtocolAnthropicMessages: {BaseURL: "http://api.anthropic.com"}}, "the scheme http is valid only for a local model and for custom"},
			{"UserInfo", "anthropic", endpoints{connection.ProtocolAnthropicMessages: {BaseURL: "https://user:pass@api.anthropic.com"}}, "must not have user information"},
			{"Query", "anthropic", endpoints{connection.ProtocolAnthropicMessages: {BaseURL: "https://api.anthropic.com/v1?token=secret-value"}}, "https://api.anthropic.com must not have a query"},
			{"Fragment", "anthropic", endpoints{connection.ProtocolAnthropicMessages: {BaseURL: "https://api.anthropic.com/#secret-value"}}, "must not have a fragment"},
			{"NotAbsolute", "anthropic", endpoints{connection.ProtocolAnthropicMessages: {BaseURL: "/secret-value"}}, "expected an absolute URL"},
			{"PortWithoutHost", "anthropic", endpoints{connection.ProtocolAnthropicMessages: {BaseURL: "https://:443/secret-value"}}, "expected an absolute URL"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				_, err := connection.PresetEndpoints(tt.preset, tt.given)
				require.ErrorIs(t, err, connection.ErrInvalid)
				assert.ErrorContains(t, err, tt.want)
				// An error names a URL's origin only.
				assert.NotContains(t, err.Error(), "secret-value")
				assert.NotContains(t, err.Error(), "pass")
			})
		}
	})
	// A local model and custom take http.
	t.Run("HTTPOnLocal", func(t *testing.T) {
		t.Parallel()
		for preset, protocol := range map[string]connection.Protocol{"ollama": connection.ProtocolOpenAIChat, "custom": connection.ProtocolAnthropicMessages} {
			_, err := connection.PresetEndpoints(preset, endpoints{protocol: {BaseURL: "http://10.0.0.5:8000", Auth: connection.AuthBearer}})
			assert.NoError(t, err, preset)
		}
	})
}

func TestModelConnectionValidate(t *testing.T) {
	t.Parallel()
	tooMany := make([]string, 1001)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("model-%d", i)
	}
	tests := []struct {
		name   string
		modify func(*connection.Connection)
		valid  bool
	}{
		{name: "Valid", modify: func(*connection.Connection) {}, valid: true},
		{name: "AllowedModels", modify: func(c *connection.Connection) {
			c.Model.AllowedModels = []string{"claude-sonnet-4-6", strings.Repeat("m", 256)}
		}, valid: true},
		{name: "NoneOnLocalPreset", modify: func(c *connection.Connection) {
			c.Grant = connection.GrantNone
			c.Model.Preset = "ollama"
			c.Model.Protocols = map[connection.Protocol]connection.ModelProtocol{
				connection.ProtocolOpenAIChat: {Origin: "http://localhost:11434", Auth: connection.AuthBearer},
			}
		}, valid: true},
		{name: "NoneOnCloudPreset", modify: func(c *connection.Connection) { c.Grant = connection.GrantNone }},
		{name: "OAuthGrant", modify: func(c *connection.Connection) { c.Grant = connection.GrantAuthorizationCode }},
		{name: "App", modify: func(c *connection.Connection) { c.App = "app-1" }},
		{name: "Services", modify: func(c *connection.Connection) {
			c.Services = []connection.Service{{Name: "gmail", Access: connection.AccessRead}}
		}},
		{name: "Scopes", modify: func(c *connection.Connection) { c.Scopes = []string{"read"} }},
		{name: "Subject", modify: func(c *connection.Connection) { c.Subject = "user@example.com" }},
		{name: "BoundHosts", modify: func(c *connection.Connection) { c.BoundHosts = []string{"api.example.com"} }},
		{name: "Resource", modify: func(c *connection.Connection) { c.Resource = "https://mcp.example.com/mcp" }},
		{name: "TokenExport", modify: func(c *connection.Connection) { c.AllowTokenExport = true }},
		{name: "NoSettings", modify: func(c *connection.Connection) { c.Model = nil }},
		{name: "NoProtocols", modify: func(c *connection.Connection) { c.Model.Protocols = nil }},
		{name: "UnknownPreset", modify: func(c *connection.Connection) { c.Model.Preset = "acme" }},
		{name: "UnknownAuth", modify: func(c *connection.Connection) {
			c.Model.Protocols[connection.ProtocolAnthropicMessages] = connection.ModelProtocol{Origin: "https://api.anthropic.com", Auth: "basic"}
		}},
		{name: "EmptyModelID", modify: func(c *connection.Connection) { c.Model.AllowedModels = []string{""} }},
		{name: "LongModelID", modify: func(c *connection.Connection) { c.Model.AllowedModels = []string{strings.Repeat("m", 257)} }},
		{name: "ModelIDNotUTF8", modify: func(c *connection.Connection) { c.Model.AllowedModels = []string{"\xff"} }},
		{name: "ModelIDControl", modify: func(c *connection.Connection) { c.Model.AllowedModels = []string{"claude\n"} }},
		{name: "DuplicateModelID", modify: func(c *connection.Connection) { c.Model.AllowedModels = []string{"a", "a"} }},
		{name: "TooManyModelIDs", modify: func(c *connection.Connection) { c.Model.AllowedModels = tooMany }},
		// Another provider has no model settings or model grant.
		{name: "SettingsOnGoogle", modify: func(c *connection.Connection) {
			c.Provider, c.App, c.Grant = connection.ProviderGoogle, "app-1", connection.GrantAuthorizationCode
		}},
		{name: "APIKeyOnGoogle", modify: func(c *connection.Connection) {
			c.Provider, c.App, c.Model = connection.ProviderGoogle, "app-1", nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			conn := &connection.Connection{
				Workspace: "ops",
				Name:      "anthropic-main",
				Provider:  connection.ProviderModel,
				Grant:     connection.GrantAPIKey,
				Model: &connection.ModelSettings{
					Preset: "anthropic",
					Protocols: map[connection.Protocol]connection.ModelProtocol{
						connection.ProtocolAnthropicMessages: {Origin: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
					},
				},
				Holder: connection.HolderLocal,
			}
			tt.modify(conn)
			err := conn.Validate()
			if tt.valid {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, connection.ErrInvalid)
		})
	}
}
