// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package terminal

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
)

// SandboxShells lets a session run its shell in a named sandbox of the
// host (Spec 117, "UI and REST API").
type SandboxShells struct {
	Sandboxes Sandboxes
	// Namespace returns the name of the namespace called name, the default
	// one when name is empty, if the user of ctx can see its DAGs. It returns
	// an error that wraps namespace.ErrNotFound for a namespace that the
	// user cannot see, as for one that does not exist.
	Namespace func(ctx context.Context, name string) (string, error)
}

// Sandboxes opens the named sandboxes of the host for shells.
type Sandboxes interface {
	// OpenShell opens the sandbox called name of namespace for a shell. If
	// there is none, it makes one from image, or from the default image when
	// image is empty. It writes what it does meanwhile to log.
	OpenShell(ctx context.Context, namespace, name, image string, log io.Writer) (Sandbox, error)
}

// Sandbox is a sandbox that a shell uses until Close.
type Sandbox interface {
	// Env returns the environment of a command of the sandbox.
	Env() []string
	// Command returns a command of the sandbox that runs name with arg, and
	// sees the files of the host at shares.
	Command(ctx context.Context, shares []string, name string, arg ...string) (*guest.Cmd, error)
	Close() error
}

// sandboxShell is the shell of a sandbox: bash if the image has it, else
// sh.
var sandboxShell = []string{"/bin/sh", "-c", "command -v bash >/dev/null 2>&1 && exec bash; exec sh"}

const (
	// sandboxShellDir is where the shell starts (Spec 117, "Commands").
	sandboxShellDir = "/root"
	// sandboxShellTerm names the terminal of the UI, that of xterm.js.
	sandboxShellTerm = "TERM=xterm-256color"
)

// sandboxTarget is the named sandbox that a session runs its shell in.
type sandboxTarget struct {
	sandboxes Sandboxes
	namespace string
	name      string
	image     string
}

// sandboxProcess is a shell in a named sandbox.
type sandboxProcess struct {
	box Sandbox
	cmd *guest.Cmd
	// input and output are the ends of the terminal that the session uses;
	// outputEnd is the one that the shell writes.
	input     *io.PipeWriter
	output    *io.PipeReader
	outputEnd *io.PipeWriter
}

// start opens the sandbox and starts the shell in it. The shell ends when
// ctx does.
func (t *sandboxTarget) start(ctx context.Context, log io.Writer) (*sandboxProcess, error) {
	box, err := t.sandboxes.OpenShell(ctx, t.namespace, t.name, t.image, log)
	if err != nil {
		return nil, err
	}
	p, err := startSandboxShell(ctx, box)
	if err != nil {
		return nil, errors.Join(err, box.Close())
	}
	return p, nil
}

func startSandboxShell(ctx context.Context, box Sandbox) (*sandboxProcess, error) {
	cmd, err := box.Command(ctx, nil, sandboxShell[0], sandboxShell[1:]...)
	if err != nil {
		return nil, err
	}
	inputEnd, input := io.Pipe()
	output, outputEnd := io.Pipe()
	cmd.Dir = sandboxShellDir
	cmd.Env = append(box.Env(), sandboxShellTerm)
	cmd.Terminal = &guest.TerminalSize{Rows: defaultTerminalRows, Cols: defaultTerminalCols}
	cmd.Stdin = inputEnd
	cmd.Stdout = outputEnd
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &sandboxProcess{box: box, cmd: cmd, input: input, output: output, outputEnd: outputEnd}, nil
}

func (p *sandboxProcess) Read(b []byte) (int, error) { return p.output.Read(b) }

func (p *sandboxProcess) Write(b []byte) (int, error) { return p.input.Write(b) }

func (p *sandboxProcess) resize(rows, cols uint16) error {
	return p.cmd.Resize(guest.TerminalSize{Rows: rows, Cols: cols})
}

// wait waits for the shell, and then ends the use of the sandbox.
func (p *sandboxProcess) wait() error {
	err := p.cmd.Wait()
	_ = p.outputEnd.Close()
	return errors.Join(err, p.box.Close())
}

func (p *sandboxProcess) hangup() error { return p.signal(syscall.SIGHUP) }

func (p *sandboxProcess) kill() error { return p.signal(os.Kill) }

func (p *sandboxProcess) signal(sig os.Signal) error {
	if err := p.cmd.Signal(sig); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

func (p *sandboxProcess) interrupt() { _ = p.outputEnd.CloseWithError(os.ErrClosed) }

func (p *sandboxProcess) close() error {
	// A write of the shell that nothing reads would hold its end.
	return errors.Join(p.input.Close(), p.output.Close())
}

// noteWriter sends what a sandbox writes while it opens, such as the pull
// of its image, to the terminal of a session.
type noteWriter struct {
	c *Connection
}

func (w noteWriter) Write(p []byte) (int, error) {
	w.c.sendOutput(strings.ReplaceAll(string(p), "\n", "\r\n"))
	return len(p), nil
}
