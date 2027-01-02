// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import "fmt"

// HostSignIn runs the CLI of an agent.run attempt without a model connection
// on the sign-in that the CLI has on the host (Spec 093 "The own sign-in with
// agent.run"). As on a connection, the attempt has an empty config directory
// of its own, so it loads nothing else of the user's setup. The CLI itself
// reads and renews the sign-in: Dagu only tells it where the sign-in is.
type HostSignIn struct {
	// Command is the command that signs the CLI in, for an error.
	Command string
	// needsModel reports that an attempt has to name its model, since the
	// driver turns tools on and off in a description of that model.
	needsModel bool
	// folderEnv names the variables that can name the folder of the sign-in.
	// The first of them that is set does, and an empty one names the default,
	// in the home directory.
	folderEnv []string
	// Environ returns env, the variables of the step, with the sign-in that
	// the CLI has with env in workDir, the working directory of the step, as
	// its only credential, and configDir, the private folder of the attempt,
	// as its config directory. Its error tells why the CLI cannot use the
	// sign-in, and wraps fs.ErrNotExist when there is none.
	Environ func(env []string, workDir, configDir string) ([]string, error)
}

// Folder returns the variable of env that tells where the sign-in is, and its
// value: the folder of the sign-in, or the home directory when the sign-in is
// where the CLI keeps it by default.
func (s *HostSignIn) Folder(env []string) (name, folder string) {
	if name, folder = firstEnv(env, s.folderEnv...); folder != "" {
		return name, folder
	}
	return homeEnv(), envValue(env, homeEnv())
}

// ModelError returns the error of an attempt of provider, the CLI of s, with
// model, or nil when the attempt can run with it.
func (s *HostSignIn) ModelError(provider, model string) error {
	if s.needsModel && model == "" {
		return fmt.Errorf("%s needs a model on its own sign-in; set model, or set connection", provider)
	}
	return nil
}
