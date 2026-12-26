// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"maps"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// Sandbox is how harness.run runs a CLI in a sandbox (Spec 117, "Agents").
type Sandbox struct {
	// Unattended are options of each attempt in a sandbox, below those of
	// the step, with which the CLI works without asking: the sandbox is the
	// protection. An attempt that sets an option of Permission, also in
	// args, gets none of them.
	Unattended map[string]any
	// Permission names the options of the CLI that decide what it may do
	// without asking, as Refusal names options.
	Permission Refusal
	// Release is the vendor's Linux build that Dagu adds to a sandbox that
	// lacks the CLI, or nil when Dagu adds none.
	Release *Release
	// NotSignedIn is what the CLI prints when it has no sign-in and no key,
	// or "" when it does not tell that apart from other failures.
	NotSignedIn string
	// KeyEnv is the variable in which the CLI finds its API key, which the
	// error of a CLI without a sign-in names. It is set with NotSignedIn.
	KeyEnv string
	// CredentialEnv names the other variables by which a step gives the
	// CLI a credential of its own instead of a sign-in: a token, or the
	// choice of a provider of the model that has credentials of its own.
	CredentialEnv []string
	// SignIn is how a person signs the CLI in once for the steps of a
	// namespace on a host, or nil for a CLI that a person signs in inside a
	// named sandbox. It is set with NotSignedIn.
	SignIn *SignIn
}

// SignIn is how a person signs a CLI in once for the steps of a namespace on
// a host, and how a command of the CLI in a sandbox finds that sign-in
// (Spec 117, "Agents"). Dagu keeps the credential alone in a folder of the
// host. The CLI keeps its settings, sessions, and other state in the
// sandbox, as it does with a key.
type SignIn struct {
	// Files are the names of the files of the credential in the folder of
	// the sign-in, which holds a sign-in while it has each of them.
	Files []string
	// Env names the variable by which the CLI finds the folder of its
	// credential apart from its other files. A command gets it with the
	// folder of the sign-in.
	Env string
	// Home names the variable of the folder of a CLI without Env, which
	// keeps its credential there with its other files, and HomeDir that
	// folder in HOME while the variable is not set. A command sees each of
	// Files there as a symbolic link to the file in the folder of the
	// sign-in, and the CLI writes a credential that it renews through the
	// link.
	Home    string
	HomeDir string
	// Args sign the CLI in without a browser on the host: it shows a link
	// to open in a browser anywhere, and then takes the code that the page
	// shows, or waits until the code that it shows is entered there.
	Args []string
}

// CredentialVars returns the variables by which a step gives a CLI with a
// sign-in a credential of its own: its key, those of CredentialEnv, and
// those of FolderVars. A command of a step that sets one gets no sign-in
// that Dagu keeps.
func (s *Sandbox) CredentialVars() []string {
	return slices.Concat([]string{s.KeyEnv}, s.CredentialEnv, s.SignIn.FolderVars())
}

// FolderVars returns the variables by which the CLI finds the folder of its
// credential: Env, or else Home and HOME.
func (in *SignIn) FolderVars() []string {
	if in.Env != "" {
		return []string{in.Env}
	}
	return []string{in.Home, "HOME"}
}

// UnattendedOptions returns options, the options of an attempt of a CLI in
// a sandbox, with the unattended options of s below them, unless options
// set an option of Permission. It returns options themselves when s adds
// nothing.
func (s *Sandbox) UnattendedOptions(options map[string]any) map[string]any {
	if s == nil || len(s.Unattended) == 0 || s.Permission.In(options) {
		return options
	}
	merged := ir.NormalizeBuiltinHarnessFlagKeys(s.Unattended)
	maps.Copy(merged, options)
	return merged
}

// Libc is the C library of a Linux system, which a build of a CLI that is
// not static links to.
type Libc string

const (
	// LibcNone is no C library: a static build runs on every system.
	LibcNone Libc = ""
	// LibcGNU is the GNU C library, of Debian and Ubuntu.
	LibcGNU Libc = "glibc"
	// LibcMusl is musl, of Alpine.
	LibcMusl Libc = "musl"
)

// Release is the Linux builds that a vendor publishes of a CLI, at the
// version that its definition is written for.
type Release struct {
	Version string
	Builds  []Build
}

// Build is a vendor's build of a CLI for Linux.
type Build struct {
	// Arch is the CPU architecture as Go names it, amd64 or arm64.
	Arch string
	// Libc is the C library that the build needs.
	Libc Libc
	// URL is the HTTPS address of the file of the build.
	URL string
	// SHA256 is the digest of the file at URL, in hex.
	SHA256 string
	// Program is the path of the program in the file at URL, a gzipped tar
	// archive, or "" when the file is the program.
	Program string
}

// ReleaseOf returns the Linux builds that Dagu knows of the CLI whose
// program is binary, or nil. The program decides, not the provider, so an
// entry of harnesses that runs a known program gets its builds, and one
// that names a path gets none (Spec 117, "Agents").
func ReleaseOf(binary string) *Release {
	for _, cli := range All() {
		if cli.Harness.Binary == binary && cli.Sandbox != nil {
			return cli.Sandbox.Release
		}
	}
	return nil
}

// Build returns the build of r for a sandbox on arch with libc: one that
// links to libc, or else a static one.
func (r *Release) Build(arch string, libc Libc) (Build, bool) {
	for _, want := range slices.Compact([]Libc{libc, LibcNone}) {
		i := slices.IndexFunc(r.Builds, func(b Build) bool { return b.Arch == arch && b.Libc == want })
		if i >= 0 {
			return r.Builds[i], true
		}
	}
	return Build{}, false
}
