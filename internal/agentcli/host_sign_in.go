// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

// HostSignIn runs the CLI of an agent.run attempt without a model connection
// on the sign-in that the CLI has on the host (Spec 093 "The own sign-in with
// agent.run"). As on a connection, the attempt has an empty config directory
// of its own, so it loads nothing else of the user's setup. The CLI itself
// reads and renews the sign-in: Dagu only tells it where the sign-in is.
type HostSignIn struct {
	// Command is the command that signs the CLI in, for an error.
	Command string
	// NeedsModel reports that an attempt has to name its model, since the
	// driver turns tools on and off in a description of that model.
	NeedsModel bool
	// Environ returns env, the variables of the step, with the sign-in that
	// the CLI has with env as its only credential, and configDir, the private
	// folder of the attempt, as its config directory. Its error tells why the
	// CLI cannot use the sign-in, and what to do.
	Environ func(env []string, configDir string) ([]string, error)
}
