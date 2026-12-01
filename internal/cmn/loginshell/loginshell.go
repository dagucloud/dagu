// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package loginshell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
)

const (
	// resolvingEnvKey lets shell startup files skip slow setup while Dagu
	// reads the PATH.
	resolvingEnvKey = "DAGU_RESOLVING_ENVIRONMENT"
	timeout         = 10 * time.Second
	beginMarker     = "__DAGU_LOGIN_SHELL_PATH_BEGIN__"
	endMarker       = "__DAGU_LOGIN_SHELL_PATH_END__"
)

// PATH returns the PATH that an interactive login session of shell, an
// absolute path, sets. It fails when the shell prints no PATH within ten
// seconds.
func PATH(ctx context.Context, shell string) (string, error) {
	if !filepath.IsAbs(shell) {
		return "", fmt.Errorf("login shell %q is not an absolute path", shell)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// /usr/bin/env runs whatever PATH the startup files set, and it exists on
	// macOS, Linux distributions and NixOS.
	script := "echo " + beginMarker + "; /usr/bin/env; echo " + endMarker
	cmd := exec.CommandContext(ctx, shell, "-l", "-i", "-c", script) //nolint:gosec // the user's own login shell
	cmd.Env = append(os.Environ(), resolvingEnvKey+"=1")
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
	}
	// A session of its own has no controlling terminal, so the interactive
	// shell cannot read from or take over the terminal Dagu runs in.
	cmd.SysProcAttr = cmdutil.DetachAttr(false)
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// A process that a startup file leaves in the background keeps stdout
	// open; stop waiting for it once the shell has exited.
	cmd.WaitDelay = time.Second

	out, runErr := cmd.Output()
	if cmd.Process != nil {
		// End what the startup files left running in the process group of the
		// shell.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", fmt.Errorf("login shell %s printed no PATH within %s", shell, timeout)
	}
	path, ok := pathEntry(between(string(out), beginMarker, endMarker))
	if !ok {
		if runErr != nil {
			return "", fmt.Errorf("run login shell %s: %w", shell, runErr)
		}
		return "", fmt.Errorf("login shell %s printed no PATH", shell)
	}
	return path, nil
}

// between returns the text between the first begin marker and the end marker
// after it, or "" when s lacks either.
func between(s, begin, end string) string {
	_, rest, found := strings.Cut(s, begin)
	if !found {
		return ""
	}
	text, _, found := strings.Cut(rest, end)
	if !found {
		return ""
	}
	return text
}

// pathEntry returns the value of the first non-empty PATH entry in env, the
// output of env.
func pathEntry(env string) (string, bool) {
	for line := range strings.Lines(env) {
		if value, found := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "PATH="); found && value != "" {
			return value, true
		}
	}
	return "", false
}
