// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config_test

import (
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/require"
)

func TestLoadBaseEnv(t *testing.T) {
	windowsExpected := runtime.GOOS == "windows"
	unixExpected := runtime.GOOS != "windows"

	testCases := []struct {
		name     string
		expected bool
	}{
		{"TEST_VAR_BASE_ENV", false},
		{"DAGU_TEST_BASE_ENV", true},

		// XDG base-dir variables should pass through on Unix/macOS only.
		{"XDG_CONFIG_HOME", unixExpected},
		{"XDG_DATA_HOME", unixExpected},
		{"XDG_CACHE_HOME", unixExpected},
		{"XDG_STATE_HOME", unixExpected},

		// Windows-specific user profile and install roots should only pass
		// through on Windows builds.
		{"APPDATA", windowsExpected},
		{"LOCALAPPDATA", windowsExpected},
		{"USERNAME", windowsExpected},
		{"USERDOMAIN", windowsExpected},
		{"PROGRAMFILES", windowsExpected},
		{"PROGRAMFILES(X86)", windowsExpected},
		{"PROGRAMDATA", windowsExpected},

		// Docker daemon connection vars must pass through.
		{"DOCKER_HOST", true},
		{"DOCKER_TLS_VERIFY", true},
		{"DOCKER_CERT_PATH", true},
		{"DOCKER_API_VERSION", true},

		// The ssh-agent socket passes through on every platform, so ssh and
		// git in a step use the agent's keys.
		{"SSH_AUTH_SOCK", true},

		// Proxy settings pass through on every platform.
		{"HTTP_PROXY", true},
		{"HTTPS_PROXY", true},
		{"ALL_PROXY", true},
		{"NO_PROXY", true},

		// The desktop session that computer steps operate.
		{"DISPLAY", unixExpected},
		{"XAUTHORITY", unixExpected},
		{"XDG_RUNTIME_DIR", unixExpected},
		{"DBUS_SESSION_BUS_ADDRESS", unixExpected},

		// Docker credentials must NOT leak through the global env.
		{"DOCKER_AUTH_CONFIG", false},

		// Kubernetes in-cluster discovery vars must pass through so kubectl and
		// client-go based tools do not fall back to localhost:8080.
		{"KUBERNETES_SERVICE_HOST", true},
		{"KUBERNETES_SERVICE_PORT", true},
		{"KUBERNETES_SERVICE_PORT_HTTPS", true},
	}

	for _, tc := range testCases {
		t.Setenv(tc.name, "value")
	}

	baseEnv := config.LoadBaseEnv()
	envSlice := baseEnv.AsSlice()
	envMap := parseEnvSlice(envSlice)

	for _, tc := range testCases {
		_, found := envMap[tc.name]
		require.Equal(t, tc.expected, found, "expected %s: %v", tc.name, tc.expected)
	}
}

// Many programs read the lowercase names, and curl reads only http_proxy.
func TestLoadBaseEnvLowercaseProxy(t *testing.T) {
	names := []string{"http_proxy", "https_proxy", "all_proxy", "no_proxy"}
	for _, name := range names {
		t.Setenv(name, "value-of-"+name)
	}

	env := config.LoadBaseEnv().AsSlice()
	for _, name := range names {
		require.True(t, slices.ContainsFunc(env, func(entry string) bool {
			key, value, _ := strings.Cut(entry, "=")
			return strings.EqualFold(key, name) && value == "value-of-"+name
		}), name)
	}
}

func TestBaseEnv_AsSlice(t *testing.T) {
	t.Parallel()

	baseEnv := config.NewBaseEnv([]string{"A=1", "B=2"})
	require.Equal(t, []string{"A=1", "B=2"}, baseEnv.AsSlice())
}

func TestLoadBaseEnvWithExtras_ExactNamesAndPrefixes(t *testing.T) {
	t.Setenv("EXTRA_ALLOWED_NAME", "name-value")
	t.Setenv("EXTRA_ALLOWED_PREFIX_ONE", "prefix-value")
	t.Setenv("EXTRA_BLOCKED", "blocked-value")

	baseEnv := config.LoadBaseEnvWithExtras(
		[]string{" EXTRA_ALLOWED_NAME ", "EXTRA_ALLOWED_NAME", ""},
		[]string{" EXTRA_ALLOWED_PREFIX_", "EXTRA_ALLOWED_PREFIX_", ""},
	)
	envMap := parseEnvSlice(baseEnv.AsSlice())

	require.Equal(t, "name-value", envMap["EXTRA_ALLOWED_NAME"])
	require.Equal(t, "prefix-value", envMap["EXTRA_ALLOWED_PREFIX_ONE"])
	_, found := envMap["EXTRA_BLOCKED"]
	require.False(t, found)
}

// The fixed allowlist and prefixes pass a variable by default. Any other
// name needs env_passthrough.
func TestForwardedByDefault(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]bool{
		"PATH":                    true,
		"DAGU_HOME":               true,
		"LC_TIME":                 true,
		"KUBERNETES_SERVICE_HOST": true,
		"AWS_SECRET_ACCESS_KEY":   false,
		"HOST_TOKEN":              false,
	} {
		require.Equal(t, want, config.ForwardedByDefault(name), name)
	}
}

func TestLoadBaseEnvWithExtras_NeverIncludesInternalTransport(t *testing.T) {
	t.Setenv("_DAGU_INTERNAL_OPENCODE_PASSWORD", "secret")
	baseEnv := config.LoadBaseEnvWithExtras(
		[]string{"_DAGU_INTERNAL_OPENCODE_PASSWORD"},
		[]string{"_DAGU_INTERNAL_"},
	)
	_, found := parseEnvSlice(baseEnv.AsSlice())["_DAGU_INTERNAL_OPENCODE_PASSWORD"]
	require.False(t, found)
}

func TestLoadBaseEnvWithExtras_PrefixMatchingHonorsPlatformCaseRules(t *testing.T) {
	t.Setenv("CASE_MATCH_ENV", "matched")

	baseEnv := config.LoadBaseEnvWithExtras(nil, []string{"case_"})
	envMap := parseEnvSlice(baseEnv.AsSlice())

	_, found := envMap["CASE_MATCH_ENV"]
	if runtime.GOOS == "windows" {
		require.True(t, found)
	} else {
		require.False(t, found)
	}
}

// Dagu's child processes load their settings from the environment, so the
// base environment keeps Dagu's credentials; the environment a workflow's
// processes start from leaves them out and keeps Dagu's other settings.
func TestBaseEnvWithoutCredentials(t *testing.T) {
	credentials := []string{
		"DAGU_AUTH_BASIC_PASSWORD",
		"DAGU_AUTH_OIDC_CLIENT_SECRET",
		"DAGU_AUTH_TOKEN_SECRET",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD",
		"DAGU_SECRETS_VAULT_TOKEN",
		"DAGU_TUNNEL_TAILSCALE_AUTH_KEY",
		"DAGU_LICENSE",
		"DAGU_LICENSE_KEY",
		"DAGU_GITSYNC_AUTH_TOKEN",
		"DAGU_GITSYNC_AUTH_SSH_PASSPHRASE",
		"DAGU_ENCRYPTION_KEY",
		"DAGU_XLSX_PASSWORD",
		"DAGU_MCP_API_KEY",
		"DAGU_PEER_TOKEN",
		"DAGU_PEER.TOKEN",
		"DAGU_WORKER_INVITE",
		"DAGU_WORKER.INVITE",
	}
	for _, name := range credentials {
		t.Setenv(name, "credential")
	}
	t.Setenv("DAGU_HOME", "/srv/dagu")

	baseEnv := config.LoadBaseEnv()
	inherited := parseEnvSlice(baseEnv.AsSlice())
	forSteps := parseEnvSlice(baseEnv.WithoutCredentials())
	for _, name := range credentials {
		require.Contains(t, inherited, name, "Dagu's child processes need %s", name)
		require.NotContains(t, forSteps, name, "a workflow must not see %s", name)
		require.True(t, config.IsCredentialEnv(name), name)
	}
	require.Equal(t, "/srv/dagu", forSteps["DAGU_HOME"])
	require.False(t, config.IsCredentialEnv("DAGU_HOME"))
}

// A worker removes its invite, in both spellings, from its environment and
// its base environment, so no process it starts inherits the invite.
func TestClearWorkerInviteEnv(t *testing.T) {
	for _, name := range []string{"DAGU_WORKER_INVITE", "DAGU_WORKER.INVITE"} {
		t.Setenv(name, "dagu1.pin.secret")
	}
	t.Setenv("DAGU_HOME", "/srv/dagu")
	cfg := &config.Config{}
	cfg.Core.BaseEnv = config.LoadBaseEnv()

	config.ClearWorkerInviteEnv(cfg)
	inherited := parseEnvSlice(cfg.Core.BaseEnv.AsSlice())
	for _, name := range []string{"DAGU_WORKER_INVITE", "DAGU_WORKER.INVITE"} {
		_, set := os.LookupEnv(name)
		require.False(t, set, name)
		require.NotContains(t, inherited, name)
	}
	require.Equal(t, "/srv/dagu", inherited["DAGU_HOME"])
}

func TestIsCredentialEnvHonorsPlatformCaseRules(t *testing.T) {
	t.Parallel()

	require.Equal(t, runtime.GOOS == "windows", config.IsCredentialEnv("dagu_auth_basic_password"))
}

func parseEnvSlice(envSlice []string) map[string]string {
	envMap := make(map[string]string)
	for _, kv := range envSlice {
		key, value, found := strings.Cut(kv, "=")
		if found {
			if runtime.GOOS == "windows" {
				key = strings.ToUpper(key)
			}
			envMap[key] = value
		}
	}
	return envMap
}
