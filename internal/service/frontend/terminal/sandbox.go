// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package terminal

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
)

// SandboxShells lets a session run its shell in a named sandbox of a host,
// or the sign-in of an agent CLI in a sandbox of its own (Spec 117, "UI and
// REST API").
type SandboxShells struct {
	// Allowed is whether the server lets people write and run DAGs. A shell
	// runs commands where the steps of DAGs run, as a DAG that a person
	// writes and runs would.
	Allowed bool
	// Host returns the sandboxes of the host whose ID is id, or of the host
	// of the server for "", with the worker that answers for it, "" for the
	// host of the server.
	Host func(ctx context.Context, id string) (Sandboxes, string, error)
	// Namespace returns the namespace called name, the default one when
	// name is empty, if the user of ctx can see its DAGs. It returns an
	// error that wraps namespace.ErrNotFound for a namespace that the user
	// cannot see, as for one that does not exist.
	Namespace func(ctx context.Context, name string) (namespace.Namespace, error)
}

// Sandboxes opens the sandboxes of a host for the shells of sessions.
type Sandboxes interface {
	// OpenShell opens the sandbox called name of ns for a shell. If there
	// is none, it makes one from image, or from the default image when
	// image is empty. It writes what it does meanwhile to log.
	OpenShell(ctx context.Context, ns namespace.Namespace, name, image string, log io.Writer) (Sandbox, error)
	// OpenSignIn opens a sandbox of its own, from the default image, whose
	// shell signs the agent CLI cli in for ns. Close deletes it. It writes
	// what it does meanwhile to log.
	OpenSignIn(ctx context.Context, ns namespace.Namespace, cli string, log io.Writer) (Sandbox, error)
}

// Sandbox is a sandbox that a shell uses until Close.
type Sandbox interface {
	// StartShell starts the shell of a person, as "dagu sandbox shell"
	// does, or the sign-in of the CLI of a sandbox of OpenSignIn, on a
	// terminal of size, with stdin as its input and stdout as its output.
	// vars, such as TERM, add to its variables. The shell ends when ctx
	// does.
	StartShell(ctx context.Context, vars []string, size guest.TerminalSize, stdin io.Reader, stdout io.Writer) (Shell, error)
	Close() error
}

// Shell is a shell that runs in a sandbox, as guest.Cmd is.
type Shell interface {
	// Resize changes the size of its terminal.
	Resize(size guest.TerminalSize) error
	// Signal sends sig to it. It returns an error that wraps
	// os.ErrProcessDone once the shell ended.
	Signal(sig os.Signal) error
	// Wait waits for its end, and returns a *guest.ExitError when it
	// exited with a code other than zero, or a signal killed it.
	Wait() error
}

// sandboxShellTerm names the terminal of the UI, that of xterm.js.
const sandboxShellTerm = "TERM=xterm-256color"

// sandboxTarget is the sandbox that a session runs its shell in: a named
// one, or one of its own for the sign-in of an agent CLI.
type sandboxTarget struct {
	sandboxes Sandboxes
	// host is the ID of the host of the sandbox, and worker the worker that
	// answers for it; both are empty for the host of the server.
	host, worker string
	namespace    namespace.Namespace
	// name is the name of a named sandbox, and image the image to make it
	// from, or signIn is the agent CLI of a sign-in.
	name   string
	image  string
	signIn string
}

// sandboxProcess is a shell in a named sandbox. It opens the sandbox and
// starts the shell in the background, so that the session reads its socket
// meanwhile: a client that leaves ends the open, which can pull an image for
// minutes. Until the shell starts, it keeps the size that the terminal asks
// for, and drops input, which no prompt asked for yet and nothing reads.
type sandboxProcess struct {
	// input and output are the ends of the terminal that the session uses;
	// outputEnd is the one that the shell writes.
	input     *io.PipeWriter
	output    *io.PipeReader
	outputEnd *io.PipeWriter
	// end ends the open, or the shell once it started.
	end context.CancelFunc
	// opened is closed once the open ended, with box set, or err.
	opened chan struct{}
	box    Sandbox
	err    error
	// starting is set when the shell starts, from when it takes input.
	starting atomic.Bool

	// mu guards shell, set once the shell started, and size, that of its
	// terminal.
	mu    sync.Mutex
	shell Shell
	size  guest.TerminalSize
}

// shellStartError is the error of a shell that did not start.
type shellStartError struct{ err error }

func (e *shellStartError) Error() string { return e.err.Error() }

func (e *shellStartError) Unwrap() error { return e.err }

// start returns the shell of the session in the sandbox, which it opens in
// the background. It writes what the open does to log. The shell ends when
// ctx does.
func (t *sandboxTarget) start(ctx context.Context, log io.Writer) *sandboxProcess {
	ctx, end := context.WithCancel(ctx)
	inputEnd, input := io.Pipe()
	output, outputEnd := io.Pipe()
	p := &sandboxProcess{
		input:     input,
		output:    output,
		outputEnd: outputEnd,
		end:       end,
		opened:    make(chan struct{}),
		size:      guest.TerminalSize{Rows: defaultTerminalRows, Cols: defaultTerminalCols},
	}
	go func() {
		defer close(p.opened)
		p.box, p.err = p.open(ctx, t, log, inputEnd)
	}()
	return p
}

// open opens the sandbox of t and starts the shell in it, with stdin as its
// input.
func (p *sandboxProcess) open(ctx context.Context, t *sandboxTarget, log io.Writer, stdin io.Reader) (Sandbox, error) {
	var box Sandbox
	var err error
	if t.signIn != "" {
		box, err = t.sandboxes.OpenSignIn(ctx, t.namespace, t.signIn, log)
	} else {
		box, err = t.sandboxes.OpenShell(ctx, t.namespace, t.name, t.image, log)
	}
	if err != nil {
		return nil, err
	}
	if err := p.startShell(ctx, box, stdin); err != nil {
		return nil, errors.Join(err, box.Close())
	}
	return box, nil
}

func (p *sandboxProcess) startShell(ctx context.Context, box Sandbox, stdin io.Reader) error {
	p.mu.Lock()
	size := p.size
	p.mu.Unlock()
	// Input waits from now until the shell reads it.
	p.starting.Store(true)
	shell, err := box.StartShell(ctx, []string{sandboxShellTerm}, size, stdin, p.outputEnd)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.shell = shell
	if p.size != size {
		// The terminal changed its size while the shell started. A resize
		// fails only once the shell ended, which wait reports.
		_ = shell.Resize(p.size)
	}
	return nil
}

func (p *sandboxProcess) Read(b []byte) (int, error) { return p.output.Read(b) }

func (p *sandboxProcess) Write(b []byte) (int, error) {
	if !p.starting.Load() {
		return len(b), nil
	}
	return p.input.Write(b)
}

func (p *sandboxProcess) resize(rows, cols uint16) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.size = guest.TerminalSize{Rows: rows, Cols: cols}
	if p.shell == nil {
		return nil
	}
	return shellEnded(p.shell.Resize(p.size))
}

// wait waits for the shell, and then ends the use of the sandbox.
func (p *sandboxProcess) wait() error {
	<-p.opened
	defer p.end()
	defer func() { _ = p.outputEnd.Close() }()
	if p.err != nil {
		return &shellStartError{err: p.err}
	}
	return errors.Join(p.shell.Wait(), p.box.Close())
}

func (p *sandboxProcess) hangup() error { return p.signal(syscall.SIGHUP) }

func (p *sandboxProcess) kill() error { return p.signal(os.Kill) }

func (p *sandboxProcess) signal(sig os.Signal) error {
	p.mu.Lock()
	shell := p.shell
	p.mu.Unlock()
	if shell == nil {
		// No shell runs yet: end the open, or the start of the shell.
		p.end()
		return nil
	}
	return shellEnded(shell.Signal(sig))
}

// shellEnded returns err, or nil for the error of a shell that ended, which
// wait reports.
func shellEnded(err error) error {
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func (p *sandboxProcess) interrupt() {
	_ = p.outputEnd.CloseWithError(os.ErrClosed)
	// A write that waits for the shell to read would hold the session.
	_ = p.input.Close()
}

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
