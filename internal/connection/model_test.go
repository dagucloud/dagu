// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/connection"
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
	t.Run("AIAPINetworkDefaults", func(t *testing.T) {
		t.Parallel()
		got, err := connection.PresetEndpoints("aiapi-network", nil)
		require.NoError(t, err)
		assert.Equal(t, endpoints{
			connection.ProtocolOpenAIChat: {BaseURL: "https://api.aiapi.network/v1", Auth: connection.AuthBearer},
		}, got)
		_, err = connection.PresetEndpoints("aiapi-network", endpoints{
			connection.ProtocolOpenAIChat: {BaseURL: "http://api.aiapi.network/v1"},
		})
		require.ErrorIs(t, err, connection.ErrInvalid)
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
			{"CustomWithoutAuth", "custom", endpoints{connection.ProtocolOpenAIChat: {BaseURL: "https://example.com/v1"}}, "auth must be x-api-key, x-goog-api-key, or bearer"},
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
		{name: "SharedKey", modify: func(c *connection.Connection) { c.App = "app-1" }, valid: true},
		{name: "SharedKeyNone", modify: func(c *connection.Connection) {
			c.App, c.Grant = "app-1", connection.GrantNone
			c.Model.Preset = "ollama"
			c.Model.Protocols = map[connection.Protocol]connection.ModelProtocol{
				connection.ProtocolOpenAIChat: {Origin: "http://localhost:11434", Auth: connection.AuthBearer},
			}
		}},
		{name: "Services", modify: func(c *connection.Connection) {
			c.Services = []connection.Service{{Name: "gmail", Access: connection.AccessRead}}
		}},
		{name: "Scopes", modify: func(c *connection.Connection) { c.Scopes = []string{"read"} }},
		{name: "BoundHosts", modify: func(c *connection.Connection) { c.BoundHosts = []string{"api.example.com"} }},
		{name: "Resource", modify: func(c *connection.Connection) { c.Resource = "https://mcp.example.com/mcp" }},
		{name: "TokenExport", modify: func(c *connection.Connection) { c.AllowTokenExport = true }},
		{name: "NoSettings", modify: func(c *connection.Connection) { c.Model = nil }},
		{name: "NoProtocols", modify: func(c *connection.Connection) { c.Model.Protocols = nil }},
		{name: "UnknownPreset", modify: func(c *connection.Connection) { c.Model.Preset = "acme" }},
		{name: "UnknownAuth", modify: func(c *connection.Connection) {
			c.Model.Protocols[connection.ProtocolAnthropicMessages] = connection.ModelProtocol{Origin: "https://api.anthropic.com", Auth: "basic"}
		}},
		{name: "GeminiAPI", modify: func(c *connection.Connection) {
			c.Model.Preset = "google-gemini"
			c.Model.Protocols = map[connection.Protocol]connection.ModelProtocol{
				connection.ProtocolGeminiGenerateContent: {Origin: "https://generativelanguage.googleapis.com", Auth: connection.AuthXGoogAPIKey},
			}
		}, valid: true},
		// Dagu reads no models list in the form of the Gemini API.
		{name: "GeminiModelsURL", modify: func(c *connection.Connection) {
			c.Model.Preset = "custom"
			c.Model.Protocols = map[connection.Protocol]connection.ModelProtocol{
				connection.ProtocolGeminiGenerateContent: {Origin: "https://gemini.example.com", Auth: connection.AuthXGoogAPIKey},
			}
			c.Model.CustomModels = &connection.CustomModels{Protocol: connection.ProtocolGeminiGenerateContent, Origin: "https://gemini.example.com"}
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
				Namespace: "ops",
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

// The CLI consumers of these tests, each with the protocols of its adapter
// in the order of Spec 093 "Choosing the Protocol".
var (
	claudeConsumer = connection.Consumer{Name: "claude", Protocols: []connection.Protocol{
		connection.ProtocolAnthropicMessages,
	}}
	codexConsumer = connection.Consumer{Name: "codex", Protocols: []connection.Protocol{
		connection.ProtocolOpenAIResponses,
	}}
	openCodeConsumer = connection.Consumer{Name: "opencode", Protocols: []connection.Protocol{
		connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIChat,
	}}
	piConsumer = connection.Consumer{Name: "pi", Protocols: []connection.Protocol{
		connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIResponses, connection.ProtocolOpenAIChat,
	}}
)

// Each model consumer takes the first protocol of its order in Spec 093
// "Choosing the Protocol" that the connection serves, for every set of
// protocols a connection can serve; an empty want is protocol_mismatch.
func TestProtocolFor(t *testing.T) {
	t.Parallel()
	const (
		messages  = connection.ProtocolAnthropicMessages
		chat      = connection.ProtocolOpenAIChat
		responses = connection.ProtocolOpenAIResponses
	)
	served := [][]connection.Protocol{
		{messages}, {chat}, {responses},
		{messages, chat}, {messages, responses}, {chat, responses},
		{messages, chat, responses},
	}
	// want holds the protocol chosen for each entry of served, in order.
	tests := []struct {
		consumer connection.Consumer
		want     []connection.Protocol
	}{
		{connection.ChatCompletion, []connection.Protocol{messages, chat, "", messages, messages, chat, messages}},
		{claudeConsumer, []connection.Protocol{messages, "", "", messages, messages, "", messages}},
		{codexConsumer, []connection.Protocol{"", "", responses, "", responses, responses, responses}},
		{openCodeConsumer, []connection.Protocol{messages, chat, "", messages, messages, chat, messages}},
		{piConsumer, []connection.Protocol{messages, chat, responses, messages, messages, responses, messages}},
	}
	for _, tt := range tests {
		t.Run(tt.consumer.Name, func(t *testing.T) {
			t.Parallel()
			for i, protocols := range served {
				conn := &connection.Connection{Name: "m", Provider: connection.ProviderModel, Model: &connection.ModelSettings{
					Protocols: map[connection.Protocol]connection.ModelProtocol{},
				}}
				for _, protocol := range protocols {
					conn.Model.Protocols[protocol] = connection.ModelProtocol{}
				}
				got, err := conn.ProtocolFor(tt.consumer)
				if tt.want[i] == "" {
					assert.ErrorIs(t, err, connection.ErrProtocolMismatch, "%v", protocols)
					continue
				}
				require.NoError(t, err, "%v", protocols)
				assert.Equal(t, tt.want[i], got, "%v", protocols)
			}
		})
	}
}

// The mismatch error is the text of Spec 093 "Errors", listing what the
// connection serves and what the consumer accepts.
func TestProtocolForErrors(t *testing.T) {
	t.Parallel()
	conn := &connection.Connection{Name: "openai-main", Provider: connection.ProviderModel, Model: &connection.ModelSettings{
		Protocols: map[connection.Protocol]connection.ModelProtocol{connection.ProtocolOpenAIResponses: {}},
	}}
	_, err := conn.ProtocolFor(connection.ChatCompletion)
	assert.EqualError(t, err, `chat.completion cannot use connection "openai-main": it serves openai-responses, and chat.completion needs anthropic-messages or openai-chat`)

	_, err = conn.ProtocolFor(connection.Consumer{Name: "http.request"})
	assert.EqualError(t, err, `connection "openai-main": http.request is not a model consumer`)

	google := &connection.Connection{Name: "work", Provider: connection.ProviderGoogle}
	_, err = google.ProtocolFor(claudeConsumer)
	assert.ErrorIs(t, err, connection.ErrNotModelConnection)
}

// A run on a worker cannot use a model connection whose base URL is local
// to the host that dials it: localhost in any spelling, a loopback
// address, or the unspecified address, since each names the Dagu host.
func TestAdmitOnWorker(t *testing.T) {
	t.Parallel()
	tests := []struct {
		origin string
		local  bool
	}{
		{origin: "https://api.anthropic.com"},
		{origin: "http://ollama.internal:11434"},
		{origin: "http://localhost:11434", local: true},
		{origin: "http://LOCALHOST", local: true},
		{origin: "http://127.0.0.1:11434", local: true},
		{origin: "http://127.1.2.3", local: true},
		{origin: "http://[::1]:11434", local: true},
		{origin: "http://localhost.:11434", local: true},
		{origin: "http://models.localhost:11434", local: true},
		{origin: "http://0.0.0.0:11434", local: true},
		{origin: "http://[::]:11434", local: true},
		{origin: "http://[::ffff:127.0.0.1]:11434", local: true},
		// A resolver maps these Unicode spellings to localhost.
		{origin: "http://localhost\u3002:11434", local: true},
		{origin: "http://\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54:11434", local: true},
		// A zone does not change which host an address names.
		{origin: "http://[::%25eth0]:11434", local: true},
		{origin: "http://[::1%25lo]:11434", local: true},
	}
	for _, tt := range tests {
		conn := &connection.Connection{Name: "local", Provider: connection.ProviderModel, Model: &connection.ModelSettings{
			Protocols: map[connection.Protocol]connection.ModelProtocol{
				connection.ProtocolAnthropicMessages: {Origin: "https://api.anthropic.com"},
				connection.ProtocolOpenAIChat:        {Origin: tt.origin},
			},
		}}
		err := conn.AdmitOnWorker()
		if !tt.local {
			assert.NoError(t, err, tt.origin)
			continue
		}
		assert.ErrorContains(t, err, fmt.Sprintf(`connection "local": the base URL of openai-chat, %s, is local to the host that dials it`, tt.origin))
	}
	assert.NoError(t, (&connection.Connection{Name: "work", Provider: connection.ProviderGoogle}).AdmitOnWorker())
}
