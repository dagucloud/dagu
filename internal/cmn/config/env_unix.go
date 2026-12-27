// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package config

func normalizeEnvKey(key string) string {
	return key
}

// init populates the package-level defaultWhitelist map with common Unix-like environment variable names.
// It marks typical variables (paths, user, shell, temp dir, terminal, editor preferences, locale, timezone,
// shared library path, and XDG config/data/cache locations) as allowed.
// normalizeEnvKey returns the key as-is on Unix (case-sensitive).
func init() {
	// Unix/Linux/macOS environment variables
	for _, key := range []string{
		"PATH",   // Where to find binaries
		"HOME",   // User's home directory
		"USER",   // Current username (equivalent to USERNAME on Windows)
		"SHELL",  // Path to the current shell (e.g., /bin/bash)
		"TMPDIR", // Standard location for temporary files

		"TERM",   // Crucial: Defines terminal capabilities (colors, cursor)
		"EDITOR", // User's preferred text editor (vim, nano)
		"VISUAL", // User's preferred visual editor

		"LANG",     // System language/encoding
		"LC_ALL",   // Force override for all locale settings
		"LC_CTYPE", // Character classification (fixes encoding issues)
		"TZ",       // TimeZone override

		"LD_LIBRARY_PATH", // Path to shared libraries (.so files)

		"XDG_CONFIG_HOME", // User config (usually ~/.config)
		"XDG_DATA_HOME",   // User data (usually ~/.local/share)
		"XDG_CACHE_HOME",  // User cache (usually ~/.cache)
		"XDG_STATE_HOME",  // User state (usually ~/.local/state)

		// The desktop session, so computer steps and the applications they
		// start reach its display and its D-Bus session.
		"DISPLAY",
		"XAUTHORITY",
		"XDG_RUNTIME_DIR",
		"DBUS_SESSION_BUS_ADDRESS",

		// ssh-agent socket, so ssh and git in a step use the agent's keys
		"SSH_AUTH_SOCK",

		// Docker daemon connection (used by Docker SDK's client.FromEnv)
		"DOCKER_HOST",        // Docker daemon address
		"DOCKER_TLS_VERIFY",  // Enable TLS verification
		"DOCKER_CERT_PATH",   // Path to TLS certificates
		"DOCKER_API_VERSION", // Pin Docker API version

		// Proxy for outbound traffic. Programs differ in the case they read;
		// curl reads only the lowercase http_proxy.
		"HTTP_PROXY",
		"HTTPS_PROXY",
		"ALL_PROXY",
		"NO_PROXY",
		"http_proxy",
		"https_proxy",
		"all_proxy",
		"no_proxy",
	} {
		defaultWhitelist[key] = true
	}
}
