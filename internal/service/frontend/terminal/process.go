// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package terminal

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/creack/pty"
)

// errInputDropped is the error of a Write of input that no shell takes yet,
// which the process drops.
var errInputDropped = errors.New("no shell takes input yet")

// process is the shell of a session and the terminal it runs in. Read
// returns the output of the terminal, and Write takes its input, or returns
// errInputDropped.
type process interface {
	io.ReadWriter
	resize(rows, cols uint16) error
	// wait waits for the shell to end, and returns nil when it exited with
	// zero.
	wait() error
	hangup() error
	kill() error
	// interrupt makes a pending Read, and each later one, return an error
	// that isExpectedShutdownReadError accepts, and a pending Write, and
	// each later one, return an error.
	interrupt()
	// close releases the terminal, after which the shell gets no input and
	// its output goes nowhere.
	close() error
}

// hostProcess is a shell of the host in a pseudo-terminal.
type hostProcess struct {
	*os.File // the pseudo-terminal
	cmd      *exec.Cmd
}

func startHostShell(shell string) (*hostProcess, error) {
	cmd := exec.Command(shell) //nolint:gosec // shell path is from config, not user input
	cmd.Env = os.Environ()

	ptmx, err := pty.Start(cmd)
	if err != nil {
		return nil, err
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: defaultTerminalRows, Cols: defaultTerminalCols})
	return &hostProcess{File: ptmx, cmd: cmd}, nil
}

func (p *hostProcess) resize(rows, cols uint16) error {
	return pty.Setsize(p.File, &pty.Winsize{Rows: rows, Cols: cols})
}

func (p *hostProcess) wait() error { return p.cmd.Wait() }

func (p *hostProcess) hangup() error { return requestHangup(p.cmd) }

func (p *hostProcess) kill() error { return forceKillProcess(p.cmd) }

func (p *hostProcess) interrupt() { _ = p.SetDeadline(time.Now()) }

func (p *hostProcess) close() error { return p.Close() }
