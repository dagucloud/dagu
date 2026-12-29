// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"cmp"
	"context"
	"io"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/image"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
)

// SandboxVariable is the variable, set to 1, that tells a program that it
// runs in a sandbox (Spec 117, "Agents").
const SandboxVariable = "IS_SANDBOX"

const (
	// shellDir is where a shell starts (Spec 117, "Commands").
	shellDir = "/root"
	// defaultPath is the PATH of a container whose image sets none, as
	// Docker gives it.
	defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	// shellScript runs the login shell of root that /etc/passwd of the
	// sandbox names, as ssh does, or else /bin/sh. It starts no login
	// shell, whose profile would replace the PATH of the image.
	shellScript = `shell=/bin/sh
if [ -r /etc/passwd ]; then
	while IFS=: read -r user _ _ _ _ _ login; do
		if [ "$user" = root ]; then
			case $login in */nologin | */false) ;; *) [ -x "$login" ] && shell=$login ;; esac
			break
		fi
	done </etc/passwd
fi
exec "$shell"`
)

// ShellRequest asks for a named sandbox for a shell of a person.
type ShellRequest struct {
	Namespace storage.Namespace
	Name      string
	// Image is the image of a sandbox that OpenShell makes, or empty for
	// the one of Defaults. A sandbox of another image is refused.
	Image string
	// Defaults are those of Request.
	Defaults storage.Defaults
	// Login authenticates the pull of the image.
	Login image.Login
	// Log gets the lines about the sandbox: a pull, and a new sandbox.
	Log io.Writer
}

// OpenShell returns the named sandbox of req for a shell, which
// Sandbox.Shell then runs. It makes a sandbox with Defaults if there is
// none, and takes one that runs or is stopped with the settings that it
// has, but sandbox.deny_network of the host: a sandbox that runs with
// another deny list restarts once it is idle, as for a step. Like a step,
// the shell waits for the sandbox to fit within the limits of the host, and
// is refused for a sandbox that never fits.
func OpenShell(ctx context.Context, host storage.Host, req ShellRequest) (*Sandbox, error) {
	sb := ir.Sandbox{Name: req.Name, Image: req.Image}
	return open(ctx, host, Request{Namespace: req.Namespace, Sandbox: sb, Defaults: req.Defaults, Login: req.Login, Log: req.Log}, true)
}

// Shell returns a command of the sandbox that runs args, or the shell of
// root without them, in /root, as "dagu sandbox shell" does. Of the host,
// it sees only tools, folders of programs, read-only and at the end of its
// PATH. Its variables are those of Env, then IS_SANDBOX=1 and that PATH,
// and then vars, such as TERM, each of which replaces one of its name. The
// caller sets the terminal, the input, and the output.
func (s *Sandbox) Shell(ctx context.Context, tools, vars []string, args ...string) (*guest.Cmd, error) {
	if len(args) == 0 {
		args = []string{"/bin/sh", "-c", shellScript}
	}
	shares := make([]Share, 0, len(tools))
	for _, dir := range tools {
		shares = append(shares, Share{Path: dir, ReadOnly: true})
	}
	cmd, err := s.Command(ctx, Access{Shares: shares}, args[0], args[1:]...)
	if err != nil {
		return nil, err
	}
	cmd.Env = shellEnv(s.Env(), tools, vars)
	cmd.Dir = shellDir
	return cmd, nil
}

// shellEnv returns the variables of a shell: those of the image in env,
// then IS_SANDBOX=1, with tools a PATH that ends with them, and vars. The
// last entry for a name applies.
func shellEnv(env, tools, vars []string) []string {
	path := pathOf(env)
	env = append(slices.Clone(env), SandboxVariable+"=1")
	if len(tools) > 0 {
		// Tools replace the PATH that a shell of an image without one
		// would search by default, so that default comes first.
		env = append(env, "PATH="+cmp.Or(path, defaultPath)+":"+strings.Join(tools, ":"))
	}
	return append(env, vars...)
}

// pathOf returns the PATH of env, or "" when env has none.
func pathOf(env []string) string {
	for _, v := range slices.Backward(env) {
		if value, ok := strings.CutPrefix(v, "PATH="); ok {
			return value
		}
	}
	return ""
}
