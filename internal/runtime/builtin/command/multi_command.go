// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v2/internal/runtime/stepprocess"
)

var _ executor.Executor = (*multiCommandExecutor)(nil)
var _ executor.ExitCoder = (*multiCommandExecutor)(nil)

// multiCommandExecutor executes multiple commands sequentially.
// It stops on the first command that fails (non-zero exit code).
type multiCommandExecutor struct {
	mu       sync.Mutex
	configs  []*commandConfig
	current  *commandExecutor
	exitCode int
	stdout   io.Writer
	stderr   io.Writer
	// stopped records a termination, so no later command starts.
	stopped bool
	// sandboxed reports that the commands run in the sandbox of the step,
	// which Run opens once for all of them.
	sandboxed bool
	opener    stepprocess.Gate
}

// newMultiCommandExecutor creates an executor that runs multiple commands sequentially.
func newMultiCommandExecutor(ctx context.Context, step ir.Step) (*multiCommandExecutor, error) {
	env := runtime.GetEnv(ctx)
	shell, err := stepShell(ctx, env, step)
	if err != nil {
		return nil, err
	}

	configs := make([]*commandConfig, 0, len(step.Commands))
	for _, cmd := range step.Commands {
		cfg := &commandConfig{
			Ctx:                ctx,
			Dir:                env.WorkingDir,
			Command:            cmd.Command,
			Args:               cmd.Args,
			Shell:              shell,
			ShellCommandArgs:   cmd.CmdWithArgs,
			ShellPackages:      step.ShellPackages,
			StdinPath:          step.Stdin,
			UserSpecifiedShell: step.Shell != "",
			Sandboxed:          step.Sandboxed(),
			Stdout:             os.Stdout,
			Stderr:             os.Stderr,
		}
		configs = append(configs, cfg)
	}

	return &multiCommandExecutor{
		configs:   configs,
		stdout:    os.Stdout,
		stderr:    os.Stderr,
		sandboxed: step.Sandboxed(),
	}, nil
}

func (e *multiCommandExecutor) SetStdout(out io.Writer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stdout = out
	for _, cfg := range e.configs {
		cfg.Stdout = out
	}
}

func (e *multiCommandExecutor) SetStderr(out io.Writer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stderr = out
	for _, cfg := range e.configs {
		cfg.Stderr = out
	}
}

func (e *multiCommandExecutor) Kill(sig os.Signal) error {
	e.mu.Lock()
	if cmdutil.TerminationFromSignal(sig).IsTermination() {
		e.stopped = true
		e.opener.Stop()
	}
	current := e.current
	e.mu.Unlock()

	if current != nil {
		return current.Kill(sig)
	}
	return nil
}

func (e *multiCommandExecutor) Run(ctx context.Context) error {
	var box *sandboxstep.Sandbox
	if e.sandboxed {
		e.mu.Lock()
		log := e.stderr
		e.mu.Unlock()
		var err error
		if box, err = e.opener.Open(ctx, log, nil); err != nil {
			// The step failed, although no command ran.
			if !errors.Is(err, stepprocess.ErrStoppedBeforeStart) {
				e.mu.Lock()
				e.exitCode = 1
				e.mu.Unlock()
			}
			return err
		}
		defer stepprocess.Close(ctx, box)
	}
	for i, cfg := range e.configs {
		// Create a new single command executor for this command
		exec := &commandExecutor{config: cfg, sandbox: box}

		e.mu.Lock()
		if e.stopped {
			e.mu.Unlock()
			return fmt.Errorf("command %d: %w", i+1, stepprocess.ErrStoppedBeforeStart)
		}
		e.current = exec
		e.mu.Unlock()

		// Run the command
		if err := exec.Run(ctx); err != nil {
			e.mu.Lock()
			e.exitCode = exec.ExitCode()
			e.current = nil
			e.mu.Unlock()
			return fmt.Errorf("command %d failed: %w", i+1, err)
		}

		e.mu.Lock()
		e.exitCode = exec.ExitCode()
		e.current = nil
		e.mu.Unlock()

		// Check context cancellation between commands
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}

	return nil
}

func (e *multiCommandExecutor) ExitCode() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.exitCode
}
