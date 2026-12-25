// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import "strings"

type commandScope string

const (
	commandScopeContextAware commandScope = "context-aware"
	commandScopeLocalOnly    commandScope = "local-only"
	commandScopeStatic       commandScope = "static"
)

func scopeForCommand(name string) commandScope {
	// Their subcommands all call the server's REST API.
	if family, _, _ := strings.Cut(name, " "); family == "connection" || family == identityCommandName {
		return commandScopeContextAware
	}
	switch name {
	case "start", "enqueue", "status", "history", "stop", "retry", "restart", "dequeue", "hold", "release",
		"nodes list", "nodes show", "nodes add", "nodes remove", "nodes forget", "nodes test", "nodes import", "nodes export":
		return commandScopeContextAware
	case "version", "schema", "xlsx":
		return commandScopeStatic
	case "context":
		return commandScopeStatic
	default:
		return commandScopeLocalOnly
	}
}
