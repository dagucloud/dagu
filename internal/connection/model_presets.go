// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"net/url"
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
}

// modelPresets is the table of Spec 093. The values come from the
// documentation of each provider. The spec lists the values that are still
// to verify.
var modelPresets = []modelPreset{
	{"anthropic", ProtocolAnthropicMessages, "https://api.anthropic.com", AuthXAPIKey, false},
	{"openai", ProtocolOpenAIResponses, "https://api.openai.com/v1", AuthBearer, false},
	{"openai", ProtocolOpenAIChat, "https://api.openai.com/v1", AuthBearer, false},
	{"google-gemini", ProtocolOpenAIChat, "https://generativelanguage.googleapis.com/v1beta/openai", AuthBearer, false},
	{"mistral", ProtocolOpenAIChat, "https://api.mistral.ai/v1", AuthBearer, false},
	{"deepseek", ProtocolOpenAIChat, "https://api.deepseek.com", AuthBearer, false},
	{"deepseek", ProtocolAnthropicMessages, "https://api.deepseek.com/anthropic", AuthXAPIKey, false},
	{"xai", ProtocolOpenAIChat, "https://api.x.ai/v1", AuthBearer, false},
	{"xai", ProtocolOpenAIResponses, "https://api.x.ai/v1", AuthBearer, false},
	{"groq", ProtocolOpenAIChat, "https://api.groq.com/openai/v1", AuthBearer, false},
	{"openrouter", ProtocolOpenAIChat, "https://openrouter.ai/api/v1", AuthBearer, false},
	{"openrouter", ProtocolAnthropicMessages, "https://openrouter.ai/api", AuthBearer, false},
	{"openrouter", ProtocolOpenAIResponses, "https://openrouter.ai/api/v1", AuthBearer, false},
	{"zai", ProtocolOpenAIChat, "https://api.z.ai/api/paas/v4", AuthBearer, false},
	{"zai", ProtocolAnthropicMessages, "https://api.z.ai/api/anthropic", AuthBearer, false},
	{"together", ProtocolOpenAIChat, "https://api.together.ai/v1", AuthBearer, false},
	{"ollama", ProtocolOpenAIChat, "http://localhost:11434/v1", AuthBearer, true},
	{"ollama", ProtocolAnthropicMessages, "http://localhost:11434", AuthBearer, true},
	{"ollama", ProtocolOpenAIResponses, "http://localhost:11434/v1", AuthBearer, true},
	{"vllm", ProtocolOpenAIChat, "", AuthBearer, true},
	{"vllm", ProtocolAnthropicMessages, "", AuthXAPIKey, true},
	{"litellm", ProtocolOpenAIChat, "", AuthBearer, true},
	{"litellm", ProtocolAnthropicMessages, "", AuthXAPIKey, true},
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

// lookupModelPreset returns the row of a preset for a protocol. The preset
// custom has a row for each protocol. It has no default value, and it
// accepts the scheme http. lookupModelPreset returns false when the preset
// has no row for the protocol.
func lookupModelPreset(name string, protocol Protocol) (modelPreset, bool) {
	switch protocol {
	case ProtocolAnthropicMessages, ProtocolOpenAIChat, ProtocolOpenAIResponses:
	default:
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
