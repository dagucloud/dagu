// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package command

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/runtime/resourcelimit"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
)

// process is the started command of a step, on the host or in its sandbox.
type process interface {
	// Wait waits for the command to end.
	Wait() error
	// Stop sends the command the signal of req, or kills it.
	Stop(req cmdutil.StopRequest) error
}

// hostProcess is a command on the host.
type hostProcess struct {
	ctx       context.Context
	cmd       *exec.Cmd
	proc      *cmdutil.ManagedProcess
	startedAt time.Time
}

// startHostProcess starts cmd on the host, under the resource limits of the
// DAG run.
func startHostProcess(ctx context.Context, cmd *exec.Cmd) (process, error) {
	proc, err := cmdutil.StartManagedProcess(cmd)
	if err != nil {
		return nil, err
	}
	logger.Debug(ctx, "Step process started", tag.PID(proc.PID()))
	if guard := resourcelimit.FromContext(ctx); guard != nil {
		if err := guard.AssignProcess(proc.PID()); err != nil {
			logger.Warn(ctx, "Resource limits requested but process assignment failed", tag.Error(err))
		}
	}
	return &hostProcess{ctx: ctx, cmd: cmd, proc: proc, startedAt: time.Now()}, nil
}

func (p *hostProcess) Wait() error {
	err := p.proc.Wait()
	// The process's own status: an output copy error fails the step, but the
	// process can still have exited with 0.
	logger.Debug(p.ctx, "Step process exited",
		tag.PID(p.proc.PID()),
		tag.ExitCode(p.cmd.ProcessState.ExitCode()),
		tag.Duration(time.Since(p.startedAt)))
	_ = p.proc.Release()
	return err
}

func (p *hostProcess) Stop(req cmdutil.StopRequest) error {
	_, err := p.proc.Stop(req)
	return err
}

// sandboxProcess is a command in the sandbox of a step.
type sandboxProcess struct {
	cmd *guest.Cmd
}

func (p sandboxProcess) Wait() error {
	return p.cmd.Wait()
}

// Stop signals the process group of the command as a stop on a Unix host
// does: with the signal of a graceful request, SIGTERM if it has none, and
// with SIGKILL otherwise.
func (p sandboxProcess) Stop(req cmdutil.StopRequest) error {
	var sig os.Signal = syscall.SIGKILL
	if !req.Intent.IsForce() {
		sig = syscall.SIGTERM
		if req.Intent.Signal != nil {
			sig = req.Intent.Signal
		}
	}
	// A command that ended has stopped.
	if err := p.cmd.Signal(sig); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

// sandboxOpener opens the sandbox of a step. A stop ends the wait for it, and
// keeps it from opening afterwards.
type sandboxOpener struct {
	mu      sync.Mutex
	stopped bool
	cancel  context.CancelFunc
}

// open opens the sandbox of the step of ctx, or returns errStoppedBeforeStart
// once a stop came. log gets the lines of the step's log about the sandbox.
func (o *sandboxOpener) open(ctx context.Context, log io.Writer) (*sandboxstep.Sandbox, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	o.mu.Lock()
	if o.stopped {
		o.mu.Unlock()
		return nil, errStoppedBeforeStart
	}
	o.cancel = cancel
	o.mu.Unlock()

	box, err := sandboxstep.Open(ctx, log)

	o.mu.Lock()
	o.cancel = nil
	stopped := o.stopped
	o.mu.Unlock()
	if stopped {
		if box != nil {
			closeSandbox(ctx, box)
		}
		return nil, errStoppedBeforeStart
	}
	return box, err
}

// stop ends an open that waits, and keeps later ones from opening.
func (o *sandboxOpener) stop() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stopped = true
	if o.cancel != nil {
		o.cancel()
	}
}

// closeSandbox ends the use of the sandbox of a step.
func closeSandbox(ctx context.Context, box *sandboxstep.Sandbox) {
	if err := box.Close(); err != nil {
		logger.Warn(ctx, "Failed to close the sandbox of the step", tag.Error(err))
	}
}
