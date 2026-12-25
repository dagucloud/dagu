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

// SandboxShells lets a session run its shell in a named sandbox of the
// host (Spec 117, "UI and REST API").
type SandboxShells struct {
	Sandboxes Sandboxes
	// Namespace returns the namespace called name, the default one when
	// name is empty, if the user of ctx can see its DAGs. It returns an
	// error that wraps namespace.ErrNotFound for a namespace that the user
	// cannot see, as for one that does not exist.
	Namespace func(ctx context.Context, name string) (namespace.Namespace, error)
}

// Sandboxes opens the named sandboxes of the host for shells.
type Sandboxes interface {
	// OpenShell opens the sandbox called name of ns for a shell. If there
	// is none, it makes one from image, or from the default image when
	// image is empty. It writes what it does meanwhile to log.
	OpenShell(ctx context.Context, ns namespace.Namespace, name, image string, log io.Writer) (Sandbox, error)
}

// Sandbox is a sandbox that a shell uses until Close.
type Sandbox interface {
	// Shell returns a command that runs args, or the shell of a person
	// without them, as "dagu sandbox shell" does. vars, such as TERM, add
	// to its variables. The caller sets the terminal, the input, and the
	// output.
	Shell(ctx context.Context, vars []string, args ...string) (*guest.Cmd, error)
	Close() error
}

// sandboxShellTerm names the terminal of the UI, that of xterm.js.
const sandboxShellTerm = "TERM=xterm-256color"

// sandboxTarget is the named sandbox that a session runs its shell in.
type sandboxTarget struct {
	sandboxes Sandboxes
	namespace namespace.Namespace
	name      string
	image     string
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

	// mu guards cmd, set once the shell started, and size, that of its
	// terminal.
	mu   sync.Mutex
	cmd  *guest.Cmd
	size guest.TerminalSize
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
	box, err := t.sandboxes.OpenShell(ctx, t.namespace, t.name, t.image, log)
	if err != nil {
		return nil, err
	}
	if err := p.startShell(ctx, box, stdin); err != nil {
		return nil, errors.Join(err, box.Close())
	}
	return box, nil
}

func (p *sandboxProcess) startShell(ctx context.Context, box Sandbox, stdin io.Reader) error {
	cmd, err := box.Shell(ctx, []string{sandboxShellTerm})
	if err != nil {
		return err
	}
	p.mu.Lock()
	size := p.size
	p.mu.Unlock()
	cmd.Terminal = &size
	cmd.Stdin = stdin
	cmd.Stdout = p.outputEnd
	// Input waits from now until the shell reads it.
	p.starting.Store(true)
	if err := cmd.Start(); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cmd = cmd
	if p.size != size {
		// The terminal changed its size while the shell started. A resize
		// fails only once the shell ended, which wait reports.
		_ = cmd.Resize(p.size)
	}
	return nil
}

func (p *sandboxProcess) Read(b []byte) (int, error) { return p.output.Read(b) }

func (p *sandboxProcess) Write(b []byte) (int, error) {
	if !p.starting.Load() {
		return 0, errInputDropped
	}
	return p.input.Write(b)
}

func (p *sandboxProcess) resize(rows, cols uint16) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.size = guest.TerminalSize{Rows: rows, Cols: cols}
	if p.cmd == nil {
		return nil
	}
	return shellEnded(p.cmd.Resize(p.size))
}

// wait waits for the shell, and then ends the use of the sandbox.
func (p *sandboxProcess) wait() error {
	<-p.opened
	defer p.end()
	defer func() { _ = p.outputEnd.Close() }()
	if p.err != nil {
		return &shellStartError{err: p.err}
	}
	return errors.Join(p.cmd.Wait(), p.box.Close())
}

func (p *sandboxProcess) hangup() error { return p.signal(syscall.SIGHUP) }

func (p *sandboxProcess) kill() error { return p.signal(os.Kill) }

func (p *sandboxProcess) signal(sig os.Signal) error {
	p.mu.Lock()
	cmd := p.cmd
	p.mu.Unlock()
	if cmd == nil {
		// No shell runs yet: end the open, or the start of the shell.
		p.end()
		return nil
	}
	return shellEnded(cmd.Signal(sig))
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
