// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
)

// DefaultShell runs a remote script when neither the connection nor the step
// names a shell. It is POSIX, so every Unix host has it.
const DefaultShell = "/bin/sh"

// ShellCommand returns the command that starts shell with args on the
// server, which then reads its script from stdin. The server parses the
// command with its own shell, so each word is quoted to keep the argument
// boundaries that SplitCommand produced.
func ShellCommand(shell string, args []string) string {
	command := cmdutil.ShellQuote(shell)
	if len(args) == 0 {
		return command
	}
	return command + " " + cmdutil.ShellQuoteArgs(args)
}

// Script wraps body in a function, so the shell reads the whole script before
// it runs any of it, however slowly stdin arrives.
func Script(body string) string {
	return fmt.Sprintf("__dagu_exec(){\n%s}\n__dagu_exec\n", body)
}
