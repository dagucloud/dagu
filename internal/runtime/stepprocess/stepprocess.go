// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package stepprocess starts the processes of a step: on the host, or in the
// sandbox of a sandboxed step (Spec 117). An executor waits for and stops a
// process of either kind in the same way.
package stepprocess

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

// ErrStoppedBeforeStart reports a step that stopped before its process
// started.
var ErrStoppedBeforeStart = errors.New("step stopped before its command started")

// Process is a process of a step. A process in a sandbox can still be
// starting.
type Process interface {
	// Wait waits for the process to end, and reports a process that did not
	// start.
	Wait() error
	// Stop sends the process the signal of req, or kills it.
	Stop(req cmdutil.StopRequest) error
}

// Host is a process of a step on the host.
type Host struct {
	ctx       context.Context
	cmd       *exec.Cmd
	proc      *cmdutil.ManagedProcess
	startedAt time.Time
}

// StartHost starts cmd on the host, under the resource limits of the DAG
// run.
func StartHost(ctx context.Context, cmd *exec.Cmd) (*Host, error) {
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
	return &Host{ctx: ctx, cmd: cmd, proc: proc, startedAt: time.Now()}, nil
}

// PID returns the ID of the process.
func (p *Host) PID() int {
	return p.proc.PID()
}

// Wait waits for the process to end, and releases it.
func (p *Host) Wait() error {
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

// Stop stops the process and its group as req asks.
func (p *Host) Stop(req cmdutil.StopRequest) error {
	_, err := p.proc.Stop(req)
	return err
}

// errKilledWhileStarting is the error of a sandboxed process whose start a
// kill ended.
var errKilledWhileStarting = errors.New("step killed while the sandbox started its command")

// sandboxed is a process in the sandbox of a step. Its command starts in
// the background, since the sandbox can answer the start late or never,
// and no caller may wait for that.
type sandboxed struct {
	// ctx is the context of the step, for the log.
	ctx context.Context
	cmd *guest.Cmd
	// endStart ends the start with its cause.
	endStart context.CancelCauseFunc

	// mu orders a stop with the end of the start.
	mu sync.Mutex
	// started is closed once the start ended, and startErr tells how.
	started  chan struct{}
	startErr error
	// stop is what the command gets once it runs, of the stops that came
	// while it started: a kill, or else the latest graceful stop.
	stop *cmdutil.StopRequest
}

// StartSandboxed starts cmd, a command of the sandbox of a step, and returns
// at once. A stop while the command starts reaches the command once it
// runs. A kill also ends a start that has not ended, since the sandbox may
// never answer it: Wait then returns an error that says so, and the
// sandbox kills the command if it started it. A signal that ends no
// process is lost while the command starts, as for a process that does not
// exist yet. ctx is the context of the step.
func StartSandboxed(ctx context.Context, cmd *guest.Cmd) Process {
	start, endStart := context.WithCancelCause(context.Background())
	p := &sandboxed{ctx: ctx, cmd: cmd, endStart: endStart, started: make(chan struct{})}
	go p.start(start)
	return p
}

// start starts the command, and gives it the stop that came meanwhile.
func (p *sandboxed) start(ctx context.Context) {
	err := p.cmd.StartContext(ctx)
	p.endStart(nil)
	p.mu.Lock()
	p.startErr = err
	close(p.started)
	stop := p.stop
	p.mu.Unlock()
	if err != nil || stop == nil {
		return
	}
	if err := p.signal(*stop); err != nil {
		logger.Warn(p.ctx, "Failed to stop the command of the step, which started after the stop", tag.Error(err))
	}
}

func (p *sandboxed) Wait() error {
	<-p.started
	if p.startErr != nil {
		return p.startErr
	}
	return p.cmd.Wait()
}

// Stop signals the command, once it runs. A kill also ends the start.
func (p *sandboxed) Stop(req cmdutil.StopRequest) error {
	p.mu.Lock()
	select {
	case <-p.started:
		p.mu.Unlock()
		// A command that did not start has nothing to stop.
		if p.startErr != nil {
			return nil
		}
		return p.signal(req)
	default:
	}
	if req.Intent.IsTermination() && (p.stop == nil || !p.stop.Intent.IsForce()) {
		p.stop = &req
	}
	if req.Intent.IsForce() {
		p.endStart(errKilledWhileStarting)
	}
	p.mu.Unlock()
	return nil
}

// signal signals the process group of the command as a stop on a Unix host
// does: with the signal of a graceful request, SIGTERM if it has none, and
// with SIGKILL otherwise.
func (p *sandboxed) signal(req cmdutil.StopRequest) error {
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

// Gate holds back the work that comes before the process of a step starts,
// such as the opening of its sandbox: a stop ends the work that runs, and
// keeps later work from starting. Its zero value is ready to use.
type Gate struct {
	mu      sync.Mutex
	stopped bool
	cancel  context.CancelFunc
}

// Do runs f with a context that a stop cancels. It returns
// ErrStoppedBeforeStart once a stop came, also when f has succeeded.
func (g *Gate) Do(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return ErrStoppedBeforeStart
	}
	g.cancel = cancel
	g.mu.Unlock()

	err := f(ctx)

	g.mu.Lock()
	g.cancel = nil
	stopped := g.stopped
	g.mu.Unlock()
	if stopped {
		return ErrStoppedBeforeStart
	}
	return err
}

// Open opens the sandbox of the step of ctx, or returns
// ErrStoppedBeforeStart once a stop came. log and agent are those of
// sandboxstep.Open.
func (g *Gate) Open(ctx context.Context, log io.Writer, agent *sandboxstep.Agent) (*sandboxstep.Sandbox, error) {
	var box *sandboxstep.Sandbox
	err := g.Do(ctx, func(ctx context.Context) (err error) {
		box, err = sandboxstep.Open(ctx, log, agent)
		return err
	})
	if errors.Is(err, ErrStoppedBeforeStart) && box != nil {
		Close(ctx, box)
	}
	if err != nil {
		return nil, err
	}
	return box, nil
}

// Stop ends the work that runs, and keeps later work from starting.
func (g *Gate) Stop() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stopped = true
	if g.cancel != nil {
		g.cancel()
	}
}

// Close ends the use of the sandbox by the step.
func Close(ctx context.Context, box *sandboxstep.Sandbox) {
	if err := box.Close(); err != nil {
		logger.Warn(ctx, "Failed to close the sandbox of the step", tag.Error(err))
	}
}
