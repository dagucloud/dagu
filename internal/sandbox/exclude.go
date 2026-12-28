// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import "runtime"

// nodeModules is the folder in which the package managers of Node.js, such
// as npm, pnpm, Yarn, and Bun, install the packages of a project, of the
// root of a workspace, and of each package of a workspace. Of the names of
// exclude, it alone also names such a place where the folder is missing
// yet, so that the first install there goes to the sandbox too. A Python
// virtual environment, such as .venv, has no file that is always beside it.
const nodeModules = "node_modules"

// DefaultExclude returns the default of the key exclude of a sandbox on this
// host (Spec 117, "The Field sandbox"). On macOS it is node_modules and
// .venv, which hold programs built for macOS that do not run in the sandbox.
// On Linux it is empty: the host and the sandbox run programs for the same
// system, so those folders are shared as any other.
func DefaultExclude() []string {
	if runtime.GOOS == "darwin" {
		return []string{nodeModules, ".venv"}
	}
	return []string{}
}
