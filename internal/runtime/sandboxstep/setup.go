// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandboxstep

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
)

// setup runs script, the setup of the sandbox, unless the sandbox ran it
// before (Spec 117, "Setup"). It runs as the script of a run step without a
// chosen shell does, in runtime.SandboxDefaultShell with -e, which stops at
// the first command that fails, and in /root with the variables of the
// image, as a shell of a person does. Like each command of the step, it
// gets the name and email address of git on the host (Spec 117, "Git").
// The log of the step says when it waits and runs, with its output. Its
// error wraps runtime.ErrSandboxSetup, and ends with the output of a setup
// that ran.
func (s *Sandbox) setup(ctx context.Context, script string) error {
	if err := s.runSetup(ctx, script); err != nil {
		return fmt.Errorf("%w: %w", runtime.ErrSandboxSetup, err)
	}
	return nil
}

func (s *Sandbox) runSetup(ctx context.Context, script string) error {
	cmd, err := s.box.Shell(ctx, nil, nil, runtime.SandboxDefaultShell, "-e", "-c", script)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(script))
	cmd.Setup = hex.EncodeToString(sum[:])
	giveGitConfig(cmd, s.gitConfig, s.log)
	s.watch(cmd)
	out := runtime.NewOutputTail(ctx, s.log)
	cmd.Stdout, cmd.Stderr = out, out
	var waited bool
	cmd.Waiting = func() {
		waited = true
		_, _ = fmt.Fprintln(s.log, "Another step runs a setup in the sandbox. This step waits until it ends.")
	}
	var began time.Time
	cmd.Started = func() {
		began = time.Now()
		_, _ = fmt.Fprintln(s.log, "Dagu runs the setup of the sandbox.")
	}
	cmd.NotRecorded = func(reason string) {
		_, _ = fmt.Fprintf(s.log, "Dagu could not record the setup of the sandbox, so the next step that needs it runs it again: %s\n", reason)
	}
	switch err := cmd.Run(); {
	case errors.Is(err, guest.ErrSetupDone):
		// A setup that the sandbox ran before waits for none.
		if waited {
			_, _ = fmt.Fprintln(s.log, "Another step ran the same setup.")
		}
		return nil
	case err != nil && waited && began.IsZero() && ctx.Err() != nil:
		// The step ended, by a timeout or a stop, while the setup waited.
		return fmt.Errorf("the step waited for the setup of another step: %w", err)
	case err != nil:
		if tail := out.Tail(); tail != "" {
			return fmt.Errorf("%w\nrecent output of the setup (tail):\n%s", err, tail)
		}
		return err
	}
	_, _ = fmt.Fprintf(s.log, "The setup of the sandbox ended after %s.\n", time.Since(began).Round(time.Millisecond))
	return nil
}
