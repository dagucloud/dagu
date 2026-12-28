// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
	"strings"
	"sync"
)

// directCredentialEnv names, without the app prefix, the credentials Dagu
// reads from the environment outside envBindings.
var directCredentialEnv = []string{
	"ENCRYPTION_KEY", // the key of the built-in secret store
	"LICENSE",        // an inline license token
	"XLSX_PASSWORD",  // a protected workbook's password, for dagu xlsx
	mcpClientKey,
}

// mcpClientKey names, without the app prefix, the API key that an MCP client, such
// as dagu mcp, sends to a server. The server itself does not read it.
const mcpClientKey = "MCP_API_KEY"

// credentialEnv is the set of normalized environment variable names that
// carry Dagu's own credentials.
var credentialEnv = sync.OnceValue(func() map[string]bool {
	prefix := strings.ToUpper(AppSlug) + "_"
	names := make(map[string]bool, len(directCredentialEnv))
	for _, name := range directCredentialEnv {
		names[normalizeEnvKey(prefix+name)] = true
	}
	for _, binding := range envBindings {
		if !binding.secret {
			continue
		}
		// Load reads a setting from each of these, such as DAGU_PEER_TOKEN
		// and DAGU_PEER.TOKEN.
		for _, name := range envNames(binding.key) {
			names[normalizeEnvKey(name)] = true
		}
	}
	return names
})

// IsCredentialEnv reports whether key names an environment variable that
// carries one of Dagu's own credentials, such as the server's password or the
// secret store's key. Dagu's child processes inherit these to load their
// settings; the processes a workflow runs never see them.
func IsCredentialEnv(key string) bool {
	return credentialEnv()[normalizeEnvKey(key)]
}

// ClearWorkerInviteEnv removes worker.invite, in each spelling Load reads,
// from this process's environment and from cfg's base environment, once Load
// has read it. Only a worker reads the invite, and its runs execute in its
// own process, so no process it starts needs it.
func ClearWorkerInviteEnv(cfg *Config) {
	names := envNames("worker.invite")
	for _, name := range names {
		_ = os.Unsetenv(name)
	}
	kept := make([]string, 0, len(cfg.Core.BaseEnv.variables))
	for _, entry := range cfg.Core.BaseEnv.variables {
		key, _, _ := strings.Cut(entry, "=")
		if !containsEnvName(names, key) {
			kept = append(kept, entry)
		}
	}
	cfg.Core.BaseEnv = NewBaseEnv(kept)
}

func containsEnvName(names []string, key string) bool {
	for _, name := range names {
		if normalizeEnvKey(name) == normalizeEnvKey(key) {
			return true
		}
	}
	return false
}

// WithoutCredentials returns the filtered environment without Dagu's own
// credentials: the environment a workflow's processes start from.
func (b BaseEnv) WithoutCredentials() []string {
	env := make([]string, 0, len(b.variables))
	for _, entry := range b.variables {
		if key, _, found := strings.Cut(entry, "="); found && IsCredentialEnv(key) {
			continue
		}
		env = append(env, entry)
	}
	return env
}
