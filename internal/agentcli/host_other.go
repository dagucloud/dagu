// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package agentcli

// hostPolicy returns "": only Windows has a registry of policies.
func hostPolicy(string, string) (string, error) {
	return "", nil
}
