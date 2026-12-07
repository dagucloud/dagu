// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"slices"
	"strings"
)

// relayEnvironment returns the environment of the CLI for an attempt with a
// relay: the base URL of the relay, the relay secret as the placeholder key, and
// NO_PROXY with 127.0.0.1 and localhost added, so that a proxy of the deployment
// never gets a request for the relay. It drops each variable of the environment
// that can give the CLI another route or another credential: the names that
// start with ANTHROPIC_ or CLAUDE_CODE_USE_, and CLAUDE_CODE_OAUTH_TOKEN. The
// step gets no model route of the egress proxy.
func relayEnvironment(env []string, baseURL, secret string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "CLAUDE_CODE_USE_") || key == "CLAUDE_CODE_OAUTH_TOKEN" {
			continue
		}
		out = append(out, entry)
	}
	out = loopbackNoProxy(out)
	return append(out,
		"ANTHROPIC_BASE_URL="+baseURL,
		"ANTHROPIC_API_KEY="+secret,
	)
}

// loopbackNoProxy adds 127.0.0.1 and localhost to NO_PROXY and no_proxy, so that a
// proxy of the deployment never gets a request for the relay. A step that names
// MCP servers only needs this and no model variable.
func loopbackNoProxy(env []string) []string {
	var noProxy []string
	out := make([]string, 0, len(env)+2)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if key != "NO_PROXY" && key != "no_proxy" {
			out = append(out, entry)
			continue
		}
		for item := range strings.SplitSeq(value, ",") {
			if item = strings.TrimSpace(item); item != "" {
				noProxy = append(noProxy, item)
			}
		}
	}
	for _, local := range []string{"127.0.0.1", "localhost"} {
		if !slices.Contains(noProxy, local) {
			noProxy = append(noProxy, local)
		}
	}
	list := strings.Join(noProxy, ",")
	return append(out, "NO_PROXY="+list, "no_proxy="+list)
}
