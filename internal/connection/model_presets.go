// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"net/url"
	"slices"
	"strings"
)

// presetCustom is the preset with no default value. It serves any
// provider.
const presetCustom = "custom"

// modelPreset is one row of the preset table of Spec 093. A preset sets the
// defaults of a new model connection. A preset with several protocols has a
// row for each.
type modelPreset struct {
	// name is the identifier of the preset, such as "openrouter".
	name     string
	protocol Protocol
	// baseURL is the default base URL. It is empty when the person must give
	// one.
	baseURL string
	// auth is the default authentication form.
	auth Auth
	// local tells that the preset is a local model. It accepts the scheme
	// http and a connection with no key.
	local bool
	// modelsPath is the path of the models URL below the base URL, or
	// empty when the row has no models URL. A preset has at most one row
	// with one.
	modelsPath string
}

// modelPresets is the table of Spec 093. The values come from the
// documentation of each provider. The spec lists the values that are still
// to verify.
var modelPresets = []modelPreset{
	{"anthropic", ProtocolAnthropicMessages, "https://api.anthropic.com", AuthXAPIKey, false, "/v1/models"},
	{"openai", ProtocolOpenAIResponses, "https://api.openai.com/v1", AuthBearer, false, "/models"},
	{"openai", ProtocolOpenAIChat, "https://api.openai.com/v1", AuthBearer, false, ""},
	{"google-gemini", ProtocolGeminiGenerateContent, "https://generativelanguage.googleapis.com", AuthXGoogAPIKey, false, ""},
	{"google-gemini", ProtocolOpenAIChat, "https://generativelanguage.googleapis.com/v1beta/openai", AuthBearer, false, "/models"},
	{"mistral", ProtocolOpenAIChat, "https://api.mistral.ai/v1", AuthBearer, false, "/models"},
	// The models URL of deepseek is still to verify, so it has none yet.
	{"deepseek", ProtocolOpenAIChat, "https://api.deepseek.com", AuthBearer, false, ""},
	{"deepseek", ProtocolAnthropicMessages, "https://api.deepseek.com/anthropic", AuthXAPIKey, false, ""},
	{"xai", ProtocolOpenAIChat, "https://api.x.ai/v1", AuthBearer, false, "/models"},
	{"xai", ProtocolOpenAIResponses, "https://api.x.ai/v1", AuthBearer, false, ""},
	{"groq", ProtocolOpenAIChat, "https://api.groq.com/openai/v1", AuthBearer, false, "/models"},
	{"openrouter", ProtocolOpenAIChat, "https://openrouter.ai/api/v1", AuthBearer, false, "/models"},
	{"openrouter", ProtocolAnthropicMessages, "https://openrouter.ai/api", AuthBearer, false, ""},
	{"openrouter", ProtocolOpenAIResponses, "https://openrouter.ai/api/v1", AuthBearer, false, ""},
	{"zai", ProtocolOpenAIChat, "https://api.z.ai/api/paas/v4", AuthBearer, false, ""},
	{"zai", ProtocolAnthropicMessages, "https://api.z.ai/api/anthropic", AuthBearer, false, ""},
	{"together", ProtocolOpenAIChat, "https://api.together.ai/v1", AuthBearer, false, "/models"},
	{"aiapi-network", ProtocolOpenAIChat, "https://api.aiapi.network/v1", AuthBearer, false, "/models"},
	{"ollama", ProtocolOpenAIChat, "http://localhost:11434/v1", AuthBearer, true, "/models"},
	{"ollama", ProtocolAnthropicMessages, "http://localhost:11434", AuthBearer, true, ""},
	{"ollama", ProtocolOpenAIResponses, "http://localhost:11434/v1", AuthBearer, true, ""},
	{"vllm", ProtocolOpenAIChat, "", AuthBearer, true, "/models"},
	{"vllm", ProtocolAnthropicMessages, "", AuthXAPIKey, true, ""},
	{"litellm", ProtocolOpenAIChat, "", AuthBearer, true, "/models"},
	{"litellm", ProtocolAnthropicMessages, "", AuthXAPIKey, true, ""},
}

// ModelPreset is a preset of Spec 093 "Presets" as people are offered it.
type ModelPreset struct {
	// Name is the preset ID, or custom.
	Name string
	// Local tells that the preset is a local model. It accepts the scheme
	// http and a connection with no key.
	Local bool
	// Protocols are the protocols that the preset serves, in the order of
	// the table.
	Protocols []ModelPresetProtocol
}

// ModelPresetProtocol is the defaults of one protocol of a preset.
type ModelPresetProtocol struct {
	Protocol Protocol
	// BaseURL is the default base URL, or empty when the person gives one.
	BaseURL string
	// Auth is the default authentication form, or empty when the person
	// sets one.
	Auth Auth
	// HasModelsURL tells that a read of the preset's models uses this
	// protocol's base URL and auth.
	HasModelsURL bool
}

// ModelPresets returns the presets in the order of the table, then custom,
// which serves every protocol and has no defaults.
func ModelPresets() []ModelPreset {
	var presets []ModelPreset
	for _, row := range modelPresets {
		// The rows of one preset are adjacent in the table.
		if len(presets) == 0 || presets[len(presets)-1].Name != row.name {
			presets = append(presets, ModelPreset{Name: row.name, Local: row.local})
		}
		last := &presets[len(presets)-1]
		last.Protocols = append(last.Protocols, ModelPresetProtocol{
			Protocol: row.protocol, BaseURL: row.baseURL, Auth: row.auth, HasModelsURL: row.modelsPath != "",
		})
	}
	custom := ModelPreset{Name: presetCustom}
	for _, protocol := range protocols {
		custom.Protocols = append(custom.Protocols, ModelPresetProtocol{Protocol: protocol})
	}
	return append(presets, custom)
}

// IsPresetPath reports whether path, the part of a base URL past its origin,
// is the path of a default base URL of some preset. Such a path is public, so
// it holds no secret, whichever preset a connection uses. A trailing slash
// does not count.
func IsPresetPath(path string) bool {
	path = strings.TrimSuffix(path, "/")
	for _, p := range modelPresets {
		u, err := url.Parse(p.baseURL)
		if p.baseURL != "" && err == nil && strings.TrimSuffix(u.Path, "/") == path {
			return true
		}
	}
	return false
}

// IsPresetPathSegment reports whether segment is a segment of the path of
// a default base URL of some preset, which is public.
func IsPresetPathSegment(segment string) bool {
	for _, p := range modelPresets {
		u, err := url.Parse(p.baseURL)
		if p.baseURL != "" && err == nil && slices.Contains(strings.Split(strings.Trim(u.Path, "/"), "/"), segment) {
			return true
		}
	}
	return false
}

// lookupModelPreset returns the row of a preset for a protocol. The preset
// custom has a row for each protocol. It has no default value, and it
// accepts the scheme http. lookupModelPreset returns false when the preset
// has no row for the protocol.
func lookupModelPreset(name string, protocol Protocol) (modelPreset, bool) {
	if !slices.Contains(protocols, protocol) {
		return modelPreset{}, false
	}
	if name == presetCustom {
		return modelPreset{name: presetCustom, protocol: protocol}, true
	}
	for _, p := range modelPresets {
		if p.name == name && p.protocol == protocol {
			return p, true
		}
	}
	return modelPreset{}, false
}

// ModelsProtocol returns the protocol whose base URL and auth form a read of
// s's models uses. It returns false when s has no models URL: its preset
// lists none, s no longer serves the protocol that the preset lists it
// under (Spec 093 "Presets"), or s is custom and sets none.
func (s *ModelSettings) ModelsProtocol() (Protocol, bool) {
	if s.Preset == presetCustom {
		if s.CustomModels == nil {
			return "", false
		}
		_, ok := s.Protocols[s.CustomModels.Protocol]
		return s.CustomModels.Protocol, ok
	}
	for _, p := range modelPresets {
		if p.name == s.Preset && p.modelsPath != "" {
			_, ok := s.Protocols[p.protocol]
			return p.protocol, ok
		}
	}
	return "", false
}

// ModelsURL returns the models URL that a read of a connection on preset
// with cred uses with protocol: for custom, the URL that cred saves for
// protocol, or else the preset's models URL under cred's base URL of
// protocol, which shares that base URL's origin. It returns "" when there
// is none.
func ModelsURL(preset string, protocol Protocol, cred ModelCredential) string {
	if preset == presetCustom {
		if cred.ModelsURL.Protocol != protocol {
			return ""
		}
		return cred.ModelsURL.URL
	}
	p, ok := lookupModelPreset(preset, protocol)
	if !ok || p.modelsPath == "" {
		return ""
	}
	return strings.TrimSuffix(cred.Endpoints[protocol].BaseURL, "/") + p.modelsPath
}

// modelPresetKnown tells if the table has a preset of this name, or if it is
// custom.
func modelPresetKnown(name string) bool {
	if name == presetCustom {
		return true
	}
	for _, p := range modelPresets {
		if p.name == name {
			return true
		}
	}
	return false
}

// allowsNoKey tells if a connection of the preset may have no key.
func (p modelPreset) allowsNoKey() bool { return p.local }

// allowsHTTP tells if the base URL of the preset may use the scheme http.
func (p modelPreset) allowsHTTP() bool { return p.local || p.name == presetCustom }
